import {absoluteDate, displayDate, element, feedback, identifier, json, key, list, localDate, request, rowButton, saveResponse} from "./project-common.js";

function editor(title, fields, perform) {
  const details = element("details", "");
  const form = element("form", "");
  details.append(element("summary", title), form);
  for (const field of fields) {
    const [name,label,type,value,required=true] = field;
    const wrapper = element("label",label);
    const input = element(type==="textarea" ? "textarea" : "input","");
    if (type!=="textarea") input.type=type;
    input.name=name;
    input.required=required;
    if (type==="number") input.min="1";
    if (value!==undefined) input.value=value;
    wrapper.append(input);form.append(wrapper);
  }
  const submit=element("button",title);
  form.append(submit);
  form.addEventListener("submit",async event=>{
    event.preventDefault();
    submit.disabled=true;
    feedback();
    try {await perform(Object.fromEntries(new FormData(form)));}
    catch(error) {feedback(error.message,true);}
    finally {submit.disabled=false;}
  });
  return details;
}

async function pages(token,path) {
  const items=[];
  let after=0;
  for (;;) {
    const page=await json(token,path+"?after="+after);
    items.push(...page.items);
    if (page.items.length<50) return items;
    after=page.items.at(-1).id;
  }
}

export async function showRoster(area,token,channel) {
  const base="/v1/admin/shared-channels/"+channel.channel_id+"/duty";
  const shifts=await pages(token,base);
  if (!area.isConnected) return;
  area.replaceChildren(element("h4",channel.title+" · 本组织值守名单"));
  const windowFields=[["user","账号 ID","number"],["start","开始（本机时间）","datetime-local"],["end","结束（本机时间）","datetime-local"]];
  const schedule=(title,shift)=>editor(title,shift?windowFields:[["desk","岗名（字母或数字）","text"],
    ["zone","展示时区","text",Intl.DateTimeFormat().resolvedOptions().timeZone],...windowFields],async data=>{
    await json(token,shift?base+"/"+shift.id+"/delegations":base,"POST",{desk:data.desk||"",time_zone:data.zone||"",user_id:identifier(data.user),
      starts_at:absoluteDate(data.start),ends_at:absoluteDate(data.end)});
    await showRoster(area,token,channel);
  });
  area.append(schedule("安排班次"));
  if (!shifts.length) area.append(element("p","本组织尚未排班。"));
  for (const shift of shifts) {
    const local=value=>new Date(value).toLocaleString("zh-CN",{timeZone:shift.time_zone,hour12:false});
    area.append(element("p",shift.desk+" · 账号 #"+shift.user_id+" · "+local(shift.starts_at)+" 至 "+local(shift.ends_at)+" "+shift.time_zone));
    for (const d of shift.delegations||[]) area.append(element("p","代理 #"+d.user_id+" · "+local(d.starts_at)+" 至 "+local(d.ends_at)));
    area.append(schedule("安排班次 #"+shift.id+" 的代理",shift));
  }
}

const ids=text=>text.trim()?text.trim().split(/[,，\s]+/).map(value=>identifier(value)):[];
const dutyStates={draft:"草稿",sent:"待接班",accepted:"双方已签认",pending:"待确认",confirmed:"已确认",withdrawn:"已撤回",queued:"待派发",in_progress:"处理中",completed:"已完成",closed:"已结案",cancelled:"已取消"};

