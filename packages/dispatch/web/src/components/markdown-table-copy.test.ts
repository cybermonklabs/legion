import { beforeAll, expect, test } from "bun:test";
import { DOMSerializer, type ProseMirrorNode } from "@legion/proof-editor/testing";
import { render } from "@testing-library/react";
import { createElement } from "react";

import {
  loadedEngine,
  type MarkdownEngine,
  warmMarkdownRenderer,
} from "../features/refs/markdown-engine";
import { loadMarkdownTableModel, MarkdownTableFrames } from "./MarkdownTableFrame";
import { readMarkdownTable, readTableColumns } from "./markdown-table-cells";
import { copyFramedTables, markdownTableClipboard } from "./markdown-table-copy";
import { domTableFrameHost, frameTableElement } from "./markdown-table-dom-host";
import { createMarkdownTableModel } from "./markdown-table-model";
import {
  EMPTY_TABLE_VIEW,
  type MarkdownTableViewState,
  updateTableView,
} from "./markdown-table-state";

let engine: MarkdownEngine;

beforeAll(async () => {
  await Promise.all([warmMarkdownRenderer(), loadMarkdownTableModel()]);
  const ready = loadedEngine();
  if (ready === undefined) throw new Error("the Markdown engine did not load");
  engine = ready;
});

const SOURCE = [
  "| Name | Count | Notes |",
  "| :--- | ---: | :-: |",
  "| **Bold** one | 3 | a \\| b |",
  "| two | 1 | none |",
  "| three | 2 | [the spec](dispatch://INFRA-12/spec) |",
  "| four | 4 | [docs](https://example.com/docs) |",
].join("\n");

/** Sorted by Count from Z to A, and filtered to three names of four. */
const VIEW: MarkdownTableViewState = {
  ...EMPTY_TABLE_VIEW,
  filters: new Map([["Name", ["Bold one", "three", "four"]]]),
  sort: { column: "Count", desc: true },
};

/** The header and the three rows the view keeps, in its order, as GFM. */
const SHOWN_TEXT = [
  "| Name         | Count |                 Notes                |",
  "| :----------- | ----: | :----------------------------------: |",
  "| four         |     4 |   [docs](https://example.com/docs)   |",
  "| **Bold** one |     3 |                a \\| b                |",
  "| three        |     2 | [the spec](dispatch://INFRA-12/spec) |",
  "",
].join("\n");

const SHOWN_HTML =
  '<table><tbody><tr data-is-header="true"><th data-proof-text-align="left"><p>Name</p></th><th data-proof-text-align="right"><p>Count</p></th><th data-proof-text-align="center"><p>Notes</p></th></tr>' +
  '<tr><td data-proof-text-align="left"><p>four</p></td><td data-proof-text-align="right"><p>4</p></td><td data-proof-text-align="center"><p><a href="https://example.com/docs">docs</a></p></td></tr>' +
  '<tr><td data-proof-text-align="left"><p><strong>Bold</strong> one</p></td><td data-proof-text-align="right"><p>3</p></td><td data-proof-text-align="center"><p>a | b</p></td></tr>' +
  '<tr><td data-proof-text-align="left"><p>three</p></td><td data-proof-text-align="right"><p>2</p></td><td data-proof-text-align="center"><p><a data-dispatch-href="dispatch://INFRA-12/spec" href="dispatch://INFRA-12/spec">the spec</a></p></td></tr>' +
  "</tbody></table>";

/** The words the frame draws, none of which a copy may hold. */
const FRAME_WORDS = ["rows", "Columns", "Search and filter", "Sorted by", "▲", "▼", "↕"];

/** The document of `markdown` as the engine parses a post, and the table it holds. */
function sourceTable(markdown = SOURCE): {
  readonly doc: ProseMirrorNode;
  readonly table: ProseMirrorNode;
} {
  const doc = engine.parse(markdown, "space", "text");
  const blocks: ProseMirrorNode[] = [];
  doc?.forEach((child) => {
    blocks.push(child);
  });
  const table = blocks.find((block) => block.type.name === "table");
  if (doc === undefined || table === undefined) throw new Error("the source holds no table");
  return { doc, table };
}

