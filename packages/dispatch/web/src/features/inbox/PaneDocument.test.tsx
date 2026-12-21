import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import type { NodeView, ProseMirrorNode } from "@legion/proof-editor/testing";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { onFakeClock, onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { nextFrame } from "../../__tests__/frames";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { requirementSchema } from "../../__tests__/requirement-blocks";
import { installResizeObserver, type ResizeControl } from "../../__tests__/scroll-box";
import { answerThreadReads } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { myRepliesOwnerQuery } from "../../api/queries";
import type { Artifact, Comment, IssueDetails, MyReplyThreadRow } from "../../api/types";
import type { CreateEditor, EditorHandle } from "../doc/editor";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DWELL_MS } from "../shell/useDwell";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { COLUMN_LIMIT_MS, DOCUMENT_SETTLE_MS } from "./column-limit";
import { installInboxApiMocks } from "./inbox-fixture";
import { mockMissingCommentReads } from "./inbox-page-fixture";
import {
  DocumentOwner,
  DocumentPane,
  type DocumentPaneProps,
  EARLY_READ_GRACE_MS,
  type PaneThread,
} from "./PaneDocument";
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

/** Reads the page with `read` at the end of each commit that draws it, once every layout effect of
 *  that commit has run: what the browser paints for that commit, since it paints no sooner, while
 *  a passive effect can run after that paint. */
function AtCommitEnd({ children, read }: { children: ReactNode; read: () => void }): ReactNode {
  useLayoutEffect(() => read());
  return children;
}

