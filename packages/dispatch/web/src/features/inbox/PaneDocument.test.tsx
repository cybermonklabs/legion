import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import type { NodeView, ProseMirrorNode } from "@legion/proof-editor/testing";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { requirementSchema } from "../../__tests__/requirement-blocks";
import { api } from "../../api/client";
import type { Artifact, IssueDetails, MyReplyThreadRow } from "../../api/types";
import type { CreateEditor, EditorHandle } from "../doc/editor";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installInboxApiMocks } from "./inbox-fixture";
import { DOCUMENT_SETTLE_MS } from "./PaneDocument";
import { ThreadPane } from "./ThreadPane";

/**
 * The reading pane over a comment on an issue's document (the in-document pane, R3): the
 * pane reads the document only once the selection has stood still, reads it once, and once the
 * section is placed brings the comment's own mark into view without moving the focus.
 */

// The thread's subject draws through the shared renderer, whose Markdown engine loads lazily,
// and the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

let getArtifact: Mock<typeof api.getArtifact>;
let getArtifactText: Mock<typeof api.getArtifactText>;
let getIssue: Mock<typeof api.getIssue>;
let listComments: Mock<typeof api.listComments>;

beforeEach(() => {
  getArtifact = spyOn(api, "getArtifact").mockImplementation(async (id) => spec(id));
  // The document's own admission reads its text again, past the pane's cached read.
  getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "",
    unsettled: false,
    version: null,
  });
  // The pane reads one field of the issue: whether it is closed, which it hands the document.
  getIssue = spyOn(api, "getIssue").mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
  listComments = spyOn(api, "listComments").mockResolvedValue([]);
});

afterEach(() => {
  getArtifact.mockRestore();
  getArtifactText.mockRestore();
  getIssue.mockRestore();
  listComments.mockRestore();
});

/** A document of issue CORE-1. */
function spec(id: string): Artifact {
  return {
    created_at: "2026-10-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: "CORE-1",
    kind: "doc",
    name: id === "artifact-1" ? "spec.md" : "notes.md",
    primary: id === "artifact-1",
    project: "CORE",
    ref_key: `CORE-1/${id}`,
    session_id: null,
    slug: id === "artifact-1" ? "spec" : "notes",
    versions: [],
  };
}

/** A comment thread on issue CORE-1, anchored to "three attempts" in its spec. The row carries
 *  `issue` and no `document`, as the server sends it for a thread of an issue. */
function issueThread(overrides: Partial<MyReplyThreadRow> = {}): MyReplyThreadRow {
  return {
    anchor: {
      artifact_id: "artifact-1",
      block_id: "budget",
      mark_id: "mark-1",
      orphaned: false,
      quote: "three attempts",
      version: 1,
    },
    issue: { key: "CORE-1", title: "Retry budget" },
    kind: "comment",
    priority_from: null,
    read_through: "2026-10-12T00:30:00Z",
    ref: "/issues/CORE-1/comments/comment-1",
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: "comment-2",
      kind: "reply",
    },
    resolved_priority: null,
    subject: "The retry budget",
    thread_id: "comment-1",
    unread: true,
    unread_count: 1,
    version: 1,
    ...overrides,
  };
}

/** The same issue's second thread, anchored in its other document. */
const NOTES_THREAD = issueThread({
  anchor: {
    artifact_id: "artifact-2",
    block_id: "lease",
    mark_id: "mark-2",
    orphaned: false,
    quote: "one lease",
    version: 1,
  },
  ref: "/issues/CORE-1/comments/comment-3",
  thread_id: "comment-3",
});

/** What the pane draws over its document, under its own section. `budget` sits far below the
 *  column's foot once `rollout` is at its top (`layOutColumn`). */
const DRAWN_DOCUMENT =
  '<h2 data-block-id="rollout">Rollout</h2>' +
  '<p data-block-id="budget">Each lease gets <span data-id="mark-1">three attempts</span>.</p>';

