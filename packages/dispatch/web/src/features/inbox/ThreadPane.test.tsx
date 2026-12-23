import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import type { CommentWithTrees, IssueReferenceSummary, MyReplyThreadRow } from "../../api/types";
import { DocumentRuntime } from "../doc/runtime";
import { artifact } from "../issue-page/decisions-filter/decisions-fixtures";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { plannerAgentRow } from "../threads/replies-fixture";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { RowDismissContext } from "./DismissControl";
import { cardIssue, installInboxApiMocks, mockCommentThreadReads } from "./inbox-fixture";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { ThreadPane } from "./ThreadPane";
import { ThreadRowCard } from "./ThreadRowCard";
import { ThreadTitle } from "./ThreadTitle";

/**
 * The reading pane over a comment on document text whose anchor it cannot place
 * (the in-document pane, R3): it draws the thread with its quote, and reads no
 * document. Only an orphaned anchor's text is gone, so only it also gets the
 * document page's sentence that the text changed; an anchor across top-level
 * blocks names no block of its own, and its text still exists.
 */

// The thread's subject draws through the shared renderer, whose Markdown engine loads lazily,
// and the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const mocks = installInboxApiMocks();

let getArtifact: Mock<typeof api.getArtifact>;
let getComment: Mock<typeof api.getComment>;

beforeEach(() => {
  getArtifact = spyOn(api, "getArtifact").mockRejectedValue(new Error("no document is read"));
  // The root read is separate from the issue read shared by the head and body.
  getComment = mockCommentThreadReads([]);
});

afterEach(() => {
  getArtifact.mockRestore();
  getComment.mockRestore();
});

/** The document page's words for text that changed, as the pane draws them. */
const CHANGED_TEXT = "Text changed. The selected range no longer exists in this document.";

/** A comment on issue CORE-1's spec whose anchor names no block of it, orphaned or not. */
function threadNamingNoBlock(orphaned: boolean): MyReplyThreadRow {
  return {
    anchor: {
      artifact_id: "artifact-1",
      block_id: null,
      mark_id: "mark-1",
      orphaned,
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
  };
}

function renderThread(children: ReactNode) {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <MarginProvider>{children}</MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { fake, view };
}

/** Draws the pane over `thread`, hands `check` the document body's fall-back once it has drawn
 *  the quote, as a card draws it, and holds that nothing read the document or opened it. */
async function drawFallback(
  thread: MyReplyThreadRow,
  check: (body: HTMLElement) => void
): Promise<void> {
  // On the fake clock from before the first render, so the settle the pane would wait out
  // before a document read is a timer this row moves the clock past.
  jest.useFakeTimers();
  const { fake, view } = renderThread(<ThreadPane thread={thread} />);
  try {
    await tick(DOCUMENT_SETTLE_MS * 2);
    const pane = screen.getByTestId("inbox-pane");
    const body = pane.querySelector<HTMLElement>('[data-inbox-pane-body="document"]');
    if (body === null) throw new Error("the pane drew no document body");
    expect(body.hasAttribute("data-inbox-pane-fallback")).toBe(true);
    expect(body.querySelector("[data-inbox-thread-quote]")?.textContent).toBe("three attempts");
    check(body);
    // Nothing read the document, and nothing opened it.
    expect(getArtifact).not.toHaveBeenCalled();
    expect(fake.connections).toHaveLength(0);
  } finally {
    realClock();
    view.unmount();
  }
}

test("an orphaned anchor draws the quote and the changed-text sentence", async () => {
  await drawFallback(threadNamingNoBlock(true), (body) => {
    expect(body).toHaveTextContent(CHANGED_TEXT);
  });
});

test("an anchor across top-level blocks draws the quote and no changed-text sentence", async () => {
  // Not orphaned: the selection still exists, though no one block holds it.
  await drawFallback(threadNamingNoBlock(false), (body) => {
    expect(body).not.toHaveTextContent(CHANGED_TEXT);
  });
});

/** CORE-1's summary read, which a reference to it reads. */
const core1: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Cut the release",
};

/** The comments read supplies the full root, separately from the reply row's subject. */
function rootComment(issueKey: string, body: string): CommentWithTrees {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "bob", kind: "user" },
    body,
    body_tree: displayTree(body),
    created_at: "2026-10-12T00:00:00Z",
    edited_at: null,
    id: "comment-1",
    issue_key: issueKey,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

