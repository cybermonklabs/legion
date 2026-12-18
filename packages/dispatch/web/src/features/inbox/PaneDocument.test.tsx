import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { drawnDocument } from "../../__tests__/drawn-document";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type {
  Artifact,
  ArtifactText,
  Comment,
  DispatchEvent,
  IssueDetails,
  MyReplyThreadRow,
} from "../../api/types";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "../doc/DocumentView";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { resetMermaidDiagrams } from "../refs/mermaid-diagrams";
import { installFakeMermaidWorker } from "../refs/mermaid-worker-fixture";
import { ATTACH_BATCH } from "../refs/useRenderedMarkdown";
import { AskAssignWritesProvider } from "./AssignToMe";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";
import { DocumentPane } from "./PaneDocument";
import { ReadingPane } from "./ReadingPane";
import { ThreadPane } from "./ThreadPane";

type TextTree = NonNullable<ArtifactText["markdown_tree"]>;
type TextBlock = NonNullable<TextTree["content"]>[number];
/**
 * The pane reads the selected document's text with blocks. It places the section and mark
 * without moving the reader's focus, and does not fall back before both paint and lookup finish.
 */

// The thread's subject draws through the shared renderer, whose Markdown engine loads lazily,
// and the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const inboxMocks = installInboxApiMocks();

let getArtifact: Mock<typeof api.getArtifact>;
let getArtifactText: Mock<typeof api.getArtifactText>;
let getIssue: Mock<typeof api.getIssue>;
let listComments: Mock<typeof api.listComments>;

