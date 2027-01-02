import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type {
  Artifact,
  Ask,
  CommentRead,
  HandoffSummary,
  IssueDetails,
  IssueReferenceSummary,
  MessageRead,
  MyReplyAgentRow,
  MyReplyRow,
  MyReplyThreadRow,
} from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { disarm } from "../../__tests__/armed-press";
import { agentRow as agentCommentRow } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressWithoutConnection } from "../../__tests__/held-press";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { issueCheckInQuery, threadRemindersQuery } from "../../api/check-ins";
import { ApiError, api } from "../../api/client";
import { agentCommentsQuery, askThreadQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { AgentCommentRow } from "../../api/read-shapes";
import { PaintMark } from "../../components/list/paint-mark";
import { DocumentRuntime } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { HandoffPane } from "../issue-threads/HandoffPane";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { agentRow } from "../threads/replies-fixture";
import { AskAssignWritesProvider } from "./AssignToMe";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { RowDismissContext } from "./DismissControl";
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
let getIssueSummary: Mock<typeof api.getIssueSummary>;

beforeEach(() => {
  getArtifact = spyOn(api, "getArtifact").mockRejectedValue(new Error("no document is read"));
  getIssue = spyOn(api, "getIssue").mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
  getComment = mockCommentThreadReads([]);
  getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(core1);
});

afterEach(() => {
  getArtifact.mockRestore();
  getIssue.mockRestore();
  getComment.mockRestore();
  getIssueSummary.mockRestore();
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
  const client = new DispatchQueryClient({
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
  return { client, fake, view };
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
  {
    draw: (thread) => <ThreadPane thread={thread} />,
    line: (container) => container.querySelector('[data-inbox-thread-turn="comment-1"]'),
    name: "reading pane, before the thread is read,",
  },
];

for (const reader of subjectReaders) {
  for (const piece of [true, false]) {
    test(`the ${reader.name} reads a ${piece ? "piece" : "whole"} subject's references by the extent its row names`, async () => {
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
      }
    });
  }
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

const SUBJECT = "Which server should be restarted?";
const REPLY = "Restart the spare first.";
const FAILED = {
  agent: "Could not load this conversation.",
  ask: "Could not load this thread.",
  comment: "Could not load this thread.",
} as const;
type ThreadKind = keyof typeof FAILED;

interface HeldRead {
  readonly answer: (body: string) => Promise<void>;
  readonly calls: () => number;
  readonly refuse: (error?: Error) => Promise<void>;
  readonly restore: () => void;
}

const posted = (id: string, body: string, at: string, by = "bob") => ({
  author: { id: by, kind: "user" },
  body,
  body_tree: displayTree(body),
  created_at: at,
  deleted_at: null,
  deleted_by: null,
  edited_at: null,
  id,
  issue_key: "CORE-7",
  suggestion: null,
  target: null,
});

type Posted = ReturnType<typeof posted>;

function directRow(root: Posted, replies: readonly Posted[]): AgentCommentRow {
  const message = { ...root, issue_key: null, target: "session:s1" };
  return agentCommentRow({ message, replies } as unknown as MessageRead);
}

function threadRead(kind: ThreadKind, body: string): unknown {
  const root = posted("root-1", body, "2026-10-12T00:00:00Z", "alice");
  const replies = [posted("reply-1", REPLY, "2026-10-12T01:00:00Z")];
  if (kind === "comment") return { comment: root, replies };
  if (kind === "agent") return [directRow(root, replies)];
  return {
    answers: [],
    ask: issueAsk({
      answer: {
        act: undefined,
        at: "2026-10-12T00:30:00Z",
        selected: [],
        text: "The spare.",
        user: "alice",
      } as unknown as Ask["answer"],
      id: "root-1",
      issue_key: "CORE-7",
      question: body,
      state: "answered",
    }),
    edits: [],
    replies,
  };
}

type Gate = ReturnType<typeof Promise.withResolvers<unknown>>;

function holdRead(kind: ThreadKind): HeldRead {
  const out: Gate[] = [];
  const read = (() => {
    const gate = Promise.withResolvers<unknown>();
    out.push(gate);
    return gate.promise;
  }) as never;
  const mock =
    kind === "comment"
      ? getComment.mockImplementation(read)
      : kind === "agent"
        ? spyOn(api, "listAgentComments").mockImplementation(read)
        : spyOn(api, "getAsk").mockImplementation(read);
  const newest = (): Gate => {
    const gate = out.at(-1);
    if (gate === undefined) throw new Error(`no ${kind} read is out`);
    return gate;
  };
  return {
    answer: (body) => act(async () => newest().resolve(threadRead(kind, body))),
    calls: () => out.length,
    refuse: (error = new Error("the read is refused")) => act(async () => newest().reject(error)),
    restore: () => mock.mockRestore(),
  };
}

function subjectRow(kind: ThreadKind, overrides: Partial<MyReplyRow> = {}): MyReplyRow {
  if (kind === "agent") {
    return agentRow("root-1", {
      subject: SUBJECT,
      subject_tree: displayTree(SUBJECT),
      ...(overrides as Partial<MyReplyAgentRow>),
    });
  }
  return {
    ...subjectThread(false),
    kind,
    ref: `/issues/CORE-7/${kind}s/root-1`,
    root_author: { id: "alice", kind: "user" },
    subject: SUBJECT,
    subject_tree: displayTree(SUBJECT),
    thread_id: "root-1",
    ...overrides,
  };
}

function subjectTree(row: MyReplyRow): ReactNode {
  return (
    <PaintMark value={PAGE_PAINT}>
      <SnoozeWrites>
        <AskAssignWritesProvider>
          <RowDismissContext value={{ dismiss: () => {}, pending: new Set(), show: "inbox" }}>
            <ThreadPane thread={row} />
          </RowDismissContext>
        </AskAssignWritesProvider>
      </SnoozeWrites>
    </PaintMark>
  );
}

function drawSubject(row: MyReplyRow) {
  return renderThread(subjectTree(row));
}

function shownWords(pane: HTMLElement): string {
  const shown = pane.cloneNode(true) as HTMLElement;
  for (const hidden of shown.querySelectorAll(".sr-only")) hidden.remove();
  return shown.textContent ?? "";
}

function markedWords(pane: HTMLElement): Element[] {
  const marked = `[elementtiming="${PAGE_PAINT}"]`;
  return [...pane.querySelectorAll(`[data-inbox-thread-turn] ${marked}`)].filter(
    (element) => element.querySelector(marked) === null
  );
}

function timesShown(pane: HTMLElement, words: string): number {
  return shownWords(pane).split(words).length - 1;
}

function headings(pane: HTMLElement): string[] {
  return within(pane)
    .queryAllByRole("heading", { level: 2 })
    .map((heading) => heading.textContent ?? "");
}

const LONGER = `${SUBJECT}\n\n1. The primary.\n2. The spare.`;

for (const kind of ["comment", "agent"] as const) {
  for (const { body, name } of [
    { body: SUBJECT, name: "one line" },
    { body: LONGER, name: "a line and a list" },
  ]) {
    test(`an opened ${kind} of ${name} shows its row's subject once, as its one level-two heading, while its read is out, over the error and Retry once it fails, and in the first turn once it lands`, async () => {
      const read = holdRead(kind);
      const { view } = drawSubject(subjectRow(kind));
      try {
        const pane = await screen.findByTestId("inbox-pane");
        const first = await within(pane).findByText(SUBJECT);
        const shownOnce = (state: string) =>
          expect({
            headings: headings(pane),
            markedOnce: markedWords(pane).length === 1 && markedWords(pane)[0] === first,
            shown: timesShown(pane, SUBJECT),
            state,
          }).toEqual({ headings: [SUBJECT], markedOnce: true, shown: 1, state });
        shownOnce("pending");
        expect(within(pane).getByRole("status", { name: /^Opening the/ })).toBeVisible();
        expect(within(pane).queryByRole("alert")).toBeNull();

        await read.refuse();
        const failure = await within(pane).findByRole("alert");
        expect(failure).toHaveTextContent(FAILED[kind]);
        shownOnce("failed");
        expect(
          first.compareDocumentPosition(failure) & Node.DOCUMENT_POSITION_FOLLOWING,
          "the error stands under the subject"
        ).not.toBe(0);

        const retry = within(failure).getByRole("button", { name: "Retry" });
        await userEvent.setup().click(retry);
        expect(read.calls()).toBe(2);
        expect(failure.isConnected, "the error stays until the second read answers").toBe(true);
        expect(retry).toHaveAttribute("aria-disabled", "true");
        shownOnce("read again");

        await read.answer(body);
        expect(await within(pane).findByText(REPLY)).toBeVisible();
        expect(within(pane).queryByRole("alert")).toBeNull();
        expect(within(pane).queryByRole("status", { name: /^Opening the/ })).toBeNull();
        shownOnce("drawn");
        if (body === LONGER) expect(within(pane).getByText("The spare.")).toBeVisible();
      } finally {
        view.unmount();
        read.restore();
      }
    });
  }

  const failedLater = `Could not refresh this ${kind === "agent" ? "conversation" : "thread"}. Showing what was last loaded.Retry`;
  test(`an opened ${kind} on screen stays when a later read of it fails, with the line and Retry that say so`, async () => {
    const read = holdRead(kind);
    const { client, view } = drawSubject(subjectRow(kind));
    try {
      const pane = await screen.findByTestId("inbox-pane");
      await read.answer(LONGER);
      expect(await within(pane).findByText(REPLY)).toBeVisible();
      const before = shownWords(pane);
      const again = act(async () => {
        void client.refetchQueries({ predicate: ({ state }) => state.data !== undefined });
      });
      await again;
      await waitFor(() => expect(read.calls()).toBe(2));
      await read.refuse();
      expect(shownWords(pane).replace(failedLater, "")).toBe(before);
      const alerts = within(pane).queryAllByRole("alert");
      expect(alerts.map((alert) => alert.textContent)).toEqual([failedLater]);
      expect(headings(pane)).toEqual([SUBJECT]);
    } finally {
      view.unmount();
      read.restore();
    }
  });
}

for (const kind of ["comment", "agent"] as const) {
  test(`an opened ${kind} whose first read failed, retried without a connection, hands the focus on once the read lands`, async () => {
    const read = holdRead(kind);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const { view } = renderThread(<main>{subjectTree(subjectRow(kind))}</main>);
    try {
      const pane = await screen.findByTestId("inbox-pane");
      await read.refuse();
      const failure = await within(pane).findByRole("alert");
      const retry = within(failure).getByRole("button", { name: "Retry" });
      await pressWithoutConnection(userEvent.setup(), retry, "Retry");
      await waitFor(() => expect(read.calls()).toBe(2));
      await read.answer(SUBJECT);
      expect(await within(pane).findByText(REPLY)).toBeVisible();
      await afterFrameAndTasks();
      expect(document.activeElement).not.toBe(document.body);
      expect(pane.contains(document.activeElement)).toBe(true);
    } finally {
      disarm();
      view.unmount();
      stopFocusFixup();
      read.restore();
    }
  });
}

test("an opened comment found gone by a later read offers no Retry, and once the server fails, Retry pressed without a connection hands the focus on when the read lands", async () => {
  const read = holdRead("comment");
  const stopFocusFixup = emulateChromiumFocusFixup();
  const { client, view } = renderThread(<main>{subjectTree(subjectRow("comment"))}</main>);
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await read.answer(SUBJECT);
    expect(await within(pane).findByText(REPLY)).toBeVisible();
    await act(async () => {
      void client.refetchQueries({ predicate: ({ state }) => state.data !== undefined });
    });
    await waitFor(() => expect(read.calls()).toBe(2));
    await read.refuse(new ApiError(404, { code: "NOT_FOUND", error: "No comment comment-1." }));
    const gone = await within(pane).findByRole("alert");
    expect(gone).toHaveTextContent(FAILED.comment);
    expect(within(gone).queryByRole("button")).toBeNull();
    await act(async () => {
      void client.refetchQueries({ predicate: ({ state }) => state.status === "error" });
    });
    await waitFor(() => expect(read.calls()).toBe(3));
    await read.refuse();
    const retry = await within(pane).findByRole("button", { name: "Retry" });
    expect(within(pane).getByRole("alert")).toHaveTextContent(FAILED.comment);
    await pressWithoutConnection(userEvent.setup(), retry, "Retry");
    await waitFor(() => expect(read.calls()).toBe(4));
    await read.answer(SUBJECT);
    expect(await within(pane).findByText(REPLY)).toBeVisible();
    await afterFrameAndTasks();
    expect(document.activeElement).not.toBe(document.body);
    expect(pane.contains(document.activeElement)).toBe(true);
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
    read.restore();
  }
});

test("an opened comment whose first post is deleted says so while its read is out and when it fails, and never shows the row's words", async () => {
  const read = holdRead("comment");
  const { view } = drawSubject(
    subjectRow("comment", {
      deleted_at: "2026-10-12T00:10:00Z",
      deleted_by: { id: "bob", kind: "user" },
    })
  );
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const says = (state: string) => {
      expect(pane.querySelector("[data-post-deleted]"), state).toHaveTextContent(
        /^Deleted by bob · /
      );
      expect(pane, state).not.toHaveTextContent(SUBJECT);
      expect(headings(pane), state).toHaveLength(1);
      expect(headings(pane)[0], state).toStartWith("Deleted by bob");
      expect(markedWords(pane), state).toHaveLength(1);
    };
    says("pending");
    await read.refuse();
    await within(pane).findByRole("alert");
    says("failed");
  } finally {
    view.unmount();
    read.restore();
  }
});

test("before its read lands an opened comment names its writer and that it was edited, and gives no time", async () => {
  const read = holdRead("comment");
  const { view } = drawSubject(subjectRow("comment", { edited_at: "2026-10-12T00:05:00Z" }));
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const byline = () =>
      pane.querySelector('[data-inbox-thread-turn="root-1"] [data-reply-byline]');
    expect(byline()?.textContent).toBe("alice on CORE-7 · edited");
    expect(byline()?.querySelector("time")).toBeNull();
    await read.answer(SUBJECT);
    await waitFor(() => expect(byline()?.querySelector("time")).not.toBeNull());
  } finally {
    view.unmount();
    read.restore();
  }
});

for (const { author, localizes } of [
  { author: { id: "s1", kind: "session" }, localizes: true },
  { author: { id: "alice", kind: "user" }, localizes: false },
] as const) {
  test(`an opened comment of a ${author.kind} shows the UTC time in its words ${localizes ? "in the reader's zone" : "as it was written"}, while its read is out and once it lands`, async () => {
    const utc = "2026-03-08T06:30:00Z";
    const words = `The restart starts at ${utc}.`;
    const read = Promise.withResolvers<CommentRead>();
    getComment.mockReturnValue(read.promise);
    const { view } = drawSubject(
      subjectRow("comment", {
        root_author: author,
        subject: words,
        subject_tree: displayTree(words),
      })
    );
    try {
      const pane = await screen.findByTestId("inbox-pane");
      const shown = (state: string) => {
        const turn = pane.querySelector('[data-inbox-thread-turn="root-1"]');
        const times = turn?.querySelectorAll(`time[datetime="${utc}"]`);
        expect(times, state).toHaveLength(localizes ? 1 : 0);
        expect(turn?.textContent?.includes(utc), state).toBe(!localizes);
        expect(headings(pane)[0]?.includes(utc), state).toBe(!localizes);
      };
      await waitFor(() => shown("pending"));
      await act(async () =>
        read.resolve({
          comment: { ...posted("root-1", words, "2026-10-12T00:00:00Z"), author },
          replies: [posted("reply-1", REPLY, "2026-10-12T01:00:00Z")],
        } as unknown as CommentRead)
      );
      expect(await within(pane).findByText(REPLY)).toBeVisible();
      await waitFor(() => shown("drawn"));
    } finally {
      view.unmount();
    }
  });
}

test("an agent conversation whose read does not hold the opened message keeps the row's subject", async () => {
  const read = holdRead("agent");
  const { view } = drawSubject(subjectRow("agent", { thread_id: "root-2" }));
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await read.answer("Another message.");
    await waitFor(() =>
      expect(within(pane).queryByRole("status", { name: /^Opening the/ })).toBeNull()
    );
    expect(timesShown(pane, SUBJECT)).toBe(1);
    expect(headings(pane)).toEqual([SUBJECT]);
    expect(within(pane).queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
    read.restore();
  }
});

test("an agent message that the conversation already read does not hold shows that it is being read, the error and Retry once that read fails, and its turn once a read holds it", async () => {
  const read = holdRead("agent");
  const row = subjectRow("agent") as MyReplyAgentRow;
  const { client, view } = drawSubject(row);
  try {
    const pane = await screen.findByTestId("inbox-pane");
    act(() => {
      client.setQueryData(agentCommentsQuery(row.session.id).queryKey, [
        directRow(posted("root-0", "Another message.", "2026-10-11T00:00:00Z"), []),
      ]);
    });
    const shownOnce = () =>
      expect([headings(pane), timesShown(pane, SUBJECT)]).toEqual([[SUBJECT], 1]);
    expect(
      await within(pane).findByRole("status", { name: "Opening the conversation" })
    ).toBeVisible();
    expect(within(pane).queryByRole("alert")).toBeNull();
    shownOnce();

    await read.refuse();
    const failure = await within(pane).findByRole("alert");
    expect(failure).toHaveTextContent(FAILED.agent);
    expect(within(pane).queryByRole("status", { name: "Opening the conversation" })).toBeNull();
    shownOnce();

    const retry = within(failure).getByRole("button", { name: "Retry" });
    await userEvent.setup().click(retry);
    expect(read.calls()).toBe(2);
    expect(failure.isConnected, "the error stays until the second read answers").toBe(true);
    expect(retry).toHaveAttribute("aria-disabled", "true");
    shownOnce();

    await read.answer(SUBJECT);
    expect(await within(pane).findByText(REPLY)).toBeVisible();
    expect(within(pane).queryByRole("alert")).toBeNull();
    shownOnce();
  } finally {
    view.unmount();
    read.restore();
  }
});

test("a comment on a project document shows its subject over the error when the document's own read fails, and Retry brings the conversation", async () => {
  const getProjectArtifact = spyOn(api, "getProjectArtifact").mockRejectedValue(
    new Error("the document is not read")
  );
  const read = holdRead("comment");
  const { view } = drawSubject(
    subjectRow("comment", {
      document: { name: "Runbook", project: "CORE", slug: "runbook" },
      issue: undefined,
    })
  );
  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(await within(pane).findByText(SUBJECT)).toBeVisible();
    await read.answer(SUBJECT);
    const failure = await within(pane).findByRole("alert");
    expect(timesShown(pane, SUBJECT)).toBe(1);
    getProjectArtifact.mockResolvedValue({ id: "artifact-9" } as unknown as Artifact);
    await userEvent.setup().click(within(failure).getByRole("button", { name: "Retry" }));
    expect(await within(pane).findByText(REPLY)).toBeVisible();
    expect(within(pane).queryByRole("alert")).toBeNull();
    expect(timesShown(pane, SUBJECT)).toBe(1);
  } finally {
    view.unmount();
    read.restore();
    getProjectArtifact.mockRestore();
  }
});