function renderPane(
  thread: MyReplyThreadRow,
  createEditor?: (inner: CreateEditor) => CreateEditor,
  seed: (client: QueryClient) => void = () => {},
  atCommitEnd: () => void = () => {}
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
    <AtCommitEnd read={atCommitEnd}>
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
    </AtCommitEnd>
  );
  const view = render(tree(thread));
  return {
    client,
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

// A thread read answered within the open's target is the open's normal case: its first draw comes
// before the editor's build, even where the document is ready first.
test("a thread whose read answers within the open's target draws before its ready document is built", async () => {
  jest.useFakeTimers();
  const documentRead = Promise.withResolvers<Artifact>();
  getArtifact.mockImplementation(() => documentRead.promise);
  const second = Promise.withResolvers<typeof SECOND_THREAD_READ>();
  getComment.mockImplementation((id) =>
    id === "comment-5" ? second.promise : new Promise(() => {})
  );
  const { rerender, runtime, view } = renderPane(issueThread());
  try {
    // The column has settled on the document, whose read is still out, when the reader moves to
    // its next thread: that document is ready the moment its read lands.
    await tick(DOCUMENT_SETTLE_MS * 2);
    act(() => rerender(SECOND_THREAD));
    await act(async () => documentRead.resolve(spec("artifact-1")));
    await tick(EARLY_READ_GRACE_MS / 2);
    expect(runtime.connections).toHaveLength(0);
    await act(async () => second.resolve(SECOND_THREAD_READ));
    await onRealTurns(
      () => screen.queryByText("Only while it renews.") !== null,
      "the second thread drawn"
    );
    expect(runtime.connections).toHaveLength(0);
    // The thread's first content is drawn two frames on, and the document is built then.
    await tick(100);
    await onRealTurns(
      () => runtime.connections.length === 1,
      "the document built once the thread drew"
    );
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
  let rendered: ReturnType<typeof renderPane> | undefined;
  try {
    rendered = renderPane(issueThread(), drawAnchoredBlock);
    const { runtime, view } = rendered;
    // The selected thread's text is built tagged, and placement must keep that block and its
    // thread.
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
    expect(
      view.container.querySelector(
        '[data-dispatch-thread-anchor="budget"] [data-inbox-thread="comment-1"]'
      )
    ).not.toBeNull();
  } finally {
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

/** Where each turn of `THREAD_READ` and `SECOND_THREAD_READ` stands down the column's content,
 *  each `TURN_HEIGHT` tall: alone above the document while it is read and built (the early
 *  stage), the reply being the thread's first unread message, and under the block holding the
 *  comment's mark once the document places the thread. The second thread's reply stands lower
 *  than the first's, so only its own opening scroll brings it to the column's top. */
const TURN_HEIGHT = 80;
const EARLY_TURNS: Record<string, number> = {
  "comment-1": 40,
  "comment-2": 200,
  "comment-5": 40,
  "comment-6": 260,
};
const PLACED_TURNS: Record<string, number> = {
  "comment-1": MARK_AT + 60,
  "comment-2": MARK_AT + 160,
  "comment-5": MARK_AT + 60,
  "comment-6": MARK_AT + 160,
};
const PLACED_REPLY_AT = MARK_AT + 160;
/** Where another range of the thread's block stands, which a live refresh can anchor the comment
 *  to as `mark-1b`. */
const MARK_B_AT = MARK_AT - 100;
/** How tall the quote a fallen-back thread draws above its turns stands. */
const QUOTE_HEIGHT = 40;
/** How tall the card a fallen-back thread draws stands at the top of the column's content: its
 *  subject, its quote and every turn of either thread. */
const CARD_HEIGHT = 400;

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

/** How far below `budget` the document's second anchored block, `limits`, stands, with its own
 *  comment's mark `mark-5` and any thread placed under it. */
const LIMITS_BELOW = 600;

/** Draws the section's heading and under it two blocks a thread can hang under, `budget` and
 *  `limits`, each with its comment's mark in its text. ProseMirror draws the block the thread's
 *  slot is in with the anchored node view and every other block plainly, and draws each again
 *  when the editor's props change, as a move of the slot changes them; the fake editor does
 *  neither, so this draws both blocks again on every change of its props. */
function drawTwoMarkedBlocks(inner: CreateEditor): CreateEditor {
  return async (root, options) => {
    const handle = await inner(root, options);
    const schema = handle.view.state.schema;
    const blocks = [
      { blockId: "budget", words: 'Each lease gets <span data-id="mark-1">three attempts</span>.' },
      { blockId: "limits", words: 'Each worker holds <span data-id="mark-5">one lease</span>.' },
    ];
    const draw = () =>
      blocks.map(({ blockId, words }) => {
        const nodeView = handle.view.props.nodeViews?.paragraph?.(
          schema.node("paragraph", { blockId }, [schema.text("words")]),
          handle.view,
          () => 0,
          [],
          null as never
        );
        if (nodeView === undefined) throw new Error("no paragraph node view");
        const block = nodeView.dom.matches(`[data-block-id="${blockId}"]`)
          ? nodeView.dom
          : nodeView.dom.querySelector(`[data-block-id="${blockId}"]`);
        if (!(block instanceof HTMLElement)) throw new Error(`the editor drew no ${blockId}`);
        block.innerHTML = words;
        return nodeView;
      });
    let drawn = draw();
    const heading = document.createElement("h2");
    heading.dataset.blockId = "rollout";
    heading.textContent = "Rollout";
    root.replaceChildren(heading, ...drawn.map((nodeView) => nodeView.dom));
    const setProps = handle.view.setProps.bind(handle.view);
    handle.view.setProps = (next) => {
      setProps(next);
      // The new drawing stands before the old views are let go, so the slot moves into its new
      // block and never leaves the document between the two.
      const again = draw();
      for (const [index, nodeView] of drawn.entries()) {
        const fresh = again[index];
        if (fresh !== undefined) nodeView.dom.replaceWith(fresh.dom);
      }
      for (const nodeView of drawn) nodeView.destroy?.();
      drawn = again;
    };
    return handle;
  };
}

interface ThreadLayout {
  /** Moves everything in the column down `by` pixels more, as what grows above it does. */
  readonly grow: (by: number) => void;
  readonly restore: () => void;
}

/**
 * Lays the column out as happy-dom does not: a box that scrolls (`whatScrolls`, which the early
 * stage's scroll to its first unread message walks), `height` tall at the top of the window, with
 * the heading `HEADING_AT` and the mark `MARK_AT` down its content and each turn where
 * `EARLY_TURNS` or `PLACED_TURNS` says, all moved up by the column's `scrollTop` and down by what
 * `grow` says grew above them; a thread standing alone with its quote stands `QUOTE_HEIGHT`
 * lower, in a card `CARD_HEIGHT` tall at the top. A wrapper the thread draws around one turn
 * stands where the turn does. Every other element keeps happy-dom's own box, which `restore`
 * gives back.
 */
function layOutThread(height: number): ThreadLayout {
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
    if (this.matches('[data-id="mark-1b"]')) {
      return at(MARK_B_AT, MARK_HEIGHT);
    }
    if (this.matches('[data-id="mark-5"]')) {
      return at(MARK_AT + LIMITS_BELOW, MARK_HEIGHT);
    }
    if (this.matches("[data-inbox-pane-fallback]")) {
      return at(0, CARD_HEIGHT);
    }
    const turns = this.matches("[data-inbox-thread-turn]")
      ? [this]
      : [...this.querySelectorAll("[data-inbox-thread-turn]")];
    const turn = turns.length === 1 ? turns[0]?.getAttribute("data-inbox-thread-turn") : null;
    if (turn !== null && turn !== undefined) {
      const slot = this.closest("[data-dispatch-thread-slot]");
      if (slot !== null) {
        const below =
          slot.closest('[data-dispatch-thread-anchor="limits"]') === null ? 0 : LIMITS_BELOW;
        return at((PLACED_TURNS[turn] ?? 0) + below, TURN_HEIGHT);
      }
      const quoted =
        scroller.querySelector("[data-inbox-thread-quote]") === null ? 0 : QUOTE_HEIGHT;
      return at((EARLY_TURNS[turn] ?? 0) + quoted, TURN_HEIGHT);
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

/** The thread's element once placed: the pane moves it whole into the holder it draws in the slot
 *  its block's node view gives (`ThreadHost`), whether or not the thread's own read has answered. */
const PLACED_THREAD = "[data-dispatch-thread-slot] > div > div";

/** Builds the document, waits on real turns until it has placed the thread under its block, and
 *  lets the drawing passes that placement starts run. On a clock the row holds, the column's
 *  settle (`DOCUMENT_SETTLE_MS`), the timer between its draw and its document's build, is spent
 *  first, and no wait after it moves the clock. */
async function placeThread(runtime: FakeDocumentRuntime, container: HTMLElement): Promise<void> {
  if (jest.isFakeTimers()) await tick(DOCUMENT_SETTLE_MS);
  await onRealTurns(() => runtime.connections.length === 1, "the document's one connection");
  act(() => runtime.sync());
  await onRealTurns(
    () => container.querySelector(PLACED_THREAD) !== null,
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

/** `Element.moveBefore` as a browser with the atomic move has it, standing in for happy-dom's
 *  missing one: the node moves as a removal and an insertion do, so a selection inside it is put
 *  at the old place's parent, as a removal puts every live range. Gives the restore. */
function installMoveBefore(): () => void {
  const own = Object.getOwnPropertyDescriptor(Element.prototype, "moveBefore");
  Object.defineProperty(Element.prototype, "moveBefore", {
    configurable: true,
    value(this: Element, node: Node, child: Node | null) {
      const selection = document.getSelection();
      const within =
        selection !== null &&
        selection.rangeCount > 0 &&
        selection.anchorNode !== null &&
        node.contains(selection.anchorNode);
      const parent = node.parentNode;
      this.insertBefore(node, child);
      if (within && parent !== null) selection?.collapse(parent, 0);
    },
  });
  return () => {
    if (own === undefined) Reflect.deleteProperty(Element.prototype, "moveBefore");
    else Object.defineProperty(Element.prototype, "moveBefore", own);
  };
}

// A reader who selects words of the thread while it stands alone keeps them once the document
// places it under its block: the words keep their node, and the selection stays on them, whether
// the browser moves the thread's element with its atomic move or by inserting it again.
test.each(["the atomic move", "an insertion"] as const)(
  "a selection in the early stage's root stays on its words once the thread is placed, by %s",
  async (move) => {
    getComment.mockResolvedValue(THREAD_READ);
    const restoreMove = move === "the atomic move" ? installMoveBefore() : () => {};
    const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
    const layout = layOutThread(COLUMN_HEIGHT);
    try {
      const scroller = screen.getByTestId("inbox-pane-scroller");
      await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
      const body = view.container.querySelector(
        '[data-inbox-pane-early] [data-inbox-thread-turn="comment-1"] [data-inbox-open-body] p'
      );
      const words =
        body === null ? null : document.createTreeWalker(body, NodeFilter.SHOW_TEXT).nextNode();
      if (words === null || (words.nodeValue ?? "").length < 8) {
        throw new Error("the early stage's root shows no words to select");
      }
      document.getSelection()?.setBaseAndExtent(words, 2, words, 8);
      const selected = document.getSelection()?.toString();
      await placeThread(runtime, view.container);
      expect(view.container.querySelector(PLACED_THREAD)?.contains(words)).toBe(true);
      const selection = document.getSelection();
      expect(selection?.anchorNode === words && selection.focusNode === words).toBe(true);
      expect(selection?.toString()).toBe(selected);
    } finally {
      document.getSelection()?.removeAllRanges();
      view.unmount();
      layout.restore();
      restoreMove();
    }
  }
);

test("a column too short to show the whole mark with the first unread reply's start inside it keeps the reply where it stood, and moves nothing toward the mark", async () => {
  // The reply's start stands 160 px under the mark's top: no column this short shows both, and a
  // move part of the way would show no more of the mark and hide most of the reply.
  const short = 120;
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(short);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    expect(scroller.scrollTop).toBe(PLACED_REPLY_AT);
    expect(boxOf(view.container, "reply").top).toBe(0);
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

/** The band the phone reading view keeps clear at the column's top for its strip
 *  (`scroll-padding-top`, `PhoneReadingView.tsx`). */
const STRIP_BAND = 44;

// On a phone the strip lies over the column's top, which keeps that band clear as its scroll
// padding: the placement measures the column's visible top under the band, so the mark it brings
// in stands under the strip's foot rather than behind it.
test("in a column that keeps a band clear at its top, the placed thread's mark comes to the band's foot with its first unread reply under it", async () => {
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    scroller.style.scrollPaddingTop = `${STRIP_BAND}px`;
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"] - STRIP_BAND));
    await placeThread(runtime, view.container);
    expect(scroller.scrollTop).toBe(MARK_AT - STRIP_BAND);
    expect(boxOf(view.container, "mark").top).toBe(STRIP_BAND);
    expect(boxOf(view.container, "root").top).toBeGreaterThanOrEqual(STRIP_BAND);
    expect(boxOf(view.container, "reply").top).toBeLessThan(COLUMN_HEIGHT);
  } finally {
    view.unmount();
    layout.restore();
  }
});

// The turn the reader is reading is the first that reaches below the band, not one whose foot
// stands behind the strip.
test("in a column that keeps a band clear at its top, the reader's turn once they have taken the column over is the first below the band, which keeps its line as the thread is placed", async () => {
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    scroller.style.scrollPaddingTop = `${STRIP_BAND}px`;
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"] - STRIP_BAND));
    const reply = screen.getByText("Agreed; keep the lease.");
    act(() => {
      reply.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: -66 }));
      scroller.scrollTop = 90;
      scroller.dispatchEvent(new Event("scroll"));
    });
    // The root's foot stands 30 px down the column, behind the strip; the reply 110 px down.
    expect(boxOf(view.container, "root").bottom).toBe(30);
    expect(boxOf(view.container, "reply").top).toBe(110);
    await placeThread(runtime, view.container);
    expect(boxOf(view.container, "reply").top).toBe(110);
  } finally {
    view.unmount();
    layout.restore();
  }
});

test("after the reader's key in the column, a drawing pass that moves the thread scrolls nothing", async () => {
  // On the fake clock, so the hold's quiet cannot end it while the row runs: only the key can.
  jest.useFakeTimers();
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    const placedAt = scroller.scrollTop;
    expect(scroller.style.getPropertyValue("overflow-anchor"), "the hold at the key").toBe("none");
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
    realClock();
  }
});

test("a scroll of the column nothing on the page wrote, in the frame after what the column holds changed, stays where it was set through the next drawing pass", async () => {
  // On the fake clock, so the hold's quiet cannot end it while the row runs: only the scroll can.
  jest.useFakeTimers();
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    // A block of the document changes, which the next drawing pass answers; before that pass, a
    // find-in-page jump, a link to a block or a script's `scrollIntoView` moves the column,
    // reported as a browser reports it, since happy-dom reports no scroll itself.
    await act(async () => {
      view.container.querySelector('[data-block-id="rollout"]')?.setAttribute("data-grown", "");
      await Promise.resolve();
      scroller.scrollTop = 1500;
      scroller.dispatchEvent(new Event("scroll"));
    });
    for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
    expect(scroller.scrollTop).toBe(1500);
  } finally {
    view.unmount();
    layout.restore();
    realClock();
  }
});

/** How far what grows above the reply the early stage opened at grows. */
const GROWN = 100;

/** What grows above the reply the early stage opened at, `GROWN` pixels of it: a live edit that
 *  lengthens the thread's root, which changes what the column holds, or a picture in the root
 *  that loads, which reserves no room before it does and changes only the column's size. */
const GROWTHS: readonly {
  readonly grow: (pane: {
    client: QueryClient;
    layout: ThreadLayout;
    resizes: ResizeControl;
  }) => void;
  readonly name: string;
}[] = [
  {
    grow: ({ client, layout }) => {
      layout.grow(GROWN);
      act(() =>
        client.setQueryData(["comment", "comment-1"], {
          ...THREAD_READ,
          comment: { ...THREAD_READ.comment, body: "The retry budget needs another attempt, now." },
        })
      );
    },
    name: "a live edit that lengthens the root above it",
  },
  {
    grow: ({ layout, resizes }) => {
      layout.grow(GROWN);
      const content = screen
        .getByTestId("inbox-pane-scroller")
        .querySelector("[data-inbox-pane-content]");
      if (content === null) throw new Error("the column holds no content box");
      resizes.resize(content);
    },
    name: "a picture loading in the root above it",
  },
];

for (const { grow, name } of GROWTHS) {
  test(`${name} leaves the reply the early stage opened at where it stood`, async () => {
    const resizes = installResizeObserver();
    // The document is never read, so the thread stands alone for the whole row.
    getArtifact.mockImplementation(() => new Promise(() => {}));
    getComment.mockResolvedValue(THREAD_READ);
    const { client, view } = renderPane(issueThread());
    const layout = layOutThread(COLUMN_HEIGHT);
    try {
      const scroller = screen.getByTestId("inbox-pane-scroller");
      await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
      grow({ client, layout, resizes });
      for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
      expect(boxOf(view.container, "reply").top).toBe(0);
      expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"] + GROWN);
    } finally {
      view.unmount();
      layout.restore();
      resizes.restore();
    }
  });

  test(`a thread fallen back to standing alone keeps the reply it opened at through its quote and gives the column back, writing nothing for ${name}`, async () => {
    const resizes = installResizeObserver();
    const held = Promise.withResolvers<Artifact>();
    getArtifact.mockImplementation(() => held.promise);
    getComment.mockResolvedValue(THREAD_READ);
    const { client, view } = renderPane(issueThread());
    const layout = layOutThread(COLUMN_HEIGHT);
    try {
      const scroller = screen.getByTestId("inbox-pane-scroller");
      await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
      await act(async () => {
        held.reject(new Error("the document is gone"));
        await held.promise.catch(() => {});
      });
      await waitFor(() =>
        expect(view.container.querySelector("[data-inbox-thread-quote]")).not.toBeNull()
      );
      // The quote the thread falls back with stands above its turns.
      expect(boxOf(view.container, "reply").top).toBe(0);
      const fellAt = EARLY_TURNS["comment-2"] + QUOTE_HEIGHT;
      expect(scroller.scrollTop).toBe(fellAt);
      // No drawing pass places a thread standing alone for good: the column is the reader's, and
      // the browser's own scroll anchoring, back on, keeps the reply where it stands.
      expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("");
      const writes = recordScrollWrites(scroller);
      scroller.scrollTop = fellAt;
      grow({ client, layout, resizes });
      for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
      expect(writes).toEqual([fellAt]);
    } finally {
      view.unmount();
      layout.restore();
      resizes.restore();
    }
  });
}

/** How tall a slice's table rows draw, and how much shorter once their cell widths are written. */
const ROWS_DRAWN = 60;
const ROWS_NARROWED = 40;

/**
 * One frame of a table drawn in slices above the reply: the slice's batch inserts rows
 * `ROWS_DRAWN` px tall, and in the frame's animation frames, after the column's own pass, the
 * cell drawer writes the rows' widths (`drawCellLineWidths`, whose observer is made after the
 * column's), which makes them `ROWS_NARROWED` px shorter. The browser delivers the resize after
 * the animation frames and before it paints. Gives where the reply stands under the column's top
 * in that paint.
 */
async function frameWithCellWidths(
  container: HTMLElement,
  layout: ThreadLayout,
  resizes: ResizeControl,
  slice: number
): Promise<number> {
  let painted = Number.NaN;
  await act(async () => {
    layout.grow(ROWS_DRAWN);
    container
      .querySelector('[data-inbox-thread-turn="comment-1"]')
      ?.setAttribute("data-rows", `${slice}`);
    await Promise.resolve();
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => {
      layout.grow(-ROWS_NARROWED);
      const content = container.querySelector("[data-inbox-pane-content]");
      if (content === null) throw new Error("the column holds no content box");
      resizes.resize(content);
      painted = boxOf(container, "reply").top;
      frame.resolve();
    });
    await frame.promise;
  });
  return painted;
}

test("a table drawn in slices above the reply the early stage opened at keeps the reply where it stood in each frame's paint, after the cell widths are written", async () => {
  const resizes = installResizeObserver();
  // The document is never read, so the thread stands alone for the whole row.
  getArtifact.mockImplementation(() => new Promise(() => {}));
  getComment.mockResolvedValue(THREAD_READ);
  const { view } = renderPane(issueThread());
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    const painted: number[] = [];
    for (let slice = 0; slice < 3; slice += 1) {
      painted.push(await frameWithCellWidths(view.container, layout, resizes, slice));
    }
    expect(painted).toEqual([0, 0, 0]);
  } finally {
    view.unmount();
    layout.restore();
    resizes.restore();
  }
});

test("a table drawn in slices above a thread placed under its block keeps the placed reply where it stood in each frame's paint, after the cell widths are written", async () => {
  // On the fake clock, so the hold's quiet cannot end it while the row runs.
  jest.useFakeTimers();
  const resizes = installResizeObserver();
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    const placed = boxOf(view.container, "reply").top;
    const painted: number[] = [];
    for (let slice = 0; slice < 3; slice += 1) {
      painted.push(await frameWithCellWidths(view.container, layout, resizes, slice));
    }
    expect(painted).toEqual([placed, placed, placed]);
  } finally {
    view.unmount();
    layout.restore();
    resizes.restore();
    realClock();
  }
});

// A fall-back's card whose foot stands within the band the column keeps clear for the phone's
// strip counts as wholly outside the column: it opens at its first unread reply (rule 8 of the
// order table below), which comes to the band's foot.
test("in a column that keeps a band clear at its top, a fall-back whose card ends within the band opens at its first unread reply under the band", async () => {
  const held = Promise.withResolvers<Artifact>();
  getArtifact.mockImplementation(() => held.promise);
  getComment.mockResolvedValue(THREAD_READ);
  const { view } = renderPane(issueThread());
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    scroller.style.scrollPaddingTop = `${STRIP_BAND}px`;
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"] - STRIP_BAND));
    // The reader takes the column down until the card the thread falls back to ends 30 px down
    // the column, within the band.
    const readerAt = CARD_HEIGHT - 30;
    act(() => {
      scroller.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 100 }));
      scroller.scrollTop = readerAt;
      scroller.dispatchEvent(new Event("scroll"));
    });
    await act(async () => {
      held.reject(new Error("the document is gone"));
      await held.promise.catch(() => {});
    });
    await waitFor(() =>
      expect(view.container.querySelector("[data-inbox-thread-quote]")).not.toBeNull()
    );
    await waitFor(() => expect(boxOf(view.container, "reply").top).toBe(STRIP_BAND));
  } finally {
    view.unmount();
    layout.restore();
  }
});

