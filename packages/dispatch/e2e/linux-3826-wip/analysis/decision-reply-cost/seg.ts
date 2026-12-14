// Usage: bun seg.ts <press-out-dir> <kind> [sequence]
// One line per press: each main-thread task of at least 2 ms from the input to the found frame,
// as start+duration (trace ms from the input's dispatch), and the reads it sent.
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const [out, kind, sequence = "first"] = process.argv.slice(2);
const dir = join(out, "intermediate", kind);
const sums: Record<string, number[]> = {};
for (const f of readdirSync(dir).filter((x) => x.startsWith(`${sequence}-`) && x.endsWith(".trace.json"))) {
  const base = join(dir, f.replace(".trace.json", ""));
  const press = JSON.parse(readFileSync(`${base}.json`, "utf8"));
  const t = JSON.parse(readFileSync(`${base}.trace.json`, "utf8"));
  const ev: { name: string; ph: string; ts: number; dur: number; pid: number; tid: number; args?: { name?: string; data?: { type?: string; url?: string } } }[] =
    Array.isArray(t) ? t : t.traceEvents;
  const mainT = ev.find((e) => e.name === "thread_name" && e.args?.name === "CrRendererMain");
  if (!mainT) continue;
  const on = ev.filter((e) => e.pid === mainT.pid && e.tid === mainT.tid);
  const disp = on.filter((e) => e.name === "EventDispatch" && e.args?.data?.type === "pointerdown");
  const inputTs = disp[0]?.ts;
  if (inputTs === undefined) continue;
  const offset = inputTs - press.inputAt * 1000;
  const to = press.probe.found * 1000 + offset;
  const tasks = on
    .filter((e) => e.ph === "X" && (e.name === "ThreadControllerImpl::RunTask" || e.name === "RunTask"))
    .sort((a, b) => a.ts - b.ts || b.dur - a.dur);
  let reached = -Infinity;
  const parts: string[] = [];
  const labelled: Record<string, number> = { press: 0, preIssue: 0, gap: 0, build: 0, small: 0 };
  let issueSent = false;
  let lastEnd = inputTs;
  for (const task of tasks) {
    if (task.ts < reached) continue;
    reached = task.ts + task.dur;
    if (reached < inputTs - 500 || task.ts > to) continue;
    const sent = on
      .filter((e) => e.name === "ResourceSendRequest" && e.ts >= task.ts && e.ts <= task.ts + task.dur)
      .map((e) => (e.args?.data?.url ?? "").replace(/^https?:\/\/[^/]+\/api\/v\d\//, "").replace(/[?].*/, "").replace(/[0-9a-f-]{36}/g, "*").slice(0, 22));
    const d = task.dur / 1000;
    const s = (task.ts - inputTs) / 1000;
    labelled.gap += Math.max(0, (task.ts - lastEnd) / 1000);
    lastEnd = Math.min(task.ts + task.dur, to);
    const contains = task.ts <= inputTs && task.ts + task.dur > inputTs;
    if (contains) labelled.press += d;
    else if (d < 2) labelled.small += d;
    else if (!issueSent) labelled.preIssue += d;
    else labelled.build += d;
    if (sent.some((u) => u.startsWith("issues/") || u.includes("readiness"))) issueSent = true;
    if (d >= 2) parts.push(`${s.toFixed(0)}+${d.toFixed(0)}${sent.length ? `[${sent.join(",")}]` : ""}`);
  }
  for (const [k, v] of Object.entries(labelled)) (sums[k] ??= []).push(v);
  (sums.found ??= []).push(press.probe.found - press.inputAt);
  console.log(`${f.replace(".trace.json", "").padEnd(9)} found ${(press.probe.found - press.inputAt).toFixed(0)}: ${parts.join("  ")}`);
}
const median = (xs: number[]) => [...xs].sort((a, b) => a - b)[Math.floor(xs.length / 2)];
console.log(Object.entries(sums).map(([k, v]) => `${k} median ${median(v).toFixed(1)}`).join(", "));
