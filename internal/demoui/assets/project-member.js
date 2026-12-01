import { $, action, displayDate, element, feedback, form, identifier, json, key, list, request, rowButton, saveResponse } from "./project-common.js";
import {showDuty} from "./project-duty.js";

const member = { token: "", session: null, links: [], project: null, channels: [], channel: null, thread: null, quote: null };
const drafts = new Map();
const pendingSends = new Map();
const threadRead = new Map();
let timeline = newTimeline();
let threadView = newTimeline();
let searchCursor = "";
let searchQuery = "";
let searchPolicy = null;
let timelineNeedsReconnect = false;

function newTimeline() {
  return { items: [], cursor: "", epoch: null, pendingAfter: null, request: 0 };
}

function updateChannelConnection(message, reconnect = false) {
  timelineNeedsReconnect = reconnect;
  $("channel-connection").textContent = message;
  $("timeline-refresh").textContent = reconnect ? "重新连接频道" : "更新消息";
}

function showPane(pane, focus) {
  $("member-workspace").dataset.memberPane = pane;
  $("member-details").hidden = pane !== "details";
  $("channel-details-open").setAttribute("aria-expanded", String(pane === "details"));
  focus?.focus();
}

function draftKey(channel = member.channel, thread = member.thread) {
  return `${channel.channel_id}/${thread || 0}`;
}

function restoreDraft() {
  $("message-body").value = member.channel ? drafts.get(draftKey()) || "" : "";
}

function discardChannelDrafts(channel) {
  if (!channel) return;
  const prefix = `${channel.channel_id}/`;
  for (const data of [drafts, pendingSends, threadRead]) {
    for (const key of data.keys()) if (key.startsWith(prefix)) data.delete(key);
  }
}

function resetSearch() {
  searchCursor = "";
  searchQuery = "";
  searchPolicy = null;
  $("search-results").hidden = true;
  $("search-list").replaceChildren();
  $("search-more").hidden = true;
}

function resetThread(restore = false) {
  member.thread = null;
  member.quote = null;
  threadView = newTimeline();
  $("thread").hidden = true;
  $("thread-messages").replaceChildren();
  $("thread-tasks").hidden = true;
  $("thread-tasks").replaceChildren();
  $("task-draft").hidden = true;
  $("task-draft").replaceChildren();
  for (const id of ["thread-unread", "thread-mark-read", "thread-more"]) $(id).hidden = true;
  clearMentionPreview();
  $("clear-reference").hidden = true;
  $("compose-title").textContent = "新消息";
  if (restore) {
    $("compose").reset();
    restoreDraft();
  }
  renderPendingSend();
}

function clearMentionPreview() {
  $("mention-scope").textContent = "";
  $("mention-candidates").replaceChildren();
}

function resetChannel() {
  $("duty-entry").replaceChildren();
  member.channel = null;
  timeline = newTimeline();
  showPane("list");
  $("member-channel").hidden = true;
  $("channel-details-open").hidden = true;
  $("channel-facts").replaceChildren();
  $("channel-title").textContent = "";
  $("channel-scope").textContent = "";
  $("message-audience").textContent = "";
  updateChannelConnection("");
  $("timeline").replaceChildren();
  $("timeline-more").hidden = true;
  $("timeline-latest").hidden = true;
  $("mentions").hidden = true;
  $("mentions").replaceChildren();
  $("legacy-tools").hidden = true;
  $("legacy-tools").open = false;
  $("legacy-preview").hidden = true;
  $("legacy-preview").replaceChildren();
  $("legacy-publication").reset();
  $("compose").reset();
  resetThread();
}

function resetProject() {
  member.project = null;
  member.channels = [];
  $("member-heading").textContent = "选择一个项目";
  $("authority").textContent = "";
  $("search").reset();
  $("search").hidden = true;
  resetSearch();
  resetChannel();
  $("member-channels").replaceChildren();
}

function renderMemberLinks() {
  list($("member-links"), member.links.map((link) => rowButton(
    `${link.space_title} · ${link.host_tenant} / ${link.peer_tenant}`, link.link_id === member.project?.link_id,
    () => chooseProject(link),
  )), "当前设备没有有效的项目授权。");
}

