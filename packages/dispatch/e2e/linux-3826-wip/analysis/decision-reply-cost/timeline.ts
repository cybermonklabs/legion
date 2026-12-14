// Usage: bun timeline.ts <press-out-dir> <kind> <press> [--samples]
// Prints the main-thread timeline of one press from its input to its native paint.
import { readFileSync } from "node:fs";
import { join } from "node:path";

const [out, kind, pressName, ...flags] = process.argv.slice(2);
const showStacks = flags.includes("--stacks");
const base = join(out, "intermediate", kind, pressName);
const press = JSON.parse(readFileSync(`${base}.json`, "utf8"));

// minified name -> mapped "name path:line" from the report's own source-map attribution
const names = new Map<string, Set<string>>();
{
  const cache = join("/legion/scratch/tmp/dr-attr", `names-${out.split("/").at(-4)}.json`);
  let entries: string[];
  try {
    entries = JSON.parse(readFileSync(cache, "utf8"));
  } catch {
    const report = JSON.parse(readFileSync(join(out, "report.json"), "utf8"));
    const set = new Set<string>();
    for (const a of report.attribution)
      for (const ph of a.phases) {
        for (const k of Object.keys(ph.byFunction)) set.add(k);
        for (const k of Object.keys(ph.byOwn)) set.add(k);
      }
    entries = [...set];
    Bun.write(cache, JSON.stringify(entries));
  }
  for (const k of entries) {
    const sp = k.indexOf(" ");
    if (sp < 0) continue;
    const n = k.slice(0, sp);
    const rest = k.slice(sp + 1);
    if (!names.has(n)) names.set(n, new Set());
    names.get(n)?.add(rest);
  }
}
const reactLines: [number, string][] = [];
{
  const src = readFileSync(
    "/legion/workspaces/cybermonklabs/legion/linux-3826/node_modules/.bun/react-dom@19.2.8+0f58469d5b3bd39f/node_modules/react-dom/cjs/react-dom-client.production.js",
    "utf8"
  ).split("\n");
  src.forEach((line, i) => {
    const m = /^\s*function ([A-Za-z_$][\w$]*)\(/.exec(line);
    if (m) reactLines.push([i + 1, m[1]]);
  });
}
const reactName = (line: number) => {
  let best = "?";
  for (const [l, n] of reactLines) if (l <= line) best = n;
  return best;
};
const mapName = (fn: string, url: string): string => {
  if (url === "") return fn || "(native)";
  const cands = names.get(fn);
  if (!cands || cands.size === 0) return `${fn}@?`;
  const c = [...cands];
  const mapped = c.map((r) => {
    const m = /^react-dom:(\d+)$/.exec(r);
    return m ? `react:${reactName(Number(m[1]))}` : r.replace("packages/dispatch/web/src/", "");
  });
  return mapped.length === 1 ? `${fn}=${mapped[0]}` : `${fn}=${mapped.join("|")}`;
};

// trace
const t = JSON.parse(readFileSync(`${base}.trace.json`, "utf8"));
const ev: any[] = Array.isArray(t) ? t : t.traceEvents;
const mainT = ev.find((e) => e.name === "thread_name" && e.args?.name === "CrRendererMain");
const on = ev.filter((e) => e.pid === mainT.pid && e.tid === mainT.tid);
const dispatched = on.filter(
  (e) =>
    e.name === "EventDispatch" &&
    e.args?.data?.type === (press.input.kind === "pointer" ? "pointerdown" : "keydown")
);
const inputTs = (press.input.kind === "pointer" ? dispatched[0] : dispatched.at(-1)).ts;
const rel = (ts: number) => (ts - inputTs) / 1000;
const input = press.inputAt;
const nativeMs = press.probe.native - input;
const foundMs = press.probe.found - input;
const paintedMs = press.probe.painted - input;
console.log(
  `${kind} ${pressName}: native ${nativeMs.toFixed(1)} found ${foundMs.toFixed(1)} painted ${paintedMs.toFixed(1)}`
);
for (const r of press.resources)
  console.log(
    `  read ${(r.startTime - input).toFixed(1)}→${(r.responseEnd - input).toFixed(1)} ${r.name.replace(/^https?:\/\/[^/]+/, "").slice(0, 90)}`
  );
for (const j of press.probe.jsonReads)
  console.log(`  json ${j.chars} start ${(j.start - input).toFixed(1)} parsed ${(j.parsed - input).toFixed(1)}`);

const until = nativeMs + 2;
const tasks = on
  .filter(
    (e) => e.ph === "X" && (e.name === "ThreadControllerImpl::RunTask" || e.name === "RunTask")
  )
  .sort((a, b) => a.ts - b.ts || b.dur - a.dur);
const top: any[] = [];
let reached = -Infinity;
for (const task of tasks) {
  if (task.ts >= reached) {
    top.push(task);
    reached = task.ts + task.dur;
  }
}

// profile
const prof = JSON.parse(readFileSync(`${base}.cpuprofile`, "utf8"));
const nodes = new Map<number, any>(prof.nodes.map((n: any) => [n.id, n]));
const parents = new Map<number, number>();
for (const n of prof.nodes) for (const c of n.children ?? []) parents.set(c, n.id);
let at = prof.startTime;
const samples = prof.samples.map((id: number, i: number) => {
  at += prof.timeDeltas[i] ?? 0;
  return { at, id, w: (prof.timeDeltas[i + 1] ?? 0) / 1000 };
});
const stackOf = (id: number) => {
  const s: string[] = [];
  for (let n: number | undefined = id; n !== undefined; n = parents.get(n)) {
    const f = nodes.get(n)?.callFrame;
    if (!f) continue;
    if (f.functionName === "(root)") continue;
    s.push(mapName(f.functionName, f.url));
  }
  return s;
};

const sum = (a: Record<string, number>, k: string, v: number) => {
  a[k] = (a[k] ?? 0) + v;
};
let busyTotal = 0;
for (const task of top) {
  const s = rel(task.ts);
  const e = rel(task.ts + task.dur);
  if (e < -1 || s > until) continue;
  const durMs = task.dur / 1000;
  busyTotal += Math.min(e, until) - Math.max(s, 0);
  if (durMs < 0.3) continue;
  const inside = on.filter((x) => x.ts >= task.ts && x.ts <= task.ts + task.dur);
  const self: Record<string, number> = {};
  for (const x of inside)
    if (x.ph === "X" && ["Layout", "UpdateLayoutTree", "Paint", "PrePaint", "Commit", "Layerize"].includes(x.name))
      sum(self, x.name, x.dur / 1000);
  const kinds = inside
    .filter((x) => x.ph === "X" && ["FunctionCall", "TimerFire", "FireAnimationFrame", "EventDispatch", "RunMicrotasks", "EvaluateScript"].includes(x.name) )
    .map((x) => `${x.name}${x.args?.data?.type ? `:${x.args.data.type}` : ""}${x.args?.data?.functionName ? `:${x.args.data.functionName}` : ""}`);
  const kindCount: Record<string, number> = {};
  for (const k of kinds) sum(kindCount, k, 1);
  const sent = inside
    .filter((x) => x.name === "ResourceSendRequest")
    .map((x) => `send ${rel(x.ts).toFixed(1)} ${String(x.args?.data?.url).replace(/^https?:\/\/[^/]+/, "").slice(0, 50)}`);
  console.log(
    `\nTASK ${s.toFixed(1)}→${e.toFixed(1)} (${durMs.toFixed(1)} ms) ${Object.entries(self)
      .map(([k, v]) => `${k} ${v.toFixed(1)}`)
      .join(", ")}`
  );
  console.log(
    `  events: ${Object.entries(kindCount)
      .slice(0, 8)
      .map(([k, v]) => `${k}×${v}`)
      .join(", ")}`
  );
  for (const x of sent) console.log(`  ${x}`);
  const lay = inside.filter((x) => x.ph === "X" && (x.name === "Layout" || x.name === "UpdateLayoutTree") && x.dur > 300);
  for (const x of lay) {
    // which JS frame forced it (sample right before)
    const near = samples.filter((sm: any) => sm.at >= x.ts && sm.at <= x.ts + x.dur);
    const st = near.length ? stackOf(near[0].id).filter((f: string) => !f.startsWith("(")).slice(0, 6).join(" < ") : "(no sample)";
    console.log(`  ${x.name} ${rel(x.ts).toFixed(1)} ${(x.dur / 1000).toFixed(1)}ms  ← ${st}`);
  }
  const incl: Record<string, number> = {};
  const selfFn: Record<string, number> = {};
  const phase: Record<string, number> = {};
  for (const sm of samples) {
    if (sm.at < task.ts || sm.at > task.ts + task.dur) continue;
    const st = stackOf(sm.id);
    sum(selfFn, st[0] ?? "?", sm.w);
    const seen = new Set<string>();
    for (const f of st) {
      if (!f.includes("/") && !f.includes("react:")) continue;
      if (seen.has(f)) continue;
      seen.add(f);
      sum(incl, f, sm.w);
    }
    const j = st.join(" ");
    const p = j.includes("react:commitRoot") || j.includes("react:flushLayoutEffects") || j.includes("react:commitMutationEffects")
      ? j.includes("react:flushPassiveEffects") ? "passive" : "commit"
      : j.includes("react:flushPassiveEffects")
        ? "passive"
        : j.includes("react:renderRootSync") || j.includes("react:renderRootConcurrent") || j.includes("react:performUnitOfWork")
          ? "render"
          : "other";
    sum(phase, p, sm.w);
  }
  const fmt = (r: Record<string, number>, n: number, min = 0.4) =>
    Object.entries(r)
      .filter(([, v]) => v >= min)
      .sort((a, b) => b[1] - a[1])
      .slice(0, n)
      .map(([k, v]) => `${v.toFixed(1)} ${k}`)
      .join("\n    ");
  console.log(`  react phases: ${Object.entries(phase).map(([k, v]) => `${k} ${v.toFixed(1)}`).join(", ")}`);
  console.log(`  inclusive:\n    ${fmt(incl, 40)}`);
  console.log(`  self:\n    ${fmt(selfFn, 15)}`);
  if (showStacks) {
    for (const sm of samples) {
      if (sm.at < task.ts || sm.at > task.ts + task.dur) continue;
      console.log(`    @${rel(sm.at).toFixed(1)} ${stackOf(sm.id).slice(0, 14).join(" < ")}`);
    }
  }
}
console.log(`\nbusy from input to native: ${busyTotal.toFixed(1)} ms`);
