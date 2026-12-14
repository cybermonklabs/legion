import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import type { NodeView, ProseMirrorNode } from "@legion/proof-editor/testing";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { onFakeClock, realClock, tick } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { requirementSchema } from "../../__tests__/requirement-blocks";
import { answerThreadReads } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { myRepliesOwnerQuery } from "../../api/queries";
import type { Artifact, Comment, IssueDetails, MyReplyThreadRow } from "../../api/types";
import { claimInboxOpenRenewal } from "../../lib/inbox-open-paint";
import type { CreateEditor, EditorHandle } from "../doc/editor";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DWELL_MS } from "../shell/useDwell";
import { installInboxApiMocks } from "./inbox-fixture";
import { mockMissingCommentReads } from "./inbox-page-fixture";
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
let getComment: Mock<typeof api.getComment>;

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
  getComment = mockMissingCommentReads();
});

afterEach(() => {
  getArtifact.mockRestore();
  getArtifactText.mockRestore();
  getIssue.mockRestore();
  getComment.mockRestore();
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
  createEditor?: (inner: CreateEditor) => CreateEditor,
  seed: (client: QueryClient) => void = () => {}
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
  for (const id of ["artifact-1", "artifact-2", "artifact-3", "artifact-4", "artifact-5"]) {
    client.setQueryData(["artifact", id, "text"], { markdown: "", version: null });
    client.setQueryData(["artifact", id, "blocks"], []);
    client.setQueryData(["artifact", id, "asks"], []);
  }
  client.setQueryData(["asks", "CORE-1"], []);
  seed(client);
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

function comment(id: string, body: string, replyTo: string | null = null): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "bob", kind: "user" },
    body,
    created_at: replyTo === null ? "2026-10-12T00:00:00Z" : "2026-10-12T01:00:00Z",
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: replyTo,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

const THREAD_READ = {
  comment: comment("comment-1", "The retry budget needs another attempt."),
  replies: [comment("comment-2", "Agreed; keep the lease.", "comment-1")],
};

test("an anchored thread reads and draws its replies, and no quote, before its document settles", async () => {
  jest.useFakeTimers();
  getArtifact.mockImplementation(() => new Promise(() => {}));
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread());
  try {
    await tick(0);
    expect(getComment.mock.calls[0]?.[0]).toBe("comment-1");
    expect(getArtifact).not.toHaveBeenCalled();
    expect(screen.getByText("The retry budget needs another attempt.")).toBeVisible();
    expect(screen.getByText("Agreed; keep the lease.")).toBeVisible();
    expect(view.container.querySelector("[data-inbox-thread-quote]")).toBeNull();
    await tick(DOCUMENT_SETTLE_MS * 2);
    expect(getArtifact).toHaveBeenCalledWith("artifact-1");
    expect(runtime.connections).toHaveLength(0);
    expect(runtime.editors).toHaveLength(0);
  } finally {
    view.unmount();
    realClock();
  }
});

test("a ready document starts no room or build while its thread read is held", async () => {
  jest.useFakeTimers();
  const held = Promise.withResolvers<typeof THREAD_READ>();
  getComment.mockImplementation(() => held.promise);
  const { runtime, view } = renderPane(issueThread());
  try {
    await tick(DOCUMENT_SETTLE_MS * 2);
    expect(getArtifact).toHaveBeenCalledWith("artifact-1");
    expect(getComment.mock.calls[0]?.[0]).toBe("comment-1");
    expect(runtime.connections).toHaveLength(0);
    expect(runtime.editors).toHaveLength(0);
    await act(async () => held.resolve(THREAD_READ));
    await tick(100);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(runtime.editors).toHaveLength(1));
  } finally {
    view.unmount();
    realClock();
  }
});

/** Draws the thread's block, `budget`, as the editor draws the block a thread is anchored to: its
 *  node view, holding the slot the thread is placed in. */