function renderChannels() {
  list($("member-channels"), member.channels.map((channel) => rowButton(
    `${channel.title} · ${channel.audience === "host" ? "内部" : "共享"}`, channel.channel_id === member.channel?.channel_id,
    () => chooseChannel(channel),
  )), "当前没有可见频道。");
}

async function access(operation) {
  const { token, project, channel } = member;
  try {
    return await operation(token);
  } catch (error) {
    if (token !== member.token || project !== member.project || channel !== member.channel) throw error;
    if (error.status === 404 || error.status === 401) {
      if (error.status === 401) {
        drafts.clear();
        pendingSends.clear();
        threadRead.clear();
      } else {
        for (const previous of member.channels) discardChannelDrafts(previous);
      }
      resetProject();
      const links = error.status === 404 ? (await json(token, "/v1/shared-projects").catch(() => ({ items: [] }))).items : [];
      if (token === member.token && !member.project) {
        member.links = links;
        renderMemberLinks();
        $("member-refresh").focus();
      }
    } else if (error.code === "refresh_shared_cursor") {
      discardChannelDrafts(channel);
      resetSearch();
      resetChannel();
      renderChannels();
    }
    throw error;
  }
}

async function refreshProjects(restore = false) {
  const { token, project, channel } = member;
  const active = () => token === member.token && project === member.project && channel === member.channel;
  if (channel) updateChannelConnection("重新验证频道权限…");
  resetSearch();
  try {
    const { items } = await access((token) => json(token, "/v1/shared-projects"));
    if (!active()) return;
    member.links = items;
    if (!restore || !project) {
      renderMemberLinks();
      return;
    }
    const link = items.find((link) => link.link_id === project.link_id);
    if (!link) {
      for (const previous of member.channels) discardChannelDrafts(previous);
      resetProject();
      renderMemberLinks();
      feedback("重新鉴权完成。此前打开的项目已不可访问。", true);
      $("member-refresh").focus();
      return;
    }
    const { items: channels } = await access((token) => json(token, `/v1/partner-links/${link.link_id}/channels`));
    if (!active()) return;
    const updatedChannel = channels.find((item) => item.channel_id === channel?.channel_id);
    for (const previous of member.channels) {
      if (!channels.some((item) => item.channel_id === previous.channel_id)) discardChannelDrafts(previous);
    }
    Object.assign(project, link);
    member.channels = channels;
    renderMemberLinks();
    if (updatedChannel) {
      Object.assign(channel, updatedChannel);
      renderChannelScope();
      await loadTimeline();
      if (active() && member.thread) await loadThread();
    } else if (channel) {
      resetChannel();
      feedback("重新鉴权完成。此前打开的频道已不可访问。", true);
    }
    renderChannels();
  } catch (error) {
    if (active() && channel) updateChannelConnection("连接中断，等待重新连接", true);
    throw error;
  }
}

async function chooseProject(link) {
  resetProject();
  member.project = link;
  renderMemberLinks();
  $("member-heading").textContent = link.space_title;
  const days = Math.max(1, Math.ceil((new Date(link.expires_at).getTime() - Date.now()) / 86400000));
  $("authority").textContent = `合作还剩约 ${days} 天 · ${displayDate(link.expires_at)} 到期`;
  $("search").hidden = false;
  const page = await access((token) => json(token, `/v1/partner-links/${link.link_id}/channels`));
  if (member.project !== link) return;
  member.channels = page.items;
  renderChannels();
}

function messagePath(channel = member.channel) {
  return `${channelEndpoint(channel)}/messages`;
}

function channelEndpoint(channel = member.channel) {
  return `/v1/shared-channels/${channel.channel_id}`;
}

async function chooseChannel(channel, through = 0) {
  resetChannel();
  member.channel = channel;
  if (channel.audience==="shared") {
    const panel=element("div","");
    $("duty-entry").append(rowButton("打开值守台",undefined,()=>showDuty(panel,member.token,member.session,channel,openThread)),panel);
  }
  renderChannels();
  $("member-channel").hidden = false;
  $("channel-details-open").hidden = false;
  renderChannelScope();
  restoreDraft();
  renderPendingSend();
  showPane("messages", $("channel-title"));
  await loadTimeline(false, through);
}

function organization(side) {
  const prefix = side === "host" ? "host" : "peer";
  return `${member.project[`${prefix}_tenant`]}/${member.project[`${prefix}_app`]}`;
}

