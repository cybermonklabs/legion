import { createInterface } from "node:readline";
import { fitCalibration, type ObservedPair } from "../server/compare/calibration";

const records: ObservedPair[] = [];
for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
  if (line.trim()) records.push(JSON.parse(line));
}
const results = fitCalibration(records).sort(
  (a, b) => a.measure.localeCompare(b.measure) || a.form.localeCompare(b.form) || a.hours - b.hours
);
if (process.argv.includes("--with-folds")) {
  console.log(JSON.stringify(results, null, 2));
} else {
  console.log(
    JSON.stringify(
      results.map(({ folds, detection_all_pairs, ...aggregate }) => aggregate),
      null,
      2
    )
  );
}