// No move shows the whole mark with the reply in a column this short, so the reply's own place is
// all the placement writes.
test("what grew above the opened reply by the time the document places the thread leaves the reply where the early stage opened it", async () => {
  getComment.mockResolvedValue(THREAD_READ);
  const { runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(120);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    layout.grow(GROWN);
    await placeThread(runtime, view.container);
    expect(boxOf(view.container, "reply").top).toBe(0);
  } finally {
    view.unmount();
    layout.restore();
  }
});

/** A live refresh of the row that anchors the comment to `mark-1b`, another range of its block,
 *  drawn there as the editor draws every mark. */
function anchorAnew(container: HTMLElement, rerender: (row: MyReplyThreadRow) => void): void {
  act(() => {
    const block = container.querySelector('[data-block-id="budget"]');
    if (block === null) throw new Error("the editor drew no block");
    block.insertAdjacentHTML("afterbegin", '<span data-id="mark-1b">Each lease</span>');
    rerender(
      issueThread({
        anchor: {
          artifact_id: "artifact-1",
          block_id: "budget",
          mark_id: "mark-1b",
          orphaned: false,
          quote: "Each lease",
          version: 1,
        },
      })
    );
  });
}

test("a mark that changes for the same thread before the reader acts comes into view by the least move that keeps the first unread reply's start inside the column", async () => {
  // On the fake clock, so the hold's quiet cannot end it while the row runs.
  jest.useFakeTimers();
  getComment.mockResolvedValue(THREAD_READ);
  const { rerender, runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    expect(scroller.scrollTop).toBe(MARK_AT);
    anchorAnew(view.container, rerender);
    for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
    // The new mark comes to the column's top, the reply 260 px under it.
    expect(scroller.scrollTop).toBe(MARK_B_AT);
    expect(boxOf(view.container, "reply").top).toBe(PLACED_REPLY_AT - MARK_B_AT);
  } finally {
    view.unmount();
    layout.restore();
    realClock();
  }
});

