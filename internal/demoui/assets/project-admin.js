import { $, absoluteDate, action, displayDate, element, feedback, form, identifier, json, key, list, localDate, request, rowButton, saveResponse } from "./project-common.js";
import {showRoster} from "./project-duty.js";

const admin = { token: "", links: [], spaces: [], project: null, archive: null, preview: null, closure: null };
let adminSession = 0;
const states = { active: "有效", frozen: "冻结", closed: "已关闭", pending: "待签认", expired: "已到期" };
const archiveStates = { queued: "待生成", ready: "已生成", failed: "生成失败", invalidated: "凭证已失效", expired: "已到期" };
const events = {
  accepted: "确认合作", active: "解除本组织冻结", frozen: "冻结合作", closed: "关闭合作",
  grant_set: "设置成员授权", grant_revoked: "撤回成员授权", message_hidden: "删除消息",
  attachment_download_authorized: "授权跨组织附件下载", export_requested: "申请归档", export_ready: "归档已生成",
  export_retried: "重试归档", export_download_authorized: "授权归档下载",
  legacy_message_published: "发布普通群消息",
};

function endpoint(project = admin.project) {
  return `/v1/admin/partner-links/${project.link_id}`;
}

function selectLabel(label, value) {
  const option = element("option", label);
  option.value = value;
  return option;
}

function renderAdminLinks() {
  list($("admin-links"), admin.links.map((project) => rowButton(
    `${project.space_title} · ${states[project.expired ? "expired" : project.state]} · #${project.link_id}`,
    project.link_id === admin.project?.link_id, () => selectProject(project),
  )), "签认后会在这里显示合作关系。");
}

function invitationFacts(target, entries) {
  target.replaceChildren(...entries.flatMap(([label, value]) => [element("dt", label), element("dd", value)]));
}

function diagnosticTime(value) {
  const node = element("time", displayDate(value));
  node.dateTime = value;
  return node;
}

function renderDiagnostics(report) {
  $("diagnostics-scope").textContent = `租户 #${report.tenant_id} · 应用 #${report.app_id} · 最近 ${report.window_minutes} 分钟`;
  $("diagnostics-window").replaceChildren("本地时间 ", diagnosticTime(report.window_started_at), " 至 ", diagnosticTime(report.observed_at));
  invitationFacts($("diagnostics-delivery"), [
    ["已写入消息", report.committed_messages], ["排队", report.delivery.queued],
    ["已交给网关", report.delivery.offered], ["已发送", report.delivery.sent],
    ["已确认", report.delivery.acked], ["等待补拉", report.delivery.resync],
  ]);
  invitationFacts($("diagnostics-capacity"), [
    ["租户共享配额", `${report.messages_per_second} 条/秒`], ["待分发消息", report.pending_outbox],
    ["最长等待", `${report.oldest_outbox_ms} ms`],
  ]);
  $("diagnostics-nodes").replaceChildren(...report.nodes.map(node => {
    const card = element("li", "");
    const facts = element("dl", "", "invite-facts");
    invitationFacts(facts, [
      ["采样时状态", node.healthy ? "租约有效" : "已离线"], ["租约到期", displayDate(node.lease_until)],
      ["当前连接", node.active_connections], ["当前未完成投递", node.pending_deliveries],
      ["最长等待", `${node.oldest_pending_ms} ms`], ["窗口内重连", node.reconnects], ["窗口内心跳超时", node.heartbeat_timeouts],
    ]);
    card.append(element("h4", `${node.name} · #${node.id}`), facts);
    return card;
  }));
  $("diagnostics-empty").hidden = report.nodes.length !== 0;
  $("diagnostics-result").hidden = false;
  $("diagnostics-result").focus();
}

function inviteTerms({ scope, share_history, seat_limit, retention_days, expires_at, accept_before }) {
  return [
    ["共享范围", scope.includes("thread:write") ? "读取项目，发布消息与线程" : "读取项目"],
    ["历史起点", share_history ? "可共享加入前的历史，须双方同意" : "加入后的历史"],
    ["访客席位", String(seat_limit)],
    ["消息保留", retention_days === "" ? "待填写" : Number(retention_days) ? `${retention_days} 天` : "合作期限内"],
    ["签认截止", accept_before ? displayDate(accept_before) : "待填写"],
    ["合作到期", expires_at ? displayDate(expires_at) : "待填写"],
  ];
}