function renderChannelScope() {
  const { channel, project } = member;
  $("member-heading").textContent = project.space_title;
  $("channel-title").textContent = channel.title;
  const host = organization("host");
  const peer = organization("peer");
  const shared = channel.audience === "shared";
  const audience = shared ? `${host}、${peer}` : host;
  const history = channel.history_from === "join" ? "从本人加入后读取" : "从频道最早处读取";
  $("channel-scope").textContent = `${shared ? "共享频道" : "组织内频道"} · ${audience}`;
  $("message-audience").textContent = `发送至 ${audience}`;
  $("channel-facts").replaceChildren(
    element("dt", "频道"), element("dd", `${channel.title} · #${channel.channel_id}`),
    element("dt", "本方组织"), element("dd", organization(project.my_side)),
    element("dt", "当前授权主体"), element("dd", `${member.session.display_name} · 用户 ${member.session.user_id}`),
    element("dt", "接收组织"), element("dd", audience),
    element("dt", "历史起点"), element("dd", history),
  );
  $("legacy-tools").hidden = project.my_side !== "host" || !shared;
}

function messageNode(item, thread = false) {
  const node = element("li", "");
  node.dataset.seq = item.seq;
  if (item.withdrawn) {
    node.classList.add("thread-withdrawn");
    node.append(element("small", `#${item.seq} · 已撤回`));
    return node;
  }
  const external = item.sender_tenant !== member.session.tenant_id;
  const own = member.project.my_side;
  const sender = external ? (own === "host" ? "peer" : "host") : own;
  node.append(
    element("small", external ? "合作组织" : "本方组织", `sender-side${external ? " external" : ""}`),
    element("small", ` ${organization(sender)} · 成员 ${item.sender_user} · ${displayDate(item.created_at)} · #${item.seq}`),
  );
  if (item.root_seq) node.append(element("small", ` · 回复 #${item.root_seq}`));
  if (item.quote_seq) node.append(element("small", ` · 引用 #${item.quote_seq}`));
  if (thread) {
    const status = element("small", "已送达", "thread-delivered");
    status.title = "已写入共享频道，授权成员可见";
    node.append(status);
  }
  node.append(element("p", item.body));
  const actions = element("div", "", "actions");
  if (!thread) actions.append(rowButton("打开讨论", undefined, () => openThread(item.root_seq || item.seq)));
  if (member.channel.audience === "shared" && member.project.can_write)
    actions.append(rowButton("创建待办", undefined, () => openTaskDraft(item)));
  actions.append(rowButton("引用", undefined, () => {
    member.quote = item.seq;
    updateComposer();
    $("message-body").focus();
  }));
  for (const file of item.attachments || []) {
    const attachment = element("div", "", "attachment");
    attachment.append(
      rowButton(`下载 ${file.filename}`, undefined, () => downloadFile(item.seq, file)),
      element("small", `${file.content_type} · ${new Intl.NumberFormat("zh-CN").format(file.size)} 字节`),
    );
    actions.append(attachment);
  }
  node.append(actions);
  return node;
}