// The placement's pass runs in the commit that changes what it places, so a mark that changes for
// the same thread is in view when the browser paints that commit: what Chromium paints out of
// view, it times as painted out of view, and times no more.
test("a mark that changes for the same thread before the reader acts is in view in the commit that draws the new anchor, before the browser paints it", async () => {
  jest.useFakeTimers();
  getComment.mockResolvedValue(THREAD_READ);
  /** Where the column stood at the end of each commit since the new anchor was drawn. */
  let painted: number[] | undefined;
  const { rerender, runtime, view } = renderPane(
    issueThread(),
    drawMarkedSection,
    undefined,
    () => {
      const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
      if (column !== null) painted?.push(column.scrollTop);
    }
  );
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    expect(scroller.scrollTop).toBe(MARK_AT);
    painted = [];
    anchorAnew(view.container, rerender);
    expect(painted[0]).toBe(MARK_B_AT);
  } finally {
    view.unmount();
    layout.restore();
    realClock();
  }
});

test("a mark that changes for the same thread after the reader has scrolled scrolls nothing", async () => {
  jest.useFakeTimers();
  getComment.mockResolvedValue(THREAD_READ);
  const { rerender, runtime, view } = renderPane(issueThread(), drawMarkedSection);
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    await placeThread(runtime, view.container);
    const placedAt = scroller.scrollTop;
    act(() => {
      scroller.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 400 }));
    });
    const writes = recordScrollWrites(scroller);
    scroller.scrollTop = placedAt + 400;
    anchorAnew(view.container, rerender);
    for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
    expect(writes).toEqual([placedAt + 400]);
  } finally {
    view.unmount();
    layout.restore();
    realClock();
  }
});

/** The issue's other thread anchored in the same block of its spec, with its reply unread. */
const SECOND_THREAD = issueThread({
  ref: "/issues/CORE-1/comments/comment-5",
  reply: {
    author: { id: "bob", kind: "user" },
    created_at: "2026-10-12T01:00:00Z",
    first_line: "Only while it renews.",
    id: "comment-6",
    kind: "reply",
  },
  thread_id: "comment-5",
});

const SECOND_THREAD_READ = {
  comment: comment("comment-5", "Should the lease outlive the worker?"),
  replies: [comment("comment-6", "Only while it renews.", "comment-5")],
};

/**
 * What happens to one anchored thread's open, in the order it reaches the column:
 * - `T+` the thread's own read answers, and its turns draw;
 * - `T-` the thread's own read gives up;
 * - `D+` the document reads and draws, and places the thread under its block;
 * - `Ds` the document draws the thread's block, which draws its own view and holds no slot for the
 *   thread (a typed block, where a comment's quote spans two of its paragraphs);
 * - `D-` the document's read fails - its first read, or a later one once it has drawn - and the
 *   thread falls back to standing alone;
 * - `Dx` the document draws without the thread's block, and the thread falls back;
 * - `Dg` the thread's block goes from the drawn document, as another session's delete takes it,
 *   and the thread falls back;
 * - `D-+` the read of a document that failed lands;
 * - `C` the placement's clocks run out: its quiet, and its limit;
 * - `R` the reader's wheel in the column, and the scroll it makes;
 * - `L` the reader leaves the thread for another of the same block, whose read has answered.
 */
type OpenEvent = "C" | "D+" | "D-" | "D-+" | "Dg" | "Ds" | "Dx" | "L" | "R" | "T+" | "T-";

/**
 * What the column shows once an event has landed: whether the column is still held, and how the
 * event moved it:
 * - `opens`: the selected thread's first unread reply stands at the column's top;
 * - `marked`: the thread stands under its block, with the comment's mark brought into view at
 *   the column's top and that reply under it;
 * - `section`: the section's heading put at the column's top and the mark then brought up to its
 *   foot, by a drawing pass of this event's, with no turn to hold;
 * - `steady`: the turn the reader was reading keeps its line as the thread moves under its block;
 * - `none`: the pane writes nothing (a reader's wheel writes the reader's own scroll alone).
 */
interface OpenOutcome {
  readonly held: boolean;
  readonly moves: "marked" | "none" | "opens" | "section" | "steady";
  /** The thread's read landed after the document placed it, so it draws inside its block's slot. */
  readonly inSlot: boolean;
}

/** Where the column stands once the thread is placed at its section with no turn to hold. */
const SECTION_AT = MARK_AT + MARK_HEIGHT - COLUMN_HEIGHT;

