import { beforeAll, expect, test } from "bun:test";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement } from "react";
import { createDoc, createEditor } from "../features/doc/editor";
import { loadEditorTableFrames, useEditorTableFrames } from "../features/doc/editor-table-frames";
import { compiledBlockSchema } from "../features/doc/schema";
import { markdownTableModelsBuilt } from "./markdown-table-model";

const TABLE = "| Item | Status |\n| --- | --- |\n| 10 | Hold |\n| 9 | Ready |";

beforeAll(async () => {
  await loadEditorTableFrames();
});

async function mountTables(markdown: string) {
  let tableOptions: Parameters<typeof createEditor>[1]["tableFrames"];
  function Controls() {
    const { openTableFrames, tableControls } = useEditorTableFrames("checklist");
    tableOptions ??= openTableFrames();
    return tableControls;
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
  const { cleanUp, frames } = await mountTables(Array.from({ length: 20 }, () => TABLE).join("\n\n"));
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
  documentModel.on("update", () => updates += 1);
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
    await reader.click(controls.getByRole("button", { name: "Clear", exact: true }));
    await reader.click(controls.getByRole("button", { name: "Close", exact: true }));
    expect(view.state.doc.eq(doc)).toBe(true);
    expect(updates).toBe(0);
    act(() => view.dispatch(view.state.tr.delete(0, table.nodeSize)));
    expect(view.state.doc.eq(doc)).toBe(false);
    expect(updates).toBeGreaterThan(0);
  } finally {
    await cleanUp();
  }
});
