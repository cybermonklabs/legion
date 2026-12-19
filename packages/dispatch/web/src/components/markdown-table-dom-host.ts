import type {
  DOMSerializer,
  ProseMirrorNode,
  RenderSpecWithAttrs,
} from "@legion/proof-editor/display";
import { frameHeaderCell, frameParts, tableParts } from "@legion/proof-editor/table-frame-dom";
import { TABLE_FRAME_MARKS } from "@legion/proof-editor/table-frame-marks";

import type { PaintOutlet } from "../features/refs/reconcile-markdown";
import type { MarkdownTableColumn, ParsedMarkdownTable } from "./markdown-table-cells";
import type { MarkdownTableFrameHost } from "./markdown-table-frame-host";

/**
 * The frame of a Markdown table a post paints (`MarkdownBody`): the painted `<table>` rebuilt into
 * the frame's DOM, which the editor's node views build for a document too, from the same parts
 * (`@legion/proof-editor/table-frame-dom`), and the frame host over it. A post takes no edits, so
 * its frame shows the rows a view keeps by moving its own painted rows, and its projected body
 * stays empty.
 */

/** The table nodes of `parsed`, in the order of the document: the n-th is the table a post keeps
 *  the view of under `${tableKey}:${n}` (`useRenderedMarkdown`). A table stands in no textblock
 *  and holds no table, so the walk enters neither. */
