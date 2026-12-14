// Usage: [CALLERS=<functionName>] bun prof.ts <trace.json.gz> <native-samples.json> <side 0|1> <releasedAt> <fromMs> <toMs> [top]
// Aggregates the V8 CPU profile samples of the page's renderer main thread inside the window (ms
// from the release, aligned as threads.ts aligns), and prints the heaviest functions by self and
// inclusive sample time as name@script:line:col; with CALLERS, the caller chains of that function.
import { readFileSync } from "node:fs";
import { gunzipSync } from "node:zlib";

const [tracePath, samplesPath, sideArg, releaseArg, fromArg, toArg, topArg] = process.argv.slice(2);
type Event = { name: string; ph: string; pid: number; tid: number; ts: number; id?: string; args?: { data?: Record<string, unknown>; name?: string } };
const trace = JSON.parse(gunzipSync(readFileSync(tracePath)).toString("utf8")) as { traceEvents: Event[] } | Event[];
const events = Array.isArray(trace) ? trace : trace.traceEvents;
const samples = JSON.parse(readFileSync(samplesPath, "utf8")) as { sides: { chromiumPostCompletionTimestamp: number; completedAt: number }[][] };
const offset = -Math.min(...samples.sides[Number(sideArg)].map((sample) => sample.chromiumPostCompletionTimestamp - sample.completedAt));
const released = Number(releaseArg);
const rel = (ts: number) => ts / 1000 + offset - released;
const from = Number(fromArg);
const to = Number(toArg);
const top = Number(topArg ?? "14");
const focusName = process.env.CALLERS;
const mainThreads = new Set(
  events.filter((event) => event.ph === "M" && event.name === "thread_name" && event.args?.name === "CrRendererMain").map((event) => `${event.pid}:${event.tid}`)
);
type Frame = { functionName: string; url?: string; lineNumber: number; columnNumber: number };
type Node = { id: number; callFrame: Frame; parent?: number };
const profiles = new Map<string, { thread: string; nodes: Map<number, Node>; times: number[]; ids: number[]; at: number }>();
for (const event of events)
  if (event.name === "Profile" && event.id !== undefined)
    profiles.set(`${event.pid}:${event.id}`, { thread: `${event.pid}:${event.tid}`, nodes: new Map(), times: [], ids: [], at: Number(event.args?.data?.startTime ?? event.ts) });
for (const event of events) {
  if (event.name !== "ProfileChunk" || event.id === undefined) continue;
  const profile = profiles.get(`${event.pid}:${event.id}`);
  if (profile === undefined) continue;
  const data = event.args?.data as { cpuProfile?: { nodes?: Node[]; samples?: number[] }; timeDeltas?: number[] } | undefined;
  for (const node of data?.cpuProfile?.nodes ?? []) profile.nodes.set(node.id, node);
  const deltas = data?.timeDeltas ?? [];
  for (const [index, id] of (data?.cpuProfile?.samples ?? []).entries()) {
    profile.at += deltas[index] ?? 0;
    profile.ids.push(id);
    profile.times.push(profile.at);
  }
}
const label = (frame: Frame) =>
  `${frame.functionName || "(anon)"}@${(frame.url ?? "").split("/").pop() || "-"}:${frame.lineNumber}:${frame.columnNumber}`;
const self = new Map<string, number>();
const inclusive = new Map<string, number>();
const callers = new Map<string, number>();
let total = 0;
for (const profile of profiles.values()) {
  if (!mainThreads.has(profile.thread)) continue;
  const parentOf = (node: Node) => (node.parent === undefined ? undefined : profile.nodes.get(node.parent));
  for (const [index, id] of profile.ids.entries()) {
    const at = rel(profile.times[index]);
    if (at < from || at > to) continue;
    const weight = ((profile.times[index + 1] ?? profile.times[index]) - profile.times[index]) / 1000;
    const leaf = profile.nodes.get(id);
    if (leaf === undefined || leaf.callFrame.functionName === "(idle)") continue;
    total += weight;
    self.set(label(leaf.callFrame), (self.get(label(leaf.callFrame)) ?? 0) + weight);
    const seen = new Set<string>();
    for (let node: Node | undefined = leaf; node !== undefined; node = parentOf(node)) {
      const name = label(node.callFrame);
      if (focusName !== undefined && node.callFrame.functionName === focusName && !seen.has(`callers:${name}`)) {
        seen.add(`callers:${name}`);
        const chain: string[] = [];
        for (let up = parentOf(node); up !== undefined && chain.length < 7; up = parentOf(up)) chain.push(label(up.callFrame));
        callers.set(chain.join(" < "), (callers.get(chain.join(" < ")) ?? 0) + weight);
      }
      if (seen.has(name)) continue;
      seen.add(name);
      inclusive.set(name, (inclusive.get(name) ?? 0) + weight);
    }
  }
}
const show = (map: Map<string, number>) =>
  [...map.entries()].sort((a, b) => b[1] - a[1]).slice(0, top).map(([name, ms]) => `${ms.toFixed(1).padStart(6)} ${name}`).join("\n");
console.log(`busy ${total.toFixed(1)} ms in [${from}, ${to}]`);
console.log(`-- self\n${show(self)}`);
console.log(`-- inclusive\n${show(inclusive)}`);
if (focusName !== undefined) console.log(`-- callers of ${focusName}\n${show(callers)}`);
