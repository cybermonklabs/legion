import type { Mark, Node as ProseMirrorNode } from "prosemirror-model";

import { buildDispatchReference, nodeRouteFromHref } from "../features/refs/routes";
import { readTextReferences } from "../features/refs/text-references";

/**
 * The text a Markdown table's sort, search and filters read (INFRA-1722, R3 and R4): each cell's
 * text as the document holds it, with its marks removed and each Dispatch reference read as its
 * address without `dispatch://`, never as the title a reference draws once its target is read.
 * The editor and a painted post both read a table through this module, so a cell sorts alike in
 * both places.
 */

/** A column's alignment, from the GFM delimiter row: `:--`, `:-:`, `--:`, or none. */
export type MarkdownTableAlign = "left" | "center" | "right" | null;

/** One column of a Markdown table: its key in the view state, the words that name it, and its
 *  alignment. */
export interface MarkdownTableColumn {
  readonly key: string;
  readonly label: string;
  readonly align: MarkdownTableAlign;
}

/** One body row: its place among the body rows in the order of the document, and the text of
 *  each of its cells, one per column. */
export interface MarkdownTableRow {
  readonly index: number;
  readonly cells: readonly string[];
}

/** A Markdown table as its sort, search and filters read it. */
export interface ParsedMarkdownTable {
  readonly columns: readonly MarkdownTableColumn[];
  readonly rows: readonly MarkdownTableRow[];
}

const DISPATCH_SCHEME = "dispatch://";

/** A `dispatch://` reference without its scheme: `dispatch://INFRA-1/spec` reads `INFRA-1/spec`. */
function withoutScheme(reference: string): string {
  return reference.startsWith(DISPATCH_SCHEME)
    ? reference.slice(DISPATCH_SCHEME.length)
    : reference;
}

/** What a link reads as: the address of the Dispatch reference its `href` names, a `dispatch://`
 *  reference or a Dispatch page URL (`nodeRouteFromHref`), without `dispatch://`; any other link
 *  reads as its words. */
export function linkReads(href: unknown, words: string): string {
  const route = typeof href === "string" ? nodeRouteFromHref(href) : undefined;
  return route === undefined ? words : withoutScheme(buildDispatchReference(route));
}

/** A text outside a link and outside code, with each Dispatch address it writes bare - a
 *  `dispatch://` reference or a Dispatch page URL (`readTextReferences`) - read as the address
 *  without `dispatch://`. A bare issue key reads as it is written. The `_` or `-` an author left
 *  after an address stays theirs. */
export function textReads(text: string): string {
  // Every address the reader finds holds a colon: `dispatch://` or a page URL's scheme.
  if (!text.includes(":")) return text;
  let read = "";
  let from = 0;
  for (const found of readTextReferences(text).references) {
    if (found.form !== "address" || found.reference === undefined) continue;
    read += text.slice(from, found.start) + withoutScheme(found.reference);
    from = found.start + (found.named ?? found.text.length);
  }
  return from === 0 ? text : read + text.slice(from);
}

/** Whitespace runs collapsed to one space, and the ends trimmed. */
export function collapsedText(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}

/** The text of one cell (`textReads`, `linkReads`): its marks removed, a hard break a space, a
 *  link read once however many marked runs its words hold, whitespace collapsed and trimmed. */
export function cellText(cell: ProseMirrorNode): string {
  let text = "";
  // The link being read, and whether it reads as its words: the runs after its first add their
  // words, or nothing where the link reads as its address.
  let reading: { readonly link: Mark; readonly words: boolean } | undefined;
  cell.descendants((node) => {
    if (node.isText) {
      const words = node.text ?? "";
      const link = node.marks.find((mark) => mark.type.name === "link");
      if (link === undefined) {
        reading = undefined;
        const code = node.marks.some((mark) => mark.type.spec.code === true);
        text += code ? words : textReads(words);
      } else if (reading !== undefined && link.eq(reading.link)) {
        if (reading.words) text += words;
      } else {
        const read = linkReads(link.attrs.href, words);
        reading = { link, words: read === words };
        text += read;
      }
      return false;
    }
    if (node.type.name === "hardbreak") {
      // A hard break inside a link's words keeps the link being read: the text after it carries
      // the same link (`@legion/proof-editor`'s `withoutLeafMarks`).
      text += " ";
      return false;
    }
    if (node.type.name === "html") {
      reading = undefined;
      text += String(node.attrs.value ?? "");
      return false;
    }
    reading = undefined;
    if (node.isBlock || node.isLeaf) text += " ";
    return !node.isLeaf;
  });
  return collapsedText(text);
}

/**
 * The key and the label of each column, from its header's text (`cellText`). The key is the same
 * in the editor and in a post, and survives a peer inserting or removing another column: the
 * header's text, then `#<n>` for the n-th header of the same text from the second on
 * (`Owner`, `Owner#2`). A header with no text is `#<n>`, its column's place from 1, labelled
 * `Column <n>`. A key another header already takes gets one more `#`, so no two columns share one.
 */
export function markdownTableColumns(
  headers: readonly string[]
): readonly { readonly key: string; readonly label: string }[] {
  const taken = new Set<string>();
  const repeats = new Map<string, number>();
  return headers.map((text, index) => {
    let key: string;
    if (text === "") {
      key = `#${index + 1}`;
    } else {
      const repeat = (repeats.get(text) ?? 0) + 1;
      repeats.set(text, repeat);
      key = repeat === 1 ? text : `${text}#${repeat}`;
    }
    while (taken.has(key)) key = `${key}#`;
    taken.add(key);
    return { key, label: text === "" ? `Column ${index + 1}` : text };
  });
}

/**
 * Reads a Markdown table node (Milkdown GFM: a `table_header_row`, then `table_row`s) through the
 * node API alone: its columns, with their keys (`markdownTableColumns`) and their alignment (the
 * header cell's `alignment`), and its body rows in the order of the document, each with one text
 * per column (`cellText`), empty where a row holds fewer cells.
 */
export function readMarkdownTable(table: ProseMirrorNode): ParsedMarkdownTable {
  const header = table.firstChild;
  const headers: string[] = [];
  const aligns: MarkdownTableAlign[] = [];
  header?.forEach((cell) => {
    headers.push(cellText(cell));
    const align: unknown = cell.attrs.alignment;
    aligns.push(align === "left" || align === "center" || align === "right" ? align : null);
  });
  const columns = markdownTableColumns(headers).map((column, index) => ({
    ...column,
    align: aligns[index] ?? null,
  }));
  const rows: MarkdownTableRow[] = [];
  for (let at = 1; at < table.childCount; at += 1) {
    const row = table.child(at);
    rows.push({
      cells: columns.map((_, index) => (index < row.childCount ? cellText(row.child(index)) : "")),
      index: at - 1,
    });
  }
  return { columns, rows };
}