/** What each event of `order` leaves, by the rules of one open, applied in order:
 *  1. a thread opens once, the first time it stands alone with its read answered - before its
 *     document places it, fallen back, or over a block that holds no slot for it - at its first
 *     unread reply under Oldest first and where it stands under Newest first, a scroll made only
 *     while the column is held but for rule 8; a thread under its block is placed with its
 *     section instead;
 *  2. no clock of the placement's ends the hold while the thread stands alone still to open, with
 *     its read neither answered there nor given up;
 *  3. a thread fallen back - its document failed, or drawn without its block - lets the column go
 *     once it is done opening, opened or its read given up: at once where it already was,
 *     keeping the reply it opened at in place through the change, and right after its opening
 *     where it was not;
 *  4. after a reader act, no mark, card, unread or opening scroll runs but rule 8's, and only the
 *     content-relative correction keeps the turn's place;
 *  5. a document that comes back before the opening leaves the placement on;
 *  6. each item the reader selects starts with a hold of its own and nothing of the last one's;
 *  7. the placement's clocks run from the drawing passes of a drawn document, and end the hold
 *     once they run out, but for rule 2;
 *  8. a fall-back whose card would stand wholly outside the column where the column stood - down
 *     in the document, past the card at its top - opens the card at its first unread reply under
 *     Oldest first, whether or not the column is held, once its read has answered and while it
 *     still stands fallen back; while any part of the card is in the column, a fall-back after
 *     the opening makes no scroll.
 *  Whether the thread is done opening, or fell back before it was, is worked out from where the
 *  events leave the document and the thread's read, and nothing else. */
function outcomesOf(order: readonly OpenEvent[], newest = false): OpenOutcome[] {
  let documentIs: "drawn" | "failed" | "pending" = "pending";
  let block: "missing" | "slot" | "slotless" = "slot";
  let read: "answered" | "failed" | "out" = "out";
  let left = false;
  let held = true;
  let clocks = false;
  let opened = false;
  // The opening scroll brought the reply to the column's top, which the column holds since.
  let turnHeld = false;
  // Where the pane last put the column: at the thread standing alone, which stands at the top of
  // the column's content, or down in the document.
  let at: "alone" | "document" = "alone";
  // A fall-back whose card would stand wholly outside the column, still to open there (rule 8).
  let outside = false;
  const placed = () => documentIs === "drawn" && block === "slot";
  const fallen = () => documentIs === "failed" || (documentIs === "drawn" && block === "missing");
  const done = () => opened || read === "failed";
  return order.map((event): OpenOutcome => {
    let moves: OpenOutcome["moves"] = "none";
    const wasFallen = fallen();
    const doneBefore = done();
    // The reader reads the thread's turns where they stand alone.
    const readAlone = !placed() && read === "answered";
    if (event === "R") {
      held = false;
    } else if (event === "C") {
      if (clocks && (placed() || done())) held = false;
    } else if (event === "L") {
      left = true;
      read = "answered";
      held = true;
      clocks = documentIs === "drawn";
      opened = false;
      turnHeld = false;
      outside = false;
      if (placed()) moves = "section";
    } else if (event === "T+" || event === "T-") {
      // The read of a thread the reader has left lands on nothing.
      if (!left) {
        read = event === "T+" ? "answered" : "failed";
        // A drawing pass of the document puts its section back over a thread with no turn drawn.
        const over = placed() || (documentIs === "drawn" && block === "slotless" && event === "T-");
        if (held && over) moves = "section";
      }
    } else if (event === "D-+") {
      documentIs = "pending";
    } else if (event === "D-") {
      documentIs = "failed";
    } else if (event === "Dg") {
      block = "missing";
    } else {
      documentIs = "drawn";
      block = event === "D+" ? "slot" : event === "Ds" ? "slotless" : "missing";
      if (held) {
        clocks = true;
        if (placed()) moves = turnHeld ? "marked" : "section";
        else if (block === "slotless" && !readAlone) moves = "section";
      } else if (placed() && readAlone) {
        moves = "steady";
      }
    }
    // A fall-back the column still holds with the thread opened keeps its reply in place (rule 3).
    if (!wasFallen && fallen() && at === "document" && !(held && doneBefore)) outside = true;
    if (!fallen()) outside = false;
    if (!opened && !placed() && read === "answered") {
      opened = true;
      if (held && !newest) {
        moves = "opens";
        turnHeld = true;
      }
    }
    if (outside && read !== "out") {
      if (read === "answered" && !newest) moves = "opens";
      outside = false;
    }
    if (held && fallen() && done()) {
      if (turnHeld) moves = "opens";
      held = false;
    }
    if (moves === "opens") at = "alone";
    else if (moves !== "none") at = "document";
    return { held, moves, inSlot: event === "T+" && !left && placed() };
  });
}

const DOCUMENT_EVENTS: readonly OpenEvent[] = ["D+", "D-", "D-+", "Dg", "Ds", "Dx"];

/** Every order the events of one open can come in: the thread's read answers or gives up, once;
 *  the document draws, draws a block with no slot, fails, draws without the block, fails and comes
 *  back before it draws, fails once drawn, or loses the thread's block once drawn; a document is
 *  built once it is read and the thread's read is done or has stayed out past the open's target. */
const OPEN_ORDERS: readonly (readonly OpenEvent[])[] = [
  ["T+", "D+"],
  ["D+", "T+"],
  ["T-", "D+"],
  ["D+", "T-"],
  ["T+", "D-"],
  ["D-", "T+"],
  ["T-", "D-"],
  ["D-", "T-"],
  ["T+", "Dx"],
  ["Dx", "T+"],
  ["T-", "Dx"],
  ["Dx", "T-"],
  ["T+", "Ds"],
  ["Ds", "T+"],
  ["T-", "Ds"],
  ["Ds", "T-"],
  ["T+", "D+", "D-"],
  ["D+", "T+", "D-"],
  ["T-", "D+", "D-"],
  ["D+", "T-", "D-"],
  ["D+", "D-", "T+"],
  ["D+", "D-", "T-"],
  ["D-", "D-+", "T+", "D+"],
  ["D-", "T+", "D-+", "D+"],
  ["T+", "D-", "D-+", "D+"],
  ["D-", "D-+", "D+", "T+"],
  ["D-", "D-+", "T-", "D+"],
  ["D-", "T-", "D-+", "D+"],
  ["T-", "D-", "D-+", "D+"],
  ["D-", "D-+", "D+", "T-"],
  ["T+", "D+", "Dg"],
  ["D+", "T+", "Dg"],
  ["D+", "Dg", "T+"],
];

/** Orders whose thread opens, or falls back, under Newest first, where it opens where it stands. */
const NEWEST_ORDERS: readonly (readonly OpenEvent[])[] = [
  ["T+", "D-"],
  ["D-", "T+"],
  ["Dx", "C", "T+"],
  ["D+", "T+", "D-"],
  ["D+", "T+", "C", "D-"],
  ["D+", "T+", "R", "D-"],
  ["D+", "L", "D-"],
  ["D+", "T+", "R", "Dg"],
];

/** Orders whose document fails once drawn and lands again while the thread's read is still out,
 *  with the reader's wheel before, during and after the fall-back: the thread then opens standing
 *  alone with its fall-back over (rule 8). The document that lands is not drawn again in them, so
 *  none leaves the thread for another, whose hold only that drawing's clocks would end. */
const RETURN_ORDERS: readonly (readonly OpenEvent[])[] = [
  ["D+", "D-", "D-+", "T+"],
  ["D+", "R", "D-", "D-+", "T+"],
  ["D+", "D-", "R", "D-+", "T+"],
  ["D+", "D-", "D-+", "R", "T+"],
];

