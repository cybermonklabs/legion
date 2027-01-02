import { beforeAll, expect, test } from "bun:test";
import type { EditorView } from "@legion/proof-editor";
import { AllSelection, CellSelection, TextSelection, Y } from "@legion/proof-editor/testing";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement } from "react";
import { layOutScrollBox } from "../../__tests__/scroll-box";
import { markdownTableModelsBuilt } from "../../components/markdown-table-model";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { createDoc, createEditor } from "./editor";
import {
  EditorTableControls,
  type EditorTables,
  loadEditorTableFrames,
  useEditorTableFrames,
} from "./editor-table-frames";
import { blockOffsets } from "./marks";
import { compiledBlockSchema } from "./schema";

const TABLE = "| Item | Status |\n| --- | --- |\n| 10 | Hold |\n| 9 | Ready |";
const LONG_TABLE = [
  "| Milestone | Status |",
  "| --- | --- |",
  ...Array.from({ length: 144 }, (_, index) => `| Checkpoint ${index + 1} | Pending |`),
].join("\n");
const FIRST_PAGE = "data-markdown-table-first-page";

function press(view: EditorView, init: KeyboardEventInit): void {
  act(() => {
    view.dom.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init })
    );
  });
}

function endOfRow(view: EditorView, row: number): number {
  const table = view.state.doc.child(0);
  let at = 1;
  for (let index = 0; index < row; index += 1) at += table.child(index).nodeSize;
  return at + table.child(row).nodeSize;
}

function caretAt(view: EditorView, pos: number): void {
  act(() => {
    view.dispatch(view.state.tr.setSelection(TextSelection.near(view.state.doc.resolve(pos), -1)));
  });
}

function cellAt(view: EditorView, row: number, column: number): number {
  const table = view.state.doc.child(0);
  let at = 1;
  for (let index = 0; index < row; index += 1) at += table.child(index).nodeSize;
  at += 1;
  for (let index = 0; index < column; index += 1) at += table.child(row).child(index).nodeSize;
  return at;
}

function clip(view: EditorView, type: "copy" | "cut", range: Range) {
  const selection = view.dom.ownerDocument.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  const clipboardData = new DataTransfer();
  act(() => {
    view.dom.dispatchEvent(
      new ClipboardEvent(type, { bubbles: true, cancelable: true, clipboardData })
    );
  });
  return clipboardData.getData("text/plain");
}

function cellsOfRow(view: EditorView, row: number): Range {
  const range = view.dom.ownerDocument.createRange();
  const first = view.nodeDOM(cellAt(view, row, 0));
  const last = view.nodeDOM(cellAt(view, row, 1));
  if (first === null || last === null) throw new Error(`Expected the cells of row ${row}`);
  range.setStart(first, 0);
  range.setEnd(last, last.childNodes.length);
  return range;
}

function selectCellsOfRow(view: EditorView, row: number): Range {
  act(() => {
    const { doc } = view.state;
    view.dispatch(
      view.state.tr.setSelection(
        CellSelection.create(doc, cellAt(view, row, 0), cellAt(view, row, 1))
      )
    );
  });
  return cellsOfRow(view, row);
}

beforeAll(async () => {
  await loadEditorTableFrames();
});

async function mountTables(
  markdown: string,
  { stable = true, undo = "shared" }: { stable?: boolean; undo?: "local" | "shared" } = {}
) {
  let tableOptions: Parameters<typeof createEditor>[1]["tableFrames"];
  let tableState: EditorTables | undefined;
  function Controls() {
    const { openTableFrames, tables } = useEditorTableFrames("checklist", undefined, stable);
    tableOptions ??= openTableFrames();
    tableState = tables;
    return createElement(EditorTableControls, { tables });
  }
  const react = render(createElement(Controls));
  const root = document.body.appendChild(document.createElement("div"));
  const documentModel = await createDoc();
  const editor = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    tableFrames: tableOptions,
    undo,
    user: { color: "#f59e0b", name: "alice" },
    watchPicture: () => () => {},
    ydoc: documentModel,
  });
  await act(async () => {
    editor.setMarkdown(markdown);
    editor.reveal();
  });
  await act(async () => {
    await loadEditorTableFrames();
  });
  return {
    documentModel,
    editor,
    frames: Array.from(root.querySelectorAll<HTMLElement>("[data-markdown-table-frame]")),
    tableHost() {
      const host = tableState?.reports.read()[0]?.frame;
      if (host === undefined) throw new Error("Expected the document table host");
      return host;
    },
    tableViews() {
      if (tableState === undefined) throw new Error("Expected the document table state");
      return tableState.views;
    },
    async cleanUp() {
      react.unmount();
      await editor.destroy();
      documentModel.destroy();
      root.remove();
    },
  };
}

test("twenty document tables build a model only for the table the reader uses", async () => {
  const before = markdownTableModelsBuilt();
  const { cleanUp, frames } = await mountTables(
    Array.from({ length: 20 }, () => TABLE).join("\n\n")
  );
  const reader = userEvent.setup();
  try {
    expect(frames).toHaveLength(20);
    for (const frame of frames) within(frame).getByRole("button", { name: "Search and filter" });
    expect(markdownTableModelsBuilt() - before).toBe(0);
    await reader.click(within(frames[0]).getByRole("button", { name: "Sort by Item" }));
    await waitFor(() => {
      expect(frames[0].querySelector("th[aria-sort]")?.getAttribute("aria-sort")).toBe("ascending");
    });
    expect(markdownTableModelsBuilt() - before).toBe(1);
    expect(frames[0].querySelector("[data-markdown-table-projected] td")?.textContent).toBe("9");
    await reader.click(within(frames[1]).getByRole("button", { name: "Search and filter" }));
    await within(frames[1]).findByRole("searchbox", { name: "Search this table" });
    expect(markdownTableModelsBuilt() - before).toBe(2);
  } finally {
    await cleanUp();
  }
});

