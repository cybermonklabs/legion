import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { NodeSelection } from "@milkdown/kit/prose/state";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useEffect, useRef } from "react";
import { MemoryRouter } from "react-router-dom";
import * as Y from "yjs";

import { displayTree } from "../../__tests__/display-trees";
import { answerRequests } from "../../__tests__/network";
import { renderWithQueries } from "../../__tests__/query-provider";
import type { IssueReferenceSummary } from "../../api/types";
import { EMPTY_TABLE_VIEW, updateTableView } from "../../components/markdown-table-state";
import { RowText } from "../issue-page/RowText";
import { rowTablesOf } from "../issue-page/StagedDocument";
import { blockNodeId } from "../issue-page/statement-rules";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { textSourceOf } from "../refs/text-references";
import { createEditor, type EditorHandle } from "./editor";
import { type EditorRowTables, useEditorTableFrames } from "./editor-table-frames";
import { compiledBlockSchema } from "./schema";

// The copied rows of a sorted table are painted by the shared renderer, whose Markdown engine
// loads lazily, and the rows run in random order, so the file loads it before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// A reference in a copied row reads the issue it names, as a post's does.
beforeEach(() => {
  answerRequests(
    http.get("/api/v1/issues/:key/summary", ({ params }) =>
      Response.json({
        documents: [],
        key: String(params.key),
        project: "INFRA",
        status: "todo",
        title: "Frame the tables",
      } satisfies IssueReferenceSummary)
    )
  );
});

/** The store keys each row's tables took, let go after it. */
const usedKeys: string[] = [];
afterEach(() => {
  for (const key of usedKeys.splice(0)) updateTableView(key, () => EMPTY_TABLE_VIEW);
});

/** A table of two columns and four body rows. */
const FRUIT = [
  "| Fruit | Kind |",
  "| --- | --- |",
  "| cherry | stone |",
  "| apple | pome |",
  "| banana | berry |",
  "| date | stone |",
  "",
].join("\n");

/** The same shape, with formatting, a link and a reference in its cells. */
const MARKED = [
  "| Fruit | Notes |",
  "| --- | --- |",
  "| cherry | stone |",
  "| **apple** | see dispatch://INFRA-12 |",
  "| banana | [berry](https://example.com/berry) |",
  "| date | stone |",
  "",
].join("\n");

/** The live editor of `ydoc`, as `ProofDocument` mounts it: built through `createEditor`, its
 *  tables framed by `useEditorTableFrames`, whose frames are drawn beside it; `row` is the block
 *  of the row of the new issue page it is drawn for, where it is drawn for one. */
function TableEditor({
  onHandle,
  prefix,
  row,
  ydoc,
}: {
  readonly onHandle: (handle: EditorHandle) => void;
  readonly prefix: string;
  readonly row?: EditorRowTables;
  readonly ydoc: Y.Doc;
}): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const { editorOptions, frames } = useEditorTableFrames({
    row,
    stableBlockIds: true,
    stateKeyPrefix: prefix,
    takesEdits: true,
  });
  useEffect(() => {
    const parent = root.current;
    if (parent === null) return;
    let mounted = true;
    let handle: EditorHandle | undefined;
    void createEditor(parent, {
      awareness: null,
      blockSchema: compiledBlockSchema,
      // These rows read the tables, never the document's decision blocks or pictures.
      onAskBlockHosts: () => {},
      user: { color: "#f59e0b", name: "alice" },
      watchPicture: () => () => {},
      ydoc,
      ...editorOptions(),
    }).then((built) => {
      handle = built;
      if (!mounted) {
        void built.destroy();
        return;
      }
      built.reveal();
      onHandle(built);
    });
    return () => {
      mounted = false;
      void handle?.destroy();
    };
  }, [editorOptions, onHandle, ydoc]);
  return (
    <div className="dispatch-doc">
      <div ref={root} />
      {frames}
    </div>
  );
}

/** Lets the editor's reports and the renders they make land, inside act. */
async function settled(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  await promise;
}

/** The editor of `ydoc` drawn with `markdown` in it, for the row whose block is `row` where one
 *  is given, and its first table's frame; `drawFor` draws the same editor for another row. */
