/** The inputs of `html-first-line.e2e.ts`, the bytes each writer stores for them with the
 *  first-line guard, and the titles of the rows that `scripts/e2e/dispatch-html-first-line.sh`
 *  runs. Playwright's Node process loads this module, and so does Bun in that driver: the
 *  headless engine is reached through `engine-reading.ts` in a Bun process of its own. */
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { GridInput, TreeReading } from "./engine-reading";

/** Where a writing is saved: a document's room, whose stored text Go renders, or a priority's
 *  description, which stores the live editor's `getMarkdown()`. */
export type Surface = (typeof SURFACES)[number];
export const SURFACES = ["document", "priority description"] as const;

/** The corpus file each row seeds, the input document of the Enter rows. */
export const SEED = "inline-html-split-in-a-list-item";

/** An authored tree, under its original key, and the bytes each writer writes for it with the
 *  guard: the live editor's (`browser`), which a description stores, and Go's (`go`), which a
 *  document stores. Each is the writer's bytes before the guard with `[]()` right before the
 *  first-line `html` node, as Go's `Render` and the live editor's `getMarkdown()` write them at
 *  the guard's commit; the browser rows hold the live editor and the server to them. */
export interface GuardedFixture {
  key: string;
  tree: DocumentJSON;
  browser: string;
  go: string;
}

/** The original inventory, committed verbatim beside the unit goldens: `htmlprov-input.json` at
 *  commit 94e430b2550bd3477ad8bb80326ce2614e56555d, held to its SHA-256 as the unit grid's own
 *  builders hold it. Each authored `tree` is read from it under its original `key`, never
 *  reconstructed from the Markdown those rows misread. */
const ORIGINALS = new URL(
  "../../envoy/internal/dispatch/pmdoc/testdata/html-first-line-original-inputs.json",
  import.meta.url
);
const ORIGINALS_SHA256 = "3c7ba1c0113b5fc5fb2b9dcfff0e80bfbed5e87eab17c8d1a5cb8a07576e157a";

function originalTrees(): ReadonlyMap<string, DocumentJSON> {
  const raw = readFileSync(ORIGINALS);
  const digest = createHash("sha256").update(raw).digest("hex");
  if (digest !== ORIGINALS_SHA256) {
    throw new Error(`${fileURLToPath(ORIGINALS)} has SHA-256 ${digest}, not ${ORIGINALS_SHA256}`);
  }
  const rows: { key: string; tree: DocumentJSON }[] = JSON.parse(raw.toString("utf8"));
  return new Map(rows.map(({ key, tree }) => [key, tree]));
}

/** The rows of the original inventory whose first line opens with a value the guard keeps, rows 1
 *  and 4 to 13: the five closing-tag `</pre>` trees (rows 1, 6, 7, 10 and 11) and the three
 *  `<pre>` and three `<script>` trees, each with the bytes its writers write for it. */
const GUARDED_WRITINGS: readonly Omit<GuardedFixture, "tree">[] = [
  {
    key: '[{"file":"p1.json","id":"bullet/sublist-sibling|k1-close-pre|alone"}]',
    browser: "* []()</pre>\n  * Bravo\n* Charlie\n",
    go: "- []()</pre>\n  - Bravo\n- Charlie\n",
  },
  {
    key: '[{"file":"p1.json","id":"bullet/sibling|k1-pre|alone"}]',
    browser: "* []()<pre>\n* Charlie\n",
    go: "- []()<pre>\n- Charlie\n",
  },
  {
    key: '[{"file":"p1.json","id":"bullet/sibling|k1-script|alone"}]',
    browser: "* []()<script>\n* Charlie\n",
    go: "- []()<script>\n- Charlie\n",
  },
  {
    key: '[{"file":"p1.json","id":"bullet/later-item-sublist|k1-close-pre|alone"}]',
    browser: "* Alpha\n* []()</pre>\n  * Bravo\n",
    go: "- Alpha\n- []()</pre>\n  - Bravo\n",
  },
  {
    key: '[{"file":"p1.json","id":"ordered/sublist-sibling|k1-close-pre|alone"}]',
    browser: "1. []()</pre>\n   1. Bravo\n2. Charlie\n",
    go: "1. []()</pre>\n   1. Bravo\n2. Charlie\n",
  },
  {
    key: '[{"file":"p1.json","id":"ordered/sibling|k1-pre|alone"}]',
    browser: "1. []()<pre>\n2. Charlie\n",
    go: "1. []()<pre>\n2. Charlie\n",
  },
  {
    key: '[{"file":"p1.json","id":"ordered/sibling|k1-script|alone"}]',
    browser: "1. []()<script>\n2. Charlie\n",
    go: "1. []()<script>\n2. Charlie\n",
  },
  {
    key: '[{"file":"p1.json","id":"quote/bullet-sublist|k1-close-pre|alone"}]',
    browser: "> * []()</pre>\n>   * Bravo\n> * Charlie\n",
    go: "> - []()</pre>\n>   - Bravo\n> - Charlie\n",
  },
  {
    key: '[{"file":"p1.json","id":"ordered/nested-sublist|k1-close-pre|alone"}]',
    browser: "1. Alpha\n   1. []()</pre>\n      1. Bravo\n",
    go: "1. Alpha\n   1. []()</pre>\n      1. Bravo\n",
  },
  {
    key: '[{"file":"p1.json","id":"footnote/para|k1-pre|alone"}]',
    browser: "Text[^z].\n\n[^z]: []()<pre>\n",
    go: "Text[^z].\n\n[^z]: []()<pre>\n",
  },
  {
    key: '[{"file":"p1.json","id":"footnote/para|k1-script|alone"}]',
    browser: "Text[^z].\n\n[^z]: []()<script>\n",
    go: "Text[^z].\n\n[^z]: []()<script>\n",
  },
];

