import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { readAskBlocks } from "./dispatch-block-reader";
import { askOpenerBlockId } from "./dispatch-block-ref";

/**
 * One row of `packages/envoy/internal/dispatch/pmdoc/testdata/question-blocks-math.json`, which
 * Go's pmdoc writes from its question-block test (questionBlocksMathCases) and holds both
 * pmdoc.QuestionBlocks and the parser's read in the row's grammar to: a document, whether it is
 * read in the math grammar, and the ids of the ask blocks the parser opens in it.
 */
interface QuestionBlocksMathCase {
  readonly name: string;
  readonly markdown: string;
  readonly math: boolean;
  readonly ids: readonly string[];
}

const MATH_CASES: readonly QuestionBlocksMathCase[] = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/question-blocks-math.json",
      import.meta.url
    ),
    "utf8"
  )
);

/** A typed block's opening line as readAskBlocks takes it: the colons of its fence and its name. */
const typedOpener = (text: string) => {
  const [, colons, name] = /^(:{3,})([A-Za-z0-9_-]+)\{/.exec(text) ?? [];
  return colons === undefined || name === undefined ? undefined : { colons: colons.length, name };
};

test("the shared cases of a dollar fence are not empty", () => {
  expect(MATH_CASES.length).toBeGreaterThan(0);
});

// readAskBlocks reads a display formula's dollar fence as Go's QuestionBlocks and the parser do:
// in the math grammar a formula's lines open no block and hide none after it, and in the base
// grammar a `$$` line is text. It reads the same blocks whether or not it collects their lines.
test.each([...MATH_CASES])("readAskBlocks: $name", ({ markdown, math, ids }) => {
  const lines = markdown.split("\n");
  for (const bodies of [false, true]) {
    const blocks = readAskBlocks(lines, { frontMatter: true, bodies, math, typedOpener });
    expect(blocks.flatMap(({ opener }) => askOpenerBlockId(opener) ?? [])).toEqual([...ids]);
  }
});