function drawAnchoredBlock(inner: CreateEditor): CreateEditor {
  return async (root, options) => {
    const handle = await inner(root, options);
    const schema = handle.view.state.schema;
    const paragraph = schema.node("paragraph", { blockId: "budget" }, [
      schema.text("Each lease gets three attempts."),
    ]);
    const nodeView = handle.view.props.nodeViews?.paragraph?.(
      paragraph,
      handle.view,
      () => 0,
      [],
      null as never
    );
    if (nodeView === undefined) throw new Error("no paragraph node view");
    root.replaceChildren(nodeView.dom);
    return handle;
  };
}

test("a successful document places the already drawn thread without replacing it, with no quote alone or under its block", async () => {
  const held = Promise.withResolvers<Artifact>();
  getArtifact.mockImplementation(() => held.promise);
  getComment.mockResolvedValue(THREAD_READ);
  // The pane draws the thread as the Inbox open that selected it, which waits for its paint.
  let releaseRenewal: (() => void) | undefined;
  let rendered: ReturnType<typeof renderPane> | undefined;
  try {
    releaseRenewal = claimInboxOpenRenewal();
    rendered = renderPane(issueThread(), drawAnchoredBlock);
    const { runtime, view } = rendered;
    // The completed text takes a fresh block once, for Chromium to time its paint: the block the
    // reader sees is that one, and placement must keep it and its thread.
    await waitFor(() =>
      expect(screen.getByText("Agreed; keep the lease.")).toHaveAttribute("elementtiming")
    );
    const turn = screen.getByText("Agreed; keep the lease.");
    const thread = turn.closest("[data-inbox-thread]");
    if (thread === null) throw new Error("the completed text stands in no thread");
    expect(thread.closest("[data-inbox-pane-early]")).not.toBeNull();
    expect(thread).toHaveTextContent("The retry budget needs another attempt.");
    // The quote is the document's own words, which the document brings, highlighted, as it places.
    expect(view.container.querySelector("[data-inbox-thread-quote]")).toBeNull();
    await act(async () => held.resolve(spec("artifact-1")));
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(thread.closest("[data-dispatch-thread-slot]")).not.toBeNull());
    expect(screen.getByText("Agreed; keep the lease.")).toBe(turn);
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(view.container.querySelector("[data-inbox-thread-quote]")).toBeNull();
    expect(view.container.querySelector("[data-inbox-placed]")).toHaveAttribute(
      "data-inbox-placed",
      "comment-1"
    );
  } finally {
    releaseRenewal?.();
    rendered?.view.unmount();
  }
});

test("placement keeps the reply the reader started, its focus and its caret", async () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const held = Promise.withResolvers<Artifact>();
  getArtifact.mockImplementation(() => held.promise);
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawAnchoredBlock);
  try {
    const user = userEvent.setup();
    const box = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await user.click(box);
    await user.paste("Half a reply");
    act(() => box.setSelectionRange(2, 6));
    await act(async () => held.resolve(spec("artifact-1")));
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(box.closest("[data-dispatch-thread-slot]")).not.toBeNull());
    expect(screen.getByRole("textbox", { name: "Reply" })).toBe(box);
    expect(box.value).toBe("Half a reply");
    expect(document.activeElement).toBe(box);
    expect([box.selectionStart, box.selectionEnd]).toEqual([2, 6]);
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