async function openTaskDraft(item) {
  const channel = member.channel;
  const path = `/v1/shared-channels/${channel.channel_id}/messages/${item.seq}/task`;
  const preview = await access(token => json(token,path));
  if (member.channel !== channel) return;
  const connection = preview.connection;
  const panel = $("task-draft");
  panel.hidden = false;
  panel.replaceChildren(element("h3", `从消息 #${item.seq} 创建待办`));
  const cancel = rowButton("取消",undefined,() => { panel.hidden = true; panel.replaceChildren(); });
  if (!connection.active) {
    panel.append(element("p","等待双方管理员批准频道与队列连接。"),cancel);
    return;
  }
  const editor = element("form", "", "fields");
  const makeField = (label, kind, type) => {
    const input = element(kind, "");
    if (type) input.type = type;
    const caption = element("label",label);
    caption.append(input);
    editor.append(caption);
    return input;
  };
  const title = makeField("待办标题","input","text");
  title.maxLength = 160;
  title.required = true;
  const assignee = makeField("负责组织","select");
  for (const [id,side] of [[connection.host_app,"host"],[connection.peer_app,"peer"]]) assignee.add(new Option(organization(side),id));
  if (member.project.my_side === "host") assignee.value = connection.peer_app;
  const date = makeField("截止日期","input","date");
  const excerptText = element("p",Array.from(item.body).slice(0,400).join(""));
  excerptText.hidden = true;
  let excerpt;
  if (connection.allow_excerpt) {
    excerpt = makeField("发送这段消息摘录","input","checkbox");
    excerpt.addEventListener("change", () => { excerptText.hidden = !excerpt.checked; });
    editor.append(excerptText);
  }
  const attachments = new Map();
  for (const file of preview.attachments || []) attachments.set(file.id, makeField(`发送附件引用 ${file.filename}`,"input","checkbox"));
  const confirm = element("button", "确认创建并投递", "primary");
  confirm.type = "submit";
  const requestKey = key();
  editor.append(confirm,cancel);
  editor.addEventListener("submit", async event => {
    event.preventDefault();
    confirm.disabled = true;
    try {
      await access(token => json(token,path,"POST",{
        request_key:requestKey, connection_version:connection.version,title:title.value,
        assignee_app:Number(assignee.value),due_date:date.value,include_excerpt:Boolean(excerpt?.checked),
        attachments:[...attachments].filter(([,control]) => control.checked).map(([id]) => id),
      }));
      if (member.channel !== channel) return;
      if (member.thread === preview.root_seq) {
        panel.hidden = true;
        panel.replaceChildren();
        await loadThread();
      } else await openThread(preview.root_seq);
    } catch (error) {
      feedback(error.message,true);
    } finally {
      confirm.disabled = false;
    }
  });
  panel.append(element("p",`投递到 ${connection.queue} · 连接版本 ${connection.version}`),editor);
  title.focus();
}

function renderThreadTasks(tasks) {
  const panel = $("thread-tasks");
  panel.hidden = tasks.length === 0;
  panel.replaceChildren();
  if (panel.hidden) return;
  panel.append(element("h4","线程待办"));
  const states = {queued:"待投递",checking:"待查单",failed:"投递失败",accepted:"已受理",in_progress:"处理中",
    completed:"已完成",closed:"已关闭",cancelled:"已取消"};
  for (const task of tasks) {
    const details = element("details", "");
    details.open = true;
    details.dataset.taskId = task.id;
    details.append(element("summary",`${task.title} · ${states[task.status]}`),
      element("p",`待办 ${task.external_id || "#" + task.id} · ${task.due_date ? "截止 " + task.due_date + " · " : ""}更新于 ${displayDate(task.changed_at)}`));
    details.append(rowButton(`定位原消息 #${task.source_seq}`,undefined,async () => {
      const state = threadView;
      let source = $("thread-messages").querySelector(`[data-seq="${task.source_seq}"]`);
      while (!source && !$("thread-more").hidden) {
        const cursor = state.cursor;
        await loadThread(true);
        if (threadView !== state || state.cursor === cursor) return;
        source = $("thread-messages").querySelector(`[data-seq="${task.source_seq}"]`);
      }
      if (!source) return;
      source.tabIndex = -1;
      source.focus();
    }));
    if (task.assignee_app === member.session.app_id) {
      const setStatus = async status => {
        await access(token => json(token,`/v1/shared-channels/${task.channel_id}/tasks/${task.id}/status`,"PUT",{status}));
        await loadThread();
      };
      if (task.status === "accepted") details.append(rowButton("开始处理",undefined,() => setStatus("in_progress")));
      if (["accepted","in_progress"].includes(task.status)) details.append(rowButton("标记完成",undefined,() => setStatus("completed")));
      if (["completed","failed"].includes(task.status)) details.append(rowButton("关闭待办",undefined,() => setStatus("closed")));
    }
    panel.append(details);
  }
}

function readingPosition() {
  const target = $("timeline");
  if (target.scrollHeight - target.clientHeight - target.scrollTop <= 16) return null;
  const top = target.getBoundingClientRect().top;
  const anchor = Array.from(target.querySelectorAll("[data-seq]")).find((node) => node.getBoundingClientRect().bottom > top);
  return anchor ? { seq: Number(anchor.dataset.seq), offset: anchor.getBoundingClientRect().top - top } : null;
}

