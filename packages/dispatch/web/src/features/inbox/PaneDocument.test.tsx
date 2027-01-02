import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type {
  Artifact,
  Comment,
  CommentRead,
  IssueDetails,
  MyReplyThreadRow,
} from "@legion/contracts";
import type { NodeView, ProseMirrorNode } from "@legion/proof-editor/testing";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { documentRow } from "../../__tests__/document-rows";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { onFakeClock } from "../../__tests__/fake-clock";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { requirementSchema } from "../../__tests__/requirement-blocks";
import { answerThreadReads } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { issueDocumentAsksQuery, myRepliesOwnerQuery } from "../../api/queries";
import type { CreateEditor, EditorHandle } from "../doc/editor";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery } from "../refs/reference-target";
import { holdKeysOfALostText } from "../shell/typing-hold";
import {
  installInboxApiMocks,
  installInboxIssueAskReads,
  mockCommentThreadReads,
} from "./inbox-fixture";
import { DocumentPane } from "./PaneDocument";
import { PaneCard, ThreadPane } from "./ThreadPane";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();
installInboxIssueAskReads("CORE-1");

let getArtifact: Mock<typeof api.getArtifact>;
let getArtifactText: Mock<typeof api.getArtifactText>;
let getIssue: Mock<typeof api.getIssue>;
let getComment: Mock<typeof api.getComment>;

beforeEach(() => {
  getArtifact = spyOn(api, "getArtifact").mockImplementation(async (id) => documentRow(spec(id)));
  getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "",
    unsettled: false,
    version: null,
  });
  getIssue = spyOn(api, "getIssue").mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
  getComment = mockCommentThreadReads([]);
});

afterEach(() => {
  getArtifact.mockRestore();
  getArtifactText.mockRestore();
  getIssue.mockRestore();
  getComment.mockRestore();
});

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

const DRAWN_DOCUMENT =
  '<h2 data-block-id="rollout">Rollout</h2>' +
  '<p data-block-id="budget">Each lease gets <span data-id="mark-1">three attempts</span>.</p>';

function drawDocument(
  active: string[][],
  html = DRAWN_DOCUMENT
): (inner: CreateEditor) => CreateEditor {
  return (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    handle.setActiveMarks = (markIds) => {
      active.push([...markIds]);
    };
    root.innerHTML = html;
    return handle;
  };
}

const COLUMN_HEIGHT = 300;
const HEADING_AT = 1000;
const MARK_AT = 2000;
const MARK_HEIGHT = 20;
const HEAD_LINE_HEIGHT = 44;

function layOutColumn(commentHeight = 0): () => void {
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
    if (this.matches("[data-drawn-comment]")) {
      return new DOMRect(0, MARK_AT + MARK_HEIGHT - scrolled, 400, commentHeight);
    }
    if (this.matches("[data-drawn-head-line]")) {
      return new DOMRect(0, 0, 400, HEAD_LINE_HEIGHT);
    }
    return real.call(this);
  });
  return () => rect.mockRestore();
}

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

function seededClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  for (const id of ["artifact-1", "artifact-2"]) {
    client.setQueryData(["artifact", id, "text"], { markdown: "", version: null });
    client.setQueryData(["artifact", id, "blocks"], []);
    client.setQueryData(["artifact", id, "asks"], []);
    client.setQueryData(issueDocumentAsksQuery("CORE-1", id).queryKey, []);
  }
  client.setQueryData(["asks", "CORE-1"], []);
  return client;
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
  const client = seededClient();
  const tree = (row: MyReplyThreadRow) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={runtime}>
          <MarginProvider>
            {}
            <button type="button">The selected row</button>
            <ThreadPane thread={row} />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(thread));
  return {
    client,
    rerender: (row: MyReplyThreadRow) => view.rerender(tree(row)),
    runtime: fake,
    view,
  };
}

const OWN_CARD = "The item's own card";

function renderDocumentPane(item: string, hostedBlockId?: string) {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const client = seededClient();
  const tree = (shown: string) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <MarginProvider>
            <DocumentPane
              anchoredThread={undefined}
              around={(document) => <PaneCard>{document}</PaneCard>}
              artifactId="artifact-1"
              blockId="budget"
              fallback={<p>{OWN_CARD}</p>}
              hostedBlockId={hostedBlockId}
              issueKey="CORE-1"
              item={shown}
              loadingName="spec.md"
            />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(item));
  return {
    client,
    rerender: (shown: string) => view.rerender(tree(shown)),
    runtime: fake,
    view,
  };
}

