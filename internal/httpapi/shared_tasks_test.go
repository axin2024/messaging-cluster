package httpapi

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/axin2024/messaging-cluster/internal/demoui"
	"github.com/axin2024/messaging-cluster/internal/store"
)

func TestSharedTasksOnMySQL(t *testing.T) {
	dsn := testMySQLDSN(t)
	storage := syncTestStore(t, dsn)
	ctx := t.Context()
	token := strings.Repeat("queue-test-private-", 2)
	secret := strings.Repeat("callback-test-private-", 2)
	queueServer := newSharedTaskTestQueue(t, token)
	queue, err := NewTaskQueue(queueServer.URL, token, secret)
	if err != nil {
		t.Fatal(err)
	}
	blobs := attachmentTestStorage(t, t.TempDir())
	handler, err := NewWithTaskQueue(storage, nil, blobs, slog.Default(), queue)
	if err != nil {
		t.Fatal(err)
	}
	peerHandler, err := NewWithTaskQueue(storage, nil, blobs, slog.Default(), queue)
	if err != nil {
		t.Fatal(err)
	}
	host := identityFixture{handler: handler}
	peer := identityFixture{handler: peerHandler}
	tenantA, adminA := messageTestApp(t, storage)
	tenantB, adminB := messageTestApp(t, storage)
	tenantC, adminC := messageTestApp(t, storage)
	owner := messageTestUser(t, host, tenantA, adminA, "buyer")
	assignee := messageTestUser(t, peer, tenantB, adminB, "supplier")
	outsider := messageTestUser(t, peer, tenantC, adminC, "outsider")
	space, err := storage.CreateSpace(ctx, owner.Session.Scope, "field-work", "交付工单", "验收共享线程待办")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	scope := []string{"project:read", "thread:write"}
	offer := store.Offer{PeerTenant: tenantB, PeerApp: "dispatch", Scope: scope, SeatLimit: 3,
		AcceptBefore: now.Add(time.Hour), ProjectEndsAt: now.Add(2 * time.Hour)}
	invite, err := storage.InvitePartner(ctx, owner.Session.Scope, space.ID, "invite", offer)
	if err != nil {
		t.Fatal(err)
	}
	link, err := storage.AcceptPartner(ctx, assignee.Session.Scope, space.ID, invite.ID, invite.PolicyRev, "confirm", scope, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []store.Session{owner.Session, assignee.Session} {
		_, err = storage.ChangeSharedGrant(ctx, user.Scope, link.ID, fmt.Sprintf("member-%d", user.UserID),
			store.GrantChange{UserID: user.UserID, Role: "member", ExpiresAt: offer.ProjectEndsAt})
		if err != nil {
			t.Fatal(err)
		}
	}
	adminPath := fmt.Sprintf("/v1/admin/partner-links/%d", link.ID)
	var shared, private store.SharedChannel
	host.check(t, "POST", adminPath+"/channels", adminA, map[string]string{"key": "delivery", "title": "交付现场", "audience": "shared", "history_from": "join"}, 201, &shared)
	host.check(t, "POST", adminPath+"/channels", adminA, map[string]string{"key": "internal", "title": "内部复核", "audience": "host", "history_from": "join"}, 201, &private)
	root := fmt.Sprintf("/v1/shared-channels/%d", shared.ID)
	privatePath := fmt.Sprintf("/v1/shared-channels/%d", private.ID)
	connectionPath := fmt.Sprintf("/v1/admin/shared-channels/%d/task-connection", shared.ID)
	const attachmentBody = "visible approval evidence"
	file := createTestAttachment(t, host, owner.Token, "packing.txt", attachmentBody)
	upload := httptest.NewRequest("PUT", fmt.Sprintf("/v1/attachments/%d/content", file.ID), strings.NewReader(attachmentBody))
	upload.Header.Set("Authorization", "Bearer "+owner.Token)
	uploadResponse := httptest.NewRecorder()
	handler.ServeHTTP(uploadResponse, upload)
	if uploadResponse.Code != 200 {
		t.Fatalf("fixture attachment upload: %d %s", uploadResponse.Code, uploadResponse.Body)
	}
	host.check(t, "POST", root+"/messages", owner.Token, store.SharedMessageInput{ClientID: "original", Body: "现场日志不得默认外传", Attachments: []uint64{file.ID}}, 201, nil)
	host.check(t, "POST", privatePath+"/messages", owner.Token, store.SharedMessageInput{ClientID: "internal", Body: "内部凭证"}, 201, nil)
	var proposal store.SharedTaskConnection
	host.check(t, "POST", connectionPath+"/propose", adminA, map[string]any{"queue": "procurement", "allow_excerpt": true, "allow_attachments": true}, 200, &proposal)
	if !proposal.HostApproved || proposal.PeerApproved || proposal.Active {
		t.Fatalf("unilateral proposal activated: %+v", proposal)
	}
	peer.check(t, "GET", connectionPath, adminC, nil, 404, nil)
	taskPath := root + "/messages/1/task"
	input := store.SharedTaskInput{RequestKey: "replacement", Version: proposal.Version, Title: "确认补发", AssigneeApp: assignee.Session.AppID, DueDate: now.AddDate(0, 0, 2).Format(time.DateOnly)}
	host.check(t, "POST", taskPath, owner.Token, input, 409, nil)
	peer.check(t, "POST", connectionPath+"/approve", adminB, map[string]uint64{"version": proposal.Version}, 200, &proposal)
	if !proposal.Active {
		t.Fatal("second approval failed")
	}
	host.check(t, "POST", connectionPath+"/probe", adminA, map[string]uint64{"version": proposal.Version}, 200, nil)
	peer.check(t, "GET", privatePath+"/messages/1/task", assignee.Token, nil, 404, nil)
	peer.check(t, "POST", privatePath+"/messages/1/task", assignee.Token, input, 404, nil)
	peer.check(t, "POST", privatePath+"/messages/1/attachments/"+strconv.FormatUint(file.ID, 10)+"/grant", assignee.Token, nil, 404, nil)
	peer.check(t, "GET", root+"/threads/1", outsider.Token, nil, 404, nil)
	peer.check(t, "GET", adminPath+"/task-connections", adminC, nil, 200, nil)
	var preview store.SharedTaskSource
	host.check(t, "GET", taskPath, owner.Token, nil, 200, &preview)
	if preview.Root != 1 || !preview.Connection.Active || len(preview.Attachments) != 1 {
		t.Fatalf("invalid preview: %+v", preview)
	}
	var created, repeated store.SharedTask
	host.check(t, "POST", taskPath, owner.Token, input, 202, &created)
	host.check(t, "POST", taskPath, owner.Token, input, 202, &repeated)
	if created.ID != repeated.ID || created.Status != "queued" {
		t.Fatalf("replay duplicated task: %+v %+v", created, repeated)
	}
	secondKey := input
	secondKey.RequestKey = "implicit-duplicate"
	host.check(t, "POST", taskPath, owner.Token, secondKey, 409, nil)
	step := func() {
		t.Helper()
		if did, err := storage.DeliverNextSharedTask(ctx, queue); !did || err != nil {
			t.Fatalf("delivery step returned %v: %v", did, err)
		}
	}
	taskPage := func(api identityFixture, session sessionResponse, cursor string) store.SharedPage {
		t.Helper()
		var page store.SharedPage
		api.check(t, "GET", root+"/threads/1?cursor="+cursor, session.Token, nil, 200, &page)
		return page
	}
	step()
	checking := taskPage(peer, assignee, "")
	if len(checking.Tasks) != 1 || checking.Tasks[0].Status != "checking" {
		t.Fatalf("lost create response did not leave a pending receipt: %+v", checking.Tasks)
	}
	time.Sleep(1150 * time.Millisecond)
	step()
	accepted := taskPage(peer, assignee, checking.Next)
	if len(accepted.Items) != 0 || len(accepted.Tasks) != 1 || accepted.Tasks[0].Status != "accepted" ||
		accepted.Tasks[0].ExternalID == nil || *accepted.Tasks[0].ExternalID != "PO-1" {
		t.Fatalf("offline cursor lookup did not read one work order: %+v", accepted)
	}
	command, creates := queueServer.snapshot()
	want := store.ServiceTaskPayload{Title: input.Title, AssigneeApp: input.AssigneeApp, DueDate: input.DueDate}
	if creates != 1 || command.Payload == nil || !reflect.DeepEqual(*command.Payload, want) {
		t.Fatalf("unexpected outbound payload or create count %d: %+v", creates, command.Payload)
	}
	var dutyDraft store.Handover
	if os.Getenv("MESSAGING_DUTY_TEST") == "1" {
		for _, pair := range []struct {
			user  sessionResponse
			token string
		}{{owner, adminA}, {assignee, adminB}} {
			host.check(t, "POST", fmt.Sprintf("/v1/admin/shared-channels/%d/duty", shared.ID), pair.token,
				store.DutyShiftInput{Desk: "primary", UserID: pair.user.Session.UserID, Zone: "UTC", Starts: now.Add(-time.Hour), Ends: now.Add(time.Hour)}, 201, nil)
		}
		host.check(t, "POST", root+"/handovers", owner.Token, store.HandoverInput{RequestKey: "before-close", Next: assignee.Session.UserID,
			HandoverSelection: store.HandoverSelection{Tasks: []uint64{created.ID}}}, 201, &dutyDraft)
		hostHTTP := httptest.NewServer(demoui.Attach(handler))
		defer hostHTTP.Close()
		payload, _ := json.Marshal(map[string]any{"origin": hostHTTP.URL, "host_tenant": tenantA, "peer_tenant": tenantB, "password": messageTestPassword,
			"title": space.Title, "channel": shared.Title, "task": created.ID, "next": assignee.Session.UserID, "host_admin": adminA})
		browser := exec.CommandContext(ctx, "node", "../../scripts/test-duty-workbench.mjs")
		browser.Stdin = bytes.NewReader(payload)
		if result, err := browser.CombinedOutput(); err != nil {
			t.Fatalf("duty browser: %v\n%s", err, result)
		}
	}
	statusPath := fmt.Sprintf("%s/tasks/%d/status", root, created.ID)
	host.check(t, "PUT", statusPath, owner.Token, map[string]string{"status": "in_progress"}, 403, nil)
	peer.check(t, "PUT", statusPath, assignee.Token, map[string]string{"status": "in_progress"}, 200, nil)
	event := taskCallback{Channel: shared.ID, Version: proposal.Version, Operation: command.Operation,
		SharedTaskReceipt: store.SharedTaskReceipt{Found: true, ExternalID: "PO-1", Revision: 3, Status: "completed"}}
	postCallback := func(event taskCallback, signingSecret string, want int) {
		t.Helper()
		raw, _ := json.Marshal(event)
		stamp := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(signingSecret))
		mac.Write([]byte(stamp + "."))
		mac.Write(raw)
		req := httptest.NewRequest("POST", "/v1/integrations/shared-task-events", bytes.NewReader(raw))
		req.Header.Set("X-Task-Timestamp", stamp)
		req.Header.Set("X-Task-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("callback %d: %s", res.Code, res.Body.String())
		}
	}
	postCallback(event, "incorrect-signing-key", 401)
	postCallback(event, secret, 200)
	postCallback(event, secret, 200)
	old := event
	old.Revision, old.Status = 1, "accepted"
	postCallback(old, secret, 200)
	if readback := taskPage(peer, assignee, accepted.Next); len(readback.Tasks) != 1 || readback.Tasks[0].Status != "completed" {
		t.Fatalf("later cursor regressed from completion: %+v", readback)
	}
	host.check(t, "POST", root+"/messages", owner.Token, store.SharedMessageInput{ClientID: "browser", Body: "Browser sample goods check"}, 201, nil)
	if os.Getenv("MESSAGING_BROWSER_TEST") == "1" {
		hostHTTP := httptest.NewServer(demoui.Attach(handler))
		defer hostHTTP.Close()
		evidence := map[string]string{"origin": hostHTTP.URL, "host_tenant": tenantA, "peer_tenant": tenantB, "password": messageTestPassword,
			"host_admin": adminA, "title": space.Title, "channel": shared.Title, "link": strconv.FormatUint(link.ID, 10)}
		raw, _ := json.Marshal(evidence)
		browser := exec.CommandContext(ctx, "node", "../../scripts/test-shared-tasks.mjs")
		browser.Stdin = bytes.NewReader(raw)
		if result, err := browser.CombinedOutput(); err != nil {
			t.Fatalf("browser: %v\n%s", err, result)
		}
	}
	peer.check(t, "PUT", statusPath, assignee.Token, map[string]string{"status": "closed"}, 200, nil)
	if dutyDraft.ID != 0 {
		draftPath := fmt.Sprintf("%s/handovers/%d", root, dutyDraft.ID)
		host.check(t, "POST", draftPath+"/send", owner.Token, map[string]int{"revision": 1}, 409, nil)
		host.check(t, "POST", draftPath+"/refresh", owner.Token, map[string]int{"revision": 1}, 200, &dutyDraft)
		if dutyDraft.Revision != 2 || dutyDraft.Items[0].Status != "closed" || dutyDraft.Items[0].ChangedAt.IsZero() {
			t.Fatalf("refresh lost closure: %+v", dutyDraft)
		}
		host.check(t, "POST", draftPath+"/send", owner.Token, map[string]int{"revision": 2}, 200, nil)
		peer.check(t, "POST", draftPath+"/accept", assignee.Token, map[string]int{"revision": 2}, 200, nil)
	}
	input.RequestKey = "explicit-second"
	input.Excerpt = true
	input.Attachments = []uint64{file.ID}
	host.check(t, "POST", taskPath, owner.Token, input, 202, &repeated)
	if created.ID == repeated.ID {
		t.Fatal("closed task was not eligible for a new confirmation")
	}
	peer.check(t, "POST", connectionPath+"/revoke", adminB, map[string]uint64{"version": proposal.Version}, 200, &proposal)
	if proposal.Active || !proposal.Revoked {
		t.Fatalf("connection not revoked: %+v", proposal)
	}
	input.RequestKey = "after-revocation"
	host.check(t, "POST", taskPath, owner.Token, input, 409, nil)
	postCallback(event, secret, 409)
	if processed, err := storage.DeliverNextSharedTask(ctx, queue); processed || err != nil {
		t.Fatalf("revoked queue still delivered: %v %v", processed, err)
	}
	if final := taskPage(peer, assignee, ""); len(final.Tasks) != 2 || final.Tasks[0].Status != "cancelled" || final.Tasks[1].Status != "closed" {
		t.Fatalf("legitimate history or revoked queue changed: %+v", final.Tasks)
	}
	_, creates = queueServer.snapshot()
	if creates != 1 {
		t.Fatalf("got %d external creates", creates)
	}
	if dutyDraft.ID != 0 {
		grantPath := fmt.Sprintf("%s/messages/1/attachments/%d/grant", root, file.ID)
		grant := func() string {
			var pass struct{ Token string }
			peer.check(t, "POST", grantPath, assignee.Token, nil, 201, &pass)
			if pass.Token == "" {
				t.Fatal("empty download grant")
			}
			return pass.Token
		}
		download := func(pass string) *httptest.ResponseRecorder {
			req := httptest.NewRequest("GET", "/v1/shared-attachment-content", nil)
			req.Header.Set("Authorization", "Bearer "+assignee.Token)
			req.Header.Set("X-Attachment-Token", pass)
			res := httptest.NewRecorder()
			peerHandler.ServeHTTP(res, req)
			return res
		}
		if file := download(grant()); file.Code != 200 || file.Body.String() != attachmentBody {
			t.Fatal("valid download changed original bytes")
		}
		unused := grant()
		_, err := storage.ChangeSharedGrant(ctx, assignee.Session.Scope, link.ID, "ended-shift", store.GrantChange{UserID: assignee.Session.UserID, ExpectedVersion: 1, Revoke: true})
		if err != nil {
			t.Fatal(err)
		}
		if blocked := download(unused); blocked.Code != 404 || strings.Contains(blocked.Body.String(), attachmentBody) {
			t.Fatal("old attachment grant survived revocation")
		}
		peer.check(t, "POST", grantPath, assignee.Token, nil, 404, nil)
		host.check(t, "POST", grantPath, owner.Token, nil, 201, nil)
	}
	t.Logf("MSG-01–06: bilateral connection, task PO-1, one committed create after response loss, signed reorder/dedup, private access denied, old connection revoked with no writes.")
}

