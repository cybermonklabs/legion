import { randomBytes, randomUUID } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createServer, connect, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import type { Subprocess } from "bun";
import { z } from "zod";
import { sqlAt } from "../psql";

// Run with same-head binaries and dedicated loopback PostgreSQL 18. Each case
// owns both child processes and databases. Nothing runs on an operator service.
const [dispatchArg, harnessArg, selector] = process.argv.slice(2);
const rewrite = selector?.startsWith("rewrite-") ?? false;
const phase = rewrite ? selector?.slice("rewrite-".length) : selector;
const stages = ["clean","before-start","after-start-before-bind","after-prompt-append",
  "after-terminal-before-close","lost-close-reply","new-press"];
if (!dispatchArg || !harnessArg || !stages.includes(phase ?? "") || (phase==="new-press" && !rewrite)) {
  throw new Error("Usage: bun e2e/tools/harness-feature-crash.ts DISPATCH LEGION_HARNESS [rewrite-]STAGE; stages: "+stages.join(", "));
}
const kind = rewrite ? "rewrite" : "define";
const passthrough = process.env.C10_CONTROL === "no-interception";
const { C10_FIXTURE_POSTGRES } = process.env;
if (!C10_FIXTURE_POSTGRES) throw new Error("C10_FIXTURE_POSTGRES must name a dedicated PostgreSQL test server");
const pg = new URL(C10_FIXTURE_POSTGRES);
if (!['127.0.0.1','[::1]'].includes(pg.hostname) || !pg.username || !pg.password) throw new Error("use private password-authenticated loopback PostgreSQL");
const workspace = mkdtempSync(join(tmpdir(), "c10-feature-crash-"));
const database = `c10_dispatch_${randomUUID().replaceAll("-", "")}`;
const appPg = new URL(pg);
appPg.pathname = "/" + database;
const runRoot = join(workspace, "runtime");
const dispatch = resolve(dispatchArg);
const harness = resolve(harnessArg);
const uuid = z.string().uuid();
const baseEnvironment = { PATH: process.env.PATH, HOME: workspace };
const pause = Promise.withResolvers<{point:string;id:unknown;session?:string;delivery?:string}>();
const recoveredPrompt = Promise.withResolvers<{session?:string;delivery?:string}>();
let recovering = false;
const sockets = new Set<Socket>();
type Child = Pick<Subprocess, "pid"|"exitCode"|"signalCode"|"kill"|"exited">;
const children: Child[] = [];
let harnessChild: Child | undefined;
let ownsDatabase = false;
let witness: string | undefined;
let app: string | undefined;
const mcp = Bun.serve({ hostname:"127.0.0.1",port:0, async fetch(request) {
  if (!app) return new Response(null, {status:503});
  const target = new URL(new URL(request.url).pathname, app);
  return fetch(new Request(target, request));
}});

function equal(actual: unknown, expected: unknown, subject: string) {
  if (actual !== expected) throw new Error(`${subject}: got ${actual}, wanted ${expected}`);
}

async function deadline<T>(operation:Promise<T>, ms:number, message:string):Promise<T> {
  const alarm=Promise.withResolvers<never>();
  const timer=setTimeout(()=>alarm.reject(new Error(message)),ms);
  try {return await Promise.race([operation,alarm.promise]);}
  finally {clearTimeout(timer);}
}

async function waitChild(child:Child,ms:number,subject:string) {
  await deadline(child.exited,ms,`${subject} did not exit`);
}

async function waitFor<T>(subject: string, read: () => Promise<T | undefined>, seconds = 35): Promise<T> {
  const deadline = Date.now() + seconds * 1000;
  for (;;) {
    const value = await read();
    if (value !== undefined) return value;
    if (Date.now() >= deadline) throw new Error(`no evidence of ${subject}`);
    await Bun.sleep(100);
  }
}

function track(socket: Socket) {
  sockets.add(socket);
  socket.on("close",()=>sockets.delete(socket));
}

