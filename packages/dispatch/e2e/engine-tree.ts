// Run with bun, not by Playwright: Node can't load the proof editor's TypeScript dependencies
// from node_modules. Reads markdown on stdin and prints the headless engine's tree of it
// (`EngineTree`), in the terms a browser row reads the Proof editor's DOM in, so a row compares
// what the engine reads of stored markdown with what the editor showed.
import { readFileSync } from "node:fs";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { createHeadlessProof } from "@legion/proof-editor/headless";

import type { Item } from "./list-items";

/** The headless engine's tree of a markdown, as a browser row reads the editor's DOM. */
export interface EngineTree {
  /** The type of each top-level block, in order. */
  readonly blocks: readonly string[];
  /** Every list item in document order, as `listItems` (list-items.ts) reads an `<li>`: the text
   *  of its first paragraph, that of the item its list stands in (null at the top), and its number
   *  in an ordered list. */
  readonly items: readonly Item[];
  /** The text of each paragraph, in document order, as the `<p>` the schema draws holds it. */
  readonly paragraphs: readonly string[];
  /** The lines of each paragraph whose words go on past a hard break, in document order: the
   *  text before each break and after the last, whitespace kept. A final run of breaks parts off
   *  no line: Markdown has no form for a break at a paragraph's end, so a reload holds none.
   *  Absent where no paragraph holds a break that words follow. */
  readonly lines?: readonly (readonly string[])[];
  /** How many list items stand in a quote: the `blockquote li` of the editor's DOM. */
  readonly quoted: number;
  /** How many rules the tree holds: the `hr` of the editor's DOM. */
  readonly rules: number;
  /** How many code blocks the tree holds: the `pre` of the editor's DOM. */
  readonly code: number;
}

/** The text of `node`'s text nodes: the `textContent` of what the schema draws for a paragraph,
 *  where a hard break draws a `<br>`, which holds none. */
function rawTextOf(node: DocumentJSON): string {
  return node.text ?? (node.content ?? []).map(rawTextOf).join("");
}

/** A paragraph's text with no whitespace at its end, which Markdown takes off a paragraph's end,
 *  so a line feed typed at the end of a text is no part of it. */
function textOf(paragraph: DocumentJSON): string {
  return rawTextOf(paragraph).trimEnd();
}

/** The text of `item`'s first paragraph, as `listItems` reads `:scope > p`. */
function wordsOf(item: DocumentJSON): string {
  const paragraph = item.content?.find((child) => child.type === "paragraph");
  return paragraph === undefined ? "" : textOf(paragraph);
}

/** The lines `paragraph`'s hard breaks part, as the editor draws them: a hard break draws a
 *  `<br>`, but an inline one, which draws a space. Each line's text is its text nodes', and the
 *  empty lines a final run of breaks parts off are left out, so a paragraph with no break that
 *  words follow is one line. */
function linesOf(paragraph: DocumentJSON): string[] {
  const lines = [""];
  const visit = (node: DocumentJSON): void => {
    if (node.type === "hardbreak" && node.attrs?.isInline !== true) {
      lines.push("");
      return;
    }
    lines[lines.length - 1] += node.type === "hardbreak" ? " " : (node.text ?? "");
    for (const child of node.content ?? []) visit(child);
  };
  for (const child of paragraph.content ?? []) visit(child);
  while (lines.length > 1 && lines.at(-1) === "") lines.pop();
  return lines;
}

const blockSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);
const engine = await createHeadlessProof({ blockSchema });
const doc: DocumentJSON = engine.parseMarkdown(readFileSync(0, "utf8")).toJSON();

const items: Item[] = [];
const paragraphs: string[] = [];
const lines: string[][] = [];
let quoted = 0;
let rules = 0;
let code = 0;
/** Walks `node` in document order, under the list item `owner` (null at the top), in a quote or
 *  not. */
function walk(node: DocumentJSON, owner: DocumentJSON | null, inQuote: boolean): void {
  if (node.type === "paragraph") {
    paragraphs.push(textOf(node));
    const parted = linesOf(node);
    if (parted.length > 1) lines.push(parted);
  }
  if (node.type === "hr") rules++;
  if (node.type === "code_block") code++;
  const children = node.content ?? [];
  if (node.type === "bullet_list" || node.type === "ordered_list") {
    const start = node.type === "ordered_list" ? Number(node.attrs?.order ?? 1) : undefined;
    children.forEach((item, index) => {
      const row: Item = [wordsOf(item), owner === null ? null : wordsOf(owner)];
      if (start !== undefined) row.push(start + index);
      items.push(row);
      if (inQuote) quoted++;
      for (const child of item.content ?? []) walk(child, item, inQuote);
    });
    return;
  }
  for (const child of children) walk(child, owner, inQuote || node.type === "blockquote");
}
walk(doc, null, false);

const tree: EngineTree = {
  blocks: (doc.content ?? []).map((block) => block.type),
  code,
  items,
  ...(lines.length > 0 ? { lines } : {}),
  paragraphs,
  quoted,
  rules,
};
process.stdout.write(JSON.stringify(tree));
