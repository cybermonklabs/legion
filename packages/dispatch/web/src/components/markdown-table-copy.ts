import type { Node as ProseMirrorNode } from "prosemirror-model";

import type { MarkdownEngine } from "../features/refs/markdown-engine";

/**
 * The copy of a framed Markdown table (INFRA-1722, R5): the rows that show, in the order they
 * show, as GitHub-flavoured Markdown (`text/plain`) and as the matching HTML table (`text/html`),
 * both written from the table's node and never from the frame's DOM, so no word of the frame - its
 * count, Columns, Search and filter, a sort mark - is in either. The editor's and the post's copy
 * paths both call `copyFramedTables`.
 */

/** What the copy writes with: the engine's Markdown writer and its HTML serializer. */
export type MarkdownTableCopyEngine = Pick<MarkdownEngine, "serializeMarkdown" | "serializer">;

/** What a copy writes to the clipboard. */
export interface MarkdownTableClipboard {
  readonly text: string;
  readonly html: string;
}

/** The table node of what shows: the header row, then the body rows `order` names in that order;
 *  `table` itself for `null`, every row in the order of the document. */
export function shownTable(
  table: ProseMirrorNode,
  order: readonly number[] | null
): ProseMirrorNode {
  if (order === null) return table;
  const header = table.firstChild;
  const rows = order.flatMap((index) => table.maybeChild(index + 1) ?? []);
  return table.type.create(table.attrs, header === null ? rows : [header, ...rows], table.marks);
}

/**
 * The clipboard of `table` with the body rows `order` names (`shownTable`): `text/plain` from the
 * headless editor's own Markdown writer, so its cells keep their marks, alignment, escaped pipes
 * and links' addresses as the document writes them, and `text/html` from the engine's serializer,
 * with no block id of the document in it. The serializer leaves a `dispatch://` link's `href`
 * empty and carries its address as `data-dispatch-href`, for the page to route; on the clipboard
 * the address is the link's `href`, so a paste keeps it.
 */
export function markdownTableClipboard(
  table: ProseMirrorNode,
  order: readonly number[] | null,
  engine: MarkdownTableCopyEngine,
  document: Document
): MarkdownTableClipboard {
  const doc = table.type.schema.topNodeType.create(null, shownTable(table, order));
  const holder = document.createElement("div");
  holder.append(engine.serializer.serializeFragment(doc.content, { document }));
  for (const identified of holder.querySelectorAll("[data-block-id]")) {
    identified.removeAttribute("data-block-id");
  }
  for (const link of holder.querySelectorAll("a[data-dispatch-href]")) {
    link.setAttribute("href", link.getAttribute("data-dispatch-href") ?? "");
  }
  return { html: holder.innerHTML, text: engine.serializeMarkdown(doc) };
}

/** One framed table a copy may cover. */
export interface FramedTableCopy {
  /** `[data-markdown-table-frame]`. */
  readonly frame: HTMLElement;
  /** The table's node, read at the copy. */
  readonly readNode: () => ProseMirrorNode;
  /** The body rows that show, in the order they show; null while every row shows in the order of
   *  the document. */
  readonly order: readonly number[] | null;
}

/** The body rows of a frame that show, each with its place among the body rows: the projected
 *  body's rows while the frame is active (the editor), else the content body's rows that are not
 *  hidden. A row's place is its `data-markdown-table-row`, else where it stands. */
function shownRows(frame: HTMLElement): { readonly row: Element; readonly index: number }[] {
  const active = frame.getAttribute("data-markdown-table-active") === "true";
  const body = frame.querySelector(
    active ? "tbody[data-markdown-table-projected]" : "tbody[data-markdown-table-content]"
  );
  const rows = [...(body?.children ?? [])].slice(active ? 0 : 1);
  return rows.flatMap((row, at) =>
    row instanceof HTMLElement && row.hidden
      ? []
      : [{ index: Number(row.getAttribute("data-markdown-table-row") ?? at), row }]
  );
}

/** The cell `node` stands in, if any. */
function cellOf(node: Node): Element | null {
  return (node instanceof Element ? node : node.parentElement)?.closest("td, th") ?? null;
}

/** The elements that end a line of the text a copy writes. */
const LINE_ENDS: Readonly<Record<string, true>> = {
  blockquote: true,
  div: true,
  h1: true,
  h2: true,
  h3: true,
  h4: true,
  h5: true,
  h6: true,
  hr: true,
  li: true,
  ol: true,
  p: true,
  pre: true,
  table: true,
  tr: true,
  ul: true,
};

