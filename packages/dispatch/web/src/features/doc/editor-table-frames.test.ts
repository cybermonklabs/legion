import { beforeAll, expect, test } from "bun:test";
import type { EditorView } from "@legion/proof-editor";
import { TextSelection, Y } from "@legion/proof-editor/testing";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement } from "react";
import { markdownTableModelsBuilt } from "../../components/markdown-table-model";
import { createDoc, createEditor } from "./editor";
import {
  EditorTableControls,
  loadEditorTableFrames,
  useEditorTableFrames,
} from "./editor-table-frames";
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

beforeAll(async () => {
  await loadEditorTableFrames();
});

async function mountTables(markdown: string) {
  let tableOptions: Parameters<typeof createEditor>[1]["tableFrames"];
  function Controls() {
    const { openTableFrames, tables } = useEditorTableFrames("checklist");
    tableOptions ??= openTableFrames();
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
    undo: "shared",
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