function renderTimeline(position) {
  const target = $("timeline");
  const nodes = [];
  const formatDay = new Intl.DateTimeFormat("zh-CN", { dateStyle: "long" });
  let lastDay, unreadCount = 0;
  for (const item of timeline.items) {
    const day = formatDay.format(new Date(item.created_at));
    if (day !== lastDay) nodes.push(element("li", day, "timeline-divider"));
    lastDay = day;
    if (timeline.pendingAfter !== null && item.seq > timeline.pendingAfter) {
      if (!unreadCount) nodes.push(element("li", "以下为新消息", "timeline-divider new-boundary"));
      unreadCount++;
    }
    nodes.push(messageNode(item));
  }
  target.replaceChildren(...(nodes.length ? nodes : [element("li", "频道还没有当前授权可见的消息。", "muted")]));
  const anchor = position && Array.from(target.querySelectorAll("[data-seq]")).find((node) => Number(node.dataset.seq) >= position.seq);
  if (anchor) target.scrollTop += anchor.getBoundingClientRect().top - target.getBoundingClientRect().top - position.offset;
  else target.scrollTop = target.scrollHeight;
  const latest = $("timeline-latest");
  latest.textContent = `${unreadCount} 条新消息，跳到最新`;
  latest.hidden = !unreadCount;
}

async function loadTimeline(append = false, through = 0) {
  const { channel } = member;
  if (!channel) return;
  const state = timeline;
  const job = ++state.request;
  const active = () => member.channel === channel && timeline === state && state.request === job;
  const lastSeq = state.items.at(-1)?.seq || 0;
  const horizon = Math.max(lastSeq, through);
  const items = new Map((append ? state.items : []).map((item) => [item.seq, item]));
  let cursor = append ? state.cursor : "";
  let epoch = append ? state.epoch : null;
  let page;
  updateChannelConnection(state.epoch === null ? "正在连接…" : "正在补拉消息…");
  try {
    do {
      const query = cursor ? `?cursor=${encodeURIComponent(cursor)}` : "";
      page = await access((token) => json(token, `${messagePath(channel)}${query}`));
      if (!active()) return;
      epoch ??= page.grant_epoch;
      for (const item of page.items) items.set(item.seq, item);
      cursor = page.cursor;
    } while (!append && page.has_more && page.items.at(-1)?.seq <= horizon);
  } catch (error) {
    if (active()) updateChannelConnection("连接中断，等待重新连接", true);
    throw error;
  }
  if (state.epoch !== null && state.epoch !== epoch) {
    state.pendingAfter = null;
    const prefix = `${channel.channel_id}/`;
    for (const key of threadRead.keys()) if (key.startsWith(prefix)) threadRead.delete(key);
    resetSearch();
    resetThread(true);
  }
  const position = state.epoch === epoch ? readingPosition() : null;
  if (!append && position && items.size && [...items.keys()].at(-1) > lastSeq) state.pendingAfter ??= lastSeq;
  if (!position) state.pendingAfter = null;
  state.items = [...items.values()];
  state.cursor = cursor;
  state.epoch = epoch;
  $("authority").textContent = `授权代际 ${epoch} · 合作 ${displayDate(member.project.expires_at)} 到期`;
  updateChannelConnection("已同步");
  $("timeline-more").hidden = !page.has_more;
  renderTimeline(position);
}

function updateComposer() {
  $("compose-title").textContent = member.thread ? `回复主题 #${member.thread}` : "新消息";
  if (member.quote) $("compose-title").textContent += ` · 引用 #${member.quote}`;
  $("clear-reference").hidden = !member.quote;
}

async function openThread(root) {
  resetThread();
  member.thread = root;
  $("compose").reset();
  restoreDraft();
  renderPendingSend();
  $("thread-title").textContent = `主题 #${root}`;
  $("thread").hidden = false;
  updateComposer();
  await loadThread();
}

function renderThread() {
  const after = threadRead.get(draftKey()) || 0;
  const items = threadView.items;
  const unread = items.find((item) => item.root_seq && item.seq > after && !item.withdrawn
    && (item.sender_tenant !== member.session.tenant_id || item.sender_user !== member.session.user_id));
  const nodes = [];
  for (const item of items) {
    if (item === unread) nodes.push(element("li", "以下为未读回复", "timeline-divider new-boundary"));
    nodes.push(messageNode(item, true));
  }
  $("thread-messages").replaceChildren(...nodes);
  $("thread-unread").hidden = !unread;
  $("thread-mark-read").hidden = !unread;
  if (unread) $("thread-unread").dataset.seq = unread.seq;
}

