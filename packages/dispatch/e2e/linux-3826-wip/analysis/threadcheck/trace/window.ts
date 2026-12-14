// Usage: bun window.ts <trace.json.gz> <native-samples.json> <side 0|1> <releasedAt epoch ms> [fromMs] [toMs]
import { readFileSync } from "node:fs";
import { gunzipSync } from "node:zlib";

type Event = {
  name: string;
  cat: string;
  ph: string;
  pid: number;
  tid: number;
  ts: number;
  dur?: number;
  args?: Record<string, unknown>;
};
const [tracePath, samplesPath, sideArg, releaseArg, fromArg, toArg] = process.argv.slice(2);
const events = (JSON.parse(gunzipSync(readFileSync(tracePath)).toString()) as { traceEvents: Event[] })
  .traceEvents;
const samples = JSON.parse(readFileSync(samplesPath, "utf8")) as {
  sides: { index: number; completedAt: number; chromiumPostCompletionTimestamp: number }[][];
};
const released = Number(releaseArg);
const from = Number(fromArg ?? -20);
const to = Number(toArg ?? 170);
const frames = samples.sides[Number(sideArg)];
const offsets = frames.map((frame) => frame.chromiumPostCompletionTimestamp - frame.completedAt);
// Monotonic ms = epoch ms + offset; the frames' readings bound the offset.
const offset = Math.min(...offsets);
const spread = Math.max(...offsets) - offset;
const releaseUs = (released + offset) * 1000;
const rel = (ts: number) => Math.round((ts - releaseUs) / 100) / 10;
const names = new Map<string, string>();
for (const event of events)
  if (event.ph === "M" && event.name === "thread_name")
    names.set(`${event.pid}:${event.tid}`, String(event.args?.name));
const counts = new Map<string, number>();
for (const event of events)
  if (names.get(`${event.pid}:${event.tid}`) === "CrRendererMain")
    counts.set(`${event.pid}:${event.tid}`, (counts.get(`${event.pid}:${event.tid}`) ?? 0) + 1);
const main = [...counts.entries()].sort((a, b) => b[1] - a[1])[0][0];
const inWindow = (event: Event) => {
  const start = rel(event.ts);
  const end = rel(event.ts + (event.dur ?? 0));
  return end >= from && start <= to;
};
console.log(
  JSON.stringify({ offsetMs: offset, offsetSpreadMs: spread, mainThread: main, events: events.length })
);
const onMain = events.filter((event) => `${event.pid}:${event.tid}` === main && inWindow(event));
const tasks = onMain
  .filter((event) => event.name === "ThreadControllerImpl::RunTask" && event.ph === "X")
  .sort((a, b) => a.ts - b.ts);
const interesting = new Set([
  "FunctionCall",
  "EvaluateScript",
  "TimerFire",
  "EventDispatch",
  "RunMicrotasks",
  "FireAnimationFrame",
  "Layout",
  "UpdateLayoutTree",
  "PrePaint",
  "Paint",
  "Layerize",
  "Commit",
  "BeginMainThreadFrame",
  "ResourceReceiveResponse",
  "ResourceFinish",
  "XHRReadyStateChange",
  "v8.run",
  "MinorGC",
  "MajorGC",
  "V8.GC_SCAVENGER",
  "ParseHTML",
  "HitTest",
  "UpdateCounters",
]);
for (const task of tasks) {
  const end = task.ts + (task.dur ?? 0);
  const inside = onMain.filter(
    (event) => event !== task && event.ts >= task.ts && event.ts <= end && interesting.has(event.name)
  );
  const summary = new Map<string, { n: number; ms: number }>();
  for (const event of inside) {
    const data = (event.args?.data ?? {}) as Record<string, unknown>;
    const label =
      event.name === "FunctionCall"
        ? `FunctionCall ${data.functionName || "?"}@${String(data.url ?? "").split("/").pop()}:${data.lineNumber ?? ""}`
        : event.name === "EventDispatch"
          ? `EventDispatch ${data.type ?? ""}`
          : event.name === "ResourceFinish" || event.name === "ResourceReceiveResponse"
            ? `${event.name} ${String(data.url ?? data.requestId ?? "").replace(/.*\/api\//, "/api/").slice(0, 60)}`
            : event.name;
    const entry = summary.get(label) ?? { n: 0, ms: 0 };
    entry.n += 1;
    entry.ms += (event.dur ?? 0) / 1000;
    summary.set(label, entry);
  }
  const durMs = (task.dur ?? 0) / 1000;
  if (durMs < 0.3 && summary.size === 0) continue;
  console.log(
    JSON.stringify({
      at: rel(task.ts),
      ms: Math.round(durMs * 10) / 10,
      src: String((task.args?.src_func ?? task.args?.src_file ?? "") as string).slice(0, 60),
      inside: [...summary.entries()]
        .sort((a, b) => b[1].ms - a[1].ms)
        .slice(0, 8)
        .map(([label, { n, ms }]) => `${label} x${n} ${Math.round(ms * 10) / 10}ms`),
    })
  );
}
const skipped = events.filter(
  (event) => inWindow(event) && /SendDidNotProduceFrame|DidNotProduceFrame|BeginMainFrame|ExternalBeginFrameSource::OnBeginFrame|Scheduler::BeginFrame$/.test(event.name)
);
for (const event of skipped.sort((a, b) => a.ts - b.ts))
  console.log(
    JSON.stringify({
      at: rel(event.ts),
      ms: Math.round((event.dur ?? 0) / 100) / 10,
      thread: names.get(`${event.pid}:${event.tid}`),
      name: event.name.slice(0, 70),
      args: JSON.stringify(event.args ?? {}).slice(0, 160),
    })
  );