interface OpenRow {
  readonly newest: boolean;
  readonly order: readonly OpenEvent[];
}

/** Each order alone; with the reader's wheel before each event and after the last; with the
 *  reader leaving the thread after each event; and with the placement's clocks running out after
 *  each event of the document's and before each of the thread's read. Then `NEWEST_ORDERS`, and
 *  `RETURN_ORDERS` as they stand. */
const OPEN_ROWS: readonly OpenRow[] = [
  ...OPEN_ORDERS.flatMap((order) => [
    order,
    ...[...order.keys(), order.length].map((at) => [
      ...order.slice(0, at),
      "R" as const,
      ...order.slice(at),
    ]),
    ...[...order.keys()].map((at) => [
      ...order.slice(0, at + 1),
      "L" as const,
      ...order.slice(at + 1),
    ]),
    ...[...order.keys(), order.length]
      .filter(
        (at) =>
          DOCUMENT_EVENTS.some((event) => event === order[at - 1]) ||
          order[at] === "T+" ||
          order[at] === "T-"
      )
      .map((at) => [...order.slice(0, at), "C" as const, ...order.slice(at)]),
  ]).map((order) => ({ newest: false, order })),
  ...NEWEST_ORDERS.map((order) => ({ newest: true, order })),
  ...RETURN_ORDERS.map((order) => ({ newest: false, order })),
];

/** The first turn of the column's thread that reaches into the column, and where it stands. */
function turnInColumn(container: HTMLElement): { element: Element; top: number } | undefined {
  const element = [...container.querySelectorAll("[data-inbox-thread-turn]")].find(
    (turn) => turn.getBoundingClientRect().bottom > 0
  );
  return element === undefined ? undefined : { element, top: element.getBoundingClientRect().top };
}

for (const { newest, order } of OPEN_ROWS) {
  test(`an anchored thread's open, ${order.join(" ")}${newest ? ", Newest first" : ""}`, async () => {
    // On the fake clock, which only the row moves: the settle, the open's bound and the
    // placement's own clocks run when a step says.
    jest.useFakeTimers();
    const threadOrder = userPreferenceStorageKey("alice", "inbox.thread-order");
    if (newest) window.localStorage.setItem(threadOrder, "newest");
    const threadRead = Promise.withResolvers<typeof THREAD_READ>();
    threadRead.promise.catch(() => {});
    const documentRead = Promise.withResolvers<Artifact>();
    documentRead.promise.catch(() => {});
    let documentAnswers: "fails" | "first" | "lands" = "first";
    getArtifact.mockImplementation((id) => {
      if (id !== "artifact-1" || documentAnswers === "lands") return Promise.resolve(spec(id));
      return documentAnswers === "first"
        ? documentRead.promise
        : Promise.reject(new Error("the document is gone"));
    });
    getComment.mockImplementation((id) =>
      id === "comment-5" ? Promise.resolve(SECOND_THREAD_READ) : threadRead.promise
    );
    // Once `Dg` takes the thread's block from the drawn document, every later build of the
    // document draws without it, as the stored text then reads.
    let blockGone = false;
    const drawAfterDelete: (inner: CreateEditor) => CreateEditor = (inner) => {
      const marked = drawMarkedSection(inner);
      const bare = drawDocument([], '<h2 data-block-id="rollout">Rollout</h2>')(inner);
      return (root, options) => (blockGone ? bare : marked)(root, options);
    };
    const { client, rerender, runtime, view } = renderPane(
      issueThread(),
      order.includes("Dx")
        ? drawDocument([], '<h2 data-block-id="rollout">Rollout</h2>')
        : order.includes("Ds")
          ? drawDocument([])
          : order.includes("Dg")
            ? drawAfterDelete
            : drawMarkedSection
    );
    const layout = layOutThread(COLUMN_HEIGHT);
    const scroller = screen.getByTestId("inbox-pane-scroller");
    const writes = recordScrollWrites(scroller);
    let left = false;
    let readerAt = 0;
    // The document drew without the thread's block, so the thread's fall-back took it down.
    let blockless = false;
    const flush = async () => {
      for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
    };
    const reply = () =>
      view.container.querySelector(
        `[data-inbox-thread-turn="${left ? "comment-6" : "comment-2"}"]`
      );
    const fellBack = () => view.container.querySelector("[data-inbox-pane-fallback]") !== null;
    // The document is read again, as a live refresh of it reads it.
    const readDocumentAgain = async () => {
      await act(async () => {
        await client.invalidateQueries({ exact: true, queryKey: ["artifact", "artifact-1"] });
      });
    };
    // The document's room syncs once the column builds the document.
    const syncRoom = async () => {
      await onRealTurns(
        () => runtime.connections.some((connection) => !connection.destroyed),
        "the document's room opened"
      );
      act(() => runtime.sync());
    };
    const drawDocumentOut = async (drawn: () => boolean, what: string) => {
      await act(async () => documentRead.resolve(spec("artifact-1")));
      await syncRoom();
      await onRealTurns(drawn, what);
      await flush();
    };
    const steps: Record<OpenEvent, () => Promise<void>> = {
      C: async () => {
        await tick(COLUMN_LIMIT_MS);
        await flush();
      },
      "D+": () =>
        drawDocumentOut(
          () => view.container.querySelector(PLACED_THREAD) !== null,
          "the thread placed under its block"
        ),
      "D-": async () => {
        if (view.container.querySelector(PLACED_THREAD) === null) {
          await act(async () => {
            documentRead.reject(new Error("the document is gone"));
            await documentRead.promise.catch(() => {});
          });
        } else {
          documentAnswers = "fails";
          await readDocumentAgain();
        }
        await onRealTurns(fellBack, "the thread fallen back");
        await flush();
      },
      "D-+": async () => {
        documentAnswers = "lands";
        await readDocumentAgain();
        await onRealTurns(() => !fellBack(), "the document read again");
        await flush();
      },
      Dg: async () => {
        blockGone = true;
        blockless = true;
        act(() => view.container.querySelector('[data-block-id="budget"]')?.remove());
        await onRealTurns(fellBack, "the thread fallen back from the block that went");
        await flush();
      },
      Ds: () =>
        drawDocumentOut(
          () => view.container.querySelector('[data-block-id="budget"]') !== null,
          "the thread's block drawn"
        ),
      Dx: async () => {
        blockless = true;
        await drawDocumentOut(fellBack, "the thread fallen back from a document without its block");
      },
      L: async () => {
        left = true;
        act(() => rerender(SECOND_THREAD));
        await onRealTurns(() => reply() !== null, "the second thread drawn");
        // Selecting another thread builds the document again, which holds no block for it either.
        if (blockless) {
          await syncRoom();
          await onRealTurns(fellBack, "the second thread fallen back");
        }
        await flush();
      },
      R: async () => {
        readerAt = scroller.scrollTop + 30;
        act(() => {
          scroller.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 30 }));
          scroller.scrollTop = readerAt;
          scroller.dispatchEvent(new Event("scroll"));
        });
        await flush();
      },
      "T+": async () => {
        await act(async () => threadRead.resolve(THREAD_READ));
        if (!left) await onRealTurns(() => reply() !== null, "the thread drawn");
        await flush();
      },
      "T-": async () => {
        await act(async () => {
          threadRead.reject(new Error("the thread is gone"));
          await threadRead.promise.catch(() => {});
        });
        if (!left) {
          await onRealTurns(
            () => view.container.textContent?.includes("Could not load this thread.") === true,
            "the thread's read given up"
          );
        }
        await flush();
      },
    };
    try {
      // The document is read once the selection has settled.
      await tick(DOCUMENT_SETTLE_MS);
      const outcomes = outcomesOf(order, newest);
      for (const [index, event] of order.entries()) {
        const outcome = outcomes[index];
        // Moved off its section by a scroll nobody hears, the column stands at the section after
        // this step only where a drawing pass of the step puts it back.
        if (outcome?.moves === "section") scroller.scrollTop += 7;
        const before = writes.length;
        const reading = turnInColumn(view.container);
        await steps[event]();
        const step = `${event}, step ${index + 1}`;
        if (outcome?.inSlot) {
          expect(reply()?.closest("[data-dispatch-thread-slot]") ?? null, step).not.toBeNull();
        }
        expect(scroller.style.getPropertyValue("overflow-anchor"), step).toBe(
          outcome?.held === true ? "none" : ""
        );
        // The section the gone document drew is no part of a column the thread stands alone in.
        if (fellBack()) expect(screen.queryByTestId("pane-section-bar"), step).toBeNull();
        if (outcome?.moves === "none") {
          expect(writes.slice(before), step).toEqual(event === "R" ? [readerAt] : []);
        } else if (outcome?.moves === "opens") {
          expect(reply()?.getBoundingClientRect().top, step).toBe(0);
        } else if (outcome?.moves === "marked") {
          expect(scroller.scrollTop, step).toBe(MARK_AT);
        } else if (outcome?.moves === "section") {
          expect(scroller.scrollTop, step).toBe(SECTION_AT);
        } else {
          expect(reading, step).toBeDefined();
          expect(reading?.element.getBoundingClientRect().top, step).toBe(reading?.top);
        }
      }
      // No order leaves the column held: whatever still holds it ends by the column's own clocks.
      await tick(COLUMN_LIMIT_MS);
      await flush();
      expect(scroller.style.getPropertyValue("overflow-anchor"), "the column's limit").toBe("");
    } finally {
      view.unmount();
      layout.restore();
      window.localStorage.removeItem(threadOrder);
      realClock();
    }
  });
}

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