function invitationCard(invite) {
  const row = element("article", "");
  row.append(element("h3", `${invite.title} · ${states[invite.status]}`));
  const facts = element("dl", "", "invite-facts");
  invitationFacts(facts, [
    ["对方组织与应用", `${invite.host_tenant_key}/${invite.host_app_key}`],
    ["本方组织与应用", `${invite.peer_tenant_key}/${invite.peer_app_key}`],
    ["合作用途", invite.purpose], ...inviteTerms(invite),
  ]);
  row.append(facts);
  if (invite.status !== "pending") return row;
  row.append(element("small", `政策修订 ${invite.policy_rev}`));
  const write = element("input", "");
  write.type = "checkbox";
  write.checked = invite.scope.includes("thread:write");
  write.disabled = !write.checked;
  const writeLabel = element("label", "", "check");
  writeLabel.append(write, document.createTextNode("接受消息和线程写入权限"));
  const history = element("input", "");
  history.type = "checkbox";
  history.disabled = !invite.share_history;
  const historyLabel = element("label", "", "check");
  historyLabel.append(history, document.createTextNode(invite.share_history ? "同意共享加入前的历史" : "邀请仅允许读取加入后的历史"));
  row.append(writeLabel, historyLabel, rowButton("签认邀请", undefined, async () => {
    const input = { invitation_id: invite.invitation_id, policy_rev: invite.policy_rev, scope: ["project:read"], share_history: history.checked, retention_days: invite.retention_days };
    if (write.checked) input.scope.push("thread:write");
    const path = `/shared-spaces/${invite.space_id}/partners/${invite.peer.tenant_id}/accept`;
    const relation = await json(admin.token, path, "POST", input, { "Idempotency-Key": key() });
    await refreshAdmin(relation.link_id);
    feedback(`已确认合作关系 #${relation.link_id}。`);
  }));
  return row;
}

async function refreshAdmin(selected = admin.project?.link_id) {
  const token = admin.token;
  const [spaces, inbox, links] = await Promise.all([
    json(token, "/v1/admin/shared-spaces"), json(token, "/v1/admin/partner-invitations"), json(token, "/v1/admin/partner-links"),
  ]);
  if (token !== admin.token) return;
  const currentSpace = $("invite-spaces").value;
  admin.spaces = spaces.items;
  $("invite-spaces").replaceChildren(...spaces.items.map((space) => selectLabel(`${space.title} · #${space.space_id}`, space.space_id)));
  if (spaces.items.some((space) => String(space.space_id) === currentSpace)) $("invite-spaces").value = currentSpace;
  renderInvitePreview();
  list($("admin-invitations"), inbox.items.map(invitationCard), "暂未收到合作邀请。");
  admin.links = links.items;
  const project = admin.links.find((link) => link.link_id === selected);
  if (project) {
    await selectProject(project);
  } else {
    admin.project = null;
    admin.archive = null;
    admin.preview = null;
    admin.closure = null;
    renderClosure();
    renderAdminLinks();
    $("admin-project").hidden = true;
  }
}

async function selectProject(project) {
  if (admin.project?.link_id !== project.link_id || admin.project.grant_epoch !== project.grant_epoch) admin.closure = null;
  if (admin.project?.link_id !== project.link_id) {
    admin.archive = null;
    admin.preview = null;
    $("grant-proof").hidden = true;
    $("change-grant").reset();
  }
  admin.project = project;
  $("admin-project").hidden = false;
  $("admin-heading").textContent = project.space_title;
  renderAdminLinks();
  renderProjectState();
  renderArchive();
  await Promise.all([loadGrants(), loadAudit(), loadTaskConnections()]);
}