/** Draws `html`, `DRAWN_DOCUMENT` unless another is named, in the editor as the real one draws its
 *  blocks, and records each set of marks the document lights (`setActiveMarks`). The fake
 *  editor's view holds no schema to install the anchored block's node views on, and it builds no
 *  node view anyway, so the slot the thread is drawn in is left out: what these rows read is the
 *  column, not the slot. */
function drawDocument(
  active: string[][],
  html = DRAWN_DOCUMENT
): (inner: CreateEditor) => CreateEditor {
  return (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, { ...options, anchoredBlock: undefined });
    handle.setActiveMarks = (markIds) => {
      active.push([...markIds]);
    };
    root.innerHTML = html;
    return handle;
  };
}

/** Where the column's box, the section's heading and the comment's mark stand, in pixels. */
const COLUMN_HEIGHT = 300;
const HEADING_AT = 1000;
const MARK_AT = 2000;
const MARK_HEIGHT = 20;

/**
 * Lays the column out as happy-dom does not: its box `COLUMN_HEIGHT` tall at the top of the
 * window, the heading `HEADING_AT` and the mark `MARK_AT` down its content, each moved by the
 * column's `scrollTop`. Every other element keeps happy-dom's own box. Answers the function that
 * gives happy-dom its own boxes back.
 */
function layOutColumn(): () => void {
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scrolled =
      document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]')?.scrollTop ?? 0;
    if (this.matches('[data-testid="inbox-pane-scroller"]')) {
      return new DOMRect(0, 0, 400, COLUMN_HEIGHT);
    }
    if (this.matches('[data-block-id="rollout"]')) {
      return new DOMRect(0, HEADING_AT - scrolled, 400, 24);
    }
    if (this.matches('[data-id="mark-1"]')) {
      return new DOMRect(0, MARK_AT - scrolled, 120, MARK_HEIGHT);
    }
    return real.call(this);
  });
  return () => rect.mockRestore();
}

/** Every value the column's `scrollTop` is written, in order. */
function recordScrollWrites(column: HTMLElement): number[] {
  const writes: number[] = [];
  let value = 0;
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => value,
    set: (next: number) => {
      value = next;
      writes.push(next);
    },
  });
  return writes;
}

function renderPane(
  thread: MyReplyThreadRow,
  createEditor?: (inner: CreateEditor) => CreateEditor
) {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const runtime =
    createEditor === undefined
      ? fake.runtime
      : { ...fake.runtime, createEditor: createEditor(fake.runtime.createEditor) };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  // Every read the document makes but the one this file counts, `GET /api/v1/artifacts/{id}`,
  // answered from the cache under the document page's own keys.
  for (const id of ["artifact-1", "artifact-2"]) {
    client.setQueryData(["artifact", id, "text"], { markdown: "", version: null });
    client.setQueryData(["artifact", id, "blocks"], []);
    client.setQueryData(["artifact", id, "asks"], []);
  }
  client.setQueryData(["asks", "CORE-1"], []);
  const tree = (row: MyReplyThreadRow) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={runtime}>
          <MarginProvider>
            {/* The list beside the pane, which holds the focus while the reader walks it. */}
            <button type="button">The selected row</button>
            <ThreadPane thread={row} />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(thread));
  return {
    rerender: (row: MyReplyThreadRow) => view.rerender(tree(row)),
    runtime: fake,
    view,
  };
}