async function editorWith(markdown: string, ydoc = new Y.Doc(), row?: EditorRowTables) {
  const built = Promise.withResolvers<EditorHandle>();
  const prefix = `artifact:${crypto.randomUUID()}:live`;
  const editor = (rowNow: EditorRowTables | undefined) => (
    <TableEditor onHandle={built.resolve} prefix={prefix} row={rowNow} ydoc={ydoc} />
  );
  const view = renderWithQueries(editor(row));
  let handle: EditorHandle | undefined;
  await act(async () => {
    handle = await built.promise;
    handle.setMarkdown(markdown);
    await settled();
  });
  if (handle === undefined) throw new Error("the editor was not built");
  const frame = view.container.querySelector<HTMLElement>("[data-markdown-table-frame]");
  if (frame === null) throw new Error("the editor drew no table frame");
  for (const table of view.container.querySelectorAll("[data-markdown-table-frame] table")) {
    const blockId = table.getAttribute("data-block-id");
    if (blockId === null) throw new Error("a table has no block id");
    usedKeys.push(`${prefix}:${blockId}`);
  }
  const drawn = handle;
  return {
    done: async () => {
      view.unmount();
      await act(async () => {
        await drawn.destroy();
      });
    },
    drawFor: (rowNow: EditorRowTables | undefined) => view.rerender(editor(rowNow)),
    frame,
    handle: drawn,
    view,
  };
}

/** The first cell of each row the frame's projected body shows, in order. */
function projected(frame: HTMLElement): (string | undefined)[] {
  return [...frame.querySelectorAll("tbody[data-markdown-table-projected] > tr")].map(
    (row) => row.querySelector("td")?.textContent ?? undefined
  );
}

/** The header's control named `name`, in the header cell of column `index`. */
function headerControl(frame: HTMLElement, index: number, name: string): HTMLElement {
  const controls = frame.querySelectorAll<HTMLElement>("[data-markdown-table-header-controls]")[
    index
  ];
  if (controls === undefined) throw new Error(`the table has no header ${index}`);
  return within(controls).getByRole("button", { name });
}

/** Selects `range` alone. */
function select(range: Range): void {
  const selection = document.getSelection();
  if (selection === null) throw new Error("the page has no selection");
  selection.removeAllRanges();
  selection.addRange(range);
}

/** A copy, or a cut, dispatched at `target` as the browser dispatches it at the selection's
 *  start. */
function copyAt(target: Element, type: "copy" | "cut" = "copy"): ClipboardEvent {
  const event = new ClipboardEvent(type, {
    bubbles: true,
    cancelable: true,
    clipboardData: new DataTransfer(),
  });
  target.dispatchEvent(event);
  return event;
}

/** The first cell of each line of a GFM table, the header's first. */
function firstCells(markdown: string): string[] {
  return markdown
    .trim()
    .split("\n")
    .filter((line) => !/^\|\s*-+/.test(line))
    .map((line) => line.split("|")[1]?.trim() ?? "");
}

test("the real frame controls over the real editor keep the document and send no update", async () => {
  const user = userEvent.setup();
  const ydoc = new Y.Doc();
  const { done, frame, handle } = await editorWith(FRUIT, ydoc);
  try {
    const first = handle.view.state.doc;
    let updates = 0;
    ydoc.on("update", () => {
      updates += 1;
    });
    const kept = (press: string) => {
      expect(handle.view.state.doc.eq(first), `${press} changed the document`).toBe(true);
      expect(updates, `${press} sent an update`).toBe(0);
    };
    const bar = within(
      frame.querySelector<HTMLElement>("[data-markdown-table-bar]") ?? document.body
    );

    await user.click(headerControl(frame, 0, "Sort by Fruit"));
    kept("the sort");
    expect(frame.getAttribute("data-markdown-table-active")).toBe("true");
    expect(projected(frame)).toEqual(["apple", "banana", "cherry", "date"]);

    await user.click(bar.getByRole("button", { name: "Search and filter" }));
    kept("Search and filter");
    await user.click(headerControl(frame, 1, "Filter Kind"));
    await user.click(screen.getByRole("option", { name: /^stone/ }));
    kept("a list filter value");
    expect(projected(frame)).toEqual(["cherry", "date"]);

    // The table lays its columns out as the page would, for the width steps to start from.
    for (const cell of frame.querySelectorAll("th")) {
      cell.getBoundingClientRect = () => new DOMRect(0, 0, 120, 30);
    }
    await user.click(bar.getByRole("button", { name: "Columns" }));
    await user.click(screen.getByRole("button", { name: "Make Fruit narrower" }));
    kept("Narrower");
    expect(
      [...frame.querySelectorAll("colgroup[data-markdown-table-colgroup] > col")].map(
        (col) => (col as HTMLElement).style.width
      )
    ).toEqual(["96px", "120px"]);
    await user.click(bar.getByRole("button", { name: "Columns" }));
    kept("the Columns menu trigger");

    await user.click(bar.getByRole("button", { name: "Clear" }));
    kept("Clear");
    expect(frame.getAttribute("data-markdown-table-active")).toBe("false");
    expect(projected(frame)).toEqual([]);
    await user.click(bar.getByRole("button", { name: "Close" }));
    kept("Close");
    expect(bar.getByRole("button", { name: "Search and filter" })).toHaveFocus();
  } finally {
    await done();
  }
});