test("a pane that opens another item at its start puts the column it keeps at the top, and a rerender of the same item leaves the column where it is", () => {
  const { rerender, view } = renderDocumentPane("item-a", "budget");
  try {
    const column = screen.getByTestId("inbox-pane-scroller");
    recordScrollWrites(column);
    column.scrollTop = 300;
    const moves: unknown[] = [];
    column.scrollTo = ((options: ScrollToOptions) => {
      moves.push(options);
    }) as typeof column.scrollTo;
    rerender("item-a");
    expect(moves).toEqual([]);
    rerender("item-b");
    expect(screen.getByTestId("inbox-pane-scroller")).toBe(column);
    expect(moves).toEqual([{ top: 0 }]);
  } finally {
    view.unmount();
  }
});

test("a pane whose document Dispatch is too busy to open keeps saying so on a rerender of the same item, and opens the document for another item", async () => {
  const { rerender, runtime, view } = renderDocumentPane("item-a");
  try {
    await waitFor(() => expect(runtime.callbacks).toHaveLength(1));
    act(() => runtime.callbacks[0]?.onBusy(true));
    expect(screen.getByText(OWN_CARD)).toBeDefined();
    rerender("item-a");
    await act(async () => {});
    expect(screen.getByText(OWN_CARD)).toBeDefined();
    rerender("item-b");
    await waitFor(() => expect(screen.queryByText(OWN_CARD)).toBeNull());
    await waitFor(() => expect(runtime.callbacks).toHaveLength(2));
  } finally {
    view.unmount();
  }
});

test("a pane whose document's text read failed stays open, once the read comes back, through a later failed read of the text", async () => {
  getArtifactText.mockRejectedValue(new Error("the text is unread"));
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const { client, runtime, view } = renderDocumentPane("item-a");
  const text = { exact: true, queryKey: ["artifact", "artifact-1", "text"] };
  try {
    expect(await screen.findByText(OWN_CARD)).toBeDefined();
    getArtifactText.mockResolvedValue({ markdown: "", token: "", unsettled: false, version: null });
    await act(async () => client.refetchQueries(text));
    await waitFor(() => expect(screen.queryByText(OWN_CARD)).toBeNull());
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    getArtifactText.mockRejectedValue(new Error("the connection dropped"));
    await act(async () => client.refetchQueries(text));
    expect(client.getQueryState(text.queryKey)?.status).toBe("error");
    expect(screen.queryByText(OWN_CARD)).toBeNull();
  } finally {
    view.unmount();
    getArtifactBlocks.mockRestore();
  }
});

test("a pane that opens another thread drops the last thread's section bar until its own document draws, and a rerender of the same thread keeps the bar", async () => {
  const { rerender, runtime, view } = renderPane(issueThread(), drawDocument([]));
  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    expect(await screen.findByTestId("pane-section-bar")).toBeDefined();
    rerender(issueThread());
    expect(screen.getByTestId("pane-section-bar")).toBeDefined();
    rerender(
      issueThread({
        anchor: {
          artifact_id: "artifact-2",
          block_id: "budget",
          mark_id: "mark-1",
          orphaned: false,
          quote: "three attempts",
          version: 1,
        },
        thread_id: "comment-9",
      })
    );
    expect(screen.queryByTestId("pane-section-bar")).toBeNull();
    await waitFor(() => expect(runtime.connections).toHaveLength(2));
    act(() => runtime.sync());
    expect(await screen.findByTestId("pane-section-bar")).toBeDefined();
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("the mark comes into view after the section is placed", async () => {
  const active: string[][] = [];
  const restoreLayout = layOutColumn();
  const { runtime, view } = renderPane(issueThread(), drawDocument(active));
  try {
    const writes = recordScrollWrites(screen.getByTestId("inbox-pane-scroller"));
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(writes.length).toBeGreaterThanOrEqual(2));
    expect(writes[0]).toBe(HEADING_AT);
    const markInView = MARK_AT + MARK_HEIGHT - COLUMN_HEIGHT;
    expect(writes[1]).toBe(markInView);
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(markInView));
    const mark = view.container.querySelector('[data-id="mark-1"]');
    if (mark === null) throw new Error("the document drew no mark");
    const box = mark.getBoundingClientRect();
    expect(box.top).toBeGreaterThanOrEqual(0);
    expect(box.bottom).toBeLessThanOrEqual(COLUMN_HEIGHT);
    expect(active).toContainEqual(["mark-1"]);
  } finally {
    view.unmount();
    restoreLayout();
  }
});