test("a column drag previews each move and notifies the table store once on release", async () => {
  const { cleanUp, documentModel, editor, frames, tableViews } = await mountTables(TABLE);
  const before = editor.view.state.doc;
  let updates = 0;
  documentModel.on("update", () => {
    updates += 1;
  });
  let notifications = 0;
  const unsubscribe = tableViews().subscribe(() => {
    notifications += 1;
  });
  const modelsBefore = markdownTableModelsBuilt();
  try {
    const [frame] = frames;
    const cells = frame.querySelectorAll("th");
    expect(cells).toHaveLength(2);
    let layoutReads = 0;
    cells[0].getBoundingClientRect = () => {
      layoutReads += 1;
      return new DOMRect(0, 0, 144, 24);
    };
    cells[1].getBoundingClientRect = () => {
      layoutReads += 1;
      return new DOMRect(144, 0, 96, 24);
    };
    const edge = cells[0].querySelector("[data-markdown-table-resize]");
    expect(edge).not.toBeNull();
    const pointer = { bubbles: true, cancelable: true, pointerId: 1, pointerType: "mouse" };
    const send = (type: string, x: number, buttons = 1) => {
      edge?.dispatchEvent(new PointerEvent(type, { ...pointer, buttons, clientX: x }));
    };
    await act(async () => {
      send("pointerdown", 144);
      const initialLayoutReads = layoutReads;
      expect(initialLayoutReads).toBeGreaterThan(0);
      for (const x of [184, 224]) {
        send("pointermove", x);
        expect(Array.from(frame.querySelectorAll("col"), (column) => column.style.width)).toEqual([
          `${x}px`,
          "96px",
        ]);
      }
      expect(layoutReads).toBe(initialLayoutReads);
      expect(notifications).toBe(0);
      send("pointermove", 144);
      expect(frame.querySelectorAll("col")).toHaveLength(0);
      send("pointerup", 144, 0);
      expect(notifications).toBe(0);
      send("pointerdown", 144);
      send("pointermove", 224);
      send("pointerup", 224, 0);
    });
    expect(Array.from(frame.querySelectorAll("col"), (column) => column.style.width)).toEqual([
      "224px",
      "96px",
    ]);
    expect(notifications).toBe(1);
    expect(markdownTableModelsBuilt() - modelsBefore).toBe(0);
    expect(editor.view.state.doc.eq(before)).toBe(true);
    expect(updates).toBe(0);
  } finally {
    unsubscribe();
    await cleanUp();
  }
});

test("an editor drag interrupted by a detached header releases only its own pointer", async () => {
  const { cleanUp, tableHost, tableViews } = await mountTables(TABLE);
  try {
    const host = tableHost();
    const [{ cell, resize: edge }, { resize: otherEdge }] = host.headers;
    cell.getBoundingClientRect = () => new DOMRect(0, 0, 144, 24);
    host.headers[1].cell.getBoundingClientRect = () => new DOMRect(144, 0, 96, 24);
    const pointer = { bubbles: true, cancelable: true, pointerId: 1, pointerType: "mouse" };
    await act(async () => {
      edge.dispatchEvent(new PointerEvent("pointerdown", { ...pointer, buttons: 1, clientX: 144 }));
      edge.dispatchEvent(new PointerEvent("pointermove", { ...pointer, buttons: 1, clientX: 224 }));
      const document = edge.ownerDocument;
      document.dispatchEvent(new PointerEvent("lostpointercapture", { ...pointer, pointerId: 2 }));
      expect(edge.hasAttribute("data-resizing")).toBe(true);
      cell.remove();
      document.dispatchEvent(new PointerEvent("lostpointercapture", pointer));
      expect(edge.hasAttribute("data-resizing")).toBe(false);
      expect(host.colgroup.childElementCount).toBe(0);
      host.contentDOM.firstElementChild?.prepend(cell);
      otherEdge.dispatchEvent(
        new PointerEvent("pointerdown", { ...pointer, pointerId: 2, buttons: 1, clientX: 240 })
      );
      expect(otherEdge.hasAttribute("data-resizing")).toBe(true);
      otherEdge.dispatchEvent(new PointerEvent("pointercancel", { ...pointer, pointerId: 2 }));
    });
    expect(tableViews().revision()).toBe(0);
  } finally {
    await cleanUp();
  }
});