function shownOrder(table: ProseMirrorNode): readonly number[] {
  return createMarkdownTableModel()({
    onFiltersChange: () => {},
    parsed: readMarkdownTable(table),
    view: VIEW,
  }).order;
}

/** `markdown` painted as a post, its table framed and drawn under `VIEW`. */
function framedPost(markdown = SOURCE) {
  const { doc, table } = sourceTable(markdown);
  const holder = document.createElement("div");
  holder.className = "dispatch-markdown";
  holder.append(engine.serializer.serializeFragment(doc.content, { document }));
  document.body.append(holder);
  const painted = holder.querySelector("table");
  if (painted === null) throw new Error("the engine painted no table");
  const frame = frameTableElement(painted);
  const stateKey = `copy-${crypto.randomUUID()}`;
  updateTableView(stateKey, () => VIEW);
  const host = domTableFrameHost(frame, {
    columns: readTableColumns(table),
    id: stateKey,
    ownsScrollStop: true,
    readTable: () => readMarkdownTable(table),
    revision: 0,
    stateKey,
  });
  const view = render(createElement(MarkdownTableFrames, { hosts: [host] }));
  return {
    done: () => {
      view.unmount();
      holder.remove();
      updateTableView(stateKey, () => EMPTY_TABLE_VIEW);
    },
    frame,
    holder,
    tables: [{ frame, order: shownOrder(table), readNode: () => table }],
  };
}

/** Selects `range` alone. */
function select(range: Range): void {
  const selection = document.getSelection();
  if (selection === null) throw new Error("the page has no selection");
  selection.removeAllRanges();
  selection.addRange(range);
}

function copyEvent(): ClipboardEvent {
  return new ClipboardEvent("copy", { cancelable: true, clipboardData: new DataTransfer() });
}

test("a sorted and filtered table copies its header and shown rows in their order, as GFM and HTML", () => {
  const { table } = sourceTable();
  const order = shownOrder(table);
  expect(order).toEqual([3, 0, 2]);

  const copied = markdownTableClipboard(table, order, engine, document);

  expect(copied.text).toBe(SHOWN_TEXT);
  expect(copied.html).toBe(SHOWN_HTML);
  for (const word of FRAME_WORDS) {
    expect(copied.text).not.toContain(word);
    expect(copied.html).not.toContain(word);
  }
});

/** A table whose links name a Dispatch reference in words of two marks, a `javascript:` target,
 *  and a second Dispatch reference. */
const LINKS_SOURCE = [
  "| Name | Link |",
  "| --- | --- |",
  "| one | [**the** spec](dispatch://INFRA-12/spec) |",
  "| two | [run](javascript:alert(1)) |",
  "| three | [the ask](dispatch://INFRA-12/ask/a1) |",
].join("\n");

/** The links of a clipboard's HTML, each by its words: its `href`, absent where it has none. */
function clipboardLinks(html: string): Record<string, string | null> {
  const holder = document.createElement("div");
  holder.innerHTML = html;
  return Object.fromEntries(
    [...holder.querySelectorAll("a")].map((link) => [link.textContent, link.getAttribute("href")])
  );
}

test("a link to a javascript: target gives no href on the clipboard, and a dispatch:// link keeps its own", () => {
  const { table } = sourceTable(LINKS_SOURCE);

  const copied = markdownTableClipboard(table, null, engine, document);

  // The engine's serializer gives the javascript: link an empty `href`, and no
  // `data-dispatch-href`, which the copy leaves alone; each Dispatch reference takes its link
  // mark's own target, the two-mark one among them, which the serializer draws as one element.
  expect(clipboardLinks(copied.html)).toEqual({
    run: "",
    "the ask": "dispatch://INFRA-12/ask/a1",
    "the spec": "dispatch://INFRA-12/spec",
  });
  expect(copied.html).not.toContain("javascript:");
});