for (const [words, height, at] of [
  ["a short comment stands whole at the foot of the column", 50, MARK_AT + MARK_HEIGHT + 50 - 300],
  [
    "a comment taller than the column starts right under the pane's first line",
    1000,
    MARK_AT + MARK_HEIGHT - HEAD_LINE_HEIGHT,
  ],
] as const) {
  test(`${words}, when its words stand far down the section`, async () => {
    const restoreLayout = layOutColumn(height);
    const { runtime, view } = renderPane(
      issueThread(),
      drawDocument(
        [],
        `<div data-pane-head-line data-drawn-head-line></div>${DRAWN_DOCUMENT}` +
          "<div data-dispatch-thread-slot><div data-inbox-thread-turn data-drawn-comment>Why three?</div></div>"
      )
    );
    try {
      const scroller = screen.getByTestId("inbox-pane-scroller");
      recordScrollWrites(scroller);
      await waitFor(() => expect(runtime.connections).toHaveLength(1));
      act(() => runtime.sync());
      await waitFor(() => expect(scroller.scrollTop).toBe(at));
    } finally {
      view.unmount();
      restoreLayout();
    }
  });
}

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

const ANCHORED_REPLY = "Three is enough.";
const LATER = "2026-10-12T01:00:00Z";

function drawAnchoredBlock(inner: CreateEditor): CreateEditor {
  return async (root, options) => {
    const { anchoredBlock } = options;
    const slot = document.createElement("div");
    slot.dataset.testid = "anchored-slot";
    const handle = await inner(root, {
      ...options,
      anchoredBlock: undefined,
      onConstructed: (construction) =>
        options.onConstructed?.({
          ...construction,
          destroy: async () => {
            slot.remove();
            anchoredBlock?.onHostChange(undefined);
            await construction.destroy();
          },
        }),
    });
    root.innerHTML = DRAWN_DOCUMENT;
    root.append(slot);
    anchoredBlock?.onHostChange({ blockId: "budget", slot });
    return handle;
  };
}

function anchoredRead(): CommentRead {
  const turn = (id: string, body: string) => ({
    author: { id: "bob", kind: "user" },
    body,
    created_at: "2026-10-12T00:00:00Z",
    edited_at: null,
    id,
    issue_key: "CORE-1",
    suggestion: null,
  });
  return {
    comment: turn("comment-1", "The retry budget"),
    replies: [turn("comment-2", ANCHORED_REPLY)],
  } as unknown as CommentRead;
}

test("a comment anchored in a document has one level-two heading with its subject while the document is read, and in the drawn document while its own read is out, refused and drawn", async () => {
  const opened = Promise.withResolvers<void>();
  getArtifact.mockImplementation(async (id) => {
    await opened.promise;
    return documentRow(spec(id));
  });
  const reads: ReturnType<typeof Promise.withResolvers<CommentRead>>[] = [];
  getComment.mockImplementation(() => {
    const read = Promise.withResolvers<CommentRead>();
    reads.push(read);
    return read.promise;
  });
  const { runtime, view } = renderPane(issueThread(), drawAnchoredBlock);
  try {
    const pane = screen.getByTestId("inbox-pane");
    const headings = () =>
      within(pane)
        .queryAllByRole("heading", { level: 2 })
        .map((heading) => heading.textContent)
        .filter((words) => words !== "Rollout");
    expect(pane.querySelector("[data-inbox-document-loading]")).not.toBeNull();
    expect(headings(), "the document is being read").toEqual(["The retry budget"]);

    await waitFor(() => expect(getArtifact).toHaveBeenCalled());
    await act(async () => opened.resolve());
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    expect(await within(pane).findByRole("status", { name: "Opening the thread" })).toBeVisible();
    expect(pane.querySelector("[data-inbox-document-loading]")).toBeNull();
    expect(headings(), "the thread is being read").toEqual(["The retry budget"]);

    await waitFor(() => expect(reads).toHaveLength(1));
    await act(async () => reads.at(-1)?.reject(new Error("the read is refused")));
    const failure = await within(pane).findByRole("alert");
    expect(headings(), "the thread's read is refused").toEqual(["The retry budget"]);

    act(() => within(failure).getByRole("button", { name: "Retry" }).click());
    await waitFor(() => expect(reads).toHaveLength(2));
    await act(async () => reads.at(-1)?.resolve(anchoredRead()));
    expect(await within(pane).findByText(ANCHORED_REPLY)).toBeVisible();
    expect(headings(), "the conversation is drawn").toEqual(["The retry budget"]);
  } finally {
    view.unmount();
  }
});

