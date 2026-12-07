import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { ProseMirrorNode } from "@legion/proof-editor/display";

import { loadedEngine, warmMarkdownRenderer } from "./markdown-engine";

/** One row of the judge's table of fenced code blocks: a spec document, the text of each of its
 *  headings of level 1 and 2, in order, and the Summary and Requirements sections the judge's
 *  `specSection` gives for it, each from its heading to the next heading of level 1 or 2, `""`
 *  where the document holds none. */
interface FenceRow {
  readonly name: string;
  readonly markdown: string;
  readonly headings: readonly string[];
  readonly want: { readonly Summary: string; readonly Requirements: string };
}

/** The one table, read from where the judge's tests read it (`TestSpecSectionMatchesTheFenceTable`
 *  and `TestTheFenceTableAgreesWithGoldmark` in `packages/envoy/internal/cipher/judge/spec_test.go`),
 *  so the section the judge shows its model and the one this engine draws cannot drift apart. */
const FENCE_ROWS: readonly FenceRow[] = JSON.parse(
  readFileSync(
    fileURLToPath(
      new URL("../../../../../envoy/internal/cipher/judge/testdata/fences.json", import.meta.url)
    ),
    "utf8"
  )
);

/** A block of a parsed document as JSON, without the `blockId` the parse draws at random for it
 *  and for each block inside it, so two parses of the same text read alike. */
function blockReading(block: ProseMirrorNode): unknown {
  return JSON.parse(
    JSON.stringify(block.toJSON(), (key, value) => (key === "blockId" ? undefined : value))
  );
}

/** The blocks of `doc`'s section that `heading` names (`blockReading`): the first heading of
 *  level 2 whose words are `heading`, without case, and every block after it up to the next
 *  heading of level 1 or 2; none where `doc` holds no such heading. */
function sectionBlocks(doc: ProseMirrorNode, heading: string): unknown[] {
  const blocks: unknown[] = [];
  for (let index = 0; index < doc.childCount; index++) {
    const block = doc.child(index);
    const level = block.type.name === "heading" ? Number(block.attrs.level) : 0;
    if (blocks.length > 0 && (level === 1 || level === 2)) {
      break;
    }
    if (
      blocks.length > 0 ||
      (level === 2 && block.textContent.trim().toLowerCase() === heading.toLowerCase())
    ) {
      blocks.push(blockReading(block));
    }
  }
  return blocks;
}

/** What a row's section reads as where the engine refused the text it is read from. */
const REFUSED = "the markdown engine refused the text";

/** A section of a row that the engine reads otherwise than the table: the blocks it reads in the
 *  row's document (`got`) and in the text the table cut for that section (`want`). */
interface Difference {
  readonly name: string;
  readonly section: "Summary" | "Requirements";
  readonly got: unknown;
  readonly want: unknown;
}

// Each row's Summary and Requirements, as the dashboard's engine reads the row's document, are
// the blocks the engine reads the text the judge's specSection cut for that section as, and no
// blocks where it cut none: so a fenced code block ends, for the judge, where it ends on the page
// that shows the spec.
test("the judge fence table matches the markdown engine", async () => {
  await warmMarkdownRenderer();
  const engine = loadedEngine();
  if (engine === undefined) {
    throw new Error("the markdown engine did not load");
  }
  expect(FENCE_ROWS.length).toBeGreaterThan(0);
  const differing = FENCE_ROWS.flatMap((row) => {
    const doc = engine.parse(row.markdown);
    return (["Summary", "Requirements"] as const).flatMap((section): Difference[] => {
      const text = row.want[section];
      const got = doc === undefined ? REFUSED : sectionBlocks(doc, section);
      const want = text === "" ? [] : (engine.parse(text)?.children.map(blockReading) ?? REFUSED);
      return got !== REFUSED && Bun.deepEquals(got, want)
        ? []
        : [{ got, name: row.name, section, want }];
    });
  });
  expect(differing).toEqual([]);
});
