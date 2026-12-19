import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor";
import { NodeSelection, Y } from "@legion/proof-editor/testing";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useCallback, useEffect, useMemo, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { answerRequests } from "../../__tests__/network";
import { renderWithQueries } from "../../__tests__/query-provider";
import type { Artifact, IssueReferenceSummary } from "../../api/types";
import { loadMarkdownTableModel } from "../../components/MarkdownTableFrame";
import { EMPTY_TABLE_VIEW, updateTableView } from "../../components/markdown-table-state";
import { node as treeNode } from "../issue-page/decisions-filter/decisions-fixtures";
import type { TreeNode } from "../issue-page/issue-tree";
import { NodeRow } from "../issue-page/NodeRow";
import { NoTooltips } from "../issue-page/NoTooltips";
import { authorKind, CONTROL_LABELS } from "../issue-page/page-words";
import { blockNodeId } from "../issue-page/statement-rules";
import { type NodeEditing, type OnEditing, useNodeEditing } from "../issue-page/useNodeEditing";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { createEditor, type EditorHandle } from "./editor";
import { type EditorRowTables, useEditorTableFrames } from "./editor-table-frames";
import { compiledBlockSchema } from "./schema";

// The copied rows of a sorted table are painted by the shared renderer, whose Markdown engine
// loads lazily, and the rows run in random order, so the file loads it before its first row, and
// the part of a table's frame that builds its model, which loads apart too.
beforeAll(async () => {
  await Promise.all([warmMarkdownRenderer(), loadMarkdownTableModel()]);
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
  // The frames and their controls are a chunk of their own, which loads once the editor reports
  // its first table (`editor-table-frames-part.tsx`): a row presses them once they are in.
  await waitFor(() => {
    if (frame.querySelector("[data-markdown-table-header-controls] button") === null) {
      throw new Error("the editor's table frame has no controls yet");
    }
  });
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

    const rows = [...body.querySelectorAll("tr")];
    expect(rows.map((row) => row.getAttribute("data-markdown-table-row"))).toEqual([
      "1",
      "2",
      "0",
      "3",
    ]);
    expect(rows[0]?.querySelector("strong")?.textContent).toBe("apple");
    expect(rows[1]?.querySelector("a")?.getAttribute("href")).toBe("https://example.com/berry");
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
        taskComments={WHOLE_TEXT}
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

/** Runs `useNodeEditing` over `artifacts` and reports the `EditorRowTables` it hands the page
 *  when a row starts editing, with `edit` exposed to the caller. */
function OutlineEditingProbe({
  artifact,
  onEditRef,
  onRowTables,
}: {
  readonly artifact: Artifact;
  readonly onEditRef: (edit: NodeEditing["edit"]) => void;
  readonly onRowTables: (rowTables: EditorRowTables | undefined) => void;
}): ReactNode {
  const container = useRef<HTMLDivElement>(null);
  const artifacts = useMemo(() => new Map([[artifact.slug, artifact]]), [artifact]);
  const onEditing = useCallback<OnEditing>(
    (_artifactId, _handlers, rowTables) => {
      if (rowTables !== undefined) {
        usedKeys.push(`${rowTables.tableKey}:0`);
        onRowTables(rowTables);
      }
    },
    [onRowTables]
  );
  const { edit } = useNodeEditing({
    artifacts,
    container,
    onEditing,
    onOwnEdit: () => {},
    onReport: () => {},
  });
  onEditRef(edit);
  return <div ref={container} />;
}

// The new issue page draws each block of a document as a row (`NodeRow`), from the node's words,
// and starts editing through `useNodeEditing`, which hands the editor the block and table-view
// key from that same node: a block with an artifact source, a block with no source (before the
// tree read arrives), and an ask block (source `ask:<id>`) each keep one view in the row's words
// and in its editor, while other rows of the same document keep views of their own.
test("a row's words and its editor keep one view of a table from the same node, with or without a source and in an ask block", async () => {
  const user = userEvent.setup();
  const issueKey = "CORE-1";
  const artifact: Artifact = {
    created_at: "2026-01-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: crypto.randomUUID(),
    issue_key: issueKey,
    kind: "doc",
    name: "Spec",
    primary: true,
    project: "CORE",
    ref_key: `${issueKey}/spec`,
    session_id: null,
    slug: "spec",
    versions: [],
  };
  const calloutWords = (blockId: string) =>
    [`:::callout{#${blockId} kind="note"}`, `The words of ${blockId}.`, "", FRUIT, ":::"].join(
      "\n"
    );
  const askWords = `Which fruit?\n\n${FRUIT}`;
  const rows: readonly { readonly blockId: string; readonly node: TreeNode }[] = [
    {
      blockId: "note-a",
      node: treeNode({
        id: blockNodeId(artifact.slug, "note-a"),
        source: textSourceOf("artifact", artifact.id, issueKey),
        text: calloutWords("note-a"),
        tree: displayTree(calloutWords("note-a")),
        type: "callout",
      }),
    },
    {
      blockId: "note-b",
      node: treeNode({
        id: blockNodeId(artifact.slug, "note-b"),
        text: calloutWords("note-b"),
        type: "callout",
      }),
    },
    {
      blockId: "ask-1",
      node: treeNode({
        id: blockNodeId(artifact.slug, "ask-1"),
        source: textSourceOf("ask", "ask-record-1", issueKey),
        text: askWords,
        tree: displayTree(askWords),
        type: "ask",
      }),
    },
  ];
  const author = {
    kind: authorKind(undefined),
    name: CONTROL_LABELS.unknown_author,
    reader: false,
  };
  let editNode: NodeEditing["edit"] = () => {
    throw new Error("useNodeEditing did not mount");
  };
  let latestRowTables: EditorRowTables | undefined;
  const outline = renderWithQueries(
    <MemoryRouter>
      <ReferenceNamesProvider>
        <NoTooltips>
          <OutlineEditingProbe
            artifact={artifact}
            onEditRef={(edit) => {
              editNode = edit;
            }}
            onRowTables={(rowTables) => {
              latestRowTables = rowTables;
            }}
          />
          {rows.map(({ blockId, node }) => (
            <div data-reading={blockId} key={blockId}>
              <NodeRow
                author={author}
                body
                context={false}
                focused={false}
                isClosed={false}
                level={1}
                node={node}
                onFocus={() => {}}
                onPin={() => {}}
                onToggle={() => {}}
                ownAnswer={false}
                pinned={false}
                rowKey={blockId}
                tabStop={false}
              />
            </div>
          ))}
        </NoTooltips>
      </ReferenceNamesProvider>
    </MemoryRouter>
  );
  const editRow = async (index: number): Promise<EditorRowTables> => {
    const entry = rows[index];
    if (entry === undefined) throw new Error(`no row ${index}`);
    latestRowTables = undefined;
    await act(async () => {
      editNode(entry.blockId, entry.node);
      await settled();
    });
    if (latestRowTables === undefined) {
      throw new Error(`useNodeEditing reported no rowTables for ${entry.blockId}`);
    }
    return latestRowTables;
  };
  const firstRowTables = await editRow(0);
  const { done, drawFor, handle, view } = await editorWith(
    [
      calloutWords("note-a"),
      calloutWords("note-b"),
      ':::ask{#ask-1 urgency="high" multiple="false"}\nWhich fruit?\n:::',
    ].join("\n\n"),
    new Y.Doc(),
    firstRowTables
  );
  // Put a real table node inside the ask block too (valid under `relaxAskContentCheck`), so the
  // editor frames a table inside `<section data-block-id="ask-1">`.
  await act(async () => {
    const doc = handle.view.state.doc.toJSON() as DocumentJSON;
    const blocks = doc.content ?? [];
    const sampleTable = blocks
      .flatMap((block) => block.content ?? [])
      .find((child) => child.type === "table");
    const ask = blocks.find((block) => block.type === "ask" && block.attrs?.blockId === "ask-1");
    if (sampleTable === undefined || ask === undefined) throw new Error("missing table or ask");
    const askTable: DocumentJSON = {
      ...sampleTable,
      attrs: { ...sampleTable.attrs, blockId: "ask-tbl" },
    };
    handle.setDocumentJSON({
      ...doc,
      content: blocks.map((block) =>
        block === ask ? { ...ask, content: [...(ask.content ?? []), askTable] } : block
      ),
    });
    await settled();
  });
  /** The frame of `blockId`'s table in its row's words, once its controls are drawn. */
  const reading = (blockId: string) =>
    waitFor(() => {
      const found = outline.container.querySelector<HTMLElement>(
        `[data-reading="${blockId}"] [data-markdown-table-frame]`
      );
      if (found?.querySelector("[data-markdown-table-bar] button") == null) {
        throw new Error(`the words of ${blockId} draw no frame yet`);
      }
      return found;
    });
  const sortOf = (frame: HTMLElement | undefined) =>
    frame?.querySelector("th")?.getAttribute("aria-sort") ?? null;
  try {
    const edited = [...view.container.querySelectorAll<HTMLElement>("[data-markdown-table-frame]")];
    expect(edited, "the editor draws a table for each block").toHaveLength(3);
    const [editedA, editedB, editedAsk] = edited;
    // The editor's frames and their controls are a chunk of their own, which loads once the
    // editor reports its tables (`editor-table-frames-part.tsx`).
    await waitFor(() => {
      for (const frame of edited) {
        if (frame.querySelector("[data-markdown-table-header-controls] button") === null) {
          throw new Error("the editor's table frames have no controls yet");
        }
      }
    });
    const [readA, readB, readAsk] = [
      await reading("note-a"),
      await reading("note-b"),
      await reading("ask-1"),
    ];

    // A sort in note-a's words (artifact source) sorts its table in the editor, and no other.
    await user.click(headerControl(readA, 0, "Sort by Fruit"));
    expect(sortOf(readA)).toBe("ascending");
    expect(sortOf(editedA), "note-a's editor draws another view").toBe("ascending");
    expect(editedA?.getAttribute("data-markdown-table-active")).toBe("true");
    expect(editedA === undefined ? [] : projected(editedA)).toEqual([
      "apple",
      "banana",
      "cherry",
      "date",
    ]);
    expect(sortOf(editedB), "the editor drew note-b under note-a's view").toBeNull();
    expect(sortOf(readB), "note-b's words drew note-a's view").toBeNull();

    // Switch to note-b (no source): its editor table takes note-b's view both ways.
    const secondRowTables = await editRow(1);
    await act(async () => {
      drawFor(secondRowTables);
      await settled();
    });
    expect(sortOf(editedA), "the editor kept note-a after switching").toBeNull();
    expect(sortOf(editedB)).toBeNull();
    if (editedB === undefined) throw new Error("the editor draws no table for note-b");
    await user.click(headerControl(editedB, 0, "Sort by Fruit"));
    expect(sortOf(editedB)).toBe("ascending");
    expect(sortOf(readB), "note-b's words (no source) draw another view than its editor").toBe(
      "ascending"
    );
    expect(sortOf(readA), "note-a's view went with its editor").toBe("ascending");
    expect(sortOf(editedA)).toBeNull();

    // Switch to ask-1 (source `ask:<id>`): sorting in the ask's row sorts its table in the editor.
    const askRowTables = await editRow(2);
    await act(async () => {
      drawFor(askRowTables);
      await settled();
    });
    expect(sortOf(editedB), "the editor kept note-b after switching").toBeNull();
    expect(sortOf(editedAsk)).toBeNull();
    await user.click(headerControl(readAsk, 0, "Sort by Fruit"));
    expect(sortOf(readAsk)).toBe("ascending");
    expect(sortOf(editedAsk), "ask-1's editor draws another view than its row's words").toBe(
      "ascending"
    );
    expect(editedAsk === undefined ? [] : projected(editedAsk)).toEqual([
      "apple",
      "banana",
      "cherry",
      "date",
    ]);
  } finally {
    outline.unmount();
    await done();
  }
});
