// Usage: bun setters.ts <press-out-dir> <dist> <kind...>
// The state updates the profiles caught being scheduled between the input and the first render
// pass that runs in a scheduler task (`performWorkUntilDeadline`) after the press task: each
// caught update's nearest frame of this repository, how often, and in which React phase.
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type Frame, placer } from "./srcmap";

const [out, dist, ...kinds] = process.argv.slice(2);
const place = placer(dist, join(out, "build.log"));
const counts: Record<string, number> = {};
let presses = 0;
for (const kind of kinds) {
  const dir = join(out, "intermediate", kind);
  for (const f of readdirSync(dir).filter((x) => x.startsWith("first-") && x.endsWith(".cpuprofile"))) {
    const base = join(dir, f.replace(".cpuprofile", ""));
    const t = JSON.parse(readFileSync(`${base}.trace.json`, "utf8"));
    const ev: { name: string; ts: number; pid: number; tid: number; args?: { name?: string; data?: { type?: string } } }[] = Array.isArray(t) ? t : t.traceEvents;
    const mainT = ev.find((e) => e.name === "thread_name" && e.args?.name === "CrRendererMain");
    if (!mainT) continue;
    const inputTs = ev.find((e) => e.pid === mainT.pid && e.tid === mainT.tid && e.name === "EventDispatch" && e.args?.data?.type === "pointerdown")?.ts;
    if (inputTs === undefined) continue;
    const prof = JSON.parse(readFileSync(`${base}.cpuprofile`, "utf8"));
    const nodes = new Map<number, { callFrame: Frame }>(prof.nodes.map((x: { id: number }) => [x.id, x]));
    const parents = new Map<number, number>();
    for (const x of prof.nodes) for (const c of x.children ?? []) parents.set(c, x.id);
    const stack = (id: number) => {
      const s: string[] = [];
      for (let k: number | undefined = id; k !== undefined; k = parents.get(k)) {
        const cf = nodes.get(k)?.callFrame;
        if (cf && cf.functionName !== "(root)") s.push(place(cf));
      }
      return s;
    };
    let at = prof.startTime;
    let sawPressTask = false;
    for (let i = 0; i < prof.samples.length; i++) {
      at += prof.timeDeltas[i] ?? 0;
      if (at < inputTs) continue;
      const s = stack(prof.samples[i]);
      const viaTask = s.includes("performWorkUntilDeadline scheduler:121") && s.includes("react:renderRootSync");
      if (viaTask && sawPressTask) break;
      if ((at - inputTs) / 1000 > 2) sawPressTask = true;
      const k = s.findIndex((x) => /^react:(dispatchSetState|dispatchReducerAction|forceStoreRerender|scheduleUpdateOnFiber|requestUpdateLane|enqueueConcurrentHookUpdate|dispatchSetStateInternal|startTransition)/.test(x));
      if (k < 0) continue;
      const caller = s.slice(k + 1).find((x) => !x.startsWith("react:") && / (features|components|lib|app|hooks|api)[/.]|@tanstack|scheduler/.test(x)) ?? "?";
      const phase = s.includes("react:flushPassiveEffects") ? "passive" : s.includes("react:flushLayoutEffects") ? "layout" : s.includes("react:renderRootSync") ? "render" : "event/other";
      const key = `${s[k]} ← ${caller} [${phase}]`;
      counts[key] = (counts[key] ?? 0) + 1;
    }
    presses++;
  }
}
console.log(`${presses} presses`);
for (const [k, v] of Object.entries(counts).sort((a, b) => b[1] - a[1]).slice(0, 40)) console.log(`${String(v).padStart(4)} ${k}`);