test("the column of an anchored comment holds its reply box's room while the thread is read, gives it back when the read is refused, and draws the box in it", async () => {
  const reads: ReturnType<typeof Promise.withResolvers<CommentRead>>[] = [];
  getComment.mockImplementation(() => {
    const read = Promise.withResolvers<CommentRead>();
    reads.push(read);
    return read.promise;
  });
  const { runtime, view } = renderPane(issueThread(), drawAnchoredBlock);
  try {
    const pane = screen.getByTestId("inbox-pane");
    const foot = () => pane.querySelector<HTMLElement>("[data-held-foot]");
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    expect(await within(pane).findByRole("status", { name: "Opening the thread" })).toBeVisible();
    expect(foot()).not.toBeNull();
    expect(within(pane).queryByRole("textbox", { name: "Reply" })).toBeNull();

    await waitFor(() => expect(reads).toHaveLength(1));
    await act(async () => reads.at(-1)?.reject(new Error("the read is refused")));
    const failure = await within(pane).findByRole("alert");
    expect(foot()).toBeNull();

    act(() => within(failure).getByRole("button", { name: "Retry" }).click());
    await waitFor(() => expect(reads).toHaveLength(2));
    await act(async () => reads.at(-1)?.resolve(anchoredRead()));
    expect(await within(pane).findByText(ANCHORED_REPLY)).toBeVisible();
    expect(foot()).toContainElement(within(pane).getByRole("textbox", { name: "Reply" }));
  } finally {
    view.unmount();
  }
});

test("the live anchored pane installs its paragraph view and draws requirements without a slot", async () => {
  const building = Promise.withResolvers<{ handle: EditorHandle } | { error: unknown }>();
  const { runtime, view } = renderPane(issueThread(), (inner) => async (root, options) => {
    try {
      const handle = await inner(root, options);
      building.resolve({ handle });
      return handle;
    } catch (error) {
      building.resolve({ error });
      throw error;
    }
  });
  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    const built = await act(async () => {
      runtime.sync();
      return building.promise;
    });
    if ("error" in built) throw built.error;
    expect(runtime.editors).toHaveLength(1);
    expect(runtime.editors[0]?.options.anchoredBlock?.blockId).toBe("budget");
    expect(typeof runtime.editors[0]?.options.onConstructed).toBe("function");
    const paragraph = built.handle.view.state.schema.node("paragraph", { blockId: "budget" }, [
      built.handle.view.state.schema.text("Each lease gets three attempts."),
    ]);
    const nodeViews = runtime.editors[0]?.viewProps.nodeViews as Record<
      string,
      ((node: ProseMirrorNode) => NodeView) | undefined
    >;
    const anchored = await act(async () => nodeViews.paragraph?.(paragraph));
    expect(anchored?.dom).toHaveAttribute("data-dispatch-thread-anchor", "budget");
    expect(anchored?.dom.querySelector('[data-dispatch-thread-slot="budget"]')).not.toBeNull();
    await act(async () => anchored?.destroy?.());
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

function aKeyActs(key: string): boolean {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key });
  return (document.activeElement ?? document.body).dispatchEvent(event);
}

async function writeAReply(createEditor: (inner: CreateEditor) => CreateEditor) {
  getComment.mockResolvedValue(anchoredRead());
  const user = userEvent.setup();
  const pane = renderPane(issueThread(), createEditor);
  await waitFor(() => expect(pane.runtime.connections).toHaveLength(1));
  act(() => pane.runtime.sync());
  const box = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
  await user.click(box);
  await user.keyboard("Three is");
  return {
    ...pane,
    box,
    async returnsAs(editors: number) {
      await waitFor(() => expect(pane.runtime.connections).toHaveLength(editors));
      act(() => pane.runtime.sync());
      await waitFor(() => expect(pane.runtime.editors).toHaveLength(editors));
      await act(async () => {});
    },
    user,
  };
}