test("a sorted table's projected rows are painted as a post's, and a peer's change of a cell shows in them", async () => {
  const user = userEvent.setup();
  const browser = new Y.Doc();
  const peer = new Y.Doc();
  for (const [from, to] of [
    [browser, peer],
    [peer, browser],
  ] as const) {
    from.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin !== "relay") Y.applyUpdate(to, update, "relay");
    });
  }
  const { done, frame, handle } = await editorWith(MARKED, browser);
  try {
    await user.click(headerControl(frame, 0, "Sort by Fruit"));
    expect(projected(frame)).toEqual(["apple", "banana", "cherry", "date"]);
    const body = frame.querySelector<HTMLElement>("tbody[data-markdown-table-projected]");
    if (body === null) throw new Error("the frame has no projected body");
    expect(body.hidden).toBe(false);
    // The rows the editor holds, which take edits, stay where they are, in the order of the
    // document; the stylesheet hides them while the frame is active.
    expect(
      [...frame.querySelectorAll("tbody[data-markdown-table-content] > tr")]
        .slice(1)
        .map((row) => row.querySelector("td")?.textContent)
    ).toEqual(["cherry", "apple", "banana", "date"]);

    // A copy keeps the formatting, the link and the alignment of each cell, and carries no block
    // id of the document and nothing ProseMirror reads.
    const rows = [...body.querySelectorAll("tr")];
    expect(rows.map((row) => row.getAttribute("data-markdown-table-row"))).toEqual([
      "1",
      "2",
      "0",
      "3",
    ]);
    expect(rows[0]?.querySelector("strong")?.textContent).toBe("apple");
    expect(rows[1]?.querySelector("a")?.getAttribute("href")).toBe("https://example.com/berry");
    expect(rows[0]?.querySelector("td")?.getAttribute("data-proof-text-align")).toBe("left");
    expect(body.querySelector("[data-block-id]")).toBeNull();
    expect(body.querySelector(".ProseMirror-widget, [data-proof]")).toBeNull();
    // The post's reference pass ran over the copies: the reference opens its page and draws the
    // name its target answers.
    const reference = rows[0]?.querySelector<HTMLAnchorElement>("a[data-dispatch-ref]");
    expect(reference?.getAttribute("data-dispatch-ref")).toBe("dispatch://INFRA-12");
    expect(reference?.getAttribute("href")).toBe("/issues/INFRA-12");
    // The address's words give way to the name its target answers: the issue's key.
    await waitFor(() => expect(reference?.textContent).not.toContain("dispatch://"));
    expect(reference?.textContent).toContain("INFRA-12");

    // A peer changes a cell; the table shows the change at once, under the same sort.
    const yTable = peer
      .getXmlFragment("prosemirror")
      .toArray()
      .find(
        (child): child is Y.XmlElement =>
          child instanceof Y.XmlElement && child.nodeName === "table"
      );
    if (yTable === undefined) throw new Error("the peer holds no table");
    // The first body row's first cell's paragraph's text: cherry, in the order of the document.
    const yRow = yTable.get(1) as Y.XmlElement;
    const yCell = yRow.get(0) as Y.XmlElement;
    const yText = (yCell.get(0) as Y.XmlElement).get(0) as Y.XmlText;
    expect(yText.toString()).toBe("cherry");
    await act(async () => {
      peer.transact(() => {
        yText.delete(0, yText.length);
        yText.insert(0, "avocado");
      });
      await settled();
    });
    expect(handle.view.state.doc.textContent).toContain("avocado");
    expect(projected(frame)).toEqual(["apple", "avocado", "banana", "date"]);
    expect(frame.getAttribute("data-markdown-table-active")).toBe("true");
  } finally {
    await done();
  }
});