async function loadTaskConnections() {
  const target = $("task-connections");
  const project = admin.project;
  const token = admin.token;
  const { items } = await json(token, endpoint(project) + "/task-connections");
  if (admin.project !== project || admin.token !== token) return;
  list(target, items.map(channel => {
    const card = element("article", "");
    card.append(element("h4", channel.title), rowButton("查看频道待办连接", undefined, () => taskConnection(card, channel, token)));
    return card;
  }), "此合作尚无共享频道。");
  list($("channel-rosters"),items.map(channel=>{
    const card=element("article","");
    const roster=element("div","");
    card.append(element("h4",channel.title),rowButton("管理本组织值班表",undefined,()=>showRoster(roster,token,channel)),roster);
    return card;
  }),"此合作尚无共享频道。");
}

async function taskConnection(card, channel, token) {
  const path = `/v1/admin/shared-channels/${channel.channel_id}/task-connection`;
  const policy = await json(token, path);
  if (token !== admin.token || !card.isConnected) return;
  const panel = element("section", "", "proof");
  const current = card.querySelector("section");
  if (current) current.replaceWith(panel);
  else card.append(panel);
  const transact = async (operation, values = {}) => {
    await json(token, path + "/" + operation, "POST", { version: policy.version, ...values });
    await taskConnection(card, channel, token);
  };
  panel.append(element("p", policy.active ? "双方已批准 · 已启用" : policy.revoked ? "已撤销" : policy.version ? "等待另一方批准" : "尚无连接"));
  if (policy.version) {
    panel.append(element("p", `版本 ${policy.version} · 队列 ${policy.queue} · 主持方${policy.host_approved ? "已批准" : "待批准"} · 合作方${policy.peer_approved ? "已批准" : "待批准"}`),
      element("p", ["标题、负责组织、截止日", policy.allow_excerpt && "选中的消息摘录", policy.allow_attachments && "选中的附件引用"].filter(Boolean).join(" · ")));
    const statuses = { queued:"排队", checking:"待查单", failed:"失败", accepted:"已受理", in_progress:"处理中", completed:"已完成", closed:"已关闭", cancelled:"撤销后取消" };
    panel.append(element("p", Object.entries(statuses).map(([status, label]) => `${label} ${policy.delivery_counts[status] || 0}`).join(" · ")));
  }
  if (policy.version && !policy.revoked) {
    const approved = admin.project.my_side === "host" ? policy.host_approved : policy.peer_approved;
    if (!approved) panel.append(rowButton("批准此版本", undefined, () => transact("approve")));
    panel.append(rowButton("测试连接", undefined, async () => {
      await json(token, path + "/probe", "POST", {version:policy.version});
      feedback("工单队列可用。");
    }), rowButton("撤销待办连接", undefined, () => transact("revoke")));
    return;
  }
  const queue = element("input", "");
  queue.maxLength = 64;
  const queueLabel = element("label", "工单队列");
  queueLabel.append(queue);
  const excerpt = element("input", "");
  const attachments = element("input", "");
  panel.append(queueLabel);
  for (const [control,label] of [[excerpt,"允许选择消息摘录"],[attachments,"允许选择附件引用"]]) {
    control.type = "checkbox";
    const option = element("label", "", "check");
    option.append(control,document.createTextNode(label));
    panel.append(option);
  }
  panel.append(rowButton("提交连接范围", undefined, () => transact("propose", {
    queue:queue.value.trim(),allow_excerpt:excerpt.checked,allow_attachments:attachments.checked,
  })));
}

