/**
 * `remarkTaskCheckOutsideItem` (src/task-check-outside-item.ts) reads a task box that opens no
 * list item's first block as the text it is, and changes nothing else GFM reads.
 *
 * The inputs are corpus files, read from the fixture table that holds their bytes
 * (`testdata/fixtures.json`), each distinct text once. Each is parsed by remark-gfm with the
 * extension after it, and the tree, its positions included, is held to a parse that does not
 * come from the extension:
 *
 * - A box that opens the paragraph right after an empty list item (the corpus's
 *   `task-after-empty-*` files that Go's reader reads as text, and `task-emptied-browser`) reads
 *   as CommonMark reads it, which has no task box: the paragraph's text opens with the box, from
 *   the box's own place in the source, and no node is a task. That place is read off the source.
 * - The controls of that family (a blank line between, the box alone on its line, an escaped box,
 *   a link, after an item that holds words, after a paragraph) read as remark-gfm alone reads them.
 * - A box that opens an item's first block reads as remark-gfm alone reads it, a task with its
 *   state, and so does every other `task-*` file.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { remarkTaskCheckOutsideItem } from "../src/task-check-outside-item.js";

/** One corpus file, as the fixture table holds it. */
interface Fixture {
  readonly name: string;
  readonly markdown: string;
}

const fixtures: Fixture[] = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
    "utf8"
  )
);

/** The parse under test: remark-gfm, then the extension. */
const corrected = unified().use(remarkParse).use(remarkGfm).use(remarkTaskCheckOutsideItem);

/** remark-gfm alone, as every parse read before the extension. */
const gfm = unified().use(remarkParse).use(remarkGfm);

/** CommonMark, which has no task box, so a box is the text it is. */
const commonMark = unified().use(remarkParse);

/** The corpus files whose box opens the paragraph right after an empty list item. */
const AFTER_EMPTY_ITEM = [
  "task-after-empty-browser-code",
  "task-after-empty-browser-heading",
  "task-after-empty-browser-table",
  "task-after-empty-in-quote",
  "task-after-empty-ordered",
  "task-after-empty-second-item",
  "task-after-empty-tab",
  "task-after-empty-unchecked",
  "task-after-empty-upper",
  "task-after-empty-words",
  "task-emptied-browser",
];

/** The controls of that family. */
const CONTROLS = [
  "task-after-empty-blank-line",
  "task-after-empty-box-only",
  "task-after-empty-escaped",
  "task-after-empty-full-item",
  "task-after-empty-link",
  "task-after-empty-paragraph",
];

/** Each distinct text of the files `names`, with the names of the files that hold it. */
function texts(names: readonly string[]): Map<string, string[]> {
  const byText = new Map<string, string[]>();
  for (const name of names) {
    const fixture = fixtures.find((each) => each.name === name);
    if (fixture === undefined) throw new Error(`fixtures.json holds no fixture named ${name}`);
    const holders = byText.get(fixture.markdown) ?? [];
    holders.push(name);
    byText.set(fixture.markdown, holders);
  }
  return byText;
}

/** The part of an mdast node the rows read. */
interface MdastNode {
  type: string;
  value?: string;
  checked?: boolean | null;
  position?: { start: { line: number; column: number; offset?: number } };
  children?: MdastNode[];
}

/** Every node of `tree`, in document order. */
function nodesOf(tree: MdastNode): MdastNode[] {
  return [tree, ...(tree.children ?? []).flatMap(nodesOf)];
}

/** The line, column and offset of `offset` in `source`, counted as micromark counts them. */
function pointAt(source: string, offset: number) {
  const before = source.slice(0, offset);
  const lineStart = before.lastIndexOf("\n") + 1;
  return { column: offset - lineStart + 1, line: before.split("\n").length, offset };
}

for (const [markdown, names] of texts(AFTER_EMPTY_ITEM)) {
  test(`${names.join(" and ")}: the box after the empty list item reads as its text, from its place`, () => {
    const tree = corrected.parse(markdown) as MdastNode;
    expect(tree).toEqual(commonMark.parse(markdown) as MdastNode);
    const box = markdown.search(/\[[ xX]\]/);
    const opening = nodesOf(tree).find(
      (node) => node.type === "text" && node.position?.start.offset === box
    );
    expect(opening?.value?.slice(0, 3)).toBe(markdown.slice(box, box + 3));
    expect(opening?.position?.start).toEqual(pointAt(markdown, box));
    expect(nodesOf(tree).filter((node) => typeof node.checked === "boolean")).toEqual([]);
  });
}

for (const [markdown, names] of texts(CONTROLS)) {
  test(`${names.join(" and ")}: the control reads as remark-gfm alone reads it`, () => {
    expect(corrected.parse(markdown)).toEqual(gfm.parse(markdown));
  });
}

/** The corpus files whose items open with a box that makes a task. */
const TASKS = fixtures
  .map(({ name }) => name)
  .filter(
    (name) =>
      /^task-form-(checked|unchecked|upper)-/.test(name) ||
      /^task-form-(nested-task|blank)-/.test(name) ||
      name === "task-form-in-quote" ||
      name === "task-form-second-item" ||
      name === "task-markers"
  );

for (const [markdown, names] of texts(TASKS)) {
  test(`${names.join(" and ")}: a box opening its item's first block is GFM's task`, () => {
    const tree = corrected.parse(markdown) as MdastNode;
    expect(tree).toEqual(gfm.parse(markdown) as MdastNode);
    expect(nodesOf(tree).some((node) => typeof node.checked === "boolean")).toBe(true);
  });
}

const OTHERS = fixtures
  .map(({ name }) => name)
  .filter(
    (name) =>
      name.startsWith("task-") &&
      !AFTER_EMPTY_ITEM.includes(name) &&
      !CONTROLS.includes(name) &&
      !TASKS.includes(name)
  );

for (const [markdown, names] of texts(OTHERS)) {
  test(`${names.join(" and ")}: reads as remark-gfm alone reads it`, () => {
    expect(corrected.parse(markdown)).toEqual(gfm.parse(markdown));
  });
}
