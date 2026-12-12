import { readFile } from "node:fs/promises";

const [basePath, mathPath] = process.argv.slice(2);
if (!basePath || !mathPath || process.argv.length !== 4) {
  throw new Error("Usage: bun e2e/math-speed-compare.ts <base.json> <math.json>");
}
const readings: { variant: string; samples_ms: number[] }[] = [];
for (const [path, variant] of [
  [basePath, "base"],
  [mathPath, "math"],
] as const) {
  const reading = JSON.parse(await readFile(path, "utf8"));
  if (
    reading.variant !== variant ||
    reading.formulas !== 50 ||
    reading.loads !== 7 ||
    !Array.isArray(reading.samples_ms) ||
    reading.samples_ms.length !== 7 ||
    !reading.samples_ms.every(
      (value: unknown) => typeof value === "number" && Number.isFinite(value) && value > 0
    )
  ) {
    throw new Error(
      `${path} must contain seven positive timings of fifty formulas for ${variant}.`
    );
  }
  readings.push(reading);
}
const base = Math.min(...readings[0].samples_ms);
const math = Math.min(...readings[1].samples_ms);
const ratio = math / base;
console.log(
  JSON.stringify(
    { base_fastest_ms: base, math_fastest_ms: math, ratio, maximum_ratio: 1.1 },
    null,
    2
  )
);
if (ratio > 1.1)
  throw new Error(
    `Math was ${((ratio - 1) * 100).toFixed(2)}% later than source rendering. The limit is 10%.`
  );
