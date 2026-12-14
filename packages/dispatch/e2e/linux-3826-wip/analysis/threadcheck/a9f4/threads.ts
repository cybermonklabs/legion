// Usage: bun threads.ts <trace.json.gz> <native-samples.json> <side 0|1> <releasedAt epoch ms> <fromMs> <toMs> [minDurMs]
// Lists complete events on every thread in the window, with the thread's name, in ms from the
// release (trace clock aligned through the side's frame samples, as fn.ts aligns it).
import { readFileSync } from "node:fs";
import { gunzipSync } from "node:zlib";

const [tracePath, samplesPath, sideArg, releaseArg, fromArg, toArg, minArg] = process.argv.slice(2);
type Event = { name: string; cat: string; ph: string; pid: number; tid: number; ts: number; dur?: number; args?: Record<string, unknown> };
const trace = JSON.parse(gunzipSync(readFileSync(tracePath)).toString("utf8")) as { traceEvents: Event[] } | Event[];
const events = Array.isArray(trace) ? trace : trace.traceEvents;
const samples = JSON.parse(readFileSync(samplesPath, "utf8")) as { sides: { chromiumPostCompletionTimestamp: number; completedAt: number }[][] };
const side = samples.sides[Number(sideArg)];
const offset = -Math.min(...side.map((sample) => sample.chromiumPostCompletionTimestamp - sample.completedAt));
const released = Number(releaseArg);
const rel = (ts: number) => ts / 1000 + offset - released;
const names = new Map<string, string>();
for (const event of events)
  if (event.ph === "M" && event.name === "thread_name") names.set(`${event.pid}:${event.tid}`, String(event.args?.name));
const from = Number(fromArg);
const to = Number(toArg);
const min = Number(minArg ?? "0.5");
for (const event of events
  .filter((event) => event.ph === "X" && (event.dur ?? 0) / 1000 >= min && rel(event.ts) >= from && rel(event.ts) <= to)
  .sort((a, b) => a.ts - b.ts))
  console.log(
    `${rel(event.ts).toFixed(1)} +${((event.dur ?? 0) / 1000).toFixed(1)} ${(names.get(`${event.pid}:${event.tid}`) ?? `${event.pid}:${event.tid}`).padEnd(22)} ${event.name.slice(0, 70)} ${JSON.stringify(event.args ?? {}).slice(0, 120)}`
  );
