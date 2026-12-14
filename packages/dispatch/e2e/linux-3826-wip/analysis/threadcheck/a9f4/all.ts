import { readFileSync } from "node:fs";
import { gunzipSync } from "node:zlib";
const [tracePath, samplesPath, sideArg, releaseArg, fromArg, toArg] = process.argv.slice(2);
const events = JSON.parse(gunzipSync(readFileSync(tracePath)).toString()).traceEvents as any[];
const frames = JSON.parse(readFileSync(samplesPath, "utf8")).sides[Number(sideArg)] as any[];
const offset = Math.min(...frames.map((f) => f.chromiumPostCompletionTimestamp - f.completedAt));
const releaseUs = (Number(releaseArg) + offset) * 1000;
const rel = (ts: number) => Math.round((ts - releaseUs) / 100) / 10;
const names = new Map<string, string>();
for (const e of events) if (e.ph === "M" && e.name === "thread_name") names.set(`${e.pid}:${e.tid}`, e.args.name);
const mains = [...names.entries()].filter(([, n]) => n === "CrRendererMain").map(([k]) => k);
for (const e of events.filter((e) => mains.includes(`${e.pid}:${e.tid}`) && e.ph === "X" && rel(e.ts) >= Number(fromArg) && rel(e.ts) <= Number(toArg) && (e.dur ?? 0) >= 200 && !/RunTask|ThreadControllerImpl/.test(e.name)).sort((a, b) => a.ts - b.ts))
  console.log(`${`${e.pid}`} ${rel(e.ts)} +${Math.round(e.dur / 100) / 10}ms ${e.name} ${JSON.stringify(e.args?.data ?? {}).slice(0, 120)}`);
