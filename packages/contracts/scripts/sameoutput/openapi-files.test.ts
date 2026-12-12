import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  ALLOWED,
  assertAssembledEquals,
  CORPUS_PATH,
  hasCrossSurrogateKeyDisagreement,
  RECORDED_DOCUMENTS,
  ROW_NAMES,
  type SharedCorpus,
  splitWithOldGoSplit,
} from "../comparisondata/openapi-files";

/**
 * R44 row N-7112-4: the retained old openAPISource and assembleOpenAPI against the actual
 * whole-document writer. The sole allowed difference is Go entry order under
 * #b-unicode-document-order and #b-same-output, only for paths and components.<section> maps
 * whose UTF-16 and UTF-8/code-point key orders disagree. All other bytes must match exactly.
 * The Go comparison holds the shared file equal to the fixed boundary cases and the 1,000
 * seed-6472 documents, with their old Split files.
 */
describe("the old OpenAPI assembly of row N-7112-4", () => {
  test("each allowed difference names the requirement of its row and the inputs it changes", () => {
    for (const difference of ALLOWED) {
      expect(difference.names.length, difference.inputs).toBeGreaterThan(0);
      for (const name of difference.names) {
        expect(name, difference.inputs).toMatch(/^(R\d+|F-[a-z]+-\d+)\b/);
        expect(ROW_NAMES, difference.inputs).toContain(name.split(" ")[0]);
      }
      expect(difference.inputs.trim()).not.toBe("");
    }
  });

  test("matches the whole-document writer byte for byte on both recorded route-table documents", async () => {
    for (const entry of RECORDED_DOCUMENTS) {
      const raw = readFileSync(entry.path);
      const result = await assertAssembledEquals(
        entry.name,
        splitWithOldGoSplit(raw),
        raw.toString("utf8")
      );
      expect(result.allowedDifferenceUsed, entry.name).toBe(false);
    }
  }, 120_000);

  test("matches the fixed cases and all 1,000 seed-6472 documents byte for byte except the approved R44 Go entry order", async () => {
    const corpus = JSON.parse(readFileSync(CORPUS_PATH, "utf8")) as SharedCorpus;
    expect(corpus.seed).toBe(6472);
    const failures: string[] = [];
    const counterexamples = [
      "generated 4 (seed 6472): paths U+E000 beside U+10000",
      "generated 5 (seed 6472): components.schemas U+E000 beside U+10000",
    ];
    const exercised = new Set<string>();
    let sawNonConflicting = false;
    for (const entry of corpus.documents) {
      try {
        const result = await assertAssembledEquals(entry.name, entry.files, entry.document);
        const disagreement = hasCrossSurrogateKeyDisagreement(entry.files);
        expect(result.allowedDifferenceUsed, entry.name).toBe(disagreement);
        if (counterexamples.includes(entry.name)) {
          // True requires raw openAPISource !== want before the helper's bounded reorder.
          expect(
            result.allowedDifferenceUsed,
            `${entry.name}: unchanged openAPISource must genuinely differ`
          ).toBe(true);
          exercised.add(entry.name);
        }
        if (!disagreement) {
          expect(result.allowedDifferenceUsed, entry.name).toBe(false);
          sawNonConflicting = true;
        }
      } catch (error) {
        failures.push(`${entry.name}: ${error instanceof Error ? error.message : String(error)}`);
      }
    }
    expect(failures).toEqual([]);
    expect(exercised).toEqual(new Set(counterexamples));
    expect(sawNonConflicting).toBe(true);
  }, 120_000);
});
