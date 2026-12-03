import { afterEach, beforeAll, describe, expect, jest, setSystemTime, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps the row hold's bare pointerover/pointerout with a relatedTarget, the motion hold's bare pointermove, a blur naming no target, the Enter presses whose survival only fireEvent reports, and the reader's wheel in the reading column, which user-event has no form for.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { type Node as ProseMirrorNode, Schema } from "prosemirror-model";
import { useRef } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import {
  drawnPick,
  type HeldNotifications,
  holdNotifications,
  recordCommits,
} from "../../__tests__/commits";
import { type FakeEditor, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { heldNotDisabled } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { watchMoves } from "../../__tests__/laid-out-rows";
import { endWindowScroll } from "../../__tests__/scroll-box";
import { answerAskSnoozes, answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { wholeText } from "../../__tests__/whole-text";
import { ApiError, api, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { dismissedThreadsQuery, projectsQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type {
  ApprovalGateLine,
  Artifact,
  AskRead,
  Comment,
  CredentialPendingRow,
  DispatchEvent,
  InboxRow,
  Issue,
  MyRepliesResponse,
  MyReplyRow,
  Project,
} from "../../api/types";
import { focusableIn } from "../../components/focus-place";
import { IssueHeader } from "../issue/IssueHeader";
import { stateForIssue } from "../issue/pins";
import { idlePriorityWrite } from "../issue-page/shared-controls-fixture";
import { MarginProvider } from "../margin/margin-context";
import { issue as issueFixture, specArtifact } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { InboxRoute } from "../refs/page-routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap, DIALOG_SCOPE, takesText } from "../shell/keymap";
import { replyRow } from "../threads/replies-fixture";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { Inbox } from "./Inbox";
import {
  FIXTURE_PROJECT_DEFAULT,
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
  withWaitingOnPerson,
} from "./inbox-fixture";
import {
  address,
  headings,
  holdThreadsRead,
  inboxIssue,
  mockIssueReads,
  movableReadingPaneWidth,
  narrowIssueOf,
  RouteProbe,
  renderInbox,
  rowIds,
  selectedIds,
  shortRow,
  soon,
} from "./inbox-page-fixture";
import { SnoozeControl } from "./SnoozeControl";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// A row that pins the clock (`setSystemTime`) and is ended by the command's guard never reaches
// its own `finally`, so the real clock comes back here too, before the next row.
afterEach(() => {
  setSystemTime();
});

const mocks = installInboxApiMocks();

/** A question on a project document. It has no issue, so the person it reaches is its project's
 *  default assignee - `projectDefault`, `null` for a row the server resolved nobody for. */
function artifactAsk(projectDefault: string | null = FIXTURE_PROJECT_DEFAULT): InboxRow {
  const row: InboxRow = {
    anchor: null,
    answer: null,
    artifact_id: "artifact-1",
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    created_at: "2026-09-11T00:00:00Z",
    document: { name: "Design notes", project: "CORE", slug: "design-notes" },
    block_id: null,
    edited_at: null,
    id: "ask-1",
    issue_key: null,
    kind: "question",
    last_reply: null,
    multiple: false,
    opened_event_id: 1,
    options: [],
    thread: {
      answers: [],
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_status: null,
      route_holder: null,
      route_status_reason: null,
    },
    question: "Does this design need review?",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    snoozed_until: null,
    state: "open",
    waiting_on: "human",
    urgency: "med",
  };
  return withWaitingOnPerson(row, projectDefault);
}

test("a cold Inbox hydrates every ask thread from its one list response", async () => {
  const rows = Array.from({ length: 20 }, (_, index) => {
    const row = issueAsk({
      id: `ask-${index + 1}`,
      question: `Question ${index + 1}`,
    });
    return {
      ...row,
      thread: {
        answers: [],
        edits: [],
        claimant: null,
        followers: [],
        route: null,
        route_status: null,
        route_holder: null,
        route_status_reason: null,
        replies: [
          {
            ...commentDeliveryFields(),
            anchor: null,
            ask_id: row.id,
            author: { id: "session-1", kind: "session" as const },
            body: `Reply ${index + 1}`,
            created_at: "2026-09-11T01:00:00Z",
            edited_at: null,
            id: `reply-${index + 1}`,
            issue_key: row.issue_key,
            reply_to: null,
            resolved: false,
            resolved_at: null,
            resolved_by: null,
            suggestion: null,
            turn: "agent" as const,
          },
        ],
      },
    };
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = spyOn(api, "getAsk").mockRejectedValue(new Error("per-row fetch"));
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <Inbox pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await waitFor(() =>
      expect(
        rows.map(
          (row) => queryClient.getQueryData<AskRead>(["ask-thread", row.id])?.replies?.[0]?.body
        )
      ).toEqual(rows.map((row) => row.thread.replies?.[0]?.body))
    );
    expect(getInbox).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(getAsk).toHaveBeenCalledTimes(0));
    await waitFor(() => expect(mocks.getReferences).toHaveBeenCalledTimes(0));
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an unchanged old Inbox cache does not refetch every thread on remount", async () => {
  const row = issueAsk({
    id: "ask-old",
    thread: {
      answers: [],
      edits: [],
      claimant: null,
      followers: [],
      route: null,
      route_status: null,
      route_holder: null,
      route_status_reason: null,
      replies: [
        {
          ...commentDeliveryFields(),
          anchor: null,
          ask_id: "ask-old",
          author: { id: "session-1", kind: "session" },
          body: "Still current.",
          created_at: "2026-09-11T01:00:00Z",
          edited_at: null,
          id: "reply-old",
          issue_key: "CORE-1",
          reply_to: null,
          resolved: false,
          resolved_at: null,
          resolved_by: null,
          suggestion: null,
          turn: "agent",
        },
      ],
    },
  });
  const getInbox = spyOn(api, "getInbox").mockImplementation(
    () => new Promise<InboxRow[]>(() => {})
  );
  const getAsk = spyOn(api, "getAsk").mockRejectedValue(new Error("old cache must not refresh"));
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  queryClient.setQueryData(["inbox"], [row], { updatedAt: Date.now() - 30_001 });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <Inbox pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("Still current.");
    await waitFor(() => expect(getAsk).toHaveBeenCalledTimes(0));
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox labels an artifact-owned ask with its project and document page link", async () => {
  const ask = artifactAsk();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({
    ask,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // A document ask has no issue, so it reaches its project's default assignee: that person's
  // list is where it shows.
  const view = render(
    <MemoryRouter initialEntries={[`/?assignee=${FIXTURE_PROJECT_DEFAULT}`]}>
      <QueryClientProvider client={queryClient}>
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("CORE · Design notes");
    expect(screen.getByRole("link", { name: "CORE · Design notes" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents/design-notes?ask=ask-1"
    );
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox puts every ask waiting on the viewer under Waiting on you", async () => {
  const askA = issueAsk({ id: "ask-a" });
  const askB = issueAsk({
    id: "ask-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    question: "Which format?",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: id === askA.id ? askA : askB,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  }));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/?group=waiting-on"]}>
      <QueryClientProvider client={queryClient}>
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("Which approach?");
    expect(
      screen.getAllByRole("heading", { level: 2 }).map((heading) => heading.textContent)
    ).toEqual(["Waiting on you (2)"]);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox keeps rows waiting on agents below Waiting on you without duplicating rows", async () => {
  const askA = issueAsk({ id: "ask-a" });
  const askB = issueAsk({
    id: "ask-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    last_reply: { author: { id: "alice", kind: "user" }, created_at: "2026-09-11T01:00:00Z" },

    waiting_on: "agent",
    question: "Which format?",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: id === askA.id ? askA : askB,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  }));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/?group=waiting-on"]}>
      <QueryClientProvider client={queryClient}>
        <Inbox pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("Which approach?");
    const headings = screen
      .getAllByRole("heading", { level: 2 })
      .map((heading) => heading.textContent);
    expect(headings).toEqual(["Waiting on you (1)", "Waiting on agents (1)"]);
    expect(screen.getByText(wholeText("Waiting on session:session-…"))).toBeTruthy();
    // No `?agent=`, so no agent filter to clear.
    expect(screen.queryByRole("link", { name: "Clear agent filter" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox keeps an agent's latest reply on its Waiting-on-you row", async () => {
  const askA = issueAsk({
    id: "ask-a",
    last_reply: {
      author: { id: "session-2", kind: "session" },
      created_at: "2026-09-11T01:00:00Z",
    },
  });
  const askB = issueAsk({
    id: "ask-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    last_reply: { author: { id: "alice", kind: "user" }, created_at: "2026-09-11T02:00:00Z" },

    waiting_on: "agent",
    question: "Which format?",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: id === askA.id ? askA : askB,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  }));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <Inbox pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("Which approach?");
    expect(screen.getByText(wholeText("session:session-… replied"))).toBeTruthy();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox partitions by waiting_on: an agent's progress note keeps its ask under Waiting on agents", async () => {
  const noted = issueAsk({
    id: "ask-noted",
    last_reply: {
      author: { id: "session-1", kind: "session" },
      created_at: "2026-09-11T01:00:00Z",
    },
    question: "Which auditor?",
    waiting_on: "agent",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([noted]);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({
    ask: noted,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/?group=waiting-on"]}>
      <QueryClientProvider client={queryClient}>
        <Inbox pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("Which auditor?");
    const headings = screen
      .getAllByRole("heading", { level: 2 })
      .map((heading) => heading.textContent);
    expect(headings).toEqual(["Waiting on agents (1)"]);
    expect(screen.queryByText(wholeText("session:session-… replied"))).not.toBeInTheDocument();
    expect(screen.getByText(wholeText("Waiting on session:session-…"))).toBeTruthy();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox preserves server priority order within Waiting on you", async () => {
  const p2 = issueAsk({
    created_at: new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString(),
    id: "ask-p2",
    priority: 2,
    question: "P2 earlier action",
  });
  const p0 = issueAsk({
    created_at: new Date(Date.now() - 35 * 60 * 1000).toISOString(),
    id: "ask-p0",
    priority: 0,
    question: "P0 later action",
  });
  const agentWaits = issueAsk({
    id: "ask-agent",
    last_reply: { author: { id: "alice", kind: "user" }, created_at: new Date().toISOString() },

    waiting_on: "agent",
    question: "Waiting on agent",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([p0, agentWaits, p2]);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: [p0, p2, agentWaits].find((ask) => ask.id === id) ?? p0,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  }));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/?group=waiting-on&sort=priority"]}>
      <QueryClientProvider client={queryClient}>
        <Inbox pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByRole("heading", { name: "Waiting on you (2)" });
    expect(
      screen
        .getAllByTestId(/^ask-ask-/)
        .filter(
          (card) =>
            card.closest("[data-inbox-section]")?.getAttribute("data-inbox-section") === "human"
        )
        .map((card) => card.dataset.testid)
    ).toEqual(["ask-ask-p0", "ask-ask-p2"]);
    expect(screen.getByText("Blocked on you: 2 items, oldest 2d")).toBeTruthy();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }

  const emptyInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const emptyView = render(
    <MemoryRouter>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
    expect(within(emptyState).getByText("Nothing needs you")).toBeTruthy();
    expect(screen.queryByText(/Blocked on you:/)).not.toBeInTheDocument();
  } finally {
    emptyView.unmount();
    emptyInbox.mockRestore();
  }
});

// Owner grouping, and the `N more` jump between bands that went with it, are gone: the list is
// banded by the reader's own Group by now (`features/inbox/grouping.ts`). What survives of those
// tests is the rule that a band's heading is a label and not a row.
test("j enters a band at its first row instead of its heading", async () => {
  const user = userEvent.setup();
  const above = inboxIssue("ask-above", "CORE-9", "Above");
  const first = inboxIssue("ask-first", "CORE-1", "First");
  const second = inboxIssue("ask-second", "CORE-1", "Second");
  const rows = [above, first, second];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });

  try {
    await screen.findByTestId("ask-ask-first");
    const heading = screen.getByRole("button", { name: "Waiting on you (3)" });
    const aboveRow = screen.getByTestId("ask-ask-above").closest<HTMLElement>("[data-inbox-row]");
    const firstRow = screen.getByTestId("ask-ask-first").closest<HTMLElement>("[data-inbox-row]");
    if (aboveRow === null || firstRow === null) throw new Error("Inbox row missing");

    await user.keyboard("j");
    expect(aboveRow).toHaveFocus();
    await user.keyboard("j");
    expect(firstRow).toHaveFocus();
    expect(document.activeElement).not.toBe(heading);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("k enters a band at its last row instead of its heading", async () => {
  const user = userEvent.setup();
  const first = inboxIssue("ask-first", "CORE-1", "First");
  const second = inboxIssue("ask-second", "CORE-1", "Second");
  const below = inboxIssue("ask-below", "CORE-9", "Below");
  const rows = [first, second, below];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });

  try {
    await screen.findByTestId("ask-ask-first");
    const heading = screen.getByRole("button", { name: "Waiting on you (3)" });
    const lastRow = rowIds().at(-1);
    const belowRow = document.querySelector<HTMLElement>(`[data-inbox-row="${lastRow}"]`);
    const secondToLast = document.querySelector<HTMLElement>(
      `[data-inbox-row="${rowIds().at(-2)}"]`
    );
    if (belowRow === null || secondToLast === null) throw new Error("Inbox row missing");

    await user.keyboard("k");
    expect(belowRow).toHaveFocus();
    await user.keyboard("k");
    expect(secondToLast).toHaveFocus();
    expect(document.activeElement).not.toBe(heading);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

// The table of the reader's inputs reads a key by what its binding declares (`effectOf`, which
// runs nothing). Below 1280 px with no row open, `y` on a thread row presses the row's own copy
// control and moves nobody; an ask's short row draws no copy control, and on it the key opens
// the row's reading view, which moves the reader.
test("below 1280 px with no row open, `y` reads as moving nobody on a thread row and as moving the reader on an ask's short row", async () => {
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const threads = holdThreadsRead();
  const { unmount } = renderInbox();
  const effectOfY = () => appKeymap.effectOf(new KeyboardEvent("keydown", { key: "y" }));

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    await threads.land([replyRow("c1")]);
    await waitFor(() => expect([...rowIds()].sort()).toEqual(["ask-a", "reply:c1"]));

    act(() => {
      shortRow("reply:c1").focus();
    });
    expect(effectOfY()).toBe("moves nothing");
    act(() => {
      shortRow("ask-a").focus();
    });
    expect(effectOfY()).toBe("moves the reader");
  } finally {
    unmount();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

function secretRequest(overrides: Partial<CredentialPendingRow> = {}): CredentialPendingRow {
  return {
    approve_url: "https://secrets.example.com/approve/record-1",
    dispatch_scopes: null,
    identifiers: ["DEMO_API_KEY"],
    kind: "agent_secret",
    reason: "",
    record_id: "record-1",
    requested_at: new Date(Date.now() - 3 * 60 * 60 * 1000).toISOString(),
    session: { enrollment: null, request: null },
    ...overrides,
  };
}

test("a credential request alone is listed and on the banner, and nothing says nothing needs you", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  mocks.getCredentialPending.mockResolvedValue({ pending: [secretRequest()] });
  // A listed request names what the broker can still offer; this one needs no machine code.
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const { unmount } = renderInbox();
  try {
    const request = await screen.findByRole("link", { name: /Secret request.*DEMO_API_KEY/s });
    expect(request).toHaveAttribute("href", "https://secrets.example.com/approve/record-1");
    expect(screen.getByText("Blocked on you: 1 item, oldest 3h")).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Inbox empty state" })).not.toBeInTheDocument();
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
  } finally {
    unmount();
    getCredentialCapabilities.mockRestore();
    getInbox.mockRestore();
  }
});

// INFRA-3921: an expired credential request stays in the section until somebody dismisses it, but
// nobody can decide it, so nothing waits on the reader there: the Inbox still says nothing needs
// them, with no banner, and lists the expired request above that, marked and with Dismiss.
test("an expired credential request alone is listed with Dismiss, and the Inbox still says nothing needs you", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  mocks.getCredentialPending.mockResolvedValue({
    pending: [
      secretRequest({
        expires_at: new Date(Date.now() - 60 * 60 * 1000).toISOString(),
        state: "expired",
      }),
    ],
  });
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const { unmount } = renderInbox();
  try {
    const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
    expect(within(emptyState).getByText("Nothing needs you")).toBeTruthy();
    expect(screen.queryByText(/Blocked on you:/)).not.toBeInTheDocument();
    const section = screen.getByRole("region", { name: "Credential requests" });
    expect(within(section).getByText("Expired")).toBeTruthy();
    expect(
      within(section).getByRole("button", { name: "Dismiss expired secret request DEMO_API_KEY" })
    ).toBeTruthy();
    expect(within(section).queryByRole("link")).not.toBeInTheDocument();
  } finally {
    unmount();
    getCredentialCapabilities.mockRestore();
    getInbox.mockRestore();
  }
});

test("the banner counts credential requests beside the asks waiting on you, oldest of either", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([
    issueAsk({ created_at: new Date().toISOString() }),
  ]);
  mocks.getCredentialPending.mockResolvedValue({
    pending: [
      secretRequest({ requested_at: new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString() }),
    ],
  });
  // A listed request names what the broker can still offer; this one needs no machine code.
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const { unmount } = renderInbox();
  try {
    await screen.findByRole("link", { name: /Secret request.*DEMO_API_KEY/s });
    expect(await screen.findByText("Blocked on you: 2 items, oldest 2d")).toBeTruthy();
  } finally {
    unmount();
    getCredentialCapabilities.mockRestore();
    getInbox.mockRestore();
  }
});

test("a credential list that fails to load keeps the Inbox from saying nothing needs you", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  mocks.getCredentialPending.mockRejectedValue(
    new ApiError(503, { code: "AGENT_SECRETS_UNAVAILABLE" })
  );
  const { unmount } = renderInbox();
  try {
    expect(await screen.findByText("Couldn't load credential requests.")).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Inbox empty state" })).not.toBeInTheDocument();
  } finally {
    unmount();
    getInbox.mockRestore();
  }
});

test("Inbox narrows to one agent's asks from ?agent and clears back to the whole inbox", async () => {
  const fromPlanner = issueAsk({ id: "ask-planner", question: "Planner question" });
  const plannerWaits = issueAsk({
    id: "ask-planner-waits",
    last_reply: { author: { id: "alice", kind: "user" }, created_at: new Date().toISOString() },

    waiting_on: "agent",
    question: "Planner waits on alice",
  });
  const fromReviewer = issueAsk({
    author: { id: "reviewer-session", kind: "session", origin: { session_title: "Reviewer" } },
    id: "ask-reviewer",
    question: "Reviewer question",
  });
  const rows = [fromPlanner, plannerWaits, fromReviewer];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: rows.find((ask) => ask.id === id) ?? fromPlanner,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  }));
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([
    {
      capabilities: [],
      dir: "/w",
      host: "m",
      last_activity: null,
      last_seen: Date.now(),
      machine_id: "m",
      open_asks: 2,
      roles: [],
      session_id: "session-1",
      state: "live",
      title: "Planner",
    },
  ]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/?agent=session-1&group=waiting-on"]}>
      <QueryClientProvider client={queryClient}>
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("Planner question");
    expect(screen.getByText("Planner waits on alice")).toBeTruthy();
    expect(screen.queryByText("Reviewer question")).not.toBeInTheDocument();
    expect(
      screen.getAllByRole("heading", { level: 2 }).map((heading) => heading.textContent)
    ).toEqual(["Waiting on you (1)", "Waiting on agents (1)"]);
    const chip = await screen.findByRole("link", { name: "Clear agent filter" });
    expect(chip.textContent).toBe("Asks from Planner · clear");
    expect(chip).toHaveAttribute("href", "/");
    // The agent's live link sits beside the clear-filter link, never inside it.
    const chipAgent = chip.closest<HTMLElement>("[data-agent-name]");
    if (chipAgent === null) throw new Error("the agent filter chip is not drawn by AgentName");
    const live = await within(chipAgent).findByRole("link", {
      name: "Open live conversation with Planner",
    });
    expect(live).toHaveAttribute("href", "/agents/session-1/live");
    expect(chip.contains(live)).toBe(false);
    // The whole-inbox banner would contradict the filtered list (and its link clears the filter).
    expect(screen.queryByText(/Blocked on you:/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    listAgents.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox ?section=needs-you keeps only the agent's asks waiting on the viewer", async () => {
  const fromPlanner = issueAsk({ id: "ask-planner", question: "Planner question" });
  const plannerWaits = issueAsk({
    id: "ask-planner-waits",
    last_reply: { author: { id: "alice", kind: "user" }, created_at: new Date().toISOString() },

    waiting_on: "agent",
    question: "Planner waits on alice",
  });
  const rows = [fromPlanner, plannerWaits];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: rows.find((ask) => ask.id === id) ?? fromPlanner,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  }));
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/?agent=session-1&section=needs-you&group=waiting-on"]}>
      <QueryClientProvider client={queryClient}>
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("Planner question");
    expect(screen.queryByText("Planner waits on alice")).not.toBeInTheDocument();
    expect(
      screen.getAllByRole("heading", { level: 2 }).map((heading) => heading.textContent)
    ).toEqual(["Waiting on you (1)"]);
    // No live agent carries the title, so the chip falls back to the asks' author label.
    expect(screen.getByRole("link", { name: "Clear agent filter" }).textContent).toBe(
      "Asks from session:session-… waiting on you · clear"
    );
  } finally {
    view.unmount();
    listAgents.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox filtered to an agent with no open asks says so and still offers to clear", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({
    ask: issueAsk(),
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  });
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = render(
    <MemoryRouter initialEntries={["/?agent=idle-session"]}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
    // A session the registry does not list and no listed ask names reads by its short id.
    expect(within(emptyState).getByText("No open asks from session:idle-ses…")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Clear agent filter" })).toHaveAttribute("href", "/");
    expect(screen.queryByText("Which approach?")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    listAgents.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a row being typed into stays under Waiting on you when an agent's note flips its turn, keeps its draft, and moves once the reader leaves it", async () => {
  const user = userEvent.setup();
  const askA = issueAsk({ id: "ask-a" });
  const askB = issueAsk({
    id: "ask-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Which format?",
  });
  const askC = issueAsk({
    id: "ask-c",
    issue: { assignee: "alice", key: "CORE-3", title: "Third issue" },
    issue_key: "CORE-3",
    priority: 0,
    question: "Brand new ask",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: [askA, askB, askC].find((ask) => ask.id === id) ?? askA,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  }));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/?group=waiting-on"]}>
      <QueryClientProvider client={queryClient}>
        <Inbox pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const card = await screen.findByTestId("ask-ask-b");
    await user.click(await within(card).findByRole("radio", { name: "Ship" }));
    const field = within(card).getByLabelText("Your answer");
    await user.clear(field);
    await user.click(field);
    await user.paste("Ship it after the audit");
    field.focus();

    // An agent's progress note hands the turn to the agent while a P0 ask arrives above: the row
    // the reader is typing into stays where they see it, with the new turn on its card.
    act(() => {
      queryClient.setQueryData<InboxRow[]>(
        ["inbox"],
        [
          askC,
          askA,
          {
            ...askB,
            last_reply: {
              author: { id: "session-1", kind: "session" },
              created_at: "2026-09-11T01:00:00Z",
            },
            waiting_on: "agent",
          },
        ]
      );
    });

    const moved = screen.getByTestId("ask-ask-b");
    expect(within(moved).getByLabelText<HTMLTextAreaElement>("Your answer").value).toBe(
      "Ship it after the audit"
    );
    expect(within(moved).getByRole<HTMLInputElement>("radio", { name: "Ship" }).checked).toBe(true);
    expect(field).toHaveFocus();
    expect(moved).toBe(card);
    expect(headings()).toEqual(["Waiting on you (3)"]);
    // The list sorts itself now (newest first), and the held row keeps its place after ask-a.
    expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]);
    expect(moved.closest("[data-inbox-section]")?.getAttribute("data-inbox-section")).toBe("human");
    expect(screen.getByTestId("turn-ask-b").textContent).toBe("Waiting on session:session-…");

    // Their focus leaves the row: it takes its place under Waiting on agents, draft intact.
    // Their pointer, which the clicks above put on the row, leaves with it: the row is held by
    // either hand, and only a reader off it entirely sees it move.
    await user.pointer({ target: document.body });
    act(() => field.blur());
    await waitFor(() =>
      expect(headings()).toEqual(["Waiting on you (2)", "Waiting on agents (1)"])
    );
    expect(moved.closest("[data-inbox-section]")?.getAttribute("data-inbox-section")).toBe("agent");
    expect(within(moved).getByLabelText<HTMLTextAreaElement>("Your answer").value).toBe(
      "Ship it after the audit"
    );
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the reader's own Ask back keeps the row under Waiting on you, unscrolled, until they leave it", async () => {
  const user = userEvent.setup();
  const askA = issueAsk({ id: "ask-a" });
  const askB = issueAsk({
    id: "ask-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    question: "Which format?",
  });
  const askC = issueAsk({
    id: "ask-c",
    issue: { assignee: "alice", key: "CORE-3", title: "Third issue" },
    issue_key: "CORE-3",
    question: "Third question?",
  });
  let inboxRows = [askA, askB, askC];
  let repliesB: Comment[] = [];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => inboxRows);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: [askA, askB, askC].find((ask) => ask.id === id) ?? askA,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: id === askB.id ? repliesB : [],
  }));
  // The server records the clarification: the turn is the agent's, and the inbox says so on
  // the next refetch.
  const createComment = spyOn(api, "createComment").mockImplementation(async (issueKey, input) => {
    const reply: Comment = {
      anchor: null,
      ask_id: input.ask_id ?? null,
      author: { id: "alice", kind: "user" },
      body: input.body ?? "",
      created_at: "2026-09-11T02:00:00Z",
      edited_at: null,
      id: "reply-1",
      issue_key: issueKey,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: "agent",
      ...commentDeliveryFields(),
    };
    repliesB = [reply];
    inboxRows = [
      askA,
      {
        ...askB,
        last_reply: { author: reply.author, created_at: reply.created_at },
        waiting_on: "agent",
      },
      askC,
    ];
    return reply;
  });
  const geometry = stackRows();
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });

  try {
    const card = await screen.findByTestId("ask-ask-b");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-b row missing");
    // user-event's hover sends a fixed mouse sequence; the row's hold reads this pointerover alone.
    fireEvent.pointerOver(row);
    const draft = within(card).getByLabelText("Your answer");
    await user.clear(draft);
    await user.click(draft);
    await user.paste("Ship what, exactly?");
    const askBack = within(card).getByRole("button", { name: "Ask back" });
    act(() => {
      askBack.focus();
    });
    await user.click(askBack);

    // The reply lands in the card's thread and the card says whose turn it is; Ask back, its
    // text sent, refuses its emptied box and keeps the reader's focus, as a refused button does
    // (`RefusableButton`), so the focus stays inside the row. The row
    // does not leave from under the reader's hand, and the view is not dragged after it.
    await within(card).findByText("Ship what, exactly?");
    await waitFor(() =>
      expect(screen.getByTestId("turn-ask-b").textContent).toBe("Waiting on session:session-…")
    );
    expect(createComment).toHaveBeenCalledWith(
      "CORE-2",
      {
        ask_id: "ask-b",
        body: "Ship what, exactly?",
      },
      keyedAttempt
    );
    expect(askBack).toHaveFocus();
    expect(row).toContainElement(askBack);
    expect(row).toHaveAttribute("data-inbox-section", "human");
    expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]);
    expect(headings()).toEqual(["Waiting on you (3)"]);
    expect(geometry.scrollBy).not.toHaveBeenCalled();

    // Pointer and focus leave the row (here, k moving focus to the row above): it takes its place
    // under Waiting on agents; the row above did not move, so the view stays.
    // user-event's unhover can set no relatedTarget, which is what the row's release reads.
    fireEvent.pointerOut(row, { relatedTarget: document.body });
    // user-event has no bare pointerleave: unhover sends a whole mouse sequence instead.
    fireEvent.pointerLeave(row);
    const rowAbove = document.querySelector<HTMLElement>('[data-inbox-row="ask-a"]');
    if (rowAbove === null) throw new Error("ask-a row missing");
    act(() => rowAbove.focus());
    await waitFor(() => expect(row).toHaveAttribute("data-inbox-section", "agent"));
    expect(rowIds()).toEqual(["ask-a", "ask-c", "ask-b"]);
    expect(headings()).toEqual(["Waiting on you (2)", "Waiting on agents (1)"]);
    expect(geometry.scrollBy).not.toHaveBeenCalled();
  } finally {
    unmount();
    geometry.restore();
    createComment.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an ask answered elsewhere stays in place with its recorded answer while the reader is in its row, then leaves", async () => {
  const user = userEvent.setup();
  const askA = issueAsk({ id: "ask-a" });
  const askB = issueAsk({
    id: "ask-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    question: "Which format?",
  });
  const answeredB: InboxRow = {
    ...askB,
    answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "JSON, always.", user: "bob" },
    state: "answered",
  };
  let threadB = askB;
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: id === askA.id ? askA : threadB,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  }));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <Inbox pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const card = await screen.findByTestId("ask-ask-b");
    const field = within(card).getByLabelText("Your answer");
    await user.clear(field);
    await user.click(field);
    await user.paste("Half-typed");
    field.focus();
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-b row missing");

    // Bob answers it in his own tab: the server drops it from the inbox and the thread records
    // the answer.
    threadB = answeredB;
    await act(async () => {
      queryClient.setQueryData<InboxRow[]>(["inbox"], [askA]);
      await queryClient.invalidateQueries({ queryKey: ["ask-thread", "ask-b"] });
    });

    const kept = await screen.findByTestId("ask-ask-b");
    expect(kept.closest("[data-inbox-row]")).toBe(row);
    expect(within(kept).getByText("bob")).toBeTruthy();
    // The answer is Markdown (`MarkdownBody`), empty until the lazy Markdown engine loads.
    expect(await within(kept).findByText("JSON, always.")).toBeTruthy();
    // The answer form is gone; the row keeps keyboard focus so j/k/Escape still start here.
    expect(row).toHaveFocus();

    // Moving on (here, j/k moving focus to the next row) releases it.
    const otherRow = document.querySelector<HTMLElement>('[data-inbox-row="ask-a"]');
    if (otherRow === null) throw new Error("ask-a row missing");
    act(() => otherRow.focus());
    await waitFor(() => expect(screen.queryByTestId("ask-ask-b")).not.toBeInTheDocument());
    expect(screen.getByTestId("ask-ask-a")).toBeTruthy();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the reader's own answer leaves the Inbox on the next read, even though their focus and pointer were on the row", async () => {
  const user = userEvent.setup();
  const askA = issueAsk({ id: "ask-a" });
  const askB = issueAsk({
    id: "ask-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Which format?",
  });
  let inboxRows = [askA, askB];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => inboxRows);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: id === askA.id ? askA : askB,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  }));
  const answerAsk = spyOn(api, "answerAsk").mockImplementation(async () => {
    inboxRows = [askA];
    return {
      ...askB,
      answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
      state: "answered",
    };
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <Inbox pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const card = await screen.findByTestId("ask-ask-b");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-b row missing");
    const preceding = document.querySelector<HTMLElement>('[data-inbox-row="ask-a"]');
    if (preceding === null) throw new Error("The preceding row was not drawn");
    const precedingControl = focusableIn(preceding)
      .filter((control) => !takesText(control))
      .at(-1);
    expect(precedingControl).toBeDefined();
    // user-event's hover sends a fixed mouse sequence; the row's hold reads this pointerover alone.
    fireEvent.pointerOver(row);
    await user.click(await within(card).findByRole("radio", { name: "Ship" }));
    const answer = within(card).getByRole("button", { name: "Answer" });
    answer.focus();
    await user.click(answer);

    await waitFor(() => expect(screen.queryByTestId("ask-ask-b")).not.toBeInTheDocument());
    expect(screen.getByTestId("ask-ask-a")).toBeTruthy();
    await waitFor(() => expect(precedingControl).toHaveFocus());
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("in the list, the reader's own answer hands the focus to the first control of the row now in the answered row's place", async () => {
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }],
  });
  const next = inboxIssue("ask-b", "CORE-2", "Which format?");
  const inserted = inboxIssue("ask-c", "CORE-3", "Which replacement?");
  const read = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox")
    .mockResolvedValueOnce([first, next])
    .mockReturnValue(read.promise);
  const getAsk = mockAskReads([first, next, inserted]);
  const answerAsk = spyOn(api, "answerAsk").mockResolvedValue({
    ...first,
    answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
    state: "answered",
  });
  const { unmount } = renderInbox("/", { pane: false });
  try {
    await waitFor(() => expect(rowIds()).toEqual([first.id, next.id]));
    const card = within(screen.getByTestId("ask-ask-a"));
    await user.click(await card.findByRole("radio", { name: "Ship" }));
    const send = card.getByRole<HTMLButtonElement>("button", { name: "Answer" });
    act(() => send.focus());
    await user.keyboard("{Enter}");

    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
    expect(rowIds()).toEqual([first.id, next.id]);
    expect(heldNotDisabled(send, "Answer")).toBe(true);
    expect(send).toHaveFocus();

    await act(async () => read.resolve([inserted]));
    await screen.findByTestId("ask-ask-c");
    await waitFor(() => expect(within(shortRow(inserted.id)).getByRole("checkbox")).toHaveFocus());
    expect(rowIds()).toEqual([inserted.id]);
    expect(getInbox).toHaveBeenCalledTimes(2);
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a row whose answer the server refused is held under the reader's focus when the server drops it, though an earlier answer of theirs to it landed", async () => {
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const answerAsk = spyOn(api, "answerAsk")
    .mockImplementationOnce(async () => {
      served = [first];
      return {
        ...second,
        answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "JSON", user: "alice" },
        state: "answered",
      };
    })
    .mockRejectedValueOnce(new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-2 is closed" }));
  const { queryClient, unmount } = renderInbox("/", { pane: false });
  const answer = async () => {
    const card = within(await screen.findByTestId("ask-ask-b"));
    const field = card.getByLabelText("Your answer");
    await user.click(field);
    await user.paste("JSON");
    await user.click(card.getByRole("button", { name: "Answer" }));
    return { card, field };
  };
  try {
    await answer();
    await waitFor(() => expect(rowIds()).toEqual([first.id]));

    served = [first, second];
    await act(async () => queryClient.invalidateQueries({ queryKey: ["inbox"] }));
    const { card, field } = await answer();
    expect(await card.findByRole("alert")).toBeInTheDocument();
    expect(answerAsk).toHaveBeenCalledTimes(2);
    const row = field.closest("[data-inbox-row]");
    act(() => field.focus());

    served = [first];
    await act(async () => queryClient.invalidateQueries({ queryKey: ["inbox"] }));
    await afterFrameAndTasks();
    expect(rowIds()).toEqual([first.id, second.id]);
    expect(screen.getByTestId("ask-ask-b").closest("[data-inbox-row]")).toBe(row);
    expect(field).toHaveFocus();
  } finally {
    unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test.each([
  { movesFocus: false, name: "focuses the next pane scroller without scrolling it" },
  { movesFocus: true, name: "leaves focus on the control the reader moved to" },
])("in the reading column an own Send $name", async ({ movesFocus }) => {
  const width = movableReadingPaneWidth(1440);
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const next = inboxIssue("ask-b", "CORE-2", "Which format?");
  const read = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox")
    .mockResolvedValueOnce([first, next])
    .mockReturnValue(read.promise);
  const getAsk = mockAskReads([first, next]);
  const getIssue = mockIssueReads();
  const answerAsk = spyOn(api, "answerAsk").mockResolvedValue({
    ...first,
    answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
    state: "answered",
  });
  const { unmount } = renderInbox("/?item=ask-a");
  const moves = watchMoves();
  try {
    const card = within(await screen.findByTestId("ask-ask-a"));
    await user.click(await card.findByRole("radio", { name: "Ship" }));
    const send = card.getByRole("button", { name: "Answer" });
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
    expect(address()).toBe("/?item=ask-a");
    expect(send).toHaveFocus();

    const elsewhere = screen.getByRole("button", { name: "History back" });
    if (movesFocus) act(() => elsewhere.focus());
    await act(async () => read.resolve([next]));
    await screen.findByTestId("ask-ask-b");
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(movesFocus ? elsewhere : scroller).toHaveFocus());
    expect(address()).toBe("/?item=ask-b");
    expect(moves.focused.filter(({ target }) => target === scroller)).toEqual(
      movesFocus ? [] : [{ options: { preventScroll: true }, target: scroller }]
    );
    expect(moves.scrolled).not.toContain(scroller);
  } finally {
    unmount();
    moves.restore();
    answerAsk.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    width.restore();
  }
});

/** What the picker named `Priority of <issueKey>` inside `scope`, a CSS selector, draws
 *  (`drawnPick`), or `(none)` while none is drawn there. */
function drawnPriority(scope: string, issueKey: string): string {
  const select = document.querySelector<HTMLSelectElement>(
    `${scope} select[aria-label="Priority of ${issueKey}"]`
  );
  return select === null ? "(none)" : drawnPick(select);
}

// A pick of P2 on a P1 row under `?priority=P1` takes the row out of the filter, and the Inbox
// holds it in place while the reader's hand is on it (`heldRow`), in the band another P1 row
// keeps on the page. The held row is drawn as the Inbox holds it now, not as it was last drawn,
// so its picker draws the pick in every commit from the press on: before TanStack Query tells
// the Inbox of the pick, after it, and after the save lands and the Inbox is read again.
test("a priority pick that takes the row under the reader's hand out of the priority filter draws the pick from the press through the landing", async () => {
  const user = userEvent.setup();
  const ask = inboxIssue("ask-p1", "CORE-1", "Ship it at P1?", { priority: 1 });
  const other = inboxIssue("ask-other", "CORE-2", "Which format?", { priority: 1 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask, other]);
  const getAsk = mockAskReads([ask, other]);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const commits = recordCommits<null>(() => drawnPriority('[data-inbox-row="ask-p1"]', "CORE-1"));
  const { queryClient, unmount } = renderInbox("/?priority=P1", { commits, pane: false });
  let notifications: HeldNotifications | undefined;
  try {
    await screen.findByText("Ship it at P1?");
    const row = rowOf("ask-p1");
    // user-event's hover sends a fixed mouse sequence; the row's hold reads this pointerover alone.
    fireEvent.pointerOver(row);
    const select = within(row).getByRole("combobox", { name: "Priority of CORE-1" });
    const fromPick = commits.markAt(select, "change");
    notifications = holdNotifications();
    await user.selectOptions(select, "2");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
    notifications.tell();
    const reads = getInbox.mock.calls.length;
    getInbox.mockResolvedValue([{ ...ask, priority: 2 }, other]);
    await act(async () => {
      save.resolve({ ...narrowIssueOf(ask, "alice"), priority: 2 });
      await save.promise;
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(reads));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));

    // The hand is still on the row, which the filter no longer lists.
    expect(rowIds()).toContain("ask-p1");
    expect(fromPick().map(({ drawn }) => drawn)).toEqual(fromPick().map(() => "2 P2"));
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

// The reading column keeps a question whose row has left the list while the reader has an
// unsent answer in its box (`paneRow`). A pick of P2 in the column's own priority picker, under
// `?priority=P1`, takes the row out of the list; the kept question is drawn as the Inbox holds it
// now, so the column's picker draws the pick in every commit from the press on, through the
// landing.
test("a priority pick in the reading column that takes its question out of the priority filter draws the pick from the press through the landing, while an unsent answer keeps the question there", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const askA = inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 });
  const askB = inboxIssue("ask-b", "CORE-2", "Which format?", { priority: 1 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = mockAskReads([askA, askB]);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const commits = recordCommits<null>(() => drawnPriority('[data-testid="inbox-pane"]', "CORE-1"));
  const { queryClient, unmount } = renderInbox("/?priority=P1", { commits });
  let notifications: HeldNotifications | undefined;
  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const pane = screen.getByTestId("inbox-pane");
    const draft = within(pane).getByLabelText("Your answer");
    await user.clear(draft);
    await user.click(draft);
    await user.paste("Whichever the mirror already holds.");
    const select = within(pane).getByRole("combobox", { name: "Priority of CORE-1" });
    const fromPick = commits.markAt(select, "change");
    notifications = holdNotifications();
    await user.selectOptions(select, "2");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
    notifications.tell();
    const reads = getInbox.mock.calls.length;
    getInbox.mockResolvedValue([{ ...askA, priority: 2 }, askB]);
    await act(async () => {
      save.resolve({ ...narrowIssueOf(askA, "alice"), priority: 2 });
      await save.promise;
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(reads));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));

    // The list no longer holds the question, and the column still shows it.
    expect(rowIds()).toEqual(["ask-b"]);
    expect(fromPick().map(({ drawn }) => drawn)).toEqual(fromPick().map(() => "2 P2"));
  } finally {
    notifications?.tell();
    unmount();
    narrow();
    patchIssue.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

// Under typed search only the reader's own typing drops a row at once. A server edit of the text
// the search reads - here the question of the row whose answer box the reader is typing in -
// takes that row out of the typed words' match, and the Inbox holds it where it was, as last
// drawn, with the half-typed answer and the focus still in its box, through each read after.
test("a server edit that takes the row under the reader's hand out of the typed search keeps the row, its half-typed answer and the focus", async () => {
  const user = userEvent.setup();
  const askA = inboxIssue("ask-a", "CORE-1", "Ship it?");
  const askB = inboxIssue("ask-b", "CORE-2", "Ship the docs?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = mockAskReads([askA, askB]);
  const { queryClient, unmount } = renderInbox("/?q=ship", { pane: false });
  try {
    const card = await screen.findByTestId("ask-ask-a");
    const draft = within(card).getByLabelText("Your answer");
    await user.clear(draft);
    await user.click(draft);
    await user.paste("Ship it on Friday");
    expect(draft).toHaveFocus();

    getInbox.mockResolvedValue([{ ...askA, question: "Rename it?" }, askB]);
    for (const read of ["first", "second"]) {
      await act(async () => {
        await queryClient.refetchQueries({ queryKey: ["inbox"] });
      });
      expect(rowIds(), `after the ${read} read`).toContain("ask-a");
    }
    const kept = within(screen.getByTestId("ask-ask-a")).getByLabelText("Your answer");
    expect(kept).toHaveValue("Ship it on Friday");
    expect(kept).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

// The row a server edit took out of the typed search stays held, and it is still drawn as the
// Inbox holds it: a pick of P2 in it draws P2 in every commit from the press on, before TanStack
// Query tells the Inbox of it, after, and after the save lands and the Inbox is read again.
test("a priority pick on a row held after a server edit took it out of the typed search draws the pick from the press through the landing", async () => {
  const user = userEvent.setup();
  const ask = inboxIssue("ask-p1", "CORE-1", "Ship it at P1?", { priority: 1 });
  const other = inboxIssue("ask-b", "CORE-2", "Ship the docs?", { priority: 1 });
  const renamed = { ...ask, question: "Rename it?" };
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask, other]);
  const getAsk = mockAskReads([ask, other]);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const commits = recordCommits<null>(() => drawnPriority('[data-inbox-row="ask-p1"]', "CORE-1"));
  const { queryClient, unmount } = renderInbox("/?q=ship", { commits, pane: false });
  let notifications: HeldNotifications | undefined;
  try {
    await screen.findByTestId("ask-ask-p1");
    // user-event's hover sends a fixed mouse sequence; the row's hold reads this pointerover alone.
    fireEvent.pointerOver(rowOf("ask-p1"));
    getInbox.mockResolvedValue([renamed, other]);
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds()).toContain("ask-p1");

    const select = within(rowOf("ask-p1")).getByRole("combobox", { name: "Priority of CORE-1" });
    const fromPick = commits.markAt(select, "change");
    notifications = holdNotifications();
    await user.selectOptions(select, "2");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
    notifications.tell();
    const reads = getInbox.mock.calls.length;
    getInbox.mockResolvedValue([{ ...renamed, priority: 2 }, other]);
    await act(async () => {
      save.resolve({ ...narrowIssueOf(ask, "alice"), priority: 2 });
      await save.promise;
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(reads));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));

    expect(rowIds()).toContain("ask-p1");
    expect(fromPick().map(({ drawn }) => drawn)).toEqual(fromPick().map(() => "2 P2"));
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

// The hold under the typed words lasts only while the reader's words are those: once they type,
// the row a server edit took out of the search is tested against their words again, and goes at
// once, though the pointer still rests on it.
test("a row held after a server edit took it out of the typed search goes once the reader types more words", async () => {
  const user = userEvent.setup();
  const askA = inboxIssue("ask-a", "CORE-1", "Ship it?");
  const askB = inboxIssue("ask-b", "CORE-2", "Ship the docs?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = mockAskReads([askA, askB]);
  const { queryClient, unmount } = renderInbox("/?q=ship", { pane: false });
  try {
    await screen.findByTestId("ask-ask-a");
    // user-event's hover sends a fixed mouse sequence; the row's hold reads this pointerover alone.
    fireEvent.pointerOver(rowOf("ask-a"));
    getInbox.mockResolvedValue([{ ...askA, question: "Rename it?" }, askB]);
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds()).toContain("ask-a");

    await user.type(screen.getByRole("searchbox", { name: "Search asks" }), " docs");
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("after the reader's own answer fails, an answer from elsewhere still holds the row they are in", async () => {
  const user = userEvent.setup();
  const askA = issueAsk({ id: "ask-a" });
  const askB = issueAsk({
    id: "ask-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    question: "Which format?",
  });
  let threadB = askB;
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: id === askA.id ? askA : threadB,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  }));
  const answerAsk = spyOn(api, "answerAsk").mockRejectedValue(new Error("offline"));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <Inbox pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const card = await screen.findByTestId("ask-ask-b");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-b row missing");
    const field = within(card).getByLabelText("Your answer");
    await user.clear(field);
    await user.click(field);
    await user.paste("JSON");
    const answer = within(card).getByRole("button", { name: "Answer" });
    act(() => {
      answer.focus();
    });
    await user.click(answer);
    // The optimistic removal does not take the row from under the reader: it stays, and the
    // failure shows on it.
    await waitFor(() => expect(within(card).getByRole("alert")).toBeTruthy());
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(within(card).getByLabelText<HTMLTextAreaElement>("Your answer").value).toBe("JSON");
    act(() => {
      field.focus();
    });

    // Bob answers it meanwhile: the reader is still in the row, so it stays.
    threadB = {
      ...askB,
      answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "YAML.", user: "bob" },
      state: "answered",
    };
    await act(async () => {
      queryClient.setQueryData<InboxRow[]>(["inbox"], [askA]);
      await queryClient.invalidateQueries({ queryKey: ["ask-thread", "ask-b"] });
    });

    const kept = await screen.findByTestId("ask-ask-b");
    expect(kept.closest("[data-inbox-row]")).toBe(row);
    // The answer is Markdown (`MarkdownBody`), empty until the lazy Markdown engine loads.
    expect(await within(kept).findByText("YAML.")).toBeTruthy();
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an ask card offers backlinks only when the batched count says it has some", async () => {
  const user = userEvent.setup();
  const cited = issueAsk({ id: "ask-cited", referenced_by_count: 2 });
  const uncited = issueAsk({ id: "ask-uncited", referenced_by_count: 0 });
  const rows = [cited, uncited];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/", { pane: false });

  try {
    const citedCard = await screen.findByTestId("ask-ask-cited");
    const uncitedCard = screen.getByTestId("ask-ask-uncited");
    expect(within(citedCard).getByRole("button", { name: "Referenced by (2)" })).toBeTruthy();
    expect(within(uncitedCard).queryByText(/Referenced by/)).not.toBeInTheDocument();
    // The count came with the list: no card fetches the graph until the reader opens one.
    await waitFor(() => expect(mocks.getReferences).toHaveBeenCalledTimes(0));

    await user.click(within(citedCard).getByRole("button", { name: "Referenced by (2)" }));
    await waitFor(() => expect(mocks.getReferences).toHaveBeenCalledTimes(1));
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an unavailable backlink list stays quiet beside an ask card", async () => {
  const user = userEvent.setup();
  const row = issueAsk({ id: "ask-backlink", referenced_by_count: 1 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([row]);
  const getAsk = mockAskReads([row]);
  mocks.getReferences.mockRejectedValue(new Error("offline"));
  const { unmount } = renderInbox("/", { pane: false });

  try {
    const card = await screen.findByTestId("ask-ask-backlink");
    await user.click(within(card).getByRole("button", { name: "Referenced by (1)" }));
    expect(await within(card).findByText("Referenced by unavailable.")).toBeTruthy();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(within(card).getByRole("button", { name: "Retry" })).toBeTruthy();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

/** Who the filter's popover lists: `GET /users`, read on its first open. */
function mockPeople() {
  return spyOn(api, "listUsers").mockResolvedValue([{ login: "alice" }, { login: "bob" }]);
}

/** The bar's one **Filter** button, which reveals the five fields it opens. The caller hands its
 *  own user: this file's rows read where the pointer rests, and a user of this helper's own would
 *  leave it somewhere the test does not know about. */
async function openFilterFields(user: UserEvent): Promise<void> {
  const filter = screen.getByRole("button", { name: "Filter" });
  if (filter.getAttribute("aria-expanded") !== "true") await user.click(filter);
}

async function filterTrigger(user: UserEvent): Promise<HTMLElement> {
  await openFilterFields(user);
  return screen.getByRole("button", { name: "Filter by assignee" });
}

/** Opens the assignee filter if it is shut and toggles one of its rows. The popover is portalled
 *  onto the body, so its options are reached from the screen rather than from the list, and from
 *  its own listbox rather than from the screen: every open ask's card carries a people picker of
 *  its own (the hand-on control), whose options name the same people. */
async function toggleAssignee(user: UserEvent, option: RegExp) {
  const trigger = await filterTrigger(user);
  if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
  const listbox = await screen.findByRole("listbox", { name: "Assignee options" });
  await user.click(await within(listbox).findByRole("option", { name: option }));
}

const ROW_HEIGHT = 200;

/** A fixed geometry happy-dom lacks: rows stacked in DOM order, ROW_HEIGHT each, so a row that
 *  changes place in the list changes its measured top and the ViewportAnchor would scroll after
 *  it; `scrollBy` records whether it did. */
function stackRows() {
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const all = [...document.querySelectorAll("[data-inbox-row]")];
    const index = all.indexOf(this);
    const top = index === -1 ? 0 : index * ROW_HEIGHT;
    const height = index === -1 ? all.length * ROW_HEIGHT : ROW_HEIGHT;
    return {
      bottom: top + height,
      height,
      left: 0,
      right: 800,
      toJSON: () => ({}),
      top,
      width: 800,
      x: 0,
      y: top,
    };
  });
  const scrollBy = spyOn(window, "scrollBy").mockImplementation(() => {});
  return {
    restore: () => {
      rect.mockRestore();
      scrollBy.mockRestore();
    },
    scrollBy,
  };
}

/** One listed row by its ask id, for the controls that sit on it. */
function rowOf(askId: string): HTMLElement {
  const row = screen.getByTestId(`ask-${askId}`).closest<HTMLElement>("[data-inbox-row]");
  if (row === null) throw new Error(`${askId} row missing`);
  return row;
}

/** The reader, the other person, the issue nobody holds and a document question - every side of
 *  the assignee filter in one list. Neither of the last two names anybody of its own, so both
 *  reach their project's default assignee, as the server resolves them. */
function filterRows(): InboxRow[] {
  return [
    issueAsk({ id: "ask-mine" }),
    issueAsk({
      id: "ask-bob",
      issue: { assignee: "bob", key: "CORE-2", title: "Bob's issue" },
      issue_key: "CORE-2",
      question: "Bob's question?",
    }),
    issueAsk({
      id: "ask-orphan",
      issue: { assignee: null, key: "CORE-3", title: "Nobody's issue" },
      issue_key: "CORE-3",
      question: "Orphan question?",
    }),
    artifactAsk(),
  ];
}

test("an address without ?assignee= lists the reader's own questions alone, under no view switch", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on");
  try {
    await screen.findByText("Which approach?");
    expect(rowIds()).toEqual(["ask-mine"]);
    expect(headings()).toEqual(["Waiting on you (1)"]);
    expect((await filterTrigger(user)).textContent).toBe("Assignee · you");
    // The Mine/Everyone switch is gone; the filter is the only way to change who the list is for.
    expect(screen.queryByRole("button", { name: "Mine" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Everyone" })).not.toBeInTheDocument();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("picking another person lists their questions at ?assignee=<email>, under Waiting on a person", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const { unmount } = renderInbox("/?group=waiting-on");
  try {
    await screen.findByText("Which approach?");
    // The reader's own list is the one band that can say "you".
    expect(headings()).toEqual(["Waiting on you (1)"]);

    await toggleAssignee(user, /bob/);
    await toggleAssignee(user, /alice/);

    await screen.findByText("Bob's question?");
    expect(screen.getByTestId("location").textContent).toBe("/?assignee=bob&group=waiting-on");
    expect(rowIds()).toEqual(["ask-bob"]);
    expect(headings()).toEqual(["Waiting on a person (1)"]);
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("?assignee=everyone lists every open question, the document ones included", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?assignee=everyone");
  try {
    await screen.findByText("Bob's question?");
    // Which rows, not their order: the order is the reader's own Sort by (newest first here).
    expect([...rowIds()].sort()).toEqual(["ask-1", "ask-bob", "ask-mine", "ask-orphan"]);
    expect((await filterTrigger(user)).textContent).toBe("Assignee · everyone");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("?assignee=unassigned lists nothing, and the two rows nobody was handed are their project's", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const unheld = renderInbox("/?assignee=unassigned");
  try {
    // Every question reaches somebody - the person it was handed to, its issue's assignee, else
    // its project's default - so the filter for what nobody holds keeps no row at all.
    expect(await screen.findByText("Nothing matches this filter")).toBeTruthy();
    expect(rowIds()).toEqual([]);
    expect((await filterTrigger(user)).textContent).toBe("Assignee · Unassigned");
  } finally {
    unheld.unmount();
  }

  // The same two rows under the person their project names: neither is missing, both are hers.
  const theirs = renderInbox(`/?assignee=${FIXTURE_PROJECT_DEFAULT}`);
  try {
    await screen.findByText("Orphan question?");
    expect([...rowIds()].sort()).toEqual(["ask-1", "ask-orphan"]);
    // Nobody is left to take either: the issue's question is already held.
    expect(screen.queryByRole("button", { name: /Assign .* to me/ })).not.toBeInTheDocument();
  } finally {
    theirs.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an address naming somebody who has never signed in lists nothing and refuses nothing", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?assignee=zoe@example.com");
  try {
    expect(await screen.findByText("Nothing matches this filter")).toBeTruthy();
    expect(rowIds()).toEqual([]);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    // A filter read from the address says what it is filtering by, listed person or not.
    expect((await filterTrigger(user)).textContent).toBe("Assignee · zoe@example.com");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an empty list speaks for whoever it was for: nothing needs you, or nothing needs anyone", async () => {
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(
    rows.filter((row) => row.id !== "ask-mine")
  );
  const getAsk = mockAskReads(rows);
  const own = renderInbox();
  try {
    expect(await screen.findByText("Nothing needs you")).toBeTruthy();
  } finally {
    own.unmount();
  }
  getInbox.mockResolvedValue([]);
  const cleared = renderInbox("/?assignee=everyone");
  try {
    expect(await screen.findByText("Nothing needs anyone")).toBeTruthy();
  } finally {
    cleared.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a filter change replaces the history entry instead of piling one up per pick", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const { unmount } = renderInbox(["/agents", "/"]);
  try {
    await screen.findByText("Which approach?");
    await toggleAssignee(user, /bob/);
    await waitFor(() =>
      expect(screen.getByTestId("location").textContent).toBe("/?assignee=alice&assignee=bob")
    );

    await user.click(screen.getByRole("button", { name: "History back" }));
    // Back leaves the Inbox altogether: the pick replaced the entry it was made on.
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe("/agents"));
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a caller supplying onFilterChange (the Inbox drawer) keeps the filter local: the address is untouched", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const changes: InboxRoute[] = [];
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <RouteProbe />
        <Inbox
          filter={{}}
          keymapScope={DIALOG_SCOPE}
          onFilterChange={(next) => changes.push(next)}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByText("Which approach?");
    await toggleAssignee(user, /bob/);
    expect(changes).toEqual([{ assignees: ["alice", "bob"] }]);
    expect(screen.getByTestId("location").textContent).toBe("/");
    // The caller owns the filter, so the page it is embedded on lists what it lists.
    expect(screen.queryByText("Bob's question?")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Assign to me PATCHes the viewer's lowercase login and keeps its row until the save lands", async () => {
  const user = userEvent.setup();
  // A row the server resolved nobody for, which is what the Unassigned filter and "Assign to
  // me" are written against: every project names a default assignee now, so this is a row an
  // older server answers, and the control's own behaviour is what this reads.
  const orphan = issueAsk(
    {
      id: "ask-orphan",
      issue: { assignee: null, key: "CORE-3", title: "Nobody's issue" },
      issue_key: "CORE-3",
      question: "Orphan question?",
    },
    null
  );
  const rows = [orphan];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=unassigned", { pane: false });
  try {
    await screen.findByText("Orphan question?");
    await user.click(screen.getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    // The optimistic assignment takes the row out of this filter at once; the live write keeps
    // it on screen, so `Assigning…` is shown by the control the reader clicked.
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Assign CORE-3 to me" }).textContent).toBe(
        "Assigning…"
      )
    );
    expect(rowIds()).toEqual(["ask-orphan"]);
    // Once the server has recorded it, the refetched inbox carries the new assignee, and with
    // it the person the row waits on (`coalesce(a.asked_of, i.assignee, p.default_assignee)`,
    // which the server resolves).
    getInbox.mockResolvedValue([
      {
        ...orphan,
        issue: { assignee: "alice", key: "CORE-3", title: "Nobody's issue" },
        waiting_on_person: "alice",
      },
    ]);
    await act(async () => {
      save.resolve(narrowIssueOf(orphan, "alice"));
      await save.promise;
    });
    // Nobody's no longer, the row leaves this filter once the save settles and the refetch
    // lands.
    await waitFor(() => expect(rowIds()).toEqual([]));
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a refused Assign to me keeps its row under the Unassigned filter, with the reason and a working Retry", async () => {
  const user = userEvent.setup();
  const orphan = issueAsk(
    {
      id: "ask-orphan",
      issue: { assignee: null, key: "CORE-3", title: "Nobody's issue" },
      issue_key: "CORE-3",
      question: "Orphan question?",
    },
    null
  );
  const rows = [orphan];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const firstSave = Promise.withResolvers<Issue>();
  let attempts = 0;
  const patchIssue = answerIssuePatches().mockImplementation(async () => {
    attempts += 1;
    return attempts === 1 ? firstSave.promise : narrowIssueOf(orphan, "alice");
  });
  const { unmount } = renderInbox("/?assignee=unassigned", { pane: false });
  try {
    await screen.findByText("Orphan question?");
    await user.click(screen.getByRole("button", { name: "Assign CORE-3 to me" }));
    // Assigned optimistically, the row matches nothing this filter lists - and stays.
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Assign CORE-3 to me" }).textContent).toBe(
        "Assigning…"
      )
    );
    expect(rowIds()).toEqual(["ask-orphan"]);

    await act(async () => {
      firstSave.reject(
        new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-3 is closed; reopen it first" })
      );
      await firstSave.promise.catch(() => undefined);
    });
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("CORE-3 is closed; reopen it first");
    expect(rowIds()).toEqual(["ask-orphan"]);

    getInbox.mockResolvedValue([
      {
        ...orphan,
        issue: { assignee: "alice", key: "CORE-3", title: "Nobody's issue" },
        waiting_on_person: "alice",
      },
    ]);
    await user.click(within(alert).getByRole("button", { name: /Retry/ }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(rowIds()).toEqual([]));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

// The hand-on's optimistic `waiting_on_person` takes the row out of the reader's own list as
// the write starts, which would unmount the card holding the control: the card registers its
// write with the list through the context the list provides (`hand-on-live.ts`), so the
// refusal is shown where the reader pressed, by the instance that wrote, rather than lost to a
// remount.
test("a refused hand-on keeps its row in the reader's own list, with the reason and a working Retry", async () => {
  const user = userEvent.setup();
  // Handed to alice on an issue bob holds, so the row is alice's and handing it back to bob
  // takes it out of her list.
  const mine = issueAsk({
    asked_of: "alice",
    id: "ask-mine",
    issue: { assignee: "bob", key: "CORE-4", title: "Bob's issue" },
    issue_key: "CORE-4",
    question: "Hand this on?",
  });
  const rows = [mine];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const people = mockPeople();
  const firstHandOn = Promise.withResolvers<InboxRow>();
  let attempts = 0;
  const handedBack = { ...mine, asked_of: null, waiting_on_person: "bob" };
  const handAskTo = spyOn(api, "handAskTo").mockImplementation(async () => {
    attempts += 1;
    return attempts === 1 ? firstHandOn.promise : handedBack;
  });
  const { unmount } = renderInbox("/", { pane: false });
  try {
    await screen.findByText("Hand this on?");
    await user.selectOptions(
      within(rowOf("ask-mine")).getByLabelText("Hand this question to"),
      "bob"
    );
    await waitFor(() => expect(handAskTo).toHaveBeenCalledWith("ask-mine", "bob", keyedAttempt));
    // Handed on optimistically, the row waits on somebody else - and stays.
    await waitFor(() => expect(screen.getByText("Handing on…")).toBeTruthy());
    expect(rowIds()).toEqual(["ask-mine"]);

    await act(async () => {
      firstHandOn.reject(
        new ApiError(409, {
          code: "ASK_NOT_OPEN",
          error: "only open asks may be handed to another person",
        })
      );
      await firstHandOn.promise.catch(() => undefined);
    });
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("only open asks may be handed to another person");
    expect(rowIds()).toEqual(["ask-mine"]);

    // The card's own Retry writes again; the row leaves once the server takes it and the
    // refetched inbox says bob waits on it.
    getInbox.mockResolvedValue([handedBack]);
    await user.click(within(alert).getByRole("button", { name: /Retry/ }));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(rowIds()).toEqual([]));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    unmount();
    handAskTo.mockRestore();
    people.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a sibling ask of the same issue leaving the list does not drop an in-flight Assign to me: its refusal still shows", async () => {
  const user = userEvent.setup();
  // Two rows the server resolved nobody for, which is what "Assign to me" is written against.
  const askA = issueAsk(
    {
      id: "ask-a",
      issue: { assignee: null, key: "CORE-3", title: "Nobody's issue" },
      issue_key: "CORE-3",
      question: "Question A?",
    },
    null
  );
  const askB = issueAsk(
    {
      id: "ask-b",
      issue: { assignee: null, key: "CORE-3", title: "Nobody's issue" },
      issue_key: "CORE-3",
      question: "Question B?",
    },
    null
  );
  const rows = [askA, askB];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { queryClient, unmount } = renderInbox("/?assignee=everyone", { pane: false });
  try {
    await screen.findByText("Question A?");
    const rowA = () => screen.getByTestId("ask-ask-a").closest<HTMLElement>("[data-inbox-row]");
    await user.click(
      within(rowA() as HTMLElement).getByRole("button", { name: "Assign CORE-3 to me" })
    );
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    // Both rows are the viewer's optimistically, so B loses its own control; A's write is live.
    await waitFor(() =>
      expect(
        within(rowA() as HTMLElement).getByRole("button", { name: "Assign CORE-3 to me" })
          .textContent
      ).toBe("Assigning…")
    );
    expect(
      within(rowOf("ask-b")).queryByRole("button", { name: /Assign .* to me/ })
    ).not.toBeInTheDocument();

    // B is answered elsewhere and leaves the list while A's save is still in flight.
    act(() => {
      queryClient.setQueriesData<InboxRow[]>({ queryKey: ["inbox"] }, (current) =>
        current?.filter((row) => row.id !== "ask-b")
      );
    });
    await waitFor(() => expect(screen.queryByText("Question B?")).not.toBeInTheDocument());
    expect(
      within(rowA() as HTMLElement).getByRole("button", { name: "Assign CORE-3 to me" })
    ).toBeTruthy();

    // The server refuses: A rolls back, and its own control shows the reason.
    await act(async () => {
      save.reject(
        new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-3 is closed; reopen it first" })
      );
      await save.promise.catch(() => undefined);
    });
    const alert = await within(rowA() as HTMLElement).findByRole("alert");
    expect(alert).toHaveTextContent("CORE-3 is closed; reopen it first");
    expect(rowIds()).toContain("ask-a");
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Blocked on you counts the reader's own questions, and does not move when the filter widens", async () => {
  const mine = issueAsk({ id: "ask-mine" });
  const bobs = issueAsk({
    id: "ask-bob",
    issue: { assignee: "bob", key: "CORE-2", title: "Bob's issue" },
    issue_key: "CORE-2",
    question: "Bob's question?",
  });
  // Nobody is named on this issue, so its question reaches the project's default assignee.
  const orphan = issueAsk({
    id: "ask-orphan",
    issue: { assignee: null, key: "CORE-3", title: "Nobody's issue" },
    issue_key: "CORE-3",
    question: "Orphan question?",
  });
  const rows = [mine, bobs, orphan];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const own = renderInbox();
  try {
    await screen.findByText("Which approach?");
    expect(rowIds()).toEqual(["ask-mine"]);
    // One question of the three is on the reader's own issue; the banner counts that one.
    expect(screen.getByText(/Blocked on you: 1 item/)).toBeTruthy();
  } finally {
    own.unmount();
  }
  const everyone = renderInbox("/?assignee=everyone");
  try {
    await screen.findByText("Bob's question?");
    expect([...rowIds()].sort()).toEqual(["ask-bob", "ask-mine", "ask-orphan"]);
    // The list widened; what waits on the reader did not, so the banner says the same thing.
    expect(screen.getByText(/Blocked on you: 1 item/)).toBeTruthy();
  } finally {
    everyone.unmount();
  }
  const narrowed = renderInbox(`/?assignee=${FIXTURE_PROJECT_DEFAULT}`);
  try {
    await screen.findByText("Orphan question?");
    expect(screen.getByText(/Blocked on you: 1 item/)).toBeTruthy();
  } finally {
    narrowed.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Snooze folds a row into Later until the reader un-snoozes it", async () => {
  const user = userEvent.setup();
  const askA = issueAsk({ id: "ask-a" });
  const askB = issueAsk({
    id: "ask-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    question: "Which format?",
  });
  // The server's answer moves with the writes, so the refetch each write triggers returns what
  // the server would now hold rather than resurrecting the pre-snooze list.
  let served: InboxRow[] = [askA, askB];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const unsnoozeAsk = spyOn(api, "unsnoozeAsk").mockImplementation(async (id) => {
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: null } : row));
  });
  const getAsk = mockAskReads([askA, askB]);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which format?");
    expect(headings()).toEqual(["Waiting on you (2)"]);
    expect(screen.getByText(/Blocked on you: 2 items/)).toBeTruthy();

    const row = screen.getByTestId("ask-ask-b").closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-b row missing");
    // The moment the reader picks is held still, so the snooze the pick writes is a moment the
    // row can name: 09:00 the next morning in the reader's own timezone. Held until the row
    // ends, so every reading of the clock the fold makes is that same moment.
    const picked = new Date();
    setSystemTime(picked);
    await user.selectOptions(
      within(row).getByLabelText("Snooze CORE-2: Which format?"),
      "tomorrow"
    );

    // Folded by default: the row leaves the list, and the band's count says where it went.
    await waitFor(() => expect(headings()).toEqual(["Waiting on you (1)", "Later (1)"]));
    expect(rowIds()).toEqual(["ask-a"]);
    expect(screen.getByText(/Blocked on you: 1 item/)).toBeTruthy();
    expect(snoozeAsk).toHaveBeenCalledTimes(1);
    const [, body] = snoozeAsk.mock.calls[0] ?? [];
    const nextMorning = new Date(picked);
    nextMorning.setDate(nextMorning.getDate() + 1);
    nextMorning.setHours(9, 0, 0, 0);
    expect(body?.snoozed_until).toBe(nextMorning.toISOString());

    await user.click(screen.getByRole("button", { name: /^Later \(1\)/ }));
    const later = screen.getByTestId("ask-ask-b").closest<HTMLElement>("[data-inbox-row]");
    expect(later?.getAttribute("data-inbox-section")).toBe("later");

    await user.click(
      within(later as HTMLElement).getByRole("button", { name: "Un-snooze CORE-2: Which format?" })
    );
    await waitFor(() => expect(headings()).toEqual(["Waiting on you (2)"]));
    expect(unsnoozeAsk).toHaveBeenCalledWith("ask-b", keyedAttempt);
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(screen.getByText(/Blocked on you: 2 items/)).toBeTruthy();
  } finally {
    setSystemTime();
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
    unsnoozeAsk.mockRestore();
  }
});

test("an agent's reply on a snoozed row leaves it in Later and off Waiting on you", async () => {
  const user = userEvent.setup();
  const snoozed = issueAsk({
    id: "ask-snoozed",
    question: "Which format?",
    snoozed_until: soon(),
    waiting_on: "agent",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([snoozed]);
  const getAsk = mockAskReads([snoozed]);
  const { queryClient, unmount } = renderInbox("/", { pane: false });
  try {
    await waitFor(() => expect(headings()).toEqual(["Later (1)"]));
    expect(rowIds()).toEqual([]);

    // The agent answers: the turn is the reader's again and the row carries the agent's reply -
    // exactly the change that could pull a deferred ask back onto the list.
    act(() => {
      queryClient.setQueryData<InboxRow[]>(
        ["inbox"],
        [
          {
            ...snoozed,
            last_reply: {
              author: { id: "session-1", kind: "session" },
              created_at: "2026-09-11T01:00:00Z",
            },
            waiting_on: "human",
          },
        ]
      );
    });

    expect(headings()).toEqual(["Later (1)"]);
    expect(screen.queryByText("Waiting on you")).not.toBeInTheDocument();
    expect(screen.queryByText(/Blocked on you/)).not.toBeInTheDocument();
    expect(rowIds()).toEqual([]);

    // Opening the band shows it there, still deferred, with its return time.
    await user.click(screen.getByRole("button", { name: /^Later \(1\)/ }));
    const row = await screen.findByTestId("ask-ask-snoozed");
    expect(row.closest("[data-inbox-section]")?.getAttribute("data-inbox-section")).toBe("later");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a snooze whose moment has passed is an ordinary row again", async () => {
  const lapsed = issueAsk({
    id: "ask-lapsed",
    question: "Which format?",
    snoozed_until: "2020-01-01T00:00:00.000Z",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([lapsed]);
  const getAsk = mockAskReads([lapsed]);
  const { unmount } = renderInbox("/?group=waiting-on");
  try {
    await screen.findByText("Which format?");
    expect(headings()).toEqual(["Waiting on you (1)"]);
    expect(rowIds()).toEqual(["ask-lapsed"]);
    expect(screen.getByText(/Blocked on you: 1 item/)).toBeTruthy();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a snooze still saving says Snoozing…, not Un-snoozing…, in the band it has moved to", async () => {
  const user = userEvent.setup();
  const row = issueAsk({ id: "ask-b", question: "Which format?" });
  let served: InboxRow[] = [row];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  // Held open, so the render under test is the one while the write is in flight.
  let settle: (() => void) | undefined;
  const snoozeAsk = answerAskSnoozes().mockImplementation(
    (id, { snoozed_until: until }) =>
      new Promise((resolve) => {
        settle = () => {
          served = served.map((each) =>
            each.id === id ? { ...each, snoozed_until: until } : each
          );
          resolve({ snoozed_until: until });
        };
      })
  );
  const getAsk = mockAskReads([row]);
  const { unmount } = renderInbox("/", { pane: false });
  try {
    await screen.findByText("Which format?");
    await user.selectOptions(screen.getByLabelText("Snooze CORE-1: Which format?"), "tomorrow");

    // The optimistic update has already put the row in Later, which is right - it is where the
    // snooze is going - but the label must say what the reader did, not where the row landed.
    await waitFor(() => expect(headings()).toEqual(["Later (1)"]));
    await user.click(screen.getByRole("button", { name: /^Later \(1\)/ }));
    expect(screen.getByText("Snoozing…")).toBeTruthy();
    expect(screen.queryByText("Un-snoozing…")).not.toBeInTheDocument();
    // The optimistic return time is shown beside it; that is the snooze being saved.
    expect(document.querySelector("[data-inbox-snoozed-until]")).toBeTruthy();

    // Once it settles the row reports its state again, not the last thing done to it.
    await act(async () => {
      settle?.();
      await Promise.resolve();
    });
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Un-snooze CORE-1: Which format?" }).textContent
      ).toBe("Un-snooze")
    );
    expect(screen.queryByText("Snoozing…")).not.toBeInTheDocument();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a refused snooze rolls the row back and says why, where the reader can still see it", async () => {
  const user = userEvent.setup();
  const row = issueAsk({ id: "ask-b", question: "Which format?" });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([row]);
  const snoozeAsk = answerAskSnoozes().mockRejectedValue(
    new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until must be in the future" })
  );
  const getAsk = mockAskReads([row]);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which format?");
    await user.selectOptions(screen.getByLabelText("Snooze CORE-1: Which format?"), "tomorrow");

    // The row comes back to the band it was in, and the reason comes with it - the control is
    // kept mounted through the fold, so the refusal is not thrown away with the row.
    await waitFor(() => expect(headings()).toEqual(["Waiting on you (1)"]));
    expect(rowIds()).toEqual(["ask-b"]);
    expect(screen.getByText("snoozed_until must be in the future")).toBeTruthy();
    expect(screen.getByText(/Blocked on you: 1 item/)).toBeTruthy();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

// A snooze is a `PUT` of the row's moment. One the reader stopped may have been saved, so the row
// neither says it failed nor shows the stopped write's own words, which are a composer's and
// speak of a message: it says what its Retry does with the snooze.
test("a snooze the reader stopped says what Retry does, not a message's words", async () => {
  const row = issueAsk({ id: "ask-b", question: "Which format?" });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([row]);
  const snoozeAsk = answerAskSnoozes().mockRejectedValue(
    new NetworkError("/api/v1/me/asks/ask-b/snooze", new TypeError("Failed to fetch"))
  );
  const getAsk = mockAskReads([row]);
  const { queryClient, unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which format?");
    jest.useFakeTimers();
    await userOnFakeClock().selectOptions(
      screen.getByLabelText("Snooze CORE-1: Which format?"),
      "tomorrow"
    );
    await stopTheLateWrite(queryClient);

    // The alert's paragraph, without its Retry button's name.
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the snooze", "saved", {
        method: "PUT",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

// A press carries every value its Retry sends, the ask it is of among them: a Retry of a snooze
// the reader stopped is of that press's ask under that press's key, whichever ask the control is
// drawn for by then. The case draws one control for one ask and then for another, which is where
// the two differ.
test("a snooze's Retry is of the ask its press was of, whichever ask the control draws by then", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const snoozeAsk = answerAskSnoozes().mockRejectedValue(
    new NetworkError("/api/v1/me/asks/ask-a/snooze", new TypeError("Failed to fetch"))
  );
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const onLive = () => {};
  const drawn = (askId: string) => (
    <QueryClientProvider client={queryClient}>
      <SnoozeControl askId={askId} label={askId} onLive={onLive} snoozedUntil={null} />
    </QueryClientProvider>
  );
  const view = render(drawn("ask-a"));
  try {
    await user.selectOptions(screen.getByLabelText("Snooze ask-a"), "tomorrow");
    await stopTheLateWrite(queryClient);
    const stoppedKey = snoozeAsk.mock.calls[0]?.[2]?.key;
    const stopped = snoozeAsk.mock.calls.length;

    view.rerender(drawn("ask-b"));
    snoozeAsk.mockImplementation(async (_id, { snoozed_until }) => ({ snoozed_until }));
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(1_000);

    expect(snoozeAsk).toHaveBeenCalledTimes(stopped + 1);
    const again = snoozeAsk.mock.calls.at(-1);
    expect(again?.[0]).toBe("ask-a");
    expect(again?.[2]?.key).toBe(stoppedKey);
  } finally {
    realClock();
    view.unmount();
    snoozeAsk.mockRestore();
  }
});

// The row a live snooze asks the Inbox to hold is its press's ask too: drawn for another ask
// while the snooze of the first is out, the control keeps the first ask's row held, holds no row
// for the ask it shows, and lets the first go once Dispatch answers.
test("a snooze out when the control is drawn for another ask holds the row of the ask it was pressed on", async () => {
  const user = userEvent.setup();
  const landing = Promise.withResolvers<{ snoozed_until: string }>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(() => landing.promise);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const liveness: [string, boolean][] = [];
  const onLive = (askId: string, live: boolean) => {
    liveness.push([askId, live]);
  };
  const drawn = (askId: string) => (
    <QueryClientProvider client={queryClient}>
      <SnoozeControl askId={askId} label={askId} onLive={onLive} snoozedUntil={null} />
    </QueryClientProvider>
  );
  const view = render(drawn("ask-a"));
  try {
    await user.selectOptions(screen.getByLabelText("Snooze ask-a"), "tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    expect(liveness).toEqual([["ask-a", true]]);

    view.rerender(drawn("ask-b"));
    expect(liveness).toEqual([["ask-a", true]]);

    landing.resolve({ snoozed_until: "2026-11-17T09:00:00Z" });
    await waitFor(() => expect(liveness.length).toBe(2));
    expect(liveness).toEqual([
      ["ask-a", true],
      ["ask-a", false],
    ]);
  } finally {
    view.unmount();
    snoozeAsk.mockRestore();
  }
});

// ----------------------------------------------------------------------------------------
// The reading column (INFRA-575). Every test above this line runs at happy-dom's own 1024 px,
// and those that drive a card in its row draw the list of cards, the one screen that draws cards,
// since the page reads one row at a time at every width. Two ways:
//
// - `renderInbox`'s `pane: false` mounts the list as the Peek drawer does (its own filter,
//   `onFilterChange` and the dialog's key scope): every row that writes a filter or presses a key
//   goes this way.
// - Ten rows render `<Inbox pane={false} />` in a router of their own. They only read a starting
//   filter from the address: they write no filter and press no key, so the drawer's props would
//   change nothing they check.
//
// The tests below widen the window to the column; the reading view below its width is
// `Inbox.reading-view.test.tsx`'s.
// ----------------------------------------------------------------------------------------

/** happy-dom answers `matchMedia` from the dimensions of its window. */
function setInboxViewport(size: { width: number; height?: number }): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number; height?: number }): void };
    innerWidth: number;
  };
  const was = { height: window.innerHeight, width: window_.innerWidth };
  window_.happyDOM.setViewport(size);
  return () => window_.happyDOM.setViewport(was);
}

/** The reading column is drawn from 1280 px. */
function widenToReadingPane(): () => void {
  return setInboxViewport({ width: 1440 });
}

test("from 1280 px the Inbox is two columns: short rows in the list, the question in the pane", async () => {
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "# Which approach?\n\nThe detail.");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  const rows = [first, second];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    const list = await screen.findByTestId("inbox-list");
    const pane = await screen.findByTestId("inbox-pane");
    // The pane is the column to the right of the list: one row, the list first.
    expect(list.parentElement).toBe(pane.parentElement?.parentElement ?? null);
    expect(list.compareDocumentPosition(pane) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // The card is the pane's, never the row's; the row is the question drawn by the one
    // renderer on one line - the heading's words and the detail after them, clamped by CSS,
    // with no syntax left and no stripper of its own - beside its kind and its age.
    expect(within(list).queryByTestId("ask-ask-a")).not.toBeInTheDocument();
    expect(within(pane).getByTestId("ask-ask-a")).toBeTruthy();
    const row = shortRow("ask-a");
    expect(within(row).getByText("Which approach? The detail.")).toBeTruthy();
    expect(within(row).getByRole("img", { name: "Question" })).toBeTruthy();
    expect(within(row).getByText("CORE-1")).toBeTruthy();
    expect(row.querySelector("time")?.getAttribute("datetime")).toBe(first.created_at);
    // The first row is selected when the Inbox opens, and the address says so.
    expect(selectedIds()).toEqual(["ask-a"]);
    expect(address()).toBe("/?item=ask-a");
    expect(shortRow("ask-b").getAttribute("data-inbox-selected")).toBeNull();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

/** How tall each short row is in the case below, and how tall the list column's view is. */
const SHORT_ROW_HEIGHT = 100;
const LIST_VIEW_HEIGHT = 600;

// Beside the reading column the list scrolls in itself (`inbox-list`), and its anchor leaves the
// box's own scroll anchoring on. The pointer rests on the row at the foot of the list's view, and
// the reader scrolls the list up until that row lies wholly below the view. A refetch then grows a
// row in view by a line. The anchor keeps the row the pointer rests on wherever the scroll left
// it: that row stays where it was, below the view, and the rows above the growth move up by as
// much. Keeping the first row in view in its stead moved nothing in view. happy-dom lays nothing
// out, so the case stacks the rows itself, each SHORT_ROW_HEIGHT tall and twice that once its
// question runs on to a second line, from the list's top moved up by the list's own scroll.
test("a row the pointer rests on keeps its place after a scroll leaves it below the list's view, and a row in view that grows moves the rows above it", async () => {
  const narrow = widenToReadingPane();
  const longer = "Which approach, now that the question runs on to a second line?";
  const rows = Array.from({ length: 10 }, (_, index) =>
    inboxIssue(`ask-${index + 1}`, `CORE-${index + 1}`, `Question ${index + 1}?`)
  );
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const boxAt = (top: number, height: number) =>
    ({
      bottom: top + height,
      height,
      left: 0,
      right: 800,
      toJSON: () => ({}),
      top,
      width: 800,
      x: 0,
      y: top,
    }) as DOMRect;
  /** The list's rows stacked one under another in `list`, and the height they stack to. */
  const stacked = (list: HTMLElement) => {
    const drawn = new Map<Element, DOMRect>();
    let top = -list.scrollTop;
    for (const row of list.querySelectorAll("[data-inbox-row]")) {
      const height = row.textContent?.includes(longer) ? 2 * SHORT_ROW_HEIGHT : SHORT_ROW_HEIGHT;
      drawn.set(row, boxAt(top, height));
      top += height;
    }
    return { drawn, height: top + list.scrollTop };
  };
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const list = document.querySelector<HTMLElement>('[data-testid="inbox-list"]');
    if (list === null) return boxAt(0, 0);
    if (this === list) return boxAt(0, LIST_VIEW_HEIGHT);
    const { drawn, height } = stacked(list);
    return drawn.get(this) ?? boxAt(-list.scrollTop, height);
  });
  const { queryClient, unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toHaveLength(rows.length));
    const list = screen.getByTestId("inbox-list");
    Object.defineProperty(list, "clientHeight", { configurable: true, value: LIST_VIEW_HEIGHT });
    Object.defineProperty(list, "scrollHeight", {
      configurable: true,
      get: () => stacked(list).height,
    });
    /** The reader scrolling the list to `top`, and the list's scroll event, which happy-dom does
     *  not raise for a change of `scrollTop`. */
    const scrollListTo = (top: number) =>
      act(() => {
        list.scrollTop = top;
        list.dispatchEvent(new Event("scroll"));
      });
    const topOf = (id: string) => shortRow(id).getBoundingClientRect().top;
    const ids = rowIds();
    const foot = ids.at(-1) ?? "";
    const above = ids[4] ?? "";
    const grows = ids[5] ?? "";
    expect(
      list.contains(document.activeElement),
      "a row holds the focus, so the case proves nothing"
    ).toBe(false);

    // The reader scrolls to the list's end, and the pointer comes to rest on its last row, at the
    // foot of the view.
    scrollListTo(400);
    // user-event's hover cannot set the point the pointer rests at; the row's hold reads this
    // pointerover alone.
    fireEvent.pointerOver(shortRow(foot), { clientX: 400, clientY: 550 });
    expect(topOf(foot)).toBe(500);

    // The reader scrolls the list up by two rows: the pointer's row lies wholly below the view.
    scrollListTo(200);
    expect(topOf(foot)).toBe(LIST_VIEW_HEIGHT + SHORT_ROW_HEIGHT);
    expect(topOf(above)).toBe(200);
    expect(topOf(grows)).toBe(300);

    // A refetch grows the row under `above` by a line.
    getInbox.mockResolvedValue(
      rows.map((row) => (row.id === grows ? { ...row, question: longer } : row))
    );
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(shortRow(grows).textContent).toContain(longer);

    expect(topOf(above), "the rows above the growth stayed where they were in view").toBe(100);
    expect(topOf(foot), "the row the pointer rests on moved").toBe(
      LIST_VIEW_HEIGHT + SHORT_ROW_HEIGHT
    );
    expect(list.scrollTop).toBe(300);
  } finally {
    unmount();
    rect.mockRestore();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

const inheritedP0 = { resolved_priority: 0, priority_from: "ACME-1" } as const;
const childPriority = { ...inheritedP0, priority: null } as const;
const ownP0 = { priority: 0, resolved_priority: 0, priority_from: null } as const;

test("the Inbox ask and Reply tags show P0 and give the source in their name and tooltip", async () => {
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("own-p0", "ACME-1", "Root question", ownP0),
    inboxIssue("child", "ACME-2", "Child question", childPriority),
  ];
  const inheritedReply = replyRow("child-thread", {
    ...inheritedP0,
    issue: { key: "ACME-2", title: "Child issue" },
    project: "ACME",
    ref: "/issues/ACME-2/comments/child-thread",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const threads = holdThreadsRead();
  const { unmount } = renderInbox("/?group=priority&item=own-p0");
  try {
    await threads.land([inheritedReply]);
    await screen.findByText("Root", { exact: true });
    expect(headings(), "Inbox priority band for the own P0, inherited ask and Reply").toContain(
      "P0 (3)"
    );
    for (const id of ["child", "reply:child-thread"]) {
      const tag = within(shortRow(id)).getByTitle("P0, from ACME-1");
      expect(tag, `Inbox ${id} priority tag text`).toHaveTextContent(/^P0$/);
      expect(tag, `Inbox ${id} priority tag accessible name`).toHaveAccessibleName(
        "P0, from ACME-1"
      );
    }
  } finally {
    unmount();
    narrow();
    threads.restore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a resolved-priority issue event moves an Inbox ask to its new priority band", async () => {
  const narrow = widenToReadingPane();
  const child = inboxIssue("child", "ACME-2", "Child question", childPriority);
  const newPriority = { ...childPriority, resolved_priority: 1 } as const;
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([child]);
  const getAsk = mockAskReads([child]);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox("/?group=priority");
  try {
    const list = await screen.findByTestId("inbox-list");
    await within(list).findByText("Child question");
    const before = headings();
    getInbox.mockClear().mockResolvedValue([{ ...child, ...newPriority }]);
    const event: DispatchEvent = {
      type: "issue.updated",
      actor: { id: "alice", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      id: 2,
      issue_key: "ACME-2",
      notify: false,
      payload: {
        ...narrowIssueOf(child, "alice"),
        ...newPriority,
        parent: "ACME-1",
        project: "ACME",
        number: 2,
        labels: [],
        blocked_by: [],
        external_links: [],
        claim: null,
        components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
        created_by: { id: "alice", kind: "user" },
        ancestors: ["ACME-1"],
        changed: ["resolved_priority"],
      },
      project: "ACME",
      seq: 2,
    };
    await act(async () => {
      refreshQueries(queryClient, eventRefreshTargets(event, "alice"));
    });
    await waitFor(() =>
      expect(headings(), "Inbox priority band after the resolved-priority event").toContain(
        "P1 (1)"
      )
    );
    expect(before, "Inbox priority band before the event").toContain("P0 (1)");
    expect(headings(), "Inbox's former priority band after the event").not.toContain("P0 (1)");
    expect(shortRow("child"), "Inbox ask after its issue's priority change").toHaveTextContent(
      "Child question"
    );
    expect(getInbox, "Inbox read prompted by the event").toHaveBeenCalled();
  } finally {
    unmount();
    narrow();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a short row names its kind: a decision block, an approval request, and any other question", async () => {
  const narrow = widenToReadingPane();
  const question = inboxIssue("ask-question", "CORE-1", "Which approach?");
  const decision = inboxIssue("ask-decision", "CORE-2", "Ship behind a flag?", {
    block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
    block_id: "ship_it",
  });
  const approval = inboxIssue("ask-approval", "CORE-3", "Approve spec.md (version 4)?", {
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 4,
      version: 4,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    kind: "approval",
  });
  const rows = [question, decision, approval];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    expect(within(shortRow("ask-question")).getByRole("img", { name: "Question" })).toBeTruthy();
    expect(within(shortRow("ask-decision")).getByRole("img", { name: "Decision" })).toBeTruthy();
    expect(within(shortRow("ask-approval")).getByRole("img", { name: "Approval" })).toBeTruthy();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("?item= selects the row it names, and one the list does not hold falls back to the first", async () => {
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  const rows = [first, second];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const named = renderInbox("/?item=ask-b");

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b");
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
  } finally {
    named.unmount();
  }

  const gone = renderInbox("/?item=ask-answered-elsewhere");
  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    // The address is rewritten to what the Inbox actually shows, so a reload lands there.
    expect(address()).toBe("/?item=ask-a");
  } finally {
    gone.unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("?item= naming a thread row whose read lands after the asks' selects that row, not the first", async () => {
  const narrow = widenToReadingPane();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const listComments = spyOn(api, "listComments").mockResolvedValue([]);
  const threads = holdThreadsRead();
  const { unmount } = renderInbox("/?item=reply:c1");

  try {
    // The asks' read has landed; the threads' read, where the named row is, is still out, so
    // the column takes no row of its own and the address keeps the reader's.
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    expect(selectedIds()).toEqual([]);
    expect(address()).toBe("/?item=reply:c1");

    await threads.land([replyRow("c1")]);
    await waitFor(() => expect(selectedIds()).toEqual(["reply:c1"]));
    expect(address()).toBe("/?item=reply:c1");
  } finally {
    unmount();
    narrow();
    threads.restore();
    listComments.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("?item= naming a thread row whose read lands while a pointer moves over the list keeps that row until the pointer settles, and then selects it", async () => {
  const narrow = widenToReadingPane();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const listComments = spyOn(api, "listComments").mockResolvedValue([]);
  const threads = holdThreadsRead();
  const { unmount } = renderInbox("/?item=reply:c1");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    // A pointer travels over the list as the threads' read lands: the list keeps its rows as they
    // are until the pointer settles (`useMotionHold`), so the named row is not drawn yet, and the
    // column does not take the first row in its place.
    // user-event has no bare pointermove: hover sends a fixed mouse sequence, not the one move
    // this hold arms on.
    fireEvent.pointerMove(shortRow("ask-a"));
    await threads.land([replyRow("c1")]);
    expect(rowIds()).toEqual(["ask-a"]);
    expect(selectedIds()).toEqual([]);
    expect(address()).toBe("/?item=reply:c1");

    // Settled, the list draws the thread row, and the address the reader opened selects it.
    await waitFor(() => expect(selectedIds()).toEqual(["reply:c1"]));
    expect(address()).toBe("/?item=reply:c1");
  } finally {
    unmount();
    narrow();
    threads.restore();
    listComments.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a thread read that answers no rows at all (`rows: null`) still lets the column take its first row", async () => {
  const narrow = widenToReadingPane();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  // The server answers an Inbox with no thread in it with `rows: null` (the schema allows it):
  // the read has landed, and there is nothing for the pointer hold to hand on.
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
    as_of: "2026-10-12T02:00:00Z",
    limit: 0,
    offset: 0,
    rows: null,
    total: 0,
  });
  const { unmount } = renderInbox("/");

  try {
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(address()).toBe("/?item=ask-a");
  } finally {
    unmount();
    narrow();
    listMyReplies.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("?item= naming a row in the folded Later band opens the band and selects it", async () => {
  const narrow = widenToReadingPane();
  const open = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const later = inboxIssue("ask-later", "CORE-2", "Which format?", { snoozed_until: soon() });
  const rows = [open, later];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?item=ask-later");

  try {
    await screen.findByTestId("inbox-pane");
    // A folded band renders no rows at all, so the row being there is the band being open.
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-later"]));
    expect(selectedIds()).toEqual(["ask-later"]);
    expect(screen.getByRole("button", { name: /^Later \(1\)/ })).toHaveAttribute(
      "aria-expanded",
      "true"
    );
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("j and k move the selection down and up the list, the address following each step", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b");
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
    // The selection is state, not focus: nothing in the list took the keyboard.
    expect(document.body).toHaveFocus();

    await user.keyboard("k");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(address()).toBe("/?item=ask-a");
    // The last row has nothing below it, and the first nothing above it.
    await user.keyboard("k");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a click on a row selects it", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b");
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

/** The Inbox on a route of its own, as the app mounts it (`app.tsx`): a link out of the list
 *  unmounts it, so the address a followed link leaves behind is the link's. */
function renderRoutedInbox() {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <RouteProbe />
          <Routes>
            <Route element={<Inbox />} path="/" />
            <Route element={<p>The ask in its issue</p>} path="/issues/:key/asks/:id" />
          </Routes>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { unmount: view.unmount };
}

test("a click on a short row's owner link opens the ask inside its issue, and the row leaves that address alone", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderRoutedInbox();

  try {
    await screen.findByTestId("inbox-pane");
    // The question's own words are the row's: clicking them selects it, so the link followed
    // below is on a row the column is not already showing.
    await user.click(within(shortRow("ask-b")).getByText("Which format?"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b");

    // The owner link opens the ask inside its issue, and the row holding it does not replace
    // that address with the Inbox's own.
    const owner = within(shortRow("ask-a")).getByRole("link", { name: /CORE-1/ });
    expect(owner).toHaveAttribute("href", "/issues/CORE-1/asks/ask-a");
    await user.click(owner);
    expect(address()).toBe("/issues/CORE-1/asks/ask-a");
    expect(screen.queryByTestId("inbox-list")).not.toBeInTheDocument();
    expect(screen.getByText("The ask in its issue")).toBeTruthy();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a short row's checkbox marks the row without selecting it or writing the address", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));

    await user.click(within(shortRow("ask-b")).getByRole("checkbox"));
    await screen.findByText("1 selected");
    expect((within(shortRow("ask-b")).getByRole("checkbox") as HTMLInputElement).checked).toBe(
      true
    );
    // The mark is the checkbox's whole doing: the column is still on the row it was showing.
    expect(selectedIds()).toEqual(["ask-a"]);
    expect(address()).toBe("/?item=ask-a");
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("the reader's own answer takes its row off the list and selects the next one", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const answerAsk = spyOn(api, "answerAsk").mockImplementation(async () => {
    served = [second];
    return {
      ...first,
      answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
      state: "answered",
    };
  });
  const { unmount } = renderInbox();

  try {
    const pane = await screen.findByTestId("inbox-pane");
    // "Ship" is a Markdown label (`MarkdownBody`), unnamed until the lazy Markdown engine loads.
    await user.click(await within(pane).findByRole("radio", { name: "Ship" }));
    await user.click(within(pane).getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b");
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    narrow();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// The answer has no typed draft, so the write and its refusal must stay with the selected card.
// Its row leaves only when the read after a successful answer comes back.
test("an answer the server refuses keeps its question in the column, and a retry that lands moves on", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const refusal = Promise.withResolvers<never>();
  const answerAsk = spyOn(api, "answerAsk").mockImplementation(() => refusal.promise);
  const { unmount } = renderInbox();

  try {
    const pane = await screen.findByTestId("inbox-pane");
    // "Ship" is a Markdown label (`MarkdownBody`), unnamed until the lazy Markdown engine loads.
    await user.click(await within(pane).findByRole("radio", { name: "Ship" }));
    await user.click(within(pane).getByRole("button", { name: "Answer" }));

    // While the write is out, the reader still sees its row and the selected card.
    await within(pane).findByText("Answering…");
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(address()).toBe("/?item=ask-a");
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-a")).toBeTruthy();
    expect(within(screen.getByTestId("inbox-pane")).getByText("Answering…")).toBeTruthy();

    await act(async () => {
      refusal.reject(
        new ApiError(400, {
          code: "ASK_REVISION_REQUIRED",
          error: "expected_edited_at is required",
        })
      );
      await Promise.resolve();
    });

    // The reason and Retry are in the card that wrote; the row and selection are still there.
    const refused = await waitFor(() =>
      within(screen.getByTestId("inbox-pane")).getByRole("alert")
    );
    expect(refused).toHaveTextContent("Could not save your answer.");
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    expect(selectedIds()).toEqual(["ask-a"]);
    expect(address()).toBe("/?item=ask-a");

    // The server records the same answer on the card's own Retry: that is when the row leaves
    // and the next visible row in list order is selected.
    answerAsk.mockImplementation(async () => {
      served = [second];
      return {
        ...first,
        answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
        state: "answered",
      };
    });
    await user.click(
      within(screen.getByTestId("inbox-pane")).getByRole("button", { name: "Retry" })
    );

    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(rowIds()).toEqual(["ask-b"]);
    expect(address()).toBe("/?item=ask-b");
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
    expect(answerAsk).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    narrow();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a selected row the server drops leaves the list at once and the next row is selected", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  const third = inboxIssue("ask-c", "CORE-3", "Which order?");
  let served = [first, second, third];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(served);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    // The middle row, so the next row in list order and the first row are not the same answer.
    await user.keyboard("j");
    expect(selectedIds()).toEqual(["ask-b"]);

    // Someone else answers the selected question while the reader is reading it. They have
    // typed nothing into it, so nothing holds it: a withdrawn question with a live answer form
    // invites an answer the server refuses.
    served = [first, third];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds()).toEqual(["ask-a", "ask-c"]);

    // The selection goes where that row was heading - the next row the reader can see, not the
    // first one - the address follows it, and the column shows that row's question.
    expect(selectedIds()).toEqual(["ask-c"]);
    expect(address()).toBe("/?item=ask-c");
    const pane = screen.getByTestId("inbox-pane");
    expect(within(pane).getByTestId("ask-ask-c")).toBeTruthy();
    expect(within(pane).queryByTestId("ask-ask-b")).not.toBeInTheDocument();

    // An empty list shows no row at all, and no column beside it. The address is left as it
    // was: a list holding nothing answers no `?item=`, since it cannot tell a list that is
    // empty from one still loading or failed.
    served = [];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(rowIds()).toEqual([]));
    expect(selectedIds()).toEqual([]);
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

/** The ask's thread read once an agent has retracted it: what the card draws its closed state
 *  from, whatever the Inbox list still says. */
function retracted(row: InboxRow): AskRead {
  return {
    answers: [],
    ask: {
      ...row,
      resolution: {
        actor: { id: "session-1", kind: "session" },
        at: "2026-09-11T03:00:00Z",
        kind: "retracted",
        reason: "A newer question supersedes this one.",
      },
      state: "resolved",
    },
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

test("a question the reader was answering keeps its text in the column, closed, until they move", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  const typed = "Only on a cold start, and only back to the last lease.";
  let served = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();

  try {
    const pane = await screen.findByTestId("inbox-pane");
    const draft = within(pane).getByLabelText("Your answer");
    await user.clear(draft);
    await user.click(draft);
    await user.paste(typed);

    // The server withdraws the question the reader is answering: it leaves the list like any
    // other dropped row, and its own read says it is closed.
    served = [second];
    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-a"], retracted(first));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds()).toEqual(["ask-b"]);

    // The column keeps the question, shows its closed state in place of the answer form, and
    // keeps what the reader typed where they can read and copy it.
    const kept = within(screen.getByTestId("inbox-pane"));
    expect(kept.getByTestId("ask-resolution-badge").textContent).toBe("Retracted");
    expect(kept.queryByRole("button", { name: "Answer" })).not.toBeInTheDocument();
    expect(document.querySelector("[data-ask-answer]")).toBeNull();
    expect(kept.getByTestId("ask-unsent-answer")).toHaveTextContent(typed);

    // Until the reader selects another row, which shows that row's question and nothing of
    // this one.
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    const after = within(screen.getByTestId("inbox-pane"));
    expect(after.getByTestId("ask-ask-b")).toBeTruthy();
    expect(after.queryByTestId("ask-ask-a")).not.toBeInTheDocument();
    expect(after.queryByTestId("ask-unsent-answer")).not.toBeInTheDocument();

    // The same holds when the row that goes is the last one: an empty list shows no row, and
    // the column is still the reader's text and the question it belongs to.
    const lastTyped = "Two attempts, then the mirror takes over.";
    const lastDraft = after.getByLabelText("Your answer");
    await user.clear(lastDraft);
    await user.click(lastDraft);
    await user.paste(lastTyped);
    served = [];
    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-b"], retracted(second));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(rowIds()).toEqual([]));
    const last = within(screen.getByTestId("inbox-pane"));
    expect(last.getByTestId("ask-resolution-badge").textContent).toBe("Retracted");
    expect(last.getByTestId("ask-unsent-answer")).toHaveTextContent(lastTyped);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

/** Where a question the column holds past its row stood in the list, and where each key goes
 *  from there: the step starts from the place that row held, so `k` never skips the row above
 *  it and `j` never doubles back up the list. A step off either end of the list moves nothing,
 *  exactly as it moves nothing from the row at that end. */
const heldSteps = [
  ["j", "the last row", 2, []],
  ["k", "the last row", 2, ["ask-b"]],
  ["j", "a middle row", 1, ["ask-c"]],
  ["k", "a middle row", 1, ["ask-a"]],
  ["j", "the first row", 0, ["ask-b"]],
  ["k", "the first row", 0, []],
] as const;

test.each(heldSteps)(
  "%s from a question held past %s steps from where that row stood",
  async (key, _place, heldIndex, expected) => {
    const user = userEvent.setup();
    const narrow = widenToReadingPane();
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
      inboxIssue("ask-c", "CORE-3", "Which owner?"),
    ];
    const held = rows[heldIndex];
    let served: InboxRow[] = rows;
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { queryClient, unmount } = renderInbox();

    try {
      await screen.findByTestId("inbox-pane");
      for (let above = 0; above < heldIndex; above += 1) {
        await user.keyboard("j");
        await waitFor(() => expect(selectedIds()).toEqual([rows[above + 1].id]));
      }
      await waitFor(() => expect(selectedIds()).toEqual([held.id]));
      // Typed and unsent: the column keeps this question once its row goes.
      const draft = within(screen.getByTestId("inbox-pane")).getByLabelText("Your answer");
      await user.clear(draft);
      await user.click(draft);
      await user.paste("Whichever the mirror already holds.");

      served = rows.filter((row) => row.id !== held.id);
      await act(async () => {
        queryClient.setQueryData<AskRead>(["ask-thread", held.id], retracted(held));
        await queryClient.refetchQueries({ queryKey: ["inbox"] });
      });
      await waitFor(() => expect(rowIds()).toEqual(served.map((row) => row.id)));
      expect(selectedIds()).toEqual([]);

      await user.keyboard(key);
      // Settled first, so a row the step should have left alone has its chance to show up.
      await act(async () => {
        await Promise.resolve();
      });
      expect(selectedIds()).toEqual([...expected]);
    } finally {
      unmount();
      narrow();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test("the keys act on the selected row and the pane: Enter, 1-9, x, h and Escape", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const rows = [first, inboxIssue("ask-b", "CORE-2", "Which format?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    const pane = await screen.findByTestId("inbox-pane");

    // `1` picks the first option of the selected question, inside the pane.
    await user.keyboard("1");
    await waitFor(() =>
      expect((within(pane).getByRole("radio", { name: "Ship" }) as HTMLInputElement).checked).toBe(
        true
      )
    );

    // Enter moves the focus to the pane's answer box, and Escape brings it back to the row.
    await user.keyboard("{Enter}");
    const answerBox = pane.querySelector("[data-ask-answer]");
    expect(answerBox).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();

    // `h` with nothing checked is the pane head's Snooze, which the short row no longer carries.
    await user.keyboard("h");
    expect(document.activeElement?.matches("[data-inbox-snooze]")).toBe(true);
    expect(pane.contains(document.activeElement)).toBe(true);

    // `x` checks the selected row, which is what the bulk bar then counts.
    // `h` left the focus on the pane's `<select>`, where a letter is the control's own
    // type-ahead rather than a shortcut, so the reader is back on the row before pressing it.
    shortRow("ask-a").focus();
    await user.keyboard("x");
    await screen.findByText("1 selected");
    expect((within(shortRow("ask-a")).getByRole("checkbox") as HTMLInputElement).checked).toBe(
      true
    );
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("l reads the column, and Escape returns the focus to the row l was pressed on", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    // Both keys are the Inbox scope's, so `?` lists them in the Inbox section.
    expect(
      appKeymap
        .describe()
        .filter((entry) => entry.id === "read-pane" || entry.id === "search")
        .map((entry) => [entry.scope, entry.id, entry.keys])
    ).toEqual([
      ["inbox", "read-pane", ["l"]],
      ["inbox", "search", ["f"]],
    ]);

    // The focus is on the first row and `j` moves the selection off it without moving the
    // focus, so the row `l` is pressed on is not the row the column is showing.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(shortRow("ask-a")).toHaveFocus();

    const scroller = () => screen.getByTestId("inbox-pane-scroller");
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // Escape is the way back to the row the reader came from, not to the selected one.
    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-b"]);

    // A step taken from inside the column leaves it first, so the focus lands on the selected
    // row rather than on a node the step may unmount - and the record `l` made goes with it,
    // leaving Escape the plain list key it is from a row.
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();
    await user.keyboard("k");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(shortRow("ask-b")).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(document.body).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("the search box and a row each take the focus out of the column and drop the record", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");
    const box = screen.getByRole("searchbox", { name: "Search asks" });

    // The column is showing ask-b while the focus is on ask-a, so the row `l` records is not
    // the row the column is showing.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // The search box takes the focus, where `f` hands it: one of the ways out of the column
    // that no binding cleared. The reader then enters the column again the way a click does -
    // the scroller itself, with no `l` to record a row - so Escape owes them the row the column
    // is showing, not the row they pressed `l` on before they ever left.
    box.focus();
    expect(box).toHaveFocus();
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-b")).toHaveFocus();

    // A row taking the focus is the other way out, pointer or Tab: the same rule drops the
    // record there, so a column re-entered by click returns to the row it is showing.
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();
    shortRow("ask-a").focus();
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-b")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a window or tab blur keeps the record: the reader has not left the column", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // The column is showing ask-b while the focus is on ask-a, so the row `l` records is not
    // the row the column is showing and the two ways back are told apart.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // The window or the tab loses the focus: the blur names no target, and nothing inside the
    // document moved, so the scroller still holds the focus. The reader is still in the column,
    // and back on the tab Escape owes them the row they came from, not the selected one.
    // user-event has no blur: the report under test names no target, which its focus API cannot send.
    fireEvent.blur(scroller(), { relatedTarget: null });
    expect(scroller()).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a focus that leaves the column for the body alone drops the record", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // The column is showing ask-b while the focus is on ask-a, so the row `l` records is not
    // the row the column is showing and the two ways back are told apart.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // A `blur()` of the control holding the focus is the route this stands for, as is a click on
    // the page outside its focusable `main`: the scroller loses the focus to `document.body`,
    // nothing takes it, and so no `focusin` reports the move. The wrapper's `onBlur` - naming no
    // target, with the body holding the focus - is the only report that the reader has left. The
    // keep above is this same event with the focus still in the column, which is why both halves
    // of that null are read.
    act(() => scroller().blur());
    expect(document.body).toHaveFocus();

    // So a column re-entered the way a click takes the reader returns to the question it is
    // showing, not to the row they pressed `l` on before they clicked away.
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-b")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

// This row and the two below drive the one unmount inside the column the Inbox can reach from
// the keyboard: the head's `Assign to me`, which goes once its write lands, leaving the focus it
// held on `document.body` with no blur and no `focusin` behind it. The cleared filter is what
// keeps the column on that question through the assignment - under a `?assignee=` the viewer
// holds, the row would leave the list and the column with it, which is `holdPane`'s drop and not
// the focus rule under test.
//
// What they prove is the rule for a focused node React removes, which is what the keep rests on.
// They do not prove a browser's own ordering through this control: it disables itself while its
// write is out, and Chromium blurs a control it disables where happy-dom does not, so on a real
// page the wrapper's `onBlur` reaches the record first and drops it before the unmount, and
// Escape then goes to the row of the question the column shows (measured in the test phase).
test("an unmount inside the column keeps the record: the focus falls to the body and comes back in", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    // A row the server resolved nobody for, so the column's head draws "Assign to me": the
    // control whose unmount this row is about.
    issueAsk(
      {
        id: "ask-b",
        issue: { assignee: null, key: "CORE-2", title: "Nobody's issue" },
        issue_key: "CORE-2",
        question: "Which format?",
      },
      null
    ),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=everyone");

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // The column shows ask-b while the focus is on ask-a, so the row `l` records is not the row
    // the column is showing.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // The reader takes the question's issue from the column's own head, with the focus on the
    // control that writes.
    const assign = await within(screen.getByTestId("inbox-pane")).findByRole("button", {
      name: "Assign CORE-2 to me",
    });
    assign.focus();
    expect(assign).toHaveFocus();
    await user.click(assign);
    served = served.map((row) =>
      row.id === "ask-b"
        ? {
            ...row,
            issue: { assignee: "alice", key: "CORE-2", title: "Nobody's issue" },
            waiting_on_person: "alice",
          }
        : row
    );
    await act(async () => {
      save.resolve(narrowIssueOf(rows[1] as InboxRow, "alice"));
      await save.promise;
    });

    // The issue is theirs, so the control goes - an unmount inside the column, which leaves the
    // focus on the body: React fires no blur for a focused node it removes, and the body is
    // focused by nothing, so neither drop of the focus rule has anything to read.
    await waitFor(() =>
      expect(
        within(screen.getByTestId("inbox-pane")).queryByRole("button", {
          name: "Assign CORE-2 to me",
        })
      ).not.toBeInTheDocument()
    );
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(document.body).toHaveFocus();

    // The reader never left the question in front of them, so the record is still theirs: the
    // focus landing back inside the column is no exit, and Escape is still their way back to the
    // row they pressed `l` on.
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    patchIssue.mockRestore();
  }
});

test("a focus landing outside the column drops the record an unmount inside it left standing", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    issueAsk(
      {
        id: "ask-b",
        issue: { assignee: null, key: "CORE-2", title: "Nobody's issue" },
        issue_key: "CORE-2",
        question: "Which format?",
      },
      null
    ),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=everyone");

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // The same column and the same record as the row above, left standing by the same unmount
    // inside it, with the focus on the body.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    const assign = await within(screen.getByTestId("inbox-pane")).findByRole("button", {
      name: "Assign CORE-2 to me",
    });
    assign.focus();
    await user.click(assign);
    served = served.map((row) =>
      row.id === "ask-b"
        ? {
            ...row,
            issue: { assignee: "alice", key: "CORE-2", title: "Nobody's issue" },
            waiting_on_person: "alice",
          }
        : row
    );
    await act(async () => {
      save.resolve(narrowIssueOf(rows[1] as InboxRow, "alice"));
      await save.promise;
    });
    await waitFor(() =>
      expect(
        within(screen.getByTestId("inbox-pane")).queryByRole("button", {
          name: "Assign CORE-2 to me",
        })
      ).not.toBeInTheDocument()
    );
    expect(document.body).toHaveFocus();

    // Now the reader leaves: `f` hands the focus to the search box. The column loses no focus it
    // was holding, so no blur of its wrapper fires - the focus landing outside it is the whole
    // report, and the document's rule is what reads it.
    await user.keyboard("f");
    expect(screen.getByRole("searchbox", { name: "Search asks" })).toHaveFocus();

    // Back in the column the way a click takes them: Escape owes them the question in front of
    // them, not the row they pressed `l` on before they ever went near the head.
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-b")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    patchIssue.mockRestore();
  }
});

// The third route through that same unmount, and the one that tells the record's writer apart
// from a writer gated on where the focus is: from the body the unmount leaves the focus on, `l`
// is the keyboard's way back to the document (Enter is the other, into the answer box, and
// writes nothing), and the press finds a record already standing. It must leave that record
// alone, exactly as the click back in two rows above does, or the two ways back into a column
// the reader never left would owe them different rows.
test("l back into a column an unmount dropped the focus out of leaves the record standing", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    issueAsk(
      {
        id: "ask-b",
        issue: { assignee: null, key: "CORE-2", title: "Nobody's issue" },
        issue_key: "CORE-2",
        question: "Which format?",
      },
      null
    ),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=everyone");

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // The same column and the same record as the two rows above: ask-a is the row `l` is
    // pressed on, ask-b the question the column shows.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    const assign = await within(screen.getByTestId("inbox-pane")).findByRole("button", {
      name: "Assign CORE-2 to me",
    });
    assign.focus();
    await user.click(assign);
    served = served.map((row) =>
      row.id === "ask-b"
        ? {
            ...row,
            issue: { assignee: "alice", key: "CORE-2", title: "Nobody's issue" },
            waiting_on_person: "alice",
          }
        : row
    );
    await act(async () => {
      save.resolve(narrowIssueOf(rows[1] as InboxRow, "alice"));
      await save.promise;
    });
    await waitFor(() =>
      expect(
        within(screen.getByTestId("inbox-pane")).queryByRole("button", {
          name: "Assign CORE-2 to me",
        })
      ).not.toBeInTheDocument()
    );
    expect(document.body).toHaveFocus();

    // The reader reaches for `l` to get back to the document they were reading. The record they
    // made on the way in stands, so this press writes nothing: it only hands the scroller the
    // focus the unmount took.
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // So Escape owes them the row they pressed `l` on first, not the row of the question the
    // column is showing - which is what a press writing the selected row over the record here
    // would give them, and what the click back in two rows above does not.
    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    patchIssue.mockRestore();
  }
});

test("a second l from inside the column leaves the record on the row the reader came from", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // Pressed again from inside the column - a reader scrolling with the arrows and reaching
    // for the key again - `l` only focuses the scroller it is already on. The row it recorded
    // the first time stands: it is the row the reader came from, and writing the selected row
    // over it would send Escape to a row they never pressed the key on.
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a step out of a column held open over a hidden row drops the record, where no blur fires", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    // Typed and unsent, so the column keeps ask-a once the server withdraws its row: a column
    // with no selected row beside it, which is where a step hands the focus to nothing.
    const draft = within(screen.getByTestId("inbox-pane")).getByLabelText("Your answer");
    await user.clear(draft);
    await user.click(draft);
    await user.paste("Whichever the mirror already holds.");
    served = rows.filter((row) => row.id !== "ask-a");
    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-a"], retracted(rows[0]));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-b", "ask-c"]));
    expect(selectedIds()).toEqual([]);

    const scroller = () => screen.getByTestId("inbox-pane-scroller");
    shortRow("ask-c").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // `j` steps the selection from the place the hidden row held, and has no selected row to
    // hand the focus back to: the scroller keeps it, so no blur fires and the step itself is
    // the only thing that can drop the record. The reader has stepped off the question they
    // pressed `l` on, so Escape owes them the row the column is showing now.
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(scroller()).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-b")).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a step that moves nothing in a column held open over a hidden row keeps the record", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    // The same column as the test above: ask-a's unsent answer keeps its question here once the
    // server withdraws its row, and the question stood above every row the list has left.
    const draft = within(screen.getByTestId("inbox-pane")).getByLabelText("Your answer");
    await user.clear(draft);
    await user.click(draft);
    await user.paste("Whichever the mirror already holds.");
    served = rows.filter((row) => row.id !== "ask-a");
    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-a"], retracted(rows[0]));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-b", "ask-c"]));
    expect(selectedIds()).toEqual([]);

    const scroller = () => screen.getByTestId("inbox-pane-scroller");
    shortRow("ask-c").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // `k` has no row to step to - the question the column keeps stood above both rows left - and
    // no selected row to hand the focus back to, so the selection and the focus both stay
    // exactly where they were. The reader has gone nowhere: they are still on the question they
    // pressed `l` on, and the row the key recorded is the only way out the column has.
    await user.keyboard("k");
    expect(selectedIds()).toEqual([]);
    expect(scroller()).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-c")).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("an answer given from the column drops the record: Escape lands on the question it shows now", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const second = inboxIssue("ask-b", "CORE-2", "Which format?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    second,
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const answerAsk = spyOn(api, "answerAsk").mockImplementation(async () => {
    served = rows.filter((row) => row.id !== "ask-b");
    return {
      ...second,
      answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
      state: "answered",
    };
  });
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // The column shows ask-b while the focus is on ask-a, so the row `l` records is neither the
    // question being answered nor a row the answer takes off the list.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // The reader answers the question in front of them from inside the column. Their clicks move
    // no focus, so no blur fires: what ends the record is the column showing another question.
    const pane = screen.getByTestId("inbox-pane");
    // "Ship" is a Markdown label (`MarkdownBody`), unnamed until the lazy Markdown engine loads.
    await user.click(await within(pane).findByRole("radio", { name: "Ship" }));
    await user.click(within(pane).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));
    expect(rowIds()).toEqual(["ask-a", "ask-c"]);

    // Escape owes the reader the question the column is showing now, not the row they pressed
    // `l` on while it was showing the question they have since answered.
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-c")).toHaveFocus();
  } finally {
    unmount();
    narrow();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a snooze under h drops the record: Escape lands on the question the column moved to", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // The column shows ask-b while the focus is on ask-a, so the row `l` records is not the
    // question being deferred.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // `h` hands the focus to the column's own Snooze, which is a move inside the column and
    // keeps the record. The deferral is what ends it, and both of the drops that keep the
    // record's question true cover that between them: the row folds into Later for a commit with
    // nothing shown at all, where the column goes and `holdPane` drops first, and the question
    // the column is handed next is the change the layout effect reads. This row pins where
    // Escape goes, which the two of them agree on; it does not tell them apart.
    await user.keyboard("h");
    const snooze = document.activeElement;
    expect(snooze?.matches("[data-inbox-snooze]")).toBe(true);
    await user.selectOptions(snooze as HTMLSelectElement, "tomorrow");

    // The deferred question folds into Later and the column takes the next one.
    await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));
    expect(rowIds()).toEqual(["ask-a", "ask-c"]);

    // Escape owes the reader the question in front of them, not the row they pressed `l` on
    // while the column was showing the one they deferred.
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-c")).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a question the server withdraws drops the record: Escape lands on the one that replaced it", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // The column shows ask-b while the focus is on ask-a, so the row `l` records is a row the
    // withdrawal leaves exactly where it was.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // The server takes the selected question away while the reader is reading it: nothing of
    // theirs is typed or sent, so the column hands the selection on rather than keeping it. As
    // with the snooze above, both drops cover this row: the withdrawn row leaves the list for a
    // commit with nothing shown, where the column goes and `holdPane` drops the record, and the
    // question the column takes next is the change the layout effect reads after it.
    served = rows.filter((row) => row.id !== "ask-b");
    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-b"], retracted(rows[1] as InboxRow));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-c"]));
    expect(selectedIds()).toEqual(["ask-c"]);

    // Escape owes the reader the question that took its place, not the row they pressed `l` on
    // while the withdrawn one was in front of them.
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-c")).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("the column going when the Inbox narrows drops the record, where nothing else can, and the row it showed is read in place of the list", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(1440);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // The column shows ask-b while the focus is on ask-a, so the row `l` records is not the row
    // the column is showing.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b");
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // Below the column's width the row the column showed is read in place of the list. The
    // selection stands - the address still names it - so no question changed and the layout
    // effect drops nothing; the scroller goes with the column, taking the focus to the body with
    // no blur and no `focusin` behind it, so neither focus drop reads anything either. The
    // column wrapper's own unmount is the only report there is, which makes this `holdPane`'s
    // row alone.
    act(() => width.setWidth(1279));
    const view = await screen.findByTestId("inbox-reading-view");
    expect(within(view).getByTestId("ask-ask-b")).toBeTruthy();
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).not.toBeNull();
    expect(address()).toBe("/?item=ask-b");
    expect(document.body).toHaveFocus();

    // Widened again, the column comes back on the same question with nothing recorded: Escape
    // owes the reader the question in front of them, never the row they pressed `l` on in the
    // column that has since gone.
    act(() => width.setWidth(1440));
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-b")).toHaveFocus();
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("the focus moving inside the column keeps the record: Escape still returns to the l row", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // The column shows ask-b while the focus is on ask-a, so the two ways back are told apart.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // `h` moves the focus to the column's own Snooze: the scroller's blur names a target inside
    // the wrapper, the reader has not left the column, and the question it shows has not
    // changed - so the record stands and Escape is still their way back to the row they came
    // from. This is the keep branch of the blur rule, the drop above it being the one the
    // search box and a row take.
    await user.keyboard("h");
    const snooze = document.activeElement;
    expect(snooze?.matches("[data-inbox-snooze]")).toBe(true);
    expect(screen.getByTestId("inbox-pane").contains(snooze)).toBe(true);
    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a k taken from inside the column drops the record: Escape lands on the question it stepped to", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    const scroller = () => screen.getByTestId("inbox-pane-scroller");

    // Two steps with the focus on ask-a put the column on ask-c, so the row `l` records is two
    // rows away from the one the step below lands on.
    shortRow("ask-a").focus();
    await user.keyboard("j");
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    // The ordinary step out of the column: it hands the focus to the selected row first and
    // then steps the selection, so the reader stands on a row in the list with the column one
    // question further up.
    await user.keyboard("k");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(shortRow("ask-c")).toHaveFocus();

    // Back in the column the way a click takes the reader, with no `l` to record a row: Escape
    // owes them the question the column is showing, the record the step ended naming a question
    // they have walked off.
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-b")).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("Enter pressed inside the column belongs to the control holding it, and still leaves the list for the answer box", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?", {
      options: [{ label: "Ship" }, { label: "Hold" }],
    }),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    const pane = await screen.findByTestId("inbox-pane");
    // A control inside the card, holding the focus the card gave it: Enter is that control's,
    // and the Inbox's own binding - which would move the focus to the answer box and swallow
    // the key with `preventDefault` - stands down.
    // "Ship" is a Markdown label (`MarkdownBody`), unnamed until the lazy Markdown engine loads.
    const option = await within(pane).findByRole("radio", { name: "Ship" });
    option.focus();
    await user.keyboard("{Enter}");
    expect(option).toHaveFocus();

    // From the list it does its own job: the row hands the focus to the column's answer box.
    shortRow("ask-a").focus();
    await user.keyboard("{Enter}");
    expect(pane.querySelector("[data-ask-answer]")).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("with the column on, Enter is the link's or the button's wherever the reader holds it", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    const pane = await screen.findByTestId("inbox-pane");
    // A link in another row: the owner link, which opens that ask inside its issue. The
    // registry's handler calls `preventDefault` for every binding that fires, so a binding that
    // claimed Enter here would press the link for nothing and pull the focus into the selected
    // question's answer box instead.
    const link = shortRow("ask-b").querySelector<HTMLElement>("[data-inbox-owner]");
    if (link === null) throw new Error("the ask-b row has no owner link");
    link.focus();
    // user-event sends no event whose survival a test can read; only fireEvent returns it.
    expect(fireEvent.keyDown(link, { key: "Enter" })).toBe(true);
    expect(link).toHaveFocus();
    expect(pane.contains(document.activeElement)).toBe(false);

    // A button outside the list, with the column still showing an answerable question.
    const filter = await filterTrigger(user);
    filter.focus();
    // user-event sends no event whose survival a test can read; only fireEvent returns it.
    expect(fireEvent.keyDown(filter, { key: "Enter" })).toBe(true);
    expect(filter).toHaveFocus();

    // And the row's own Enter still carries the reader into the column's answer box.
    shortRow("ask-a").focus();
    await user.keyboard("{Enter}");
    expect(pane.querySelector("[data-ask-answer]")).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

/** The schema a decision block is built with, so a test can construct the node view the real
 *  editor constructs for every `ask` node of the document (`ProofDocument.decisions.test.tsx`
 *  does the same against the same fake editor). */
const askBlockSchema = new Schema({
  nodes: {
    ask: {
      attrs: {
        answer: { default: undefined },
        answered_at: { default: undefined },
        answered_by: { default: undefined },
        blockId: { default: null },
        invalid: { default: undefined },
        multiple: { default: false },
        selected: { default: undefined },
        state: { default: "open" },
        urgency: { default: "med" },
      },
      content: "paragraph+",
      group: "block",
    },
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
  },
});

function askBlockNode(blockId: string, question: string): ProseMirrorNode {
  return askBlockSchema.node("ask", { blockId }, [
    askBlockSchema.node("paragraph", undefined, [askBlockSchema.text(question)]),
  ]);
}

const SPEC_DOCUMENT: Artifact = {
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

test("the answer keys act on the selected decision block, not the first one in the document", async () => {
  const user = userEvent.setup();
  // Both questions are decision blocks of one document, so the column draws that document and
  // hosts an answerable card for each of them. The selected one is the second card in the DOM.
  const narrow = widenToReadingPane();
  const blockArtifact = { id: "artifact-1", primary: true, slug: "spec" };
  const first = inboxIssue("ask-a", "CORE-1", "Ship behind a flag?", {
    block_artifact: blockArtifact,
    block_id: "block-a",
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const second = inboxIssue("ask-b", "CORE-1", "Rename the flag?", {
    block_artifact: blockArtifact,
    block_id: "block-b",
    options: [{ label: "Rename" }, { label: "Keep" }],
  });
  const rows = [first, second];
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(SPEC_DOCUMENT);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "",
    version: null,
    unsettled: true,
  });
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue(
    rows.map((row) => ({ ...row, last_reply: null }))
  );
  const { unmount } = renderInbox("/?item=ask-b", { runtime: fake.runtime });

  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-b"]);
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    act(() => fake.sync());
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the column mounted no editor");
    // The fake editor records the node views the document installs; constructing the `ask` one
    // per block is what the real editor does for the document's two open decisions.
    const nodeViews = editor.viewProps.nodeViews as Record<
      string,
      (node: ProseMirrorNode) => { dom: HTMLElement; destroy(): void }
    >;
    const construct = nodeViews.ask;
    if (construct === undefined) throw new Error("the ask node view was not installed");
    act(() => {
      editor.root.append(construct(askBlockNode("block-a", first.question)).dom);
      editor.root.append(construct(askBlockNode("block-b", second.question)).dom);
    });
    const selectedCard = await within(pane).findByTestId("ask-ask-b");
    const firstCard = within(pane).getByTestId("ask-ask-a");

    // `1` is the selected question's first option, not the first block's.
    await user.keyboard("1");
    await waitFor(() =>
      expect(
        (within(selectedCard).getByRole("radio", { name: "Rename" }) as HTMLInputElement).checked
      ).toBe(true)
    );
    expect(
      (within(firstCard).getByRole("radio", { name: "Ship" }) as HTMLInputElement).checked
    ).toBe(false);

    // One Enter puts the caret in the selected card's own answer box, which stands in place -
    // not in the first block's, which stands in place too.
    await user.keyboard("{Enter}");
    const answerBox = selectedCard.querySelector("[data-ask-answer]");
    expect(answerBox).not.toBeNull();
    expect(firstCard.querySelector("[data-ask-answer]")).not.toHaveFocus();
    expect(answerBox).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getArtifact.mockRestore();
    getArtifactBlocks.mockRestore();
    getArtifactText.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
  }
});

/** Draws one decision block in the column's editor, as the real editor draws one for every
 *  `ask` node of the document: the node view stamps its element with the block id, which is
 *  what the column places itself by. */
function drawAskBlock(editor: FakeEditor, blockId: string, question: string): void {
  const nodeViews = editor.viewProps.nodeViews as Record<
    string,
    (node: ProseMirrorNode) => { dom: HTMLElement; destroy(): void }
  >;
  const construct = nodeViews.ask;
  if (construct === undefined) throw new Error("the ask node view was not installed");
  act(() => {
    editor.root.append(construct(askBlockNode(blockId, question)).dom);
  });
}

/** A question written as a decision block of `SPEC_DOCUMENT`. Its block stands before any
 *  heading, so the section the column opens at is the document's start and the placement writes
 *  `scrollTop` itself: happy-dom lays nothing out, so a scroll to a heading would measure a move
 *  of zero and say nothing about where the column went. */
function decisionRow(id: string, blockId: string, question: string): InboxRow {
  return inboxIssue(id, "CORE-1", question, {
    block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
    block_id: blockId,
  });
}

/** Every read the column makes while it draws these rows' questions, and the one restore that
 *  puts them all back. `getArtifact` is handed back too, for the row that makes that read fail
 *  and land again. */
function mockDocumentColumnReads(rows: readonly InboxRow[]) {
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(SPEC_DOCUMENT);
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([...rows]),
    mockAskReads(rows),
    mockIssueReads(),
    getArtifact,
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "",
      token: "",
      version: null,
      unsettled: true,
    }),
    spyOn(api, "getArtifactBlocks").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue(
      rows.map((row) => ({ ...row, last_reply: null }))
    ),
  ];
  return {
    getArtifact,
    restore: () => {
      for (const mock of mocks) {
        mock.mockRestore();
      }
    },
  };
}

test("the first draw of a question's document puts the column at the start of its section", async () => {
  const narrow = widenToReadingPane();
  const ask = decisionRow("ask-a", "block-a", "Ship behind a flag?");
  const rows = [ask];
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const reads = mockDocumentColumnReads(rows);
  const { unmount } = renderInbox("/?item=ask-a", { runtime: fake.runtime });

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    act(() => fake.sync());
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the column mounted no editor");
    const scroller = screen.getByTestId("inbox-pane-scroller");
    // The one scroller outlives the row, so it starts wherever the reader last left it.
    scroller.scrollTop = 240;
    drawAskBlock(editor, "block-a", ask.question);
    await waitFor(() => expect(scroller.scrollTop).toBe(0));
  } finally {
    unmount();
    narrow();
    reads.restore();
  }
});

test("a question's document lost and read again leaves the column where the reader left it", async () => {
  // One placement is armed for each row the reader opens, so the document going and coming
  // back - a read that fails and the read after it that lands - arms none. The reader moves the
  // column before the document goes: while the first placement's hold is on, the column is that
  // placement's to write, and a row that left the reader anywhere before it ended would pass
  // whether or not a second placement had been armed. Their wheel in the column lets that hold
  // go at once (`pane-placement.ts`), so from there only a placement armed anew can write it.
  const narrow = widenToReadingPane();
  const ask = decisionRow("ask-a", "block-a", "Ship behind a flag?");
  const rows = [ask];
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const reads = mockDocumentColumnReads(rows);
  const { queryClient, unmount } = renderInbox("/?item=ask-a", { runtime: fake.runtime });

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    act(() => fake.sync());
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the column mounted no editor");
    const scroller = screen.getByTestId("inbox-pane-scroller");
    drawAskBlock(editor, "block-a", ask.question);
    await waitFor(() => expect(scroller.scrollTop).toBe(0));
    // The reader's own scroll: a wheel over the document, which ends the first placement, and
    // the offset it leaves (user-event has no wheel).
    fireEvent.wheel(editor.root);
    scroller.scrollTop = 240;

    // The document's read fails, and the column falls back to the question's own card.
    reads.getArtifact.mockRejectedValue(new Error("DOCUMENT_UNLOADABLE"));
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["artifact", "artifact-1"] });
    });
    await waitFor(() => expect(fake.connections[0]?.destroyed).toBe(true));

    // The read after it lands, so the column opens the same document again and draws the block.
    reads.getArtifact.mockResolvedValue(SPEC_DOCUMENT);
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["artifact", "artifact-1"] });
    });
    await waitFor(() => expect(fake.connections).toHaveLength(2));
    act(() => fake.sync());
    // The fake's sync reaches every connection it ever made, the one the lost document left
    // behind among them, so the editor to draw in is the one whose root stands in the column.
    const reopened = await waitFor(() => {
      const live = fake.editors.find((candidate) => scroller.contains(candidate.root));
      if (live === undefined) throw new Error("the column mounted no editor of its own");
      return live;
    });
    drawAskBlock(reopened, "block-a", ask.question);
    await within(screen.getByTestId("inbox-pane")).findByTestId("ask-ask-a");

    expect(scroller.scrollTop).toBe(240);
  } finally {
    unmount();
    narrow();
    reads.restore();
  }
});

test("opening another question arms a placement of its own", async () => {
  // Two decision blocks of one document, so the column keeps the document it has open and only
  // the row the reader opened changes. The reader's wheel in the column ends the first row's
  // placement first (`pane-placement.ts`), so the column the second row writes is written by
  // the second row's own placement.
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = decisionRow("ask-a", "block-a", "Ship behind a flag?");
  const second = decisionRow("ask-b", "block-b", "Rename the flag?");
  const rows = [first, second];
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const reads = mockDocumentColumnReads(rows);
  const { unmount } = renderInbox("/?item=ask-a", { runtime: fake.runtime });

  try {
    await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-a"]);
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    act(() => fake.sync());
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the column mounted no editor");
    const scroller = screen.getByTestId("inbox-pane-scroller");
    drawAskBlock(editor, "block-a", first.question);
    drawAskBlock(editor, "block-b", second.question);
    await waitFor(() => expect(scroller.scrollTop).toBe(0));
    // The reader's own scroll: a wheel over the document, which ends the first placement, and
    // the offset it leaves (user-event has no wheel).
    fireEvent.wheel(editor.root);
    scroller.scrollTop = 240;

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await waitFor(() => expect(scroller.scrollTop).toBe(0));
  } finally {
    unmount();
    narrow();
    reads.restore();
  }
});

// The same refusal, pressed on the card the reading column draws for a question written as a
// decision block. That card is the document page's own (`ReadingPane` -> `DocumentPane`, in
// `PaneDocument.tsx`, -> `ProofDocument` -> `AskBlockCard`), so no prop of this list reaches
// it: the registration it holds its row with is the one it reads from the context the list
// provides. Without it the optimistic `waiting_on_person` drops the row, the column has
// nothing selected to draw, and the refusal comes back to no card at all.
test("a refused hand-on from the column's decision block keeps the row, with the reason on that card", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  // Handed to alice on an issue bob holds, so handing it back to bob takes it out of her list.
  const mine = inboxIssue("ask-mine", "CORE-1", "Ship behind a flag?", {
    asked_of: "alice",
    block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
    block_id: "block-a",
    issue: { assignee: "bob", key: "CORE-1", title: "Bob's issue" },
  });
  const rows = [mine];
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const people = mockPeople();
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(SPEC_DOCUMENT);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "",
    version: null,
    unsettled: true,
  });
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue(
    rows.map((row) => ({ ...row, last_reply: null }))
  );
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = spyOn(api, "handAskTo").mockImplementation(() => handOn.promise);
  const { unmount } = renderInbox("/?item=ask-mine", { runtime: fake.runtime });

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    act(() => fake.sync());
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the column mounted no editor");
    const nodeViews = editor.viewProps.nodeViews as Record<
      string,
      (node: ProseMirrorNode) => { dom: HTMLElement; destroy(): void }
    >;
    const construct = nodeViews.ask;
    if (construct === undefined) throw new Error("the ask node view was not installed");
    act(() => {
      editor.root.append(construct(askBlockNode("block-a", mine.question)).dom);
    });
    const card = await within(pane).findByTestId("ask-ask-mine");

    await user.selectOptions(within(card).getByLabelText("Hand this question to"), "bob");
    await waitFor(() => expect(handAskTo).toHaveBeenCalledWith("ask-mine", "bob", keyedAttempt));
    // Handed on optimistically, the row waits on somebody else - and the column keeps the card
    // the reader pressed, which is the only surface the server's answer can reach.
    await waitFor(() => expect(within(card).getByText("Handing on…")).toBeTruthy());
    expect(rowIds()).toEqual(["ask-mine"]);

    await act(async () => {
      handOn.reject(
        new ApiError(409, {
          code: "ASK_NOT_OPEN",
          error: "only open asks may be handed to another person",
        })
      );
      await handOn.promise.catch(() => undefined);
    });
    const alert = await within(card).findByRole("alert");
    expect(alert).toHaveTextContent("only open asks may be handed to another person");
    expect(card.isConnected).toBe(true);
    expect(rowIds()).toEqual(["ask-mine"]);
  } finally {
    unmount();
    narrow();
    handAskTo.mockRestore();
    people.mockRestore();
    getArtifact.mockRestore();
    getArtifactBlocks.mockRestore();
    getArtifactText.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
  }
});

// The other side of that hold: a card under the Inbox that speaks for an ask this list draws
// no row for. The card of a Reply row's thread is one - the reader replied in a question that
// waits on somebody else, so her own list holds the thread and hides the ask - and so is every
// ask block of a document open in the column beside the selected one. A hand-on from one of
// those must leave the list as it stands: the hold is for a card the list can drop, and
// nothing here can drop this one. Held anyway, the optimistic `waiting_on_person` would draw
// the hidden question into her list, and a refusal would leave it there for good - the write
// stays failed until it is tried again, and no card unmounts to let it go.
test("a refused hand-on from a Reply-thread card leaves the reader's own list as it was", async () => {
  const user = userEvent.setup();
  // Handed to bob on carol's issue, so alice's own list hides the ask itself; she is in its
  // thread, which is the row she has.
  const theirs = issueAsk({
    asked_of: "bob",
    id: "ask-theirs",
    issue: { assignee: "carol", key: "CORE-2", title: "Carol's issue" },
    issue_key: "CORE-2",
    question: "Which approach?",
  });
  const rows = [theirs];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const people = mockPeople();
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: [
      replyRow("ask-theirs", {
        issue: { key: "CORE-2", title: "Carol's issue" },
        kind: "ask",
        ref: "/issues/CORE-2/asks/ask-theirs",
        subject: "Which approach?",
      }),
    ],
    total: 1,
  });
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = spyOn(api, "handAskTo").mockImplementation(() => handOn.promise);
  const { unmount } = renderInbox("/", { pane: false });
  try {
    const row = await waitFor(() => {
      const found = document.querySelector<HTMLElement>('[data-inbox-row="reply:ask-theirs"]');
      if (found === null) throw new Error("the Reply row has not rendered");
      return found;
    });
    const control = await within(row).findByLabelText("Hand this question to");
    expect(rowIds()).toEqual(["reply:ask-theirs"]);

    // Handed back to the assignee of its own issue, from the thread card.
    await user.selectOptions(control, "carol");
    await waitFor(() =>
      expect(handAskTo).toHaveBeenCalledWith("ask-theirs", "carol", keyedAttempt)
    );
    await waitFor(() => expect(within(row).getByText("Handing on…")).toBeTruthy());
    expect(rowIds()).toEqual(["reply:ask-theirs"]);

    await act(async () => {
      handOn.reject(
        new ApiError(409, {
          code: "ASK_NOT_OPEN",
          error: "only open asks may be handed to another person",
        })
      );
      await handOn.promise.catch(() => undefined);
    });
    // The refusal is on the card that wrote it, and the question alice never listed is still
    // not in her list.
    const alert = await within(row).findByRole("alert");
    expect(alert).toHaveTextContent("only open asks may be handed to another person");
    expect(rowIds()).toEqual(["reply:ask-theirs"]);
  } finally {
    unmount();
    handAskTo.mockRestore();
    listMyReplies.mockRestore();
    people.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("at the column's width with no column on the page, Enter is the focused control's", async () => {
  // The Inbox is wide enough for the reading column and has nothing to select, so no column is
  // mounted: `inbox-pane` is absent, exactly as it is in the commit a snooze of the last
  // selected row leaves behind. The column's keys have nothing to act on there, and the
  // registry's handler calls `preventDefault` for every binding it matches, so a key they claim
  // anyway is a key the control holding the focus never gets - Enter on the assignee filter,
  // on `Answers`, on the `Later` disclosure.
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-list");
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    const filter = await filterTrigger(user);
    filter.focus();
    // Only fireEvent answers whether the event survived its listeners, which user-event cannot: the button's own Enter is the browser's default action, so a swallowed key never presses it.
    expect(fireEvent.keyDown(filter, { key: "Enter" })).toBe(true);
    expect(filter).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getInbox.mockRestore();
  }
});

test("a bulk snooze of the selected row keeps the list and the picker the reader is holding", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  // Held open, so the renders under test are the ones the pick leaves behind.
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    // `x` marks the selected row, `j` moves on, `x` marks that one: the whole list.
    await user.keyboard("x");
    await user.keyboard("j");
    await user.keyboard("x");
    await screen.findByText("2 selected");
    await user.keyboard("h");
    const list = screen.getByTestId("inbox-list");
    const picker = screen.getByLabelText("Snooze selected asks");
    expect(picker).toHaveFocus();

    await user.selectOptions(picker, "tomorrow");
    // Every marked row folds into Later at once, so the selection - the row the column was
    // showing among them - has nothing to fall to and the column goes.
    await waitFor(() => expect(rowIds()).toEqual([]));
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    // The list and the picker are the same nodes: the column left, the list stayed, and the
    // keyboard is still in the bar it was in.
    expect(screen.getByTestId("inbox-list")).toBe(list);
    expect(screen.getByLabelText("Snooze selected asks")).toBe(picker);
    expect(picker).toHaveFocus();

    await act(async () => {
      landing.resolve();
      await Promise.resolve();
    });
    await waitFor(() => expect(screen.queryByText("Snoozing 2…")).not.toBeInTheDocument());
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a snooze the column's head writes keeps that column on its row, in flight and refused", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const refusal = Promise.withResolvers<never>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(() => refusal.promise);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?group=waiting-on");

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await user.selectOptions(
      within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "tomorrow"
    );
    // The optimistic snooze has folded the row into Later, and the row is listed inside that
    // fold while its write is out - which is what keeps the column, and the control that
    // wrote, on the page.
    await waitFor(() => expect(headings()).toEqual(["Waiting on you (1)", "Later (1)"]));
    expect(selectedIds()).toEqual(["ask-a"]);
    expect(shortRow("ask-a")).toHaveAttribute("data-inbox-section", "later");
    expect(within(screen.getByTestId("inbox-pane")).getByText("Snoozing…")).toBeTruthy();

    await act(async () => {
      refusal.reject(
        new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until must be in the future" })
      );
      await Promise.resolve();
    });

    // The reason and its Retry are in the head that wrote, on the row the reader is still on.
    const head = await waitFor(() => within(screen.getByTestId("inbox-pane")).getByRole("alert"));
    expect(head).toHaveTextContent("snoozed_until must be in the future");
    expect(
      within(screen.getByTestId("inbox-pane")).getByRole("button", { name: "Retry" })
    ).toBeTruthy();
    expect(selectedIds()).toEqual(["ask-a"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

// The column's head is its question's own: the head's Snooze holds the write it made, so the
// question the reader moves to is drawn under a head of its own, never under one still saying
// `Snoozing…` of the question before.
test("the question the reader moves to shows no snooze still saving on the one before", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const landing = Promise.withResolvers<never>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(() => landing.promise);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?group=waiting-on");

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await user.selectOptions(
      within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "tomorrow"
    );
    await waitFor(() =>
      expect(within(screen.getByTestId("inbox-pane")).getByText("Snoozing…")).toBeTruthy()
    );

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    const head = within(screen.getByTestId("inbox-pane"));
    expect(head.getByLabelText("Snooze CORE-2: Which format?")).toBeTruthy();
    expect(head.queryByText("Snoozing…")).toBeNull();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

// The same of a snooze Dispatch refused: its reason and its Retry are the question's it was
// pressed on, so the question the reader moves to is drawn without them.
test("the question the reader moves to shows no refusal of a snooze on the one before", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const snoozeAsk = answerAskSnoozes().mockRejectedValue(
    new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until must be in the future" })
  );
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?group=waiting-on");

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await user.selectOptions(
      within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "tomorrow"
    );
    await waitFor(() =>
      expect(within(screen.getByTestId("inbox-pane")).getByRole("alert")).toHaveTextContent(
        "snoozed_until must be in the future"
      )
    );

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    const head = within(screen.getByTestId("inbox-pane"));
    expect(head.getByLabelText("Snooze CORE-2: Which format?")).toBeTruthy();
    expect(head.queryByRole("alert")).toBeNull();
    expect(head.queryByRole("button", { name: "Retry" })).toBeNull();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a row the reader defers hands the selection to the next one, and the last leaves no ?item=", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(address()).toBe("/?item=ask-a");
    await user.selectOptions(
      within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "tomorrow"
    );

    // A row the reader defers is a row they have dealt with: the next one takes its place and
    // the address follows, as it does for a row they answer.
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b");

    await user.selectOptions(
      within(screen.getByTestId("inbox-pane")).getByLabelText("Snooze CORE-2: Which format?"),
      "tomorrow"
    );

    // With the last row deferred the address names none at all: a reload reads it, and one
    // naming a deferred row would open the folded band in front of the reader again.
    await waitFor(() => expect(address()).toBe("/"));
    expect(selectedIds()).toEqual([]);
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(headings()).toEqual(["Later (2)"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

describe("the approval mark", () => {
  const approved: ApprovalGateLine = {
    approval: { latest_version: 1, state: "approved", version: 1 },
    artifact_id: "artifact-1",
    step: "spec",
  };
  const ask = issueAsk();
  const thread = replyRow("c1");
  const threadId = `reply:${thread.thread_id}`;
  const rows = [ask.id, threadId];

  function answerGatedRows(approval_gate?: ApprovalGateLine[]) {
    const gate = approval_gate === undefined ? {} : { approval_gate };
    const listedAsk = issueAsk(gate);
    const listedThread = replyRow(thread.thread_id, gate);
    const reads = [
      spyOn(api, "getInbox").mockResolvedValue([listedAsk]),
      spyOn(api, "listMyReplies").mockImplementation(async ({ state }) =>
        threadsAnswer(state === "inbox" ? [listedThread] : [])
      ),
      mockAskReads([ask]),
      mockIssueReads(),
      spyOn(api, "listComments").mockResolvedValue([]),
    ];
    return () => {
      for (const read of reads) read.mockRestore();
    };
  }

  function marksOf(id: string): string[] {
    return [...shortRow(id).querySelectorAll("[data-inbox-approval]")].map(
      (mark) => mark.textContent ?? ""
    );
  }

  test("each of the four row renderers draws one approval mark", async () => {
    const restore = answerGatedRows([approved]);
    const width = movableReadingPaneWidth(1440);
    const marks: string[][][] = [];
    try {
      for (const [px, pane] of [
        [1440, true],
        [1024, false],
        [1440, false],
      ] as const) {
        width.setWidth(px);
        const { unmount } = renderInbox("/", { pane });
        try {
          await waitFor(() => expect(rowIds()).toEqual(expect.arrayContaining(rows)));
          // The page uses AskShortRow and ThreadShortRow; the drawer uses
          // InboxCardRow and ThreadCardRow at either width.
          expect(shortRow(ask.id).querySelector("[data-inbox-row-head]") !== null).toBe(pane);
          expect(shortRow(threadId).querySelector("[data-inbox-thread-card]") !== null).toBe(!pane);
          marks.push(rows.map(marksOf));
        } finally {
          unmount();
        }
      }
      expect(marks).toEqual([
        [["Approved v1"], ["Approved v1"]],
        [["Approved v1"], ["Approved v1"]],
        [["Approved v1"], ["Approved v1"]],
      ]);
    } finally {
      width.restore();
      restore();
    }
  });

  test("a row whose entry carries no gate field draws no mark and no approval attribute", async () => {
    const restore = answerGatedRows();
    const { unmount } = renderInbox("/", { pane: false });
    try {
      await waitFor(() => expect(rowIds()).toEqual(expect.arrayContaining(rows)));
      for (const id of rows) {
        expect(marksOf(id), id).toEqual([]);
        expect(shortRow(id).textContent ?? "", id).not.toMatch(
          /Not requested|Approved v|Awaiting approval|Draft/
        );
      }
    } finally {
      unmount();
      restore();
    }
  });

  test("a step word this build does not know draws the state alone and is counted as the first step not approved", async () => {
    const restore = answerGatedRows([
      {
        approval: { latest_version: 1, state: "awaiting", waiting_on: "human" },
        artifact_id: "artifact-9",
        step: "thresholds",
      },
      approved,
    ]);
    const { unmount } = renderInbox("/", { pane: false });
    try {
      await waitFor(() => expect(rowIds()).toEqual(expect.arrayContaining(rows)));
      expect(rows.map(marksOf)).toEqual([["Awaiting approval"], ["Awaiting approval"]]);
    } finally {
      unmount();
      restore();
    }
  });

  test("an issue read with no gate field leaves the issue page's one chip", async () => {
    const spec: Artifact = {
      ...specArtifact,
      approval: { latest_version: 1, state: "awaiting", waiting_on: "human" },
    };
    const issue = { ...issueFixture, artifacts: [spec] };
    const projects: Project[] = [
      {
        created_at: "2026-09-09T00:00:00Z",
        gated_steps: ["criteria", "spec"],
        key: issue.project,
        name: "Core",
        open_asks: 0,
        proven_sessions: false,
      },
    ];
    const readProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
    const readSources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    // The shell already knows the project gates both steps. The older issue read does not.
    client.setQueryData(projectsQuery().queryKey, projects);
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <MarginProvider>
            <IssueHeader
              documentArtifact={spec}
              isClosed={false}
              issue={issue}
              priorityWrite={idlePriorityWrite}
              state={stateForIssue(undefined, issue.key)}
            />
          </MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const actions = within(await screen.findByTestId("issue-state-actions"));
      expect(actions.getAllByRole("button", { name: "Awaiting approval" })).toHaveLength(1);
      expect(actions.queryByTestId("issue-approval-steps")).toBeNull();
    } finally {
      view.unmount();
      client.clear();
      readProjects.mockRestore();
      readSources.mockRestore();
    }
  });
});

function threadsAnswer(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return {
    as_of: "2026-10-12T02:00:00Z",
    limit: 0,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  };
}

// happy-dom does not lay out or scroll the list. Model a 600 px box with 50 px rows and the
// list's 12 px gap, without importing any of the window's implementation to set it up.
const DISMISSED_ROW_PX = 50;
const DISMISSED_GAP_PX = 12;
const DISMISSED_STRIDE_PX = DISMISSED_ROW_PX + DISMISSED_GAP_PX;
const DISMISSED_BOX_PX = 600;

function dismissedThreads(count: number, from = 1): MyReplyRow[] {
  return Array.from({ length: count }, (_, index) =>
    replyRow(`d${from + index}`, { unread: false, unread_count: 0 })
  );
}

function dismissedId(n: number): string {
  return `reply:d${n}`;
}

function markOf(id: string): HTMLElement {
  return within(shortRow(id)).getByRole("checkbox");
}

function layDismissedRows(boxTestId: string, pageScroll: boolean): () => void {
  const realRect = Element.prototype.getBoundingClientRect;
  const boxSelector = `[data-testid="${boxTestId}"]`;
  const isBox = (element: Element) => element.getAttribute("data-testid") === boxTestId;
  const listIn = (box: Element) =>
    [...box.querySelectorAll("ul")].find((list) => list.querySelector("[data-inbox-row]") !== null);
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (isBox(this)) return new DOMRect(0, 0, 800, DISMISSED_BOX_PX);
    const box = this.closest<HTMLElement>(boxSelector);
    if (box === null) return realRect.call(this);
    const scrollTop = pageScroll ? window.scrollY : box.scrollTop;
    const row = this.closest("[data-inbox-row][data-index]");
    if (row !== null) {
      const top = Number(row.getAttribute("data-index")) * DISMISSED_STRIDE_PX;
      return new DOMRect(0, top - scrollTop, 800, DISMISSED_ROW_PX);
    }
    if (this === listIn(box)) return new DOMRect(0, -scrollTop, 800, 0);
    return realRect.call(this);
  });
  const sizes: Record<string, (element: HTMLElement) => number | undefined> = {
    clientHeight: (element) => (isBox(element) ? DISMISSED_BOX_PX : undefined),
    offsetHeight: (element) =>
      isBox(element)
        ? DISMISSED_BOX_PX
        : element.matches("[data-inbox-row][data-index]")
          ? DISMISSED_ROW_PX
          : undefined,
    offsetWidth: (element) => (isBox(element) ? 800 : undefined),
    scrollHeight: (element) => {
      const box =
        pageScroll && element === document.documentElement
          ? document.querySelector(boxSelector)
          : isBox(element)
            ? element
            : null;
      const list = box === null ? undefined : listIn(box);
      if (!list) return undefined;
      const drawn = list.querySelectorAll("[data-inbox-row][data-index]").length;
      const padding =
        (Number.parseFloat(list.style.paddingTop) || 0) +
        (Number.parseFloat(list.style.paddingBottom) || 0);
      return padding + Math.max(0, drawn * DISMISSED_STRIDE_PX - DISMISSED_GAP_PX);
    },
  };
  const descriptors = Object.entries(sizes).map(([name, measure]) => {
    const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get(this: HTMLElement) {
        return measure(this) ?? descriptor?.get?.call(this) ?? 0;
      },
    });
    return { descriptor, name };
  });
  return () => {
    rect.mockRestore();
    for (const { descriptor, name } of descriptors) {
      if (descriptor) Object.defineProperty(HTMLElement.prototype, name, descriptor);
      else Reflect.deleteProperty(HTMLElement.prototype, name);
    }
  };
}

async function scrollDismissed(scroller: HTMLElement | Window, top: number): Promise<void> {
  act(() => {
    if (scroller instanceof HTMLElement) scroller.scrollTop = top;
    else scroller.scrollTo({ top });
    scroller.dispatchEvent(new Event("scroll"));
  });
  await endWindowScroll();
}

function DismissedDrawer() {
  const box = useRef<HTMLElement>(null);
  return (
    <aside aria-label="Inbox" aria-modal="true" data-testid="inbox-drawer" ref={box} role="dialog">
      <Inbox
        filter={{ show: "dismissed" }}
        keymapScope={DIALOG_SCOPE}
        pane={false}
        scroller={box}
      />
    </aside>
  );
}

function openDismissed(
  pages: () => readonly (readonly MyReplyRow[])[],
  where: "page" | "narrow page" | "drawer" = "page"
) {
  const pageScroll = where === "narrow page";
  const restoreViewport = pageScroll
    ? setInboxViewport({ height: DISMISSED_BOX_PX, width: 1000 })
    : where === "page"
      ? widenToReadingPane()
      : undefined;
  const pageTop = window.scrollY;
  if (pageScroll) window.scrollTo({ top: 0 });
  const boxId = where === "drawer" ? "inbox-drawer" : "inbox-list";
  const restoreLayout = layDismissedRows(boxId, pageScroll);
  const listReplies = spyOn(api, "listMyReplies").mockImplementation(async ({ state, cursor }) => {
    if (state !== "dismissed") return threadsAnswer([]);
    const index = cursor === undefined ? 0 : Number(cursor.replace("page-", ""));
    const held = pages();
    const answer = threadsAnswer(held[index] ?? []);
    return index + 1 < held.length ? { ...answer, next_cursor: `page-${index + 1}` } : answer;
  });
  const reads = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    mockIssueReads(),
    spyOn(api, "listComments").mockResolvedValue([]),
  ];
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={[where === "drawer" ? "/agents" : "/?show=dismissed"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <main>{where === "drawer" ? <DismissedDrawer /> : <Inbox />}</main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    box: () => screen.getByTestId(boxId),
    client,
    cursors: () =>
      listReplies.mock.calls.flatMap(([query]) =>
        query?.state === "dismissed" && query.cursor !== undefined ? [query.cursor] : []
      ),
    close: () => {
      view.unmount();
      client.clear();
      listReplies.mockRestore();
      for (const read of reads) read.mockRestore();
      restoreLayout();
      if (pageScroll) window.scrollTo({ top: pageTop });
      restoreViewport?.();
    },
  };
}

describe("the Dismissed window", () => {
  test("a focused row the person scrolls out of the window is no loss: it goes, and the focus moves nowhere and nothing scrolls", async () => {
    const view = openDismissed(() => [dismissedThreads(60)]);
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(5)));
      expect(rowIds().length).toBeLessThan(60);
      const box = view.box();
      act(() => markOf(dismissedId(5)).focus());
      const moves = watchMoves();
      try {
        const top = 40 * DISMISSED_STRIDE_PX;
        await scrollDismissed(box, top);
        await afterFrameAndTasks();
        expect(rowIds()).not.toContain(dismissedId(5));
        expect(document.activeElement).toBe(document.body);
        expect(box.scrollTop).toBe(top);
        expect(moves.focused).toEqual([]);
        expect(moves.scrolled).toEqual([]);
      } finally {
        moves.restore();
      }
    } finally {
      view.close();
    }
  });

  test("in the drawer, a focused row scrolled out of the window leaves the focus on the drawer itself, with no scroll", async () => {
    const view = openDismissed(() => [dismissedThreads(60)], "drawer");
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(5)));
      expect(rowIds().length).toBeLessThan(60);
      const box = view.box();
      act(() => markOf(dismissedId(5)).focus());
      const moves = watchMoves();
      try {
        const top = 40 * DISMISSED_STRIDE_PX;
        await scrollDismissed(box, top);
        await afterFrameAndTasks();
        expect(rowIds()).not.toContain(dismissedId(5));
        expect(document.activeElement).toBe(box);
        expect(box.scrollTop).toBe(top);
        expect(moves.focused).toEqual([{ options: { preventScroll: true }, target: box }]);
        expect(moves.scrolled).toEqual([]);
      } finally {
        moves.restore();
      }
    } finally {
      view.close();
    }
  });

  test.each([
    { delta: 1, key: "j", where: "narrow page" },
    { delta: -1, key: "k", where: "drawer" },
  ] as const)("$where: $key steps from a windowed-out row", async ({ delta, key, where }) => {
    const view = openDismissed(() => [dismissedThreads(80)], where);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
      expect(selectedIds()).toEqual([]);
      const box = view.box();
      const scroller = where === "drawer" ? box : window;
      const origin = dismissedId(25);
      const target = dismissedId(25 + delta);
      await scrollDismissed(scroller, 22 * DISMISSED_STRIDE_PX);
      const mark = markOf(origin);
      act(() => mark.focus());
      expect(mark).toHaveFocus();

      const away = 68 * DISMISSED_STRIDE_PX;
      await scrollDismissed(scroller, away);
      expect(rowIds()).not.toContain(origin);
      expect(rowIds()).not.toContain(target);
      expect(document.activeElement).toBe(where === "drawer" ? box : document.body);
      expect(scroller instanceof HTMLElement ? scroller.scrollTop : scroller.scrollY).toBe(away);

      await user.keyboard(key);
      const requested = scroller instanceof HTMLElement ? scroller.scrollTop : scroller.scrollY;
      expect(requested).toBeLessThan(away);
      // happy-dom does not deliver the scroll event for the key's scroll request.
      await scrollDismissed(scroller, requested);
      expect(shortRow(target)).toHaveFocus();
      expect(selectedIds()).toEqual([]);
    } finally {
      view.close();
    }
  });

  test.each([
    "another control takes focus and blurs",
    "the origin leaves the loaded rows and returns",
    "the focused control blurs before scrolling",
  ] as const)("Dismissed roving starts at the first row when %s", async (change) => {
    const loaded = dismissedThreads(80);
    let held = loaded;
    const view = openDismissed(() => [held], "narrow page");
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
      await scrollDismissed(window, 22 * DISMISSED_STRIDE_PX);
      const mark = markOf(dismissedId(25));
      act(() => mark.focus());
      expect(mark).toHaveFocus();
      if (change === "the focused control blurs before scrolling") {
        await act(async () => mark.blur());
        expect(document.activeElement).toBe(document.body);
      }

      const away = 68 * DISMISSED_STRIDE_PX;
      await scrollDismissed(window, away);
      expect(rowIds()).not.toContain(dismissedId(25));
      expect(document.activeElement).toBe(document.body);
      if (change === "another control takes focus and blurs") {
        await user.keyboard("f");
        const search = screen.getByRole("searchbox", { name: "Search asks" });
        expect(search).toHaveFocus();
        act(() => search.blur());
      } else if (change === "the origin leaves the loaded rows and returns") {
        const queryKey = dismissedThreadsQuery().queryKey;
        const list = view.box();
        held = loaded.filter((thread) => thread.thread_id !== "d25");
        await act(() => view.client.refetchQueries({ queryKey }));
        await waitFor(() =>
          expect(list.querySelector("[data-inbox-row]")).toHaveAttribute("aria-setsize", "79")
        );
        held = loaded;
        await act(() => view.client.refetchQueries({ queryKey }));
        await waitFor(() =>
          expect(list.querySelector("[data-inbox-row]")).toHaveAttribute("aria-setsize", "80")
        );
        expect(rowIds()).not.toContain(dismissedId(25));
      }
      expect(document.activeElement).toBe(document.body);

      await user.keyboard("j");
      await scrollDismissed(window, window.scrollY);
      expect(shortRow(dismissedId(1))).toHaveFocus();
    } finally {
      view.close();
    }
  });

  test("a row scrolled out of the window is drawn again when the person scrolls back", async () => {
    const view = openDismissed(() => [dismissedThreads(60)]);
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(5)));
      const first = rowIds();
      const box = view.box();
      await scrollDismissed(box, 40 * DISMISSED_STRIDE_PX);
      expect(rowIds()).not.toContain(dismissedId(5));
      await scrollDismissed(box, 0);
      expect(rowIds()).toEqual(first);
    } finally {
      view.close();
    }
  });

  test("a row another tab restores stays drawn in its place while it stays the row under the hand, the focus inside it and nothing scrolled, and once it is not the view draws it no more", async () => {
    let held = dismissedThreads(30);
    const view = openDismissed(() => [held]);
    const user = userEvent.setup();
    try {
      const id = dismissedId(3);
      await waitFor(() => expect(rowIds()).toContain(id));
      const before = rowIds();
      const mark = markOf(id);
      act(() => mark.focus());

      held = held.filter((thread) => thread.thread_id !== "d3");
      await act(() => view.client.refetchQueries({ queryKey: dismissedThreadsQuery().queryKey }));
      await afterFrameAndTasks();
      expect(rowIds()).toEqual(before);
      expect(document.activeElement).toBe(mark);
      expect(view.box().scrollTop).toBe(0);

      const next = markOf(dismissedId(4));
      for (let pressed = 0; pressed < 20 && document.activeElement !== next; pressed += 1) {
        await user.tab();
        if (document.activeElement !== next) expect(rowIds()).toContain(id);
      }
      expect(document.activeElement).toBe(next);
      await waitFor(() => expect(rowIds()).not.toContain(id));
      expect(rowIds()).toEqual(
        held.slice(0, rowIds().length).map((row) => `reply:${row.thread_id}`)
      );
    } finally {
      view.close();
    }
  });

  test("`j` from the row in hand at the window's end draws the next row and brings it into view", async () => {
    const view = openDismissed(() => [dismissedThreads(40)]);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
      await endWindowScroll();
      const drawn = rowIds();
      expect(drawn.length).toBeLessThan(40);
      const end = drawn.at(-1) ?? "";
      const after = dismissedId(Number(end.slice("reply:d".length)) + 1);
      await user.click(shortRow(end));
      await waitFor(() => expect(selectedIds()).toEqual([end]));
      expect(rowIds()).not.toContain(after);

      await user.keyboard("j");
      const box = view.box();
      await waitFor(() => expect(box.scrollTop).toBeGreaterThan(0));
      // Report the scroll like a browser; happy-dom does not send the event itself.
      act(() => box.dispatchEvent(new Event("scroll")));
      await endWindowScroll();
      await waitFor(() => expect(selectedIds()).toEqual([after]));
      const row = shortRow(after).getBoundingClientRect();
      expect(row.top).toBeGreaterThanOrEqual(0);
      expect(row.bottom).toBeLessThanOrEqual(DISMISSED_BOX_PX);
    } finally {
      view.close();
    }
  });

  test.each([
    "focus moves to search",
    "the target leaves",
    "the origin leaves the window",
  ] as const)("an undrawn drawer step when %s", async (change) => {
    const loaded = dismissedThreads(60);
    let held = loaded;
    const view = openDismissed(() => [held], "drawer");
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
      await endWindowScroll();
      const drawn = rowIds();
      const originId = drawn.at(-1) ?? "";
      const target = dismissedId(drawn.length + 1);
      const origin = shortRow(originId);
      const box = view.box();
      const queryKey = dismissedThreadsQuery().queryKey;
      expect(rowIds()).not.toContain(target);
      act(() => origin.focus());
      await user.keyboard("j");
      const assigned = box.scrollTop;
      // happy-dom does not deliver the scroll event until this test sends it.
      expect(assigned).toBeGreaterThan(0);
      expect(rowIds()).not.toContain(target);
      expect(origin).toHaveFocus();

      const search = screen.getByRole("searchbox", { name: "Search asks" });
      if (change === "focus moves to search") {
        act(() => search.focus());
        expect(search).toHaveFocus();
      } else if (change === "the target leaves") {
        held = loaded.filter((item) => `reply:${item.thread_id}` !== target);
        await act(() => view.client.refetchQueries({ queryKey }));
        await waitFor(() => expect(origin).toHaveAttribute("aria-setsize", "59"));
        held = loaded;
        await act(() => view.client.refetchQueries({ queryKey }));
        await waitFor(() => expect(origin).toHaveAttribute("aria-setsize", "60"));
      } else {
        // A live read moves the focused row down, outside the window but still loaded.
        const moved = loaded[drawn.length - 1];
        if (moved === undefined) throw new Error("the origin must be in the loaded rows");
        held = [...loaded.filter((item) => item !== moved), moved];
        await act(() => view.client.refetchQueries({ queryKey }));
        await waitFor(() => expect(rowIds()).not.toContain(originId));
      }

      await scrollDismissed(box, assigned);
      if (change === "the origin leaves the window") {
        expect(shortRow(target)).toHaveAttribute("aria-setsize", "60");
        expect(shortRow(target)).toHaveFocus();
      } else {
        expect(rowIds()).toContain(target);
        expect(shortRow(target)).not.toHaveFocus();
        expect(change === "focus moves to search" ? search : origin).toHaveFocus();
      }
    } finally {
      view.close();
    }
  });

  test("a scroll that brings the window to the end of the loaded rows reads the next page once, with the first page's cursor", async () => {
    const view = openDismissed(() => [dismissedThreads(40), dismissedThreads(40, 41)]);
    try {
      await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
      await endWindowScroll();
      expect(view.cursors()).toEqual([]);
      const box = view.box();
      const loadedEnd = 40 * DISMISSED_STRIDE_PX - DISMISSED_GAP_PX;
      await scrollDismissed(box, loadedEnd - DISMISSED_BOX_PX);
      await afterFrameAndTasks();
      expect(view.cursors()).toEqual(["page-1"]);
      await scrollDismissed(box, loadedEnd);
      await waitFor(() => expect(rowIds()).toContain(dismissedId(50)));
      expect(view.cursors()).toEqual(["page-1"]);
    } finally {
      view.close();
    }
  });
});
