import type { DOMSerializer, ProseMirrorNode } from "@legion/proof-editor/display";
import { TABLE_FRAME_MARKS, type TableFrameHost } from "@legion/proof-editor/table-frame-dom";
import { cloneSelected, writeSelectedReferences } from "./copy-references";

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
  for (const body of copy.querySelectorAll(`[${TABLE_FRAME_MARKS.projected}][hidden]`)) body.remove();
  for (const wrapper of copy.querySelectorAll(tableWrappers)) {
    wrapper.replaceWith(...wrapper.childNodes);
  }
  for (const part of copy.querySelectorAll(tableParts)) {
    for (const mark of tableMarks) part.removeAttribute(mark);
  }
  return copy;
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
  order: readonly number[] | undefined
): ClipboardTable {
  const { contentDOM, node, projected } = frame;
  const document = contentDOM.ownerDocument;
  const whole = coversTable(range, frame.table);
  let selected: ProseMirrorNode[];
  if (whole) {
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

interface TableCopySource {
  readonly engine: TableClipboardEngine;
  readonly order: readonly number[] | undefined;
  readonly post: boolean;
}

function copyVisibleTables(
  event: ClipboardEvent,
  document: Document,
  frames: ReadonlyMap<TableFrameHost, TableCopySource>
): void {
  const { clipboardData, target } = event;
  if (event.defaultPrevented || clipboardData === null) return;
  if (target instanceof Element && target.closest("input, textarea") !== null) return;
  const selection = document.getSelection();
  if (selection === null || selection.rangeCount !== 1 || selection.isCollapsed) return;
  const range = selection.getRangeAt(0);
  const start = range.startContainer;
  const from = (start instanceof Element ? start : start.parentElement)?.closest("th, td");
  if (from?.contains(range.endContainer)) {
    if (
      event.type === "copy" &&
      [...frames.keys()].some(({ projected }) => projected.contains(from))
    ) {
      writeSelectedReferences(event, range);
    }
    return;
  }
  const covered = [...frames].filter(([{ table }]) => range.intersectsNode(table));
  const hasProjection = covered.some(([{ projected }]) => !projected.hidden);
  if (event.type === "cut" && !hasProjection) return;
  const copyPaged =
    hasProjection || covered.some(([frame]) => isFirstPage(frame) && !frame.editable);
  const copies = new Map<HTMLElement, ClipboardTable>();
  for (const [frame, source] of covered) {
    const restingPost = source.post && frame.projected.hidden && !isFirstPage(frame);
    if (restingPost ? !coversTable(range, frame.table) : !copyPaged) continue;
    copies.set(frame.frame, clipboardTable(frame, range, source.engine, source.order));
  }
  const only = covered[0]?.[0];
  if (only !== undefined && copies.size === 1) {
    const one = copies.get(only.frame);
    const bounds = document.createRange();
    if (one !== undefined && containsRange(bounds, range)) {
      clipboardData.setData("text/plain", one.text);
      clipboardData.setData("text/html", one.html.innerHTML);
      event.preventDefault();
      return;
    }
  }

  if (
    copies.size === 0 &&
    !covered.some(
      ([{ table }, { post }]) =>
        post && !(table.contains(start) && table.contains(range.endContainer))
    )
  ) {
    return;
  }
  writeSelectedReferences(event, range, (selected, swap) => {
    const copy = cloneSelected(selected, (element) => {
      const table = copies.get(element as HTMLElement);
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
  readonly orders: WeakMap<TableFrameHost, readonly number[]> | undefined;
}

interface PageCopies {
  readonly entries: Set<FrameCopies>;
  readonly copy: (event: ClipboardEvent) => void;
}

const pageCopies = new WeakMap<Document, PageCopies>();

export function registerTableCopies(
  frames: readonly TableFrameHost[],
  engine: TableClipboardEngine,
  orders?: WeakMap<TableFrameHost, readonly number[]>
): (() => void) | undefined {
  const document = frames[0]?.frame.ownerDocument;
  if (document === undefined) return;
  let page = pageCopies.get(document);
  if (page === undefined) {
    const entries = new Set<FrameCopies>();
    const copy = (event: ClipboardEvent): void => {
      if (event.defaultPrevented) return;
      const tables = new Map<TableFrameHost, TableCopySource>();
      for (const entry of entries) {
        for (const table of entry.frames) {
          if (!table.frame.isConnected) continue;
          const previous = tables.get(table);
          tables.set(table, {
            engine: entry.engine,
            order: entry.orders?.get(table) ?? previous?.order,
            post: entry.orders === undefined || previous?.post === true,
          });
        }
      }
      copyVisibleTables(event, document, tables);
    };
    page = { entries, copy };
    pageCopies.set(document, page);
    document.addEventListener("copy", copy, true);
    document.addEventListener("cut", copy, true);
  }
  const { entries, copy } = page;
  const current = { frames, engine, orders };
  entries.add(current);
  return () => {
    entries.delete(current);
    if (entries.size !== 0) return;
    document.removeEventListener("copy", copy, true);
    document.removeEventListener("cut", copy, true);
    pageCopies.delete(document);
  };
}