test("an answered question's thread keeps its one level-two heading in every state, and shows the question over the error and Retry when its read fails", async () => {
  const read = holdRead("ask");
  const { view } = drawSubject(subjectRow("ask"));
  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(headings(pane)).toEqual([SUBJECT]);
    await read.refuse();
    const failure = await within(pane).findByRole("alert");
    expect(failure).toHaveTextContent(FAILED.ask);
    expect(timesShown(pane, SUBJECT)).toBe(1);
    expect(headings(pane)).toEqual([SUBJECT]);
    await userEvent.setup().click(within(failure).getByRole("button", { name: "Retry" }));
    expect(timesShown(pane, SUBJECT)).toBe(1);
    await read.answer(LONGER);
    expect(await within(pane).findByText(REPLY)).toBeVisible();
    expect(within(pane).queryByRole("alert")).toBeNull();
    expect(timesShown(pane, SUBJECT)).toBe(1);
    expect(headings(pane)).toEqual([SUBJECT]);
  } finally {
    view.unmount();
    read.restore();
  }
});

for (const { asks, block, reads, what } of [
  {
    asks: "a decision",
    block: {
      block_artifact: { id: "artifact-1", name: "spec.md", primary: true, slug: "spec" },
      block_id: "ship_it",
    },
    reads: "beside its document",
    what: "the replies",
  },
  { asks: "an ordinary question", block: {}, reads: "in its card", what: "this thread" },
]) {
  test(`the thread of ${asks} ${reads}, read again with no answer, keeps its replies under a line with Retry, and refused, gives their place to the error and keeps Dismiss`, async () => {
    const { ask, ...rest } = threadRead("ask", SUBJECT) as { ask: Ask };
    let fails: Error | undefined;
    const getAsk = spyOn(api, "getAsk").mockImplementation((async () => {
      if (fails !== undefined) throw fails;
      return { ...rest, ask: { ...ask, ...block } };
    }) as never);
    getArtifact.mockResolvedValue({
      id: "artifact-1",
      issue_key: "CORE-7",
      kind: "doc",
      name: "spec.md",
      primary: true,
      project: "CORE",
      slug: "spec",
      version_count: 0,
    } as unknown as ArtifactV2);
    const text = { markdown: "", token: "", unsettled: true, version: null };
    const documentReads = [
      spyOn(api, "getArtifactText").mockResolvedValue(text),
      spyOn(api, "getArtifactTextWithBlocks").mockRejectedValue(new Error("no blocks are read")),
      spyOn(api, "getArtifactBlocks").mockResolvedValue([]),
      spyOn(api, "listIssueAsks").mockResolvedValue([]),
    ];
    const { client, fake, view } = drawSubject(subjectRow("ask"));
    try {
      expect(await screen.findByText(REPLY)).toBeVisible();
      if ("block_id" in block) await waitFor(() => expect(fake.connections).toHaveLength(1));

      fails = noAnswer();
      await act(() => client.refetchQueries({ queryKey: askThreadQuery("root-1").queryKey }));
      const line = screen.getByRole("alert");
      expect(line).toHaveTextContent(`Could not refresh ${what}. Showing what was last loaded.`);
      expect(screen.getByText(REPLY)).toBeVisible();

      fails = refusal();
      await userEvent.setup().click(within(line).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(FAILED.ask));
      expect(screen.queryByText(REPLY)).toBeNull();
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
      expect(screen.getByRole("button", { name: `Dismiss: ${SUBJECT}` })).toBeVisible();

      fails = undefined;
      await act(() => client.refetchQueries({ queryKey: askThreadQuery("root-1").queryKey }));
      expect(await screen.findByText(REPLY)).toBeVisible();
      expect(screen.queryByRole("alert")).toBeNull();
    } finally {
      view.unmount();
      getAsk.mockRestore();
      for (const documentRead of documentReads) documentRead.mockRestore();
    }
  });
}