test("a document that cannot be read keeps the thread alone, with the reply the reader started, and then draws its quote", async () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const held = Promise.withResolvers<Artifact>();
  getArtifact.mockImplementation(() => held.promise);
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread());
  try {
    const user = userEvent.setup();
    const box = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    expect(view.container.querySelector("[data-inbox-thread-quote]")).toBeNull();
    await user.click(box);
    await user.paste("Half a reply");
    await act(async () => {
      held.reject(new Error("the document is gone"));
      await held.promise.catch(() => {});
    });
    const fallback = await waitFor(() => {
      const body = view.container.querySelector("[data-inbox-pane-fallback]");
      expect(body).not.toBeNull();
      return body;
    });
    expect(fallback?.querySelector("[data-inbox-thread-quote]")).toHaveTextContent(
      "three attempts"
    );
    expect(screen.getByRole("textbox", { name: "Reply" })).toBe(box);
    expect(box.value).toBe("Half a reply");
    expect(runtime.connections).toHaveLength(0);
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

test("a drawn document without the thread's block keeps the thread alone, with the reply the reader started", async () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(
    issueThread(),
    drawDocument([], '<h2 data-block-id="rollout">Rollout</h2>')
  );
  try {
    const user = userEvent.setup();
    const box = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await user.click(box);
    await user.paste("Half a reply");
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() =>
      expect(view.container.querySelector("[data-inbox-pane-fallback]")).not.toBeNull()
    );
    expect(screen.getByRole("textbox", { name: "Reply" })).toBe(box);
    expect(box.value).toBe("Half a reply");
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

/** A thread anchored in the issue's `n`th document, as a reader holding `j` passes it. */
function threadInDocument(n: number): MyReplyThreadRow {
  return issueThread({
    anchor: {
      artifact_id: `artifact-${n}`,
      block_id: `block-${n}`,
      mark_id: `mark-${n}`,
      orphaned: false,
      quote: `quote ${n}`,
      version: 1,
    },
    ref: `/issues/CORE-1/comments/thread-${n}`,
    thread_id: `thread-${n}`,
  });
}

test("holding j over five rows of five documents draws each row's thread and builds one editor", async () => {
  jest.useFakeTimers();
  getComment.mockImplementation(async (id) => ({
    comment: comment(id, `The root of ${id}.`),
    replies: [],
  }));
  const { rerender, runtime, view } = renderPane(threadInDocument(1));
  try {
    for (const n of [1, 2, 3, 4, 5]) {
      if (n > 1) rerender(threadInDocument(n));
      // Under the key's repeat, well inside the settle time.
      await tick(DOCUMENT_SETTLE_MS / 4);
      expect(screen.getByText(`The root of thread-${n}.`)).toBeVisible();
      expect(view.container.querySelector("[data-inbox-thread-quote]")).toBeNull();
    }
    expect(getArtifact).not.toHaveBeenCalled();
    await tick(DOCUMENT_SETTLE_MS * 2);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    expect(getArtifact.mock.calls).toEqual([["artifact-5"]]);
    act(() => runtime.sync());
    await waitFor(() => expect(runtime.editors).toHaveLength(1));
  } finally {
    view.unmount();
    realClock();
  }
});

test("an early thread is marked read by its newest reply's dwell on screen, never by its mount", async () => {
  const viewport = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  getComment.mockResolvedValue(THREAD_READ);
  const row = issueThread();
  const { view } = renderPane(row, undefined, (client) => {
    client.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, {
      as_of: "2026-10-12T02:00:00Z",
      limit: 0,
      offset: 0,
      rows: [row],
      total: 1,
    });
  });
  try {
    await screen.findByText("Agreed; keep the lease.");
    await onFakeClock(() => tick(DWELL_MS * 2));
    expect(mark).not.toHaveBeenCalled();
    const newest = document.querySelector('[data-inbox-thread-turn="comment-2"]')?.parentElement;
    if (newest === null || newest === undefined) throw new Error("the newest reply is not drawn");
    await onFakeClock(() => dwellOn(viewport, newest));
    expect(mark.mock.calls).toEqual([
      ["comment-1", { read_through: "2026-10-12T01:00:00Z" }, keyedAttempt],
    ]);
  } finally {
    view.unmount();
    viewport.restore();
  }
});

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
    // While the read is out, the pane shows the thread alone, and no skeleton.
    expect(screen.queryByRole("status", { name: "Opening CORE-1's document" })).toBeNull();
    expect(view.container.querySelector("[data-inbox-pane-early]")).not.toBeNull();
    await act(async () => {
      held.resolve(spec("artifact-1"));
      await held.promise;
    });
    await tick(DOCUMENT_SETTLE_MS * 2);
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

/** Where each turn of `THREAD_READ` stands down the column's content, each `TURN_HEIGHT` tall:
 *  alone above the document while it is read and built (the early stage), the reply being the
 *  thread's first unread message, and under the block holding the comment's mark once the
 *  document places the thread. */
const TURN_HEIGHT = 80;
const EARLY_TURNS: Record<string, number> = { "comment-1": 40, "comment-2": 200 };
const PLACED_TURNS: Record<string, number> = {
  "comment-1": MARK_AT + 60,
  "comment-2": MARK_AT + 160,
};
const PLACED_REPLY_AT = MARK_AT + 160;

/** Draws the section's heading and under it the thread's block, `budget`, as the editor draws a
 *  thread's block (`drawAnchoredBlock`), with the comment's mark in its text. */
function drawMarkedSection(inner: CreateEditor): CreateEditor {
  const anchored = drawAnchoredBlock(inner);
  return async (root, options) => {
    const handle = await anchored(root, options);
    const block = root.querySelector('[data-block-id="budget"]');
    if (block === null) throw new Error("the editor drew no block");
    block.innerHTML = 'Each lease gets <span data-id="mark-1">three attempts</span>.';
    const heading = document.createElement("h2");
    heading.dataset.blockId = "rollout";
    heading.textContent = "Rollout";
    root.prepend(heading);
    return handle;
  };
}

/**
 * Lays the column out as happy-dom does not: a box that scrolls (`whatScrolls`, which the early
 * stage's scroll to its first unread message walks), `height` tall at the top of the window, with
 * the heading `HEADING_AT` and the mark `MARK_AT` down its content and each turn where
 * `EARLY_TURNS` or `PLACED_TURNS` says, all moved up by the column's `scrollTop` and down by what
 * `grow` says grew above them. A wrapper the thread draws around one turn stands where the turn
 * does. Every other element keeps happy-dom's own box, which `restore` gives back.
 */
function layOutThread(height: number): { grow: (by: number) => void; restore: () => void } {
  const scroller = screen.getByTestId("inbox-pane-scroller");
  scroller.style.overflowY = "auto";
  Object.defineProperty(scroller, "clientHeight", { configurable: true, get: () => height });
  Object.defineProperty(scroller, "scrollHeight", { configurable: true, get: () => 10_000 });
  let grown = 0;
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const at = (top: number, tall: number) =>
      new DOMRect(0, top + grown - scroller.scrollTop, 400, tall);
    if (this === scroller) {
      return new DOMRect(0, 0, 400, height);
    }
    if (this.matches('[data-block-id="rollout"]')) {
      return at(HEADING_AT, 24);
    }
    if (this.matches('[data-id="mark-1"]')) {
      return at(MARK_AT, MARK_HEIGHT);
    }
    const turns = this.matches("[data-inbox-thread-turn]")
      ? [this]
      : [...this.querySelectorAll("[data-inbox-thread-turn]")];
    const turn = turns.length === 1 ? turns[0]?.getAttribute("data-inbox-thread-turn") : null;
    if (turn !== null && turn !== undefined) {
      const placed = this.closest("[data-dispatch-thread-slot]") !== null;
      return at((placed ? PLACED_TURNS : EARLY_TURNS)[turn] ?? 0, TURN_HEIGHT);
    }
    return real.call(this);
  });
  return {
    grow: (by) => {
      grown += by;
    },
    restore: () => rect.mockRestore(),
  };
}

