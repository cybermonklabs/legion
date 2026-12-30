import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import type {
  CommentRead,
  HandoffSummary,
  IssueDetails,
  IssueReferenceSummary,
  MyReplyThreadRow,
} from "../../api/types";
import { PaintMark } from "../../components/list/paint-mark";
import { DocumentRuntime } from "../doc/runtime";
import { HandoffPane } from "../issue-threads/HandoffPane";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskAssignWritesProvider } from "./AssignToMe";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import {
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
  mockCommentThreadReads,
} from "./inbox-fixture";
import { ThreadPane } from "./ThreadPane";
import { ThreadTitle } from "./ThreadTitle";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

let getArtifact: Mock<typeof api.getArtifact>;
let getIssue: Mock<typeof api.getIssue>;
let getComment: Mock<typeof api.getComment>;

beforeEach(() => {
  getArtifact = spyOn(api, "getArtifact").mockRejectedValue(new Error("no document is read"));
  getIssue = spyOn(api, "getIssue").mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
  getComment = mockCommentThreadReads([]);
});

afterEach(() => {
  getArtifact.mockRestore();
  getIssue.mockRestore();
  getComment.mockRestore();
});

const CHANGED_TEXT = "Text changed. The selected range no longer exists in this document.";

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

async function drawFallback(
  thread: MyReplyThreadRow,
  check: (body: HTMLElement) => void
): Promise<void> {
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
  await drawFallback(threadNamingNoBlock(false), (body) => {
    expect(body).not.toHaveTextContent(CHANGED_TEXT);
  });
});

for (const { offers, person, waits } of [
  { offers: ["Snooze", "Assign to me"], person: "", waits: "nobody" },
  { offers: ["Snooze"], person: "alice", waits: "the reader" },
  { offers: ["Snooze"], person: "bob", waits: "somebody else" },
]) {
  test(`an open question the reader replied to, which waits on ${waits}, offers ${offers.join(" and ")}`, async () => {
    const ask = issueAsk({ waiting_on_person: person });
    const getAsk = mockAskReads([ask]);
    const { view } = renderThread(
      <SnoozeWrites>
        <AskAssignWritesProvider>
          <ThreadPane
            thread={{
              ...threadNamingNoBlock(false),
              anchor: undefined,
              kind: "ask",
              ref: `/issues/CORE-1/asks/${ask.id}`,
              thread_id: ask.id,
            }}
          />
        </AskAssignWritesProvider>
      </SnoozeWrites>
    );
    try {
      const card = await screen.findByTestId(`ask-${ask.id}`);
      expect(await within(card).findByRole("button", { name: /^Snooze CORE-1/ })).toBeVisible();
      expect(within(card).queryAllByRole("button", { name: "Assign CORE-1 to me" })).toHaveLength(
        offers.includes("Assign to me") ? 1 : 0
      );
    } finally {
      view.unmount();
      getAsk.mockRestore();
    }
  });
}

const core1: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Cut the release",
};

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

const subjectReaders: readonly {
  readonly draw: (thread: MyReplyThreadRow) => ReactNode;
  readonly line: (container: HTMLElement) => HTMLElement | null;
  readonly name: string;
}[] = [
  {
    draw: (thread) => <ThreadTitle className="" thread={thread} />,
    line: (container) => container,
    name: "thread title",
  },
];

for (const reader of subjectReaders) {
  for (const piece of [true, false]) {
    test(`the ${reader.name} reads a ${piece ? "piece" : "whole"} subject's references by the extent its row names`, async () => {
      const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(core1);
      const { view } = renderThread(reader.draw(subjectThread(piece)));
      try {
        if (piece) {
          await waitFor(() =>
            expect(reader.line(view.container)?.textContent).toContain("ships Friday.")
          );
          expect(getIssueSummary.mock.calls.map(([key]) => key)).not.toContain("CORE-1");
          expect(reader.line(view.container)?.querySelector("[data-dispatch-ref]")).toBeNull();
        } else {
          await waitFor(() => {
            const line = reader.line(view.container);
            if (line === null) throw new Error(`the ${reader.name} drew no subject line`);
            expect(
              within(line).getByRole("link", { name: "CORE-1, In progress, Cut the release" })
            ).toHaveAttribute("href", "/issues/CORE-1");
          });
          expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
        }
      } finally {
        view.unmount();
        getIssueSummary.mockRestore();
      }
    });
  }
}

for (const piece of [true, false]) {
  test(`the reading pane draws no subject line over the thread and reads none of a ${piece ? "piece" : "whole"} subject's references`, async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(core1);
    const { view } = renderThread(<ThreadPane thread={subjectThread(piece)} />);
    try {
      const pane = await screen.findByTestId("inbox-pane");
      await waitFor(() => expect(pane.querySelector("[data-inbox-thread-card]")).not.toBeNull());
      expect(pane).not.toHaveTextContent("ships Friday.");
      expect(getIssueSummary.mock.calls.map(([key]) => key)).not.toContain("CORE-1");
    } finally {
      view.unmount();
      getIssueSummary.mockRestore();
    }
  });
}