test("a row left within the settle time reads no document", async () => {
  // On the fake clock from before the first render, so the settle is a timer this row moves the
  // clock past rather than a wait of its own.
  jest.useFakeTimers();
  const { rerender, view } = renderPane(issueThread());
  try {
    await tick(DOCUMENT_SETTLE_MS / 2);
    rerender(NOTES_THREAD);
    await tick(DOCUMENT_SETTLE_MS * 2);
    await waitFor(() => expect(getArtifact).toHaveBeenCalledWith("artifact-2"));
    // The first row was left before the pane settled on it, so its document was never read.
    expect(getArtifact.mock.calls).toEqual([["artifact-2"]]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("a settled row reads its document once", async () => {
  jest.useFakeTimers();
  const held = Promise.withResolvers<Artifact>();
  getArtifact.mockImplementation(() => held.promise);
  const { view } = renderPane(issueThread());
  try {
    await tick(DOCUMENT_SETTLE_MS - 50);
    expect(getArtifact).not.toHaveBeenCalled();
    await tick(DOCUMENT_SETTLE_MS);
    expect(getArtifact.mock.calls).toEqual([["artifact-1"]]);
    // While the read is out, the pane says which document it is opening: the issue's, since the
    // anchor names no document.
    screen.getByRole("status", { name: "Opening CORE-1's document" });
    await act(async () => {
      held.resolve(spec("artifact-1"));
      await held.promise;
    });
    await tick(DOCUMENT_SETTLE_MS * 2);
    expect(screen.queryByRole("status", { name: "Opening CORE-1's document" })).toBeNull();
    expect(getArtifact.mock.calls).toEqual([["artifact-1"]]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("the mark comes into view after the section is placed", async () => {
  const active: string[][] = [];
  const restoreLayout = layOutColumn();
  const { runtime, view } = renderPane(issueThread(), drawDocument(active));
  try {
    const writes = recordScrollWrites(screen.getByTestId("inbox-pane-scroller"));
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(writes.length).toBeGreaterThanOrEqual(2));
    // First the section: the heading at the column's top.
    expect(writes[0]).toBe(HEADING_AT);
    // Then the mark, which that left far below the column's foot, brought up to the foot.
    const markInView = MARK_AT + MARK_HEIGHT - COLUMN_HEIGHT;
    expect(writes[1]).toBe(markInView);
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(markInView));
    const mark = view.container.querySelector('[data-id="mark-1"]');
    if (mark === null) throw new Error("the document drew no mark");
    const box = mark.getBoundingClientRect();
    expect(box.top).toBeGreaterThanOrEqual(0);
    expect(box.bottom).toBeLessThanOrEqual(COLUMN_HEIGHT);
    // The mark the column brought into view is the one the document lights.
    expect(active).toContainEqual(["mark-1"]);
  } finally {
    view.unmount();
    restoreLayout();
  }
});

test("bringing the mark into view moves no focus", async () => {
  const restoreLayout = layOutColumn();
  const { runtime, view } = renderPane(issueThread(), drawDocument([]));
  try {
    const row = screen.getByRole("button", { name: "The selected row" });
    act(() => row.focus());
    expect(document.activeElement).toBe(row);
    const writes = recordScrollWrites(screen.getByTestId("inbox-pane-scroller"));
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(writes).toContain(MARK_AT + MARK_HEIGHT - COLUMN_HEIGHT));
    expect(document.activeElement).toBe(row);
  } finally {
    view.unmount();
    restoreLayout();
  }
});

/** The document where the comment's block stands before any heading, as the editor draws it: the
 *  block has no section, so the column opens at the document's start. */
const HEADINGLESS_DOCUMENT =
  '<p data-block-id="budget">Each lease gets <span data-id="mark-1">three attempts</span>.</p>' +
  '<h2 data-block-id="rollout">Rollout</h2>';

/** Where the item before left the column, where the comment's mark stands down that document,
 *  inside the column's first screen, and where the browser's find moves the column, the mark
 *  still in view there, in pixels. */
const LEFT_AT = 700;
const START_MARK_AT = 160;
const FOUND_AT = 120;

// happy-dom lays nothing out, so the column's box and the mark's are the ones stated, the mark's
// moved by the column's scroll. The row is on the fake clock from its first render, so the
// placement's quiet (`pane-placement.ts`) is a timer only the row moves, and the drawing after the
// move still finds the placement on.
test("a column opened at the start of the document keeps a move it did not make when the document draws again", async () => {
  jest.useFakeTimers();
  let markReads = 0;
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scrolled =
      document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]')?.scrollTop ?? 0;
    if (this.matches('[data-testid="inbox-pane-scroller"]')) {
      return new DOMRect(0, 0, 400, COLUMN_HEIGHT);
    }
    if (this.matches('[data-id="mark-1"]')) {
      markReads += 1;
      return new DOMRect(0, START_MARK_AT - scrolled, 120, MARK_HEIGHT);
    }
    return real.call(this);
  });
  const { runtime, view } = renderPane(issueThread(), drawDocument([], HEADINGLESS_DOCUMENT));
  try {
    const column = screen.getByTestId("inbox-pane-scroller");
    // The column is one scroller that outlives each row: it stands where the item before left it.
    column.scrollTop = LEFT_AT;
    await tick(DOCUMENT_SETTLE_MS);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(column.scrollTop).toBe(0));
    // The browser's find bringing the document's foot into view, or a script's `scrollIntoView`:
    // it moves the column's scroll and nothing else - no press, wheel, touch or key in the
    // column, and none of the page's own place-keeping.
    column.scrollTop = FOUND_AT;
    const heading = view.container.querySelector('[data-block-id="rollout"]');
    if (heading === null) throw new Error("the document drew no heading");
    // The editor draws a block further down. The pass that answers it measures the mark only
    // while the placement may still write the column (`bringMarkIntoView`), so a mark measured
    // again says that pass was placed.
    const measured = markReads;
    await act(async () => {
      heading.insertAdjacentHTML("afterend", '<p data-block-id="canary">One pod first.</p>');
    });
    expect(markReads).toBeGreaterThan(measured);
    expect(column.scrollTop, "the column stays where the find moved it").toBe(FOUND_AT);
  } finally {
    realClock();
    view.unmount();
    rect.mockRestore();
  }
});

/** The document where a fold of `plan` hides its section, as the editor draws it: each hidden
 *  block carries the fold's attribute, the section's heading `rollout` stands inside a hidden
 *  quote, and `budget`, the block the column is opened at, inside a hidden list. */
const FOLDED_DOCUMENT =
  '<h1 data-block-id="plan">Plan</h1>' +
  `<blockquote data-block-id="quote" ${OUTLINE_HIDDEN_ATTR}="" hidden="until-found">` +
  '<h2 data-block-id="rollout">Rollout</h2></blockquote>' +
  `<ul data-block-id="list" ${OUTLINE_HIDDEN_ATTR}="" hidden="until-found">` +
  '<li><p data-block-id="budget">Each lease gets three attempts.</p></li></ul>';

// happy-dom lays nothing out, so each box is the one stated, from the top of the column's content,
// which moves up as the column scrolls: each hidden block a box of no height where the fold
// closes, and the heading and the block far below it, where the browser would lay out what the
// fold hides.
test("the section bar of a section a fold hides stands at the fold, reading no box the fold hides", async () => {
  const owned: string[] = [];
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scrolled =
      document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]')?.scrollTop ?? 0;
    const at = (top: number, height = 0) => new DOMRect(0, top - scrolled, 400, height);
    if (this.matches('[data-testid="inbox-pane-scroller"]')) {
      return new DOMRect(0, 0, 400, COLUMN_HEIGHT);
    }
    if (this.matches('[data-testid="inbox-pane-scroller"] > div > .pl-3')) {
      return at(0);
    }
    if (this.matches('[data-block-id="quote"]')) {
      return at(160);
    }
    if (this.matches('[data-block-id="list"]')) {
      return at(172);
    }
    if (this.matches('[data-block-id="rollout"], [data-block-id="budget"]')) {
      owned.push(this.getAttribute("data-block-id") ?? "");
      return at(700, 30);
    }
    return real.call(this);
  });
  const { runtime, view } = renderPane(issueThread(), drawDocument([], FOLDED_DOCUMENT));
  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    const bar = await screen.findByTestId("pane-section-bar");
    // From the hidden quote that holds the heading to the foot of the hidden list that holds the
    // block: 160 px down the content, and 12 px tall.
    expect(bar.style.top).toBe("160px");
    expect(bar.style.height).toBe("12px");
    expect(owned).toEqual([]);
  } finally {
    view.unmount();
    rect.mockRestore();
  }
});