test("a copy of a sorted table writes its rows in the order they show, and one of a table not frozen is ProseMirror's", async () => {
  const user = userEvent.setup();
  const { done, frame, handle } = await editorWith(FRUIT);
  try {
    await user.click(headerControl(frame, 0, "Sort by Fruit"));
    const sorted = ["Fruit", "apple", "banana", "cherry", "date"];

    // The whole table, from the editor's content: ProseMirror hands the copy to the frames'.
    const whole = document.createRange();
    whole.selectNode(frame);
    select(whole);
    const fromEditor = copyAt(handle.view.dom);
    expect(fromEditor.defaultPrevented).toBe(true);
    const text = fromEditor.clipboardData?.getData("text/plain") ?? "";
    expect(firstCells(text)).toEqual(sorted);
    const html = document.createElement("div");
    html.innerHTML = fromEditor.clipboardData?.getData("text/html") ?? "";
    expect(
      [...html.querySelectorAll("tr")].map((row) => row.firstElementChild?.textContent)
    ).toEqual(sorted);
    for (const word of ["rows", "Columns", "Search and filter", "Sort by", "Sorted by"]) {
      expect(text).not.toContain(word);
      expect(html.innerHTML).not.toContain(word);
    }

    // The rows that show, from inside the projected body, which ProseMirror never sees: the
    // frame hears the copy itself.
    const body = frame.querySelector("tbody[data-markdown-table-projected]");
    const firstShown = body?.querySelector("td p")?.firstChild;
    const lastShown = body?.querySelector("tr:last-child td:last-child p")?.firstChild;
    if (firstShown == null || lastShown == null) throw new Error("no row is shown");
    const shown = document.createRange();
    shown.setStart(firstShown, 0);
    shown.setEnd(lastShown, lastShown.textContent?.length ?? 0);
    select(shown);
    const fromRows = copyAt(firstShown.parentElement ?? frame);
    expect(fromRows.defaultPrevented).toBe(true);
    expect(firstCells(fromRows.clipboardData?.getData("text/plain") ?? "")).toEqual(sorted);

    // Once nothing is frozen, the table is ProseMirror's to copy, as the document holds it.
    await user.click(
      within(frame.querySelector<HTMLElement>("[data-markdown-table-bar]") ?? frame).getByRole(
        "button",
        { name: /^Sorted by Fruit/ }
      )
    );
    expect(frame.getAttribute("data-markdown-table-active")).toBe("false");
    act(() => {
      const { state } = handle.view;
      let at = -1;
      state.doc.forEach((node, offset) => {
        if (node.type.name === "table") at = offset;
      });
      handle.view.dispatch(state.tr.setSelection(NodeSelection.create(state.doc, at)));
    });
    select(whole);
    const unfrozen = copyAt(handle.view.dom);
    expect(unfrozen.clipboardData?.getData("text/html")).toContain("data-pm-slice");
    expect(firstCells(unfrozen.clipboardData?.getData("text/plain") ?? "")).not.toEqual(sorted);
  } finally {
    await done();
  }
});