/** Builds the document, waits on real turns - moving no clock - until it has placed the thread
 *  under its block, and lets the drawing passes that placement starts run. */
async function placeThread(
  runtime: ReturnType<typeof renderPane>["runtime"],
  container: HTMLElement
): Promise<void> {
  await waitFor(() => expect(runtime.connections).toHaveLength(1));
  act(() => runtime.sync());
  await onRealTurns(
    () => container.querySelector("[data-inbox-placed]") !== null,
    "the thread placed under its block"
  );
  for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
}

/** Where the element holding `text`, or the comment's mark, stands on the screen. */
function boxOf(container: HTMLElement, what: "mark" | "reply" | "root"): DOMRect {
  const element =
    what === "mark"
      ? container.querySelector('[data-id="mark-1"]')
      : container.querySelector(
          `[data-inbox-thread-turn="${what === "root" ? "comment-1" : "comment-2"}"]`
        );
  if (element === null) throw new Error(`the column drew no ${what}`);
  return element.getBoundingClientRect();
}

test("a thread placed under its block brings the comment's mark into view with its first unread reply where both fit", async () => {
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    // The early stage opens at the first unread reply, at the column's top.
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    // The mark stood above the column once the reply was kept at its top: it comes to the top,
    // the least move that brings it in, with the root and the reply under it.
    expect(scroller.scrollTop).toBe(MARK_AT);
    const mark = boxOf(view.container, "mark");
    expect(mark.top).toBeGreaterThanOrEqual(0);
    expect(mark.bottom).toBeLessThanOrEqual(COLUMN_HEIGHT);
    expect(boxOf(view.container, "root").top).toBeGreaterThanOrEqual(0);
    const reply = boxOf(view.container, "reply").top;
    expect(reply).toBeGreaterThanOrEqual(0);
    expect(reply).toBeLessThan(COLUMN_HEIGHT);
  } finally {
    view.unmount();
    layout.restore();
  }
});

