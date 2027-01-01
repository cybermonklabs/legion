import { once } from "node:events";
import { mergeRatePairs, recordedRun } from "../server/compare/merge-rate-pairs";

const [manifest] = process.argv.slice(2);
if (!manifest) {
  throw new Error("Usage: bun scripts/prepare-merge-rate-calibration.ts <manifest.tsv>");
}

function sha256(contents: ArrayBuffer): string {
  return new Bun.CryptoHasher("sha256").update(contents).digest("hex");
}

// Each manifest row names an experiment's hourly table (`recordedRun`) by path, size and sha256.
// The output keeps no recorded clock hour: the run of the k-th row (from 0) moves to a made-up
// epoch, 00:00Z on the first of month k + 1 of 2000, with its hours' lengths and order unchanged,
// and a pair with no score gets one generic reason (the comparison's reasons name the clock period
// of the window that lacks a value).
const noScore =
  "The comparison gives this pair no merge-rate score: a spread of 0, or a window without agent work.";

const [header, ...rows] = (await Bun.file(manifest).text()).trimEnd().split("\n");
if (header !== "experiment\tpath\tbytes\tsha256") throw new Error("Unexpected manifest fields.");
if (rows.length === 0) throw new Error("The manifest names no experiment.");
for (const [index, row] of rows.entries()) {
  const [experiment, path, bytes, digest] = row.split("\t");
  if (!(experiment && path && bytes && digest)) throw new Error("Incomplete manifest row.");
  const contents = await Bun.file(path).arrayBuffer();
  if (contents.byteLength !== Number(bytes) || sha256(contents) !== digest)
    throw new Error(`The hourly table of ${experiment} has changed.`);
  const run = recordedRun(experiment, new TextDecoder().decode(contents));
  for (const pair of mergeRatePairs({ ...run, first: Date.UTC(2000, index, 1) })) {
    const line = JSON.stringify({
      ...pair,
      unchanged_reason: pair.unchanged_reason === null ? null : noScore,
      doubled_reason: pair.doubled_reason === null ? null : noScore,
    });
    if (!process.stdout.write(`${line}\n`)) await once(process.stdout, "drain");
  }
}
