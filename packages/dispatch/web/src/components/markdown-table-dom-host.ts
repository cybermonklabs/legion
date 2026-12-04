import {
  FRAMED_TABLE_CLASS,
  frameHeaderCell,
  frameParts,
  TABLE_FRAME_MARKS,
  tableParts,
} from "@legion/proof-editor/table-frame-dom";

import type { MarkdownTableColumn, ParsedMarkdownTable } from "./markdown-table-cells";
import type { MarkdownTableFrameHost } from "./markdown-table-frame-host";

/**
 * The frame of a Markdown table a post paints (`MarkdownBody`): the painted `<table>` rebuilt into
 * the frame's DOM, which the editor's node views build for a document too, from the same parts
 * (`@legion/proof-editor/table-frame-dom`), and the frame host over it. A post takes no edits, so
 * its frame shows the rows a view keeps by moving its own painted rows, and its projected body
 * stays empty.
 */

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
 * with the text slot (the cell's own content), the controls slot and the resize slot. Each body
 * row is marked with its place among the body rows (`data-markdown-table-row`), so a copy of a
 * sorted table knows each row it reads. The painted cells and their content are the same
 * elements, so a reference drawn in one keeps its portal. Answers the frame.
 */
export function frameTableElement(table: HTMLTableElement): HTMLElement {
  const document = table.ownerDocument;
  const { frame, scrollBox } = frameParts(document);
  table.replaceWith(frame);
  scrollBox.append(table);
  table.classList.add(FRAMED_TABLE_CLASS);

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
    row.setAttribute("data-markdown-table-row", String(index));
  });
  return frame;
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