/** The text a copy that reaches past a table writes: each text as it is, a line break or the end
 *  of a block a new line, and a framed table as its Markdown (`tables`). */
function plainText(fragment: Node, tables: ReadonlyMap<Element, string>): string {
  let text = "";
  const read = (parent: Node): void => {
    for (const node of parent.childNodes) {
      if (node.nodeType === node.TEXT_NODE) {
        text += node.nodeValue ?? "";
      } else if (node instanceof Element) {
        const table = tables.get(node);
        if (table !== undefined) {
          text += `\n${table}\n`;
        } else if (node.localName === "br") {
          text += "\n";
        } else {
          read(node);
          if (LINE_ENDS[node.localName] === true) text += "\n";
        }
      }
    }
  };
  read(fragment);
  return text.replace(/\n{3,}/g, "\n\n").trim();
}

/**
 * Writes the clipboard of a copy whose selection covers a framed table, whole or in part, and
 * answers whether it did (the event is then `preventDefault`ed). A table covered whole gives its
 * header and the rows that show, in their order; one covered in part gives its header and the
 * rows the selection touches, in the order they show. A selection that also reaches past the
 * tables keeps the rest of what it covers, with each table written in place of its frame. The
 * event is left alone for a text field, for a selection inside one cell, which the browser copies
 * as the text it is, and for a selection that covers no framed table.
 */
export function copyFramedTables(
  event: ClipboardEvent,
  tables: readonly FramedTableCopy[],
  engine: MarkdownTableCopyEngine
): boolean {
  const target = event.target;
  const element =
    target instanceof Element ? target : target instanceof Node ? target.parentElement : null;
  if ((element?.closest("input, textarea") ?? null) !== null) return false;
  const clipboard = event.clipboardData;
  const document = element?.ownerDocument ?? globalThis.document;
  const selection = document.getSelection();
  if (clipboard === null || selection === null || selection.rangeCount === 0) return false;
  const range = selection.getRangeAt(0);
  if (range.collapsed) return false;
  const covered = tables
    .filter(({ frame }) => range.intersectsNode(frame))
    .sort((one, other) =>
      one.frame.compareDocumentPosition(other.frame) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1
    );
  const only = covered[0];
  if (only === undefined) return false;
  const startCell = cellOf(range.startContainer);
  if (startCell !== null && startCell === cellOf(range.endContainer)) return false;

  const written = covered.map(({ frame, order, readNode }) => {
    const shown = shownRows(frame);
    const touched = new Set(
      shown.flatMap(({ index, row }) => (range.intersectsNode(row) ? [index] : []))
    );
    return markdownTableClipboard(
      readNode(),
      (order ?? shown.map(({ index }) => index)).filter((index) => touched.has(index)),
      engine,
      document
    );
  });
  const [first] = written;
  // The selection covers nothing but the one frame: it starts and ends inside it, or at its edges.
  const around = document.createRange();
  around.selectNode(only.frame);
  if (
    covered.length === 1 &&
    first !== undefined &&
    range.compareBoundaryPoints(Range.START_TO_START, around) >= 0 &&
    range.compareBoundaryPoints(Range.END_TO_END, around) <= 0
  ) {
    clipboard.setData("text/plain", first.text);
    clipboard.setData("text/html", first.html);
    event.preventDefault();
    return true;
  }

  // The selection reaches past the tables: what it covers, each framed table (a frame the range
  // clones in part included) written in place of its frame, in the order of the page, and no
  // block id of the page left in it.
  const fragment = range.cloneContents();
  const markdown = new Map<Element, string>();
  for (const [at, clone] of [
    ...fragment.querySelectorAll("[data-markdown-table-frame]"),
  ].entries()) {
    const table = written[at];
    if (table === undefined) continue;
    const holder = document.createElement("div");
    holder.innerHTML = table.html;
    const clean = holder.firstElementChild ?? holder;
    clone.replaceWith(clean);
    markdown.set(clean, table.text);
  }
  for (const identified of fragment.querySelectorAll("[data-block-id]")) {
    identified.removeAttribute("data-block-id");
  }
  clipboard.setData("text/plain", plainText(fragment, markdown));
  const html = document.createElement("div");
  html.append(fragment);
  clipboard.setData("text/html", html.innerHTML);
  event.preventDefault();
  return true;
}