test("a column too short for the mark and the first unread reply keeps the reply's start inside it, with the mark as near as that allows", async () => {
  // The reply's start stands 160 px under the mark's top: no column this short shows both.
  const short = 120;
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(short);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    // The reply's start on the column's last line, one move further would put it at the foot.
    expect(scroller.scrollTop).toBe(PLACED_REPLY_AT - (short - 1));
    expect(boxOf(view.container, "reply").top).toBe(short - 1);
    expect(boxOf(view.container, "mark").bottom).toBeLessThan(0);
  } finally {
    view.unmount();
    layout.restore();
  }
});

test("a wheel in the early stage leaves the reply where the reader left it once placed, with no mark brought in", async () => {
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    const reply = screen.getByText("Agreed; keep the lease.");
    act(() => {
      reply.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 40 }));
    });
    await placeThread(runtime, view.container);
    expect(scroller.scrollTop).toBe(PLACED_REPLY_AT);
    expect(boxOf(view.container, "reply").top).toBe(0);
    expect(boxOf(view.container, "mark").bottom).toBeLessThan(0);
  } finally {
    view.unmount();
    layout.restore();
  }
});

test("after the reader's key in the column, a drawing pass that moves the thread scrolls nothing", async () => {
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    const placedAt = scroller.scrollTop;
    act(() => {
      scroller.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "ArrowDown" }));
    });
    const writes = recordScrollWrites(scroller);
    scroller.scrollTop = placedAt;
    // A block above the section grows, which a pass of the placement would answer.
    layout.grow(100);
    act(() => {
      view.container.querySelector('[data-block-id="rollout"]')?.setAttribute("data-grown", "");
    });
    for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
    expect(writes).toEqual([placedAt]);
  } finally {
    view.unmount();
    layout.restore();
  }
});

test("a scroll of the column nothing on the page wrote stays where it was set through the next drawing pass", async () => {
  // On the fake clock, so the hold's quiet cannot end it while the row runs: only the scroll can.
  jest.useFakeTimers();
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    // A find-in-page jump, a link to a block or a script's `scrollIntoView`, reported as a
    // browser reports it; happy-dom reports no scroll itself.
    act(() => {
      scroller.scrollTop = 1500;
      scroller.dispatchEvent(new Event("scroll"));
    });
    act(() => {
      view.container.querySelector('[data-block-id="rollout"]')?.setAttribute("data-grown", "");
    });
    for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
    expect(scroller.scrollTop).toBe(1500);
  } finally {
    view.unmount();
    layout.restore();
    realClock();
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
