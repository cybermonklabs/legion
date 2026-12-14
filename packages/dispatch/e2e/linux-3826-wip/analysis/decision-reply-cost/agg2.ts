// Usage: bun agg2.ts <press-out-dir> <dist> <kind> [window] [sequence]
// Mean over the presses of CPU time inclusive by mapped source function, in one window: `all`
// (input to found), `build` (the last waited read's end to found) or `before` (input to the last
// read's end).
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type Frame, placer } from "./srcmap";

const [out, dist, kind, window = "all", sequence = "first"] = process.argv.slice(2);
const place = placer(dist, join(out, "build.log"));
const dir = join(out, "intermediate", kind);
const totals: Record<string, number> = {};
let n = 0;
let span = 0;
for (const f of readdirSync(dir).filter((x) => x.startsWith(`${sequence}-`) && x.endsWith(".cpuprofile"))) {
  const base = join(dir, f.replace(".cpuprofile", ""));
  const press = JSON.parse(readFileSync(`${base}.json`, "utf8"));
  if (!press.probe?.found) continue;
  const t = JSON.parse(readFileSync(`${base}.trace.json`, "utf8"));
  const ev: { name: string; ts: number; pid: number; tid: number; args?: { name?: string; data?: { type?: string } } }[] = Array.isArray(t) ? t : t.traceEvents;
  const mainT = ev.find((e) => e.name === "thread_name" && e.args?.name === "CrRendererMain");
  if (!mainT) continue;
  const inputTs = ev.find((e) => e.pid === mainT.pid && e.tid === mainT.tid && e.name === "EventDispatch" && e.args?.data?.type === "pointerdown")?.ts;
  if (inputTs === undefined) continue;
  const offset = inputTs - press.inputAt * 1000;
  const found = press.probe.found;
  const waited = press.resources.filter(
    (r: { startTime: number; responseEnd: number; name: string }) =>
      r.startTime >= press.inputAt - 1 && r.responseEnd <= found && !/agents\/states/.test(r.name)
  );
  const lastRead = Math.max(press.inputAt, ...waited.map((r: { responseEnd: number }) => r.responseEnd));
  const [from, to] =
    window === "build" ? [lastRead, found] : window === "before" ? [press.inputAt, lastRead] : [press.inputAt, found];
  const fromUs = from * 1000 + offset;
  const toUs = to * 1000 + offset;
  span += to - from;
  const prof = JSON.parse(readFileSync(`${base}.cpuprofile`, "utf8"));
  const nodes = new Map<number, { callFrame: Frame }>(prof.nodes.map((x: { id: number }) => [x.id, x]));
  const parents = new Map<number, number>();
  for (const x of prof.nodes) for (const c of x.children ?? []) parents.set(c, x.id);
  const memo = new Map<number, string[]>();
  const stack = (id: number) => {
    let s = memo.get(id);
    if (s) return s;
    const seen = new Set<string>();
    for (let k: number | undefined = id; k !== undefined; k = parents.get(k)) {
      const cf = nodes.get(k)?.callFrame;
      if (!cf || cf.functionName === "(root)") continue;
      seen.add(place(cf));
    }
    s = [...seen];
    memo.set(id, s);
    return s;
  };
  let at = prof.startTime;
  for (let i = 0; i < prof.samples.length; i++) {
    at += prof.timeDeltas[i] ?? 0;
    if (at < fromUs || at > toUs) continue;
    const w = (prof.timeDeltas[i + 1] ?? 0) / 1000;
    for (const fn of stack(prof.samples[i])) totals[fn] = (totals[fn] ?? 0) + w;
  }
  n++;
}
console.log(`${kind} ${sequence} ${window}: n=${n}, mean window ${(span / n).toFixed(1)} ms`);
for (const [k, v] of Object.entries(totals)
  .map(([k, v]) => [k, v / n] as const)
  .filter(([k, v]) => v >= 0.3 && (process.env.ALL || !k.startsWith("react:") || /commitRoot$|renderRootSync|flushPassiveEffects|flushLayoutEffects|commitBeforeMutationEffects/.test(k)))
  .sort((a, b) => b[1] - a[1])
  .slice(0, Number(process.env.TOP ?? 60)))
  console.log(`${v.toFixed(1).padStart(6)} ${k}`);
