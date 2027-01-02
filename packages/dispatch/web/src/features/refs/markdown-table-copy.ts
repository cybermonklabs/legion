import type { DOMSerializer, ProseMirrorNode } from "@legion/proof-editor/display";
import { TABLE_FRAME_MARKS, type TableFrameHost } from "@legion/proof-editor/table-frame-dom";
import { cloneSelected, registerTableCopy, writeSelectedReferences } from "./copy-references";

export interface TableClipboardEngine {
  readonly serializer: DOMSerializer;
  serialize(document: ProseMirrorNode): string;
}

const FORMATTING: Readonly<Record<string, true>> = {
  emphasis: true,
  inlineCode: true,
  link: true,
  strike_through: true,
  strong: true,
};

function tableCopyContent(node: ProseMirrorNode): ProseMirrorNode {
  const marks = node.marks.filter((mark) => FORMATTING[mark.type.name] === true);
  if (node.isLeaf) return marks.length === node.marks.length ? node : node.mark(marks);
  const children = node.children.map(tableCopyContent);
  return node.type.create(node.attrs, children, marks);
}

export function removeTableBlockIds(element: Element | DocumentFragment): void {
  if (element instanceof Element) element.removeAttribute("data-block-id");
  for (const child of element.querySelectorAll("[data-block-id]"))
    child.removeAttribute("data-block-id");
}

export function tableProjection(
  frame: TableFrameHost,
  indexes: readonly number[],
  engine: Pick<TableClipboardEngine, "serializer">
): DocumentFragment {
  const document = frame.frame.ownerDocument;
  const rows = document.createDocumentFragment();
  for (const index of indexes) {
    const row = frame.node.maybeChild(index + 1);
    if (row === null) continue;
    const element = engine.serializer.serializeNode(tableCopyContent(row), { document });
    if (!(element instanceof Element)) continue;
    removeTableBlockIds(element);
    element.setAttribute(TABLE_FRAME_MARKS.row, String(index));
    rows.append(element);
  }
  return rows;
}

const copiedOrders = new WeakMap<TableFrameHost, readonly number[]>();

export function recordTableCopyOrder(
  frame: TableFrameHost,
  order: readonly number[] | undefined
): void {
  if (order === undefined) copiedOrders.delete(frame);
  else copiedOrders.set(frame, order);
}

interface ClipboardTable {
  readonly text: string;
  readonly html: HTMLElement;
}

function isFirstPage({ frame, projected }: TableFrameHost): boolean {
  return projected.hidden && frame.hasAttribute(TABLE_FRAME_MARKS.firstPage);
}

function containsRange(outer: Range, inner: Range): boolean {
  return (
    outer.compareBoundaryPoints(Range.START_TO_START, inner) <= 0 &&
    outer.compareBoundaryPoints(Range.END_TO_END, inner) >= 0
  );
}

const tableMarks = Object.values(TABLE_FRAME_MARKS);
const markSelector = (mark: string) => `[${mark}]`;
const tableChrome = [
  TABLE_FRAME_MARKS.bar,
  TABLE_FRAME_MARKS.pager,
  TABLE_FRAME_MARKS.colgroup,
  TABLE_FRAME_MARKS.headerControls,
]
  .map(markSelector)
  .join(", ");
const tableWrappers = [
  TABLE_FRAME_MARKS.frame,
  TABLE_FRAME_MARKS.scroll,
  TABLE_FRAME_MARKS.header,
  TABLE_FRAME_MARKS.headerText,
]
  .map(markSelector)
  .join(", ");
const tableParts = tableMarks.map(markSelector).join(", ");

function stripTableChrome(copy: DocumentFragment): DocumentFragment {
  for (const control of copy.querySelectorAll(tableChrome)) control.remove();
  for (const body of copy.querySelectorAll(`[${TABLE_FRAME_MARKS.projected}][hidden]`))
    body.remove();
  for (const wrapper of copy.querySelectorAll(tableWrappers)) {
    wrapper.replaceWith(...wrapper.childNodes);
  }
  for (const part of copy.querySelectorAll(tableParts)) {
    for (const mark of tableMarks) part.removeAttribute(mark);
  }
  return copy;
}

function clonePartialTableSelection(
  range: Range,
  swap?: (element: Element) => Node | undefined
): DocumentFragment {
  const copy = swap === undefined ? range.cloneContents() : cloneSelected(range, swap);
  removeTableBlockIds(copy);
  return stripTableChrome(copy);
}

function selectionReachesTableChrome(range: Range, table: HTMLTableElement): boolean {
  return (
    !table.contains(range.commonAncestorContainer) ||
    Array.from(table.querySelectorAll(tableChrome)).some((control) => range.intersectsNode(control))
  );
}

function coversTable(range: Range, table: HTMLTableElement): boolean {
  const bounds = table.ownerDocument.createRange();
  bounds.selectNodeContents(table);
  return containsRange(range, bounds);
}

