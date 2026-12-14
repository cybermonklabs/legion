// Usage: bun agg.ts <press-out-dir> <kind> <sequence>
// Mean, over the presses, of the main thread's work from the input to the probe's found frame:
// busy time, layout, and CPU time inclusive by mapped function.
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const [out, kind, sequence = "first"] = process.argv.slice(2);
const dir = join(out, "intermediate", kind);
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
    if (!names.has(n)) names.set(n, new Set());
    names.get(n)?.add(k.slice(sp + 1));
  }
}
const reactLines: [number, string][] = [];
readFileSync(
  "/legion/workspaces/cybermonklabs/legion/linux-3826/node_modules/.bun/react-dom@19.2.8+0f58469d5b3bd39f/node_modules/react-dom/cjs/react-dom-client.production.js",
  "utf8"
)
  .split("\n")
  .forEach((line, i) => {
    const m = /^\s*function ([A-Za-z_$][\w$]*)\(/.exec(line);
    if (m) reactLines.push([i + 1, m[1]]);
  });
function reactName(line: number) {
  let best = "?";
  for (const [l, n] of reactLines) if (l <= line) best = n;
  return best;
}
function mapName(fn: string, url: string): string {
  if (url === "") return fn || "(native)";
  const cands = names.get(fn);
  if (!cands || cands.size === 0) return `${fn}@?`;
  const mapped = [...cands]
    .filter((r) => !r.startsWith("@datadog") && !r.startsWith("micromark") && !r.startsWith("mdast"))
    .map((r) => {
      const m = /^react-dom:(\d+)$/.exec(r);
      return m ? `react:${reactName(Number(m[1]))}` : r.replace("packages/dispatch/web/src/", "");
    });
  if (mapped.length === 0) return `${fn}=lib`;
  return mapped.length === 1 ? mapped[0] : `{${mapped.slice(0, 3).join("|")}}`;
}

type Row = Record<string, number>;
const totals: Row = {};
const perPress: string[] = [];
const files = readdirSync(dir).filter((f) => f.startsWith(`${sequence}-`) && f.endsWith(".cpuprofile"));
let n = 0;
const metrics: Row = {};
const add = (r: Row, k: string, v: number) => {
  r[k] = (r[k] ?? 0) + v;
};
for (const f of files) {
  const base = join(dir, f.replace(".cpuprofile", ""));
  const press = JSON.parse(readFileSync(`${base}.json`, "utf8"));
  if (!press.probe?.found) continue;
  const t = JSON.parse(readFileSync(`${base}.trace.json`, "utf8"));
  const ev: any[] = Array.isArray(t) ? t : t.traceEvents;
  const mainT = ev.find((e) => e.name === "thread_name" && e.args?.name === "CrRendererMain");
  const on = ev.filter((e) => e.pid === mainT.pid && e.tid === mainT.tid);
  const disp = on.filter(
    (e) =>
      e.name === "EventDispatch" &&
      e.args?.data?.type === (press.input.kind === "pointer" ? "pointerdown" : "keydown")
  );
  const inputTs = (press.input.kind === "pointer" ? disp[0] : disp.at(-1)).ts;
  const offset = inputTs - press.inputAt * 1000;
  const from = inputTs;
  const to = press.probe.found * 1000 + offset;
  // busy
  const tasks = on
    .filter((e) => e.ph === "X" && (e.name === "ThreadControllerImpl::RunTask" || e.name === "RunTask"))
    .sort((a, b) => a.ts - b.ts);
  let busy = 0;
  let reached = -Infinity;
  let longest = 0;
  for (const task of tasks) {
    const end = task.ts + task.dur;
    const s = Math.max(task.ts, reached, from);
    if (Math.min(end, to) > s) busy += Math.min(end, to) - s;
    if (task.ts >= reached && end > from && task.ts < to) longest = Math.max(longest, task.dur);
    reached = Math.max(reached, end);
  }
  let layout = 0;
  let style = 0;
  for (const e of on) {
    if (e.ph !== "X" || e.ts < from || e.ts > to) continue;
    if (e.name === "Layout") layout += e.dur;
    if (e.name === "UpdateLayoutTree") style += e.dur;
  }
  const prof = JSON.parse(readFileSync(`${base}.cpuprofile`, "utf8"));
  const nodes = new Map<number, any>(prof.nodes.map((x: any) => [x.id, x]));
  const parents = new Map<number, number>();
  for (const x of prof.nodes) for (const c of x.children ?? []) parents.set(c, x.id);
  const mapped = new Map<number, string>();
  const nameOf = (id: number) => {
    let m = mapped.get(id);
    if (m === undefined) {
      const cf = nodes.get(id).callFrame;
      m = mapName(cf.functionName, cf.url);
      mapped.set(id, m);
    }
    return m;
  };
  let at = prof.startTime;
  const row: Row = {};
  let commits = 0;
  let inCommit = false;
  for (let i = 0; i < prof.samples.length; i++) {
    at += prof.timeDeltas[i] ?? 0;
    const w = (prof.timeDeltas[i + 1] ?? 0) / 1000;
    if (at < from || at > to) continue;
    const seen = new Set<string>();
    let isCommit = false;
    for (let id: number | undefined = prof.samples[i]; id !== undefined; id = parents.get(id)) {
      const cf = nodes.get(id)?.callFrame;
      if (!cf || cf.functionName === "(root)") continue;
      const nm = nameOf(id);
      if (nm === "react:commitRoot") isCommit = true;
      if (seen.has(nm)) continue;
      seen.add(nm);
      add(row, nm, w);
    }
    if (isCommit && !inCommit) commits++;
    inCommit = isCommit;
  }
  for (const [k, v] of Object.entries(row)) add(totals, k, v);
  add(metrics, "busy", busy / 1000);
  add(metrics, "layout", layout / 1000);
  add(metrics, "style", style / 1000);
  add(metrics, "longest", longest / 1000);
  add(metrics, "found", press.probe.found - press.inputAt);
  add(metrics, "native", press.probe.native - press.inputAt);
  add(metrics, "commitRuns", commits);
  perPress.push(
    `${f.replace(".cpuprofile", "")}: found ${(press.probe.found - press.inputAt).toFixed(0)} native ${(press.probe.native - press.inputAt).toFixed(0)} busy ${(busy / 1000).toFixed(0)} longest ${(longest / 1000).toFixed(0)} layout ${(layout / 1000).toFixed(1)} style ${(style / 1000).toFixed(1)}`
  );
  n++;
}
console.log(`${out.split("/").at(-4)} ${kind} ${sequence}: n=${n}`);
console.log(Object.entries(metrics).map(([k, v]) => `${k} ${(v / n).toFixed(1)}`).join(", "));
const rows = Object.entries(totals)
  .map(([k, v]) => [k, v / n] as const)
  .filter(([, v]) => v >= 0.5)
  .sort((a, b) => b[1] - a[1]);
for (const [k, v] of rows.slice(0, Number(process.env.TOP ?? 90))) console.log(`${v.toFixed(1).padStart(6)} ${k}`);
if (process.env.PRESSES) for (const p of perPress) console.log(p);