/** A comment thread anchored in a project document: its row names the document, so the head's
 *  Open page opens that document at the section the column is opened at. */
const PROJECT_THREAD = issueThread({
  document: { name: "spec.md", project: "CORE", slug: "spec" },
  issue: undefined,
  ref: "/projects/CORE/documents/spec?comment=comment-1",
});

/** The thread's comment, whose body opens with a heading of its own. */
const HEADED_THREAD_READ = {
  comment: comment("comment-1", "## Retry budget\n\nThe retry budget needs another attempt."),
  replies: [comment("comment-2", "Agreed; keep the lease.", "comment-1")],
};

// The editor here draws no slot for the thread, so the thread stands alone above the document for
// good, and the heading its comment draws stands in the column before the thread's block.
test("a block before the document's first heading has no section, though the early thread above it holds a heading", async () => {
  getComment.mockResolvedValue(HEADED_THREAD_READ);
  const { runtime, view } = renderPane(
    PROJECT_THREAD,
    drawDocument(
      [],
      '<p data-block-id="budget">Each lease gets <span data-id="mark-1">three attempts</span>.</p>' +
        '<h2 data-block-id="rollout">Rollout</h2>'
    )
  );
  try {
    const heading = await screen.findByRole("heading", { name: "Retry budget" });
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() =>
      expect(view.container.querySelector('[data-block-id="budget"]')).not.toBeNull()
    );
    for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
    expect(heading.closest("[data-inbox-pane-early]")).not.toBeNull();
    expect(screen.getByRole("link", { name: "Open page" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents/spec?comment=comment-1"
    );
    expect(screen.queryByTestId("pane-section-bar")).toBeNull();
  } finally {
    view.unmount();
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

/** A host drawing `pane` under the column's one owner of its document, and drawn again with the
 *  pane `rerender` gives it, as a host the Inbox draws again does. */
function renderOwned(pane: DocumentPaneProps) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const runtime = fakeDocumentRuntime({ text: "" }).runtime;
  const tree = (next: DocumentPaneProps) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={runtime}>
          <MarginProvider>
            <DocumentOwner>
              <DocumentPane {...next} />
            </DocumentOwner>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(pane));
  return { rerender: (next: DocumentPaneProps) => view.rerender(tree(next)), view };
}

test("a host drawn again draws its document again only where a field of the pane it hands is another value", async () => {
  jest.useFakeTimers();
  let heads = 0;
  const head = () => {
    heads += 1;
    return <p>The head</p>;
  };
  const thread: PaneThread = {
    alone: (host) => <div data-alone="">{host}</div>,
    blockId: "budget",
    body: () => <p data-inbox-thread="comment-1">The thread</p>,
    markId: "mark-1",
  };
  const pane: DocumentPaneProps = {
    artifactId: "artifact-1",
    blockId: "budget",
    head,
    issueKey: "CORE-1",
    item: "comment-1",
    loadingName: "spec.md",
    thread,
  };
  const { rerender, view } = renderOwned(pane);
  try {
    await screen.findByText("The thread");
    await act(async () => {});
    const drawn = heads;
    act(() => rerender({ ...pane }));
    expect(heads).toBe(drawn);
    act(() =>
      rerender({ ...pane, thread: { ...thread, body: () => <p data-inbox-thread="">Edited</p> } })
    );
    expect(heads).toBe(drawn + 1);
    expect(screen.getByText("Edited")).toBeTruthy();
    act(() => rerender({ ...pane, head: () => <p>Another head</p> }));
    expect(screen.getByText("Another head")).toBeTruthy();
  } finally {
    realClock();
    view.unmount();
  }
});

// A thread tells the column where it opens in the commit that draws its turns, before the pane
// arms the placement for the item it selects in the same commit: the opening is made once the
// placement is armed, still in that commit, so the scroll lands before the browser paints the
// reply it brings into view.
test("a thread the reader moves to, its read already held, opens at its first unread reply in the commit that selects it, before the browser paints it", async () => {
  getComment.mockImplementation(async (id) =>
    id === "comment-5" ? SECOND_THREAD_READ : THREAD_READ
  );
  /** Where the column stood at the end of each commit that held the second thread's reply. */
  const painted: number[] = [];
  const { rerender, view } = renderPane(
    issueThread(),
    drawMarkedSection,
    (client) => client.setQueryData(["comment", "comment-5"], SECOND_THREAD_READ),
    () => {
      const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
      if (column?.querySelector('[data-inbox-thread-turn="comment-6"]') != null) {
        painted.push(column.scrollTop);
      }
    }
  );
  const layout = layOutThread(COLUMN_HEIGHT);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(EARLY_TURNS["comment-2"]));
    rerender(SECOND_THREAD);
    await waitFor(() => expect(painted.length).toBeGreaterThan(0));
    expect(painted[0]).toBe(EARLY_TURNS["comment-6"]);
  } finally {
    view.unmount();
    layout.restore();
  }
});

/** The two threads of `budget` with nothing unread: each opens at its first turn. */
const ALL_READ: Partial<MyReplyThreadRow> = {
  read_through: "2026-10-12T02:00:00Z",
  unread: false,
  unread_count: 0,
};