beforeEach(() => {
  getArtifact = spyOn(api, "getArtifact").mockImplementation(async (id) => spec(id));
  getArtifactText = spyOn(api, "getArtifactText").mockImplementation(async () => paneText());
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

const heading: TextBlock = {
  attrs: { blockId: "rollout" },
  content: [{ type: "text", text: "Rollout" }],
  type: "heading",
};
function paragraph(blockId: string, text: string, markId?: string): TextBlock {
  return {
    attrs: { blockId },
    content: [
      {
        type: "text",
        text,
        marks: markId === undefined ? undefined : [{ type: "proofComment", attrs: { id: markId } }],
      },
    ],
    type: "paragraph",
  };
}
const budget = paragraph("budget", "three attempts", "mark-1");
function paneText(content: TextBlock[] = [heading, budget], token = "first"): ArtifactText {
  return {
    blocks: [],
    markdown: "",
    markdown_tree: { type: "doc", content },
    token,
    unsettled: false,
    version: 1,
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
    if (this.matches('[data-block-id="nested"]')) {
      return new DOMRect(0, 1300 - scrolled, 300, 100);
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

function renderPane(thread: MyReplyThreadRow, seed?: (client: QueryClient) => void) {
  const fake = fakeDocumentRuntime();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["artifact", "artifact-1", "asks"], []);
  client.setQueryData(["asks", "CORE-1"], []);
  seed?.(client);
  const tree = (row: MyReplyThreadRow) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={fake.runtime}>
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
    client,
    rerender: (row: MyReplyThreadRow) => view.rerender(tree(row)),
    runtime: fake,
    view,
  };
}

test("P1: a row reads its document once, with its blocks, while the skeleton is shown", async () => {
  const held = Promise.withResolvers<Artifact>();
  const text = Promise.withResolvers<ArtifactText>();
  getArtifact.mockImplementation(() => held.promise);
  getArtifactText.mockImplementation(() => text.promise);
  const { runtime, view } = renderPane(issueThread());
  try {
    await waitFor(() =>
      expect(getArtifactText).toHaveBeenCalledWith("artifact-1", { blocks: true, marks: true })
    );
    expect(getArtifact.mock.calls).toEqual([["artifact-1"]]);
    // While the read is out, the pane says which document it is opening: the issue's, since the
    // anchor names no document.
    screen.getByRole("status", { name: "Opening CORE-1's document" });
    await act(async () => {
      held.resolve(spec("artifact-1"));
      text.resolve(paneText());
    });
    await drawnDocument();
    expect(screen.queryByRole("status", { name: "Opening CORE-1's document" })).toBeNull();
    expect(getArtifact.mock.calls).toEqual([["artifact-1"]]);
    expect(getArtifactText).toHaveBeenCalledTimes(1);
    expect(runtime.connections).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

// The pane draws its document without the reader's identity, which the ask cards in it read
// themselves. Held: the identity read is never answered. Refused: Dispatch answers it 500. The
// file answers the identity through `api.whoAmI` (`installInboxApiMocks`), so the row answers it
// there too.
test.each(["held", "refused"])(
  "the pane draws its document with the identity read %s",
  async (identity) => {
    if (identity === "held") {
      inboxMocks.whoAmI.mockReturnValue(new Promise(() => {}));
    } else {
      inboxMocks.whoAmI.mockRejectedValue(new ApiError(500, { code: "TEST_REFUSED" }));
    }
    const { client, view } = renderPane(issueThread(), (cache) =>
      cache.removeQueries({ exact: true, queryKey: ["whoami"] })
    );
    try {
      await drawnDocument();
      expect(screen.queryByRole("status", { name: "Opening CORE-1's document" })).toBeNull();
      // A component in the pane that reads the identity takes the refusal inside a wait, never
      // after the row's last one, where React would report it outside `act`.
      if (identity === "refused") {
        await waitFor(() => expect(client.isFetching({ queryKey: ["whoami"] })).toBe(0));
      }
    } finally {
      view.unmount();
    }
  }
);

// The pane draws its threads' anchor marks, so its read of the document's text asks Dispatch for
// them (`Dispatch-Marks: 1`) beside the tree every request asks for (`Dispatch-Trees: 1`), with
// the blocks and the asks it reads.
test("the pane's text read asks for the anchor marks beside the tree", async () => {
  getArtifactText.mockRestore();
  const reads: Record<string, string | null>[] = [];
  answerRequests(
    http.get("/api/v1/artifacts/:id/text", ({ request }) => {
      const url = new URL(request.url);
      reads.push({
        asks: request.headers.get("Dispatch-Asks"),
        marks: request.headers.get("Dispatch-Marks"),
        path: `${url.pathname}${url.search}`,
        trees: request.headers.get("Dispatch-Trees"),
      });
      return Response.json(paneText());
    })
  );
  const { view } = renderPane(issueThread());
  try {
    await drawnDocument();
    expect(reads).toEqual([
      {
        asks: "1",
        marks: "1",
        path: "/api/v1/artifacts/artifact-1/text?blocks=true",
        trees: "1",
      },
    ]);
  } finally {
    view.unmount();
  }
});

test("P3: the mark comes into view after the section is placed and the bar is drawn", async () => {
  const restoreLayout = layOutColumn();
  const { view } = renderPane(issueThread());
  try {
    const writes = recordScrollWrites(screen.getByTestId("inbox-pane-scroller"));
    await drawnDocument();
    expect(await screen.findByTestId("pane-section-bar")).toBeInTheDocument();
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
    expect(mark).toHaveClass("dispatch-mark-active");
  } finally {
    view.unmount();
    restoreLayout();
  }
});

test("bringing the mark into view moves no focus", async () => {
  const restoreLayout = layOutColumn();
  const { view } = renderPane(issueThread());
  try {
    const row = screen.getByRole("button", { name: "The selected row" });
    act(() => row.focus());
    expect(document.activeElement).toBe(row);
    const writes = recordScrollWrites(screen.getByTestId("inbox-pane-scroller"));
    await waitFor(() => expect(writes).toContain(MARK_AT + MARK_HEIGHT - COLUMN_HEIGHT));
    expect(document.activeElement).toBe(row);
  } finally {
    view.unmount();
    restoreLayout();
  }
});

function versionEvent(artifactId = "artifact-1"): DispatchEvent {
  return {
    type: "artifact.version",
    artifact_id: artifactId,
    issue_key: "CORE-1",
    payload: { artifact_id: artifactId },
  } as unknown as DispatchEvent;
}

const fallback = () => screen.getByTestId("inbox-pane").querySelector("[data-inbox-pane-fallback]");

test.each([true, false])(
  "P2/P4/P5: sliced pane waits for completion (block present: %p)",
  async (present) => {
    const blocks = Array.from({ length: ATTACH_BATCH + 10 }, (_, i) =>
      paragraph(`filler-${i}`, `Earlier paragraph ${i}`)
    );
    const text = paneText([heading, ...blocks, ...(present ? [budget] : [])]);
    const clock = spyOn(performance, "now").mockReturnValue(0);
    jest.useFakeTimers();
    const { view } = renderPane(issueThread(), (client) => {
      client.setQueryData(["artifact", "artifact-1"], spec("artifact-1"));
      client.setQueryData(["artifact", "artifact-1", "display-text"], text);
      client.setQueryData(["artifact", "artifact-1", "block-path", "budget"], { path: [] });
    });
    try {
      await act(settle);
      // The first slice, read before any time passes, as `DocumentView.test.tsx`'s V12 reads it.
      const doc = screen.getByRole("article", { name: "Document" });
      expect(doc.querySelector("[data-markdown-pending]")).not.toBeNull();
      expect(doc).not.toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE);
      expect(doc.querySelector('[data-block-id="budget"]')).toBeNull();
      expect(fallback()).toBeNull();
      const column = screen.getByTestId("inbox-pane-scroller");
      column.scrollTop = 75;
      act(() => column.dispatchEvent(new Event("scroll")));
      await tick(30, 1);
      if (present) {
        expect(doc).toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE);
        expect(doc.querySelector("[data-dispatch-thread-anchor]")).toHaveAttribute(
          "data-dispatch-thread-anchor",
          "budget"
        );
        expect(column.scrollTop).toBe(75);
      } else {
        expect(fallback()?.querySelector("[data-inbox-thread-quote]")).toHaveTextContent(
          "three attempts"
        );
      }
    } finally {
      view.unmount();
      realClock();
      clock.mockRestore();
    }
  }
);

test.each(["failed read", "refused tree"])(
  "P6: a %s falls back, and a fresh token lets the same row draw",
  async (failure) => {
    if (failure === "failed read") {
      getArtifactText.mockRejectedValueOnce(new ApiError(409, { code: "DOC_SCHEMA" }));
    } else {
      getArtifactText.mockResolvedValueOnce(paneText([{ type: "unknown_block" }]));
    }
    const path = spyOn(api, "getArtifactBlockPath").mockReturnValue(new Promise(() => {}));
    const { client, view } = renderPane(issueThread());
    try {
      await waitFor(() => expect(fallback()).not.toBeNull());
      expect(screen.queryByRole("article", { name: "Document" })).toBeNull();
      getArtifactText.mockResolvedValue(paneText([heading, budget], "recovered"));
      act(() => refreshQueries(client, eventRefreshTargets(versionEvent())));
      expect((await drawnDocument()).querySelector("[data-dispatch-thread-slot]")).not.toBeNull();
      expect(getArtifactText).toHaveBeenCalledTimes(2);
      expect(fallback()).toBeNull();
    } finally {
      view.unmount();
      path.mockRestore();
    }
  }
);

test("P7: a version event redraws with one new read and keeps the reader's place", async () => {
  const { client, view } = renderPane(issueThread());
  try {
    await drawnDocument();
    const column = screen.getByTestId("inbox-pane-scroller");
    column.scrollTop = 87;
    act(() => column.dispatchEvent(new Event("scroll")));
    getArtifactText.mockResolvedValue(
      paneText([heading, budget, paragraph("new", "New version words")], "second")
    );
    act(() => refreshQueries(client, eventRefreshTargets(versionEvent())));
    await screen.findByText("New version words");
    expect(getArtifactText).toHaveBeenCalledTimes(2);
    expect(column.scrollTop).toBe(87);
  } finally {
    view.unmount();
  }
});

test("P8: another row in the same document reuses the text read and places its own item", async () => {
  const row = issueThread();
  getArtifactText.mockResolvedValue(
    paneText([heading, budget, paragraph("lease", "one lease", "mark-2")])
  );
  const { rerender, view } = renderPane(row);
  try {
    const doc = await drawnDocument();
    expect(doc.querySelector(".dispatch-mark-active")).toHaveAttribute("data-id", "mark-1");
    rerender(
      issueThread({
        ...row,
        thread_id: "comment-3",
        anchor: {
          artifact_id: "artifact-1",
          block_id: "lease",
          mark_id: "mark-2",
          orphaned: false,
          quote: "one lease",
          version: 1,
        },
      })
    );
    await waitFor(() =>
      expect(doc.querySelector(".dispatch-mark-active")).toHaveAttribute("data-id", "mark-2")
    );
    expect(doc.querySelector("[data-dispatch-thread-anchor]")).toHaveAttribute(
      "data-dispatch-thread-anchor",
      "lease"
    );
    expect(getArtifactText).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

const cellPath = {
  id: "budget",
  type: "paragraph",
  path: [{ id: "table", type: "table", index: 1 }],
};
const table: TextBlock = {
  type: "table",
  attrs: { blockId: "table" },
  content: [
    {
      type: "table_row",
      content: [{ type: "table_cell", content: [{ type: "paragraph", content: budget.content }] }],
    },
  ],
};

test("P9: a late block path places a cell's thread under the table", async () => {
  const path = Promise.withResolvers<typeof cellPath>();
  const readPath = spyOn(api, "getArtifactBlockPath").mockReturnValue(path.promise);
  getArtifactText.mockResolvedValue(paneText([heading, table]));
  const restoreLayout = layOutColumn();
  const { view } = renderPane(issueThread());
  try {
    const doc = await drawnDocument();
    expect(readPath).toHaveBeenCalledWith("artifact-1", "budget");
    expect(fallback()).toBeNull();
    expect(doc.querySelector("[data-dispatch-thread-slot]")).toBeNull();
    path.resolve(cellPath);
    await waitFor(() => {
      const wrap = doc.querySelector('[data-dispatch-thread-anchor="budget"]');
      expect(wrap?.querySelector("table")).not.toBeNull();
      expect(wrap?.querySelector("[data-dispatch-thread-slot]")).not.toBeNull();
    });
    expect(await screen.findByTestId("pane-section-bar")).toBeInTheDocument();
    expect(screen.getByTestId("inbox-pane-scroller").scrollTop).toBe(
      MARK_AT + MARK_HEIGHT - COLUMN_HEIGHT
    );
  } finally {
    view.unmount();
    readPath.mockRestore();
    restoreLayout();
  }
});

test.each([404, "unknown"])(
  "P10: a block path answering %p falls back to the quoted thread",
  async (answer) => {
    const path = spyOn(api, "getArtifactBlockPath");
    if (answer === 404) path.mockRejectedValue(new ApiError(404, { code: "BLOCK_NOT_FOUND" }));
    else
      path.mockResolvedValue({ ...cellPath, path: [{ id: "unknown", index: 1, type: "table" }] });
    getArtifactText.mockResolvedValue(paneText([heading, table]));
    const { view } = renderPane(issueThread());
    try {
      await waitFor(() =>
        expect(fallback()?.querySelector("[data-inbox-thread-quote]")).toHaveTextContent(
          "three attempts"
        )
      );
    } finally {
      view.unmount();
      path.mockRestore();
    }
  }
);

const decisionMarkdown =
  ':::ask{#nested urgency="med"}\nShip behind a flag?\n\n- Ship\n- Hold\n:::';
const decisionRow = issueAsk({
  block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
  block_id: "nested",
  options: [{ label: "Ship" }, { label: "Hold" }],
  question: "Ship behind a flag?",
});

function renderDecision() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["asks", "CORE-1"], [decisionRow]);
  client.setQueryData(["artifact", "artifact-1", "asks"], []);
  return {
    client,
    view: render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <MarginProvider>
            <SnoozeWrites>
              <AskAssignWritesProvider>
                <ReadingPane
                  onAnswered={() => {}}
                  row={{ kind: "ask", ask: decisionRow }}
                  viewer="alice"
                />
              </AskAssignWritesProvider>
            </SnoozeWrites>
          </MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    ),
  };
}

test("P11: Skip to the answer reaches a decision nested in a list", async () => {
  const markdown = `- A list item\n\n  ${decisionMarkdown.replaceAll("\n", "\n  ")}`;
  const content = (displayTree(markdown) as TextTree | undefined)?.content ?? [];
  getArtifactText.mockResolvedValue(paneText([heading, ...content]));
  const getAsk = mockAskReads([decisionRow]);
  const restoreLayout = layOutColumn();
  const { view } = renderDecision();
  try {
    const doc = await drawnDocument();
    const card = doc.querySelector(
      `li [data-block-id="nested"] [data-ask-card="${decisionRow.id}"]`
    );
    expect(card).not.toBeNull();
    expect(await screen.findByTestId("pane-section-bar")).toBeInTheDocument();
    const column = screen.getByTestId("inbox-pane-scroller");
    expect(column.scrollTop).toBe(HEADING_AT);
    await userEvent.setup().click(screen.getByRole("button", { name: "Skip to the answer" }));
    expect(column.scrollTop).toBe(1300);
  } finally {
    view.unmount();
    restoreLayout();
    getAsk.mockRestore();
  }
});

test("P12: a version moves the same open thread, preserving reply content, draft, focus and caret", async () => {
  const user = userEvent.setup();
  const markdown =
    "```mermaid\nflowchart TD\nA-->B\n```\n\n![A picture](https://example.com/preview.png)";
  const worker = installFakeMermaidWorker();
  const replies: Comment[] = ["The retry budget", "An older reply", markdown, "Another reply"].map(
    (body, index) => ({
      ...commentDeliveryFields(),
      anchor: null,
      ask_id: null,
      author: { id: "bob", kind: "user" },
      body,
      body_tree: displayTree(body),
      created_at: `2026-10-12T00:0${index}:00Z`,
      edited_at: null,
      id: `comment-${index + 1}`,
      issue_key: "CORE-1",
      reply_to: index === 0 ? null : "comment-1",
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    })
  );
  listComments.mockResolvedValue(replies);
  const { client, view } = renderPane(issueThread({ unread: false }));
  try {
    const doc = await drawnDocument();
    const thread = await waitFor(() => {
      const element = doc.querySelector<HTMLElement>('[data-inbox-thread="comment-1"]');
      if (element === null) throw new Error("The thread has no slot");
      return element;
    });
    await user.click(within(thread).getByRole("button", { name: "Show 1 earlier reply" }));
    const reply = within(thread).getByRole<HTMLTextAreaElement>("textbox");
    await user.type(reply, "draft words");
    reply.setSelectionRange(2, 7);
    getArtifactText.mockResolvedValue(
      paneText([heading, paragraph("budget", "three attempts and new words", "mark-1")], "second")
    );
    act(() => refreshQueries(client, eventRefreshTargets(versionEvent())));
    await screen.findByText("three attempts and new words");
    expect(doc.querySelector('[data-inbox-thread="comment-1"]')).toBe(thread);
    expect(within(thread).getByText("An older reply")).toBeInTheDocument();
    expect(reply).toHaveValue("draft words");
    expect(reply).toHaveFocus();
    expect([reply.selectionStart, reply.selectionEnd]).toEqual([2, 7]);
    expect(thread.querySelectorAll("figure.dispatch-mermaid")).toHaveLength(1);
    expect(within(thread).getAllByText("Mermaid source")).toHaveLength(1);
    expect(within(thread).getAllByRole("img", { name: "A picture" })).toHaveLength(1);
  } finally {
    view.unmount();
    resetMermaidDiagrams();
    worker.restore();
  }
});

test("P13: repaint keeps the decision's footer, option, draft, focus and caret", async () => {
  const user = userEvent.setup();
  const content = (displayTree(decisionMarkdown) as TextTree | undefined)?.content ?? [];
  getArtifactText.mockResolvedValue(paneText(content));
  const getAsk = mockAskReads([decisionRow]);
  const { client, view } = renderDecision();
  try {
    const doc = await drawnDocument();
    // A decision pane places its block too, but has no thread for that block to take.
    expect(doc.querySelector("[data-dispatch-thread-anchor]")).toBeNull();
    const footer = doc.querySelector<HTMLElement>("[data-dispatch-ask-footer]");
    if (footer === null) throw new Error("The decision has no footer");
    await user.click(await within(footer).findByRole("radio", { name: "Ship" }));
    const field = within(footer).getByRole<HTMLTextAreaElement>("textbox");
    await user.type(field, "draft answer");
    field.setSelectionRange(2, 6);
    getArtifactText.mockResolvedValue(
      paneText([paragraph("new", "Version changed"), ...content], "second")
    );
    act(() => refreshQueries(client, eventRefreshTargets(versionEvent())));
    await screen.findByText("Version changed");
    expect(doc.querySelector("[data-dispatch-ask-footer]")).toBe(footer);
    expect(within(footer).getByRole("radio", { name: "Ship" })).toBeChecked();
    expect(field).toHaveValue("draft answer");
    expect(field).toHaveFocus();
    expect([field.selectionStart, field.selectionEnd]).toEqual([2, 6]);
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("P14: a source ask's event reads a project document's copy again", async () => {
  const content = (displayTree(decisionMarkdown) as TextTree | undefined)?.content ?? [];
  const copy = {
    block_id: "nested",
    copied_from: "source-ask",
    copied_from_document: "dispatch://CORE/artifact/plan",
  };
  getArtifact.mockResolvedValue({ ...spec("artifact-1"), issue_key: null });
  getArtifactText.mockResolvedValueOnce({
    ...paneText(content),
    asks: [{ ...copy, state: "open" }],
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const asks = spyOn(api, "listArtifactAsks").mockResolvedValue([]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <DocumentPane
            anchoredThread={undefined}
            artifactId="artifact-1"
            blockId="nested"
            fallback="No document"
            head={() => null}
            issueKey={null}
            item="copy"
            loadingName="Notes"
            onAskAnswered={() => {}}
          />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await drawnDocument();
    expect(screen.queryByText("Ship on Friday.")).toBeNull();
    getArtifactText.mockResolvedValue({
      ...paneText(content, "second"),
      asks: [
        {
          ...copy,
          state: "answered",
          answer: "Ship on Friday.",
          answered_by: "alice",
          selected: ["Ship"],
        },
      ],
    });
    act(() =>
      refreshQueries(
        client,
        eventRefreshTargets({
          type: "ask.answered",
          artifact_id: "source-doc",
          issue_key: null,
          project: "CORE",
          payload: {
            id: "source-ask",
            block_id: "source-block",
            block_artifact: { id: "source-doc" },
          },
        } as DispatchEvent)
      )
    );
    expect(await screen.findByText("Ship on Friday.")).toBeInTheDocument();
    expect(getArtifactText).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    asks.mockRestore();
  }
});

// The coverage marks of a requirement are the Spec panel's alone: the pane draws a requirement as
// the typed block's own drawing does, with no slot for a mark.
test("the pane draws a requirement with no slot", async () => {
  const requirement: TextBlock = {
    attrs: { blockId: "r1" },
    content: [paragraph("r1-words", "The page draws each requirement once.")],
    type: "requirement",
  };
  getArtifactText.mockResolvedValue(paneText([heading, requirement, budget]));
  const { runtime, view } = renderPane(issueThread());
  try {
    const doc = await drawnDocument();
    expect(
      doc.querySelector('[data-proof-block-type="requirement"]'),
      "the pane drew no requirement"
    ).toHaveTextContent("The page draws each requirement once.");
    expect(doc.querySelectorAll("[data-requirement-slot]")).toHaveLength(0);
    expect(runtime.editors).toHaveLength(0);
  } finally {
    view.unmount();
  }
});
