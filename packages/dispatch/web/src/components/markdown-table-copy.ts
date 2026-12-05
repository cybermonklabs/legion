import { TABLE_FRAME_MARKS } from "@legion/proof-editor/table-frame-dom";
import type { Node as ProseMirrorNode } from "prosemirror-model";

import {
  absoluteAddresses,
  cloneSelected,
  plainReference,
  renderedText,
  selectedReferences,
} from "../features/refs/copy-references";
import type { MarkdownEngine } from "../features/refs/markdown-engine";

/**
 * The copy of a framed Markdown table (INFRA-1722, R5): the rows that show, in the order they
 * show, as GitHub-flavoured Markdown (`text/plain`) and as the matching HTML table (`text/html`),
 * both written from the table's node and never from the frame's DOM, so no word of the frame - its
 * count, Columns, Search and filter, a sort mark - is in either. The page's one copy handler for
 * framed tables, a post's and a frozen one of an editor's alike, calls `copyFramedTables`
 * (`useRenderedMarkdown`'s `copyShownTables`).
 */

/** What the copy writes with: the engine's Markdown writer and its HTML serializer. */
export type MarkdownTableCopyEngine = Pick<MarkdownEngine, "serializeMarkdown" | "serializer">;

/** What a copy writes to the clipboard. */
export interface MarkdownTableClipboard {
  readonly text: string;
  readonly html: string;
}