// In a document already drawn, a thread the reader selects is placed under its block in the
// commit that selects it, before it tells where it opens: it still opens there, at its own rule's
// turn, in that commit, so the browser paints it in view, and no later pass moves the column. The
// column is too short to hold the comment's mark with either turn, so the turn stays at its top;
// where both fit, the mark comes into view with it, as a placed thread's first open brings it.
test.each([
  { name: "first unread reply", read: {}, turns: ["comment-6", "comment-2"] },
  {
    name: "first turn, where nothing is unread",
    read: ALL_READ,
    turns: ["comment-5", "comment-1"],
  },
])(
  "in a document already drawn, the thread selected after another, and the first again after it, opens under its block at its $name, at the column's top, in the commit that selects it",
  async ({ read, turns }) => {
    jest.useFakeTimers();
    getComment.mockImplementation(async (id) =>
      id === "comment-5" ? SECOND_THREAD_READ : THREAD_READ
    );
    const first = issueThread(read);
    const second = { ...SECOND_THREAD, ...read };
    /** Where the column stood at the end of each commit since the reader selected a thread. */
    let painted: number[] | undefined;
    const { rerender, runtime, view } = renderPane(
      first,
      drawMarkedSection,
      (client) => client.setQueryData(["comment", "comment-5"], SECOND_THREAD_READ),
      () => {
        const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
        if (column !== null) painted?.push(column.scrollTop);
      }
    );
    const layout = layOutThread(50);
    try {
      const scroller = screen.getByTestId("inbox-pane-scroller");
      await placeThread(runtime, view.container);
      for (const [row, turn] of [
        [second, turns[0]],
        [first, turns[1]],
      ] as const) {
        painted = [];
        rerender(row);
        expect(painted[0], `${row.thread_id} in the commit that selects it`).toBe(
          PLACED_TURNS[turn ?? ""]
        );
        for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
        expect(scroller.scrollTop, `${row.thread_id} once its passes have run`).toBe(
          PLACED_TURNS[turn ?? ""]
        );
      }
    } finally {
      view.unmount();
      layout.restore();
      realClock();
    }
  }
);

/** `SECOND_THREAD_READ` with a reply of 18,000 characters the reader has read before its reply
 *  `comment-6`, its newest and its first unread one. */
const SECOND_THREAD_AFTER_LONG_READ = {
  comment: SECOND_THREAD_READ.comment,
  replies: [
    {
      ...comment("comment-5-read", "Words. ".repeat(2_600), "comment-5"),
      created_at: "2026-10-12T00:10:00Z",
    },
    comment("comment-6", "Only while it renews.", "comment-5"),
  ],
};

// A thread's first draw holds the replies whose Markdown reaches 18,000 characters, so a thread
// placed under its block in the commit that selects it must draw through its first unread reply in
// that commit, which tells the column where it opens. Under Oldest first every read reply before
// the first unread one folds but the newest two, so that reply lies past the first draw only
// behind a long read reply kept beside it.
test("in a document already drawn, a thread whose first unread reply comes after a read reply of 18,000 characters opens under its block at that reply in the commit that selects it", async () => {
  jest.useFakeTimers();
  getComment.mockImplementation(async (id) =>
    id === "comment-5" ? SECOND_THREAD_AFTER_LONG_READ : THREAD_READ
  );
  /** Where the column stood at the end of each commit since the reader selected the thread. */
  let painted: number[] | undefined;
  const { rerender, runtime, view } = renderPane(
    issueThread(),
    drawMarkedSection,
    (client) => client.setQueryData(["comment", "comment-5"], SECOND_THREAD_AFTER_LONG_READ),
    () => {
      const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
      if (column !== null) painted?.push(column.scrollTop);
    }
  );
  const layout = layOutThread(50);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await placeThread(runtime, view.container);
    painted = [];
    rerender(SECOND_THREAD);
    expect(painted[0], "in the commit that selects it").toBe(PLACED_TURNS["comment-6"]);
    for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
    expect(scroller.scrollTop, "once its passes have run").toBe(PLACED_TURNS["comment-6"]);
  } finally {
    view.unmount();
    layout.restore();
    realClock();
  }
});

/** The issue's other thread anchored in another block of the same spec, `limits`. */
const THREAD_UNDER_LIMITS: MyReplyThreadRow = {
  ...SECOND_THREAD,
  anchor: {
    artifact_id: "artifact-1",
    block_id: "limits",
    mark_id: "mark-5",
    orphaned: false,
    quote: "one lease",
    version: 1,
  },
};

// A thread under another block of a document already drawn: its slot moves to that block in the
// commit that selects it, so no commit draws it under the block of the thread before, marks it
// placed there or scrolls to it there, and it opens under its own block before the browser
// paints, with nothing moving the column after.
test("a thread selected under another block of a document already drawn opens under its own block in the commit that selects it, and no commit draws or places it under the other's", async () => {
  jest.useFakeTimers();
  getComment.mockImplementation(async (id) =>
    id === "comment-5" ? SECOND_THREAD_READ : THREAD_READ
  );
  /** At the end of each commit since the reader selected the thread: where the column stood, and
   *  which block the thread and its reply stood under. */
  let commits:
    | { anchor: string | undefined; placed: string | undefined; top: number }[]
    | undefined;
  const { rerender, runtime, view } = renderPane(
    issueThread(),
    drawTwoMarkedBlocks,
    (client) => client.setQueryData(["comment", "comment-5"], SECOND_THREAD_READ),
    () => {
      const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
      const reply = document.querySelector('[data-inbox-thread-turn="comment-6"]');
      if (column === null || commits === undefined) return;
      commits.push({
        anchor:
          reply
            ?.closest("[data-dispatch-thread-anchor]")
            ?.getAttribute("data-dispatch-thread-anchor") ?? undefined,
        placed:
          document
            .querySelector('[data-inbox-thread="comment-5"]')
            ?.closest("[data-dispatch-thread-anchor]")
            ?.getAttribute("data-dispatch-thread-anchor") ?? undefined,
        top: column.scrollTop,
      });
    }
  );
  const layout = layOutThread(50);
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await placeThread(runtime, view.container);
    commits = [];
    rerender(THREAD_UNDER_LIMITS);
    for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
    const opensAt = (PLACED_TURNS["comment-6"] ?? 0) + LIMITS_BELOW;
    expect(commits[0]?.top, "the commit that selects it").toBe(opensAt);
    for (const [index, commit] of commits.entries()) {
      if (commit.anchor !== undefined) expect(commit.anchor, `commit ${index}`).toBe("limits");
      if (commit.placed !== undefined) expect(commit.placed, `commit ${index}`).toBe("limits");
    }
    expect(scroller.scrollTop, "once its passes have run").toBe(opensAt);
  } finally {
    view.unmount();
    layout.restore();
    realClock();
  }
});

// A thread selected under another block of the section a document already drawn shows, its read
// already held: the section the commit that selects it places shows that thread's mark and the
// start of its first unread reply, so the column stays at the section, as it does for a thread
// whose read lands after the selection, rather than bringing that reply to its top.
test("in a document already drawn, a thread selected with its read held opens at its section where the section shows the start of its first unread reply, in the commit that selects it", async () => {
  jest.useFakeTimers();
  getComment.mockImplementation(async (id) =>
    id === "comment-5" ? SECOND_THREAD_READ : THREAD_READ
  );
  /** Where the column stood at the end of each commit since the reader selected the thread. */
  let painted: number[] | undefined;
  const { rerender, runtime, view } = renderPane(
    issueThread(),
    drawTwoMarkedBlocks,
    (client) => client.setQueryData(["comment", "comment-5"], SECOND_THREAD_READ),
    () => {
      const column = document.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
      if (column !== null) painted?.push(column.scrollTop);
    }
  );
  // From the heading down to the foot of the reply under `limits`.
  const layout = layOutThread(
    (PLACED_TURNS["comment-6"] ?? 0) + LIMITS_BELOW + TURN_HEIGHT - HEADING_AT
  );
  try {
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await placeThread(runtime, view.container);
    painted = [];
    rerender(THREAD_UNDER_LIMITS);
    expect(painted[0], "in the commit that selects it").toBe(HEADING_AT);
    for (let frame = 0; frame < 4; frame += 1) await act(nextFrame);
    expect(painted, "every commit since").toEqual(painted.map(() => HEADING_AT));
    expect(scroller.scrollTop, "once its passes have run").toBe(HEADING_AT);
  } finally {
    view.unmount();
    layout.restore();
    realClock();
  }
});
