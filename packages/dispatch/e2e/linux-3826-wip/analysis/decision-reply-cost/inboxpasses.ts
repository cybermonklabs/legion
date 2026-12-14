// Usage: bun inboxpasses.ts <press-out-dir> <dist> <kind> [sequence]
// Per press, each render pass that rendered InboxBody from the input to 30 ms past the found
// frame: its start, its render and commit time, and the first registry or query frame that
// started it, against the found frame and the agents/states read (trace ms from the input).
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type Frame, placer } from "./srcmap";

const [out, dist, kind, sequence = "first"] = process.argv.slice(2);
const place = placer(dist, join(out, "build.log"));
const dir = join(out, "intermediate", kind);
for (const f of readdirSync(dir).filter((x) => x.startsWith(`${sequence}-`) && x.endsWith(".cpuprofile"))) {
  const base = join(dir, f.replace(".cpuprofile", ""));
  const press = JSON.parse(readFileSync(`${base}.json`, "utf8"));
  if (!press.probe?.found) continue;
  const t = JSON.parse(readFileSync(`${base}.trace.json`, "utf8"));
  const ev: { name: string; ts: number; dur: number; ph: string; pid: number; tid: number; args?: { name?: string; data?: { type?: string } } }[] = Array.isArray(t) ? t : t.traceEvents;
  const mainT = ev.find((e) => e.name === "thread_name" && e.args?.name === "CrRendererMain");
  if (!mainT) continue;
  const on = ev.filter((e) => e.pid === mainT.pid && e.tid === mainT.tid);
  const inputTs = on.find((e) => e.name === "EventDispatch" && e.args?.data?.type === "pointerdown")?.ts;
  if (inputTs === undefined) continue;
  const offset = inputTs - press.inputAt * 1000;
  const rel = (perf: number) => (perf * 1000 + offset - inputTs) / 1000;
  const found = rel(press.probe.found);
  const paints = on.filter((e) => e.name === "Paint" && e.ts > inputTs).map((e) => (e.ts - inputTs) / 1000);
  const framePaint = paints.find((p) => p >= found - 1);
  const states = press.resources.find((r: { name: string }) => /agents\/states/.test(r.name));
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
    if (tm < 0 || tm > found + 30) continue;
    samples.push({ s: stack(prof.samples[i]), t: tm, w: (prof.timeDeltas[i + 1] ?? 0) / 1000 });
  }
  const passes: string[] = [];
  let i = 0;
  while (i < samples.length) {
    if (!samples[i].s.includes("react:renderRootSync")) {
      i++;
      continue;
    }
    let j = i;
    let render = 0;
    let inbox = 0;
    for (; j < samples.length && (samples[j].s.includes("react:renderRootSync") || samples[j].s[0] === "(program)"); j++) {
      render += samples[j].w;
      if (samples[j].s.some((x) => x.startsWith("InboxBody "))) inbox += samples[j].w;
    }
    let commit = 0;
    for (; j < samples.length && samples[j].s.includes("react:commitRoot"); j++) commit += samples[j].w;
    if (inbox > 0) {
      const how = samples[i].s.includes("performWorkUntilDeadline scheduler:121") ? "task" : samples[i].s.includes("react:processRootScheduleInMicrotask") ? "micro" : "sync";
      passes.push(`${samples[i].t.toFixed(0)}(${how}) r${render.toFixed(1)}+c${commit.toFixed(1)}`);
    }
    i = j;
  }
  console.log(
    `${f.replace(".cpuprofile", "").padEnd(9)} found ${found.toFixed(0)} paint ${framePaint?.toFixed(0)} states ${states ? `${rel(states.startTime).toFixed(0)}-${rel(states.responseEnd).toFixed(0)}` : "-"}: ${passes.join("  ")}`
  );
}