function renderProjectState() {
  const project = admin.project;
  const status = states[project.expired && project.state !== "closed" ? "expired" : project.state];
  const retention = project.retention_days ? ` · 保留 ${project.retention_days} 天` : "";
  $("admin-state").textContent = `${project.host_tenant}/${project.host_app} ↔ ${project.peer_tenant}/${project.peer_app} · ${status} · 授权代际 ${project.grant_epoch}${retention}`;
  $("channel-controls").hidden = project.my_side !== "host" || project.state !== "active" || project.expired;
  $("change-grant").hidden = project.state === "closed";
  $("preview-export").disabled = project.state !== "active" || project.expired;
  if ($("preview-export").disabled || admin.preview?.epoch !== project.grant_epoch) admin.preview = null;
  renderExportPreview();
  renderChannelPreview();
  renderClosure();
  const receipt = $("closure-receipt");
  receipt.hidden = !project.closure_epoch;
  receipt.textContent = project.closure_epoch ? `关闭回执 · 合作 #${project.link_id} · 关闭代际 ${project.closure_epoch}` : "";
  $("change-grant").elements.expiry.value ||= localDate(project.expires_at);
  const buttons = $("state-actions");
  buttons.replaceChildren();
  if (project.state === "closed") return;
  const ownFrozen = project.my_side === "host" ? project.host_frozen : project.peer_frozen;
  if (!project.expired) buttons.append(rowButton(ownFrozen ? "解除本方冻结" : "冻结合作", undefined,
    () => changeState(project, ownFrozen ? "active" : "frozen")));
  const close = rowButton("预览关闭影响", undefined, () => previewClosure());
  close.id = "open-closure-preview";
  close.setAttribute("aria-controls", "closure-preview");
  close.classList.add("danger");
  buttons.append(close);
}

function renderClosure() {
  const preview = admin.closure;
  $("closure-preview").hidden = !preview;
  $("closure-channels").replaceChildren(...(preview?.channels.map(channel =>
    element("li", `${channel.title} · ${channel.audience === "host" ? "主持方内部" : "两组织共享"} · #${channel.channel_id}`)) || []));
  if (!preview) {
    $("closure-materials").textContent = "";
    $("closure-archive").textContent = "";
    return;
  }
  if (!preview.channels.length) $("closure-channels").append(element("li", "当前组织没有受影响频道。"));
  $("closure-materials").textContent = preview.online_read
    ? "关闭后无法在线读取频道消息、线程、搜索结果和附件。"
    : "合作已到期，当前无法在线读取频道消息、线程、搜索结果和附件。";
  $("closure-archive").textContent = preview.archive_available
    ? "关闭前可申请并下载本组织的归档。关闭会使在线归档下载凭证失效，已保存的文件仍可查阅。"
    : "当前不能申请或下载在线归档。已保存的文件仍可查阅。";
  $("closure-more").hidden = !preview.next_after;
  $("closure-confirm").hidden = Boolean(preview.next_after);
}

async function previewClosure(continuation = false) {
  const project = admin.project;
  const previous = continuation ? admin.closure : null;
  const path = `${endpoint(project)}/closure-preview`;
  const preview = await json(admin.token, previous ? `${path}?after=${previous.next_after}` : path);
  if (admin.project !== project) return;
  if (preview.grant_epoch !== project.grant_epoch) {
    await refreshAdmin(project.link_id);
    throw new Error("合作授权已更新，请重新预览关闭影响。");
  }
  if (previous && preview.channel_revision !== previous.channel_revision) {
    await previewClosure();
    throw new Error("频道范围已更新，已重新载入第一页。");
  }
  admin.closure = { ...preview, channels: [...(previous?.channels || []), ...preview.channels] };
  $("closure-preview").closest("details").open = true;
  renderClosure();
  $("closure-preview").focus();
}

async function changeState(project, state, closure) {
  const token = admin.token;
  const body = { state, grant_epoch: project.grant_epoch };
  if (closure) body.channel_revision = closure.channel_revision;
  const receipt = await json(token, `${endpoint(project)}/state`, "PUT", body);
  if (admin.token !== token || admin.project !== project) return;
  await refreshAdmin(project.link_id);
  if (admin.token !== token || admin.project?.link_id !== project.link_id) return;
  if (admin.archive) await refreshArchive();
  if (state === "closed") $("closure-receipt").focus();
  feedback(state === "closed" ? `合作已关闭 · 关闭代际 ${receipt.closure_epoch}。可查看审计和归档回执。` : "合作状态已更新。");
}

