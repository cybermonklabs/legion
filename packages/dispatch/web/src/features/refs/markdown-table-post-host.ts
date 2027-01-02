import type {
  DOMSerializer,
  ProseMirrorNode,
  RenderSpecWithAttrs,
} from "@legion/proof-editor/display";
import { carryColumnHints, releaseColumnHints } from "@legion/proof-editor/display";
import {
  applyWidths,
  frameHeaderCell,
  frameParts,
  measureColumns,
  TABLE_FRAME_MARKS,
  type TableFrameHost,
  tableParts,
} from "@legion/proof-editor/table-frame-dom";
import { FIRST_PAGE_ATTR, TABLE_PAGE_SIZE } from "@legion/proof-editor/table-rows";
import type { MarkdownTableViews } from "../../components/markdown-table-state";
import type { PaintOutlet } from "./reconcile-markdown";

const marks = TABLE_FRAME_MARKS;

export interface PostTableEntry {
  readonly frame: TableFrameHost;
  readonly stateKey: string;
}

const NO_TABLES: readonly PostTableEntry[] = [];
let nextKey = 0;
let tablePaints = 0;

function tableNodesOf(parsed: ProseMirrorNode): readonly ProseMirrorNode[] {
  const tables: ProseMirrorNode[] = [];
  parsed.descendants((node) => {
    if (node.type.name === "table") {
      tables.push(node);
      return false;
    }
    return !node.isTextblock;
  });
  return tables;
}

export function serializerMarkingTables(
  serializer: DOMSerializer,
  parsed: ProseMirrorNode
): DOMSerializer {
  const toTable = serializer.nodes.table;
  if (toTable === undefined) return serializer;
  const Serializer = serializer.constructor as typeof DOMSerializer;
  const renderSpec = Serializer.renderSpec as RenderSpecWithAttrs;
  let ordinals: Map<ProseMirrorNode, number> | undefined;
  return new Serializer(
    {
      ...serializer.nodes,
      table(node) {
        ordinals ??= new Map(tableNodesOf(parsed).map((table, ordinal) => [table, ordinal]));
        const ordinal = ordinals.get(node);
        const spec = toTable(node);
        if (ordinal === undefined) return spec;
        const rendered = renderSpec(document, spec, null, node.attrs);
        rendered.dom.setAttribute(marks.node, String(ordinal));
        return rendered;
      },
    },
    serializer.marks
  );
}

function slot<T extends HTMLElement>(root: HTMLElement, mark: string): T {
  const part = root.querySelector<T>(`[${mark}]`);
  if (part === null) throw new Error(`Table frame is missing ${mark}`);
  return part;
}

function countRows(count: HTMLElement, rows: number): void {
  const label = `${rows} ${rows === 1 ? "row" : "rows"}`;
  if (count.textContent !== label) count.textContent = label;
}

export function frameTables(element: HTMLElement): void {
  for (const table of element.querySelectorAll<HTMLTableElement>(`table[${marks.node}]`)) {
    const ordinal = table.getAttribute(marks.node);
    if (ordinal === null) continue;
    const { frame, scrollBox, count } = frameParts(table.ownerDocument);
    const { contentDOM } = tableParts(table.ownerDocument, table);
    frame.setAttribute(marks.node, ordinal);
    table.removeAttribute(marks.node);
    table.replaceWith(frame);
    scrollBox.append(table);
    const [header, ...rows] = Array.from(contentDOM.children);
    for (const cell of header?.children ?? []) {
      if (cell instanceof HTMLTableCellElement) frameHeaderCell(cell);
    }
    for (const [index, row] of rows.entries()) row.setAttribute(marks.row, String(index));
    countRows(count, rows.length);
    frame.toggleAttribute(FIRST_PAGE_ATTR, rows.length > TABLE_PAGE_SIZE);
  }
}

const OPAQUE_SLOTS = [marks.bar, marks.pager, marks.headerControls, marks.projected, marks.colgroup]
  .map((mark) => `[${marks.frame}] [${mark}]`)
  .join(", ");

export function opaqueFrameControls(
  element: HTMLElement,
  outlets: Map<HTMLElement, PaintOutlet>
): void {
  for (const control of element.querySelectorAll<HTMLElement>(OPAQUE_SLOTS)) {
    outlets.set(control, { opaque: true });
  }
}

function keepFrameControls(
  frame: HTMLElement,
  previous: TableFrameHost,
  swapped: Map<HTMLElement, HTMLElement> | undefined
): void {
  const carry = (fresh: HTMLElement, kept: HTMLElement): void => {
    if (kept === fresh || kept.isConnected) return;
    fresh.replaceWith(kept);
    swapped?.set(fresh, kept);
  };
  carry(slot(frame, marks.bar), previous.bar);
  carry(slot(frame, marks.pager), previous.pager);
  const header = slot<HTMLTableSectionElement>(frame, marks.content).firstElementChild;
  for (const [index, cell] of Array.from(header?.children ?? []).entries()) {
    const prior = previous.headers[index];
    if (prior !== undefined && cell instanceof HTMLTableCellElement) {
      carry(slot(cell, marks.headerControls), slot(prior.cell, marks.headerControls));
    }
  }
}