test("a frozen document table's controls and refused transactions send no shared update", async () => {
  const { cleanUp, documentModel, editor, frames } = await mountTables(TABLE);
  const doc = editor.view.state.doc;
  let updates = 0;
  documentModel.on("update", () => (updates += 1));
  const reader = userEvent.setup();
  try {
    expect(frames).toHaveLength(1);
    const controls = within(frames[0]);
    await reader.click(controls.getByRole("button", { name: "Sort by Item" }));
    await controls.findByRole("button", { name: "Sorted by Item, A to Z" });
    await reader.click(controls.getByRole("button", { name: "Search and filter" }));
    const input = await controls.findByRole("searchbox", { name: "Search this table" });
    await reader.type(input, "ready!");
    await reader.keyboard("{Backspace}");
    expect(frames[0].querySelector("[data-markdown-table-projected] td")?.textContent).toBe("9");
    const { view } = editor;
    const table = view.state.doc.firstChild;
    if (table === null) throw new Error("Expected the original document table");
    act(() => view.dispatch(view.state.tr.delete(0, table.nodeSize)));
    expect(view.state.doc.eq(doc)).toBe(true);
    await reader.click(controls.getByRole("button", { name: /^Clear$/ }));
    await reader.click(controls.getByRole("button", { name: /^Close$/ }));
    expect(view.state.doc.eq(doc)).toBe(true);
    expect(updates).toBe(0);
    act(() => view.dispatch(view.state.tr.delete(0, table.nodeSize)));
    expect(view.state.doc.eq(doc)).toBe(false);
    expect(updates).toBeGreaterThan(0);
  } finally {
    await cleanUp();
  }
});

test("a writable table's scroll box takes no focus from the editor", async () => {
  const { cleanUp, editor, frames } = await mountTables(TABLE);
  try {
    expect(editor.view.editable).toBe(true);
    const box = frames[0]?.querySelector("[data-markdown-table-scroll]");
    expect(box).not.toBeNull();
    expect(box?.hasAttribute("tabindex")).toBe(false);
  } finally {
    await cleanUp();
  }
});

function watchSizes() {
  const win = document.defaultView as Window & { ResizeObserver: typeof ResizeObserver };
  const originals = [globalThis.ResizeObserver, win.ResizeObserver] as const;
  const observers = new Set<Sizes>();
  class Sizes {
    readonly targets = new Set<Element>();
    readonly callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) {
      this.callback = callback;
      observers.add(this);
    }
    observe(target: Element): void {
      this.targets.add(target);
    }
    unobserve(target: Element): void {
      this.targets.delete(target);
    }
    disconnect(): void {
      observers.delete(this);
    }
  }
  const stub = Sizes as unknown as typeof ResizeObserver;
  globalThis.ResizeObserver = stub;
  win.ResizeObserver = stub;
  return {
    resize(target: Element): void {
      act(() => {
        for (const observer of observers) {
          if (!observer.targets.has(target)) continue;
          const entry = { target } as ResizeObserverEntry;
          observer.callback([entry], observer as unknown as ResizeObserver);
        }
      });
    },
    restore(): void {
      [globalThis.ResizeObserver, win.ResizeObserver] = originals;
    },
  };
}

test("a writable table that scrolls sideways names its scroll box and adds no Tab stop", async () => {
  const sizes = watchSizes();
  const { cleanUp, editor, frames } = await mountTables(TABLE);
  try {
    const box = frames[0]?.querySelector<HTMLElement>("[data-markdown-table-scroll]");
    if (box == null) throw new Error("Expected the table's scroll box");
    const { view } = editor;
    expect(view.editable).toBe(true);
    const size = { client: 300, scroll: 900 };
    layOutScrollBox(box, size);
    sizes.resize(box);
    expect(box.getAttribute("role")).toBe("region");
    expect(box.getAttribute("aria-label")).toBe(SCROLLER_LABELS.table);
    expect(box.hasAttribute("tabindex")).toBe(false);
    const editable = (value: boolean) => act(() => view.setProps({ editable: () => value }));
    editable(false);
    expect(box.getAttribute("tabindex")).toBe("0");
    editable(true);
    expect(box.hasAttribute("tabindex")).toBe(false);
    expect(box.getAttribute("aria-label")).toBe(SCROLLER_LABELS.table);
    size.scroll = 300;
    sizes.resize(box);
    expect(box.hasAttribute("role")).toBe(false);
    expect(box.hasAttribute("aria-label")).toBe(false);
  } finally {
    await cleanUp();
    sizes.restore();
  }
});

test("a long writable table opens on its first page of 50 rows and builds no model", async () => {
  const before = markdownTableModelsBuilt();
  const { cleanUp, editor, frames } = await mountTables(LONG_TABLE);
  const reader = userEvent.setup();
  try {
    expect(editor.view.editable).toBe(true);
    expect(frames).toHaveLength(1);
    const [frame] = frames;
    const controls = within(frame);
    expect(frame.hasAttribute("data-markdown-table-first-page")).toBe(true);
    await controls.findByText("Page 1 of 3");
    expect(frame.querySelector("[data-markdown-table-projected]")?.hasAttribute("hidden")).toBe(
      true
    );
    await reader.click(controls.getByRole("button", { name: /Next/ }));
    await controls.findByText("Page 2 of 3");
    const shown = frame.querySelectorAll("[data-markdown-table-projected] tr");
    expect(shown).toHaveLength(50);
    expect(shown[0]?.querySelector("td")?.textContent).toBe("Checkpoint 51");
    expect(markdownTableModelsBuilt() - before).toBe(0);
    await reader.click(controls.getByRole("button", { name: "Edit table cells" }));
    await controls.findByRole("button", { name: "Read by page" });
    expect(frame.hasAttribute("data-markdown-table-first-page")).toBe(false);
    expect(frame.hasAttribute("data-markdown-table-active")).toBe(false);
    expect(controls.queryByText("Page 1 of 3")).toBeNull();
    await reader.click(controls.getByRole("button", { name: "Read by page" }));
    await controls.findByText("Page 1 of 3");
    expect(frame.hasAttribute("data-markdown-table-first-page")).toBe(true);
    expect(markdownTableModelsBuilt() - before).toBe(0);
  } finally {
    await cleanUp();
  }
});