// ProseMirror's own cut writes every row in the order of the document, then deletes the
// selection, which a frozen table refuses. The page's handler writes the cut as it writes a copy,
// and nothing is deleted: not the table, nor the words the selection takes before it.
test("a cut of a sorted table writes its rows in the order they show, and deletes nothing", async () => {
  const user = userEvent.setup();
  const ydoc = new Y.Doc();
  const { done, frame, handle } = await editorWith(`Words before the table.\n\n${FRUIT}`, ydoc);
  try {
    await user.click(headerControl(frame, 0, "Sort by Fruit"));
    const first = handle.view.state.doc;
    let updates = 0;
    ydoc.on("update", () => {
      updates += 1;
    });
    const sorted = ["apple", "banana", "cherry", "date"];
    const fruit = /apple|banana|cherry|date/g;

    const whole = document.createRange();
    whole.selectNode(frame);
    select(whole);
    const table = copyAt(handle.view.dom, "cut");
    expect(table.defaultPrevented).toBe(true);
    expect(firstCells(table.clipboardData?.getData("text/plain") ?? "")).toEqual([
      "Fruit",
      ...sorted,
    ]);

    const words = [...handle.view.dom.querySelectorAll("p")].find(
      (paragraph) => paragraph.textContent === "Words before the table."
    )?.firstChild;
    if (words == null) throw new Error("no words before the table");
    const across = document.createRange();
    across.setStart(words, 0);
    across.setEndAfter(frame);
    select(across);
    const both = copyAt(handle.view.dom, "cut");
    expect(both.defaultPrevented).toBe(true);
    for (const format of ["text/plain", "text/html"]) {
      const written = both.clipboardData?.getData(format) ?? "";
      expect(written, format).toContain("Words before the table.");
      expect(
        [...written.matchAll(fruit)].map(([word]) => word),
        format
      ).toEqual(sorted);
    }

    await act(settled);
    expect(handle.view.state.doc.eq(first), "a cut changed the document").toBe(true);
    expect(updates, "a cut sent an update").toBe(0);
  } finally {
    await done();
  }
});

// One handler writes a copy of every framed table a selection covers, a post's and a frozen one of
// the editor's alike, each with the rows that show in the order they show.
test("a copy across a sorted post table and a frozen editor table writes the rows each shows", async () => {
  const user = userEvent.setup();
  const { done, frame, handle } = await editorWith(FRUIT);
  const tableKey = `post-${crypto.randomUUID()}`;
  usedKeys.push(`${tableKey}:0`);
  const post = renderWithQueries(
    <div className="dispatch-markdown">
      <MarkdownBody
        markdown={"| Name |\n| --- |\n| fig |\n| plum |\n| kiwi |\n"}
        tableKey={tableKey}
      />
    </div>
  );
  try {
    await user.click(headerControl(frame, 0, "Sort by Fruit"));
    const postFrame = await waitFor(() => {
      const found = post.container.querySelector<HTMLElement>("[data-markdown-table-frame]");
      if (found?.querySelector("[data-markdown-table-bar] button") == null) {
        throw new Error("the post's table has no frame yet");
      }
      return found;
    });
    act(() => {
      updateTableView(`${tableKey}:0`, (current) => ({
        ...current,
        sort: { column: "Name", desc: true },
      }));
    });
    const both = document.createRange();
    both.setStartBefore(frame);
    both.setEndAfter(postFrame);
    select(both);
    const copy = copyAt(handle.view.dom);
    expect(copy.defaultPrevented).toBe(true);
    const shown = /apple|banana|cherry|date|fig|kiwi|plum/g;
    const order = ["apple", "banana", "cherry", "date", "plum", "kiwi", "fig"];
    for (const format of ["text/plain", "text/html"]) {
      const written = copy.clipboardData?.getData(format) ?? "";
      expect(
        [...written.matchAll(shown)].map(([word]) => word),
        format
      ).toEqual(order);
    }
  } finally {
    post.unmount();
    await done();
  }
});

// A header whose words are a worded Dispatch link keys its column by the link's address, as the
// table's node reads it, so its sort and its filter reach the model.
test("an editor table's header that is a worded Dispatch link sorts and filters its column", async () => {
  const user = userEvent.setup();
  const { done, frame } = await editorWith(
    [
      "| [the spec](dispatch://CORE-2/spec) | Kind |",
      "| --- | --- |",
      "| cherry | stone |",
      "| apple | pome |",
      "| banana | berry |",
      "",
    ].join("\n")
  );
  try {
    await user.click(headerControl(frame, 0, "Sort by CORE-2/spec"));
    expect(frame.querySelector("th")?.getAttribute("aria-sort")).toBe("ascending");
    expect(projected(frame)).toEqual(["apple", "banana", "cherry"]);

    const bar = within(
      frame.querySelector<HTMLElement>("[data-markdown-table-bar]") ?? document.body
    );
    await user.click(bar.getByRole("button", { name: "Search and filter" }));
    await user.click(headerControl(frame, 0, "Filter CORE-2/spec"));
    await user.click(screen.getByRole("option", { name: /^banana/ }));
    expect(projected(frame)).toEqual(["banana"]);
  } finally {
    await done();
  }
});