type taskCallback struct {
	Channel   uint64 `json:"channel_id"`
	Version   uint64 `json:"connection_version"`
	Operation string `json:"operation"`
	store.SharedTaskReceipt
}

type sharedTaskTestQueue struct {
	*httptest.Server
	mu      sync.Mutex
	receipt store.SharedTaskReceipt
	command store.SharedTaskCommand
	creates int
}

func (q *sharedTaskTestQueue) snapshot() (store.SharedTaskCommand, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.command, q.creates
}

func newSharedTaskTestQueue(t *testing.T, token string) *sharedTaskTestQueue {
	q := new(sharedTaskTestQueue)
	q.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", 401)
			return
		}
		var cmd store.SharedTaskCommand
		if json.NewDecoder(r.Body).Decode(&cmd) != nil || cmd.Queue != "procurement" {
			http.Error(w, "invalid request", 422)
			return
		}
		q.mu.Lock()
		defer q.mu.Unlock()
		switch r.URL.Path {
		case "/probe":
		case "/result":
		case "/create":
			if !q.receipt.Found {
				q.command = cmd
				q.creates++
				q.receipt = store.SharedTaskReceipt{Found: true, ExternalID: "PO-1", Revision: 1, Status: "accepted"}
				http.Error(w, "committed before response timeout", 503)
				return
			}
		case "/status":
			if cmd.Operation == q.command.Operation && cmd.Status != q.receipt.Status {
				q.receipt.Status = cmd.Status
				q.receipt.Revision++
			}
		default:
			http.Error(w, "not found", 404)
			return
		}
		result := store.SharedTaskReceipt{}
		if cmd.Operation != "" && cmd.Operation == q.command.Operation {
			result = q.receipt
		}
		write(w, 200, struct {
			taskCallback
			Queue string `json:"queue"`
		}{taskCallback{Channel: cmd.Channel, Version: cmd.Version, Operation: cmd.Operation, SharedTaskReceipt: result}, cmd.Queue})
	}))
	t.Cleanup(q.Server.Close)
	return q
}