test("a long read-only table opens on its first page of 50 rows and builds no model", async () => {
  const before = markdownTableModelsBuilt();
  const { cleanUp, editor, frames } = await mountTables(LONG_TABLE);
  try {
    act(() => editor.view.setProps({ editable: () => false }));
    expect(editor.view.editable).toBe(false);
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    expect(frame.hasAttribute("data-markdown-table-first-page")).toBe(true);
    expect(controls.queryByRole("button", { name: "Edit table cells" })).toBeNull();
    expect(markdownTableModelsBuilt() - before).toBe(0);
  } finally {
    await cleanUp();
  }
});

test("a writer's Tab from row 50 into a hidden row shows every row before the edit", async () => {
  const { cleanUp, editor, frames } = await mountTables(LONG_TABLE);
  try {
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    const { view } = editor;
    const lastShown = endOfRow(view, 50);
    caretAt(view, lastShown - 1);
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
    press(view, { key: "Tab" });
    expect(view.state.selection.from).toBeGreaterThan(lastShown);
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(false);
    await controls.findByRole("button", { name: "Read by page" });
    act(() => view.dispatch(view.state.tr.insertText("typed ")));
    expect(view.state.doc.child(0).child(51).textContent).toBe("typed Pending");
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(false);
  } finally {
    await cleanUp();
  }
});

test("a writer's new row below row 50 shows every row, and a peer's edit to a hidden row does not", async () => {
  const { cleanUp, documentModel, editor, frames } = await mountTables(LONG_TABLE);
  try {
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    const { view } = editor;
    const peer = new Y.Doc();
    Y.applyUpdate(peer, Y.encodeStateAsUpdate(documentModel));
    peer.on("update", (update: Uint8Array) => Y.applyUpdate(documentModel, update));
    const table = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
    const row = table.get(100) as Y.XmlElement;
    const paragraph = (row.get(0) as Y.XmlElement).get(0) as Y.XmlElement;
    act(() => (paragraph.get(0) as Y.XmlText).insert(0, "peer "));
    await waitFor(() => {
      expect(view.state.doc.child(0).child(100).textContent).toContain("peer Checkpoint 100");
    });
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
    const copied = view.state.doc.child(0).child(50);
    caretAt(view, endOfRow(view, 50) - 1);
    act(() => view.dispatch(view.state.tr.insert(endOfRow(view, 50), copied)));
    expect(view.state.doc.child(0).childCount).toBe(146);
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(false);
    await controls.findByRole("button", { name: "Read by page" });
  } finally {
    await cleanUp();
  }
});

test("no Enter key in a sorted table changes the document", async () => {
  const { cleanUp, editor, frames } = await mountTables(`${TABLE}\n\nWords after the table.`);
  const reader = userEvent.setup();
  try {
    const controls = within(frames[0]);
    await reader.click(controls.getByRole("button", { name: "Sort by Item" }));
    await controls.findByRole("button", { name: "Sorted by Item, A to Z" });
    const { view } = editor;
    const doc = view.state.doc;
    for (const init of [
      { key: "Enter" },
      { ctrlKey: true, key: "Enter" },
      { key: "Enter", metaKey: true },
      { key: "Enter", shiftKey: true },
    ]) {
      caretAt(view, 4);
      press(view, init);
      expect(view.state.doc.eq(doc), JSON.stringify(init)).toBe(true);
    }
    await reader.click(controls.getByRole("button", { name: /^Sorted by Item/ }));
    await waitFor(() => expect(frames[0].hasAttribute("data-markdown-table-active")).toBe(false));
    caretAt(view, 4);
    press(view, { key: "Enter" });
    expect(view.state.doc.eq(doc)).toBe(false);
  } finally {
    await cleanUp();
  }
});

test("a margin mark in a row a first page hides sits at the table frame", async () => {
  const marked = LONG_TABLE.replace(
    "| Checkpoint 51 |",
    '| <span data-proof="comment" data-id="late-note" data-by="human:alice">Checkpoint 51</span> |'
  );
  const { cleanUp, editor, frames } = await mountTables(marked);
  try {
    const [frame] = frames;
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
    expect(frame.querySelector('[data-id="late-note"]')).not.toBeNull();
    frame.getBoundingClientRect = () => new DOMRect(0, 400, 10, 10);
    const rootTop = editor.view.dom
      .closest(".milkdown")
      ?.parentElement?.getBoundingClientRect().top;
    expect(editor.markOffsets().get("late-note")).toBe(400 - (rootTop ?? 0));
  } finally {
    await cleanUp();
  }
});