function postHost(
  frame: HTMLElement,
  node: ProseMirrorNode,
  index: number,
  key: number,
  revision: number,
  stateKey: string,
  views: MarkdownTableViews
): TableFrameHost {
  const contentDOM = slot<HTMLTableSectionElement>(frame, marks.content);
  const projected = slot<HTMLTableSectionElement>(frame, marks.projected);
  const scrollBox = slot(frame, marks.scroll);
  const table = scrollBox.querySelector<HTMLTableElement>(":scope > table");
  const resting = slot(frame, marks.resting);
  const search = resting.querySelector<HTMLButtonElement>(":scope > button");
  if (table === null || search === null) throw new Error("Incomplete painted table frame");
  countRows(slot(resting, marks.count), Math.max(0, node.childCount - 1));
  const headers = Array.from(contentDOM.firstElementChild?.children ?? []).flatMap(
    (cell, column) => {
      if (!(cell instanceof HTMLTableCellElement)) return [];
      const sort = slot<HTMLButtonElement>(cell, marks.sort);
      const name = node.firstChild?.maybeChild(column)?.textContent.trim();
      sort.setAttribute("aria-label", name ? `Sort by ${name}` : "Sort column");
      return [
        { cell, filters: slot(cell, marks.filterSlot), resize: slot(cell, marks.resize), sort },
      ];
    }
  );
  const host: TableFrameHost = {
    bar: slot(frame, marks.bar),
    colgroup: slot<HTMLTableColElement>(frame, marks.colgroup),
    columns: slot(resting, marks.columns),
    columnsButton: slot<HTMLButtonElement>(resting, marks.columnsButton),
    contentDOM,
    editable: false,
    frame,
    headers,
    index,
    key,
    node,
    pageSize: TABLE_PAGE_SIZE,
    pager: slot(frame, marks.pager),
    projected,
    resting,
    revision,
    scrollBox,
    search,
    table,
    measureColumns: () => measureColumns(host),
    readPaging() {
      const paged = node.childCount > TABLE_PAGE_SIZE + 1 && !views.read(stateKey).allRows;
      frame.toggleAttribute(FIRST_PAGE_ATTR, paged);
    },
    setWidths(next) {
      applyWidths(host, next);
    },
    showRows(rows) {
      projected.replaceChildren(...(rows === null ? [] : [rows]));
      projected.hidden = rows === null;
      frame.toggleAttribute(marks.active, rows !== null);
    },
  };
  host.readPaging();
  return host;
}

function* matchingTables(
  element: ParentNode,
  parsed: ProseMirrorNode,
  tableKey: string,
  previous: readonly PostTableEntry[]
) {
  const frames = element.querySelectorAll<HTMLElement>(`[${marks.frame}][${marks.node}]`);
  if (frames.length === 0) return;
  const nodes = tableNodesOf(parsed);
  const priorByKey = new Map(previous.map((entry) => [entry.stateKey, entry.frame] as const));
  for (const frame of frames) {
    const mark = frame.getAttribute(marks.node);
    const ordinal = mark === null || !/^\d+$/.test(mark) ? -1 : Number(mark);
    const node = nodes[ordinal];
    if (node === undefined) continue;
    const stateKey = `${tableKey}:${ordinal}`;
    const prior = priorByKey.get(stateKey);
    yield { frame, node, ordinal, stateKey, prior };
  }
}

function carryTableHints(
  table: HTMLTableElement,
  node: ProseMirrorNode,
  prior: TableFrameHost | undefined
): void {
  const oldHeader = prior?.node.firstChild;
  if (
    prior !== undefined &&
    oldHeader != null &&
    node.childCount > TABLE_PAGE_SIZE + 1 &&
    node.firstChild?.eq(oldHeader)
  ) {
    carryColumnHints(prior.table, table);
  }
}

export function stagePostTableHints(
  element: HTMLElement,
  parsed: ProseMirrorNode,
  tableKey: string,
  previous: readonly PostTableEntry[]
): void {
  for (const { frame, node, prior } of matchingTables(element, parsed, tableKey, previous)) {
    const table = slot(frame, marks.scroll).querySelector<HTMLTableElement>(":scope > table");
    if (table !== null) carryTableHints(table, node, prior);
  }
}

export function postTableHosts(
  element: HTMLElement,
  parsed: ProseMirrorNode,
  tableKey: string,
  views: MarkdownTableViews,
  previous: readonly PostTableEntry[] = NO_TABLES,
  swapped?: Map<HTMLElement, HTMLElement>
): readonly PostTableEntry[] {
  const revision = ++tablePaints;
  const hosts: PostTableEntry[] = [];
  for (const { frame, node, ordinal, stateKey, prior } of matchingTables(
    element,
    parsed,
    tableKey,
    previous
  )) {
    if (prior !== undefined) keepFrameControls(frame, prior, swapped);
    const host = postHost(
      frame,
      node,
      ordinal,
      prior?.key ?? nextKey++,
      prior?.frame === frame ? prior.revision : revision,
      stateKey,
      views
    );
    carryTableHints(host.table, node, prior);
    releaseColumnHints(host.table);
    hosts.push({ frame: host, stateKey });
  }
  return hosts.length === 0 ? NO_TABLES : hosts;
}