test("a reply that is being written keeps its box, its text and the cursor while its document is away, and the thread is back in the document after it", async () => {
  const stop = holdKeysOfALostText();
  const { box, returnsAs, runtime, user, view } = await writeAReply(drawAnchoredBlock);
  try {
    await user.keyboard("{ArrowLeft}");
    await act(async () => runtime.refuse());
    expect(screen.queryByTestId("anchored-slot")).toBeNull();
    expect(document.activeElement).toBe(box);
    await user.keyboard("!");
    expect(box).toHaveValue("Three i!s");
    await returnsAs(2);
    expect(within(screen.getByTestId("anchored-slot")).getByText("The retry budget")).toBeVisible();
    expect(document.querySelector("[data-foot-line-text]")).toHaveTextContent(ANCHORED_REPLY);
    expect(screen.getAllByRole("textbox", { name: "Reply" })).toEqual([box]);
    expect(document.activeElement).toBe(box);
    await user.keyboard("?");
    expect(box).toHaveValue("Three i!?s");
  } finally {
    view.unmount();
    stop();
  }
});

test("another thread that is opened while the document is away has its own box and is drawn with its own block", async () => {
  const { box, rerender, returnsAs, runtime, view } = await writeAReply(drawAnchoredBlock);
  try {
    await act(async () => runtime.refuse());
    rerender(
      issueThread({
        anchor: {
          artifact_id: "artifact-1",
          block_id: "rollout",
          mark_id: "mark-2",
          orphaned: false,
          quote: "Rollout",
          version: 1,
        },
        thread_id: "comment-9",
      })
    );
    expect(box.isConnected).toBe(false);
    expect(screen.queryByRole("textbox", { name: "Reply" })).toBeNull();
    await returnsAs(2);
    expect(await screen.findByRole("textbox", { name: "Reply" })).toHaveValue("");
  } finally {
    view.unmount();
  }
});

test("a reply that arrives while the document is away is read once its thread is back in view", async () => {
  const viewport = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const { client, returnsAs, runtime, view } = await writeAReply(drawAnchoredBlock);
  try {
    act(() => {
      client.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, {
        as_of: LATER,
        limit: 0,
        offset: 0,
        rows: [issueThread()],
        total: 1,
      });
    });
    await act(async () => runtime.refuse());
    const read = anchoredRead();
    const replies = read.replies ?? [];
    const late = {
      ...(replies[0] as Comment),
      body: "Make it four.",
      created_at: LATER,
      id: "comment-3",
    };
    act(() => {
      client.setQueryData(commentQuery("comment-1").queryKey, {
        ...read,
        replies: [...replies, late],
      });
    });
    await returnsAs(2);
    const line = document.querySelector<HTMLElement>("[data-foot-line]");
    if (line === null) throw new Error("the conversation's line is not drawn");
    await act(async () => line.click());
    const newest = document.querySelector(
      '[data-foot-conversation] [data-inbox-thread-turn="comment-3"]'
    );
    const watched = newest?.parentElement;
    if (watched == null) throw new Error("the late reply is not drawn");
    await onFakeClock(() => dwellOn(viewport, watched));
    expect(mark.mock.calls.map(([thread, body]) => [thread, body])).toEqual([
      ["comment-1", { read_through: LATER }],
    ]);
  } finally {
    view.unmount();
    viewport.restore();
  }
});

for (const document of ["stands", "is away"] as const) {
  test(`another thread on the same block takes over neither the box nor its text while the document ${document}`, async () => {
    const { box, rerender, runtime, view } = await writeAReply(drawAnchoredBlock);
    try {
      if (document === "is away") await act(async () => runtime.refuse());
      rerender(issueThread({ thread_id: "comment-9" }));
      const next = await screen.findByRole("textbox", { name: "Reply" });
      expect(next).toHaveValue("");
      expect(next).not.toBe(box);
      expect(next).not.toHaveFocus();
      rerender(issueThread());
      expect(await screen.findByDisplayValue("Three is")).toBeVisible();
    } finally {
      view.unmount();
    }
  });
}

test("the keys after a reply's document came back without its block act on nothing until a press", async () => {
  const stop = holdKeysOfALostText();
  let built = 0;
  const { box, returnsAs, runtime, view } = await writeAReply((inner) => async (root, options) => {
    built += 1;
    if (built === 1) return drawAnchoredBlock(inner)(root, options);
    const handle = await inner(root, { ...options, anchoredBlock: undefined });
    root.innerHTML = '<h2 data-block-id="rollout">Rollout</h2>';
    return handle;
  });
  try {
    await act(async () => runtime.refuse());
    await returnsAs(2);
    await waitFor(() => expect(box.isConnected).toBe(false));
    const again = await screen.findByRole("textbox", { name: "Reply" });
    expect(again).toHaveValue("Three is");
    expect(aKeyActs("j"), "a key after the box has gone").toBe(false);
    again.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    expect(aKeyActs("j"), "a key after a press").toBe(true);
  } finally {
    view.unmount();
    stop();
  }
});