test("a writer's select-all and cut of a document with a long table on its first page removes the text", async () => {
  const { cleanUp, editor, frames } = await mountTables(`${LONG_TABLE}\n\nWords after the table.`);
  try {
    const [frame] = frames;
    await within(frame).findByText("Page 1 of 3");
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
    const { view } = editor;
    act(() => view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc))));
    const range = view.dom.ownerDocument.createRange();
    range.selectNodeContents(view.dom);
    const text = clip(view, "cut", range);
    expect(text).toContain("Checkpoint 144");
    expect(view.state.doc.textContent).not.toContain("Checkpoint");
    expect(view.state.doc.textContent).not.toContain("Words after the table.");
  } finally {
    await cleanUp();
  }
});

test("a writer's cut and copy of cells in a long table's first page go to the editor", async () => {
  const { cleanUp, editor, frames } = await mountTables(LONG_TABLE);
  try {
    const [frame] = frames;
    await within(frame).findByText("Page 1 of 3");
    const { view } = editor;
    const copied = clip(view, "copy", selectCellsOfRow(view, 5));
    expect(copied).toContain("Checkpoint 5");
    expect(copied).not.toContain("Milestone");
    expect(view.state.doc.child(0).child(5).textContent).toBe("Checkpoint 5Pending");
    clip(view, "cut", selectCellsOfRow(view, 5));
    expect(view.state.doc.child(0).child(5).textContent).toBe("");
    expect(view.state.doc.child(0).childCount).toBe(145);
  } finally {
    await cleanUp();
  }
});

test("a writer's cell selection from row 50 into a hidden row shows every row", async () => {
  const { cleanUp, editor, frames } = await mountTables(LONG_TABLE);
  try {
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    const { view } = editor;
    act(() => {
      view.dispatch(
        view.state.tr.setSelection(
          CellSelection.create(view.state.doc, cellAt(view, 50, 0), cellAt(view, 51, 0))
        )
      );
    });
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(false);
    await controls.findByRole("button", { name: "Read by page" });
  } finally {
    await cleanUp();
  }
});

test("a peer's row above a focused writer's caret in row 50 shows every row, and not when unfocused", async () => {
  for (const focused of [true, false]) {
    const { cleanUp, documentModel, editor, frames } = await mountTables(LONG_TABLE);
    try {
      const [frame] = frames;
      await within(frame).findByText("Page 1 of 3");
      const { view } = editor;
      caretAt(view, endOfRow(view, 50) - 1);
      if (focused) act(() => view.focus());
      expect(view.hasFocus()).toBe(focused);
      expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
      const peer = new Y.Doc();
      Y.applyUpdate(peer, Y.encodeStateAsUpdate(documentModel));
      peer.on("update", (update: Uint8Array) => Y.applyUpdate(documentModel, update));
      const table = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
      act(() => table.insert(1, [(table.get(1) as Y.XmlElement).clone()]));
      await waitFor(() => expect(view.state.doc.child(0).childCount).toBe(146));
      expect(frame.hasAttribute(FIRST_PAGE), `focused: ${focused}`).toBe(!focused);
    } finally {
      await cleanUp();
    }
  }
});

test("a jump to a block in a hidden row shows every row, for a reader too", async () => {
  for (const editable of [true, false]) {
    const { cleanUp, editor, frames } = await mountTables(LONG_TABLE);
    try {
      const [frame] = frames;
      const controls = within(frame);
      if (!editable) act(() => editor.view.setProps({ editable: () => false }));
      await controls.findByText("Page 1 of 3");
      const { view } = editor;
      const blockId = view.state.doc.child(0).child(100).child(0).child(0).attrs.blockId;
      expect(typeof blockId).toBe("string");
      const cell = view.nodeDOM(cellAt(view, 100, 0)) as HTMLElement;
      let scrolled: Element | undefined;
      const scrolls = Element.prototype.scrollIntoView;
      Element.prototype.scrollIntoView = function (this: Element) {
        scrolled ??= this;
      };
      try {
        act(() => {
          expect(editor.focusBlock(blockId)).toBe(true);
        });
      } finally {
        Element.prototype.scrollIntoView = scrolls;
      }
      expect(frame.hasAttribute(FIRST_PAGE), `editable: ${editable}`).toBe(false);
      expect(scrolled === undefined ? false : cell.contains(scrolled)).toBe(true);
      await controls.findByRole("button", { name: "Read by page" });
      await userEvent.setup().click(controls.getByRole("button", { name: "Read by page" }));
      await controls.findByText("Page 1 of 3");
    } finally {
      await cleanUp();
    }
  }
});

test("a writer's text selection from row 10 past the table shows every row before it changes any", async () => {
  const { cleanUp, editor, frames } = await mountTables(`${LONG_TABLE}\n\nWords after the table.`);
  try {
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    const { view } = editor;
    const doc = view.state.doc;
    act(() => {
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(doc, cellAt(view, 10, 0) + 2, doc.content.size - 1)
        )
      );
    });
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(false);
    expect(view.state.doc.eq(doc)).toBe(true);
    await controls.findByRole("button", { name: "Read by page" });
  } finally {
    await cleanUp();
  }
});