test("a data-dispatch-href of javascript:alert(1) in the serialized HTML gives no href on the clipboard", () => {
  const { table } = sourceTable(
    ["| Name | Link |", "| --- | --- |", "| one | [run](javascript:alert(1)) |"].join("\n")
  );
  // A serializer that writes every link's target as its `data-dispatch-href`: the clipboard's
  // `href` is never read back from that attribute.
  const serializer = new DOMSerializer(engine.serializer.nodes, {
    ...engine.serializer.marks,
    link: (mark) => ["a", { "data-dispatch-href": String(mark.attrs.href), href: "" }],
  });

  const copied = markdownTableClipboard(table, null, { ...engine, serializer }, document);

  expect(copied.html).toContain('data-dispatch-href="javascript:alert(1)"');
  expect(clipboardLinks(copied.html)).toEqual({ run: null });
});

test("a copy of a framed post table, selected whole, writes the shown rows and no word of the frame", () => {
  const { done, frame, holder, tables } = framedPost();
  try {
    // The frame drew its words, and moved the painted rows into the order shown.
    expect(frame.textContent).toContain("Sorted by Count, Z to A");
    const whole = document.createRange();
    whole.selectNode(frame);
    select(whole);
    const event = copyEvent();

    expect(copyFramedTables(event, tables, engine)).toBe(true);
    expect(event.defaultPrevented).toBe(true);
    expect(event.clipboardData?.getData("text/plain")).toBe(SHOWN_TEXT);
    expect(event.clipboardData?.getData("text/html")).toBe(SHOWN_HTML);

    // A selection inside one cell is the browser's to copy as the text it is.
    const words = frame.querySelector("td p")?.firstChild;
    if (words === null || words === undefined) throw new Error("the table has no cell text");
    const inCell = document.createRange();
    inCell.setStart(words, 0);
    inCell.setEnd(words, 2);
    select(inCell);
    const cellCopy = copyEvent();
    expect(copyFramedTables(cellCopy, tables, engine)).toBe(false);
    expect(cellCopy.defaultPrevented).toBe(false);

    // A text field's copy is its own.
    const field = document.createElement("input");
    holder.append(field);
    select(whole);
    const fieldCopy = copyEvent();
    field.dispatchEvent(fieldCopy);
    expect(copyFramedTables(fieldCopy, tables, engine)).toBe(false);
  } finally {
    done();
  }
});

test("a copy that reaches past a framed table keeps the words around it, with the shown table in its place", () => {
  const { done, holder, tables } = framedPost(`Before words.\n\n${SOURCE}\n\nAfter words.`);
  try {
    const paragraphs = holder.querySelectorAll(":scope > p");
    const before = paragraphs[0]?.firstChild;
    const after = paragraphs[1]?.firstChild;
    if (before === null || before === undefined || after === null || after === undefined) {
      throw new Error("the post has no words around its table");
    }
    const range = document.createRange();
    range.setStart(before, 0);
    range.setEnd(after, "After words.".length);
    select(range);
    const event = copyEvent();

    expect(copyFramedTables(event, tables, engine)).toBe(true);
    // The text is what the browser renders of the copy (`renderedText`), whose blank lines between
    // blocks are the engine's to draw: each line of the words and of the table's Markdown stands
    // whole, in order.
    expect(event.clipboardData?.getData("text/plain").split(/\n+/)).toEqual([
      "Before words.",
      ...SHOWN_TEXT.trimEnd().split("\n"),
      "After words.",
    ]);
    expect(event.clipboardData?.getData("text/html")).toBe(
      `<p>Before words.</p>${SHOWN_HTML}<p>After words.</p>`
    );
  } finally {
    done();
  }
});