// The actual gateway and actual Dispatch keep their normal framing and auth.
// Suppress only the chosen request or response, never forge a reply.
const proxy = createServer((incoming) => {
  const target = new URL(settings.DISPATCH_HARNESS_URL);
  const upstream = connect(Number(target.port), target.hostname);
  track(incoming);
  track(upstream);
  incoming.on("error",()=>upstream.destroy());
  upstream.on("error",()=>incoming.destroy());
  incoming.on("close",()=>upstream.destroy());
  upstream.on("close",()=>incoming.destroy());
  const requests = new Map<unknown, {method:string;session?:string;delivery?:string}>();
  for (const [source,destination,request] of [[incoming,upstream,true],[upstream,incoming,false]] as const) {
    let buffer = "";
    source.setEncoding("utf8");
    source.on("data",(chunk: string)=> {
      buffer+=chunk;
      for (;;) {
        const newline=buffer.indexOf("\n");
        if (newline<0) break;
        const line=buffer.slice(0,newline+1);
        buffer=buffer.slice(newline+1);
        let frame: {id?:unknown; method?:string; result?:{sessionId?:string}; params?:{
          sessionId?:string; deliveryId?:string; _meta?:Record<string,string>;
        }};
        try { frame=JSON.parse(line); } catch { source.destroy(); return; }
        if (request && recovering && frame.method==="session/prompt") {
          recoveredPrompt.resolve({session:frame.params?.sessionId,delivery:frame.params?._meta?.["dev.theorem.legion/deliveryId"]});
        }
        if (!passthrough && !recovering && request && frame.method && frame.id!==undefined) {
          const session=frame.params?.sessionId;
          const delivery=frame.params?.deliveryId ?? frame.params?._meta?.["dev.theorem.legion/deliveryId"];
          requests.set(frame.id,{method:frame.method,session,delivery});
          if (frame.method==="session/new" && phase==="before-start") {
            pause.resolve({point:"start-request",id:frame.id,delivery}); continue;
          }
          if (frame.method==="_dev.theorem.legion/close" && phase==="after-terminal-before-close") {
            pause.resolve({point:"close-request",id:frame.id,session,delivery}); continue;
          }
          if (frame.method==="session/prompt" && (phase==="after-prompt-append" || phase==="new-press")) {
            pause.resolve({point:"prompt-request",id:frame.id,session,delivery});
          }
        }
        if (!recovering && !request && frame.id!==undefined && frame.result!==undefined) {
          const sent=requests.get(frame.id);
          if (sent?.method==="session/new" && phase==="after-start-before-bind") {
            pause.resolve({point:"start-reply",id:frame.id,session:frame.result.sessionId,delivery:sent.delivery}); continue;
          }
          if (sent?.method==="_dev.theorem.legion/close" && phase==="lost-close-reply") {
            pause.resolve({point:"close-reply",id:frame.id,session:sent.session,delivery:sent.delivery}); continue;
          }
          if (sent?.method==="session/prompt" && (phase==="after-prompt-append" || phase==="new-press")) continue;
        }
        destination.write(line);
      }
    });
  }
});
const settingsSchema=z.object({DISPATCH_HARNESS_URL:z.string(),DISPATCH_HARNESS_TOKEN_FILE:z.string(),DISPATCH_HARNESS_READER_DSN_FILE:z.string(),DISPATCH_MCP_URL:z.string()});
let settings:z.infer<typeof settingsSchema>;
try {
  await sqlAt(pg.toString(),[`create database ${database}`]);
  ownsDatabase=true;
  const providerLog=join(workspace,"model.log");
  const provider=Bun.spawn([process.execPath,"e2e/fake-model.ts"],{env:baseEnvironment,stdout:Bun.file(providerLog),stderr:"inherit"});
  children.push(provider);
  const model=await waitFor("the fixture provider's port",async()=>readFileSync(providerLog,"utf8").match(/fake model listener on (127\.0\.0\.1:[1-9]\d*)/)?.[1]);
  const modelURL=`http://${model}`;
  const wording = "Is the harbour sheltered?";
  const meaning = "A protected mooring.";
  const options = [{label:"Yes",description:"It has cover."},{label:"No",description:"It has no cover."}];
  const modelRule = rewrite
    ? { contains:"You write a text again for its reader.", reply:{
      text:JSON.stringify({body:wording,multiple:false,options}), whenToolOffered:"mcp__dispatch__submit_rewrite",
    }}
    : { contains:"You define words for a reader.", reply:{
      text:JSON.stringify({definitions:[{words:"harbour",meaning,links:[]}]}), whenToolOffered:"mcp__dispatch__record_definitions",
    }};
  const held = ["clean","after-prompt-append","new-press"].includes(phase ?? "");
  const rules = held
    ? [{...modelRule,once:true,reply:{...modelRule.reply,held:true}},modelRule]
    : [modelRule];
  equal((await fetch(`${modelURL}/__fixture/rules`, {method:"PUT",body:JSON.stringify(rules)})).status,200,"model fixture rules");
  harnessChild=Bun.spawn(["bash","../envoy/scripts/standalone-harness.sh",runRoot,harness,"together",modelURL,mcp.url.origin],{
    env:{...baseEnvironment,HARNESS_ADMIN_DSN:pg.toString()},stdout:"ignore",stderr:"inherit",detached:true,
  });
  children.push(harnessChild);
  settings=await waitFor("the real harness settings",async()=> {
    const file=Bun.file(join(runRoot,"settings.json"));
    return await file.exists() ? settingsSchema.parse(await file.json()) : undefined;
  });
  const listening=Promise.withResolvers<void>();
  proxy.once("error",listening.reject);
  proxy.listen(0,"127.0.0.1",listening.resolve);
  await listening.promise;
  const proxyAddr=proxy.address();
  if (typeof proxyAddr!=="object" || proxyAddr===null) throw new Error("the fixture TCP proxy did not bind");
  const reader=readFileSync(settings.DISPATCH_HARNESS_READER_DSN_FILE,"utf8").trim();
  const signingKey=randomBytes(32).toString("hex");
  async function start(suffix:string, gateway:string) {
    const log=join(workspace,`dispatch-${suffix}.log`);
    const environment={...baseEnvironment,DATABASE_URL:appPg.toString(),DISPATCH_NATS_DISABLED:"1",
      DISPATCH_IDENTITY:"header:X-Dispatch-User",DISPATCH_IDENTITY_HEADER_TRUSTED:"1",DISPATCH_SIGNING_KEY:signingKey,
      DISPATCH_LISTEN_HOST:"127.0.0.1",DISPATCH_WEB_DIST:workspace,
      ...settings,DISPATCH_HARNESS_URL:gateway};
    const process=Bun.spawn(["python3","../../scripts/e2e/lib/held-port.py","exec",
      "--fd-env","DISPATCH_LISTEN_FD",...Object.keys(environment).flatMap(name=>["--pass",name]),"--",dispatch],
      {env:environment,stdout:"ignore",stderr:Bun.file(log)});
    children.push(process);
    app=await waitFor(`Dispatch ${suffix} health`,async()=> {
      const address=readFileSync(log,"utf8").match(/dispatch: listening" addr=(127\.0\.0\.1:[1-9]\d*)/)?.[1];
      if (!address) return;
      const url=`http://${address}`;
      try { if ((await fetch(url+"/api/v1",{signal:AbortSignal.timeout(500)})).ok) return url; } catch { return; }
    });
    return process;
  }
  const first=await start("original",phase==="clean" ? settings.DISPATCH_HARNESS_URL : `tcp://127.0.0.1:${proxyAddr.port}`);
  async function request(method:string,path:string,status:number,value?:object,headers:Record<string,string>={}) {
    const response=await fetch(app+path,{method,headers:{"X-Dispatch-User":"alice", "Content-Type":"application/json",...headers},
      body:value===undefined ? undefined : JSON.stringify(value),signal:AbortSignal.timeout(8_000)});
    equal(response.status,status,`${method} ${path}`);
    return response.json();
  }
  await request("POST","/api/v1/projects",201,{key:"C10",name:"Crash ordering"});
  const issue=z.object({key:z.string()}).parse(await request("POST","/api/v1/issues",201,{project:"C10",title:"Harbour",spec:"The harbour is protected."}));
  const ask=z.object({id:uuid}).parse(await request("POST",`/api/v1/issues/${issue.key}/asks`,201,{question:"Is the harbour protected?",options}));
  const credential=z.object({token:z.string()}).parse(await request("POST","/api/v1/me/agent-tokens",201,{name:"c10 crash fixture",scopes:["person"]}));
  const identity={Authorization:`Bearer ${credential.token}`};
  const header={...identity,"Idempotency-Key":"c10:"+randomUUID()};
  const payload={ask_id:ask.id,words:["harbour"]};
  async function startFeature(headers:Record<string,string>) {
    if (!rewrite) return z.object({id:uuid}).parse(await request("POST","/api/v2/definitions",201,payload,headers)).id;
    await request("POST",`/api/v1/asks/${ask.id}/rewrites`,202,undefined,headers);
    return uuid.parse(await sqlAt(appPg.toString(),[`select run from ask_rewrites where ask_id='${ask.id}'`]));
  }
  const originalID=await startFeature(header);
  let id=originalID;
  const rowSchema=z.object({session:uuid.nullable(),state:z.string(),end:z.string().nullable(),starts:z.number(),
    request:z.number().nullable(),completed:z.number().nullable()});
  async function runRecord(run:string) {
    return rowSchema.parse(JSON.parse(await sqlAt(appPg.toString(),[`select json_build_object(
      'session',session,'state',state,'end',end_state,'starts',starts,'request',end_request_seq,'completed',end_completed_seq)
      from harness_runs where id='${run}'`], AbortSignal.timeout(5000))));
  }
  async function root(run:string) {
    return sqlAt(reader,[`select id from sessions where owner='service:dispatch' and create_key='run:${run}'`],AbortSignal.timeout(5000));
  }
  const fixtureOwner=readFileSync(join(runRoot,"owner.dsn"),"utf8").trim();
  async function scopedList(session: string, status: number) {
    const found=uuid.parse(session);
    const authorization=await sqlAt(fixtureOwner,[`select h.value from session_mcp_servers m
      cross join lateral jsonb_array_elements(m.servers) server
      cross join lateral jsonb_each_text(server->'headers') h
      where m.session='${found}' and server->>'name'='dispatch' and lower(h.key)='authorization'`]);
    if (!/^Bearer dhr_[A-Za-z0-9_-]{43}$/.test(authorization)) throw new Error("the fixture did not commit exactly one run bearer");
    const response=await fetch(settings.DISPATCH_MCP_URL,{method:"POST",signal:AbortSignal.timeout(5_000),
      headers:{Authorization:authorization,Accept:"application/json, text/event-stream","Content-Type":"application/json"},
      body:'{"jsonrpc":"2.0","id":1,"method":"tools/list"}'});
    await response.arrayBuffer();
    equal(response.status,status,"the matching session grant at the real MCP endpoint");
  }
  async function releaseHeldModel() {
    await waitFor("release of the held model response",async()=>{
      const release=await fetch(modelURL+"/__fixture/release",{method:"PUT",signal:AbortSignal.timeout(5000)});
      equal(release.status,200,"release model response");
      const {released}=z.object({released:z.number()}).parse(await release.json());
      if (released===0) return undefined;
      equal(released,1,"held model response count");
      return true;
    });
  }
  if (phase==="clean") {
    const live=await waitFor("the live bound grant",async()=> (await runRecord(id)).session ?? undefined);
    await scopedList(live,200);
    await releaseHeldModel();
  }
  let initialRoot = "";
  let originalInput: number | undefined;
  let committedClose: number | undefined;
  const terminalFault = phase==="after-terminal-before-close" || phase==="lost-close-reply";
  if (phase!=="clean") {
    const fault=await deadline(pause.promise,25_000,`fault not reached: ${selector}; no matching ACP frame`);
    const initial=await runRecord(originalID);
    initialRoot=await root(originalID);
    equal(initial.starts,1,"minted attempt before the worker dies");
    if (phase==="before-start") {
      equal(fault.point,"start-request","fault point");
      equal(fault.delivery,`run:${originalID}`,"intercepted Start creation key");
      equal(initialRoot,"","root before Start");
      equal(initial.session,null,"binding before Start");
    } else {
      uuid.parse(initialRoot);
      equal(fault.session,initialRoot,"intercepted ACP session");
      if (phase==="after-start-before-bind") {
        equal(fault.point,"start-reply","fault point");
        equal(fault.delivery,`run:${originalID}`,"creation key of committed Start reply");
        equal(initial.session,null,"binding before starter sees Start reply");
      } else if (terminalFault) {
        equal(fault.point,phase==="lost-close-reply" ? "close-reply" : "close-request","fault point");
        equal(fault.delivery,`run-end:${originalID}`,"intercepted Close delivery");
        equal(initial.state,"ended","durable grant revocation");
        equal(initial.end,"pending","terminal transaction's end intent");
        const close=await sqlAt(reader,[`select seq from events where session_id='${initialRoot}'
          and kind='close_requested' and delivery_id='run-end:${originalID}'`],AbortSignal.timeout(5000));
        if (phase==="lost-close-reply") committedClose=z.coerce.number().int().positive().parse(close);
        else equal(close,"","Close absent before forwarding its request");
        await scopedList(initialRoot,401);
      } else {
        equal(fault.point,"prompt-request","fault point");
        equal(fault.delivery,`${kind}:${originalID}`,"intercepted Prompt delivery");
        originalInput=await waitFor("committed Prompt input while its response is withheld",async()=>{
          const seq=await sqlAt(reader,[`select seq from events where session_id='${initialRoot}'
            and kind='input' and delivery_id='${kind}:${originalID}'`],AbortSignal.timeout(5000));
          return seq==="" ? undefined : z.coerce.number().int().positive().parse(seq);
        });
        equal(await sqlAt(reader,[`select count(*) from events where session_id='${initialRoot}' and kind='turn_ended'`],
          AbortSignal.timeout(5000)),"0","turn has not completed when the worker is killed");
        equal(initial.session,initialRoot,"bound root of committed Prompt");
        await waitFor("provider received the still-held original turn",async()=>{
          const response=await fetch(modelURL+"/__fixture/requests",{signal:AbortSignal.timeout(5000)});
          const requestList=z.object({requests:z.array(z.object({text:z.string()}))}).parse(await response.json());
          return requestList.requests.some(call=>call.text.includes(modelRule.contains)) ? true : undefined;
        });
      }
    }
    console.log(`REACHED ${selector} run=${originalID} root=${initialRoot || "absent"} input_seq=${originalInput ?? "absent"} close_seq=${committedClose ?? "absent"} frame=${fault.point}`);
    first.kill("SIGKILL");
    await waitChild(first,5000,"the crashed Dispatch");
    equal(first.signalCode,"SIGKILL","original worker process exit");
    for (const socket of sockets) socket.destroy();
    if (!terminalFault) {
      // Age only the dead starter. A fresh Rewrite press remains a new run.
      if (phase!=="new-press") await sqlAt(appPg.toString(),[
        `update harness_runs set consumer_expires_at=now()-interval '1 second' where id='${originalID}'`,
      ],AbortSignal.timeout(5000));
      // Keep the heartbeat within this run. An older-than-start heartbeat
      // belongs to a previous attempt and does not prove this one dead.
      await sqlAt(appPg.toString(),[rewrite
        ? `update ask_rewrites set started_at=least(started_at,now()-interval '20 seconds'),heartbeat_at=now()-interval '16 seconds' where run='${originalID}'`
        : `update definitions set started_at=least(started_at,now()-interval '20 seconds'),heartbeat_at=now()-interval '16 seconds' where id='${originalID}'`],AbortSignal.timeout(5000));
    }
    recovering=true;
    await start("replacement",`tcp://127.0.0.1:${proxyAddr.port}`);
    if (phase==="new-press") {
      id=await startFeature({...identity,"Idempotency-Key":"c10:"+randomUUID()});
      if (id===originalID) throw new Error("a new press reused the old Rewrite run id");
    }
    if (phase==="after-prompt-append" || phase==="new-press") {
      // Starting the stream drives recovery even before any draft or headers arrive.
      const stream = phase==="after-prompt-append" && !rewrite
        ? fetch(`${app}/api/v2/definitions/${id}/stream`,{headers:identity,signal:AbortSignal.timeout(35_000)})
            .then(async response=>{await response.body?.cancel();return response.status;},()=>0)
        : undefined;
      const replay=await deadline(recoveredPrompt.promise,30_000,"the replacement did not submit its Prompt");
      equal(replay.delivery,`${kind}:${id}`,"replacement Prompt delivery");
      equal(replay.session,await root(id),"replacement Prompt session");
      if (phase==="after-prompt-append") equal(replay.session,initialRoot,"replayed Prompt keeps the committed root");
      await releaseHeldModel();
      if (stream) equal(await stream,200,"replacement draft stream response");
    }
  }
  if (!rewrite) {
    equal(await startFeature(header),id,"same definition on the keyed repeat");
    if (!terminalFault && phase!=="clean" && phase!=="after-prompt-append") {
      const stream = await fetch(`${app}/api/v2/definitions/${id}/stream`,{headers:identity,signal:AbortSignal.timeout(12_000)});
      equal(stream.status,200,"recovery through the real draft stream");
      await stream.body?.cancel();
    }
  }
  const final=await waitFor("confirmed Close after restart",async()=>{
    const row=await runRecord(id);
    return row.end==="confirmed" ? row : undefined;
  },60);
  const session=uuid.parse(await root(id));
  if (rewrite) {
    const outcome=z.object({question:z.string()}).parse(await request("GET",`/api/v1/asks/${ask.id}`,200,undefined,identity));
    equal(outcome.question,wording,"stored Rewrite wording");
    const edits=await sqlAt(appPg.toString(),[`select count(*) from events where type='ask.edited' and payload->>'id'='${ask.id}'
      and payload->>'quiet'='true' and not notify`],AbortSignal.timeout(5000));
    equal(edits,"1","quiet Rewrite edit count");
  } else {
    const outcome=z.object({definitions:z.array(z.object({meaning:z.string()}))}).parse(await request("GET",`/api/v2/definitions/${id}`,200,undefined,identity));
    equal(outcome.definitions.length,1,"stored Define result count");
    equal(outcome.definitions[0]?.meaning,meaning,"stored Define result");
  }
  await scopedList(session,401);
  equal(final.session,session,"bound root after restart");
  equal(final.starts,phase==="before-start" ? 2 : 1,"creation attempt count after restart");
  if (initialRoot && phase!=="new-press") equal(session,initialRoot,"committed root retained");
  if (committedClose!==undefined) equal(final.request,committedClose,"original committed Close receipt retained after reply loss");
  if (phase==="new-press") {
    const old=await waitFor("replaced Rewrite confirmation",async()=> {
      const row=await runRecord(originalID);
      return row.end==="confirmed" ? row : undefined;
    },60);
    equal(old.state,"ended","old Rewrite revoked by replacement");
    equal(old.session,initialRoot,"old session retained for its own terminal receipt");
    await scopedList(initialRoot,401);
  }
  const proof=JSON.parse(await sqlAt(reader,[`select json_build_object(
    'roots',(select count(*) from sessions where owner='service:dispatch' and create_key='run:${id}'),
    'inputs',(select count(*) from events where session_id='${session}' and kind='input'),
    'inputSeq',(select seq from events where session_id='${session}' and kind='input' and delivery_id='${kind}:${id}'),
    'matched',(select count(*) from events e join events i on i.session_id=e.session_id and i.kind='input'
      and i.delivery_id='${kind}:${id}' and (e.body->'input_seqs') @> jsonb_build_array(i.seq)
      where e.session_id='${session}' and e.kind='turn_ended'),
    'requests',(select count(*) from events where session_id='${session}' and kind='close_requested' and delivery_id='run-end:${id}'),
    'ends',(select count(*) from events where session_id='${session}' and kind='session_ended'),
    'allCloses',(select count(*) from events where session_id='${session}' and kind='close_requested'),
    'results',(select count(*) from events p join events r on r.session_id=p.session_id and r.call_id=p.call_id
      and r.kind='tool_result' and r.body->>'status'='ok'
      where p.session_id='${session}' and p.kind='tool_planned'
      and p.body->>'name'='${modelRule.reply.whenToolOffered}'),
    'closeSeq',(select seq from events where session_id='${session}' and kind='close_requested' and delivery_id='run-end:${id}'),
    'endSeq',(select seq from events where session_id='${session}' and kind='session_ended'))`],AbortSignal.timeout(5000)));
  for (const name of ["roots","inputs","matched","requests","allCloses","ends","results"]) equal(proof[name],1,name);
  if (originalInput!==undefined && phase!=="new-press") equal(proof.inputSeq,originalInput,"original Prompt input sequence retained");
  equal(final.request,proof.closeSeq,"Dispatch records the exact Close request sequence");
  equal(final.completed,proof.endSeq,"Dispatch records the exact session-ended sequence");
  witness=`PASS ${selector}: run=${id} original_run=${originalID} session=${session} inputs=1 matched_turns=1 results=1 closes=1 ends=1`;
} finally {
  for (const socket of sockets) socket.destroy();
  proxy.close();
  mcp.stop(true);
  const failures:string[]=[];
  for (const child of children.toReversed()) {
    if (child.exitCode!==null || child.signalCode!==null) continue;
    try {
      child.kill("SIGTERM");
      await waitChild(child,5000,`fixture child ${child.pid} after SIGTERM`);
    } catch {
      try {
        // Only the launcher started with detached:true owns a process group.
        if (child===harnessChild) process.kill(-child.pid,"SIGKILL");
        else child.kill("SIGKILL");
        await waitChild(child,5000,`fixture child ${child.pid} after SIGKILL`);
      } catch {failures.push(`fixture child ${child.pid} did not stop within the bound`);}
    }
  }
  try {
    if (ownsDatabase) await sqlAt(pg.toString(),[`drop database ${database} with (force)`],AbortSignal.timeout(5000));
  } catch {failures.push(`could not drop the private fixture database ${database}`);}
  rmSync(workspace,{recursive:true,force:true});
  if (failures.length>0) throw new Error(failures.join("; "));
}
if (witness===undefined) throw new Error("missing terminal witness");
console.log(witness);
