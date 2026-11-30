import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const { chromium } = require(process.env.MESSAGING_PLAYWRIGHT_MODULE || "playwright");
const chunks = [];
for await (const chunk of process.stdin) chunks.push(chunk);
const fixture = JSON.parse(Buffer.concat(chunks).toString());

const browser = await chromium.launch({ executablePath: process.env.MESSAGING_BROWSER_BIN || undefined });
const message = "procurement browser evidence";
const filename = "spec-browser.txt";
const width = fixture.width || 1280;

async function capture(page, name) {
  const directory = process.env.MESSAGING_BROWSER_EVIDENCE;
  if (directory) await page.screenshot({ path: join(directory, `${name}-${width}.png`), fullPage: true });
}

async function keyboard(page, control, key) {
  await control.waitFor();
  for (let index = 0; index < 100; index++) {
    if (await control.evaluate(node => node === document.activeElement)) {
      if (key) await page.keyboard.press(key);
      return;
    }
    await page.keyboard.press("Tab");
  }
  assert.fail("The action could not be reached by Tab.");
}

async function type(page, control, value) {
  await keyboard(page, control);
  await page.keyboard.press("ControlOrMeta+A");
  await page.keyboard.insertText(String(value));
}

function responseFor(page, method, path) {
  return page.waitForResponse((response) => {
    const pathname = new URL(response.url()).pathname;
    return response.request().method() === method && (typeof path === "string" ? pathname === path : path.test(pathname));
  });
}

async function interact(page, method, path, status, action) {
  const [response] = await Promise.all([responseFor(page, method, path), action()]);
  assert.equal(response.status(), status, `${method} ${new URL(response.url()).pathname}`);
  return response;
}

async function workbench(origin) {
  const page = await browser.newPage({ acceptDownloads: true, viewport: { width, height: 840 } });
  page.setDefaultTimeout(8000);
  await page.goto(`${origin}/demo/project.html`);
  return page;
}

async function fields(page, form, values) {
  for (const [name, value] of Object.entries(values)) await type(page, page.locator(`${form} [name=${name}]`), value);
}

async function ordinaryPage(origin) {
  const page = await browser.newPage({viewport: {width, height: 840}});
  page.setDefaultTimeout(8000);
  await page.goto(`${origin}/demo/`);
  return page;
}

async function loginOrdinary(page, tenant, username, deviceKey) {
  await fields(page, "#login-form", {tenant, app: "dispatch", username, device_key: deviceKey, password: fixture.password});
  const response = await interact(page, "POST", "/v1/sessions", 201,
    () => keyboard(page, page.locator("#login-form button[type=submit]"), "Enter"));
  return response.json();
}

async function checkDeviceScopes() {
  const page = await ordinaryPage(fixture.host_origin);
  try {
    const account = page.locator("#accounts");
    const loginButton = page.locator("#login-form button[type=submit]");
    const login = async (tenant, deviceKey, userID) => {
      const {session, token} = await loginOrdinary(page, tenant, "buyer", deviceKey);
      const confirmed = await page.request.get(`${fixture.host_origin}/v1/me`, {headers: {Authorization: `Bearer ${token}`}});
      assert.equal(confirmed.status(), 200);
      assert.deepEqual(await confirmed.json(), session);
      assert.equal(session.user_id, userID);
      assert.equal(session.device_key, deviceKey);
      await account.waitFor();
      assert.deepEqual(await account.locator("dt").allTextContents(), ["租户", "应用", "账号", "设备"]);
      assert.deepEqual(await account.locator("dd").allTextContents(), [
        `${tenant} · #${session.tenant_id}`, `dispatch · #${session.app_id}`,
        `buyer · 用户 ${userID}`, `${deviceKey} · #${session.device_id}`,
      ]);
      assert.ok(await account.evaluate((node) => node.scrollWidth <= node.clientWidth));
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      return session;
    };
    const first = await login(fixture.host_tenant, "scope-desk", fixture.host_user);
    await capture(page, "session-scope-first");
    await interact(page, "DELETE", `/v1/devices/${first.device_id}`, 204,
      () => keyboard(page, page.locator("#logout"), "Enter"));
    await account.waitFor({state: "hidden"});
    assert.equal(await account.locator("dt").count(), 0);
    await fields(page, "#login-form", {password: "incorrect-fixture-password"});
    await interact(page, "POST", "/v1/sessions", 401, () => keyboard(page, loginButton, "Enter"));
    assert.equal(await account.locator("dd").count(), 0);
    const second = await login(fixture.peer_tenant, "scope-phone", fixture.other_buyer);
    for (const field of ["tenant_id", "app_id", "user_id", "device_id"]) assert.notEqual(second[field], first[field]);
    await capture(page, "session-scope-switched");
    return 2;
  } finally {
    await page.context().close();
  }
}

async function checkConnectionState() {
  const page = await ordinaryPage(fixture.host_origin);
  const status = page.locator("#connection");
  const reload = page.locator("#reload");
  let rejectSocket = false;
  let rejected = 0;
  await page.routeWebSocket("**/v1/gateway", (route) => {
    if (rejectSocket) {
      rejected++;
      route.close({code: 1013, reason: "Test gateway unavailable"});
    } else {
      route.connectToServer();
    }
  });
  try {
    await loginOrdinary(page, fixture.host_tenant, "receiver", "connection-state");
    await page.locator("#connection[data-state=on]").waitFor();
    const online = await status.textContent();
    assert.match(online, /^实时在线 · .+ · 连接代数 \d+$/);
    await keyboard(page, page.locator("#rooms").getByRole("button", {name: /阅读位置样例/}), "Enter");
    await page.locator("#messages li .message-meta").nth(1).waitFor();
    assert.equal(await status.textContent(), online);
    await capture(page, "connection-online");

    await page.context().setOffline(true);
    await page.getByText("网络已断开，等待重新连接", {exact: true}).waitFor();
    await capture(page, "connection-offline");
    rejectSocket = true;
    await page.context().setOffline(false);
    await page.getByText("网络已恢复，可以重新连接", {exact: true}).waitFor();
    await keyboard(page, reload, "Enter");
    await page.getByText("实时连接暂不可用，已按需同步", {exact: true}).waitFor();
    assert.equal(rejected, 1);
    assert.equal(await page.locator("#messages li .message-meta").count(), 2);
    assert.equal(await reload.textContent(), "重新连接");
    await capture(page, "connection-degraded");

    rejectSocket = false;
    await keyboard(page, reload, "Enter");
    await page.locator("#connection[data-state=on]").waitFor();
    const restored = await status.textContent();
    assert.match(restored, /^实时在线 · .+ · 连接代数 \d+$/);
    assert.ok(Number(restored.split(" ").at(-1)) > Number(online.split(" ").at(-1)));
    assert.equal(await page.locator("#messages li .message-meta").count(), 2);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await capture(page, "connection-restored");
    return rejected;
  } finally {
    await page.context().close();
  }
}