// The inventory is read when a row first needs a tree, not on import: listing the rows names them
// by key alone, and the Bazel harness lists every spec in a sandbox without pmdoc's testdata.
let inventory: ReadonlyMap<string, DocumentJSON> | undefined;
function originalTree(key: string): DocumentJSON {
  inventory ??= originalTrees();
  const tree = inventory.get(key);
  if (tree === undefined) throw new Error(`the original inventory holds no row ${key}`);
  return tree;
}

export const GUARDED: readonly GuardedFixture[] = GUARDED_WRITINGS.map((writing) => ({
  ...writing,
  get tree() {
    return originalTree(writing.key);
  },
}));

/** Case 32304: the tree the live editor holds after Enter right after `Ctrl` in `SEED` (line 1,
 *  column 17), whose new item opens with the node `</kbd>` and holds the sublist `Bravo`. */
export const ENTER: GuardedFixture = {
  key: "case-32304-enter",
  tree: JSON.parse(
    '{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Alpha "},{"type":"html","attrs":{"value":"<kbd>"}},{"type":"text","text":"Ctrl"}]}]},{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"html","attrs":{"value":"</kbd>"}}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Bravo"}]}]}]}]},{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Charlie"}]}]}]}]}'
  ),
  browser: "* Alpha <kbd>Ctrl\n* []()</kbd>\n  * Bravo\n* Charlie\n",
  go: "- Alpha <kbd>Ctrl\n- []()</kbd>\n  - Bravo\n- Charlie\n",
};

export const enterTitle = (surface: Surface) =>
  `a ${surface} keeps Bravo under the </kbd> item through Enter, the stored text and a reload`;

/** A tree row's title names the row by its original fixture id. */
export function treeTitle(surface: Surface, key: string): string {
  const [{ id }]: { id: string }[] = JSON.parse(key);
  return `a ${surface} keeps the authored tree ${id} through the stored text and a reload`;
}

/** Every row the driver runs, by title: Playwright's list must select exactly these. */
export const PRODUCTION_TITLES = SURFACES.flatMap((surface) => [
  enterTitle(surface),
  ...GUARDED.map(({ key }) => treeTitle(surface, key)),
]);

function engine<T>(mode: string, input: unknown, timeout = 30_000): T {
  return JSON.parse(
    execFileSync("bun", [fileURLToPath(new URL("./engine-reading.ts", import.meta.url)), mode], {
      encoding: "utf8",
      input: JSON.stringify(input),
      maxBuffer: 64 * 1024 * 1024,
      timeout,
    })
  );
}

/** The headless engine's parse of stored Markdown with its shape, or the parse's refusal. */
export const readMarkdown = (markdown: string) => engine<TreeReading>("html-read", markdown);

/** The document a room's `doc_updates` rows hold, given as hex in version order, with its
 *  shape. */
export const decodeStoredUpdates = (updates: readonly string[]) =>
  engine<TreeReading>("stored-updates", updates);

/** Every input of the unit grid, built by its own builders, with the browser golden's live bytes
 *  for it. The command refuses a browser golden that lacks a writing of any input. */
export const gridInputs = () => engine<GridInput[]>("html-first-line-grid", null, 120_000);
