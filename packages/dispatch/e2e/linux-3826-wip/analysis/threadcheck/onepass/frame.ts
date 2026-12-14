// Usage: bun frame.ts <trace.json.gz> <native-samples.json> <side 0|1> <releasedAt epoch ms>
// For one side and one update: the conversation reads' arrivals, the first main-frame request at
// or after the first arrival, the begin-frames up to the one that served it, and the runs of the
// app's update function.
import { readFileSync } from "node:fs";
import { gunzipSync } from "node:zlib";

const [tracePath, samplesPath, sideArg, releaseArg] = process.argv.slice(2);
const events = JSON.parse(gunzipSync(readFileSync(tracePath)).toString()).traceEvents as {
  name: string;
  ph: string;
  pid: number;
  tid: number;
  ts: number;
  dur?: number;
  args?: { name?: string; data?: Record<string, unknown> };
}[];
const frames = JSON.parse(readFileSync(samplesPath, "utf8")).sides[Number(sideArg)] as {
  completedAt: number;
  chromiumPostCompletionTimestamp: number;
}[];
const offset = Math.min(...frames.map((f) => f.chromiumPostCompletionTimestamp - f.completedAt));
const releaseUs = (Number(releaseArg) + offset) * 1000;
const rel = (ts: number) => Math.round((ts - releaseUs) / 100) / 10;
const names = new Map<string, string>();
for (const e of events)
  if (e.ph === "M" && e.name === "thread_name") names.set(`${e.pid}:${e.tid}`, String(e.args?.name));
const mainKey = [...names.entries()].find(([, n]) => n === "CrRendererMain");
if (mainKey === undefined) throw new Error("no renderer main thread");
const renderer = Number(mainKey[0].split(":")[0]);
const window = events.filter((e) => e.pid === renderer && rel(e.ts) >= 0 && rel(e.ts) <= 400);
const traceEnd = rel(Math.max(...events.map((e) => e.ts)));
const urls = new Map<string, string>();
for (const e of events)
  if (e.name === "ResourceSendRequest" && e.args?.data?.requestId !== undefined)
    urls.set(String(e.args.data.requestId), String(e.args.data.url ?? ""));
const readLabel = (url: string) =>
  /\/messages\?root=/.test(url) ? "root" : /\/agents\/[^/?]+\/messages$/.test(url) ? "list" : null;
const reads = window
  .filter((e) => e.name === "ResourceFinish")
  .map((e) => ({
    at: rel(e.ts),
    read: readLabel(urls.get(String(e.args?.data?.requestId)) ?? ""),
  }))
  .filter((entry) => entry.read !== null && entry.at >= 60)
  .sort((a, b) => a.at - b.at);
const dataAt = reads[0]?.at;
const requests = window
  .filter((e) => e.name === "ProxyMain::SetNeedsAnimate")
  .map((e) => rel(e.ts))
  .sort((a, b) => a - b);
const request = dataAt === undefined ? undefined : requests.find((at) => at >= dataAt);
const beginFrames = window
  .filter((e) => e.name === "Scheduler::BeginImplFrame")
  .map((e) => rel(e.ts))
  .sort((a, b) => a - b);
const deciding = request === undefined ? undefined : beginFrames.find((at) => at > request);
const passes = window
  .filter(
    (e) =>
      e.name === "FunctionCall" &&
      /index-[^/]*\.js$/.test(String(e.args?.data?.url ?? "")) &&
      Number(e.args?.data?.lineNumber) === 87 &&
      (e.dur ?? 0) >= 100 &&
      dataAt !== undefined &&
      rel(e.ts) >= dataAt
  )
  .sort((a, b) => a.ts - b.ts)
  .map((e) => `${rel(e.ts)}+${Math.round((e.dur ?? 0) / 100) / 10}`);
console.log(
  JSON.stringify({
    traceEnd,
    reads: reads.slice(0, 4).map((entry) => `${entry.read}@${entry.at}`),
    request: request ?? null,
    previousBeginFrame: request === undefined ? null : (beginFrames.filter((at) => at <= request).at(-1) ?? null),
    deciding: deciding ?? null,
    passes: passes.slice(0, 10),
  })
);
