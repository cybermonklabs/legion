import { beforeAll, describe, expect, test } from "bun:test";

import {
  type BaselineFile,
  readBaselineFile,
  validateBaselineFile,
} from "../../scripts/data-census/against";
import {
  CENSUS_KINDS,
  type CensusHit,
  type CensusResult,
  runCensus,
} from "../../scripts/data-census/kinds";
import { buildCensusTree } from "../../scripts/data-census/program";

function formatHits(hits: readonly CensusHit[]): string {
  if (hits.length === 0) return "  (no hits)";
  return hits.map((h) => `  ${h.file}:${h.line} ${h.symbol}`).join("\n");
}

describe("data census baseline", () => {
  let wire: CensusResult;
  let reads: CensusResult;
  let baseline: BaselineFile;

  beforeAll(() => {
    // The program stays local, so it can be collected once both groups have their results.
    const tree = buildCensusTree();
    wire = runCensus(tree, "wire");
    reads = runCensus(tree, "reads");
    baseline = readBaselineFile();
  });

  test("the census reads production files with no unresolved imports", () => {
    expect(wire.productionFilesCount).toBeGreaterThan(0);
    expect(wire.unknownReasons).toEqual([]);
  });

  test("the baseline file matches the census kinds and states that values only go down", () => {
    expect(validateBaselineFile(baseline)).toEqual([]);
  });

  for (const kind of CENSUS_KINDS) {
    test(`${kind.group}/${kind.id} count equals its baseline`, () => {
      const result = kind.group === "wire" ? wire : reads;
      const count = result.counts[kind.id] ?? 0;
      const expected = baseline[kind.group][kind.id];
      const kindHits = result.hits[kind.id] ?? [];

      if (count !== expected) {
        const direction =
          expected === undefined
            ? "is missing from baseline"
            : count > expected
              ? "exceeded baseline"
              : "dropped below baseline (lower its value in web/src/api/data-census-baseline.json in the same pull request)";
        throw new Error(
          `data census mismatch for kind "${kind.id}" (${kind.group}): ` +
            `count=${count}, baseline=${expected} (${direction})\n` +
            `hits (${kindHits.length}):\n${formatHits(kindHits)}`
        );
      }
      expect(count).toBe(expected);
    });
  }
});
