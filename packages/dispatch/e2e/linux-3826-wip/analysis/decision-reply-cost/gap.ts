// Usage: bun gap.ts <press-out-dir> <kind>
// Per press: from the last document read's end to the found frame, the build task, the time
// before it and after it, and the tasks of 1 ms or more before it (trace ms from the input).
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
const [out, kind] = process.argv.slice(2);
const dir = join(out, "intermediate", kind);
const rows: number[][] = [];
for (const f of readdirSync(dir).filter((x) => x.startsWith("first-") && x.endsWith(".trace.json"))) {
  const base = join(dir, f.replace(".trace.json", ""));
  const press = JSON.parse(readFileSync(`${base}.json`, "utf8"));
  const t = JSON.parse(readFileSync(`${base}.trace.json`, "utf8"));
  const ev: { name: string; ph: string; ts: number; dur: number; pid: number; tid: number; args?: { name?: string; data?: { type?: string } } }[] = Array.isArray(t) ? t : t.traceEvents;
  const mainT = ev.find((e) => e.name === "thread_name" && e.args?.name === "CrRendererMain");
  if (!mainT) continue;
  const on = ev.filter((e) => e.pid === mainT.pid && e.tid === mainT.tid);
  const inputTs = on.find((e) => e.name === "EventDispatch" && e.args?.data?.type === "pointerdown")?.ts ?? 0;
  const offset = inputTs - press.inputAt * 1000;
  const rel = (us: number) => (us - inputTs) / 1000;
  const waited = press.resources.filter((r: { startTime: number; responseEnd: number; name: string }) => r.startTime >= press.inputAt - 1 && r.responseEnd <= press.probe.found && /\/issues\/[^/]+$|readiness/.test(r.name));
  const docEnd = Math.max(...waited.map((r: { responseEnd: number }) => r.responseEnd)) - press.inputAt;
  const found = press.probe.found - press.inputAt;
  let reached = -Infinity;
  const tasks = [];
  for (const task of on.filter((e) => e.ph === "X" && (e.name === "ThreadControllerImpl::RunTask" || e.name === "RunTask")).sort((a, b) => a.ts - b.ts || b.dur - a.dur)) {
    if (task.ts < reached) continue;
    reached = task.ts + task.dur;
    if (rel(task.ts + task.dur) > docEnd - 3 && rel(task.ts) < found) tasks.push(task);
  }
  const build = [...tasks].sort((a, b) => b.dur - a.dur)[0];
  const before = tasks.filter((x) => x.ts < build.ts).reduce((s, x) => s + x.dur / 1000, 0);
  const after = tasks.filter((x) => x.ts > build.ts).reduce((s, x) => s + x.dur / 1000, 0);
  rows.push([found - docEnd, rel(build.ts) - docEnd, build.dur / 1000, before, after, found - rel(build.ts + build.dur)]);
}
const med = (i: number) => { const s = rows.map((r) => r[i]).sort((a, b) => a - b); return s[Math.floor(s.length / 2)].toFixed(1); };
console.log(`${kind}: phase(docEnd→found) ${med(0)}, docEnd→build start ${med(1)}, build task ${med(2)}, busy before build ${med(3)}, busy after build ${med(4)}, build end→found ${med(5)}`);
