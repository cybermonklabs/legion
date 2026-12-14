// Usage: bun passes.ts <press-out-dir> <dist> <kind> [sequence] [press]
// The build task of each press (the longest task after the document reads answered, before the
// found frame): each React pass in it - the first component of this repository it rendered, its
// render, commit and passive time, the forced style and layout inside it - and the time outside
// React, with the components most of each pass's render time went to.
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type Frame, placer } from "./srcmap";

const [out, dist, kind, sequence = "first", only] = process.argv.slice(2);
const place = placer(dist, join(out, "build.log"));
const dir = join(out, "intermediate", kind);
type Ev = { name: string; ph: string; ts: number; dur: number; pid: number; tid: number; args?: { name?: string; data?: { type?: string } } };
const totals: Record<string, number[]> = {};
const add = (k: string, v: number) => (totals[k] ??= []).push(v);
let presses = 0;
for (const f of readdirSync(dir).filter((x) => x.startsWith(`${sequence}-`) && x.endsWith(".cpuprofile"))) {
  const name = f.replace(".cpuprofile", "");
  if (only !== undefined && name !== only) continue;
  const base = join(dir, name);
  const press = JSON.parse(readFileSync(`${base}.json`, "utf8"));
  if (!press.probe?.found) continue;
  const t = JSON.parse(readFileSync(`${base}.trace.json`, "utf8"));
  const ev: Ev[] = Array.isArray(t) ? t : t.traceEvents;
  const mainT = ev.find((e) => e.name === "thread_name" && e.args?.name === "CrRendererMain");
  if (!mainT) continue;
  const on = ev.filter((e) => e.pid === mainT.pid && e.tid === mainT.tid);
  const inputTs = on.find((e) => e.name === "EventDispatch" && e.args?.data?.type === "pointerdown")?.ts;
  if (inputTs === undefined) continue;
  const offset = inputTs - press.inputAt * 1000;
  const foundUs = press.probe.found * 1000 + offset;
  const waited = press.resources.filter(
    (r: { startTime: number; responseEnd: number; name: string }) =>
      r.startTime >= press.inputAt - 1 && r.responseEnd <= press.probe.found && /\/issues\/[^/]+$|readiness/.test(r.name)
  );
  const docEndUs = waited.length ? Math.max(...waited.map((r: { responseEnd: number }) => r.responseEnd)) * 1000 + offset : inputTs;
  let reached = -Infinity;
  const tasks: Ev[] = [];
  for (const task of on
    .filter((e) => e.ph === "X" && (e.name === "ThreadControllerImpl::RunTask" || e.name === "RunTask"))
    .sort((a, b) => a.ts - b.ts || b.dur - a.dur)) {
    if (task.ts < reached) continue;
    reached = task.ts + task.dur;
    if (task.ts + task.dur > docEndUs - 3000 && task.ts < foundUs) tasks.push(task);
  }
  const build = tasks.sort((a, b) => b.dur - a.dur)[0];
  if (build === undefined) continue;
  const prof = JSON.parse(readFileSync(`${base}.cpuprofile`, "utf8"));
  const nodes = new Map<number, { callFrame: Frame }>(prof.nodes.map((x: { id: number }) => [x.id, x]));
  const parents = new Map<number, number>();
  for (const x of prof.nodes) for (const c of x.children ?? []) parents.set(c, x.id);
  const memo = new Map<number, string[]>();
  const stack = (id: number) => {
    let s = memo.get(id);
    if (s) return s;
    s = [];
    for (let k: number | undefined = id; k !== undefined; k = parents.get(k)) {
      const cf = nodes.get(k)?.callFrame;
      if (cf && cf.functionName !== "(root)") s.push(place(cf));
    }
    memo.set(id, s);
    return s;
  };
  const own = (s: string[]) => s.find((x) => / (features|components|lib|app|hooks|proof-editor)[/.]/.test(x) && !x.startsWith("react:"));
  let at = prof.startTime;
  const samples: { t: number; w: number; s: string[] }[] = [];
  for (let i = 0; i < prof.samples.length; i++) {
    at += prof.timeDeltas[i] ?? 0;
    if (at >= build.ts && at <= build.ts + build.dur) samples.push({ s: stack(prof.samples[i]), t: (at - inputTs) / 1000, w: (prof.timeDeltas[i + 1] ?? 0) / 1000 });
  }
  const layouts = on.filter((e) => e.ph === "X" && (e.name === "Layout" || e.name === "UpdateLayoutTree") && e.ts >= build.ts && e.ts <= build.ts + build.dur);
  const forcedIn = (from: number, to: number) => layouts.filter((e) => e.ts >= from && e.ts <= to).reduce((sum, e) => sum + e.dur / 1000, 0);
  const lines: string[] = [];
  let i = 0;
  let outside = 0;
  while (i < samples.length) {
    const s = samples[i].s;
    if (!s.includes("react:renderRootSync") && !s.includes("react:commitRoot") && !s.includes("react:flushPassiveEffects")) {
      outside += samples[i].w;
      i++;
      continue;
    }
    const start = samples[i];
    let j = i;
    let render = 0;
    let commit = 0;
    let passive = 0;
    const comps: Record<string, number> = {};
    let first: string | undefined;
    let effectsTop: Record<string, number> = {};
    for (; j < samples.length; j++) {
      const sj = samples[j].s;
      if (sj.includes("react:renderRootSync")) {
        if (commit > 0 || passive > 0) break;
        render += samples[j].w;
        const o = own(sj);
        if (o) {
          first ??= o;
          comps[o] = (comps[o] ?? 0) + samples[j].w;
        }
      } else if (sj.includes("react:flushPassiveEffects")) {
        passive += samples[j].w;
        const o = own(sj);
        if (o) effectsTop[`p:${o}`] = (effectsTop[`p:${o}`] ?? 0) + samples[j].w;
      } else if (sj.includes("react:commitRoot")) {
        commit += samples[j].w;
        const o = own(sj);
        if (o) effectsTop[`c:${o}`] = (effectsTop[`c:${o}`] ?? 0) + samples[j].w;
      } else if (sj[0] === "(program)" || sj[0] === "(garbage collector)") {
        render += 0;
      } else break;
    }
    const forced = forcedIn(start.t * 1000 + inputTs, (samples[j - 1]?.t ?? start.t) * 1000 + inputTs);
    const top = (r: Record<string, number>, n: number) =>
      Object.entries(r).sort((a, b) => b[1] - a[1]).slice(0, n).map(([k, v]) => `${k.split(" ")[0]}${k.includes(":") ? `(${k.split(" ")[1]?.split("/").at(-1)})` : ""} ${v.toFixed(1)}`).join(", ");
    const label = (first ?? "-").split(" ")[0];
    add(`pass ${label}`, render + commit + passive);
    lines.push(`  @${start.t.toFixed(1)} first=${label} render ${render.toFixed(1)} commit ${commit.toFixed(1)} passive ${passive.toFixed(1)} forced-layout ${forced.toFixed(1)}\n      render: ${top(comps, 6)}\n      effects: ${top(effectsTop, 5)}`);
    effectsTop = {};
    i = j === i ? i + 1 : j;
  }
  presses++;
  add("build task", build.dur / 1000);
  add("outside React", outside);
  add("layout+style in task", forcedIn(build.ts, build.ts + build.dur));
  if (only !== undefined || process.env.ALLPRESSES) {
    console.log(`${name}: build task @${((build.ts - inputTs) / 1000).toFixed(1)} ${(build.dur / 1000).toFixed(1)} ms, outside React ${outside.toFixed(1)}`);
    for (const l of lines) console.log(l);
  }
}
const median = (xs: number[]) => {
  const s = [...xs].sort((a, b) => a - b);
  return s.length % 2 ? s[(s.length - 1) / 2] : (s[s.length / 2 - 1] + s[s.length / 2]) / 2;
};
console.log(`${kind} ${sequence}: ${presses} presses (median ms, and in how many presses)`);
for (const [k, v] of Object.entries(totals).sort((a, b) => median(b[1]) * b[1].length - median(a[1]) * a[1].length))
  console.log(`  ${k.padEnd(40)} ${median(v).toFixed(1).padStart(6)}  (${v.length})`);