export function tableNodesOf(parsed: ProseMirrorNode): ProseMirrorNode[] {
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

/**
 * `serializer`, writing on the element of each table node of `parsed` its place among them
 * (`TABLE_FRAME_MARKS.node`, `tableNodesOf`), read off the node itself and never off where the
 * element stands. The frame built over a table takes the mark (`frameTableElement`), so a frame is
 * paired with its node by it alone, and a table the document does not hold carries none. The
 * places are counted at the first table, so a paint of no table walks nothing.
 */
export function serializerMarkingTables(
  serializer: DOMSerializer,
  parsed: ProseMirrorNode
): DOMSerializer {
  const toDOM = serializer.nodes.table;
  if (toDOM === undefined) return serializer;
  // The class is read off the serializer, so this module names prosemirror-model's classes as
  // types alone and loads none of the library (`markdown-serializer.ts` says why).
  const Serializer = serializer.constructor as typeof DOMSerializer;
  const renderSpec = Serializer.renderSpec as RenderSpecWithAttrs;
  let places: Map<ProseMirrorNode, number> | undefined;
  return new Serializer(
    {
      ...serializer.nodes,
      table: (node) => {
        places ??= new Map(tableNodesOf(parsed).map((table, place) => [table, place]));
        const place = places.get(node);
        if (place === undefined) return toDOM(node);
        const drawn = renderSpec(document, toDOM(node), null, node.attrs);
        drawn.dom.setAttribute(TABLE_FRAME_MARKS.node, String(place));
        return drawn;
      },
    },
    serializer.marks
  );
}

/** The child elements of `parent` named by `tags`, in order: what the table DOM's own collections
 *  (`rows`, `cells`) hold, which happy-dom, the unit tests' DOM, does not give. */
function childrenNamed<E extends Element>(parent: Element | undefined, ...tags: string[]): E[] {
  return [...(parent?.children ?? [])].filter((child): child is E =>
    tags.includes(child.localName)
  );
}

/**
 * Rebuilds a painted table (the engine's DOM: `table > tbody > tr > th|td > p`) into the frame's
 * DOM, in place: the frame, its bar, the scroll box around the table, a `<colgroup>`, the painted
 * `<tbody>` as the content body, an empty projected body, and in each header cell its inner box
 * with the text slot (the cell's own content), the controls slot and the resize slot. The mark of
 * the table's node (`serializerMarkingTables`) moves from the table to the frame. Each body row is
 * marked with its place among the body rows (`TABLE_FRAME_MARKS.row`), so a copy of a sorted
 * table knows each row it reads. The painted cells and their content are the same elements, so a
 * reference drawn in one keeps its portal. Answers the frame.
 */
export function frameTableElement(table: HTMLTableElement): HTMLElement {
  const document = table.ownerDocument;
  const { frame, scrollBox } = frameParts(document);
  table.replaceWith(frame);
  scrollBox.append(table);
  const node = table.getAttribute(TABLE_FRAME_MARKS.node);
  if (node !== null) {
    table.removeAttribute(TABLE_FRAME_MARKS.node);
    frame.setAttribute(TABLE_FRAME_MARKS.node, node);
  }

  let content = childrenNamed<HTMLTableSectionElement>(table, "tbody")[0];
  if (content === undefined) {
    content = document.createElement("tbody");
    table.append(content);
  }
  content.setAttribute(TABLE_FRAME_MARKS.content, "");
  const { colgroup, projected } = tableParts(document);
  table.insertBefore(colgroup, table.firstChild);
  table.append(projected);

  const [header, ...body] = childrenNamed<HTMLTableRowElement>(content, "tr");
  for (const cell of childrenNamed<HTMLTableCellElement>(header, "th", "td")) {
    frameHeaderCell(cell);
  }
  body.forEach((row, index) => {
    row.setAttribute(TABLE_FRAME_MARKS.row, String(index));
  });
  return frame;
}

/** Marks the parts of each frame under `element` that the frame's controls write into
 *  (`MarkdownTableFrame.tsx`) opaque among a paint's `outlets`: the bar, the `<colgroup>` and each
 *  header's controls and resize slots. A paint that keeps its painted nodes (`useRenderedMarkdown`)
 *  then keeps each such part of a frame it keeps whole, and never compares or patches what the
 *  controls put in it. */
export function opaqueFrameControls(
  element: HTMLElement,
  outlets: Map<HTMLElement, PaintOutlet>
): void {
  const parts = element.querySelectorAll<HTMLElement>(
    [
      TABLE_FRAME_MARKS.bar,
      TABLE_FRAME_MARKS.colgroup,
      TABLE_FRAME_MARKS.headerControls,
      TABLE_FRAME_MARKS.headerResize,
    ]
      .map((mark) => `[${TABLE_FRAME_MARKS.frame}] [${mark}]`)
      .join(", ")
  );
  for (const part of parts) outlets.set(part, { opaque: true });
}

/** What a painted table's frame host needs besides its DOM. */
export interface DomTableFrameOptions {
  readonly id: string;
  readonly stateKey: string;
  /** The table node's columns (`readTableColumns`), keyed as its model keys them. */
  readonly columns: readonly MarkdownTableColumn[];
  readonly readTable: () => ParsedMarkdownTable;
  readonly revision: number;
  readonly ownsScrollStop: boolean;
}

/** The element of `frame` that `selector` finds, which a frame built by `frameTableElement`
 *  always holds. */
function partOf<E extends Element>(frame: HTMLElement, selector: string): E {
  const part = frame.querySelector<E>(selector);
  if (part === null) throw new Error(`A Markdown table frame holds no ${selector}`);
  return part;
}

/**
 * Moves the portal containers a previous paint's `previous` host held - its bar and each header's
 * controls and resize slots - into a freshly framed `frame` in place of the empty ones
 * `frameTableElement` built, where each old slot has left the page (not still held in a frame
 * kept by a preserving paint). So every `createPortal` in `MarkdownTableFrame` keeps its
 * container across a repaint, and nothing mounts again. Records each `replaced → kept` swap in
 * `swapped` when given, so a preserving paint's outlet map stays current.
 */
export function keepFrameControls(
  frame: HTMLElement,
  previous: MarkdownTableFrameHost,
  swapped?: Map<HTMLElement, HTMLElement>
): void {
  const carry = (fresh: HTMLElement, kept: HTMLElement): void => {
    if (kept === fresh || kept.isConnected) return;
    fresh.replaceWith(kept);
    swapped?.set(fresh, kept);
  };
  carry(partOf<HTMLElement>(frame, `[${TABLE_FRAME_MARKS.bar}]`), previous.bar);
  const content = partOf<HTMLTableSectionElement>(frame, `tbody[${TABLE_FRAME_MARKS.content}]`);
  const [header] = childrenNamed<HTMLTableRowElement>(content, "tr");
  const cells = childrenNamed<HTMLTableCellElement>(header, "th", "td");
  for (let index = 0; index < cells.length && index < previous.headers.length; index += 1) {
    const cell = cells[index];
    const prior = previous.headers[index];
    if (cell === undefined || prior === undefined) continue;
    carry(partOf<HTMLElement>(cell, `[${TABLE_FRAME_MARKS.headerControls}]`), prior.controls);
    carry(partOf<HTMLElement>(cell, `[${TABLE_FRAME_MARKS.headerResize}]`), prior.resize);
  }
}

/**
 * The frame host of a painted table that `frameTableElement` framed, with the columns its node
 * gives (`readTableColumns`), never read from the painted header: a worded Dispatch link is
 * painted with no `href`, so the words drawn are not what the model keys its column by.
 * `showRows` moves the painted rows of the content body into the order shown, and hides the
 * others after them; `null` puts every row back, in the order of the document. A row moved keeps
 * its elements, so a reference portal in it stays. A post takes no edits, so it freezes nothing.
 */
export function domTableFrameHost(
  frame: HTMLElement,
  { columns, id, ownsScrollStop, readTable, revision, stateKey }: DomTableFrameOptions
): MarkdownTableFrameHost {
  const scrollBox = partOf<HTMLElement>(frame, `[${TABLE_FRAME_MARKS.scroll}]`);
  const content = partOf<HTMLTableSectionElement>(frame, `tbody[${TABLE_FRAME_MARKS.content}]`);
  const [header, ...body] = childrenNamed<HTMLTableRowElement>(content, "tr");
  const headers = childrenNamed<HTMLTableCellElement>(header, "th", "td").map((cell) => ({
    cell,
    controls: partOf<HTMLElement>(cell, `[${TABLE_FRAME_MARKS.headerControls}]`),
    resize: partOf<HTMLElement>(cell, `[${TABLE_FRAME_MARKS.headerResize}]`),
  }));
  return {
    bar: partOf<HTMLElement>(frame, `[${TABLE_FRAME_MARKS.bar}]`),
    colgroup: partOf<HTMLTableColElement>(frame, `colgroup[${TABLE_FRAME_MARKS.colgroup}]`),
    columns,
    frame,
    headers,
    id,
    ownsScrollStop,
    readTable,
    revision,
    rowCount: body.length,
    scrollBox,
    showRows: (order) => {
      const shown = new Set(order ?? body.keys());
      const rows = order === null ? body : order.flatMap((index) => body[index] ?? []);
      for (const [index, row] of body.entries()) row.hidden = !shown.has(index);
      content.append(...rows, ...body.filter((_, index) => !shown.has(index)));
    },
    stateKey,
    table: partOf<HTMLTableElement>(scrollBox, "table"),
    takesEdits: false,
  };
}

/**
 * Frames each table a block paint drew under `element` (`MarkdownBody`'s `finishBlock`). Only a
 * table marked by the serializer has a node to supply its frame's controls. Tables already held
 * by a frame must not acquire a second frame.
 */
export function frameTables(element: HTMLElement): void {
  for (const table of element.querySelectorAll("table")) {
    if (
      table.querySelector(":scope > tbody > tr") === null ||
      table.closest(`[${TABLE_FRAME_MARKS.frame}]`) !== null
    ) {
      continue;
    }
    if (table.hasAttribute(TABLE_FRAME_MARKS.node)) {
      frameTableElement(table);
    } else {
      console.error("Framing a painted table, it is no table node of the document painted", table);
    }
  }
}
