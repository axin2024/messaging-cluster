package httpapi

import (
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/axin2024/messaging-cluster/internal/store"
)

func TestDutyBulletinsOnMySQL(t *testing.T) {
	storage := syncTestStore(t, testMySQLDSN(t))
	handler, err := New(storage, nil, attachmentTestStorage(t, t.TempDir()), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	client := identityFixture{handler: handler}
	a, adminA := messageTestApp(t, storage)
	b, adminB := messageTestApp(t, storage)
	owner := messageTestUser(t, client, a, adminA, "buyer")
	peer := messageTestUser(t, client, b, adminB, "supplier")
	alternate := messageTestUser(t, client, a, adminA, "alternate")
	fourth := messageTestUser(t, client, b, adminB, "second")
	phone := messageTestLogin(t, client, a, "buyer", "mobile")
	ctx := t.Context()
	space, err := storage.CreateSpace(ctx, owner.Session.Scope, "duty", "交接班", "跨组织值守")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	policy := store.Offer{PeerTenant: b, PeerApp: "dispatch", Scope: []string{"project:read", "thread:write"}, SeatLimit: 4, AcceptBefore: now.Add(time.Hour), ProjectEndsAt: now.Add(24 * time.Hour)}
	invite, err := storage.InvitePartner(ctx, owner.Session.Scope, space.ID, "invite", policy)
	if err != nil {
		t.Fatal(err)
	}
	link, err := storage.AcceptPartner(ctx, peer.Session.Scope, space.ID, invite.ID, invite.PolicyRev, "confirm", policy.Scope, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []sessionResponse{owner, peer, alternate, fourth} {
		_, err = storage.ChangeSharedGrant(ctx, member.Session.Scope, link.ID, fmt.Sprintf("join-%d", member.Session.UserID),
			store.GrantChange{UserID: member.Session.UserID, Role: "member", ExpiresAt: policy.ProjectEndsAt})
		if err != nil {
			t.Fatal(err)
		}
	}
	var channel store.SharedChannel
	client.check(t, "POST", fmt.Sprintf("/v1/admin/partner-links/%d/channels", link.ID), adminA,
		map[string]string{"key": "handover", "title": "值班", "audience": "shared", "history_from": "join"}, 201, &channel)
	root := fmt.Sprintf("/v1/shared-channels/%d", channel.ID)
	roster := fmt.Sprintf("/v1/admin/shared-channels/%d/duty", channel.ID)
	plan := func(member sessionResponse, admin, desk, zone string) map[string]uint64 {
		location, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		in := store.DutyShiftInput{UserID: member.Session.UserID, Desk: desk, Zone: zone, Starts: now.Add(-time.Hour).In(location), Ends: now.Add(time.Hour).In(location)}
		var first, again map[string]uint64
		client.check(t, "POST", roster, admin, in, 201, &first)
		client.check(t, "POST", roster, admin, in, 201, &again)
		if first["id"] != again["id"] {
			t.Fatal("shift replay created a second shift")
		}
		return first
	}
	shift := plan(owner, adminA, "primary", "Asia/Shanghai")
	plan(peer, adminB, "primary", "America/New_York")
	var seats struct{ Items []store.DutySeat }
	client.check(t, "GET", root+"/duty", owner.Token, nil, 200, &seats)
	if len(seats.Items) != 2 {
		t.Fatalf("UTC overlap has %d recipients", len(seats.Items))
	}
	plan(alternate, adminA, "quality", "Asia/Shanghai")
	plan(fourth, adminB, "quality", "America/New_York")
	var own struct{ Items []store.DutyShift }
	client.check(t, "GET", roster, adminB, nil, 200, &own)
	if len(own.Items) != 2 || own.Items[0].UserID != peer.Session.UserID {
		t.Fatal("cross-tenant roster leak")
	}
	client.check(t, "POST", roster+fmt.Sprintf("/%d/delegations", shift["id"]), adminB, store.DutyShiftInput{UserID: peer.Session.UserID, Starts: now, Ends: now.Add(20 * time.Minute)}, 404, nil)
	users := []uint64{owner.Session.UserID, peer.Session.UserID, alternate.Session.UserID, fourth.Session.UserID}
	in := store.BulletinInput{RequestKey: "notice", Body: "核对凌晨到货", Recipients: users, Deadline: now.Add(time.Hour)}
	var first, next store.Bulletin
	client.check(t, "POST", root+"/bulletins", owner.Token, in, 201, &first)
	path := fmt.Sprintf("%s/bulletins/%d", root, first.ID)
	v1 := path + "/versions/1/"
	for _, member := range []sessionResponse{owner, phone} {
		client.check(t, "POST", v1+"delivered", member.Token, nil, 200, nil)
		client.check(t, "POST", v1+"open", member.Token, nil, 200, nil)
	}
	var report store.DutyReceiptReport
	client.check(t, "GET", v1+"receipts", owner.Token, nil, 200, &report)
	if report.Confirmed != 0 || len(report.Recipients) != 4 || report.Recipients[0].Devices != 2 {
		t.Fatalf("device/open counts: %+v", report)
	}
	for _, member := range []sessionResponse{phone, owner} {
		client.check(t, "POST", v1+"confirm", member.Token, nil, 200, nil)
	}
	in.Previous = 1
	in.RequestKey = "correction"
	in.Body = "到货时间更正"
	in.Deadline = time.Now().UTC().Add(3 * time.Second).Truncate(time.Microsecond)
	client.check(t, "POST", path+"/revisions", owner.Token, in, 201, &next)
	v2 := path + "/versions/2/"
	client.check(t, "GET", v2+"receipts", peer.Token, nil, 200, &report)
	if report.Confirmed != 0 || next.Version != 2 {
		t.Fatal("old receipt applied to correction")
	}
	for _, member := range []sessionResponse{owner, peer, alternate} {
		client.check(t, "POST", v2+"confirm", member.Token, nil, 200, nil)
	}
	client.check(t, "GET", v1+"receipts", peer.Token, nil, 200, &report)
	if report.Confirmed != 1 {
		t.Fatal("missing archived acknowledgement")
	}
	time.Sleep(time.Until(in.Deadline) + 100*time.Millisecond)
	for _, want := range []int64{1, 0} {
		got, err := storage.RemindOverdueDuty(ctx)
		if err != nil || got != want {
			t.Fatalf("reminders got %d %v want %d", got, err, want)
		}
	}
	client.check(t, "GET", v2+"receipts", peer.Token, nil, 200, &report)
	if report.OnTime != 3 || report.Confirmed != 3 {
		t.Fatalf("expected 3/4 on time: %+v", report)
	}
	var feed struct{ Items []store.BulletinEntry }
	client.check(t, "GET", root+"/bulletins", fourth.Token, nil, 200, &feed)
	if len(feed.Items) != 1 || !feed.Items[0].Escalated {
		t.Fatal("missing targeted reminder")
	}
	var hand store.Handover
	client.check(t, "POST", root+"/handovers", owner.Token, store.HandoverInput{RequestKey: "night", Next: fourth.Session.UserID, HandoverSelection: store.HandoverSelection{Bulletins: []uint64{first.ID}}}, 201, &hand)
	hpath := fmt.Sprintf("%s/handovers/%d", root, hand.ID)
	client.check(t, "GET", hpath, fourth.Token, nil, 404, nil)
	client.check(t, "POST", hpath+"/send", owner.Token, map[string]int{"revision": 1}, 200, &hand)
	if len(hand.Signatures) != 1 || hand.State != "sent" {
		t.Fatalf("sender signature %+v", hand)
	}
	secondDevice := messageTestLogin(t, client, b, "second", "reconnected")
	var group sync.WaitGroup
	for _, device := range []sessionResponse{fourth, secondDevice} {
		group.Add(1)
		go func() {
			defer group.Done()
			client.check(t, "POST", hpath+"/accept", device.Token, map[string]int{"revision": 1}, 200, nil)
		}()
	}
	group.Wait()
	client.check(t, "GET", hpath, fourth.Token, nil, 200, &hand)
	if len(hand.Signatures) != 2 || hand.State != "accepted" || hand.Signatures[0].Hash != hand.Signatures[1].Hash {
		t.Fatalf("duplicate accept %+v", hand)
	}
	query := url.Values{"start": {now.Add(-time.Hour).Format(time.RFC3339)}, "end": {now.Add(time.Hour).Format(time.RFC3339)}, "download": {"1"}}
	var summary store.DutyReport
	client.check(t, "GET", root+"/duty-report?"+query.Encode(), fourth.Token, nil, 200, &summary)
	if len(summary.Bulletins) != 2 || summary.Bulletins[1].Seats != 2 || summary.Bulletins[1].OnTime != 1 || len(summary.Signatures) != 2 {
		t.Fatalf("organization report: %+v", summary)
	}
	_, err = storage.ChangeSharedGrant(ctx, peer.Session.Scope, link.ID, "leave-shift", store.GrantChange{UserID: fourth.Session.UserID, ExpectedVersion: 1, Revoke: true})
	if err != nil {
		t.Fatal(err)
	}
	client.check(t, "GET", root+"/bulletins", fourth.Token, nil, 404, nil)
	client.check(t, "GET", root+"/duty-report?"+query.Encode(), fourth.Token, nil, 404, nil)
	client.check(t, "GET", v2+"receipts", owner.Token, nil, 200, &report)
	if !report.Recipients[len(report.Recipients)-1].Revoked {
		t.Fatalf("recipient revocation absent: %+v", report)
	}
	client.check(t, "POST", v2+"withdraw", owner.Token, nil, 200, nil)
	client.check(t, "POST", v2+"confirm", peer.Token, nil, 409, nil)
	delegate := store.DutyShiftInput{UserID: alternate.Session.UserID, Starts: now, Ends: now.Add(20 * time.Minute)}
	client.check(t, "POST", roster+fmt.Sprintf("/%d/delegations", shift["id"]), adminA, delegate, 201, nil)
	client.check(t, "GET", root+"/duty", owner.Token, nil, 200, &seats)
	if len(seats.Items) != 2 {
		t.Fatal("two desks assigned to the same delegate must count as one recipient")
	}
	for _, seat := range seats.Items {
		if seat.UserID != alternate.Session.UserID && seat.UserID != peer.Session.UserID {
			t.Fatal("ended duty still receives notices")
		}
	}
}
