import type { DOMSerializer, ProseMirrorNode } from "@legion/proof-editor/display";
import type { TableFrameHost } from "@legion/proof-editor/table-frame-dom";
import {
  absoluteAddresses,
  cloneSelected,
  renderedText,
  selectedReferenceCopy,
  writeSelectedReferences,
} from "./copy-references";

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
const PROJECTED_INDEX = "data-markdown-table-row";

function tableCopyContent(node: ProseMirrorNode): ProseMirrorNode {
  const marks = node.marks.filter((mark) => FORMATTING[mark.type.name] === true);
  if (node.isLeaf) return marks.length === node.marks.length ? node : node.mark(marks);
  const children = node.children.map(tableCopyContent);
  return node.type.create(node.attrs, children, marks);
}

export function removeTableBlockIds(element: Element): void {
  element.removeAttribute("data-block-id");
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
    element.setAttribute(PROJECTED_INDEX, String(index));
    rows.append(element);
  }
  return rows;
}

interface ClipboardTable {
  readonly text: string;
  readonly html: HTMLElement;
}

function isFirstPage({ frame, projected }: TableFrameHost): boolean {
  return projected.hidden && frame.hasAttribute("data-markdown-table-first-page");
}

function containsRange(outer: Range, inner: Range): boolean {
  return (
    outer.compareBoundaryPoints(Range.START_TO_START, inner) <= 0 &&
    outer.compareBoundaryPoints(Range.END_TO_END, inner) >= 0
  );
}

function clipboardTable(
  frame: TableFrameHost,
  range: Range,
  engine: TableClipboardEngine,
  order: readonly number[] | undefined
): ClipboardTable {
  const { contentDOM, node, projected } = frame;
  const document = contentDOM.ownerDocument;
  const bounds = document.createRange();
  bounds.selectNodeContents(frame.table);
  let selected: ProseMirrorNode[];
  if (containsRange(range, bounds)) {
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
      return node.maybeChild(Number(row.getAttribute(PROJECTED_INDEX) ?? index) + 1) ?? [];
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
  frames: readonly TableFrameHost[],
  engine: TableClipboardEngine,
  orderOf: (frame: TableFrameHost) => readonly number[] | undefined
): void {
  const { clipboardData, target } = event;
  if (event.defaultPrevented || clipboardData === null) return;
  if (target instanceof Element && target.closest("input, textarea") !== null) return;
  const document = frames[0]?.frame.ownerDocument;
  const selection = document?.getSelection();
  if (
    document === undefined ||
    selection == null ||
    selection.rangeCount !== 1 ||
    selection.isCollapsed
  )
    return;
  const range = selection.getRangeAt(0);
  const start = range.startContainer;
  const from = (start instanceof Element ? start : start.parentElement)?.closest("th, td");
  if (from?.contains(range.endContainer)) {
    if (event.type === "copy" && frames.some(({ projected }) => projected.contains(from))) {
      writeSelectedReferences(event, range);
    }
    return;
  }
  const covered = frames.filter(({ table }) => range.intersectsNode(table));
  if (!covered.some(({ projected }) => !projected.hidden)) {
    if (event.type === "cut") return;
    if (!covered.some((frame) => isFirstPage(frame) && !frame.editable)) return;
  }
  const copies = new Map(
    covered.map((frame) => [frame.frame, clipboardTable(frame, range, engine, orderOf(frame))])
  );
  const only = covered[0];
  const one = copies.get(only.frame);
  if (one !== undefined && copies.size === 1) {
    const bounds = document.createRange();
    bounds.selectNode(only.frame);
    if (containsRange(bounds, range)) {
      clipboardData.setData("text/plain", one.text);
      clipboardData.setData("text/html", one.html.innerHTML);
      event.preventDefault();
      return;
    }
  }

  const copy = selectedReferenceCopy(range);
  const html = document.createElement("div");
  html.append(
    cloneSelected(
      copy.range,
      (element) => copies.get(element as HTMLElement)?.html.firstElementChild ?? undefined
    )
  );
  removeTableBlockIds(html);
  const text = cloneSelected(copy.range, (element) => {
    const table = copies.get(element as HTMLElement);
    if (table === undefined) return copy.swap(element);
    const lines = document.createElement("pre");
    lines.textContent = table.text.trimEnd();
    return lines;
  });
  clipboardData.setData("text/plain", renderedText(text));
  clipboardData.setData("text/html", absoluteAddresses(html).innerHTML);
  event.preventDefault();
}

interface FrameCopies {
  readonly frames: readonly TableFrameHost[];
  readonly orders: WeakMap<TableFrameHost, readonly number[]>;
}

interface PageCopies {
  readonly entries: Set<FrameCopies>;
  readonly copy: (event: ClipboardEvent) => void;
}

const pageCopies = new WeakMap<Document, PageCopies>();

export function registerTableCopies(
  frames: readonly TableFrameHost[],
  engine: TableClipboardEngine,
  orders: WeakMap<TableFrameHost, readonly number[]>
): (() => void) | undefined {
  const document = frames[0]?.frame.ownerDocument;
  if (document === undefined) return;
  let page = pageCopies.get(document);
  if (page === undefined) {
    const entries = new Set<FrameCopies>();
    const copy = (event: ClipboardEvent): void => {
      if (event.defaultPrevented) return;
      const tableOrders = new Map<TableFrameHost, readonly number[] | undefined>();
      for (const entry of entries) {
        for (const table of entry.frames) {
          if (table.frame.isConnected) tableOrders.set(table, entry.orders.get(table));
        }
      }
      copyVisibleTables(event, [...tableOrders.keys()], engine, (table) => tableOrders.get(table));
    };
    page = { entries, copy };
    pageCopies.set(document, page);
    document.addEventListener("copy", copy, true);
    document.addEventListener("cut", copy, true);
  }
  const { entries, copy } = page;
  const current = { frames, orders };
  entries.add(current);
  return () => {
    entries.delete(current);
    if (entries.size !== 0) return;
    document.removeEventListener("copy", copy, true);
    document.removeEventListener("cut", copy, true);
    pageCopies.delete(document);
  };
}