/** The document where a fold of `rollout` hides its section, as the editor draws it: the hidden
 *  list carries the fold's attribute, and the comment's mark stands inside it. */
const FOLDED_MARK_DOCUMENT =
  '<h2 data-block-id="rollout">Rollout</h2>' +
  `<ul data-block-id="list" ${OUTLINE_HIDDEN_ATTR}="" hidden="until-found">` +
  '<li><p data-block-id="budget">Each lease gets <span data-id="mark-1">three attempts</span>.' +
  "</p></li></ul>";

/** Where the hidden list stands down the column's content: a box of no height where the fold
 *  closes, above `MARK_AT`, where the browser would lay out the mark the fold hides. */
const FOLD_AT = 1600;

// happy-dom lays nothing out, so each box is the one stated, each moved by the column's scroll.
test("a mark a fold hides is brought into view at its fold, reading none of its own boxes", async () => {
  let markReads = 0;
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scrolled =
      document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]')?.scrollTop ?? 0;
    if (this.matches('[data-testid="inbox-pane-scroller"]')) {
      return new DOMRect(0, 0, 400, COLUMN_HEIGHT);
    }
    if (this.matches('[data-block-id="rollout"]')) {
      return new DOMRect(0, HEADING_AT - scrolled, 400, 24);
    }
    if (this.matches('[data-block-id="list"]')) {
      return new DOMRect(0, FOLD_AT - scrolled, 400, 0);
    }
    if (this.matches('[data-id="mark-1"]')) {
      markReads += 1;
      return new DOMRect(0, MARK_AT - scrolled, 120, MARK_HEIGHT);
    }
    return real.call(this);
  });
  const { runtime, view } = renderPane(issueThread(), drawDocument([], FOLDED_MARK_DOCUMENT));
  try {
    const writes = recordScrollWrites(screen.getByTestId("inbox-pane-scroller"));
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(writes.length).toBeGreaterThanOrEqual(2));
    // First the section: the heading at the column's top.
    expect(writes[0]).toBe(HEADING_AT);
    // Then the mark, at its fold, which that left below the column's foot, brought up to the foot.
    expect(writes[1]).toBe(FOLD_AT - COLUMN_HEIGHT);
    expect(markReads).toBe(0);
  } finally {
    view.unmount();
    rect.mockRestore();
  }
});

// The coverage marks of a requirement are the Spec panel's alone: a pane's editor draws a
// requirement as the typed block's own view draws it, with no slot for a mark. The fake editor's
// view holds no schema to install the anchored block's node views on, so the thread's anchor is
// left out, as `drawDocument` leaves it out.
test("the pane's editor draws a requirement with no slot", async () => {
  const { runtime, view } = renderPane(
    issueThread(),
    (inner) => (root, options) => inner(root, { ...options, anchoredBlock: undefined })
  );
  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(runtime.editors).toHaveLength(1));
    const nodeViews = runtime.editors[0]?.viewProps.nodeViews as Record<
      string,
      ((node: ProseMirrorNode) => NodeView) | undefined
    >;
    const drawn = nodeViews.requirement?.(
      requirementSchema.node("requirement", { blockId: "r1" }, [
        requirementSchema.node("paragraph", null, [
          requirementSchema.text("The page draws each requirement once."),
        ]),
      ])
    ).dom as HTMLElement | undefined;
    expect(drawn?.dataset.blockId, "the editor drew no requirement").toBe("r1");
    expect(drawn?.querySelectorAll("[data-requirement-slot]")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});