// The new issue page draws each note of a document as a row, from the note's words, and draws the
// document's one editor in the row being edited (`issue-page/StagedDocument.tsx`): a table of that
// row's block keeps one view in the row's words and in its editor, and a table of another row of
// the same document keeps a view of its own.
test("a row's words and its editor keep one view of a table of the row's block, and two rows of one document keep two", async () => {
  const user = userEvent.setup();
  const artifact = { id: crypto.randomUUID(), slug: "spec" };
  const issueKey = "CORE-1";
  const notes = ["note-a", "note-b"] as const;
  const wordsOf = (note: string) =>
    [`:::callout{#${note} kind="note"}`, `The words of ${note}.`, "", FRUIT, ":::"].join("\n");
  for (const note of notes) usedKeys.push(`${rowTablesOf(artifact, issueKey, note).tableKey}:0`);
  // Each row as the outline draws a block of a document (`tree-drafts.ts`'s `addDocumentBlocks`).
  const readings = renderWithQueries(
    <MemoryRouter>
      {notes.map((note) => (
        <div data-reading={note} key={note}>
          <RowText
            markdown={wordsOf(note)}
            row={blockNodeId(artifact.slug, note)}
            source={textSourceOf("artifact", artifact.id, issueKey)}
            tree={displayTree(wordsOf(note))}
          />
        </div>
      ))}
    </MemoryRouter>
  );
  const { done, drawFor, view } = await editorWith(
    notes.map(wordsOf).join("\n\n"),
    new Y.Doc(),
    rowTablesOf(artifact, issueKey, "note-a")
  );
  /** The frame of `note`'s table in its row's words, once its controls are drawn. */
  const reading = (note: string) =>
    waitFor(() => {
      const found = readings.container.querySelector<HTMLElement>(
        `[data-reading="${note}"] [data-markdown-table-frame]`
      );
      if (found?.querySelector("[data-markdown-table-bar] button") == null) {
        throw new Error(`the words of ${note} draw no frame yet`);
      }
      return found;
    });
  const sortOf = (frame: HTMLElement | undefined) =>
    frame?.querySelector("th")?.getAttribute("aria-sort") ?? null;
  try {
    const edited = [...view.container.querySelectorAll<HTMLElement>("[data-markdown-table-frame]")];
    expect(edited, "the editor draws a table for each note").toHaveLength(2);
    const [editedA, editedB] = edited;
    const [readA, readB] = [await reading("note-a"), await reading("note-b")];

    // A sort in the words of note-a's row sorts its table in that row's editor, and no other.
    await user.click(headerControl(readA, 0, "Sort by Fruit"));
    expect(sortOf(readA)).toBe("ascending");
    expect(sortOf(editedA), "the row's editor draws the row's table under another view").toBe(
      "ascending"
    );
    expect(editedA?.getAttribute("data-markdown-table-active")).toBe("true");
    expect(editedA === undefined ? [] : projected(editedA)).toEqual([
      "apple",
      "banana",
      "cherry",
      "date",
    ]);
    expect(sortOf(editedB), "the editor drew another row's table under this row's view").toBeNull();
    expect(sortOf(readB), "another row's words drew this row's view").toBeNull();

    // The editor drawn for note-b's row: its table there takes the view of note-b's words, both
    // ways, and note-a's table in the editor no longer takes the view of note-a's words.
    await act(async () => {
      drawFor(rowTablesOf(artifact, issueKey, "note-b"));
      await settled();
    });
    expect(sortOf(editedA), "the editor kept the row it left").toBeNull();
    expect(sortOf(editedB)).toBeNull();
    if (editedB === undefined) throw new Error("the editor draws no table for note-b");
    await user.click(headerControl(editedB, 0, "Sort by Fruit"));
    expect(sortOf(editedB)).toBe("ascending");
    expect(sortOf(readB), "the row's words draw the row's table under another view").toBe(
      "ascending"
    );
    expect(sortOf(readA), "a row's view went with its editor").toBe("ascending");
    expect(sortOf(editedA)).toBeNull();
  } finally {
    readings.unmount();
    await done();
  }
});