for (const { closed, name, read, status } of [
  { closed: false, name: "an open issue", read: "open", status: "in_progress" },
  {
    closed: true,
    name: "an issue its row names done, before the issue reads",
    read: "pending",
    status: "done",
  },
  {
    closed: true,
    name: "an issue its own read holds closed",
    read: "closed",
    status: undefined,
  },
] as const) {
  test(`the thread head's priority of ${name} ${closed ? "is a value to read" : "takes a pick"}`, async () => {
    if (read === "pending") getIssue.mockReturnValue(new Promise<IssueDetails>(() => {}));
    else {
      getIssue.mockResolvedValue({
        closed_at: read === "closed" ? "2026-10-12T02:00:00Z" : null,
        key: "CORE-7",
        priority: 2,
        priority_from: null,
        resolved_priority: null,
        status: read === "closed" ? "done" : "in_progress",
      } as unknown as IssueDetails);
    }
    const thread: MyReplyThreadRow =
      status === undefined
        ? subjectThread(false)
        : { ...subjectThread(false), issue_status: status };
    const { view } = renderThread(<ThreadPane thread={thread} />);
    try {
      const pane = await screen.findByTestId("inbox-pane");
      const priority = await within(pane).findByRole("button", { name: /^Priority of CORE-7/u });
      if (closed) {
        await waitFor(() => expect(priority).toHaveAttribute("aria-disabled", "true"));
      } else {
        expect(priority).not.toHaveAttribute("aria-disabled", "true");
      }
    } finally {
      view.unmount();
    }
  });
}

const ROOT_WORDS = "The mirror caught up after the restart.";

function rootRead(deleted: boolean): CommentRead {
  return {
    comment: {
      author: { id: "bob", kind: "user" },
      body: deleted ? "" : ROOT_WORDS,
      created_at: "2026-10-12T00:00:00Z",
      deleted_at: deleted ? "2026-10-12T00:10:00Z" : null,
      deleted_by: deleted ? { id: "bob", kind: "user" } : null,
      edited_at: null,
      id: "comment-1",
      issue_key: "CORE-7",
      suggestion: null,
    },
    replies: [
      {
        author: { id: "bob", kind: "user" },
        body: "Agreed.",
        created_at: "2026-10-12T01:00:00Z",
        edited_at: null,
        id: "comment-2",
        issue_key: "CORE-7",
        suggestion: null,
      },
    ],
  } as unknown as CommentRead;
}

const handoff: HandoffSummary = {
  author: { id: "e2e-implementer", kind: "session", origin: { session_title: "Implementer" } },
  created_at: "2026-10-12T01:00:00Z",
  id: "handoff-1",
  issue_key: "CORE-7",
  phase: "implement",
  version: 2,
};

const PAGE_PAINT = "issue-panel-content";

function named(container: HTMLElement, name: string): (string | null)[] {
  return [...container.querySelectorAll(`[elementtiming="${name}"]`)].map(
    (element) => element.textContent
  );
}

for (const { draw, item, words } of [
  {
    draw: (withinIssue) => <ThreadPane thread={subjectThread(false)} withinIssue={withinIssue} />,
    item: "comment",
    words: ROOT_WORDS,
  },
  {
    draw: (withinIssue) => <ThreadPane thread={subjectThread(false)} withinIssue={withinIssue} />,
    item: "deleted comment",
    words: "Deleted by bob",
  },
  {
    draw: (withinIssue) => (
      <SnoozeWrites>
        <AskAssignWritesProvider>
          <ThreadPane
            thread={{ ...subjectThread(false), kind: "ask", thread_id: "ask-a" }}
            withinIssue={withinIssue}
          />
        </AskAssignWritesProvider>
      </SnoozeWrites>
    ),
    item: "question",
    words: "Which approach?",
  },
  {
    draw: () => <HandoffPane handoff={handoff} />,
    item: "handoff",
    words: "Implement handoff, version 2",
  },
] satisfies readonly {
  readonly draw: (withinIssue: string | undefined) => ReactNode;
  readonly item: string;
  readonly words: string;
}[]) {
  test(`an opened ${item}'s first words take the page's name for its first paint, and the Inbox keeps its own`, async () => {
    getComment.mockResolvedValue(rootRead(item === "deleted comment"));
    const getAsk = mockAskReads([issueAsk({ issue_key: "CORE-7" })]);
    const getHandoff = spyOn(api, "getHandoff").mockRejectedValue(new Error("no handoff is read"));
    const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
    const page = renderThread(<PaintMark value={PAGE_PAINT}>{draw("CORE-7")}</PaintMark>);
    try {
      await waitFor(() => expect(named(page.view.container, PAGE_PAINT).at(0)).toStartWith(words));
      for (const text of named(page.view.container, PAGE_PAINT)) expect(text).toStartWith(words);
      expect(named(page.view.container, "inbox-content")).toEqual([]);
    } finally {
      page.view.unmount();
    }
    const inbox = renderThread(draw(undefined));
    try {
      await screen.findAllByText(words, { exact: false });
      expect(named(inbox.view.container, PAGE_PAINT)).toEqual([]);
      expect(named(inbox.view.container, "inbox-content").length > 0).toBe(item !== "handoff");
    } finally {
      inbox.view.unmount();
      getAsk.mockRestore();
      getHandoff.mockRestore();
      getMyState.mockRestore();
    }
  });
}