async function loadGrants() {
  const project = admin.project;
  const { items } = await json(admin.token, `${endpoint(project)}/grants`);
  if (admin.project !== project) return;
  const active = items.filter((grant) => grant.active).length;
  const isHost = project.my_side === "host";
  const capacity = isHost ? "主持方" : `合作方席位上限 ${project.seat_limit}`;
  const managingOrganization = isHost
    ? `${project.host_tenant}/${project.host_app}`
    : `${project.peer_tenant}/${project.peer_app}`;
  const rows = items.map((grant) => {
    const expiry = element("time", displayDate(grant.expires_at));
    expiry.dateTime = grant.expires_at;
    const details = element("small", `${managingOrganization} · 职责 ${grant.duty_role} · 到期 `);
    details.append(expiry);
    const button = rowButton(
      `${grant.display_name} · 用户 ${grant.user_id} · ${grant.active ? "有效" : "失效"} · v${grant.grant_version}`, undefined, () => {
      const fields = $("change-grant").elements;
      fields.user.value = grant.user_id;
      fields.version.value = grant.grant_version;
      fields.role.value = grant.duty_role;
      fields.expiry.value = localDate(grant.expires_at);
    });
    button.append(details);
    return button;
  });
  rows.unshift(element("p", `当前列表有效 ${active} 项 · ${capacity}`, "muted"));
  $("admin-grants").replaceChildren(...rows);
}

async function loadAudit() {
  const project = admin.project;
  const { items } = await json(admin.token, `${endpoint(project)}/audit`);
  if (admin.project !== project) return;
  list($("audit"), items.slice().reverse().map((event) => {
    const row = element("li", "");
    row.append(element("p", `${events[event.action] || event.action} · 授权代际 ${event.grant_epoch}`),
      element("small", `#${event.id} · 组织 ${event.actor.tenant_id} · ${displayDate(event.occurred_at)}`));
    if (event.detail) {
      const details = element("details", "");
      details.append(element("summary", "业务回执"), element("code", JSON.stringify(event.detail)));
      row.append(details);
    }
    return row;
  }), "还没有审计记录。");
}

function renderArchive() {
  const archive = admin.archive;
  const proof = $("export-proof");
  proof.hidden = !archive;
  $("refresh-export").hidden = !archive;
  $("download-export").hidden = archive?.state !== "ready";
  $("export-next").hidden = archive?.state !== "ready" || !archive?.has_more;
  $("retry-export").hidden = archive?.state !== "failed";
  if (!archive) return;
  proof.replaceChildren(element("p", `归档 #${archive.export_id} · ${archiveStates[archive.state] || archive.state} · ${archive.item_count} 条消息`));
  if (archive.archive_digest) proof.append(element("code", `SHA-256 ${archive.archive_digest}`));
  if (archive.last_error) proof.append(element("p", archive.last_error));
}

function renderExportPreview() {
  const view = $("export-preview");
  view.hidden = !admin.preview;
  $("request-export").hidden = !admin.preview;
  view.textContent = admin.preview ? `本组织有 ${admin.preview.item_count} 条可归档消息 · 截至项目序号 ${admin.preview.snapshot_project_seq}` : "";
}

async function previewArchive() {
  const project = admin.project;
  const preview = await json(admin.token, `${endpoint(project)}/export-preview`);
  if (admin.project !== project) return;
  admin.preview = { ...preview, epoch: project.grant_epoch };
  renderExportPreview();
}

async function requestArchive(continuation = false) {
  const project = admin.project;
  const input = continuation ? { after_project_seq: admin.archive.through_project_seq, snapshot_project_seq: admin.archive.snapshot_project_seq }
    : { snapshot_project_seq: admin.preview.snapshot_project_seq };
  const archive = await json(admin.token, `${endpoint(project)}/exports`, "POST", input, { "Idempotency-Key": key() });
  if (admin.project !== project) return;
  admin.archive = archive;
  admin.preview = null;
  renderExportPreview();
  renderArchive();
  feedback("归档请求已受理。生成后可刷新回执并下载文件。");
  await loadAudit();
}

async function refreshArchive() {
  const project = admin.project;
  const id = admin.archive.export_id;
  const archive = await json(admin.token, `${endpoint(project)}/exports/${id}`);
  if (admin.project !== project || admin.archive?.export_id !== id) return;
  admin.archive = archive;
  renderArchive();
}

