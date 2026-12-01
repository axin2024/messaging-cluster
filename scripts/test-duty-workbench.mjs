import assert from "node:assert/strict";
import {createRequire} from "node:module";
import {join} from "node:path";
import {readFile} from "node:fs/promises";

const require=createRequire(import.meta.url);
const {chromium}=require(process.env.MESSAGING_PLAYWRIGHT_MODULE||"playwright");
const chunks=[];
for await (const chunk of process.stdin) chunks.push(chunk);
const fixture=JSON.parse(Buffer.concat(chunks));
const browser=await chromium.launch({executablePath:process.env.MESSAGING_BROWSER_BIN||undefined});
const errors=[];
const page=async width=>{
  const p=await browser.newPage({viewport:{width,height:900}});
  p.setDefaultTimeout(12000);
  p.on("pageerror",error=>errors.push(error.message));
  await p.goto(fixture.origin+"/demo/project.html");
  return p;
};
async function login(p,tenant,user,device) {
  const form=p.locator("#member-login");
  for(const [name,value] of Object.entries({tenant,username:user,password:fixture.password,device_key:device})) await form.locator('[name="'+name+'"]').fill(value);
  await form.getByRole("button",{name:"登录",exact:true}).click();
  await p.locator("#member-links").getByRole("button",{name:fixture.title,exact:false}).click();
  await p.locator("#member-channels").getByRole("button",{name:fixture.channel,exact:false}).click();
  await p.getByRole("button",{name:"打开值守台"}).click();
  await p.getByRole("heading",{name:"值守与交班"}).waitFor();
}
async function shot(p,name){
  assert.equal(await p.evaluate(()=>document.documentElement.scrollWidth),p.viewportSize().width);
  if(process.env.MESSAGING_BROWSER_EVIDENCE)await p.screenshot({path:join(process.env.MESSAGING_BROWSER_EVIDENCE,name+".png")});
}
try {
  const mobile=await page(390);
  await login(mobile,fixture.host_tenant,"buyer","mobile-duty");
  const desk=mobile.locator("#duty-entry");
  await desk.getByText("发布紧急公告",{exact:true}).first().click();
  await desk.getByLabel("需确认的内容").fill("批次补发，请接班人确认");
  const notice=mobile.waitForResponse(r=>r.url().endsWith("/bulletins")&&r.request().method()==="POST");
  await desk.getByRole("button",{name:"发布紧急公告",exact:true}).click();
  const note=await (await notice).json();
  assert.ok(note.id);
  await desk.getByText("新建交班草稿",{exact:true}).first().click();
  await desk.getByLabel("接班人账号 ID").fill(String(fixture.next));
  await desk.getByLabel("工单编号",{exact:false}).fill(String(fixture.task));
  await desk.getByLabel("待确认公告编号",{exact:false}).fill(String(note.id));
  const drafted=mobile.waitForResponse(r=>r.url().endsWith("/handovers")&&r.request().method()==="POST");
  await desk.getByRole("button",{name:"新建交班草稿",exact:true}).click();
  const draft=await (await drafted).json();
  assert.ok(draft.id);
  const open=area=>area.getByRole("button",{name:"交班 #"+draft.id+" · ",exact:false}).click();
  await open(desk);
  await desk.getByRole("button",{name:"签认并交班"}).click();
  await desk.getByRole("button",{name:"交班 #"+draft.id+" · 待接班"}).waitFor();
  await shot(mobile,"handover-sent-390");
  const pc=await page(1440);
  await login(pc,fixture.peer_tenant,"supplier","desktop-duty");
  const inbox=pc.locator("#duty-entry");
  await open(inbox);
  await inbox.getByRole("button",{name:"签认接班"}).click();
  await inbox.getByRole("button",{name:"交班 #"+draft.id+" · 双方已签认"}).waitFor();
  await open(inbox);
  await inbox.getByRole("button",{name:"工单 #"+fixture.task+" · ",exact:false}).click();
  await pc.locator("#thread-tasks").getByRole("button",{name:"开始处理"}).click();
  await pc.locator("#thread-tasks").getByText("确认补发 · 处理中",{exact:true}).waitFor();
  await inbox.getByRole("button",{name:"确认内容 v1"}).click();
  await inbox.getByText(/^截止 .* · 已确认$/).waitFor();
  await inbox.getByText("导出本组织班报",{exact:true}).first().click();
  const downloaded=pc.waitForEvent("download");
  await inbox.getByRole("button",{name:"导出本组织班报",exact:true}).click();
  const file=await (await downloaded).path();
  const rawReport=await readFile(file,"utf8");
  assert.ok(!rawReport.includes("packing.txt") && !rawReport.includes("内部凭证"));
  const report=JSON.parse(rawReport);
  assert.deepEqual(report.signatures.filter(s=>s.handover_id===draft.id).map(s=>s.action),["sent","accepted"]);
  assert.equal(report.bulletins.find(b=>b.bulletin_id===note.id).confirmed,1);
  await shot(pc,"handover-accepted-1440");
  assert.deepEqual(errors,[]);
} finally {
  await browser.close();
}
