// Usage: bun tl2.ts <press-out-dir> <dist> <kind> <press> [from-to] [--stacks]
// The main-thread tasks of one press from its input to its found frame, each with its layout and
// style work, the reads it sent, and CPU time inclusive by source function (rebuilt source maps).
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type Frame, placer } from "./srcmap";

const args = process.argv.slice(2);
const [out, dist, kind, pressName] = args;
const rangeMatch = args.map((a) => /^(-?[\d.]+)-(-?[\d.]+)$/.exec(a)).find((m) => m !== null);
const [rFrom, rTo] = rangeMatch ? [Number(rangeMatch[1]), Number(rangeMatch[2])] : [-Infinity, Infinity];
const showStacks = args.includes("--stacks");
const place = placer(dist, join(out, "build.log"));
const base = join(out, "intermediate", kind, pressName);
const press = JSON.parse(readFileSync(`${base}.json`, "utf8"));
type Ev = { name: string; ph: string; ts: number; dur: number; pid: number; tid: number; args?: { name?: string; data?: { type?: string; url?: string } } };
const t = JSON.parse(readFileSync(`${base}.trace.json`, "utf8"));
const ev: Ev[] = Array.isArray(t) ? t : t.traceEvents;
const mainT = ev.find((e) => e.name === "thread_name" && e.args?.name === "CrRendererMain");
if (!mainT) throw new Error("no main thread");
const on = ev.filter((e) => e.pid === mainT.pid && e.tid === mainT.tid);
const inputTs = on.find((e) => e.name === "EventDispatch" && e.args?.data?.type === "pointerdown")?.ts ?? 0;
const offset = inputTs - press.inputAt * 1000;
const rel = (ts: number) => (ts - inputTs) / 1000;
const foundTs = press.probe.found * 1000 + offset;
console.log(`${kind} ${pressName}: found ${rel(foundTs).toFixed(1)} native ${rel(press.probe.native * 1000 + offset).toFixed(1)} (trace ms from the pointerdown dispatch)`);
for (const r of press.resources)
  console.log(`  read ${rel(r.startTime * 1000 + offset).toFixed(1)}→${rel(r.responseEnd * 1000 + offset).toFixed(1)} ${r.name.replace(/^https?:\/\/[^/]+/, "").slice(0, 80)}`);

const prof = JSON.parse(readFileSync(`${base}.cpuprofile`, "utf8"));
const nodes = new Map<number, { callFrame: Frame; children?: number[] }>(prof.nodes.map((n: { id: number }) => [n.id, n]));
const parents = new Map<number, number>();
for (const n of prof.nodes) for (const c of n.children ?? []) parents.set(c, n.id);
let at = prof.startTime;
const samples: { at: number; id: number; w: number }[] = prof.samples.map((id: number, i: number) => {
  at += prof.timeDeltas[i] ?? 0;
  return { at, id, w: (prof.timeDeltas[i + 1] ?? 0) / 1000 };
});
const stackCache = new Map<number, string[]>();
function stackOf(id: number): string[] {
  const c = stackCache.get(id);
  if (c) return c;
  const s: string[] = [];
  for (let n: number | undefined = id; n !== undefined; n = parents.get(n)) {
    const f = nodes.get(n)?.callFrame;
    if (!f || f.functionName === "(root)") continue;
    s.push(place(f));
  }
  stackCache.set(id, s);
  return s;
}
const tasks = on
  .filter((e) => e.ph === "X" && (e.name === "ThreadControllerImpl::RunTask" || e.name === "RunTask"))
  .sort((a, b) => a.ts - b.ts || b.dur - a.dur);
let reached = -Infinity;
const add = (r: Record<string, number>, k: string, v: number) => {
  r[k] = (r[k] ?? 0) + v;
};
const own = (f: string) => !f.startsWith("react:") && !f.startsWith("(") && / (features|lib|components|hooks|api|app|proof-editor|contracts)[/.]/.test(f);
for (const task of tasks) {
  if (task.ts < reached) continue;
  reached = task.ts + task.dur;
  const s = rel(task.ts);
  const e = rel(task.ts + task.dur);
  if (e < -1 || task.ts > foundTs || task.dur < 1500 || s < rFrom || s > rTo) continue;
  const inside = on.filter((x) => x.ts >= task.ts && x.ts <= task.ts + task.dur);
  const lay: string[] = [];
  for (const x of inside) {
    if (x.ph !== "X" || (x.name !== "Layout" && x.name !== "UpdateLayoutTree") || x.dur < 300) continue;
    const near = samples.filter((sm) => sm.at >= x.ts - 50 && sm.at <= x.ts + x.dur);
    const st = near.length ? stackOf(near[0].id).filter((f) => !f.startsWith("(")).slice(0, 5).join(" < ") : "(frame)";
    lay.push(`    ${x.name} @${rel(x.ts).toFixed(1)} ${(x.dur / 1000).toFixed(1)} ms ← ${st}`);
  }
  const sent = inside.filter((x) => x.name === "ResourceSendRequest").map((x) => `send@${rel(x.ts).toFixed(1)} ${(x.args?.data?.url ?? "").replace(/^https?:\/\/[^/]+/, "").slice(0, 60)}`);
  const incl: Record<string, number> = {};
  const self: Record<string, number> = {};
  const phases: Record<string, number> = {};
  let commits = 0;
  let inCommit = false;
  for (const sm of samples) {
    if (sm.at < task.ts || sm.at > task.ts + task.dur) continue;
    const st = stackOf(sm.id);
    add(self, st[0] ?? "?", sm.w);
    const seen = new Set<string>();
    for (const f of st) if (!seen.has(f)) { seen.add(f); add(incl, f, sm.w); }
    const j = st.join("|");
    const p = j.includes("react:flushPassiveEffects") ? "passive" : j.includes("react:commitBeforeMutationEffects") ? "beforeMutation" : j.includes("react:flushMutationEffects") ? "mutation" : j.includes("react:flushLayoutEffects") ? "layoutEffects" : j.includes("react:renderRootSync") || j.includes("react:renderRootConcurrent") ? "render" : "other";
    add(phases, p, sm.w);
    const c = j.includes("react:commitRoot");
    if (c && !inCommit) commits++;
    inCommit = c;
  }
  const fmt = (r: Record<string, number>, n: number, filter: (k: string) => boolean = () => true) =>
    Object.entries(r).filter(([k, v]) => v >= 0.3 && filter(k)).sort((a, b) => b[1] - a[1]).slice(0, n).map(([k, v]) => `${v.toFixed(1).padStart(5)} ${k}`).join("\n    ");
  console.log(`\nTASK ${s.toFixed(1)}→${e.toFixed(1)} (${(task.dur / 1000).toFixed(1)} ms), commit runs ${commits}; ${Object.entries(phases).map(([k, v]) => `${k} ${v.toFixed(1)}`).join(", ")}`);
  for (const x of sent) console.log(`  ${x}`);
  for (const l of lay) console.log(l);
  console.log(`  inclusive (this repository):\n    ${fmt(incl, Number(process.env.TOP ?? 40), own)}`);
  console.log(`  self:\n    ${fmt(self, 12)}`);
  if (showStacks)
    for (const sm of samples)
      if (sm.at >= task.ts && sm.at <= task.ts + task.dur)
        console.log(`    @${rel(sm.at).toFixed(1)} ${stackOf(sm.id).filter((f) => process.env.FULL || !f.startsWith("react:") || /commit|flush|render|Passive|Layout/.test(f)).slice(0, 16).join(" < ")}`);
}
