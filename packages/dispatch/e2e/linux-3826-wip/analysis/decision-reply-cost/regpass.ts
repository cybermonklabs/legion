// Usage: bun regpass.ts <press-out-dir> <dist> <kind> [sequence]
// Per press, the render passes from the input to the found frame whose first rendered component is
// AgentRegistryPoller (a registry notify): when each starts, its render time, its commit time and
// the ViewportAnchor snapshot read inside that commit, and which components it rendered most.
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type Frame, placer } from "./srcmap";

const [out, dist, kind, sequence = "first"] = process.argv.slice(2);
const place = placer(dist, join(out, "build.log"));
const dir = join(out, "intermediate", kind);
const sums = { commit: 0, n: 0, passes: 0, render: 0, snapshot: 0 };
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
  const toUs = press.probe.found * 1000 + offset;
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
  const samples: { at: number; w: number; s: string[] }[] = [];
  for (let i = 0; i < prof.samples.length; i++) {
    at += prof.timeDeltas[i] ?? 0;
    if (at < inputTs || at > toUs) continue;
    samples.push({ at, s: stack(prof.samples[i]), w: (prof.timeDeltas[i + 1] ?? 0) / 1000 });
  }
  const lines: string[] = [];
  let i = 0;
  let prevRender = false;
  while (i < samples.length) {
    const s = samples[i].s;
    const isRender = s.includes("react:renderRootSync");
    const startsPass = isRender && !prevRender && s.some((x) => x.startsWith("AgentRegistryPoller "));
    prevRender = isRender || (s.length > 0 && s[0] === "(program)" && prevRender);
    if (!startsPass) {
      i++;
      continue;
    }
    let render = 0;
    let commit = 0;
    let snapshot = 0;
    const comps: Record<string, number> = {};
    let j = i;
    for (; j < samples.length && samples[j].s.includes("react:renderRootSync"); j++) {
      render += samples[j].w;
      const own = samples[j].s.find((x) => / (features|components|lib|app)[/.]/.test(x) && !x.startsWith("react:"));
      if (own) comps[own] = (comps[own] ?? 0) + samples[j].w;
    }
    for (; j < samples.length && samples[j].s.includes("react:commitRoot"); j++) {
      commit += samples[j].w;
      if (samples[j].s.some((x) => x.startsWith("getSnapshotBeforeUpdate features/shell/ViewportAnchor"))) snapshot += samples[j].w;
    }
    sums.render += render;
    sums.commit += commit;
    sums.snapshot += snapshot;
    sums.passes++;
    const top = Object.entries(comps).sort((a, b) => b[1] - a[1]).slice(0, 4).map(([k, v]) => `${k.split(" ")[0]} ${v.toFixed(1)}`).join(", ");
    lines.push(`@${((samples[i].at - inputTs) / 1000).toFixed(1)} render ${render.toFixed(1)} commit ${commit.toFixed(1)} (snapshot ${snapshot.toFixed(1)}) [${top}]`);
    i = j;
    prevRender = false;
  }
  sums.n++;
  console.log(`${f.replace(".cpuprofile", "").padEnd(9)} found ${(press.probe.found - press.inputAt).toFixed(0)}: ${lines.join(" | ")}`);
}
console.log(`mean per press: passes ${(sums.passes / sums.n).toFixed(1)}, render ${(sums.render / sums.n).toFixed(1)} ms, commit ${(sums.commit / sums.n).toFixed(1)} ms, of which ViewportAnchor snapshot ${(sums.snapshot / sums.n).toFixed(1)} ms`);