/** A comment thread whose subject is `\ufeffCORE-1 ships Friday.`, as the replies read answers
 *  it under `Dispatch-Trees: 1`: a line at its root's first byte drops the byte order mark, and
 *  a line after a blank line keeps it as text and says so. */
function subjectThread(piece: boolean): MyReplyThreadRow {
  return {
    issue: { key: "CORE-7", title: "Release notes" },
    kind: "comment",
    priority_from: null,
    read_through: "2026-10-12T00:30:00Z",
    ref: "/issues/CORE-7/comments/comment-1",
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: "comment-2",
      kind: "reply",
    },
    resolved_priority: null,
    subject: "\ufeffCORE-1 ships Friday.",
    ...(piece
      ? { subject_piece: true, subject_tree: displayTree("\n\ufeffCORE-1 ships Friday.") }
      : { subject_tree: displayTree("CORE-1 ships Friday.") }),
    thread_id: "comment-1",
    unread: true,
    unread_count: 1,
    version: 1,
  };
}

for (const piece of [true, false]) {
  test(`the thread title reads a ${piece ? "piece" : "whole"} subject's references by the extent its row names`, async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(core1);
    const { view } = renderThread(<ThreadTitle className="" thread={subjectThread(piece)} />);
    try {
      if (piece) {
        await waitFor(() => expect(view.container.textContent).toContain("ships Friday."));
        expect(getIssueSummary.mock.calls.map(([key]) => key)).not.toContain("CORE-1");
        expect(view.container.querySelector("[data-dispatch-ref]")).toBeNull();
      } else {
        expect(
          await view.findByRole("link", { name: "CORE-1, In progress, Cut the release" })
        ).toHaveAttribute("href", "/issues/CORE-1");
        expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
      }
    } finally {
      view.unmount();
      getIssueSummary.mockRestore();
    }
  });

  test(`the reading pane reads the full root and its references with a ${piece ? "piece" : "whole"} row subject`, async () => {
    getComment.mockResolvedValue({
      comment: rootComment("CORE-7", "CORE-1 ships Friday.\n\nRelease checklist."),
      replies: [],
    });
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(core1);
    const { view } = renderThread(<ThreadPane thread={subjectThread(piece)} />);
    try {
      const pane = screen.getByTestId("inbox-pane");
      const root = await waitFor(() => {
        const turn = pane.querySelector<HTMLElement>('[data-inbox-thread-turn="comment-1"]');
        if (turn === null) throw new Error("the pane did not draw the root comment");
        return turn;
      });
      expect(await within(root).findByText("Release checklist.")).toBeInTheDocument();
      expect(root).toHaveTextContent("ships Friday.");
      expect(
        await within(root).findByRole("link", { name: "CORE-1, In progress, Cut the release" })
      ).toHaveAttribute("href", "/issues/CORE-1");
      expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
      const subject = await within(pane).findByRole("heading", {
        level: 2,
        name: /ships Friday\./,
      });
      expect(subject).toHaveAttribute("data-inbox-thread-subject");
      if (piece) {
        expect(within(subject).queryByRole("link")).toBeNull();
      } else {
        expect(
          await within(subject).findByRole("link", { name: "CORE-1, In progress, Cut the release" })
        ).toHaveAttribute("href", "/issues/CORE-1");
      }
    } finally {
      view.unmount();
      getIssueSummary.mockRestore();
    }
  });
}

