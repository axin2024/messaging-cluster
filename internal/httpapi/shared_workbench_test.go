package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/axin2024/messaging-cluster/internal/demoui"
	"github.com/axin2024/messaging-cluster/internal/store"
)

func TestSharedWorkbenchOnMySQL(t *testing.T) {
	if os.Getenv("MESSAGING_BROWSER_TEST") != "1" {
		t.Skip("set MESSAGING_BROWSER_TEST=1 to run the real browser workbench acceptance")
	}
	for _, width := range []int{1280, 390} {
		t.Run(strconv.Itoa(width), func(t *testing.T) { checkSharedWorkbench(t, width) })
	}
}

func checkSharedWorkbench(t *testing.T, width int) {
	dsn := testMySQLDSN(t)
	storage := syncTestStore(t, dsn)
	dir := t.TempDir()
	tag := strconv.Itoa(width)
	hostGateway := gatewayTestServerWithMedia(t, storage, "workbench-host-"+tag, attachmentTestStorage(t, dir))
	peerGateway := gatewayTestServerWithMedia(t, storage, "workbench-peer-"+tag, attachmentTestStorage(t, dir))
	hostHTTP := httptest.NewServer(demoui.Attach(hostGateway.Config.Handler))
	t.Cleanup(hostHTTP.Close)
	peerHTTP := httptest.NewServer(demoui.Attach(peerGateway.Config.Handler))
	t.Cleanup(peerHTTP.Close)
	buyerTenant, buyerAdmin := messageTestApp(t, storage)
	supplierTenant, supplierAdmin := messageTestApp(t, storage)
	if err := storage.SetTenantSendLimit(t.Context(), buyerTenant, 80); err != nil {
		t.Fatal(err)
	}
	f := identityFixture{handler: hostGateway.Config.Handler}
	buyer := messageTestUser(t, f, buyerTenant, buyerAdmin, "buyer")
	supplier := messageTestUser(t, f, supplierTenant, supplierAdmin, "supplier")
	otherBuyer := messageTestUser(t, f, supplierTenant, supplierAdmin, "buyer")
	receiver := messageTestUser(t, f, buyerTenant, buyerAdmin, "receiver")
	for _, target := range []struct{ origin, tenant, admin string }{
		{hostGateway.URL, buyerTenant, buyerAdmin}, {peerGateway.URL, supplierTenant, supplierAdmin},
	} {
		user := messageTestUser(t, f, target.tenant, target.admin, "diagnostic")
		socket, _ := dialGateway(t, target.origin, user.Token, "")
		go func() {
			for {
				if _, _, err := socket.Read(t.Context()); err != nil {
					return
				}
			}
		}()
	}
	var group store.Conversation
	f.check(t, "POST", "/v1/conversations/group", buyer.Token, map[string]string{
		"title": "阅读位置样例", "history_policy": "since_join",
	}, http.StatusCreated, &group)
	groupPath := fmt.Sprintf("/v1/conversations/%d", group.ID)
	f.check(t, "PUT", fmt.Sprintf("%s/members/%d", groupPath, receiver.Session.UserID), buyer.Token,
		map[string]string{"role": "member"}, http.StatusOK, nil)
	for seq := 1; seq <= 2; seq++ {
		f.check(t, "POST", groupPath+"/messages", buyer.Token, syncTestMessage(seq), http.StatusCreated, nil)
	}
	var activityGroup store.Conversation
	f.check(t, "POST", "/v1/conversations/group", buyer.Token, map[string]string{
		"title": "活动排序样例", "history_policy": "since_join",
	}, http.StatusCreated, &activityGroup)
	f.check(t, "PUT", fmt.Sprintf("/v1/conversations/%d/members/%d", activityGroup.ID, receiver.Session.UserID), buyer.Token,
		map[string]string{"role": "member"}, http.StatusOK, nil)
	input, err := json.Marshal(map[string]any{
		"host_origin": hostHTTP.URL, "peer_origin": peerHTTP.URL, "password": messageTestPassword,
		"host_tenant": buyerTenant, "host_admin": buyerAdmin, "host_user": buyer.Session.UserID,
		"peer_tenant": supplierTenant, "peer_admin": supplierAdmin, "peer_user": supplier.Session.UserID,
		"other_buyer": otherBuyer.Session.UserID, "width": width,
		"read_group": group.ID, "read_sender": buyer.Token, "activity_group": activityGroup.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	timeout := 90 * time.Second
	if width == 1280 && os.Getenv("V3_QA_DIR") != "" && os.Getenv("MESSAGING_BROWSER_EVIDENCE") != "" {
		timeout = 150 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, "node", "../../scripts/test-shared-workbench.mjs")
	command.Stdin = bytes.NewReader(input)
	output, err := command.Output()
	if err != nil {
		if failure, ok := err.(*exec.ExitError); ok {
			t.Fatalf("browser workbench: %v\n%s", err, failure.Stderr)
		}
		t.Fatal(err)
	}
	var browser struct {
		Link                uint64 `json:"link_id"`
		Channel             uint64 `json:"channel_id"`
		Seq                 uint64 `json:"seq"`
		Epoch               uint64 `json:"grant_epoch"`
		RevokeResponse      int64  `json:"revoke_confirmed_ms"`
		AttachmentSent      int64  `json:"attachment_sent_ms"`
		SearchSent          int64  `json:"search_sent_ms"`
		ReconnectSent       int64  `json:"reconnect_sent_ms"`
		AuthorizationsSeen  int    `json:"device_authorizations"`
		SessionScopes       int    `json:"session_scopes_verified"`
		SharedRead          uint64 `json:"shared_read_before_phone_sync"`
		DeviceSync          uint64 `json:"phone_sync_before_reconnect"`
		RetractedAttachment uint64 `json:"retracted_attachment_seq"`
		InboxOverview       bool   `json:"inbox_overview_verified"`
		ClosureEpoch        uint64 `json:"closure_epoch"`
		ArchiveDigest       string `json:"archive_digest"`
		RefreshedChannel    uint64 `json:"refreshed_channel"`
		Thread              struct {
			Root        uint64 `json:"root"`
			Delivered   uint64 `json:"delivered"`
			FirstUnread uint64 `json:"first_unread"`
			Withdrawn   uint64 `json:"withdrawn"`
			Audience    string `json:"audience"`
		} `json:"shared_thread"`
	}
	if err = json.Unmarshal(output, &browser); err != nil || browser.Link == 0 || browser.Channel == 0 || browser.Seq == 0 ||
		browser.AuthorizationsSeen != 3 || browser.SessionScopes != 2 || browser.SharedRead != 3 || browser.DeviceSync != 2 ||
		browser.RetractedAttachment != 4 || !browser.InboxOverview ||
		browser.ClosureEpoch < 2 || len(browser.ArchiveDigest) != 64 || browser.RefreshedChannel == 0 ||
		browser.Thread.Root != browser.Seq || browser.Thread.Delivered <= browser.Thread.Root ||
		browser.Thread.FirstUnread <= browser.Thread.Delivered || browser.Thread.Withdrawn <= browser.Thread.FirstUnread ||
		browser.Thread.Audience != "partner" {
		t.Fatalf("invalid browser evidence: %s, %v", output, err)
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var revokedMicros int64
	var epoch uint64
	var indexed, tickets, downloads int
	err = db.QueryRowContext(t.Context(), `SELECT TIMESTAMPDIFF(MICROSECOND,'1970-01-01 00:00:00',g.revoked_at),l.grant_epoch,
		(SELECT COUNT(*) FROM shared_search_index i WHERE i.channel_id=? AND i.seq=?),
		(SELECT COUNT(*) FROM shared_attachment_grants p WHERE p.channel_id=? AND p.seq=? AND p.expires_at>UTC_TIMESTAMP(6)),
		(SELECT COUNT(*) FROM shared_attachment_access a WHERE a.channel_id=? AND a.seq=?)
		FROM shared_grants g JOIN partner_links l ON l.id=g.link_id WHERE l.id=? AND g.user_id=?`,
		browser.Channel, browser.Seq, browser.Channel, browser.Seq, browser.Channel, browser.Seq, browser.Link, supplier.Session.UserID).
		Scan(&revokedMicros, &epoch, &indexed, &tickets, &downloads)
	if err != nil || epoch != browser.Epoch || indexed != 1 || tickets != 1 || downloads != 0 {
		t.Fatalf("browser A13 database evidence mismatch: epoch=%d index=%d live_tickets=%d authorized_downloads=%d error=%v", epoch, indexed, tickets, downloads, err)
	}
	revokedAt := time.UnixMicro(revokedMicros).UTC()
	if revokedAt.UnixMilli() > browser.RevokeResponse || browser.RevokeResponse > browser.AttachmentSent || browser.RevokeResponse > browser.SearchSent ||
		browser.RevokeResponse > browser.ReconnectSent {
		t.Fatalf("A13 requests did not start after committed revoke (%s): %s", revokedAt.Format(time.RFC3339Nano), output)
	}
	t.Logf("workbench A13 browser=%s mysql_revoked_at=%s indexed=%d live_tickets=%d download_receipts=%d",
		bytes.TrimSpace(output), revokedAt.Format(time.RFC3339Nano), indexed, tickets, downloads)
}
