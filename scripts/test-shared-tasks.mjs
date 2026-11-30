import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { join } from "node:path";

const require = createRequire(import.meta.url);
const { chromium } = require(process.env.MESSAGING_PLAYWRIGHT_MODULE || "playwright");
const chunks = [];
for await (const chunk of process.stdin) chunks.push(chunk);
const fixture = JSON.parse(Buffer.concat(chunks));
const browser = await chromium.launch({ executablePath: process.env.MESSAGING_BROWSER_BIN || undefined });

async function screenshot(page, name) {
  if (process.env.MESSAGING_BROWSER_EVIDENCE)
    await page.screenshot({ path: join(process.env.MESSAGING_BROWSER_EVIDENCE, name + ".png") });
}

async function pageAt(width) {
  const page = await browser.newPage({ viewport: { width, height: 900 } });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(fixture.origin + "/demo/project.html");
  return { page, errors };
}

async function login(page, tenant, user) {
  const form = page.locator("#member-login");
  for (const [field, value] of Object.entries({tenant,username:user,password:fixture.password,device_key:"v4-task-browser"}))
    await form.locator(`[name=${field}]`).fill(value);
  await form.getByRole("button",{name:"登录",exact:true}).press("Enter");
  await page.locator("#member-links").getByRole("button",{name:fixture.title,exact:false}).click();
  await page.locator("#member-channels").getByRole("button",{name:fixture.channel,exact:false}).click();
}

try {
  const desktop = await pageAt(1366);
  await login(desktop.page,fixture.host_tenant,"buyer");
  const msg = desktop.page.locator("#timeline [data-seq='2']");
  await msg.getByRole("button",{name:"创建待办",exact:true}).press("Enter");
  const draft = desktop.page.locator("#task-draft");
  await draft.getByLabel("待办标题").fill("浏览器待办");
  await screenshot(desktop.page,"shared-task-create-1366");
  const accepted = desktop.page.waitForResponse(response => response.request().method()==="POST" && response.url().endsWith("/messages/2/task"));
  await draft.getByRole("button",{name:"确认创建并投递"}).press("Enter");
  assert.equal((await accepted).status(),202);
  await desktop.page.locator("#thread-tasks").getByText("浏览器待办 · 待投递").waitFor();
  assert.deepEqual(desktop.errors,[]);

  const mobile = await pageAt(390);
  await login(mobile.page,fixture.peer_tenant,"supplier");
  await mobile.page.locator("#timeline [data-seq='1']").getByRole("button",{name:"打开讨论"}).press("Enter");
  const task = mobile.page.locator("#thread-tasks");
  await task.getByText("确认补发 · 已完成",{exact:true}).waitFor();
  assert.match(await task.textContent(),/PO-1/);
  await task.getByRole("button",{name:"定位原消息 #1"}).press("Enter");
  assert.equal(await mobile.page.evaluate(() => document.activeElement.dataset.seq),"1");
  assert.equal(await mobile.page.evaluate(() => document.documentElement.scrollWidth),390);
  await screenshot(mobile.page,"shared-task-completed-390");
  assert.deepEqual(mobile.errors,[]);

  const admin = await pageAt(1366);
  await admin.page.locator("#admin-mode").click();
  const form = admin.page.locator("#admin-login");
  await form.getByLabel("应用管理员令牌").fill(fixture.host_admin);
  await form.getByRole("button",{name:"连接",exact:true}).press("Enter");
  await admin.page.locator("#admin-links").getByRole("button",{name:fixture.title,exact:false}).click();
  await admin.page.getByText("频道待办连接",{exact:true}).click();
  const channel = admin.page.locator("#task-connections article").filter({hasText:fixture.channel});
  await channel.getByRole("button",{name:"查看频道待办连接"}).click();
  await channel.getByText("双方已批准 · 已启用",{exact:true}).waitFor();
  assert.match(await channel.textContent(),/已完成 1/);
  await screenshot(admin.page,"shared-task-connection-1366");
  assert.deepEqual(admin.errors,[]);
} finally {
  await browser.close();
}
