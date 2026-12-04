import {
  collapsedText,
  linkReads,
  markdownTableColumns,
  type ParsedMarkdownTable,
  textReads,
} from "./markdown-table-cells";
import type { MarkdownTableFrameHost } from "./markdown-table-frame-host";
import { TABLE_SCROLL_ATTR } from "./table-scroll-label";

/**
 * The frame of a Markdown table a post paints (`MarkdownBody`): the painted `<table>` rebuilt into
 * the frame's DOM, which the editor's node views build for a document too, and the frame host
 * over it. A post takes no edits, so its frame shows the rows a view keeps by moving its own
 * painted rows, and its projected body stays empty.
 */

/** The block elements a header's text may hold, each of which ends a run of words. */
const BLOCKS: Readonly<Record<string, true>> = { div: true, li: true, ol: true, p: true, ul: true };

/** An element of `document`, with its class and attributes. */
function elementOf<K extends keyof HTMLElementTagNameMap>(
  document: Document,
  tag: K,
  className: string,
  attributes: Readonly<Record<string, string>>
): HTMLElementTagNameMap[K] {
  const element = document.createElement(tag);
  if (className !== "") element.className = className;
  for (const [name, value] of Object.entries(attributes)) element.setAttribute(name, value);
  return element;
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
 * with the text slot (the cell's own content), the controls slot and the resize slot. Each body
 * row is marked with its place among the body rows (`data-markdown-table-row`), so a copy of a
 * sorted table knows each row it reads. The painted cells and their content are the same
 * elements, so a reference drawn in one keeps its portal. Answers the frame.
 */
export function frameTableElement(table: HTMLTableElement): HTMLElement {
  const document = table.ownerDocument;
  const frame = elementOf(document, "div", "dispatch-table-frame", {
    "data-markdown-table-active": "false",
    "data-markdown-table-frame": "",
  });
  const bar = elementOf(document, "div", "dispatch-table-bar not-prose", {
    contenteditable: "false",
    "data-markdown-table-bar": "",
  });
  const scrollBox = elementOf(document, "div", "dispatch-table-scroll", {
    [TABLE_SCROLL_ATTR]: "",
  });
  table.replaceWith(frame);
  frame.append(bar, scrollBox);
  scrollBox.append(table);
  table.classList.add("dispatch-markdown-table");

  let content = childrenNamed<HTMLTableSectionElement>(table, "tbody")[0];
  if (content === undefined) {
    content = document.createElement("tbody");
    table.append(content);
  }
  content.setAttribute("data-markdown-table-content", "");
  table.insertBefore(
    elementOf(document, "colgroup", "", { "data-markdown-table-colgroup": "" }),
    table.firstChild
  );
  const projected = elementOf(document, "tbody", "dispatch-table-projected", {
    contenteditable: "false",
    "data-markdown-table-projected": "",
  });
  projected.hidden = true;
  table.append(projected);

  const [header, ...body] = childrenNamed<HTMLTableRowElement>(content, "tr");
  for (const cell of childrenNamed<HTMLTableCellElement>(header, "th", "td")) {
    cell.setAttribute("data-markdown-table-header", "");
    const inner = elementOf(document, "div", "dispatch-table-header-inner", {});
    const text = elementOf(document, "div", "dispatch-table-header-text", {
      "data-markdown-table-header-text": "",
    });
    text.append(...cell.childNodes);
    inner.append(
      text,
      elementOf(document, "span", "dispatch-table-header-controls not-prose", {
        contenteditable: "false",
        "data-markdown-table-header-controls": "",
      })
    );
    cell.replaceChildren(
      inner,
      elementOf(document, "span", "dispatch-table-header-resize not-prose", {
        contenteditable: "false",
        "data-markdown-table-header-resize": "",
      })
    );
  }
  body.forEach((row, index) => {
    row.setAttribute("data-markdown-table-row", String(index));
  });
  return frame;
}

/** The text of a painted header's text slot, read as `cellText` reads the header's node: a link
 *  as `linkReads` reads it, a bare address outside code as `textReads` reads it, a line break or
 *  the end of a block a space, whitespace collapsed and trimmed. */
function paintedText(slot: Element): string {
  let text = "";
  const read = (parent: Node, code: boolean): void => {
    for (const node of parent.childNodes) {
      if (node.nodeType === node.TEXT_NODE) {
        const words = node.nodeValue ?? "";
        text += code ? words : textReads(words);
        continue;
      }
      if (!(node instanceof Element)) continue;
      const tag = node.localName;
      if (tag === "a" && node.hasAttribute("href")) {
        text += linkReads(node.getAttribute("href"), node.textContent ?? "");
      } else if (tag === "br") {
        text += " ";
      } else {
        read(node, code || tag === "code");
        if (BLOCKS[tag] === true) text += " ";
      }
    }
  };
  read(slot, false);
  return collapsedText(text);
}

/** What a painted table's frame host needs besides its DOM. */
export interface DomTableFrameOptions {
  readonly id: string;
  readonly stateKey: string;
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
 * The frame host of a painted table that `frameTableElement` framed. Its columns are read from the
 * header cells as painted (`paintedText`), with the keys the table node gives them. `showRows`
 * moves the painted rows of the content body into the order shown, and hides the others after
 * them; `null` puts every row back, in the order of the document. A row moved keeps its elements,
 * so a reference portal in it stays. A post takes no edits, so `setActive` does nothing.
 */
export function domTableFrameHost(
  frame: HTMLElement,
  { id, ownsScrollStop, readTable, revision, stateKey }: DomTableFrameOptions
): MarkdownTableFrameHost {
  const scrollBox = partOf<HTMLElement>(frame, `[${TABLE_SCROLL_ATTR}]`);
  const content = partOf<HTMLTableSectionElement>(frame, "tbody[data-markdown-table-content]");
  const [header, ...body] = childrenNamed<HTMLTableRowElement>(content, "tr");
  const headers = childrenNamed<HTMLTableCellElement>(header, "th", "td").map((cell) => ({
    cell,
    controls: partOf<HTMLElement>(cell, "[data-markdown-table-header-controls]"),
    resize: partOf<HTMLElement>(cell, "[data-markdown-table-header-resize]"),
  }));
  return {
    bar: partOf<HTMLElement>(frame, "[data-markdown-table-bar]"),
    colgroup: partOf<HTMLTableColElement>(frame, "colgroup[data-markdown-table-colgroup]"),
    columns: markdownTableColumns(
      headers.map(({ cell }) =>
        paintedText(cell.querySelector("[data-markdown-table-header-text]") ?? cell)
      )
    ),
    frame,
    headers,
    id,
    ownsScrollStop,
    readTable,
    revision,
    rowCount: body.length,
    scrollBox,
    setActive: () => {},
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