form("admin-login", async (data) => {
  admin.token = data.get("token").trim();
  try {
    await refreshAdmin();
  } catch (error) {
    admin.token = "";
    throw error;
  }
  $("admin-login").reset();
  $("admin-login").hidden = true;
  $("admin-workspace").hidden = false;
});

action($("admin-logout"), () => {
  adminSession++;
  Object.assign(admin, { token: "", links: [], spaces: [], project: null, archive: null, preview: null, closure: null });
  inviteForm.reset();
  $("invite-spaces").replaceChildren();
  $("admin-invitations").replaceChildren();
  setInviteDates();
  renderInvitePreview();
  renderClosure();
  $("closure-receipt").hidden = true;
  $("closure-receipt").textContent = "";
  $("admin-workspace").hidden = true;
  $("admin-login").hidden = false;
  $("grant-proof").hidden = true;
  $("diagnostics-query").reset();
  $("diagnostics-result").hidden = true;
  for (const id of ["diagnostics-scope", "diagnostics-window", "diagnostics-delivery", "diagnostics-capacity", "diagnostics-nodes"]) $(id).replaceChildren();
});
form("diagnostics-query", async (data) => {
  const session = adminSession;
  const query = new URLSearchParams({ window_minutes: data.get("window") });
  const report = await json(admin.token, `/v1/admin/diagnostics?${query}`);
  if (adminSession === session) renderDiagnostics(report);
});
action($("admin-refresh"), async () => { await refreshAdmin(); if (admin.archive) await refreshArchive(); });
action($("load-audit"), loadAudit);
action($("closure-more"), () => previewClosure(true));
action($("closure-cancel"), () => {
  admin.closure = null;
  renderClosure();
  $("open-closure-preview")?.focus();
});
action($("closure-confirm"), async () => {
  const project = admin.project;
  const preview = admin.closure;
  if (!preview || preview.next_after) return;
  try {
    await changeState(project, "closed", preview);
  } catch (error) {
    if (admin.project === project && error.status === 409) {
      admin.closure = null;
      renderClosure();
      await previewClosure();
      throw new Error("关闭范围已变化，请核对后重新确认。");
    }
    throw error;
  }
});
action($("preview-export"), previewArchive);
action($("request-export"), () => requestArchive());
action($("export-next"), () => requestArchive(true));
action($("refresh-export"), refreshArchive);
action($("retry-export"), async () => {
  await request(admin.token, `${endpoint()}/exports/${admin.archive.export_id}/retry`, { method: "POST" });
  await refreshArchive();
});
action($("download-export"), async () => {
  const token = admin.token;
  const archive = admin.archive;
  const path = `${endpoint()}/exports/${archive.export_id}`;
  try {
    const pass = await json(token, `${path}/grant`, "POST");
    const response = await request(token, `${path}/content`, { headers: { "X-Export-Token": pass.token } });
    if (response.headers.get("X-Archive-SHA256") !== archive.archive_digest) throw new Error("归档摘要与回执不一致。");
    if (crypto.subtle) {
      const digest = await crypto.subtle.digest("SHA-256", await response.clone().arrayBuffer());
      const actual = Array.from(new Uint8Array(digest), byte => byte.toString(16).padStart(2, "0")).join("");
      if (actual !== archive.archive_digest) throw new Error("归档文件内容与回执摘要不一致。");
    }
    if (admin.token === token) await saveResponse(response, `project-archive-${archive.export_id}.json`);
  } finally {
    if (admin.token === token && admin.archive?.export_id === archive.export_id) await refreshArchive();
  }
});

form("create-space", async (data) => {
  const space = await json(admin.token, "/v1/admin/shared-spaces", "POST", Object.fromEntries(data));
  $("create-space").reset();
  await refreshAdmin();
  $("invite-spaces").value = String(space.space_id);
  renderInvitePreview();
  feedback(`空间 #${space.space_id} 已创建。`);
});