async function loadThread(append = false) {
  const { channel, thread } = member;
  if (!channel || !thread) return;
  const state = threadView;
  const job = ++state.request;
  const horizon = Math.max(state.items.at(-1)?.seq || 0, threadRead.get(draftKey()) || 0);
  const items = append ? [...state.items] : [];
  let cursor = append ? state.cursor : "";
  let page;
  do {
    const query = new URLSearchParams({ withdrawals: "1" });
    if (cursor) query.set("cursor", cursor);
    page = await access((token) => json(token, `/v1/shared-channels/${channel.channel_id}/threads/${thread}?${query}`));
    if (threadView !== state || state.request !== job) return;
    items.push(...page.items);
    cursor = page.cursor;
  } while (!append && page.has_more && page.items.at(-1)?.seq <= horizon);
  state.items = items;
  state.cursor = cursor;
  $("thread-more").hidden = !page.has_more;
  renderThread();
  renderThreadTasks(page.tasks || []);
}

async function search(append = false) {
  const project = member.project;
  const q = searchQuery;
  const cursor = append ? searchCursor : "";
  if (!append) $("search-list").replaceChildren();
  const page = await searchPage(project, q, cursor);
  if (member.project !== project || searchQuery !== q) return;
  if (append && searchPolicy !== page.policy_rev) {
    resetSearch();
    searchQuery = q;
    await search();
    return;
  }
  searchPolicy = page.policy_rev;
  $("search-results").hidden = false;
  $("search-revision").textContent = `检索策略版本 ${searchPolicy}`;
  $("search-more").hidden = !page.has_more;
  if (!page.items.length && !append) $("search-list").append(element("p", "没有匹配的可见内容。", "muted"));
  for (const item of page.items) {
    const row = element("article", "");
    const date = element("time", displayDate(item.created_at));
    date.dateTime = item.created_at;
    const metadata = element("small", `${project.space_title} / ${item.channel_title} · #${item.seq} · `);
    metadata.append(date);
    row.append(
      metadata,
      element("p", item.snippet),
      rowButton(`定位消息 #${item.seq}`, undefined, () => openSearchResult(project, q, cursor, item)),
    );
    $("search-list").append(row);
  }
  searchCursor = page.search_cursor;
}

function searchPage(project, q, cursor) {
  const params = new URLSearchParams({ q });
  if (cursor) params.set("cursor", cursor);
  return access((token) => json(token, `/v1/partner-links/${project.link_id}/search?${params}`));
}

async function openSearchResult(project, q, cursor, item) {
  const page = await searchPage(project, q, cursor);
  if (member.project !== project || searchQuery !== q) return;
  const channel = member.channels.find((channel) => channel.channel_id === item.channel_id);
  resetSearch();
  if (!channel || !page.items.some((hit) => hit.channel_id === item.channel_id && hit.seq === item.seq)) {
    await loadTimeline();
    feedback("此搜索结果已不可访问。", true);
    return;
  }
  if (member.channel === channel) await loadTimeline(false, item.seq);
  else await chooseChannel(channel, item.seq);
  const message = $("timeline").querySelector(`[data-seq="${item.seq}"]`);
  if (member.channel !== channel || !message) return;
  message.tabIndex = -1;
  message.focus({ preventScroll: true });
  message.scrollIntoView({ block: "nearest" });
}

async function downloadFile(seq, file) {
  const path = `${messagePath()}/${seq}/attachments/${file.id}/grant`;
  await access(async (token) => {
    const pass = await json(token, path, "POST");
    const body = await request(token, "/v1/shared-attachment-content", { headers: { "X-Attachment-Token": pass.token } });
    if (token === member.token) await saveResponse(body, file.filename);
  });
}

async function previewMentions() {
  const { channel, thread } = member;
  const { mention_side, mention_role } = $("compose").elements;
  const side = mention_side.value;
  const query = new URLSearchParams({ side });
  const role = mention_role.value.trim();
  if (role) query.set("duty_role", role);
  if (thread) query.set("root_seq", thread);
  const { items } = await access((token) => json(token, `${channelEndpoint(channel)}/mention-candidates?${query}`));
  if (member.channel !== channel || member.thread !== thread || mention_side.value !== side || mention_role.value.trim() !== role) return;
  const mySide = member.project.my_side;
  $("mention-scope").textContent = organization(side === "own" ? mySide : (mySide === "host" ? "peer" : "host"));
  list($("mention-candidates"), items.map((candidate) => {
    const check = element("input", "");
    check.type = "checkbox";
    check.name = "mention_user";
    check.value = candidate.user_id;
    const label = element("label", "", "check");
    label.append(check, document.createTextNode(`${candidate.display_name} · ${candidate.duty_role} · 用户 ${candidate.user_id}`));
    return label;
  }), "当前组织没有能看到此内容的其他成员。");
}

