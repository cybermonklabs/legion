import { createInterface } from "node:readline";
import type { ObservedPair } from "../server/compare/calibration";
import { diagnoseCalibration } from "../server/compare/calibration-diagnosis";

const records: ObservedPair[] = [];
for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
  if (line.trim()) records.push(JSON.parse(line));
}
console.log(
  JSON.stringify(
    diagnoseCalibration(records).sort(
      (a, b) =>
        a.measure.localeCompare(b.measure) ||
        a.form.localeCompare(b.form) ||
        (a.hours ?? Number.POSITIVE_INFINITY) - (b.hours ?? Number.POSITIVE_INFINITY)
    ),
    null,
    2
  )
);