async function checkReadPositions() {
  const [desktop, phone] = await Promise.all([ordinaryPage(fixture.host_origin), ordinaryPage(fixture.peer_origin)]);
  const conversation = `/v1/conversations/${fixture.read_group}`;
  try {
    const [deskSession, phoneSession] = await Promise.all([
      loginOrdinary(desktop, fixture.host_tenant, "receiver", "reading-desktop"),
      loginOrdinary(phone, fixture.host_tenant, "receiver", "reading-phone"),
    ]);
    assert.equal(deskSession.session.user_id, phoneSession.session.user_id);
    assert.notEqual(deskSession.session.device_id, phoneSession.session.device_id);
    for (const [page, receipt] of [[desktop, deskSession], [phone, phoneSession]]) {
      await keyboard(page, page.locator("#rooms").getByRole("button", {name: /阅读位置样例/}), "Enter");
      await page.getByText("会话已读 尚无记录 · 同账号设备共享 · 未读 2 条", {exact: true}).waitFor();
      await page.getByText(`本设备同步 至 #2 · ${receipt.session.device_key}`, {exact: true}).waitFor();
    }
    await capture(phone, "read-phone-before-reconnect");
    await phone.context().setOffline(true);
    const sent = await desktop.request.post(`${fixture.host_origin}${conversation}/messages`, {
      headers: {Authorization: `Bearer ${fixture.read_sender}`}, data: {client_id: "read-browser-third", body: "第三条样例消息"},
    });
    assert.equal(sent.status(), 201);
    await desktop.locator("#reload").click();
    await desktop.getByText("本设备同步 至 #3 · reading-desktop", {exact: true}).waitFor();
    await desktop.getByText("会话已读 尚无记录 · 同账号设备共享 · 未读 3 条", {exact: true}).waitFor();
    const mark = desktop.locator("#mark-read");
    await interact(desktop, "PUT", conversation + "/read", 200, () => keyboard(desktop, mark, "Enter"));
    await desktop.getByText("会话已读 至 #3 · 同账号设备共享 · 未读 0 条", {exact: true}).waitFor();
    await desktop.waitForFunction(() => document.getElementById("mark-read").disabled);
    const inbox = await desktop.request.get(`${fixture.peer_origin}/v1/inbox`, {headers: {Authorization: `Bearer ${phoneSession.token}`}});
    assert.equal(inbox.status(), 200);
    const offlinePhone = (await inbox.json()).items.find(row => row.conversation_id === fixture.read_group);
    assert.deepEqual([offlinePhone.read_seq, offlinePhone.sync_seq], [3, 2]);
    await capture(desktop, "read-desktop-after-mark");
    await phone.context().setOffline(false);
    await phone.locator("#reload").click();
    await phone.getByText("本设备同步 至 #3 · reading-phone", {exact: true}).waitFor();
    await phone.getByText("会话已读 至 #3 · 同账号设备共享 · 未读 0 条", {exact: true}).waitFor();
    assert.ok(await phone.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await capture(phone, "read-phone-after-reconnect");
    return offlinePhone;
  } finally {
    await Promise.all([desktop.context().close(), phone.context().close()]);
  }
}

async function checkAttachmentRetraction() {
  const [sender, receiver] = await Promise.all([ordinaryPage(fixture.host_origin), ordinaryPage(fixture.peer_origin)]);
  const messages = `/v1/conversations/${fixture.read_group}/messages`;
  const attachmentBody = "有附件的交接消息";
  const attachmentContent = "Synthetic handoff file";
  const textBody = "仅文字的交接消息";
  const row = (page, seq) => page.locator("#messages li").filter({has: page.locator(".message-meta", {hasText: new RegExp(`^#${seq} ·`)})});
  try {
    const [, {token}] = await Promise.all([
      loginOrdinary(sender, fixture.host_tenant, "buyer", "media-sender"),
      loginOrdinary(receiver, fixture.host_tenant, "receiver", "media-receiver"),
    ]);
    for (const page of [sender, receiver]) {
      await keyboard(page, page.locator("#rooms").getByRole("button", {name: /阅读位置样例/}), "Enter");
      await page.locator("#connection[data-state=on]").waitFor();
    }
    await type(sender, sender.locator("#body"), attachmentBody);
    await sender.locator("#composer input[type=file]").setInputFiles({
      name: "handoff.txt", mimeType: "text/plain", buffer: Buffer.from(attachmentContent),
    });
    const media = await interact(sender, "POST", messages, 201, () => keyboard(sender, sender.locator("#send"), "Enter"));
    const {message: {seq, attachment_ids: [attachment]}} = await media.json();
    await row(receiver, seq).getByText(attachmentBody, {exact: true}).waitFor();
    await row(receiver, seq).getByRole("button", {name: `下载附件 ${attachment}`}).waitFor();
    const grantPath = `${fixture.peer_origin}${messages}/${seq}/attachments/${attachment}/grants`;
    const grant = await receiver.request.post(grantPath, {headers: {Authorization: `Bearer ${token}`}});
    assert.equal(grant.status(), 201);
    const download = () => receiver.request.get(`${fixture.host_origin}/v1/attachment-content`, {
      headers: {Authorization: `Attachment ${downloadToken}`},
    });
    const {token: downloadToken} = await grant.json();
    assert.equal(await (await download()).text(), attachmentContent);
    await type(sender, sender.locator("#body"), textBody);
    const text = await interact(sender, "POST", messages, 201, () => keyboard(sender, sender.locator("#send"), "Enter"));
    const {message: {seq: textSeq}} = await text.json();
    assert.equal(textSeq, seq + 1);
    await row(receiver, textSeq).getByText(textBody, {exact: true}).waitFor();
    for (const target of [seq, textSeq]) {
      const retract = row(sender, target).getByRole("button", {name: "撤回", exact: true});
      await interact(sender, "DELETE", `${messages}/${target}`, 200, () => keyboard(sender, retract, "Enter"));
    }
    for (const page of [sender, receiver]) {
      await row(page, seq).getByText("消息及附件已撤回", {exact: true}).waitFor();
      await row(page, textSeq).getByText("消息已撤回", {exact: true}).waitFor();
      assert.equal(await row(page, seq).getByRole("button").count(), 0);
      assert.equal(await row(page, seq).getByText(attachmentBody).count(), 0);
    }
    assert.equal((await download()).status(), 404);
    assert.equal((await receiver.request.post(grantPath, {headers: {Authorization: `Bearer ${token}`}})).status(), 404);
    await capture(receiver, "attachment-retracted");
    return seq;
  } finally {
    await Promise.all([sender.context().close(), receiver.context().close()]);
  }
}

async function checkInboxOverview() {
  const page = await ordinaryPage(fixture.peer_origin);
  const list = page.getByRole("list", {name: "会话列表"});
  const reading = list.getByRole("button", {name: /阅读位置样例/});
  const activity = list.getByRole("button", {name: /活动排序样例/});
  const path = `/v1/conversations/${fixture.activity_group}`;
  const send = async (group, clientID, note) => {
    const response = await page.request.post(`${fixture.host_origin}/v1/conversations/${group}/messages`, {
      headers: {Authorization: `Bearer ${fixture.read_sender}`}, data: {client_id: clientID, body: note},
    });
    assert.equal(response.status(), 201, await response.text());
  };
  const expectFirst = async (title) => {
    await list.getByRole("button").first().and(list.getByRole("button", {name: new RegExp(title)})).waitFor();
  };
  try {
    await loginOrdinary(page, fixture.host_tenant, "receiver", "inbox-activity");
    await page.locator("#connection[data-state=on]").waitFor();
    await activity.getByText("无未读", {exact: true}).waitFor();
    await expectFirst("阅读位置样例");
    await send(fixture.activity_group, "inbox-stock-arrived", "库存交接到货");
    await activity.getByText("有未读", {exact: true}).waitFor();
    await expectFirst("活动排序样例");
    await keyboard(page, activity, "Enter");
    const mute = page.getByRole("button", {name: "会话静音"});
    await interact(page, "PUT", `${path}/mute`, 200, () => keyboard(page, mute, "Enter"));
    await activity.getByText("已静音", {exact: true}).waitFor();
    await activity.getByText("有未读", {exact: true}).waitFor();
    assert.equal(await mute.getAttribute("aria-pressed"), "true");
    assert.ok(await activity.evaluate(node => node.getBoundingClientRect().top >= node.closest("ul").getBoundingClientRect().top));
    await capture(page, "inbox-muted-unread");
    await interact(page, "PUT", `${path}/read`, 200, () => keyboard(page, page.locator("#mark-read"), "Enter"));
    await activity.getByText("无未读", {exact: true}).waitFor();
    await activity.getByText("已静音", {exact: true}).waitFor();
    await send(fixture.read_group, "inbox-shift-arrived", "换班交接到货");
    await reading.getByText("有未读", {exact: true}).waitFor();
    await expectFirst("阅读位置样例");
    await capture(page, "inbox-latest-activity");
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    return true;
  } finally {
    await page.context().close();
  }
}

async function adminPage(origin, token) {
  const page = await workbench(origin);
  await keyboard(page, page.locator("#admin-mode"), "Enter");
  await fields(page, "#admin-login", { token });
  await keyboard(page, page.locator("#admin-login button"), "Enter");
  await page.locator("#admin-workspace").waitFor();
  return page;
}

async function grant(page, linkID, user) {
  await fields(page, "#change-grant", { user, version: 0 });
  const response = await interact(page, "POST", `/v1/admin/partner-links/${linkID}/grants`, 200,
    () => keyboard(page, page.locator("#change-grant button[value=grant]"), "Enter"));
  await page.locator("#grant-proof").getByText(/已授权/).waitFor();
  return response.json();
}

async function checkSeatExpiry(peer, linkID) {
  const path = `/v1/admin/partner-links/${linkID}/grants`;
  const expires = new Date(Date.now() + 8000).toISOString();
  const activated = await peer.request.post(new URL(path, peer.url()).href, {
    headers: {Authorization: `Bearer ${fixture.peer_admin}`, "Idempotency-Key": "workbench-expiring-seat"},
    data: {user_id: fixture.peer_user, expected_version: 0, duty_role: "supplier", expires_at: expires},
  });
  assert.equal(activated.status(), 200, await activated.text());
  const receipt = await activated.json();
  assert.equal(receipt.active_seats, 1);
  const seats = peer.locator("#admin-grants");
  const review = async (active) => {
    const result = await interact(peer, "GET", path, 200, () => keyboard(peer, peer.locator("#admin-refresh"), "Enter"));
    const seat = (await result.json()).items.find((entry) => entry.user_id === fixture.peer_user);
    assert.ok(seat);
    assert.equal(seat.active, Boolean(active));
    assert.equal(Date.parse(seat.expires_at), Date.parse(expires));
    await seats.getByText(`当前列表有效 ${active} 项 · 合作方席位上限 5`, {exact: true}).waitFor();
    const row = seats.getByRole("button", {name: new RegExp(`用户 ${fixture.peer_user} · ${active ? "有效" : "失效"}`)});
    await row.getByText(`${fixture.peer_tenant}/dispatch · 职责 supplier · 到期`, {exact: false}).waitFor();
    assert.equal(await row.locator("time").getAttribute("datetime"), seat.expires_at);
    await capture(peer, active ? "seat-before-expiry" : "seat-after-expiry");
  };
  await review(1);
  await new Promise(resolve => setTimeout(resolve, Math.max(0, Date.parse(expires) - Date.now() + 250)));
  await review(0);
  return {active_before: receipt.active_seats, active_after: 0, expires_at: expires};
}

async function memberPage(origin, tenant, username, deviceKey) {
  const page = await workbench(origin);
  await chooseChannel(page, tenant, username, deviceKey);
  return page;
}

async function chooseChannel(page, tenant, username, deviceKey) {
  await fields(page, "#member-login", { tenant, username, device_key: deviceKey, password: fixture.password });
  await keyboard(page, page.locator("#member-login button"), "Enter");
  await keyboard(page, page.locator("#member-links button"), "Enter");
  await keyboard(page, page.locator("#member-channels").getByRole("button", { name: "到货规格 · 共享", exact: true }), "Enter");
  await page.locator("#timeline li").first().waitFor();
}

async function sendText(page, path, text) {
  await page.locator("#message-body").fill(text);
  const response = await interact(page, "POST", path, 201, () => page.locator("#compose button[type=submit]").click());
  await page.locator("#timeline").getByText(text, { exact: true }).waitFor();
  return (await response.json()).seq;
}

async function checkSharedThread(buyer, supplier, messagePath, root, linkID, channelID) {
  const channelPath = `/v1/shared-channels/${channelID}`;
  const threadPath = `${channelPath}/threads/${root}`;
  const row = (page, seq) => page.locator(`#thread-messages [data-seq="${seq}"]`);
  const open = (page) => keyboard(page, page.locator(`#timeline [data-seq="${root}"]`).getByRole("button", {name: "打开讨论"}), "Enter");
  await buyer.route(url => url.pathname === threadPath, route => {
    const url = new URL(route.request().url());
    url.searchParams.set("limit", "2");
    return route.continue({url: url.href});
  });
  await open(buyer);
  await row(buyer, root).getByText("已送达", {exact: true}).waitFor();
  await buyer.locator("#mention-controls summary").click();
  await buyer.locator("#compose [name=mention_side]").selectOption("partner");
  const preview = await interact(buyer, "GET", `${channelPath}/mention-candidates`, 200,
    () => keyboard(buyer, buyer.locator("#preview-mentions"), "Enter"));
  const scope = new URL(preview.url()).searchParams;
  assert.equal(scope.get("side"), "partner");
  assert.equal(scope.get("root_seq"), String(root));
  assert.deepEqual((await preview.json()).items.map(item => item.user_id), [fixture.peer_user]);
  await buyer.locator("#mention-scope").getByText(`${fixture.peer_tenant}/dispatch`, {exact: true}).waitFor();
  await buyer.locator(`#mention-candidates [value="${fixture.peer_user}"]`).check();
  const text = "请合作方在同一主题内确认交付";
  const release = Promise.withResolvers();
  const matchesMessage = url => url.pathname === messagePath;
  const pauseSend = async route => {
    if (route.request().method() === "POST") await release.promise;
    await route.continue();
  };
  await buyer.route(matchesMessage, pauseSend);
  let delivered;
  try {
    await buyer.locator("#message-body").fill(text);
    const sent = responseFor(buyer, "POST", messagePath);
    await buyer.locator("#compose button[type=submit]").click();
    await buyer.locator("#pending-send-state").getByText(/正在发送/).waitFor();
    assert.equal(await buyer.locator("#thread-messages").getByText(text, {exact: true}).count(), 0);
    await capture(buyer, "shared-thread-pending");
    release.resolve();
    const response = await sent;
    assert.equal(response.status(), 201);
    const payload = response.request().postDataJSON();
    assert.equal(payload.root_seq, root);
    assert.deepEqual(payload.mention_users, [fixture.peer_user]);
    delivered = (await response.json()).seq;
  } finally {
    release.resolve();
    await buyer.unroute(matchesMessage, pauseSend);
  }
  await row(buyer, delivered).getByText("已送达", {exact: true}).waitFor();
  await buyer.locator("#pending-send").waitFor({state: "hidden"});
  await open(supplier);
  await row(supplier, delivered).getByText(text, {exact: true}).waitFor();
  const first = await sendText(supplier, messagePath, "已确认交付时间");
  await row(supplier, first).getByText("已送达", {exact: true}).waitFor();
  await row(supplier, first).getByRole("button", {name: "引用", exact: true}).click();
  const withdrawn = await sendText(supplier, messagePath, "需要撤回的内部复核回复");
  await row(supplier, withdrawn).getByText(`· 引用 #${first}`, {exact: true}).waitFor();
  await supplier.locator("#thread-close").click();
  const [continuation] = await Promise.all([
    buyer.waitForResponse(response => {
      const url = new URL(response.url());
      return url.pathname === threadPath && url.searchParams.has("cursor");
    }),
    keyboard(buyer, buyer.locator("#timeline-refresh"), "Enter"),
  ]);
  assert.equal(continuation.status(), 200);
  const cursorQuery = new URL(continuation.url()).searchParams;
  assert.equal(cursorQuery.get("withdrawals"), "1");
  assert.ok(cursorQuery.get("cursor"));
  assert.deepEqual((await continuation.json()).items.map(item => item.seq), [first, withdrawn]);
  await keyboard(buyer, buyer.locator("#thread-unread"), "Enter");
  assert.equal(await row(buyer, first).evaluate(node => document.activeElement === node), true);
  await buyer.locator("#thread-messages").getByText("以下为未读回复", {exact: true}).waitFor();
  await capture(buyer, "shared-thread-unread");
  await keyboard(buyer, buyer.locator("#thread-mark-read"), "Enter");
  await buyer.locator("#thread-unread").waitFor({state: "hidden"});

  const withdrawalPath = `/v1/admin/partner-links/${linkID}/channels/${channelID}/messages/${withdrawn}`;
  const memberHeaders = {Authorization: `Bearer ${fixture.read_sender}`};
  const request = (page, path, token) =>
    page.request.delete(new URL(path, page.url()).href, {headers: {Authorization: `Bearer ${token}`}});
  assert.equal((await request(buyer, withdrawalPath, fixture.host_admin)).status(), 404);
  assert.equal((await request(supplier, withdrawalPath, fixture.peer_admin)).status(), 204);
  await buyer.locator("#timeline-refresh").click();
  await row(buyer, withdrawn).getByText(`#${withdrawn} · 已撤回`, {exact: true}).waitFor();
  assert.equal(await row(buyer, withdrawn).getByRole("button").count(), 0);
  assert.equal(await buyer.getByText("需要撤回的内部复核回复", {exact: true}).count(), 0);
  await buyer.locator("#thread-unread").waitFor({state: "hidden"});
  assert.equal(await buyer.evaluate(() => document.documentElement.scrollWidth), width);
  await capture(buyer, "shared-thread-withdrawn");

  const getThread = (query = "") => buyer.request.get(new URL(threadPath + query, buyer.url()).href, {headers: memberHeaders});
  const old = await getThread();
  assert.equal(old.status(), 200);
  assert.deepEqual((await old.json()).items.map(item => item.seq), [root, delivered, first]);
  const visible = await getThread("?withdrawals=1");
  assert.equal(visible.status(), 200);
  const {items, cursor} = await visible.json();
  const tombstone = items.at(-1);
  assert.deepEqual(tombstone, {seq: withdrawn, sender_tenant: 0, sender_user: 0,
    body: "", root_seq: root, created_at: tombstone.created_at, withdrawn: true});
  const invalid = await getThread(`?cursor=${encodeURIComponent(cursor)}`);
  assert.equal(invalid.status(), 409);
  await buyer.locator("#thread-close").click();
  return {root, delivered, first_unread: first, withdrawn, audience: scope.get("side")};
}

async function readAnchor(page) {
  return page.locator("#timeline").evaluate((timeline) => {
    const top = timeline.getBoundingClientRect().top;
    const first = Array.from(timeline.querySelectorAll("[data-seq]")).find((item) => item.getBoundingClientRect().bottom > top);
    return [first?.dataset.seq, Math.round(first.getBoundingClientRect().top - top)];
  });
}

async function api(page, method, path, token, status, data, key) {
  const headers = {Authorization: `Bearer ${token}`};
  if (key) headers["Idempotency-Key"] = key;
  const response = await page.request.fetch(new URL(path, page.url()).href, {method, headers, data});
  assert.equal(response.status(), status, `${method} ${path}: ${await response.text()}`);
  return response.json();
}

async function signedProject(host, peer, peerTenantID, {key, title, purpose}) {
  const space = await api(host, "POST", "/v1/admin/shared-spaces", fixture.host_admin, 201, {key, title, purpose});
  const scopes = ["project:read", "thread:write"];
  const expires = new Date(Date.now() + 86_400_000).toISOString();
  const invitation = await api(host, "POST", `/v1/admin/shared-spaces/${space.space_id}/invitations`, fixture.host_admin, 201,
    {peer_tenant: fixture.peer_tenant, peer_app: "dispatch", scope: scopes, seat_limit: 5,
      accept_before: new Date(Date.now() + 3_600_000).toISOString(), expires_at: expires}, `${key}-invite`);
  const link = await api(peer, "POST", `/shared-spaces/${space.space_id}/partners/${peerTenantID}/accept`, fixture.peer_admin, 200,
    {invitation_id: invitation.invitation_id, policy_rev: invitation.policy_rev, scope: scopes}, `${key}-accept`);
  return {link, expires};
}

async function checkExitHandover(host, peer, peerTenantID) {
  const hostAdmin = fixture.host_admin;
  const {link, expires} = await signedProject(host, peer, peerTenantID,
    {key: "exit-handover", title: "退出交割样例", purpose: "核对归档内容和关闭范围"});
  const adminPath = `/v1/admin/partner-links/${link.link_id}`;
  const addChannel = (key, title, audience) => api(host, "POST", `${adminPath}/channels`, hostAdmin, 201,
    {key, title, audience, history_from: "join"});
  const channel = await addChannel("handover", "交割资料", "shared");
  await addChannel("internal", "本方审批资料", "host");
  await api(host, "POST", `${adminPath}/grants`, hostAdmin, 200, {
    user_id: fixture.host_user, expected_version: 0, duty_role: "buyer", expires_at: expires,
  }, "exit-host");
  const messagesPath = `/v1/shared-channels/${channel.channel_id}/messages`;
  const body = "待交割采购文件的归档验收样例";
  await api(host, "POST", messagesPath, fixture.read_sender, 201, {client_id: "exit-message", body});
  for (const page of [host, peer]) {
    await keyboard(page, page.locator("#admin-refresh"), "Enter");
    await keyboard(page, page.locator("#admin-links").getByRole("button", {name: /退出交割样例/}), "Enter");
  }
  const previewPath = `${adminPath}/closure-preview`;
  const open = page => interact(page, "GET", previewPath, 200, () => keyboard(page, page.locator("#open-closure-preview"), "Enter"));
  const peerScope = await (await open(peer)).json();
  assert.deepEqual(peerScope.channels.map(item => item.title), ["交割资料"]);
  const peerPanel = peer.locator("#closure-preview");
  await peerPanel.getByText(/交割资料 · 两组织共享/).waitFor();
  assert.equal(await peerPanel.getByText(/本方审批资料/).count(), 0);
  await keyboard(peer, peer.locator("#closure-cancel"), "Enter");
  await peerPanel.waitFor({state: "hidden"});
  assert.equal(await peer.locator("#open-closure-preview").evaluate(node => node === document.activeElement), true);

  const scope = await (await open(host)).json();
  assert.deepEqual(scope.channels.map(item => item.title), ["交割资料", "本方审批资料"]);
  const panel = host.locator("#closure-preview");
  await panel.getByText(/频道消息、线程、搜索结果和附件/).waitFor();
  await panel.getByText(/本方审批资料 · 主持方内部/).waitFor();
  assert.ok(await host.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  assert.equal(await panel.evaluate(node => node === document.activeElement), true);
  const evidence = process.env.MESSAGING_BROWSER_EVIDENCE;
  if (evidence) await panel.screenshot({path: join(evidence, `closure-preview-${width}.png`)});
  await interact(host, "GET", `${adminPath}/export-preview`, 200,
    () => keyboard(host, host.locator("#preview-export"), "Enter"));
  await host.locator("#export-preview").getByText(/1 条可归档消息/).waitFor();
  const requested = await interact(host, "POST", `${adminPath}/exports`, 202,
    () => keyboard(host, host.locator("#request-export"), "Enter"));
  const archive = await requested.json();
  const archivePath = `${adminPath}/exports/${archive.export_id}`;
  let ready = archive;
  for (let attempt = 0; attempt < 30 && ready.state === "queued"; attempt++) {
    await new Promise(resolve => setTimeout(resolve, 200));
    ready = await (await interact(host, "GET", archivePath, 200,
      () => keyboard(host, host.locator("#refresh-export"), "Enter"))).json();
  }
  assert.equal(ready.state, "ready");
  await host.locator("#export-proof").getByText(`SHA-256 ${ready.archive_digest}`, {exact: true}).waitFor();
  const [download] = await Promise.all([host.waitForEvent("download"), keyboard(host, host.locator("#download-export"), "Enter")]);
  const contents = await readFile(await download.path());
  assert.ok(contents.includes(body));
  assert.equal(createHash("sha256").update(contents).digest("hex"), ready.archive_digest);

  const added = await addChannel("late", "新增交割频道", "shared");
  const close = status => interact(host, "PUT", `${adminPath}/state`, status,
    () => keyboard(host, host.locator("#closure-confirm"), "Enter"));
  await close(409);
  await panel.getByText(/新增交割频道/).waitFor();
  const receipt = await (await close(200)).json();
  assert.equal(receipt.closure_epoch, scope.grant_epoch + 1);
  const proof = host.locator("#closure-receipt");
  await proof.getByText(`关闭回执 · 合作 #${link.link_id} · 关闭代际 ${receipt.closure_epoch}`, {exact: true}).waitFor();
  await host.locator("#export-proof").getByText(/凭证已失效/).waitFor();
  await host.locator("#download-export").waitFor({state: "hidden"});
  assert.equal(await proof.evaluate(node => node === document.activeElement), true);
  if (evidence) await proof.screenshot({path: join(evidence, `closure-receipt-${width}.png`)});
  await api(host, "GET", messagesPath, fixture.read_sender, 404);
  await api(host, "POST", `${archivePath}/grant`, hostAdmin, 404);
  await keyboard(peer, peer.locator("#admin-refresh"), "Enter");
  await peer.locator("#closure-receipt").getByText(/关闭回执/).waitFor();
  return {closure_epoch: receipt.closure_epoch, archive_digest: ready.archive_digest, refreshed_channel: added.channel_id};
}

try {
  const sessionScopes = await checkDeviceScopes();
  await checkConnectionState();
  const offlinePhone = await checkReadPositions();
  const retractedAttachmentSeq = await checkAttachmentRetraction();
  const inboxOverview = await checkInboxOverview();
  const [host, peer] = await Promise.all([
    adminPage(fixture.host_origin, fixture.host_admin),
    adminPage(fixture.peer_origin, fixture.peer_admin),
  ]);
  const diagnostics = host.locator("#diagnostics-result");
  await keyboard(host, host.getByText("运维诊断", { exact: true }), "Enter");
  await fields(host, "#diagnostics-query", { window: 30 });
  const diagnosticsResponse = await interact(host, "GET", "/v1/admin/diagnostics", 200,
    () => keyboard(host, host.locator("#diagnostics-query button"), "Enter"));
  const readings = await diagnosticsResponse.json();
  assert.equal(readings.window_minutes, 30);
  assert.equal(Date.parse(readings.observed_at) - Date.parse(readings.window_started_at), 30 * 60 * 1000);
  assert.equal(readings.messages_per_second, 80);
  const currentNode = readings.nodes.find(node => node.name === `workbench-host-${width}`);
  assert.ok(currentNode?.id && currentNode.active_connections > 0);
  await diagnostics.getByText(`${currentNode.name} · #${currentNode.id}`, { exact: true }).waitFor();
  await diagnostics.getByText("80 条/秒", { exact: true }).waitFor();
  await diagnostics.getByText("待分发消息", { exact: true }).waitFor();
  const bounds = host.locator("#diagnostics-window time");
  assert.equal(await bounds.first().getAttribute("datetime"), readings.window_started_at);
  assert.equal(await bounds.last().getAttribute("datetime"), readings.observed_at);
  assert.equal(await diagnostics.evaluate(node => document.activeElement === node), true);
  assert.ok(await host.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await capture(host, "operations-diagnostics");
  await keyboard(host, host.getByText("运维诊断", { exact: true }), "Enter");
  await keyboard(host, host.locator("summary").filter({ hasText: /^创建空间$/ }), "Enter");
  await fields(host, "#create-space", { key: "browser-procurement", title: "跨组织采购确认", purpose: "验证采购文件的授权与撤回" });
  const created = await interact(host, "POST", "/v1/admin/shared-spaces", 201, () => keyboard(host, host.locator("#create-space button"), "Enter"));
  const { space_id: spaceID } = await created.json();
  await keyboard(host, host.locator("summary").filter({ hasText: /^邀请合作组织$/ }), "Enter");
  await fields(host, "#invite", { peer_tenant: fixture.peer_tenant });
  await host.locator(`#invite-spaces option[value="${spaceID}"]`).waitFor({ state: "attached" });
  const offerPreview = host.locator("#invite-preview");
  await offerPreview.getByText(`${fixture.host_tenant}/dispatch`, { exact: true }).waitFor();
  await offerPreview.getByText(`${fixture.peer_tenant}/dispatch`, { exact: true }).waitFor();
  await offerPreview.getByText("验证采购文件的授权与撤回", { exact: true }).waitFor();
  const writeScope = host.locator("#invite [name=thread]");
  await keyboard(host, writeScope, "Space");
  await offerPreview.getByText("读取项目", { exact: true }).waitFor();
  await keyboard(host, writeScope, "Space");
  await offerPreview.getByText("读取项目，发布消息与线程", { exact: true }).waitFor();
  await offerPreview.getByText("加入后的历史", { exact: true }).waitFor();
  await capture(host, "invitation-preview");
  const offered = await interact(host, "POST", `/v1/admin/shared-spaces/${spaceID}/invitations`, 201, () => keyboard(host, host.locator("#invite button"), "Enter"));
  const offer = await offered.json();
  assert.deepEqual(offer.scope, ["project:read", "thread:write"]);
  assert.ok(Date.parse(offer.expires_at) > Date.parse(offer.accept_before));
  await keyboard(peer, peer.locator("#admin-refresh"), "Enter");
  const incoming = peer.locator("#admin-invitations article");
  for (const value of [`${fixture.host_tenant}/dispatch`, `${fixture.peer_tenant}/dispatch`, "验证采购文件的授权与撤回",
    "读取项目，发布消息与线程", "加入后的历史", "合作到期", "签认截止"]) {
    await incoming.getByText(value, { exact: true }).waitFor();
  }
  await capture(peer, "incoming-invitation");
  const signed = await interact(peer, "POST", new RegExp(`^/shared-spaces/${spaceID}/partners/\\d+/accept$`), 200,
    () => keyboard(peer, peer.locator("#admin-invitations").getByRole("button", { name: "签认邀请" }), "Enter"));
  const relation = await signed.json();
  const { link_id: linkID } = relation;
  assert.equal(relation.invitation_id, offer.invitation_id);
  assert.equal(relation.expires_at, offer.expires_at);
  await keyboard(host, host.locator("#admin-refresh"), "Enter");
  await keyboard(host, host.locator("#admin-links button"), "Enter");
  await keyboard(peer, peer.locator("#admin-links button"), "Enter");
  await keyboard(host, host.locator("#channel-controls summary"), "Enter");
  await fields(host, "#create-channel", { key: "dispatch", title: "到货规格" });
  const channelPath = `/v1/admin/partner-links/${linkID}/channels`;
  const history = host.locator("#create-channel [name=history_from]");
  const channelPreview = host.locator("#channel-preview");
  await channelPreview.getByText("新访客只能看到加入后的记录。", {exact: true}).waitFor();
  await keyboard(host, history, "End");
  await channelPreview.getByText("新访客能看到频道历史，需要双方已签认共享历史。", {exact: true}).waitFor();
  await capture(host, "channel-history-preview");
  const deniedHistory = await interact(host, "POST", channelPath, 409,
    () => keyboard(host, host.locator("#create-channel button"), "Enter"));
  assert.equal(deniedHistory.request().postDataJSON().history_from, "beginning");
  await keyboard(host, history, "Home");
  await channelPreview.getByText("新访客只能看到加入后的记录。", {exact: true}).waitFor();
  const channel = await interact(host, "POST", channelPath, 201,
    () => keyboard(host, host.locator("#create-channel button"), "Enter"));
  assert.equal(channel.request().postDataJSON().history_from, "join");
  const { channel_id: channelID } = await channel.json();
  await fields(host, "#create-channel", { key: "internal", title: "内部采购核对" });
  await keyboard(host, host.locator("#create-channel [name=audience]"), "End");
  await channelPreview.getByText("合作组织看不到该频道。", {exact: true}).waitFor();
  await interact(host, "POST", channelPath, 201,
    () => keyboard(host, host.locator("#create-channel button"), "Enter"));
  await grant(host, linkID, fixture.host_user);
  const supplierGrant = await grant(peer, linkID, fixture.peer_user);

  const buyer = await memberPage(fixture.host_origin, fixture.host_tenant, "buyer", "buyer-web");
  await type(buyer, buyer.locator("#message-body"), "共享频道草稿");
  if (width < 781) await keyboard(buyer, buyer.locator("#member-list-back"), "Enter");
  await keyboard(buyer, buyer.locator("#member-channels").getByRole("button", { name: "内部采购核对 · 内部" }), "Enter");
  assert.equal(await buyer.locator("#message-body").inputValue(), "");
  assert.equal(await buyer.locator("#channel-scope").textContent(), `组织内频道 · ${fixture.host_tenant}/dispatch`);
  await type(buyer, buyer.locator("#message-body"), "采购方自己的草稿");
  if (width < 781) await keyboard(buyer, buyer.locator("#member-list-back"), "Enter");
  await keyboard(buyer, buyer.locator("#member-channels").getByRole("button", { name: "到货规格 · 共享" }), "Enter");
  assert.equal(await buyer.locator("#message-body").inputValue(), "共享频道草稿");
  await type(buyer, buyer.locator("#message-body"), message);
  const [chooser] = await Promise.all([
    buyer.waitForEvent("filechooser"),
    keyboard(buyer, buyer.locator("#compose input[type=file]"), "Enter"),
  ]);
  await chooser.setFiles({ name: filename, mimeType: "text/plain", buffer: Buffer.from("Synthetic purchase specification.\n") });
  const sent = await interact(buyer, "POST", `/v1/shared-channels/${channelID}/messages`, 201,
    () => keyboard(buyer, buyer.locator("#compose button[type=submit]"), "Enter"));
  const { seq } = await sent.json();
  await buyer.locator("#timeline").getByText(message, { exact: true }).waitFor();
  await capture(buyer, "shared-attachment-sent");
  if (width === 1280 && process.env.V3_QA_DIR && process.env.MESSAGING_BROWSER_EVIDENCE) {
    const {checkWorkbench} = require(join(process.env.V3_QA_DIR, "workbench-qa.cjs"));
    await checkWorkbench(chromium, browser, {
      project: "messaging-cluster", target: `${fixture.host_origin}/demo/project.html`,
      output: join(process.env.MESSAGING_BROWSER_EVIDENCE, "workbench"), executablePath: process.env.MESSAGING_BROWSER_BIN,
      content: "#channel-title", control: "#channel-details-open", coldSelector: "#timeline:has([data-seq])",
      prepare: page => chooseChannel(page, fixture.host_tenant, "buyer", "buyer-visual"),
      loadedTabs: {
        switches: [{
          label: "消息 → 频道详情",
          control: "#channel-details-open",
          feedback: "#member-details-title",
          prepare: async page => {
            const close = page.locator("#channel-details-close");
            if (await close.isVisible()) await close.click();
          },
        }],
      },
      milestones: ["navigation", "member authentication", "shared channel selected", "authorized timeline visible"],
    });
  }
  const preview = await interact(host, "GET", `/v1/admin/partner-links/${linkID}/export-preview`, 200,
    () => host.locator("#preview-export").click());
  assert.deepEqual(await preview.json(), { snapshot_project_seq: 1, item_count: 1 });
  await host.locator("#export-preview").getByText(/有 1 条可归档消息/).waitFor();

  const [file, search, reconnect] = await Promise.all(["supplier-file", "supplier-search", "supplier-offline"].map(
    (device) => memberPage(fixture.peer_origin, fixture.peer_tenant, "supplier", device),
  ));
  for (const device of [file, search, reconnect]) await device.locator("#timeline").getByText(message, { exact: true }).waitFor();
  assert.equal(await file.locator("#channel-scope").textContent(), `共享频道 · ${fixture.host_tenant}/dispatch、${fixture.peer_tenant}/dispatch`);
  assert.equal(await file.locator("#timeline .sender-side.external").textContent(), "合作组织");
  assert.match(await file.locator("#timeline .attachment").textContent(), /text\/plain · 34 字节/);
  await keyboard(file, file.locator("#channel-details-open"), "Enter");
  await file.locator("#channel-facts").getByText(`用户 ${fixture.peer_user}`, { exact: false }).waitFor();
  await file.locator("#channel-facts").getByText(`${fixture.host_tenant}/dispatch、${fixture.peer_tenant}/dispatch`, { exact: true }).waitFor();
  await file.locator("#authority").getByText(/授权代际/).waitFor();
  await capture(file, "shared-authorized-subject");
  await keyboard(file, file.locator("#channel-details-close"), "Enter");
  for (const width of [390, 320]) {
    await file.setViewportSize({ width, height: 640 });
    await keyboard(file, file.locator("#channel-details-open"), "Enter");
    assert.equal(await file.locator("#member-content").isVisible(), false);
    assert.equal(await file.locator("#member-details-title").evaluate((node) => document.activeElement === node), true);
    assert.match(await file.locator("#channel-facts").textContent(), new RegExp(`本方组织${fixture.peer_tenant}/dispatch`));
    await keyboard(file, file.locator("#channel-details-close"), "Enter");
    assert.equal(await file.locator("#channel-details-open").evaluate((node) => document.activeElement === node), true);
    await keyboard(file, file.locator("#member-list-back"), "Enter");
    assert.equal(await file.locator("#member-channels button").evaluate((node) => document.activeElement === node), true);
    await file.keyboard.press("Enter");
    await file.locator("#timeline").getByText(message, { exact: true }).waitFor();
    assert.equal(await file.evaluate(() => document.documentElement.scrollWidth), width);
  }
  await file.setViewportSize({ width, height: 840 });

  const messagePath = `/v1/shared-channels/${channelID}/messages`;
  for (let index = 1; index <= 4; index++) {
    await sendText(buyer, messagePath, `早期记录 ${index}：校对采购规格与交付窗口\n`.repeat(7).trim());
  }
  await interact(reconnect, "GET", messagePath, 200, () => reconnect.locator("#timeline-refresh").click());
  await reconnect.locator("#timeline [data-seq]").nth(4).waitFor();
  await reconnect.locator("#timeline").evaluate((node) => { node.scrollTop = 36; });
  const reading = await readAnchor(reconnect);
  assert.deepEqual(reading[0], String(seq));
  await reconnect.locator("#message-body").fill("供应商未发送的草稿");
  await reconnect.context().setOffline(true);
  await reconnect.getByText("连接中断，等待重新连接", { exact: true }).waitFor();
  const missed = ["断线期间更新一：交付窗口已确认", "断线期间更新二：规格附件仍有效"];
  const missedSeqs = [];
  for (const body of missed) missedSeqs.push(await sendText(buyer, messagePath, body));
  await reconnect.context().setOffline(false);
  let continueBackfill;
  const backfillPaused = new Promise((resolve) => { continueBackfill = resolve; });
  await reconnect.route((url) => url.pathname === messagePath, async (route) => {
    await backfillPaused;
    await route.continue();
  }, {times: 1});
  try {
    await interact(reconnect, "GET", "/v1/shared-projects", 200,
      () => reconnect.getByRole("button", { name: "重新连接频道", exact: true }).click());
    await reconnect.getByText("正在补拉消息…", {exact: true}).waitFor();
    assert.deepEqual(await readAnchor(reconnect), reading);
    await capture(reconnect, "catching-up");
  } finally {
    continueBackfill();
  }
  await reconnect.getByRole("button", { name: "2 条新消息，跳到最新" }).waitFor();
  assert.deepEqual(await readAnchor(reconnect), reading);
  assert.equal(await reconnect.locator("#message-body").inputValue(), "供应商未发送的草稿");
  for (const body of missed) assert.equal(await reconnect.locator("#timeline").getByText(body, { exact: true }).count(), 1);
  const lastTwo = await reconnect.locator("#timeline [data-seq]").evaluateAll((items) => items.slice(-2).map((node) => Number(node.dataset.seq)));
  assert.deepEqual(lastTwo, missedSeqs);
  await capture(reconnect, "reconnected-two-messages");
  await interact(reconnect, "GET", messagePath, 200, () => reconnect.locator("#timeline-refresh").click());
  await reconnect.getByRole("button", { name: "2 条新消息，跳到最新" }).click();
  assert.equal(await reconnect.locator("#timeline .new-boundary").count(), 0);
  assert.equal(await reconnect.locator("#timeline").evaluate((node) => node.scrollHeight - node.clientHeight - node.scrollTop <= 1), true);

  const retryText = "回执断开后用同一次提交重试";
  const firstSend = Promise.withResolvers();
  let retryPayload;
  await buyer.route(`**${messagePath}`, async (route) => {
    if (route.request().method() !== "POST") return route.continue();
    retryPayload = route.request().postDataJSON();
    const actual = await route.fetch();
    assert.equal(actual.status(), 201);
    firstSend.resolve((await actual.json()).seq);
    await route.abort("connectionreset");
  });
  await buyer.locator("#message-body").fill(retryText);
  await buyer.locator("#compose button[type=submit]").click();
  await buyer.getByRole("button", { name: "重试发送" }).waitFor();
  const originallyCommitted = await firstSend.promise;
  await buyer.unroute(`**${messagePath}`);
  const retry = await interact(buyer, "POST", messagePath, 201, () => buyer.getByRole("button", { name: "重试发送" }).click());
  assert.deepEqual(retry.request().postDataJSON(), retryPayload);
  assert.equal((await retry.json()).seq, originallyCommitted);
  await buyer.locator("#pending-send").waitFor({ state: "hidden" });
  await buyer.locator("#timeline").getByText(retryText, { exact: true }).waitFor();
  assert.equal(await buyer.locator("#timeline").getByText(retryText, { exact: true }).count(), 1);

  const thread = await checkSharedThread(buyer, file, messagePath, seq, linkID, channelID);
  await reconnect.context().setOffline(true);
  await fields(search, "#search", { q: "procurement" });
  const searchPath = `/v1/partner-links/${linkID}/search`;
  const secondMatch = await sendText(buyer, messagePath, "procurement delivery deadline");
  const searchURL = (url) => url.pathname === searchPath;
  await search.route(searchURL, (route) => {
    const url = new URL(route.request().url());
    url.searchParams.set("limit", "1");
    return route.continue({url: url.href});
  });
  const firstSearch = await interact(search, "GET", searchPath, 200, () => keyboard(search, search.locator("#search button"), "Enter"));
  const firstPage = await firstSearch.json();
  assert.ok(firstPage.has_more && firstPage.search_cursor);
  const nextSearch = await interact(search, "GET", searchPath, 200, () => keyboard(search, search.locator("#search-more"), "Enter"));
  assert.equal(new URL(nextSearch.url()).searchParams.get("cursor"), firstPage.search_cursor);
  const nextPage = await nextSearch.json();
  assert.equal(nextPage.policy_rev, firstPage.policy_rev);
  assert.equal(nextPage.has_more, false);
  assert.deepEqual([firstPage.items[0].seq, nextPage.items[0].seq].sort((left, right) => left - right), [seq, secondMatch]);
  await search.locator("#search-revision").getByText(`检索策略版本 ${firstPage.policy_rev}`, {exact: true}).waitFor();
  for (const [index, item] of [firstPage.items[0], nextPage.items[0]].entries()) {
    assert.equal(item.channel_title, "到货规格");
    const row = search.locator("#search-list article").nth(index);
    await row.getByText(/跨组织采购确认 \/ 到货规格/).waitFor();
    assert.equal(await row.locator("time").getAttribute("datetime"), item.created_at);
  }
  await capture(search, "paginated-search");
  await search.unroute(searchURL);
  await interact(search, "GET", searchPath, 200, () => search.locator("#search button").click());
  await search.locator("#search-list").getByText(message, { exact: true }).waitFor();
  const result = () => search.locator("#search-list").getByRole("button", { name: `定位消息 #${seq}`, exact: true });
  await result().click();
  await search.waitForFunction((sequence) => document.activeElement?.dataset.seq === sequence, String(seq));
  await interact(search, "GET", searchPath, 200, () => search.locator("#search button").click());
  await result().waitFor();
  await capture(search, "before-revocation");

  // Hold the browser's download request so the ticket remains unused until after the other gateway commits the revoke.
  const contentPath = "/v1/shared-attachment-content";
  const held = Promise.withResolvers();
  const release = Promise.withResolvers();
  let attachmentSent;
  let downloads = 0;
  file.on("download", () => { downloads++; });
  await file.route(`**${contentPath}`, async (route) => {
    held.resolve();
    await release.promise;
    attachmentSent = Date.now();
    await route.continue();
  });
  await interact(file, "POST", new RegExp(`^/v1/shared-channels/${channelID}/messages/${seq}/attachments/\\d+/grant$`), 201,
    () => file.getByRole("button", { name: `下载 ${filename}` }).click());
  const holdTimeout = setTimeout(() => held.reject(new Error("browser did not start the attachment content request")), 8000);
  try {
    await held.promise;
  } finally {
    clearTimeout(holdTimeout);
  }

  await fields(host, "#change-grant", { user: fixture.peer_user, version: supplierGrant.grant_version });
  const revoke = await interact(host, "POST", `/v1/admin/partner-links/${linkID}/grants`, 200,
    () => host.locator("#change-grant button[value=revoke]").click());
  const revokeConfirmed = Date.now();
  const receipt = await revoke.json();
  assert.equal(receipt.revoked, true);
  assert.equal(receipt.device_authorizations.length, 3);
  assert.equal(new Set(receipt.device_authorizations.map((device) => device.device_id)).size, 3);
  for (const device of receipt.device_authorizations) assert.equal(device.grant_epoch + 1, receipt.grant_epoch);
  await host.locator("#grant-proof").getByText(/已撤权/).waitFor();
  assert.equal(await host.locator("#grant-proof").getByText(/上次成功鉴权代际/).count(), 3);

  const fileDenied = await interact(file, "GET", contentPath, 404, () => release.resolve());
  assert.deepEqual(await fileDenied.json(), { error: "not_found" });
  await file.locator("#timeline li").first().waitFor({ state: "detached" });
  assert.equal(downloads, 0);

  const searchSent = Date.now();
  const searchDenied = await interact(search, "GET", searchPath, 404, () => result().click());
  assert.deepEqual(await searchDenied.json(), { error: "not_found" });
  await search.locator("#search-results").waitFor({ state: "hidden" });
  await search.locator("#timeline li").first().waitFor({ state: "detached" });
  for (const page of [file, search]) {
    assert.equal(await page.locator("#channel-title").textContent(), "");
    assert.equal(await page.locator("#channel-scope").textContent(), "");
    assert.equal(await page.locator("#channel-facts dd").count(), 0);
    assert.equal(await page.locator("#timeline .attachment").count(), 0);
    assert.equal(await page.locator("#search-list").getByText(message, { exact: true }).count(), 0);
    await page.locator("#member-links").getByText(/没有有效的项目授权/).waitFor();
  }
  await capture(search, "after-search-revocation");

  await reconnect.context().setOffline(false);
  const reconnectSent = Date.now();
  const refreshed = await interact(reconnect, "GET", "/v1/shared-projects", 200,
    () => reconnect.getByRole("button", { name: "重新连接频道", exact: true }).click());
  assert.deepEqual((await refreshed.json()).items, []);
  await reconnect.locator("#feedback").getByText(/此前打开的项目已不可访问/).waitFor();
  assert.equal(await reconnect.locator("#timeline li").count(), 0);

  const peerTenantID = new URL(signed.url()).pathname.split("/").at(-2);
  const handover = await checkExitHandover(host, peer, peerTenantID);
  const expiryTitle = "合作方席位到期样例";
  const {link: expiryLink} = await signedProject(host, peer, peerTenantID,
    {key: "seat-expiry", title: expiryTitle, purpose: "核对短期席位的到期状态"});
  await keyboard(peer, peer.locator("#admin-refresh"), "Enter");
  await keyboard(peer, peer.locator("#admin-links").getByRole("button", {name: new RegExp(expiryTitle)}), "Enter");
  const seatExpiry = await checkSeatExpiry(peer, expiryLink.link_id);
  console.log(JSON.stringify({
    link_id: linkID, channel_id: channelID, seq, grant_epoch: receipt.grant_epoch,
    revoke_confirmed_ms: revokeConfirmed, attachment_sent_ms: attachmentSent,
    search_sent_ms: searchSent, reconnect_sent_ms: reconnectSent, device_authorizations: receipt.device_authorizations.length,
    session_scopes_verified: sessionScopes,
    shared_read_before_phone_sync: offlinePhone.read_seq, phone_sync_before_reconnect: offlinePhone.sync_seq,
    retracted_attachment_seq: retractedAttachmentSeq,
    inbox_overview_verified: inboxOverview, shared_thread: thread,
    channel_history: {selected: "join", unsigned_history_status: deniedHistory.status()},
    seat_expiry: seatExpiry, paginated_search: {matches: 2, policy_rev: firstPage.policy_rev, cursor_verified: true},
    offline_sequences: missedSeqs, anchored_sequence: Number(reading[0]), viewport_width: width, retried_sequence: originallyCommitted,
    ...handover,
  }));
} finally {
  await browser.close();
}