test("an issue comment keeps its root and quote under an issue-first card head", async () => {
  mocks.getIssue.mockResolvedValue({
    ...cardIssue("CORE-1"),
    closed_at: "2026-10-12T00:00:00Z",
    status: "done",
  });
  const thread: MyReplyThreadRow = {
    ...threadNamingNoBlock(true),
    issue: { key: "CORE-1", title: "Retry budget" },
    priority: 0,
  };
  getComment.mockResolvedValue({
    comment: { ...rootComment("CORE-1", "The retry budget"), anchor: thread.anchor ?? null },
    replies: [],
  });
  const { view } = renderThread(<ThreadPane thread={thread} />);
  try {
    const pane = screen.getByTestId("inbox-pane");
    const head = pane.querySelector<HTMLElement>("[data-ask-card-head]");
    if (head === null) throw new Error("the thread has no card head");
    expect(head.closest("article")).not.toBeNull();
    const owner = within(head).getByRole("link", { name: "CORE-1 Retry budget" });
    const priority = within(head).getByRole("button", { name: /Priority of CORE-1/ });
    const kind = within(head).getByText("Comment");
    expect(owner.compareDocumentPosition(priority) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    expect(priority.compareDocumentPosition(kind) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    expect(priority).not.toHaveAttribute("aria-disabled", "true");
    expect(
      within(pane).getByRole("heading", { level: 2, name: "The retry budget" })
    ).toHaveAttribute("data-inbox-thread-subject");
    const root = await within(screen.getByTestId("inbox-thread-comment")).findByText(
      "The retry budget"
    );
    const quote = pane.querySelector("[data-inbox-thread-quote]");
    if (quote === null) throw new Error("the thread has no anchor quote");
    expect(quote).toHaveTextContent("three attempts");
    expect(head.compareDocumentPosition(quote) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    expect(quote.compareDocumentPosition(root) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    await userEvent.setup().click(within(head).getByRole("button", { name: "More" }));
    expect(within(head).getByRole("menuitem", { name: "Open page" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/comments/comment-1"
    );
  } finally {
    view.unmount();
  }
});

test("an issue message uses its own page and message kind in the card head", async () => {
  const messages = spyOn(api, "listIssueMessages").mockResolvedValue([]);
  const thread: MyReplyThreadRow = {
    ...threadNamingNoBlock(false),
    anchor: undefined,
    kind: "message",
    ref: "/issues/CORE-1/messages/message-1",
  };
  const { view } = renderThread(<ThreadPane thread={thread} />);
  try {
    const pane = screen.getByTestId("inbox-pane");
    const head = pane.querySelector<HTMLElement>("[data-ask-card-head]");
    if (head === null) throw new Error("the thread has no card head");
    expect(within(head).getByText("Message")).toBeInTheDocument();
    expect(
      within(pane).getByRole("heading", { level: 2, name: "The retry budget" })
    ).toHaveAttribute("data-inbox-thread-subject");
    await userEvent.setup().click(within(head).getByRole("button", { name: "More" }));
    expect(within(head).getByRole("menuitem", { name: "Open page" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/messages/message-1"
    );
  } finally {
    view.unmount();
    messages.mockRestore();
  }
});

test.each([
  [
    "comment",
    "comment-1",
    "/issues/CORE-1/comments/comment-1",
    "dispatch://CORE-1/comment/comment-1",
  ],
  [
    "message",
    "message-1",
    "/issues/CORE-1/messages/message-1",
    "dispatch://CORE-1/message/message-1",
  ],
] as const)(
  "the opened %s copies its root from More in the pane and drawer",
  async (kind, id, ref, reference) => {
    const messages = spyOn(api, "listIssueMessages").mockResolvedValue([]);
    const thread: MyReplyThreadRow = {
      ...threadNamingNoBlock(false),
      anchor: undefined,
      issue_status: "in_progress",
      kind,
      ref,
      thread_id: id,
    };
    try {
      for (const item of [<ThreadPane thread={thread} />, <ThreadRowCard thread={thread} />]) {
        const user = userEvent.setup();
        mocks.getIssue.mockClear();
        const { view } = renderThread(item);
        const write = spyOn(navigator.clipboard, "writeText").mockResolvedValue(undefined);
        try {
          // Both bodies already read their issue. Opening More and copying adds no read.
          await waitFor(() => expect(mocks.getIssue).toHaveBeenCalledTimes(1));
          const opened = within(view.container);
          await user.click(opened.getByRole("button", { name: "More" }));
          await user.click(opened.getByRole("menuitem", { name: `Copy reference ${reference}` }));
          await waitFor(() => expect(write.mock.calls).toEqual([[reference]]));
          expect(mocks.getIssue).toHaveBeenCalledTimes(1);
        } finally {
          write.mockRestore();
          view.unmount();
        }
      }
    } finally {
      messages.mockRestore();
    }
  }
);

test("the thread head dismisses the exact row and version the reader saw", async () => {
  const thread = threadNamingNoBlock(false);
  const dismiss = jest.fn();
  const { view } = renderThread(
    <RowDismissContext.Provider value={{ dismiss, pending: new Set(), show: "inbox" }}>
      <ThreadPane thread={thread} />
    </RowDismissContext.Provider>
  );
  try {
    const button = await screen.findByRole("button", { name: /Dismiss: The retry budget/ });
    expect(button.closest("[data-ask-card-head]")).not.toBeNull();
    await userEvent.setup().click(button);
    expect(dismiss).toHaveBeenCalledWith({ id: "reply:comment-1", seen: { version: 1 } });
  } finally {
    view.unmount();
  }
});

test("an agent thread keeps its session name and live page in the card head", async () => {
  const messages = spyOn(api, "listAgentMessages").mockResolvedValue([]);
  const { view } = renderThread(<ThreadPane thread={plannerAgentRow()} />);
  try {
    const pane = screen.getByTestId("inbox-pane");
    const head = pane.querySelector<HTMLElement>("[data-ask-card-head]");
    if (head === null) throw new Error("the agent thread has no card head");
    expect(within(head).getByRole("link", { name: "Planner" })).toHaveAttribute(
      "href",
      "/agents/planner/live"
    );
    expect(within(head).getByText("Agent message")).toBeInTheDocument();
    expect(within(head).queryByRole("button", { name: /Priority of/ })).toBeNull();
    await userEvent.setup().click(within(head).getByRole("button", { name: "More" }));
    expect(within(head).getByRole("menuitem", { name: "Open page" })).toHaveAttribute(
      "href",
      "/agents/planner/live"
    );
    expect(within(head).queryByRole("menuitem", { name: /^Copy reference/ })).toBeNull();
  } finally {
    view.unmount();
    messages.mockRestore();
  }
});

test("a project-document comment names its document without inventing an issue", () => {
  const guide = spyOn(api, "getProjectArtifact").mockResolvedValue({
    ...artifact("artifact-guide", "guide"),
    issue_key: null,
    name: "Release guide",
  });
  const thread: MyReplyThreadRow = {
    ...threadNamingNoBlock(false),
    anchor: undefined,
    document: { name: "Release guide", project: "CORE", slug: "guide" },
    issue: undefined,
    ref: "/projects/CORE/documents/guide?comment=comment-1",
  };
  const { view } = renderThread(<ThreadPane thread={thread} />);
  try {
    const head = screen
      .getByTestId("inbox-pane")
      .querySelector<HTMLElement>("[data-ask-card-head]");
    if (head === null) throw new Error("the comment has no card head");
    expect(
      within(head).getByRole("link", { name: /CORE Release guide · Project document/ })
    ).toHaveAttribute("href", "/projects/CORE/documents/guide");
    expect(within(head).queryByRole("button", { name: /Priority of/ })).toBeNull();
  } finally {
    view.unmount();
    guide.mockRestore();
  }
});

test("the phone reading view leaves the owner in its strip but keeps the thread controls", () => {
  const { view } = renderThread(
    <ReadingViewSlotsContext.Provider value={true}>
      <ThreadPane thread={threadNamingNoBlock(false)} />
    </ReadingViewSlotsContext.Provider>
  );
  try {
    const head = screen
      .getByTestId("inbox-pane")
      .querySelector<HTMLElement>("[data-ask-card-head]");
    if (head === null) throw new Error("the comment has no card head");
    expect(within(head).queryByRole("link", { name: /CORE-1/ })).toBeNull();
    expect(within(head).getByRole("button", { name: /Priority of CORE-1/ })).toBeInTheDocument();
    expect(within(head).getByRole("button", { name: "More" })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a failed ask-thread read keeps its subject and head actions", async () => {
  const read = spyOn(api, "getAsk").mockRejectedValue(new Error("unavailable"));
  const thread: MyReplyThreadRow = {
    ...threadNamingNoBlock(false),
    anchor: undefined,
    kind: "ask",
    ref: "/issues/CORE-1/asks/ask-1",
    thread_id: "ask-1",
  };
  const dismiss = jest.fn();
  const { view } = renderThread(
    <RowDismissContext.Provider value={{ dismiss, pending: new Set(), show: "inbox" }}>
      <ThreadPane thread={thread} />
    </RowDismissContext.Provider>
  );
  try {
    const failure = await screen.findByText("Could not load this thread.");
    const card = failure.closest("article");
    if (card === null) throw new Error("the failed thread has no card");
    expect(card.querySelector("[data-inbox-thread-subject]")).toHaveTextContent("The retry budget");
    expect(within(card).getByRole("button", { name: /Dismiss:/ })).toBeInTheDocument();
    await userEvent.setup().click(within(card).getByRole("button", { name: "More" }));
    expect(within(card).getByRole("menuitem", { name: "Open page" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/asks/ask-1"
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});