test("a writer's mark or cell attribute in a hidden row shows every row", async () => {
  for (const change of ["mark", "attribute"] as const) {
    const { cleanUp, editor, frames } = await mountTables(LONG_TABLE);
    try {
      const [frame] = frames;
      await within(frame).findByText("Page 1 of 3");
      const { view } = editor;
      const cell = cellAt(view, 100, 0);
      caretAt(view, 4);
      expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
      act(() => {
        const { tr } = view.state;
        view.dispatch(
          change === "mark"
            ? tr.addMark(cell + 2, cell + 6, view.state.schema.marks.strong.create())
            : tr.setNodeAttribute(cell, "colwidth", [120])
        );
      });
      const landed = view.state.doc;
      expect(
        change === "mark"
          ? landed.rangeHasMark(cell + 2, cell + 6, view.state.schema.marks.strong)
          : landed.nodeAt(cell)?.attrs.colwidth?.[0] === 120
      ).toBe(true);
      expect(frame.hasAttribute(FIRST_PAGE), change).toBe(false);
    } finally {
      await cleanUp();
    }
  }
});

test("a jump in the same turn as a new document shows every row of its table", async () => {
  for (const stable of [true, false]) {
    const { cleanUp, editor } = await mountTables(LONG_TABLE, { stable });
    try {
      const { view } = editor;
      const json = view.state.doc.toJSON();
      const blockId = view.state.doc.child(0).child(100).child(0).child(0).attrs.blockId;
      await act(async () => {
        editor.setMarkdown("Words before the version.");
      });
      const scrolls = Element.prototype.scrollIntoView;
      Element.prototype.scrollIntoView = () => {};
      try {
        act(() => {
          editor.setDocumentJSON(json);
          expect(editor.focusBlock(blockId)).toBe(true);
        });
      } finally {
        Element.prototype.scrollIntoView = scrolls;
      }
      const frame = view.dom.querySelector("[data-markdown-table-frame]");
      expect(frame?.hasAttribute(FIRST_PAGE), `stable: ${stable}`).toBe(false);
      if (frame instanceof HTMLElement) {
        await within(frame).findByRole("button", { name: "Read by page" });
      }
    } finally {
      await cleanUp();
    }
  }
});

test("a cleared sort on a later page leaves the first page writable", async () => {
  const { cleanUp, frames } = await mountTables(LONG_TABLE);
  const reader = userEvent.setup();
  try {
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    await reader.click(controls.getByRole("button", { name: "Sort by Milestone" }));
    await controls.findByRole("button", { name: "Sorted by Milestone, A to Z" });
    await reader.click(controls.getByRole("button", { name: /Next/ }));
    await controls.findByText("Page 2 of 3");
    await reader.click(controls.getByRole("button", { name: /^Sorted by Milestone/ }));
    await controls.findByText("Page 1 of 3");
    await waitFor(() => expect(frame.hasAttribute("data-markdown-table-active")).toBe(false));
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
  } finally {
    await cleanUp();
  }
});

test("Read by page moves a writer's caret out of the rows it hides", async () => {
  const { cleanUp, editor, frames } = await mountTables(LONG_TABLE);
  try {
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    const { view } = editor;
    caretAt(view, endOfRow(view, 100) - 1);
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(false);
    await userEvent.setup().click(await controls.findByRole("button", { name: "Read by page" }));
    await controls.findByText("Page 1 of 3");
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
    await waitFor(() => expect(view.state.selection.to).toBeLessThan(endOfRow(view, 50)));
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
  } finally {
    await cleanUp();
  }
});

test("with local undo, Mod-z in a sorted table undoes an edit outside it", async () => {
  const { cleanUp, editor, frames } = await mountTables(`${TABLE}\n\nWords after the table.`, {
    undo: "local",
  });
  const reader = userEvent.setup();
  try {
    const { view } = editor;
    act(() => view.dispatch(view.state.tr.insertText("!", view.state.doc.content.size - 1)));
    expect(view.state.doc.textContent).toContain("table.!");
    const controls = within(frames[0]);
    await reader.click(controls.getByRole("button", { name: "Sort by Item" }));
    await controls.findByRole("button", { name: "Sorted by Item, A to Z" });
    const table = view.state.doc.child(0);
    caretAt(view, 4);
    press(view, { ctrlKey: true, key: "z" });
    expect(view.state.doc.textContent).not.toContain("table.!");
    expect(view.state.doc.child(0).eq(table)).toBe(true);
  } finally {
    await cleanUp();
  }
});

test("a block in a row a first page hides takes the table frame's place among the blocks", async () => {
  const { cleanUp, editor, frames } = await mountTables(LONG_TABLE);
  try {
    const [frame] = frames;
    await within(frame).findByText("Page 1 of 3");
    const { view } = editor;
    const idOf = (row: number): string => view.state.doc.child(0).child(row).child(0).attrs.blockId;
    frame.getBoundingClientRect = () => new DOMRect(0, 400, 10, 10);
    const cell = view.nodeDOM(cellAt(view, 10, 0)) as HTMLElement;
    cell.getBoundingClientRect = () => new DOMRect(0, 120, 10, 10);
    const rootTop = view.dom.getBoundingClientRect().top;
    const offsets = blockOffsets(view.dom);
    expect(offsets.get(idOf(100))).toBe(400 - rootTop);
    expect(offsets.get(idOf(10))).toBe(120 - rootTop);
  } finally {
    await cleanUp();
  }
});

