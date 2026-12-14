import { readFileSync } from "node:fs";
import { gunzipSync } from "node:zlib";
const [tracePath, samplesPath, sideArg, releaseArg, fromArg, toArg] = process.argv.slice(2);
const events = JSON.parse(gunzipSync(readFileSync(tracePath)).toString()).traceEvents as any[];
const frames = JSON.parse(readFileSync(samplesPath, "utf8")).sides[Number(sideArg)] as any[];
const offset = Math.min(...frames.map((f) => f.chromiumPostCompletionTimestamp - f.completedAt));
const releaseUs = (Number(releaseArg) + offset) * 1000;
const rel = (ts: number) => Math.round((ts - releaseUs) / 100) / 10;
const names = new Map<string, string>();
for (const e of events) if (e.ph === "M" && e.name === "thread_name") names.set(`${e.pid}:${e.tid}`, e.args.name);
const renderer = [...names.entries()].find(([, n]) => n === "CrRendererMain")![0].split(":")[0];
const pattern = /SetNeedsBeginMainFrame|ScheduledActionSendBeginMainFrame|DidNotProduceFrame|Scheduler::BeginImplFrame$|BeginMainFrameAborted|ScheduledActionCommit|ScheduledActionDrawIfPossible|ScheduledActionDrawForced|ProxyImpl::BeginMainFrameAbortedOnImpl|NotifyReadyToCommit|SetNeedsCommit|SetNeedsAnimate|SetNeedsUpdateLayers|RequestMainFrameUpdate|ScheduleAnimation|BeginMainFrame/;
for (const e of events.filter((e) => String(e.pid) === renderer && rel(e.ts) >= Number(fromArg) && rel(e.ts) <= Number(toArg) && pattern.test(e.name)).sort((a, b) => a.ts - b.ts))
  console.log(`${rel(e.ts)} ${names.get(`${e.pid}:${e.tid}`)} ${e.name.slice(0, 90)} ${JSON.stringify(e.args ?? {}).slice(0, 110)}`);
