import { readFileSync } from "node:fs";
import { gunzipSync } from "node:zlib";
const [tracePath, samplesPath, sideArg, releaseArg, fromArg, toArg] = process.argv.slice(2);
const events = JSON.parse(gunzipSync(readFileSync(tracePath)).toString()).traceEvents as any[];
const frames = JSON.parse(readFileSync(samplesPath, "utf8")).sides[Number(sideArg)] as any[];
const offset = Math.min(...frames.map((f) => f.chromiumPostCompletionTimestamp - f.completedAt));
const releaseUs = (Number(releaseArg) + offset) * 1000;
const rel = (ts: number) => Math.round((ts - releaseUs) / 100) / 10;
for (const e of events.filter((e) => /FunctionCall|TimerFire|TimerInstall|ResourceFinish|XHRReadyStateChange|ResourceReceiveResponse|ResourceSendRequest/.test(e.name) && rel(e.ts) >= Number(fromArg) && rel(e.ts) <= Number(toArg)).sort((a, b) => a.ts - b.ts)) {
  const d = e.args?.data ?? {};
  console.log(`${rel(e.ts)} +${Math.round((e.dur ?? 0) / 100) / 10} ${e.name} ${d.functionName ?? ""} ${String(d.url ?? "").split("/").pop()}:${d.lineNumber ?? ""}:${d.columnNumber ?? ""} ${d.timerId ?? ""} ${d.timeout ?? ""} ${String(d.requestId ?? "")}`);
}
