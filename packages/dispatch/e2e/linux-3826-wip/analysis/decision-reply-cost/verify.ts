// Usage: bun verify.ts <press-out-dir> <dist> <kind> <press>
// Checks the rebuilt maps against the report's own mapping: for each profile frame whose minified
// name the report mapped to exactly one place, whether the rebuilt map gives the same place.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type Frame, placer } from "./srcmap";

const [out, dist, kind, pressName] = process.argv.slice(2);
const place = placer(dist, join(out, "build.log"));
const names = new Map<string, Set<string>>();
const entries: string[] = JSON.parse(
  readFileSync(join("/legion/scratch/tmp/dr-attr", `names-${out.split("/").at(-4)}.json`), "utf8")
);
for (const k of entries) {
  const sp = k.indexOf(" ");
  const n = k.slice(0, sp);
  if (!names.has(n)) names.set(n, new Set());
  names.get(n)?.add(k.slice(sp + 1).replace("packages/dispatch/web/src/", "").replace(/^packages\//, ""));
}
const prof = JSON.parse(readFileSync(join(out, "intermediate", kind, `${pressName}.cpuprofile`), "utf8"));
let same = 0;
let differ = 0;
const bad: string[] = [];
const seen = new Set<string>();
for (const node of prof.nodes as { callFrame: Frame }[]) {
  const f = node.callFrame;
  if (!/index-\w+\.js/.test(f.url) || f.functionName === "") continue;
  const key = `${f.functionName}:${f.lineNumber}:${f.columnNumber}`;
  if (seen.has(key)) continue;
  seen.add(key);
  const cands = names.get(f.functionName);
  if (cands === undefined || cands.size !== 1) continue;
  const want = [...cands][0];
  const got = place(f);
  const gotPlace = got.startsWith("react:") ? got : got.slice(got.indexOf(" ") + 1);
  const ok = got.startsWith("react:") ? want.startsWith("react-dom:") : gotPlace === want;
  if (ok) same++;
  else {
    differ++;
    if (bad.length < 15) bad.push(`${f.functionName} want ${want} got ${got}`);
  }
}
console.log(`same ${same}, differ ${differ}`);
for (const b of bad) console.log(`  ${b}`);
