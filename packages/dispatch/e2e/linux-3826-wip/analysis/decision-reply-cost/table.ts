// Usage: bun table.ts <press-out-dir> <dist> <kind> [sequence]
// Medians over the presses of the open's critical path, in ms from the input (trace clock aligned
// to the input as the report aligns it).
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type Frame, placer } from "./srcmap";

const [out, dist, kind, sequence = "first"] = process.argv.slice(2);
const place = placer(dist, join(out, "build.log"));
const dir = join(out, "intermediate", kind);
const cols: Record<string, number[]> = {};
const put = (k: string, v: number | undefined) => {
  if (v !== undefined && Number.isFinite(v)) (cols[k] ??= []).push(v);
};
type Ev = { name: string; ph: string; ts: number; dur: number; pid: number; tid: number; args?: { name?: string; data?: { type?: string; url?: string } } };
for (const f of readdirSync(dir).filter((x) => x.startsWith(`${sequence}-`) && x.endsWith(".cpuprofile"))) {
  const base = join(dir, f.replace(".cpuprofile", ""));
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
  const rel = (us: number) => (us - inputTs) / 1000;
  const relPerf = (perf: number) => perf - press.inputAt;
  const found = relPerf(press.probe.found);
  const tasks: Ev[] = [];
  let reached = -Infinity;
  for (const task of on
    .filter((e) => e.ph === "X" && (e.name === "ThreadControllerImpl::RunTask" || e.name === "RunTask"))
    .sort((a, b) => a.ts - b.ts || b.dur - a.dur)) {
    if (task.ts < reached) continue;
    reached = task.ts + task.dur;
    if (task.ts + task.dur > inputTs && rel(task.ts) < found) tasks.push(task);
  }
  const pressTask = tasks.find((x) => x.ts <= inputTs && x.ts + x.dur > inputTs);
  const sends = on.filter((e) => e.name === "ResourceSendRequest" && e.ts >= inputTs);
  const docSend = sends.find((e) => /\/issues\/|readiness/.test(e.args?.data?.url ?? ""));
  const waited = press.resources.filter(
    (r: { startTime: number; responseEnd: number; name: string }) =>
      r.startTime >= press.inputAt - 1 && r.responseEnd <= press.probe.found && /\/issues\/[^/]+$|readiness/.test(r.name)
  );
  const docEnd = waited.length ? Math.max(...waited.map((r: { responseEnd: number }) => relPerf(r.responseEnd))) : undefined;
  const build = tasks.filter((x) => docEnd !== undefined && rel(x.ts + x.dur) > docEnd - 3).sort((a, b) => b.dur - a.dur)[0];
  let busy = 0;
  for (const x of tasks) busy += Math.min(rel(x.ts + x.dur), found) - Math.max(rel(x.ts), 0);
  put("press task", pressTask ? pressTask.dur / 1000 : undefined);
  put("document reads sent", docSend ? rel(docSend.ts) : undefined);
  put("document reads answered", docEnd);
  put("build task", build ? build.dur / 1000 : undefined);
  put("found", found);
  put("native", press.probe.native === null ? undefined : relPerf(press.probe.native));
  put("busy to found", busy);
  // the profile: InboxBody passes and the registry pass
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
  let at = prof.startTime;
  const samples: { t: number; w: number; s: string[] }[] = [];
  for (let i = 0; i < prof.samples.length; i++) {
    at += prof.timeDeltas[i] ?? 0;
    const tm = (at - inputTs) / 1000;
    if (tm >= 0 && tm <= found) samples.push({ s: stack(prof.samples[i]), t: tm, w: (prof.timeDeltas[i + 1] ?? 0) / 1000 });
  }
  let postPress = 0;
  let registry = 0;
  let registrySnapshot = 0;
  let i = 0;
  while (i < samples.length) {
    if (!samples[i].s.includes("react:renderRootSync")) {
      i++;
      continue;
    }
    const startT = samples[i].t;
    const viaTask = samples[i].s.includes("performWorkUntilDeadline scheduler:121");
    const viaRegistry = samples[i].s.some((x) => x.startsWith("AgentRegistryPoller "));
    let j = i;
    let w = 0;
    let inbox = false;
    let snap = 0;
    for (; j < samples.length && (samples[j].s.includes("react:renderRootSync") || samples[j].s[0] === "(program)"); j++) {
      w += samples[j].w;
      if (samples[j].s.some((x) => x.startsWith("InboxBody "))) inbox = true;
    }
    for (; j < samples.length && samples[j].s.includes("react:commitRoot"); j++) {
      w += samples[j].w;
      if (samples[j].s.some((x) => x.startsWith("getSnapshotBeforeUpdate features/shell/ViewportAnchor"))) snap += samples[j].w;
    }
    if (viaTask && inbox && pressTask && startT > rel(pressTask.ts + pressTask.dur) - 1 && postPress === 0) postPress = w;
    if (viaRegistry && inbox && docEnd !== undefined && startT > docEnd - 3) {
      registry += w;
      registrySnapshot += snap;
    }
    i = j;
  }
  put("post-press InboxBody pass", postPress);
  put("registry pass before found", registry);
  put("  of which ViewportAnchor snapshot", registrySnapshot);
}
const median = (xs: number[]) => {
  const s = [...xs].sort((a, b) => a - b);
  return s.length % 2 ? s[(s.length - 1) / 2] : (s[s.length / 2 - 1] + s[s.length / 2]) / 2;
};
console.log(`${out.split("/").at(-4)} ${kind} ${sequence}`);
for (const [k, v] of Object.entries(cols)) console.log(`  ${k.padEnd(36)} median ${median(v).toFixed(1).padStart(6)}  (n ${v.length})`);