async function loadMentions() {
  const channel = member.channel;
  const { items } = await access((token) => json(token, `${channelEndpoint(channel)}/mentions`));
  if (member.channel !== channel) return;
  $("mentions").hidden = false;
  list($("mentions"), items.map((item) => rowButton(`消息 #${item.seq} · 来自用户 ${item.sender_user} · ${displayDate(item.created_at)}`,
    undefined, () => openThread(item.root_seq || item.seq))), "此频道没有可见提醒。");
}

async function uploadFile(token, entry) {
  const { file } = entry;
  if (!entry.id) {
    if (!crypto.subtle) throw new Error("附件上传需要 HTTPS 或本机回环地址。");
    const hashes = new Uint8Array(await crypto.subtle.digest("SHA-256", await file.arrayBuffer()));
    const sha256 = Array.from(hashes, (value) => value.toString(16).padStart(2, "0")).join("");
    const data = { filename: file.name, content_type: file.type || "application/octet-stream", size: file.size, sha256 };
    const attachment = await json(token, "/v1/attachments", "POST", data);
    entry.id = attachment.id;
  }
  if (!entry.ready) {
    await request(token, `/v1/attachments/${entry.id}/content`, { method: "PUT", body: file });
    entry.ready = true;
  }
  return entry.id;
}

function renderPendingSend() {
  const pending = member.channel && pendingSends.get(draftKey());
  $("pending-send").hidden = !pending;
  $("pending-send-body").textContent = pending ? pending.input.body || pending.files.map(({ file }) => file.name).join("、") : "";
  $("pending-send-state").textContent = pending?.sending ? "↻ 正在发送" : "⚠ 发送未确认";
  $("pending-send-state").dataset.failed = String(!pending?.sending);
  $("send-retry").hidden = !pending || pending.sending;
  $("send-discard").hidden = !pending || pending.sending;
}

async function sendPending(pending) {
  if (!pending || pending.sending) return;
  const { channel, thread, scope, input } = pending;
  const { token } = member;
  pending.sending = true;
  renderPendingSend();
  try {
    await access(async (token) => {
      input.attachments = [];
      for (const entry of pending.files) input.attachments.push(await uploadFile(token, entry));
      if (pendingSends.get(scope) !== pending || member.token !== token) return;
      await json(token, messagePath(channel), "POST", input);
    });
  } finally {
    pending.sending = false;
    renderPendingSend();
  }
  if (token !== member.token || pendingSends.get(scope) !== pending) return;
  pendingSends.delete(scope);
  renderPendingSend();
  if (drafts.get(scope) === input.body) drafts.delete(scope);
  if (member.channel?.channel_id !== channel.channel_id) return;
  if (member.thread === thread && $("message-body").value === input.body) {
    $("compose").reset();
    clearMentionPreview();
    member.quote = null;
    updateComposer();
  }
  await loadTimeline();
  if (thread && member.thread === thread) await loadThread();
}

form("member-login", async (data) => {
  const response = await json("", "/v1/sessions", "POST", Object.fromEntries(data));
  member.token = response.token;
  member.session = response.session;
  $("member-login").reset();
  $("member-login").hidden = true;
  $("member-workspace").hidden = false;
  $("member-identity").textContent = `${data.get("tenant")}/${data.get("app")} · ${response.session.display_name} · 用户 ${response.session.user_id} · 设备 ${response.session.device_key}`;
  await refreshProjects();
});