test("a writer whose selection a peer's rows moved past the page sees every row on coming back, before a cut", async () => {
  const { cleanUp, documentModel, editor, frames } = await mountTables(LONG_TABLE);
  try {
    const [frame] = frames;
    await within(frame).findByText("Page 1 of 3");
    const { view } = editor;
    act(() => {
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(view.state.doc, cellAt(view, 45, 0) + 2, endOfRow(view, 50) - 3)
        )
      );
    });
    expect(view.hasFocus()).toBe(false);
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
    const peer = new Y.Doc();
    Y.applyUpdate(peer, Y.encodeStateAsUpdate(documentModel));
    peer.on("update", (update: Uint8Array) => Y.applyUpdate(documentModel, update));
    const table = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
    act(() => table.insert(1, [(table.get(1) as Y.XmlElement).clone()]));
    await waitFor(() => expect(view.state.doc.child(0).childCount).toBe(146));
    expect(view.state.selection.to).toBeGreaterThan(endOfRow(view, 50));
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
    act(() => view.focus());
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(false);
  } finally {
    await cleanUp();
  }
});

test("a writer's selection over a sorted long table shows every row once Clear leaves the editor focused", async () => {
  const { cleanUp, editor, frames } = await mountTables(`${LONG_TABLE}\n\nWords after the table.`);
  const reader = userEvent.setup();
  try {
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    await reader.click(controls.getByRole("button", { name: "Sort by Milestone" }));
    await reader.click(controls.getByRole("button", { name: "Search and filter" }));
    const clear = await controls.findByRole("button", { name: "Clear" });
    const { view } = editor;
    act(() => view.focus());
    act(() => view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc))));
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
    act(() => clear.click());
    await waitFor(() => expect(frame.hasAttribute("data-markdown-table-active")).toBe(false));
    expect(view.hasFocus()).toBe(true);
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(false);
  } finally {
    await cleanUp();
  }
});

test("a writer's selection over a sorted long table shows every row when the writer is back after the sort chip", async () => {
  const { cleanUp, editor, frames } = await mountTables(`${LONG_TABLE}\n\nWords after the table.`);
  const reader = userEvent.setup();
  try {
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    await reader.click(controls.getByRole("button", { name: "Sort by Milestone" }));
    const chip = await controls.findByRole("button", { name: "Sorted by Milestone, A to Z" });
    const { view } = editor;
    act(() => view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc))));
    act(() => chip.click());
    await waitFor(() => expect(frame.hasAttribute("data-markdown-table-active")).toBe(false));
    expect(view.hasFocus()).toBe(false);
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
    act(() => view.focus());
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(false);
  } finally {
    await cleanUp();
  }
});

test("a press on a header cell outside its words reaches the editor, and a press on its controls does not", async () => {
  const { cleanUp, frames } = await mountTables(TABLE);
  try {
    const [frame] = frames;
    const header = frame.querySelector("th");
    const line = header?.querySelector("[data-markdown-table-header]");
    const words = header?.querySelector("[data-markdown-table-header-text]");
    const sort = within(frame).getByRole("button", { name: "Sort by Item" });
    if (header == null || line == null || words == null)
      throw new Error("the header cell has no parts");
    const { pmViewDesc } = header as unknown as {
      pmViewDesc: { stopEvent(event: Event): boolean };
    };
    const stops = (target: Element) =>
      pmViewDesc.stopEvent({ target, type: "mousedown" } as unknown as Event);
    expect(stops(header)).toBe(false);
    expect(stops(line)).toBe(false);
    expect(stops(words)).toBe(false);
    expect(stops(sort)).toBe(true);
  } finally {
    await cleanUp();
  }
});

test("the chip line names itself and hands the focus to the chip before a filter chip that goes", async () => {
  const { cleanUp, frames } = await mountTables(TABLE);
  const reader = userEvent.setup();
  try {
    const [frame] = frames;
    const controls = within(frame);
    await reader.click(controls.getByRole("button", { name: "Sort by Item" }));
    await reader.click(controls.getByRole("button", { name: "Search and filter" }));
    await reader.click(controls.getByRole("button", { name: "Filter Status" }));
    await reader.click(await within(document.body).findByRole("option", { name: /^Hold/ }));
    await reader.keyboard("{Escape}");
    const sorted = await controls.findByRole("button", { name: "Sorted by Item, A to Z" });
    const chip = await controls.findByRole("button", { name: /^Remove Status: Hold/ });
    const line = chip.closest("fieldset");
    expect(line?.getAttribute("aria-label")).toBe("Sort and filters in use");
    expect(line?.contains(sorted)).toBe(true);
    act(() => chip.focus());
    await reader.keyboard("{Enter}");
    await waitFor(() => expect(controls.queryByRole("button", { name: /^Remove / })).toBeNull());
    expect(document.activeElement).toBe(sorted);
  } finally {
    await cleanUp();
  }
});

test("after Read by page, a writer who comes back to the editor types at the caret, not over the rows the page hid", async () => {
  const { cleanUp, editor, frames } = await mountTables(`${LONG_TABLE}\n\nWords after the table.`);
  try {
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    const { view } = editor;
    act(() => view.focus());
    act(() => {
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(
            view.state.doc,
            cellAt(view, 10, 0) + 2,
            view.state.doc.content.size - 2
          )
        )
      );
    });
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(false);
    const page = document.getSelection();
    expect(page?.isCollapsed).toBe(false);
    await userEvent.setup().click(await controls.findByRole("button", { name: "Read by page" }));
    await waitFor(() => expect(view.state.selection.empty).toBe(true));
    expect(view.hasFocus()).toBe(false);
    act(() => view.dom.focus());
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 30));
    });
    expect(view.state.selection.empty).toBe(true);
    expect(view.state.selection.to).toBeLessThan(endOfRow(view, 50));
    expect(page?.isCollapsed).toBe(true);
    if (page?.anchorNode == null) throw new Error("the page has no selection");
    expect(view.posAtDOM(page.anchorNode, page.anchorOffset)).toBe(view.state.selection.head);
    expect(frame.hasAttribute(FIRST_PAGE)).toBe(true);
  } finally {
    await cleanUp();
  }
});