export async function showDuty(area,token,session,channel,openThread) {
  const base="/v1/shared-channels/"+channel.channel_id;
  const [duty,bulletins,handovers]=await Promise.all([json(token,base+"/duty"),pages(token,base+"/bulletins"),pages(token,base+"/handovers")]);
  if (!area.isConnected) return;
  const reload=()=>showDuty(area,token,session,channel,openThread);
  const users=duty.items.map(s=>s.user_id);
  const board=element("section","","proof");
  area.replaceChildren(board);
  board.append(element("h3","值守与交班"),element("p","当班人 · "+(duty.items.map(s=>s.display_name+" #"+s.user_id).join("、") || "当前没有排班")),rowButton("刷新值守台",undefined,reload));
  const publication=(item)=>{
    const requestKey=key();
    return editor(item?"更正公告 #"+item.id:"发布紧急公告",[["body","需确认的内容","textarea",item?.body||""],
      ["due","确认截止（本机时间）","datetime-local",localDate(new Date(Date.now()+3600000))]],async data=>{
      await json(token,item?base+"/bulletins/"+item.id+"/revisions":base+"/bulletins","POST",
        {request_key:requestKey,previous_version:item?.version||0,body:data.body,deadline:absoluteDate(data.due),audience:users});
      await reload();
    });
  };
  if (users.length) board.append(publication());
  board.append(element("h4","本班公告"));
  if (!bulletins.length) board.append(element("p","没有需要处理的公告。"));
  for (const b of bulletins) {
    const path=base+"/bulletins/"+b.id+"/versions/";
    const card=element("article","");
    board.append(card);
    card.append(element("h4","公告 #"+b.id+" · v"+b.version),element("p",b.withdrawn?"已撤回":b.body),
      element("p","截止 "+displayDate(b.deadline)+" · "+(b.confirmed?"已确认":b.escalated?"逾期待确认":"待确认")));
    const receipt=async version=>{
      const data=await json(token,path+version+"/receipts");
      if (!card.isConnected)return;
      const rows=element("div","","list");
      rows.append(element("p","v"+version+" · 已确认 "+data.confirmed+"/"+data.recipients.length+" · 按时 "+data.on_time));
      for (const person of data.recipients) {
        rows.append(element("p","账号 #"+person.user_id+" · "+person.delivered_devices+" 台设备送达 · "+
          (person.revoked?"已撤权":person.confirmed_at?"已确认":person.opened_at?"已打开":"未打开")+(person.reminded_at?" · 已提醒":"")));
      }
      card.querySelector(".receipt-detail")?.remove();rows.classList.add("receipt-detail");card.append(rows);
    };
    card.append(rowButton("查看公告与签收",undefined,async()=>{
      if (!b.withdrawn && b.recipient) await json(token,path+b.version+"/open","POST");
      await receipt(b.version);
    }));
    if (b.recipient && !b.withdrawn) {
      await json(token,path+b.version+"/delivered","POST");
      if (!b.confirmed) card.append(rowButton("确认内容 v"+b.version,undefined,async()=>{await json(token,path+b.version+"/confirm","POST");await reload();}));
    }
    if (b.version>1) card.append(editor("查询历史签收",[["revision","公告版本","number",b.version-1]],d=>receipt(identifier(d.revision))));
    if (b.publisher===session.user_id && !b.withdrawn) {
      card.append(publication(b),rowButton("撤回公告 #"+b.id,undefined,async()=>{await json(token,path+b.version+"/withdraw","POST");await reload();}));
    }
  }
  const drafts=key();
  board.append(element("h4","交班清单"));
  if (users.includes(session.user_id)) board.append(editor("新建交班草稿",[["next","接班人账号 ID","number"],["tasks","工单编号（可填多个）","text","",false],
    ["notes","待确认公告编号（可填多个）","text","",false]],async d=>{
    await json(token,base+"/handovers","POST",{request_key:drafts,to_user:identifier(d.next),task_ids:ids(d.tasks),bulletin_ids:ids(d.notes)});
    await reload();
  }));
  for (const h of handovers) {
    const card=element("article","");
    board.append(card);
    card.append(rowButton("交班 #"+h.id+" · "+dutyStates[h.state],undefined,async()=>{
      const path=base+"/handovers/"+h.id;
      const item=await json(token,path);
      if (!card.isConnected)return;
      const detail=element("div","");
      card.querySelector("div")?.remove();card.append(detail);
      detail.append(element("p","版本 "+item.revision+" · #"+item.from_user+" 交给 #"+item.to_user));
      for (const row of item.items) {
        detail.append(rowButton((row.kind==="task"?"工单":"公告")+" #"+row.id+" · "+(dutyStates[row.status]||row.status)+" · 打开原线程",
          undefined,()=>openThread(row.root_seq)),element("small",displayDate(row.changed_at)));
      }
      for (const sign of item.signatures) detail.append(element("p","v"+sign.revision+" · "+(sign.action==="sent"?"交班":"接班")+" #"+sign.user_id+" · "+displayDate(sign.signed_at)));
      const update=(title,action)=>rowButton(title,undefined,async()=>{await json(token,path+"/"+action,"POST",{revision:item.revision});await reload();});
      if (h.from_user===session.user_id && h.state!=="accepted") detail.append(update("刷新交班快照","refresh"));
      if (h.from_user===session.user_id && h.state==="draft") detail.append(update("签认并交班","send"));
      if (h.to_user===session.user_id && h.state==="sent") detail.append(update("签认接班","accept"));
    }));
  }
  if (!handovers.length) board.append(element("p","暂时没有交班记录。"));
  board.append(editor("导出本组织班报",[["start","班报起点","datetime-local",localDate(Date.now()-86400000)],
    ["end","班报终点","datetime-local",localDate(Date.now()+3600000)]],async d=>{
    const query=new URLSearchParams({start:absoluteDate(d.start),end:absoluteDate(d.end),download:"1"});
    await saveResponse(await request(token,base+"/duty-report?"+query),"duty-report.json");
  }));
}