test("a decision's thread keeps its one level-two heading while its document is read and once its card draws the question", async () => {
  const answered = threadRead("ask", SUBJECT) as { ask: Ask };
  const gate = Promise.withResolvers<unknown>();
  const getAsk = spyOn(api, "getAsk").mockImplementation((() => gate.promise) as never);
  const documentReads = [
    spyOn(api, "getArtifactText").mockRejectedValue(new Error("no document is read")),
    spyOn(api, "getArtifactTextWithBlocks").mockRejectedValue(new Error("no document is read")),
  ];
  const { view } = drawSubject(subjectRow("ask"));
  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(headings(pane)).toEqual([SUBJECT]);
    await act(async () =>
      gate.resolve({
        ...answered,
        ask: {
          ...answered.ask,
          block_artifact: { id: "artifact-1", name: "spec.md", primary: true, slug: "spec" },
          block_id: "ship_it",
        },
      })
    );
    const card = await screen.findByTestId("inbox-pane");
    expect(card.querySelector("[data-inbox-document-loading]")).not.toBeNull();
    expect(headings(card), "the decision's document is being read").toEqual([SUBJECT]);

    expect(await within(card).findByRole("alert")).toHaveTextContent(
      "Could not open the document."
    );
    expect(headings(card), "the card draws the question").toEqual([SUBJECT]);
    expect(timesShown(card, SUBJECT)).toBe(1);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    for (const read of documentReads) read.mockRestore();
  }
});