const inviteForm = $("invite");
function setInviteDates() {
  inviteForm.elements.accept_before.value = localDate(Date.now() + 24 * 60 * 60 * 1000);
  inviteForm.elements.expires_at.value = localDate(Date.now() + 30 * 24 * 60 * 60 * 1000);
}

function renderInvitePreview() {
  const fields = inviteForm.elements;
  const space = admin.spaces.find(item => String(item.space_id) === fields.space.value);
  const preview = $("invite-preview");
  preview.hidden = !space;
  if (!space) {
    preview.replaceChildren();
    return;
  }
  const peer = [fields.peer_tenant.value.trim(), fields.peer_app.value.trim()];
  invitationFacts(preview, [
    ["本方组织与应用", `${space.host_tenant_key}/${space.host_app_key}`],
    ["对方组织与应用", peer.every(Boolean) ? peer.join("/") : "待填写"],
    ["合作用途", space.purpose], ...inviteTerms({
      scope: fields.thread.checked ? ["project:read", "thread:write"] : ["project:read"],
      share_history: fields.history.checked, seat_limit: fields.seat_limit.value || "待填写",
      retention_days: fields.retention_days.value, expires_at: fields.expires_at.value,
      accept_before: fields.accept_before.value,
    }),
  ]);
}

setInviteDates();
inviteForm.addEventListener("input", renderInvitePreview);
form("invite", async (data) => {
  const space = identifier(data.get("space"));
  const input = { peer_tenant: data.get("peer_tenant"), peer_app: data.get("peer_app"), seat_limit: identifier(data.get("seat_limit")),
    scope: ["project:read"], share_history: data.has("history"), retention_days: identifier(data.get("retention_days"), true),
    accept_before: absoluteDate(data.get("accept_before")), expires_at: absoluteDate(data.get("expires_at")) };
  if (data.has("thread")) input.scope.push("thread:write");
  const invite = await json(admin.token, `/v1/admin/shared-spaces/${space}/invitations`, "POST", input, { "Idempotency-Key": key() });
  feedback(`邀请 #${invite.invitation_id} 已发给 ${input.peer_tenant}/${input.peer_app}。`);
});

function renderChannelPreview() {
  const fields = $("create-channel").elements;
  const audience = fields.audience.value === "host" ? "合作组织看不到该频道。"
    : (fields.history_from.value === "join" ? "新访客只能看到加入后的记录。" : "新访客能看到频道历史，需要双方已签认共享历史。");
  $("channel-preview").textContent = audience;
}

$("create-channel").addEventListener("change", renderChannelPreview);
form("create-channel", async (data) => {
  const result = await json(admin.token, `${endpoint()}/channels`, "POST", Object.fromEntries(data));
  $("create-channel").reset();
  renderChannelPreview();
  feedback(`频道 #${result.channel_id} 已创建。`);
});

form("change-grant", async (data, operation) => {
  const project = admin.project;
  const input = { user_id: identifier(data.get("user")), expected_version: identifier(data.get("version"), true), revoke: operation === "revoke" };
  if (!input.revoke) {
    input.duty_role = data.get("role");
    input.expires_at = absoluteDate(data.get("expiry"));
  }
  const receipt = await json(admin.token, `${endpoint(project)}/grants`, "POST", input, { "Idempotency-Key": key() });
  await refreshAdmin(project.link_id);
  const proof = $("grant-proof");
  proof.hidden = false;
  proof.replaceChildren(element("p", `用户 ${receipt.user_id} · ${receipt.revoked ? "已撤权" : "已授权"} · 版本 ${receipt.grant_version} · 授权代际 ${receipt.grant_epoch} · 有效席位 ${receipt.active_seats}`));
  for (const device of receipt.device_authorizations || []) {
    proof.append(element("p", `设备 #${device.device_id} · 上次成功鉴权代际 ${device.grant_epoch} · ${displayDate(device.authorized_at)}`));
  }
  if (receipt.more_device_authorizations) proof.append(element("p", "本次回执显示最近的 100 台设备。"));
  $("change-grant").elements.version.value = receipt.grant_version;
  if (admin.archive) await refreshArchive();
});
