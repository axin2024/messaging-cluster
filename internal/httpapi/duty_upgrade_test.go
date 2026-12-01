package httpapi

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/axin2024/messaging-cluster/internal/store"
)

// This fixture also compiles against V4 so the backup is created through the original API.
func TestDutyUpgradeOnMySQL(t *testing.T) {
	mode := os.Getenv("MESSAGING_DUTY_UPGRADE_MODE")
	if mode == "" {
		t.Skip("set mode seed on V4 or resume on an upgraded copy")
	}
	path := os.Getenv("MESSAGING_DUTY_UPGRADE_FIXTURE")
	var fixture struct {
		Buyer, Supplier, Channel, Private string
		Task                              uint64
	}
	storage := syncTestStore(t, testMySQLDSN(t))
	token, secret := strings.Repeat("queue-fixture-", 3), strings.Repeat("callback-fixture-", 3)
	receiver := newSharedTaskTestQueue(t, token)
	queue, err := NewTaskQueue(receiver.URL, token, secret)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewWithTaskQueue(storage, nil, attachmentTestStorage(t, t.TempDir()), slog.Default(), queue)
	if err != nil {
		t.Fatal(err)
	}
	client := identityFixture{handler: handler}
	ctx := t.Context()
	if mode == "seed" {
		if store.SchemaVersion != 21 {
			t.Fatal("run seed against V4 schema 21")
		}
		a, adminA := messageTestApp(t, storage)
		b, adminB := messageTestApp(t, storage)
		owner := messageTestUser(t, client, a, adminA, "buyer")
		peer := messageTestUser(t, client, b, adminB, "supplier")
		space, err := storage.CreateSpace(ctx, owner.Session.Scope, "upgrade", "旧班组", "原始记录")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		policy := store.Offer{PeerTenant: b, PeerApp: "dispatch", Scope: []string{"project:read", "thread:write"}, SeatLimit: 3, AcceptBefore: now.Add(time.Hour), ProjectEndsAt: now.Add(12 * time.Hour)}
		invite, err := storage.InvitePartner(ctx, owner.Session.Scope, space.ID, "invite", policy)
		if err != nil {
			t.Fatal(err)
		}
		link, err := storage.AcceptPartner(ctx, peer.Session.Scope, space.ID, invite.ID, invite.PolicyRev, "accept", policy.Scope, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, member := range []sessionResponse{owner, peer} {
			_, err = storage.ChangeSharedGrant(ctx, member.Session.Scope, link.ID, fmt.Sprintf("join-%d", member.Session.UserID), store.GrantChange{UserID: member.Session.UserID, Role: "member", ExpiresAt: policy.ProjectEndsAt})
			if err != nil {
				t.Fatal(err)
			}
		}
		newChannel := func(audience string) store.SharedChannel {
			var channel store.SharedChannel
			client.check(t, "POST", fmt.Sprintf("/v1/admin/partner-links/%d/channels", link.ID), adminA, map[string]string{"key": audience, "title": audience, "audience": audience, "history_from": "join"}, 201, &channel)
			return channel
		}
		channel, private := newChannel("shared"), newChannel("host")
		fixture.Channel = fmt.Sprintf("/v1/shared-channels/%d", channel.ID)
		fixture.Private = fmt.Sprintf("/v1/shared-channels/%d", private.ID)
		fixture.Buyer, fixture.Supplier = owner.Token, peer.Token
		for _, entry := range []struct{ root, body string }{{fixture.Channel, "旧版采购工单"}, {fixture.Private, "本方历史消息"}} {
			client.check(t, "POST", entry.root+"/messages", owner.Token, store.SharedMessageInput{ClientID: "legacy", Body: entry.body}, 201, nil)
		}
		connection := fmt.Sprintf("/v1/admin/shared-channels/%d/task-connection", channel.ID)
		var proposal store.SharedTaskConnection
		client.check(t, "POST", connection+"/propose", adminA, map[string]any{"queue": "procurement"}, 200, &proposal)
		client.check(t, "POST", connection+"/approve", adminB, map[string]uint64{"version": proposal.Version}, 200, &proposal)
		var task store.SharedTask
		client.check(t, "POST", fixture.Channel+"/messages/1/task", owner.Token, store.SharedTaskInput{RequestKey: "carry-forward", Version: proposal.Version, Title: "旧工单续办", AssigneeApp: peer.Session.AppID, DueDate: now.AddDate(0, 0, 2).Format(time.DateOnly)}, 202, &task)
		if task.Status != "queued" || task.ID == 0 {
			t.Fatal("old pending task missing")
		}
		fixture.Task = task.ID
		content, err := json.Marshal(fixture)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
		t.Logf("schema %d pending task %d", store.SchemaVersion, task.ID)
		return
	}
	if mode != "resume" || store.SchemaVersion != 24 {
		t.Fatal("resume requires V5 schema 24")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(content, &fixture); err != nil {
		t.Fatal(err)
	}
	var page store.SharedPage
	read := func() { client.check(t, "GET", fixture.Channel+"/threads/1", fixture.Supplier, nil, 200, &page) }
	read()
	if len(page.Items) != 1 || page.Items[0].Body != "旧版采购工单" || len(page.Tasks) != 1 || page.Tasks[0].ID != fixture.Task || page.Tasks[0].Status != "queued" {
		t.Fatal("old history or pending task changed")
	}
	client.check(t, "GET", fixture.Private+"/threads/1", fixture.Supplier, nil, 404, nil)
	client.check(t, "GET", fixture.Private+"/threads/1", fixture.Buyer, nil, 200, &page)
	if len(page.Items) != 1 || page.Items[0].Body != "本方历史消息" {
		t.Fatal("private history changed")
	}
	for attempt := 0; attempt < 2; attempt++ {
		if did, err := storage.DeliverNextSharedTask(ctx, queue); err != nil || !did {
			t.Fatalf("resume attempt %d: %v, %v", attempt, did, err)
		}
		if attempt == 0 {
			time.Sleep(1150 * time.Millisecond)
		}
	}
	read()
	_, creates := receiver.snapshot()
	if len(page.Tasks) != 1 || page.Tasks[0].ID != fixture.Task || page.Tasks[0].ExternalID == nil || *page.Tasks[0].ExternalID != "PO-1" || page.Tasks[0].Status != "accepted" || creates != 1 {
		t.Fatal("old task did not resume exactly once")
	}
	t.Logf("schema %d task %d resumed to PO-1 with one external create", store.SchemaVersion, fixture.Task)
}