const CHECKED_THREADS = [
  { issue: "CORE-1", thread: "comment-1" },
  { issue: "CORE-2", thread: "comment-9" },
] as const;

function CheckedThreads(): ReactNode {
  const [at, setAt] = useState<0 | 1>(0);
  const { issue, thread } = CHECKED_THREADS[at];
  const row = threadNamingNoBlock(false);
  return (
    <>
      <button onClick={() => setAt(1)} type="button">
        Next thread
      </button>
      <ThreadPane
        thread={{
          ...row,
          anchor: undefined,
          issue: { key: issue, title: issue },
          ref: `/issues/${issue}/comments/${thread}`,
          thread_id: thread,
        }}
      />
    </>
  );
}

test("a save of one thread's check-in neither holds nor renames the check-in of the next thread", async () => {
  const user = userEvent.setup();
  const putIssueCheckIn = spyOn(api, "putIssueCheckIn").mockReturnValue(new Promise(() => {}));
  const base = rootRead(false);
  getComment.mockImplementation(async (id) => {
    const at = CHECKED_THREADS.find(({ thread }) => thread === id);
    return { comment: { ...base.comment, id, issue_key: at?.issue ?? null }, replies: [] };
  });
  const { client, view } = renderThread(<CheckedThreads />);
  act(() => {
    for (const { issue, thread } of CHECKED_THREADS) {
      client.setQueryData(issueCheckInQuery(issue).queryKey, {
        check_in: {
          id: `check-in-${issue}`,
          interval_hours: 4,
          mark: { kind: "", since: null },
          next_due_at: "2026-10-12T16:00:00Z",
          now: "2026-10-12T12:00:00Z",
          owner: "alice",
          prompt: "What is ready to ship?",
          session_id: "planner",
          session_title: "Planner",
          state: "active",
          thread_id: thread,
        },
      });
      client.setQueryData(threadRemindersQuery(issue, thread).queryKey, { reminders: [] });
    }
  });
  const foot = () => {
    const line = document.querySelector<HTMLElement>("[data-check-in-foot-line]");
    if (line === null) throw new Error("the thread draws no check-in");
    return line;
  };
  const menu = () => within(foot()).getByRole("button");
  try {
    await user.click(await waitFor(menu));
    await user.click(await screen.findByRole("menuitem", { name: "Pause" }));
    await waitFor(() => expect(foot()).toHaveTextContent("Saving…"));
    expect(putIssueCheckIn.mock.calls.map(([issue]) => issue)).toEqual(["CORE-1"]);

    await user.click(screen.getByRole("button", { name: "Next thread" }));
    await act(afterFrameAndTasks);
    expect(await waitFor(menu)).not.toHaveAttribute("aria-disabled", "true");
    expect(foot()).not.toHaveTextContent("Saving…");
  } finally {
    view.unmount();
    putIssueCheckIn.mockRestore();
  }
});