action($("member-logout"), () => {
  member.token = "";
  member.session = null;
  member.links = [];
  drafts.clear();
  pendingSends.clear();
  threadRead.clear();
  resetProject();
  renderMemberLinks();
  $("member-workspace").hidden = true;
  $("member-login").hidden = false;
});
action($("member-refresh"), () => refreshProjects(true));
action($("member-list-back"), () => showPane("list", $("member-channels").querySelector('[aria-current="true"]')));
action($("channel-details-open"), () => showPane("details", $("member-details-title")));
action($("channel-details-close"), () => showPane("messages", $("channel-details-open")));
action($("timeline-refresh"), async () => {
  if (timelineNeedsReconnect) return refreshProjects(true);
  await loadTimeline();
  await loadThread();
});
action($("mentions-refresh"), loadMentions);
action($("preview-mentions"), previewMentions);
$("compose").elements.mention_side.addEventListener("change", clearMentionPreview);
$("compose").elements.mention_role.addEventListener("input", clearMentionPreview);
action($("timeline-more"), () => loadTimeline(true));
action($("timeline-latest"), () => {
  timeline.pendingAfter = null;
  renderTimeline(null);
  $("timeline").focus();
});
action($("thread-close"), () => resetThread(true));
action($("thread-more"), () => loadThread(true));
action($("thread-unread"), () => {
  const item = $("thread-messages").querySelector(`[data-seq="${$("thread-unread").dataset.seq}"]`);
  if (!item) return;
  item.tabIndex = -1;
  item.focus({ preventScroll: true });
  item.scrollIntoView({ block: "nearest" });
});
action($("thread-mark-read"), () => {
  threadRead.set(draftKey(), threadView.items.at(-1).seq);
  renderThread();
  $("thread-messages").focus();
});
action($("clear-reference"), () => { member.quote = null; updateComposer(); });
action($("search-more"), () => search(true));
action($("send-retry"), () => sendPending(pendingSends.get(draftKey())));
action($("send-discard"), () => {
  pendingSends.delete(draftKey());
  renderPendingSend();
  $("message-body").focus();
});
$("message-body").addEventListener("input", ({ target }) => {
  if (member.channel) drafts.set(draftKey(), target.value);
});
window.addEventListener("offline", () => {
  if (member.channel) updateChannelConnection("连接中断，等待重新连接", true);
});
window.addEventListener("online", () => {
  if (member.channel) updateChannelConnection("网络已恢复，可以重新连接", true);
});

form("search", async (data) => {
  resetSearch();
  searchQuery = data.get("q").trim();
  if (searchQuery) await search();
});

form("compose", async (data) => {
  const { channel, thread, quote } = member;
  const scope = draftKey(channel, thread);
  if (pendingSends.has(scope)) throw new Error("请先处理上方未确认的消息。");
  const body = data.get("body");
  const files = data.getAll("files").filter((file) => file.name);
  if (!body.trim() && !files.length) throw new Error("请输入消息内容或添加附件。");
  if (files.length > 8) throw new Error("每条消息最多包含 8 个附件。");
  if (files.some((file) => file.size < 1 || file.size > 10 * 1024 * 1024)) throw new Error("附件必须大于 0 字节且不超过 10 MiB。");
  const input = { client_id: key(), body };
  if (thread) input.root_seq = thread;
  if (quote) input.quote_seq = quote;
  input.mention_users = data.getAll("mention_user").map((value) => identifier(value));
  if (input.mention_users.length > 20) throw new Error("每条消息最多提醒 20 位成员。");
  const pending = { channel, thread, scope, input, files: files.map((file) => ({ file })), sending: false };
  pendingSends.set(scope, pending);
  await sendPending(pending);
});

form("legacy-publication", async (data, operation) => {
  const channel = member.channel;
  const group = identifier(data.get("group_id"));
  const seq = identifier(data.get("source_seq"));
  const base = channelEndpoint(channel);
  if (operation === "preview") {
    $("legacy-preview").hidden = true;
    const preview = await access((token) => json(token, `${base}/publication-preview?group_id=${group}&source_seq=${seq}`));
    if (member.channel !== channel) return;
    $("legacy-preview").textContent = preview.body;
    $("legacy-preview").hidden = false;
    return;
  }
  if (!window.confirm(`将普通群 #${group} 的消息 #${seq} 发布到「${channel.title}」？`)) return;
  const receipt = await access((token) => json(token, `${base}/publications`, "POST", { client_id: key(), group_id: group, source_seq: seq }));
  if (member.channel !== channel) return;
  feedback(`正文已发布为频道消息 #${receipt.seq}。`);
  $("legacy-preview").hidden = true;
  await loadTimeline();
});