function clipboardTable(
  frame: TableFrameHost,
  range: Range,
  engine: TableClipboardEngine,
  whole: boolean
): ClipboardTable {
  const { contentDOM, node, projected } = frame;
  const document = contentDOM.ownerDocument;
  let selected: ProseMirrorNode[];
  if (whole) {
    const order = copiedOrders.get(frame);
    selected =
      order === undefined
        ? node.children.slice(1)
        : order.flatMap((index) => node.maybeChild(index + 1) ?? []);
  } else {
    const rows = projected.hidden
      ? Array.from(contentDOM.children).slice(
          1,
          isFirstPage(frame) ? frame.pageSize + 1 : undefined
        )
      : Array.from(projected.children);
    selected = rows.flatMap((row, index) => {
      if (!range.intersectsNode(row)) return [];
      return node.maybeChild(Number(row.getAttribute(TABLE_FRAME_MARKS.row) ?? index) + 1) ?? [];
    });
  }
  const header = node.firstChild;
  const table = node.type.create(node.attrs, header === null ? selected : [header, ...selected]);
  const clean = tableCopyContent(table);
  const html = document.createElement("div");
  html.append(engine.serializer.serializeNode(clean, { document }));
  removeTableBlockIds(html);
  for (const link of html.querySelectorAll("a[data-dispatch-href]")) {
    const href = link.getAttribute("data-dispatch-href");
    if (href !== null) link.setAttribute("href", href);
  }
  return { html, text: engine.serialize(node.type.schema.topNodeType.create(null, clean)) };
}

function copyVisibleTables(
  event: ClipboardEvent,
  document: Document,
  range: Range,
  entries: ReadonlySet<FrameCopies>
): void {
  const { clipboardData, target } = event;
  if (event.defaultPrevented || clipboardData === null) return;
  if (target instanceof Element && target.closest("input, textarea") !== null) return;
  const covered: { frame: TableFrameHost; engine: TableClipboardEngine; post: boolean }[] = [];
  for (const { documentTables, engine, frames } of entries) {
    for (const frame of frames) {
      if (frame.table.isConnected && range.intersectsNode(frame.table)) {
        covered.push({ engine, frame, post: !documentTables });
      }
    }
  }
  if (covered.length === 0) return;
  const copyingPost = event.type === "copy" && covered.some(({ post }) => post);
  const start = range.startContainer;
  const from = (start instanceof Element ? start : start.parentElement)?.closest("th, td");
  if (from?.contains(range.endContainer)) {
    const controls = copyingPost
      ? from.querySelector(`[${TABLE_FRAME_MARKS.headerControls}]`)
      : null;
    if (controls !== null && range.intersectsNode(controls)) {
      writeSelectedReferences(event, range, clonePartialTableSelection);
    } else if (
      event.type === "copy" &&
      covered.some(({ frame }) => frame.projected.contains(from))
    ) {
      writeSelectedReferences(event, range);
    }
    return;
  }
  const hasProjection = covered.some(({ frame }) => !frame.projected.hidden);
  if (event.type === "cut" && !hasProjection) return;
  const copyPaged =
    hasProjection || covered.some(({ frame }) => isFirstPage(frame) && !frame.editable);
  const copies = new Map<Element, ClipboardTable>();
  for (const { engine, frame, post } of covered) {
    const whole = coversTable(range, frame.table);
    const restingPost = post && frame.projected.hidden && !isFirstPage(frame);
    if (restingPost ? !whole : !copyPaged) continue;
    copies.set(frame.frame, clipboardTable(frame, range, engine, whole));
  }
  const only = covered[0]?.frame;
  if (only !== undefined && copies.size === 1) {
    const one = copies.get(only.frame);
    const bounds = document.createRange();
    bounds.selectNode(only.frame);
    if (one !== undefined && containsRange(bounds, range)) {
      clipboardData.setData("text/plain", one.text);
      clipboardData.setData("text/html", one.html.innerHTML);
      event.preventDefault();
      return;
    }
  }

  if (copies.size === 0) {
    if (
      copyingPost &&
      covered.some(({ frame, post }) => post && selectionReachesTableChrome(range, frame.table))
    ) {
      writeSelectedReferences(event, range, clonePartialTableSelection);
    }
    return;
  }
  writeSelectedReferences(event, range, (selected, swap) => {
    const copy = cloneSelected(selected, (element) => {
      const table = copies.get(element);
      if (table === undefined) return swap?.(element);
      if (swap === undefined) return table.html.firstElementChild ?? undefined;
      const lines = document.createElement("pre");
      lines.textContent = table.text.trimEnd();
      return lines;
    });
    removeTableBlockIds(copy);
    return stripTableChrome(copy);
  });
}

interface FrameCopies {
  readonly frames: readonly TableFrameHost[];
  readonly engine: TableClipboardEngine;
  readonly documentTables: boolean;
}

interface PageCopies {
  readonly entries: Set<FrameCopies>;
  readonly cut: (event: ClipboardEvent) => void;
  readonly stopCopy: () => void;
}

const pageCopies = new WeakMap<Document, PageCopies>();

export function registerTableCopies(
  frames: readonly TableFrameHost[],
  engine: TableClipboardEngine,
  documentTables = false
): (() => void) | undefined {
  const document = frames[0]?.frame.ownerDocument;
  if (document === undefined) return;
  let page = pageCopies.get(document);
  if (page === undefined) {
    const entries = new Set<FrameCopies>();
    const cut = (event: ClipboardEvent): void => {
      const selection = document.getSelection();
      if (selection === null || selection.rangeCount !== 1 || selection.isCollapsed) return;
      copyVisibleTables(event, document, selection.getRangeAt(0), entries);
    };
    const stopCopy = registerTableCopy(document, (event, range) =>
      copyVisibleTables(event, document, range, entries)
    );
    page = { entries, cut, stopCopy };
    pageCopies.set(document, page);
  }
  const { entries, cut, stopCopy } = page;
  const current = { documentTables, engine, frames };
  if (documentTables) document.addEventListener("cut", cut, true);
  entries.add(current);
  return () => {
    entries.delete(current);
    if (documentTables && ![...entries].some((entry) => entry.documentTables)) {
      document.removeEventListener("cut", cut, true);
    }
    if (entries.size !== 0) return;
    stopCopy();
    pageCopies.delete(document);
  };
}
