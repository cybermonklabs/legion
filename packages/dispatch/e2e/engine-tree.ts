// Run with bun, not by Playwright: Node can't load the proof editor's TypeScript dependencies
// from node_modules. Reads markdown on stdin and prints the headless engine's tree of it
// (`EngineTree`), in the terms a browser row reads the Proof editor's DOM in, so a row compares
// what the engine reads of stored markdown with what the editor showed. With the argument `write`
// it reads a document's JSON on stdin instead, as `ProseMirrorNode.toJSON()` writes it, and prints
// the markdown the engine writes of that document, so a row compares what the live editor's
// `getMarkdown` wrote with what the engine writes of the same tree.
import { readFileSync } from "node:fs";

import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { readDocument } from "@legion/proof-editor/reading";
import { Window } from "happy-dom";

/** A list item as a browser row reads an `<li>`: the text of its first paragraph, that of the
 *  item its list stands in (null at the top), its depth, which counts the lists it stands in from
 *  1 for a top-level list, and its number in an ordered list. `Item` (list-items.ts) reads the
 *  same but the depth, so there an item whose parent holds no words reads alike at every level
 *  under that parent's. */
export type ItemAtDepth = [text: string, parent: string | null, depth: number, number?: number];

/** A task item as a browser row reads it: the text of its first paragraph and whether its box is
 *  checked. The text keeps its whitespace: words of spaces alone show after a reload only where
 *  their writer wrote them as character references, and a writer that loses them fails there. */
export type TaskBox = [text: string, checked: boolean];

/** The headless engine's tree of a markdown, as a browser row reads the editor's DOM. */
export interface EngineTree {
  /** The type of each top-level block, in order. */
  readonly blocks: readonly string[];
  /** Every list item in document order, as an `ItemAtDepth`. */
  readonly items: readonly ItemAtDepth[];
  /** The text of each paragraph, in document order, as the `<p>` the schema draws holds it. */
  readonly paragraphs: readonly string[];
  /** The lines of each paragraph whose words go on past a hard break, in document order: the
   *  text before each break and after the last, whitespace kept. A final run of breaks parts off
   *  no line: Markdown has no form for a break at a paragraph's end, so a reload holds none.
   *  Empty where no paragraph holds a break that words follow. */
  readonly lines: readonly (readonly string[])[];
  /** The text of each `em`, `strong` and `del` the schema draws in a paragraph, whitespace kept,
   *  in document order: `readDocument`'s reading (`@legion/proof-editor/reading`), flattened across
   *  paragraphs into one list per mark. */
  readonly emphasized: readonly string[];
  readonly strong: readonly string[];
  readonly struck: readonly string[];
  /** Every task item in document order, as a `TaskBox`: the `li[data-item-type="task"]` of the
   *  editor's DOM. */
  readonly tasks: readonly TaskBox[];
  /** How many list items stand in a quote: the `blockquote li` of the editor's DOM. */
  readonly quoted: number;
  /** How many rules the tree holds: the `hr` of the editor's DOM. */
  readonly rules: number;
  /** How many code blocks the tree holds: the `pre` of the editor's DOM. */
  readonly code: number;
  /** How many of those code blocks stand in a list item: the `li pre` of the editor's DOM. */
  readonly codeInItems: number;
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

/** The engine's tree of `markdown`. Its marks are read off the DOM the schema draws into
 *  `document`, as `readDocument` reads them. */
function treeOf(markdown: string, document: Document): EngineTree {
  const parsed = engine.parseMarkdown(markdown);
  const doc: DocumentJSON = parsed.toJSON();
  const items: ItemAtDepth[] = [];
  const tasks: TaskBox[] = [];
  const paragraphs: string[] = [];
  const lines: string[][] = [];
  let quoted = 0;
  let rules = 0;
  let code = 0;
  let codeInItems = 0;
  /** Walks `node` in document order, under the list item `owner` (null at the top), which stands
   *  `depth` lists deep (0 at the top), in a quote or not. */
  const walk = (
    node: DocumentJSON,
    owner: DocumentJSON | null,
    depth: number,
    inQuote: boolean
  ): void => {
    if (node.type === "paragraph") {
      paragraphs.push(textOf(node));
      const parted = linesOf(node);
      if (parted.length > 1) lines.push(parted);
    }
    if (node.type === "hr") rules++;
    if (node.type === "code_block") {
      code++;
      if (owner !== null) codeInItems++;
    }
    const children = node.content ?? [];
    if (node.type === "bullet_list" || node.type === "ordered_list") {
      const start = node.type === "ordered_list" ? Number(node.attrs?.order ?? 1) : undefined;
      children.forEach((item, index) => {
        const row: ItemAtDepth = [wordsOf(item), owner === null ? null : wordsOf(owner), depth + 1];
        if (start !== undefined) row.push(start + index);
        items.push(row);
        // The schema draws a box for an item whose `checked` is a boolean, and none for null.
        const checked = item.attrs?.checked;
        if (typeof checked === "boolean") {
          const words = item.content?.find((child) => child.type === "paragraph");
          tasks.push([words === undefined ? "" : rawTextOf(words), checked]);
        }
        if (inQuote) quoted++;
        for (const child of item.content ?? []) walk(child, item, depth + 1, inQuote);
      });
      return;
    }
    for (const child of children) walk(child, owner, depth, inQuote || node.type === "blockquote");
  };
  walk(doc, null, 0, false);
  const reading = readDocument(parsed, document).paragraphs;
  return {
    blocks: (doc.content ?? []).map((block) => block.type),
    code,
    codeInItems,
    emphasized: reading.flatMap((paragraph) => paragraph.emphasized),
    items,
    lines,
    paragraphs,
    quoted,
    rules,
    strong: reading.flatMap((paragraph) => paragraph.strong),
    struck: reading.flatMap((paragraph) => paragraph.struck),
    tasks,
  };
}

const input = readFileSync(0, "utf8");
if (process.argv[2] === "write") {
  // The engine rebuilds the JSON against its own schema as `setDocumentJSON` does, since
  // `Schema.nodeFromJSON` refuses an attribute the editor writes (`document-json.ts`).
  process.stdout.write(
    engine.serializeMarkdown(documentFromJSON(engine.schema, JSON.parse(input)))
  );
} else {
  // The marks are read off a DOM, so this command brings a document of its own. It is also the
  // global one, because the commonmark preset's inline `html` node draws itself from
  // `globalThis.document` rather than from the document the serializer hands its `toDOM`.
  const window = new Window();
  const document = window.document as unknown as Document;
  Object.assign(globalThis, { document });
  process.stdout.write(JSON.stringify(treeOf(input, document)));
  await window.happyDOM.close();
}
