/**
 * The reading walk's math text, from the corpus file `pmdoc/testdata/corpus/math-reading-walk.md`
 * (`pmdoc-fixtures.ts` says why a test takes a markdown shape from the corpus): an inline formula
 * in its first paragraph, then two display formulas (the second holding an `equation`
 * environment) and a fenced `math` block. The generator reads the file twice. `fixtures.json`
 * holds the engine of a build that creates no math, where the formulas stay text and the fence
 * is a `math` code block: what an ordinary Dispatch stores. The `math-` files are read again into
 * `math-fixtures.json` by the engine of a build that creates math, where each formula is a math
 * node holding its source as its text: what a Dispatch that creates math stores.
 */

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture, type PmdocFixture } from "./pmdoc-fixtures";

const NAME = "math-reading-walk";

/** A node of a walk's tree below its blocks: a text run, or an inline node holding runs. */
export type ReadingMathInline = {
  readonly type: string;
  readonly attrs?: Readonly<Record<string, unknown>>;
  readonly content?: readonly ReadingMathInline[];
  readonly marks?: DocumentJSON["marks"];
  readonly text?: string;
};

/** A top-level block of a walk's tree. Every block of the walk's text holds a run. */
export type ReadingMathBlock = {
  readonly type: string;
  readonly attrs?: Readonly<Record<string, unknown>>;
  readonly content: readonly ReadingMathInline[];
};

/** A walk's tree, typed to its blocks so a test can take one apart without a cast. */
export type ReadingMathTree = {
  readonly type: string;
  readonly content: readonly ReadingMathBlock[];
};

function frozen<T>(value: T): T {
  if (typeof value === "object" && value !== null) {
    for (const child of Object.values(value)) frozen(child);
    Object.freeze(value);
  }
  return value;
}

/** `json` as a walk's tree, copied and frozen so no test changes what another reads. */
function readingTree(json: DocumentJSON, table: string): ReadingMathTree {
  const blocks = json.content ?? [];
  if (blocks.length === 0 || !blocks.every((block) => Array.isArray(block.content))) {
    throw new Error(`${NAME} in ${table} is not a document of blocks that each hold a run`);
  }
  return frozen(structuredClone(json) as ReadingMathTree);
}

const STAGED_TABLE = fileURLToPath(
  new URL("../../../../envoy/internal/dispatch/pmdoc/testdata/math-fixtures.json", import.meta.url)
);

const stagedEntry = (
  JSON.parse(readFileSync(STAGED_TABLE, "utf8")) as Pick<PmdocFixture, "name" | "pm_json">[]
).find((entry) => entry.name === NAME);
if (stagedEntry === undefined) {
  throw new Error(
    `no fixture named "${NAME}" in ${STAGED_TABLE}: regenerate the tables with \`bun run gen\` ` +
      "in packages/envoy/internal/dispatch/pmdoc/gen"
  );
}

const ordinary = fixture(NAME);

/** The text as written, without the final newline the corpus file ends with, as a field stores
 *  what its writer typed. */
export const READING_MATH_TEXT = ordinary.markdown.replace(/\n$/u, "");

/** The text a one-line field holds: the text's first block, its paragraph of prose and the inline
 *  formula. */
export const READING_MATH_LINE = READING_MATH_TEXT.split("\n\n")[0] ?? "";

/** What a Dispatch that creates math stores of the text. */
export const READING_MATH_TREE = readingTree(stagedEntry.pm_json, STAGED_TABLE);

/** What an ordinary Dispatch stores of the same text. */
export const READING_MATH_TEXT_TREE = readingTree(ordinary.pm_json, "fixtures.json");

/** The one-line field's tree on a Dispatch that creates math. */
export const READING_MATH_LINE_TREE: ReadingMathTree = frozen({
  content: READING_MATH_TREE.content.slice(0, 1),
  type: READING_MATH_TREE.type,
});

/** The one-line field's tree on an ordinary Dispatch. */
export const READING_MATH_LINE_TEXT_TREE: ReadingMathTree = frozen({
  content: READING_MATH_TEXT_TREE.content.slice(0, 1),
  type: READING_MATH_TEXT_TREE.type,
});

function mathSources(tree: ReadingMathTree, type: string): string[] {
  const sources: string[] = [];
  const walk = (node: ReadingMathInline | ReadingMathBlock): void => {
    if (node.type === type) {
      sources.push((node.content ?? []).map((run) => run.text ?? "").join(""));
      return;
    }
    for (const child of node.content ?? []) walk(child);
  };
  for (const block of tree.content) walk(block);
  return sources;
}

const inline = mathSources(READING_MATH_TREE, "math_inline");
const display = mathSources(READING_MATH_TREE, "math_block");
const [inlineFormula] = inline;
const [displayFormula, equationFormula, mathFence] = display;
if (
  inline.length !== 1 ||
  display.length !== 3 ||
  inlineFormula === undefined ||
  displayFormula === undefined ||
  equationFormula === undefined ||
  mathFence === undefined
) {
  throw new Error(
    `${NAME} in ${STAGED_TABLE} holds the inline formulas ${JSON.stringify(inline)} and the ` +
      `display formulas ${JSON.stringify(display)}; the walk writes one inline formula, then a ` +
      "display formula, an equation environment and a fenced math block"
  );
}

/** Each form's sources in document order, read from the math nodes of the tree that creates math.
 *  The display form holds both the fraction and the display-only `equation` environment. */
export const READING_MATH_SOURCES = Object.freeze({
  "display-formula": Object.freeze([displayFormula, equationFormula]),
  "inline-formula": Object.freeze([inlineFormula]),
  "math-fence": Object.freeze([mathFence]),
});

export const READING_MATH_LINE_WORDS = READING_MATH_LINE.replace(
  `$${inlineFormula}$`,
  inlineFormula
);
export const READING_MATH_LINE_TEXT_WORDS = READING_MATH_LINE;
export const READING_MATH_WORDS = [
  READING_MATH_LINE_WORDS,
  ...READING_MATH_SOURCES["display-formula"],
  ...READING_MATH_SOURCES["math-fence"],
].join(" ");
export const READING_MATH_TEXT_WORDS = [
  READING_MATH_LINE_TEXT_WORDS,
  ...READING_MATH_SOURCES["display-formula"].map((source) => `$$ ${source} $$`),
  ...READING_MATH_SOURCES["math-fence"],
].join(" ");
export const READING_MATH_CLOSED_QUOTE = READING_MATH_LINE.replace(
  `$${inlineFormula}$`,
  ` ${inlineFormula} `
);
export const READING_MATH_WRITTEN_WORDS = READING_MATH_TEXT.replace(/\s+/gu, " ").trim();