test("after Read by page, a caret the page placed since then stays when the writer comes back", async () => {
  const { cleanUp, editor, frames } = await mountTables(`${LONG_TABLE}\n\nWords after the table.`);
  try {
    const [frame] = frames;
    const controls = within(frame);
    await controls.findByText("Page 1 of 3");
    const { view } = editor;
    act(() => view.focus());
    act(() => {
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(
            view.state.doc,
            cellAt(view, 10, 0) + 2,
            view.state.doc.content.size - 2
          )
        )
      );
    });
    await userEvent.setup().click(await controls.findByRole("button", { name: "Read by page" }));
    await waitFor(() => expect(view.state.selection.empty).toBe(true));
    const placed = cellAt(view, 5, 0) + 3;
    const { node, offset } = view.domAtPos(placed);
    document.getSelection()?.collapse(node, offset);
    act(() => view.dom.focus());
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 30));
    });
    const page = document.getSelection();
    if (page?.anchorNode == null) throw new Error("the page has no selection");
    expect(view.posAtDOM(page.anchorNode, page.anchorOffset)).toBe(placed);
  } finally {
    await cleanUp();
  }
});

test("the first draw has an empty colgroup and a resize slot in each header", async () => {
  const { cleanUp, frames, tableHost } = await mountTables(TABLE);
  try {
    const [frame] = frames;
    const colgroup = frame.querySelector<HTMLTableColElement>(
      "table > colgroup[data-markdown-table-colgroup]"
    );
    expect(colgroup).not.toBeNull();
    expect(colgroup?.childElementCount).toBe(0);
    const host = tableHost();
    expect(colgroup).toBe(host.colgroup);
    const edges = Array.from(
      frame.querySelectorAll<HTMLElement>(
        "th [data-markdown-table-header-controls] > [data-markdown-table-resize]"
      )
    );
    expect(edges).toHaveLength(2);
    expect(host.headers.map(({ resize }) => resize)).toEqual(edges);
  } finally {
    await cleanUp();
  }
});

test("setting widths writes a col per header and clearing widths removes the layout", async () => {
  const { cleanUp, tableHost } = await mountTables(TABLE);
  try {
    const host = tableHost();
    expect(typeof host.setWidths).toBe("function");
    host.setWidths([160, 240]);
    expect(
      Array.from(host.table.querySelectorAll<HTMLTableColElement>("colgroup > col"), (col) =>
        col.style.getPropertyValue("width")
      )
    ).toEqual(["160px", "240px"]);
    expect(host.table.hasAttribute("data-markdown-table-resized")).toBe(true);
    expect(host.table.style.width).toBe("400px");

    host.setWidths(null);
    expect(host.table.querySelectorAll("colgroup > col")).toHaveLength(0);
    expect(host.table.hasAttribute("data-markdown-table-resized")).toBe(false);
    expect(host.table.style.width).toBe("");
  } finally {
    await cleanUp();
  }
});

test("measuring columns returns their natural widths before and after widths are applied", async () => {
  const { cleanUp, tableHost } = await mountTables(TABLE);
  try {
    const host = tableHost();
    expect(typeof host.measureColumns).toBe("function");
    const natural = [112, 176];
    const applied = [160, 240];
    for (const [index, { cell }] of host.headers.entries()) {
      cell.getBoundingClientRect = () => {
        const col = host.colgroup.children.item(index) as HTMLTableColElement | null;
        const width = col === null ? natural[index] : Number.parseFloat(col.style.width);
        return new DOMRect(0, 0, width, 24);
      };
    }
    expect(host.measureColumns()).toEqual(natural);

    host.setWidths(applied);
    expect(host.headers.map(({ cell }) => cell.getBoundingClientRect().width)).toEqual(applied);
    expect(host.measureColumns()).toEqual(natural);
    expect(host.headers.map(({ cell }) => cell.getBoundingClientRect().width)).toEqual(applied);
    expect(host.table.hasAttribute("data-markdown-table-resized")).toBe(true);
    expect(host.table.style.width).toBe("400px");

    host.setWidths(null);
    expect(host.measureColumns()).toEqual(natural);
  } finally {
    await cleanUp();
  }
});

test("the frame revision stays through a node update and changes when the editor is built again", async () => {
  const { cleanUp, editor, tableHost } = await mountTables(TABLE);
  let revision: number;
  try {
    revision = tableHost().revision;
    expect(typeof revision).toBe("number");
    const { view } = editor;
    await act(async () => view.dispatch(view.state.tr.insertText("new ", cellAt(view, 1, 0) + 2)));
    const updated = tableHost();
    expect(updated.node.child(1).child(0).textContent).toBe("new 10");
    expect(updated.revision).toBe(revision);
  } finally {
    await cleanUp();
  }

  const rebuilt = await mountTables(TABLE);
  try {
    expect(rebuilt.tableHost().revision).not.toBe(revision);
  } finally {
    await rebuilt.cleanUp();
  }
});