/** `root` and everything it holds with no block id of the document: a copy carries none. */
export function withoutBlockIds(root: Element): void {
  root.removeAttribute("data-block-id");
  for (const identified of root.querySelectorAll("[data-block-id]")) {
    identified.removeAttribute("data-block-id");
  }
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

/** A link target that is a Dispatch reference: the rule that writes `data-dispatch-href`
 *  (`@legion/proof-editor`'s `dispatchHrefAttribute`) on a trimmed target. */
const DISPATCH_REFERENCE = /^dispatch:\/\//i;

/**
 * The target of each `dispatch://` link `table` holds, in the order the serializer writes their
 * elements, read from the model's link marks and never from the DOM: one per `a[data-dispatch-href]`
 * the serializer writes. The schema ranks `link` first among the marks it serializes, so the
 * serializer opens one link element for a run of inline siblings that carry the same link mark,
 * and opens a new one where a sibling without it, a hard break among them, ends the run.
 */
function dispatchLinkTargets(table: ProseMirrorNode): string[] {
  const targets: string[] = [];
  table.descendants((node, _position, parent, index) => {
    if (!node.isInline) return true;
    const link = node.marks.find((mark) => mark.type.name === "link");
    if (link === undefined) return false;
    const previous = parent?.maybeChild(index - 1);
    if (previous && link.isInSet(previous.marks)) return false;
    const href = link.attrs.href;
    const target = typeof href === "string" ? href.trim() : "";
    if (DISPATCH_REFERENCE.test(target)) targets.push(target);
    return false;
  });
  return targets;
}

/**
 * The clipboard of `table` with the body rows `order` names (`shownTable`): `text/plain` from the
 * headless editor's own Markdown writer, so its cells keep their marks, alignment, escaped pipes
 * and links' addresses as the document writes them, and `text/html` from the engine's serializer,
 * with no block id of the document in it. The serializer leaves a `dispatch://` link's `href`
 * empty and carries its address as `data-dispatch-href`, for the page to route; on the clipboard
 * the address is the link's `href`, so a paste keeps it. That `href` is the link mark's own
 * target (`dispatchLinkTargets`), a `dispatch://` reference, and never text read back from the
 * DOM: a link element with no such target gets no `href`.
 */
export function markdownTableClipboard(
  table: ProseMirrorNode,
  order: readonly number[] | null,
  engine: MarkdownTableCopyEngine,
  document: Document
): MarkdownTableClipboard {
  const shown = shownTable(table, order);
  const doc = table.type.schema.topNodeType.create(null, shown);
  const holder = document.createElement("div");
  holder.append(engine.serializer.serializeFragment(doc.content, { document }));
  withoutBlockIds(holder);
  const targets = dispatchLinkTargets(shown);
  for (const [index, link] of [...holder.querySelectorAll("a[data-dispatch-href]")].entries()) {
    const target = targets[index];
    if (target === undefined) {
      link.removeAttribute("href");
    } else {
      link.setAttribute("href", target);
    }
  }
  return { html: holder.innerHTML, text: engine.serializeMarkdown(doc) };
}

/** One framed table a copy may cover. */
export interface FramedTableCopy {
  /** The frame (`TABLE_FRAME_MARKS.frame`). */
  readonly frame: HTMLElement;
  /** The table's node, read at the copy. */
  readonly readNode: () => ProseMirrorNode;
  /** The body rows that show, in the order they show; null while every row shows in the order of
   *  the document. */
  readonly order: readonly number[] | null;
}

/** The body rows of a frame that show, each with its place among the body rows: the projected
 *  body's rows while the frame is active (the editor), else the content body's rows that are not
 *  hidden. A row's place is its `TABLE_FRAME_MARKS.row`, else where it stands. */
function shownRows(frame: HTMLElement): { readonly row: Element; readonly index: number }[] {
  const active = frame.getAttribute(TABLE_FRAME_MARKS.active) === "true";
  const body = frame.querySelector(
    `tbody[${active ? TABLE_FRAME_MARKS.projected : TABLE_FRAME_MARKS.content}]`
  );
  const rows = [...(body?.children ?? [])].slice(active ? 0 : 1);
  return rows.flatMap((row, at) =>
    row instanceof HTMLElement && row.hidden
      ? []
      : [{ index: Number(row.getAttribute(TABLE_FRAME_MARKS.row) ?? at), row }]
  );
}

/** The cell `node` stands in, if any. */
function cellOf(node: Node): Element | null {
  return (node instanceof Element ? node : node.parentElement)?.closest("td, th") ?? null;
}

/** A table's Markdown as the text the browser renders of a copy reads it (`renderedText`): each
 *  line a block of its own that keeps its spaces, so the cells stay padded and every row stays on
 *  its own line. */
function markdownLines(markdown: string, document: Document): HTMLElement {
  const lines = document.createElement("div");
  for (const line of markdown.trimEnd().split("\n")) {
    const block = document.createElement("div");
    block.style.whiteSpace = "pre";
    block.textContent = line;
    lines.append(block);
  }
  return lines;
}

/**
 * Writes the clipboard of a copy whose selection covers a framed table, whole or in part, and
 * answers whether it did (the event is then `preventDefault`ed). A table covered whole gives its
 * header and the rows that show, in their order; one covered in part gives its header and the
 * rows the selection touches, in the order they show. A selection that also reaches past the
 * tables is written as the page's copy of references writes one (`copy-references.ts`), with each
 * table in place of its frame: in `text/plain` each reference the page drew at its address and
 * each table as its Markdown, and in `text/html` each table as its clean HTML table and every
 * link at its absolute address. The event is left alone for a text field, for a selection inside
 * one cell, which the browser copies as the text it is, and for a selection that covers no framed
 * table.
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

  // Each covered table's clipboard, by its frame.
  const written = new Map<Element, MarkdownTableClipboard>(
    covered.map(({ frame, order, readNode }) => {
      const shown = shownRows(frame);
      const touched = new Set(
        shown.flatMap(({ index, row }) => (range.intersectsNode(row) ? [index] : []))
      );
      const rows = (order ?? shown.map(({ index }) => index)).filter((index) => touched.has(index));
      return [frame, markdownTableClipboard(readNode(), rows, engine, document)] as const;
    })
  );
  const first = written.get(only.frame);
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
  // covers in part included) in place of its frame, and each reference the page drew taken whole.
  const { references, whole } = selectedReferences(range);
  const text = renderedText(
    cloneSelected(whole, (element) => {
      const table = written.get(element);
      return table === undefined
        ? plainReference(references.get(element))
        : markdownLines(table.text, document);
    })
  );
  const markup = document.createElement("div");
  markup.append(
    cloneSelected(whole, (element) => {
      const table = written.get(element);
      if (table === undefined) return undefined;
      // The table's clean HTML (`markdownTableClipboard`), as the element its markup holds.
      const holder = document.createElement("div");
      holder.innerHTML = table.html;
      return holder.firstElementChild ?? holder;
    })
  );
  withoutBlockIds(markup);
  clipboard.setData("text/plain", text);
  clipboard.setData("text/html", absoluteAddresses(markup).innerHTML);
  event.preventDefault();
  return true;
}
