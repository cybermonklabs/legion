import {
  afterEach,
  beforeAll,
  describe,
  expect,
  jest,
  type Mock,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import {
  type ApprovalGateLine,
  type Artifact,
  type ArtifactVersionText,
  type Ask,
  type AskRead,
  type Comment,
  type CredentialPendingRow,
  type DispatchEvent,
  INBOX_DISMISSED_PAGE,
  type InboxRow,
  type Issue,
  type IssueDetails,
  type MyRepliesResponse,
  type MyReplyRow,
  type Project,
} from "@legion/contracts";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { type ProseMirrorNode, Schema } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps the row hold's bare pointerover/pointerout with a relatedTarget, the motion hold's bare pointermove and its pointerleave, a blur naming no target, the Enter presses whose survival only fireEvent reports, and the reader's wheel in the reading column, which user-event has no form for.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { flushSync } from "react-dom";
import { Link, MemoryRouter, Route, Routes, useNavigate } from "react-router-dom";
import { disarm } from "../../__tests__/armed-press";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import {
  drawnPick,
  type HeldNotifications,
  holdNotifications,
  recordCommits,
} from "../../__tests__/commits";
import { documentRow } from "../../__tests__/document-rows";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { jump, onFakeClock, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import {
  afterTask,
  OWN_SEND_SIZES,
  pressDown,
  rest,
  travel,
} from "../../__tests__/inbox-send-fixture";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { pickIn } from "../../__tests__/issue-picks";
import { expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { reloadKeepingWrites } from "../../__tests__/kept-sends-harness";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { type FocusMove, layRowsOut, watchMoves } from "../../__tests__/laid-out-rows";
import { lateEndings } from "../../__tests__/late-endings";
import {
  rows as listRows,
  optionNames,
  panelOf,
  pickNamed,
  textBoxes,
} from "../../__tests__/list-picks";
import { answerMyInbox } from "../../__tests__/network";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { refusedBeforeKey, refusedNamingNoKey } from "../../__tests__/refused-before-key";
import { statesOf } from "../../__tests__/registry-states";
import { keptBeforeReload, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { endWindowScroll, type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import {
  type AskSnoozeMark,
  answerAskAnswers,
  answerAskDeclines,
  answerAskHandOns,
  answerAskSnoozes,
  answerAskUnsnoozes,
  answerInboxDismisses,
  answerInboxReads,
  answerIssueComments,
  answerIssuePatches,
  type IssuePatchRoute,
} from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import {
  KEPT_ORDERS,
  ORDERS_WITHOUT_KEY,
  walkKeptRefusals,
} from "../../__tests__/walk-kept-refusals";
import { wholeText } from "../../__tests__/whole-text";
import { checkInThreadsKey } from "../../api/check-ins";
import {
  ApiError,
  answerAskRequest,
  api,
  askHandOnRequest,
  askSnoozeRequest,
  issuePatchRequest,
  NetworkError,
  RequestTimeoutError,
} from "../../api/client";
import { credentialPendingQuery } from "../../api/credential-pending";
import { eventRefreshTargets } from "../../api/event-refresh";
import { readState } from "../../api/page-error";
import {
  artifactRowQuery,
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myAnswersQuery,
  myInboxCountQuery,
  projectsQuery,
} from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { focusableIn, focusLost, outOfSight, pressMadeIn } from "../../components/focus-place";
import { KeymapProvider } from "../../components/KeymapProvider";
import { ViewportAnchor } from "../../components/ViewportAnchor";
import { appKeymap, DIALOG_SCOPE, takesText } from "../../hooks/keymap";
import type { DocumentRuntimeValue } from "../doc/runtime";
import { IssueHeader } from "../issue/IssueHeader";
import { stateForIssue } from "../issue/pins";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { idlePriorityWrite } from "../issue-page/shared-controls-fixture";
import { MarginProvider } from "../margin/margin-context";
import { issue as issueFixture, specArtifact } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import {
  KEYED_SEND_ATTEMPT_MS,
  SEND_DEADLINE_MS,
  SendStoppedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { plainWrite } from "../writes/write-kind";
import { answerAskInput } from "./answer-ask";
import { askCommentRequest } from "./ask-comment";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { answerEntry, answersPage } from "./done-fixture";
import { DONE_WORDS } from "./done-words";
import { Inbox } from "./Inbox";
import {
  FIXTURE_PROJECT_DEFAULT,
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
  mockCommentThreadReads,
  postedComment,
  secretRequest,
  threadsAnswer,
  withWaitingOnPerson,
} from "./inbox-fixture";
import {
  address,
  alertsSaying,
  columnPickReadsByDefault,
  filterAddress,
  handOnFromMenu,
  headings,
  holdThreadsRead,
  inboxIssue,
  inColumnsByDefault,
  markOf,
  mockIssueReads,
  mockPeople,
  movableReadingPaneWidth,
  narrowIssueOf,
  PHONE_LAYOUT_WIDTH,
  RouteProbe,
  renderInbox,
  rowIds,
  selectedIds,
  setInboxViewport,
  shortRow,
  soon,
  widenToReadingPane,
} from "./inbox-page-fixture";
import { buildInboxPath, type InboxRoute } from "./inbox-route";
import { dismissedId, dismissedThreads, layDismissedRows } from "./inbox-window-fixture";
import { SnoozeControl } from "./SnoozeControl";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  setSystemTime();
});

const mocks = installInboxApiMocks();
columnPickReadsByDefault();
inColumnsByDefault();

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
  const view = render(
    <MemoryRouter initialEntries={[`/?assignee=${FIXTURE_PROJECT_DEFAULT}`]}>
      <QueryClientProvider client={queryClient}>
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const list = await screen.findByTestId("inbox-list");
    await within(list).findByText("CORE · Design notes");
    expect(within(list).getByRole("link", { name: "CORE · Design notes" })).toHaveAttribute(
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
    await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
    expect(headings()).toEqual(["Waiting on you (2)"]);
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
    expect(screen.queryByRole("button", { name: /^Remove Asks from / })).not.toBeInTheDocument();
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
    expect(screen.getByRole("button", { name: "Blocked on you: 2 items, oldest 2d" })).toBeTruthy();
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
    expect(within(emptyState).queryByRole("button")).not.toBeInTheDocument();
    expect(screen.queryByText(/Blocked on you:/)).not.toBeInTheDocument();
  } finally {
    emptyView.unmount();
    emptyInbox.mockRestore();
  }
});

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

test("below the split width with no row open, `y` reads as moving nobody on a thread row and as moving the reader on an ask's short row", async () => {
  const restoreViewport = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const threads = holdThreadsRead();
  const { unmount } = renderInbox("/", { asksReadBefore: rows });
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
    restoreViewport();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a credential request alone is listed and counted by the Blocked on you control, and nothing says nothing needs you", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  mocks.getCredentialPending.mockResolvedValue({ pending: [secretRequest()] });
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const { unmount } = renderInbox();
  try {
    const request = await screen.findByRole("link", { name: /Secret request.*DEMO_API_KEY/s });
    expect(request).toHaveAttribute("href", "https://secrets.example.com/approve/record-1");
    expect(screen.getByRole("button", { name: "Blocked on you: 1 item, oldest 3h" })).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Inbox empty state" })).not.toBeInTheDocument();
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
  } finally {
    unmount();
    getCredentialCapabilities.mockRestore();
    getInbox.mockRestore();
  }
});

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
    const blocked = screen.getByRole("button", { name: "Blocked on you" });
    expect(blocked).toHaveTextContent(/^Blocked on you$/);
    expect(blocked).toHaveAttribute("aria-pressed", "false");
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

test("the Blocked on you control counts credential requests beside the asks waiting on you, oldest of either", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([
    issueAsk({ created_at: new Date().toISOString() }),
  ]);
  mocks.getCredentialPending.mockResolvedValue({
    pending: [
      secretRequest({ requested_at: new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString() }),
    ],
  });
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const { unmount } = renderInbox();
  try {
    await screen.findByRole("link", { name: /Secret request.*DEMO_API_KEY/s });
    expect(
      await screen.findByRole("button", { name: "Blocked on you: 2 items, oldest 2d" })
    ).toBeTruthy();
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

test("the switch's count is the needs-you count, and no number while it is not known", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const listed = Promise.withResolvers<{ pending: CredentialPendingRow[] }>();
  mocks.getCredentialPending.mockReturnValue(listed.promise);
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const { unmount } = renderInbox();
  try {
    const control = await screen.findByRole("button", { name: "Blocked on you" });
    expect(control.textContent).toBe("Blocked on you");
    expect(control).toHaveAttribute("title", "Blocked on you");
    expect(screen.queryByText(/Blocked on you · \d/)).not.toBeInTheDocument();

    listed.resolve({ pending: [secretRequest()] });
    const counted = await screen.findByRole("button", {
      name: /^Blocked on you: 2 items, oldest /,
    });
    expect(counted.textContent).toBe("Blocked on you 2");
  } finally {
    unmount();
    getCredentialCapabilities.mockRestore();
    getInbox.mockRestore();
  }
});

test("in a window of 1024 to 1279 px, Blocked on you shows You and its count, and More ticks Done while it is open", async () => {
  const user = userEvent.setup();
  const restoreWidth = setInboxViewport({ width: 1100 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const { unmount } = renderInbox();
  try {
    const blocked = await screen.findByRole("button", {
      name: /^Blocked on you: 1 item, oldest /,
    });
    expect(blocked.textContent).toBe("You 1");

    const bar = blocked.closest<HTMLElement>("[data-control='control-row']");
    if (bar === null) throw new Error("Blocked on you stands in no bar");
    await user.click(within(bar).getByRole("button", { name: "More" }));
    const done = await screen.findByRole("menuitemcheckbox", { name: "Done" });
    expect(done).toHaveAttribute("aria-checked", "false");
    await user.click(done);
    await waitFor(() => expect(done).toHaveAttribute("aria-checked", "true"));
  } finally {
    unmount();
    restoreWidth();
    getInbox.mockRestore();
  }
});

test.each([1024, 1279])(
  "beside the column at %i px Blocked on you draws its short words at one size, and More ticks Done",
  async (width) => {
    const user = userEvent.setup();
    const restoreViewport = setInboxViewport({ width });
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
    const listed = Promise.withResolvers<{ pending: CredentialPendingRow[] }>();
    mocks.getCredentialPending.mockReturnValue(listed.promise);
    const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: false,
    });
    const listMyAnswers = spyOn(api, "listMyAnswers").mockResolvedValue(answersPage([]));
    const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue(threadsAnswer([]));
    const { unmount } = renderInbox();
    const hidden = (control: HTMLElement) =>
      control.querySelector<HTMLElement>("[aria-hidden='true']");
    const doneItem = () => screen.getByRole("menuitemcheckbox", { name: "Done" });
    try {
      const waiting = await screen.findByRole("button", { name: "Blocked on you" });
      expect(waiting.textContent).toBe("You");
      expect(hidden(waiting)).toHaveClass("text-xs", "tabular-nums");

      listed.resolve({ pending: [secretRequest()] });
      const counted = await screen.findByRole("button", {
        name: /^Blocked on you: 2 items, oldest /,
      });
      expect(counted.textContent).toBe("You 2");
      expect(hidden(counted)).toHaveClass("text-xs", "tabular-nums");

      const [more] = screen
        .getAllByRole("button", { name: "More" })
        .filter((button) => button.getAttribute("data-control") === "more-menu");
      if (more === undefined) throw new Error("the bar drew no More");
      await user.click(more);
      expect(doneItem()).toHaveAttribute("aria-checked", "false");
      expect(hidden(doneItem())).toBeNull();

      await user.click(doneItem());
      await waitFor(() => expect(doneItem()).toHaveAttribute("aria-checked", "true"));
      expect(hidden(doneItem())).toBeVisible();
    } finally {
      unmount();
      listMyReplies.mockRestore();
      listMyAnswers.mockRestore();
      getCredentialCapabilities.mockRestore();
      getInbox.mockRestore();
      restoreViewport();
    }
  }
);

test("Blocked on you draws no number after the credential list's first read failed", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  mocks.getCredentialPending.mockRejectedValue(
    new ApiError(503, { code: "AGENT_SECRETS_UNAVAILABLE" })
  );
  const { unmount } = renderInbox();
  try {
    expect(await screen.findByText("Couldn't load credential requests.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Blocked on you" }).textContent).toBe(
      "Blocked on you"
    );
  } finally {
    unmount();
    getInbox.mockRestore();
  }
});

test("Inbox narrows to one agent's asks from ?agent and clears back to the whole inbox", async () => {
  const user = userEvent.setup();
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
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([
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
    ])
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/?agent=session-1&group=waiting-on"]}>
      <QueryClientProvider client={queryClient}>
        <RouteProbe />
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const list = await screen.findByTestId("inbox-list");
    await within(list).findByText("Planner question");
    expect(within(list).getByText("Planner waits on alice")).toBeTruthy();
    expect(screen.queryByText("Reviewer question")).not.toBeInTheDocument();
    expect(
      within(list)
        .getAllByRole("heading", { level: 2 })
        .map((heading) => heading.textContent)
    ).toEqual(["Waiting on you (1)", "Waiting on agents (1)"]);
    const chip = await agentRow(user, "Planner");
    expect(chip.textContent).toBe("AgentPlanner×");
    const live = within(screen.getByRole("dialog", { name: "Filter" })).getByRole("link", {
      name: "Open live conversation with Planner",
    });
    expect(live).toHaveAttribute("href", "/agents/session-1/live");
    expect(chip.contains(live)).toBe(false);
    expect(screen.queryByRole("group", { name: "Inbox section" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Blocked on you\b/ })).not.toBeInTheDocument();

    await user.click(chip);
    await waitFor(() => expect(filterAddress()).toBe("/"));
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an address with an agent and section=needs-you lists every ask of the agent's and drops section with a replace", async () => {
  const user = userEvent.setup();
  const fromPlanner = issueAsk({ id: "ask-planner", question: "Planner question" });
  const plannerWaits = issueAsk({
    id: "ask-planner-waits",
    last_reply: { author: { id: "alice", kind: "user" }, created_at: new Date().toISOString() },

    waiting_on: "agent",
    question: "Planner waits on alice",
  });
  const rows = [fromPlanner, plannerWaits];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const { unmount } = renderInbox(
    ["/agents", "/?agent=session-1&section=needs-you&group=waiting-on"],
    { routed: true }
  );

  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Planner question");
    await waitFor(() => expect(filterAddress()).toBe("/?agent=session-1&group=waiting-on"));
    const list = within(screen.getByTestId("inbox-list"));
    expect(list.getByText("Planner waits on alice")).toBeTruthy();
    expect(
      list.getAllByRole("heading", { level: 2 }).map((heading) => heading.textContent)
    ).toEqual(["Waiting on you (1)", "Waiting on agents (1)"]);
    expect((await agentRow(user, "session:session-…")).textContent).toBe("Agentsession:session-…×");
    expect(screen.queryByRole("group", { name: "Inbox section" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe("/agents"));
  } finally {
    unmount();
    listAgentStates.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox filtered to an agent with no open asks says so and still offers to clear", async () => {
  const user = userEvent.setup();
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
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const view = render(
    <MemoryRouter initialEntries={["/?agent=idle-session"]}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <RouteProbe />
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
    expect(within(emptyState).getByText("No open asks from session:idle-ses…")).toBeTruthy();
    expect(screen.queryByText("Which approach?")).not.toBeInTheDocument();
    await user.click(await agentRow(user, "session:idle-ses…"));
    await waitFor(() => expect(filterAddress()).toBe("/"));
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

function plannerAgents(title = "Planner") {
  return spyOn(api, "listAgentStates").mockImplementation(
    statesOf([
      {
        capabilities: [],
        dir: "/w",
        host: "m",
        last_activity: null,
        last_seen: Date.now(),
        machine_id: "m",
        open_asks: 1,
        roles: [],
        session_id: "session-1",
        state: "live",
        title,
      },
    ])
  );
}

test("an agent title longer than its Filter row is cut there, whole in its tooltip, beside its live link", async () => {
  const user = userEvent.setup();
  const title = `Planner of ${"the release train ".repeat(12).trim()}`;
  const fromPlanner = issueAsk({ id: "ask-planner", question: "Planner question" });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([fromPlanner]);
  const getAsk = mockAskReads([fromPlanner]);
  const listAgentStates = plannerAgents(title);
  const view = render(
    <MemoryRouter initialEntries={["/?agent=session-1"]}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Planner question");
    const row = await agentRow(user, title);
    await waitFor(() => expect(row.textContent).toBe(`Agent${title}×`));
    const value = Array.from(row.querySelectorAll<HTMLElement>("[title]")).find(
      (part) => part.textContent === title
    );
    expect(value?.getAttribute("title")).toBe(title);
    expect(value?.className).toContain("truncate");
    const live = within(screen.getByRole("dialog", { name: "Filter" })).getByRole("link", {
      name: `Open live conversation with ${title}`,
    });
    expect(row.contains(live)).toBe(false);
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the agent narrowing is a row of the Filter panel, and its press leaves for the Inbox it narrowed as a link does", async () => {
  const user = userEvent.setup();
  const rows = [issueAsk({ id: "ask-planner", question: "Planner question" })];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listAgentStates = plannerAgents();
  const narrowed = "/?agent=session-1&q=Planner&assignee=everyone&group=waiting-on&type=question";
  const { unmount } = renderInbox(["/agents", narrowed]);
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Planner question");
    const chip = await agentRow(user, "Planner");
    expect(chip.textContent).toBe("AgentPlanner×");

    await user.click(chip);
    await waitFor(() => expect(filterAddress()).toBe("/?q=Planner&assignee=everyone"));
    expect(screen.queryByLabelText("Remove Asks from Planner filter")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(filterAddress()).toBe(narrowed));
  } finally {
    unmount();
    listAgentStates.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("under a host that owns the filter, the agent row's press tells the host and leaves the address", async () => {
  const user = userEvent.setup();
  const rows = [issueAsk({ id: "ask-planner", question: "Planner question" })];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listAgentStates = plannerAgents();
  const changes: InboxRoute[] = [];
  const view = render(
    <MemoryRouter initialEntries={["/agents"]}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <RouteProbe />
        <Inbox
          filter={{ agent: "session-1", assignees: [], group: "waiting-on", q: "Planner" }}
          keymapScope={DIALOG_SCOPE}
          onFilterChange={(next) => changes.push(next)}
          pane={false}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Planner question");
    await user.click(await agentRow(user, "Planner"));
    expect(changes).toEqual([{ assignees: [], item: undefined, q: "Planner" }]);
    expect(screen.getByTestId("location").textContent).toBe("/agents");
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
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
    expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]);
    expect(moved.closest("[data-inbox-section]")?.getAttribute("data-inbox-section")).toBe("human");
    expect(screen.getByTestId("turn-ask-b").textContent).toBe("Waiting on session:session-…");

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
  const createComment = answerIssueComments().mockImplementation(async (issueKey, input) => {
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
    await user.click(within(card).getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Ask back" }));
    const askBack = within(card).getByRole("button", { name: "More actions" });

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

    threadB = answeredB;
    await act(async () => {
      queryClient.setQueryData<InboxRow[]>(["inbox"], [askA]);
      await queryClient.invalidateQueries({ queryKey: ["ask-thread", "ask-b"] });
    });

    const kept = await screen.findByTestId("ask-ask-b");
    expect(kept.closest("[data-inbox-row]")).toBe(row);
    expect(within(kept).getByText("bob")).toBeTruthy();
    expect(await within(kept).findByText("JSON, always.")).toBeTruthy();
    expect(row).toHaveFocus();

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

test("an ask answered elsewhere while the reader's focus is in its form hands the focus to its own row, which stays in the list with its record", async () => {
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
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <main>
          <Inbox pane={false} />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const card = await screen.findByTestId("ask-ask-b");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-b row missing");
    const field = within(card).getByLabelText("Your answer");
    await user.click(field);
    await afterFrameAndTasks();
    expect(field).toHaveFocus();

    threadB = answeredB;
    await act(async () => {
      queryClient.setQueryData<InboxRow[]>(["inbox"], [askA]);
      await queryClient.invalidateQueries({ queryKey: ["ask-thread", "ask-b"] });
    });
    const kept = await screen.findByTestId("ask-ask-b");
    expect(await within(kept).findByText("JSON, always.")).toBeTruthy();
    expect(field).not.toBeInTheDocument();
    await afterFrameAndTasks();

    expect(row).toHaveFocus();
    expect(kept.closest("[data-inbox-row]")).toBe(row);
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(scrolls).toEqual([]);
  } finally {
    view.unmount();
    stopWatching();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("in the list, an ask answered elsewhere under the reader's focus keeps it on the ask's own row, and j then focuses the next row", async () => {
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
    question: "Which owner?",
  });
  const answeredB: InboxRow = {
    ...askB,
    answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "JSON, always.", user: "bob" },
    state: "answered",
  };
  let threadB = askB;
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB, askC]);
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    ask: id === askB.id ? threadB : id === askC.id ? askC : askA,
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
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  const { queryClient, unmount } = renderInbox("/", { pane: false });

  try {
    const card = await screen.findByTestId("ask-ask-b");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-b row missing");
    const field = within(card).getByLabelText("Your answer");
    await user.click(field);
    await afterFrameAndTasks();
    expect(field).toHaveFocus();

    threadB = answeredB;
    await act(async () => {
      queryClient.setQueryData<InboxRow[]>(["inbox"], [askA, askC]);
      await queryClient.invalidateQueries({ queryKey: ["ask-thread", "ask-b"] });
    });
    const kept = await screen.findByTestId("ask-ask-b");
    expect(await within(kept).findByText("JSON, always.")).toBeTruthy();
    expect(field).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(row).toHaveFocus();
    expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]);
    expect(scrolls).toEqual([]);

    await user.keyboard("j");
    expect(shortRow("ask-c")).toHaveFocus();
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-c"]));
    expect(scrolls).toEqual([]);
  } finally {
    unmount();
    stopWatching();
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
  const answerAsk = answerAskAnswers().mockImplementation(async () => {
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
    const precedingHead = preceding.querySelector<HTMLElement>("[data-ask-card-head]");
    if (precedingHead === null) throw new Error("The preceding question drew no head");
    const precedingControl = focusableIn(precedingHead)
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
  const answerAsk = answerAskAnswers().mockResolvedValue({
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
  const answerAsk = answerAskAnswers()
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

test.each(["Answer", "Reply"] as const)(
  "a focused drawer %s keeps its row, form, draft and focus when a read omits the row before the write is refused",
  async (action) => {
    const user = userEvent.setup();
    const ask = inboxIssue(
      "ask-a",
      "CORE-1",
      "Which approach?",
      action === "Reply"
        ? {
            answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "Ship it.", user: "bob" },
            state: "answered",
          }
        : {}
    );
    const next = inboxIssue("ask-b", "CORE-2", "Which format?");
    const thread = replyRow(ask.id, {
      issue: { key: "CORE-1", title: "First issue" },
      kind: "ask",
      ref: "/issues/CORE-1/asks/ask-a",
      subject: ask.question,
    });
    const id = action === "Answer" ? ask.id : `reply:${ask.id}`;
    const rows = action === "Answer" ? [ask, next] : [next];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads([ask, next]);
    const getIssue = mockIssueReads();
    const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue(
      threadsAnswer(action === "Reply" ? [thread] : [])
    );
    const refusal = Promise.withResolvers<never>();
    const answerAsk = answerAskAnswers().mockReturnValue(refusal.promise);
    const createComment = answerIssueComments().mockReturnValue(refusal.promise);
    const write = action === "Answer" ? answerAsk : createComment;
    const { queryClient, unmount } = renderInbox("/?group=none", { pane: false });
    try {
      await waitFor(() => expect(rowIds()).toEqual([id, next.id]));
      const row = shortRow(id);
      const fieldName = action === "Answer" ? "Your answer" : "Reply";
      const field = await within(row).findByRole("textbox", { name: fieldName });
      await user.click(field);
      await user.paste("Keep this draft visible.");
      const send = within(row).getByRole<HTMLButtonElement>("button", { name: action });
      const form = send.closest("form");
      if (form === null) throw new Error(`${action} form missing`);
      act(() => send.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(write).toHaveBeenCalledTimes(1));
      const busy = action === "Answer" ? "Answering…" : "Replying…";
      expect(heldNotDisabled(send, busy)).toBe(true);
      expect(send).toHaveFocus();

      getInbox.mockResolvedValue([{ ...next, question: "Which format after the read?" }]);
      listMyReplies.mockResolvedValue(threadsAnswer([]));
      await act(async () => queryClient.invalidateQueries());
      await within(shortRow(next.id)).findByText("Which format after the read?");
      expect(rowIds()).toEqual([id, next.id]);
      expect(shortRow(id)).toBe(row);
      expect(row).toContainElement(form);
      expect(within(form).getByRole("textbox", { name: fieldName })).toBe(field);
      expect(field).toHaveValue("Keep this draft visible.");
      expect(heldNotDisabled(send, busy)).toBe(true);
      expect(send).toHaveFocus();

      await act(async () => {
        refusal.reject(new ApiError(400, { error: "Dispatch refused this send." }));
        await refusal.promise.catch(() => undefined);
      });
      expect(await within(form).findByRole("alert")).toHaveTextContent(
        "Dispatch refused this send."
      );
      await afterFrameAndTasks();
      expect(rowIds()).toEqual([id, next.id]);
      expect(shortRow(id)).toBe(row);
      expect(row).toContainElement(form);
      expect(within(form).getByRole("textbox", { name: fieldName })).toBe(field);
      expect(field).toHaveValue("Keep this draft visible.");
      expect(within(form).getByRole("button", { name: action })).toBe(send);
      expect(send).toHaveFocus();
      expect(within(form).getByRole("button", { name: "Retry" })).toBeInTheDocument();
    } finally {
      unmount();
      createComment.mockRestore();
      answerAsk.mockRestore();
      listMyReplies.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each([false, true])(
  "a later refused Decline keeps its row, dialog, note and focus when the earlier Answer's read drops the ask (pane=%j)",
  async (pane) => {
    const width = movableReadingPaneWidth(1440);
    const user = userEvent.setup();
    const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
      options: [{ label: "Ship" }],
    });
    const second = inboxIssue("ask-b", "CORE-2", "Which format?");
    const response = Promise.withResolvers<InboxRow>();
    const refusal = Promise.withResolvers<never>();
    const read = Promise.withResolvers<InboxRow[]>();
    const getInbox = spyOn(api, "getInbox")
      .mockResolvedValueOnce([first, second])
      .mockReturnValue(read.promise);
    const getAsk = mockAskReads([first, second]);
    const getIssue = mockIssueReads();
    const answerAsk = answerAskAnswers().mockReturnValue(response.promise);
    const declineAsk = answerAskDeclines().mockReturnValue(refusal.promise);
    const { unmount } = renderInbox("/?item=ask-a", { pane });
    try {
      const card = within(await screen.findByTestId("ask-ask-a"));
      await user.click(await card.findByRole("radio", { name: "Ship" }));
      await user.click(card.getByRole("button", { name: "Answer" }));
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      await user.click(card.getByRole("button", { name: "More actions" }));
      await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
      const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
      const note = within(dialog).getByLabelText("Note (optional)");
      await user.type(note, "Not mine to decide.");
      const decline = within(dialog).getByRole("button", { name: "Decline to answer" });
      act(() => decline.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(declineAsk).toHaveBeenCalledTimes(1));

      await act(async () => {
        response.resolve({
          ...first,
          answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
          state: "answered",
        });
        await response.promise;
      });
      await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
      await act(async () => {
        refusal.reject(new ApiError(409, { code: "ASK_CLOSED", error: "This ask is answered." }));
        await refusal.promise.catch(() => undefined);
      });
      expect(await within(dialog).findByRole("alert")).toHaveTextContent("This ask is answered.");

      await act(async () => read.resolve([second]));
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      expect(rowIds()).toEqual([first.id, second.id]);
      expect(screen.getByRole("dialog", { name: "Decline to answer" })).toBe(dialog);
      expect(note).toHaveValue("Not mine to decide.");
      expect(within(dialog).getByRole("alert")).toHaveTextContent("This ask is answered.");
      expect(decline).toHaveFocus();
      expect(answerAsk).toHaveBeenCalledTimes(1);
      expect(declineAsk).toHaveBeenCalledTimes(1);

      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      await waitFor(() => expect(rowIds()).toEqual([second.id]));
      expect(screen.queryByRole("dialog", { name: "Decline to answer" })).not.toBeInTheDocument();
    } finally {
      unmount();
      declineAsk.mockRestore();
      answerAsk.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
      width.restore();
    }
  }
);

function drawnPriority(scope: string, issueKey: string): string {
  const trigger = [
    ...document.querySelectorAll<HTMLElement>(`${scope} [aria-haspopup="listbox"]`),
  ].find((node) => {
    const [named = ""] = node.getAttribute("aria-labelledby")?.split(" ") ?? [];
    return document.getElementById(named)?.textContent === `Priority of ${issueKey}`;
  });
  return trigger === undefined ? "(none)" : drawnPick(trigger);
}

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
    const priority = within(row).getByRole("button", { name: pickNamed("Priority of CORE-1") });
    await user.click(priority);
    const p2 = within(panelOf(priority)).getByRole("option", { name: "P2" });
    const fromPick = commits.markAt(p2, "click");
    notifications = holdNotifications();
    await user.click(p2);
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

    expect(rowIds()).toContain("ask-p1");
    expect(fromPick().map(({ drawn }) => drawn)).toEqual(fromPick().map(() => "P2 P2"));
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a priority pick that takes the row under the reader's hand out of the priority filter keeps the row where the reader saw it, alone in its band", async () => {
  const user = userEvent.setup();
  const ask = inboxIssue("ask-p1", "CORE-1", "Ship it at P1?", { priority: 1 });
  const other = inboxIssue("ask-p2", "CORE-2", "Which format?", { priority: 2 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask, other]);
  const getAsk = mockAskReads([ask, other]);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const commits = recordCommits<null>(() => drawnPriority('[data-inbox-row="ask-p1"]', "CORE-1"));
  const { queryClient, unmount } = renderInbox("/?priority=P1,P2", { commits, pane: false });
  let notifications: HeldNotifications | undefined;
  try {
    await screen.findByText("Ship it at P1?");
    expect(headings()).toEqual(["P1 (1)", "P2 (1)"]);
    expect(rowIds()).toEqual(["ask-p1", "ask-p2"]);
    const row = rowOf("ask-p1");
    // user-event's hover sends a fixed mouse sequence; the row's hold reads this pointerover alone.
    fireEvent.pointerOver(row);
    const priority = within(row).getByRole("button", { name: pickNamed("Priority of CORE-1") });
    await user.click(priority);
    const p3 = within(panelOf(priority)).getByRole("option", { name: "P3" });
    const fromPick = commits.markAt(p3, "click");
    notifications = holdNotifications();
    await user.click(p3);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 3 }, keyedAttempt)
    );
    notifications.tell();
    const reads = getInbox.mock.calls.length;
    getInbox.mockResolvedValue([{ ...ask, priority: 3 }, other]);
    await act(async () => {
      save.resolve({ ...narrowIssueOf(ask, "alice"), priority: 3 });
      await save.promise;
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(reads));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));

    expect(rowIds()).toContain("ask-p1");
    expect(fromPick().map(({ drawn }) => drawn)).toEqual(fromPick().map(() => "P3 P3"));
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the reader's own change of the assignee filter takes the row under their hand away at once, though a second row shares its band", async () => {
  const mine = issueAsk({ id: "ask-mine", question: "Mine to answer?" });
  const orphan = issueAsk(
    {
      id: "ask-orphan",
      issue: { assignee: null, key: "CORE-3", title: "Nobody's issue" },
      issue_key: "CORE-3",
      question: "Orphan question?",
    },
    null
  );
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([mine, orphan]);
  const getAsk = mockAskReads([mine, orphan]);
  const unassigned = buildInboxPath({ assignees: ["unassigned"] });
  const { unmount } = renderInbox([
    unassigned,
    buildInboxPath({ assignees: ["alice", "unassigned"] }),
  ]);
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Mine to answer?");
    expect(headings()).toEqual(["No priority (2)"]);
    expect([...rowIds()].sort()).toEqual(["ask-mine", "ask-orphan"]);
    // user-event's hover sends a fixed mouse sequence; the row's hold reads this pointerover alone.
    fireEvent.pointerOver(shortRow("ask-mine"));
    // The reader goes back to the Unassigned list, the pointer still on their own row.
    fireEvent.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(filterAddress()).toBe(unassigned));
    expect(rowIds()).toEqual(["ask-orphan"]);
    expect(headings()).toEqual(["No priority (1)"]);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a priority pick that moves the row under the reader's hand out of a band it was alone in keeps the row, its band and the focus on its trigger", async () => {
  const user = userEvent.setup();
  const alone = inboxIssue("ask-p2", "CORE-1", "Ship it at P2?", { priority: 2 });
  const other = inboxIssue("ask-p1", "CORE-2", "Which format?", { priority: 1 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([alone, other]);
  const getAsk = mockAskReads([alone, other]);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { queryClient, unmount } = renderInbox("/", { pane: false });
  try {
    await screen.findByText("Ship it at P2?");
    const row = rowOf("ask-p2");
    const trigger = within(row).getByRole("button", { name: pickNamed("Priority of CORE-1") });
    await user.click(trigger);
    await user.keyboard("p0");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 0 }, keyedAttempt)
    );
    expect(rowOf("ask-p2"), "the row was drawn anew").toBe(row);
    expect(trigger, "the pick left the focus off the row's priority").toHaveFocus();
    expect(
      headings().some((heading) => heading.startsWith("P2")),
      "the P2 band went"
    ).toBe(true);

    const reads = getInbox.mock.calls.length;
    getInbox.mockResolvedValue([{ ...alone, priority: 0 }, other]);
    await act(async () => {
      save.resolve({ ...narrowIssueOf(alone, "alice"), priority: 0 });
      await save.promise;
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(reads));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(rowOf("ask-p2"), "the row was drawn anew once the save landed").toBe(row);
    expect(trigger, "the landing left the focus off the row's priority").toHaveFocus();
    expect(trigger).toHaveAccessibleName("Priority of CORE-1 P0");
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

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
    const priority = within(pane).getByRole("button", { name: pickNamed("Priority of CORE-1") });
    await user.click(priority);
    const p2 = within(panelOf(priority)).getByRole("option", { name: "P2" });
    const fromPick = commits.markAt(p2, "click");
    notifications = holdNotifications();
    await user.click(p2);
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

    expect(rowIds()).toEqual(["ask-b"]);
    expect(fromPick().map(({ drawn }) => drawn)).toEqual(fromPick().map(() => "P2 P2"));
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

test("Priority hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 });
  const second = inboxIssue("ask-b", "CORE-2", "Which format?", { priority: 1 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([first, second]);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockReturnValue(save.promise);
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInboxFocusRegion("/?priority=P1", true);
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const priority = within(pane).getByRole("button", { name: pickNamed("Priority of CORE-1") });
    await user.click(priority);
    await user.click(within(panelOf(priority)).getByRole("option", { name: "P2" }));
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    getInbox.mockResolvedValue([{ ...first, priority: 2 }, second]);
    await act(async () => save.resolve({ ...narrowIssueOf(first, "alice"), priority: 2 }));
    await afterFrameAndTasks();
    expect(priority).not.toBeInTheDocument();
    const nextPane = within(screen.getByTestId("inbox-pane"));
    expect(nextPane.getByRole("link", { name: "CORE-2 CORE-2 title" })).toBeTruthy();
    expect(document.activeElement).toBe(nextPane.getByTestId("inbox-pane-scroller"));
  } finally {
    save.resolve({ ...narrowIssueOf(first, "alice"), priority: 2 });
    unmount();
    stopFixup();
    narrow();
    patch.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

async function pickP2FromKeys(user: UserEvent, priority: HTMLElement): Promise<void> {
  act(() => priority.focus());
  await user.keyboard("{Enter}");
  await user.keyboard("{ArrowDown}");
  await user.keyboard("{Enter}");
}

async function pickedBeforeReload(user: UserEvent, sent: () => void): Promise<QueryClient> {
  const { unmount } = renderInbox("/?priority=P1", { client: signedInClient() });
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await pickP2FromKeys(
      user,
      within(pane).getByRole("button", { name: pickNamed("Priority of CORE-1") })
    );
    await waitFor(sent);
  } catch (error) {
    unmount();
    throw error;
  }
  reloadKeepingWrites(unmount);
  return signedInClient();
}

interface PriorityPickParts {
  readonly first: InboxRow;
  readonly patch: Mock<IssuePatchRoute>;
  readonly save: {
    readonly promise: Promise<Issue>;
    readonly reject: (reason: unknown) => void;
    readonly resolve: (issue: Issue) => void;
  };
  readonly user: UserEvent;
}

interface PriorityPickCase {
  readonly end: (parts: PriorityPickParts, client: QueryClient) => Promise<void>;
  readonly pick: (
    parts: PriorityPickParts,
    client: QueryClient,
    priority: HTMLElement
  ) => Promise<void>;
  readonly setUp: (parts: PriorityPickParts) => Promise<QueryClient>;
}

test.each<[string, PriorityPickCase]>([
  [
    "refused",
    {
      end: async ({ save }) => {
        await act(async () => {
          save.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" }));
          await save.promise.catch(() => undefined);
        });
      },
      pick: ({ user }, _client, priority) => pickP2FromKeys(user, priority),
      setUp: async () => signedInClient(),
    },
  ],
  [
    "discarded",
    {
      end: async (_parts, client) => {
        const waiting = writesOf(client)
          .rows()
          .find((write) => write.status === "queued");
        if (waiting === undefined) throw new Error("no pick waits its turn");
        await act(async () => {
          writesOf(client).discard(waiting.id);
        });
      },
      pick: ({ user }, client, priority) => {
        act(() => {
          void writesOf(client)
            .run({
              detail: null,
              kind: plainWrite,
              label: "CORE-1 set to done",
              presentation: "indicator",
              request: issuePatchRequest("CORE-1", { status: "done" }),
              target: "issue:CORE-1",
            })
            .catch(() => undefined);
        });
        return pickP2FromKeys(user, priority);
      },
      setUp: async () => signedInClient(),
    },
  ],
  [
    "resumed",
    {
      end: async ({ first, save }) => {
        await act(async () => {
          save.resolve({ ...narrowIssueOf(first, "alice"), priority: 2 });
          await save.promise;
        });
      },
      pick: async (_parts, client, priority) => {
        act(() => priority.focus());
        await act(async () => {
          writesOf(client).resume("alice");
        });
      },
      setUp: ({ patch, user }) => {
        patch.mockImplementationOnce(() => new Promise<never>(() => {}));
        return pickedBeforeReload(user, () => expect(patch).toHaveBeenCalledTimes(1));
      },
    },
  ],
])(
  "a Priority pick %s takes nothing, so the open last row another page's priority keeps out of the filter leaves the focus on the body",
  async (_case, { end, pick, setUp }) => {
    const user = userEvent.setup();
    const narrow = widenToReadingPane();
    const first = inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 });
    const second = inboxIssue("ask-b", "CORE-2", "Which format?", { priority: 2 });
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([first, second]);
    const getAsk = mockAskReads([first, second]);
    const getIssue = mockIssueReads();
    const save = Promise.withResolvers<Issue>();
    const patch = answerIssuePatches().mockReturnValue(save.promise);
    const stopFixup = emulateChromiumFocusFixup();
    const parts = { first, patch, save, user };
    const client = await setUp(parts);
    const { unmount } = renderInbox("/?priority=P1", { client });
    try {
      const pane = await screen.findByTestId("inbox-pane");
      // user-event's hover sends a fixed mouse sequence; the row's hold reads this pointerover alone.
      fireEvent.pointerOver(shortRow("ask-a"));
      const priority = within(pane).getByRole("button", { name: pickNamed("Priority of CORE-1") });
      const sent = patch.mock.calls.length;
      await pick(parts, client, priority);
      await waitFor(() => expect(patch).toHaveBeenCalledTimes(sent + 1));
      getInbox.mockResolvedValue([{ ...first, priority: 3 }, second]);
      await act(async () => {
        await client.refetchQueries({ queryKey: ["inbox"] });
      });
      await end(parts, client);
      await afterFrameAndTasks();
      expect(rowIds(), "the pointer keeps the row past the pick's end").toEqual(["ask-a"]);
      expect(priority).toHaveFocus();

      // user-event's unhover can set no relatedTarget, which is what the row's release reads.
      const held = shortRow("ask-a");
      fireEvent.pointerOut(held, { relatedTarget: document.body });
      fireEvent.pointerLeave(held);
      await afterFrameAndTasks();
      expect({
        column: screen.queryByTestId("inbox-pane"),
        onBody: document.activeElement === document.body,
        rows: rowIds(),
      }).toEqual({ column: null, onBody: true, rows: [] });
    } finally {
      unmount();
      stopFixup();
      narrow();
      patch.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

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

    const priority = within(rowOf("ask-p1")).getByRole("button", {
      name: pickNamed("Priority of CORE-1"),
    });
    await user.click(priority);
    const p2 = within(panelOf(priority)).getByRole("option", { name: "P2" });
    const fromPick = commits.markAt(p2, "click");
    notifications = holdNotifications();
    await user.click(p2);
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
    expect(fromPick().map(({ drawn }) => drawn)).toEqual(fromPick().map(() => "P2 P2"));
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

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

test("pasting past the Inbox search cap drops an emoji that would be split in the address", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const { unmount } = renderInbox();
  try {
    await user.click(await screen.findByRole("searchbox", { name: "Search asks" }));
    await user.paste(`${"x".repeat(SEARCH_QUERY_MAX - 1)}😀y`);
    expect(address()).toBe(`/?q=${"x".repeat(SEARCH_QUERY_MAX - 1)}`);
  } finally {
    unmount();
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
  const answerAsk = answerAskAnswers().mockRejectedValue(new Error("offline"));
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
    await waitFor(() => expect(within(card).getByRole("alert")).toBeTruthy());
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(within(card).getByLabelText<HTMLTextAreaElement>("Your answer").value).toBe("JSON");
    act(() => {
      field.focus();
    });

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

async function openFilterFields(user: UserEvent): Promise<void> {
  const filter = screen.getByRole("button", { name: /^Filter(?: · \d+)?$/ });
  if (filter.getAttribute("aria-expanded") !== "true") await user.click(filter);
}

async function agentRow(user: UserEvent, title: string): Promise<HTMLElement> {
  await openFilterFields(user);
  return within(screen.getByRole("dialog", { name: "Filter" })).findByRole("button", {
    name: `Remove Asks from ${title} filter`,
  });
}

async function filterTrigger(user: UserEvent): Promise<HTMLElement> {
  await openFilterFields(user);
  return screen.getByRole("button", { name: "Filter by assignee" });
}

async function toggleAssignee(user: UserEvent, option: RegExp) {
  const trigger = await filterTrigger(user);
  if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
  const listbox = await screen.findByRole("listbox", { name: "Assignee options" });
  await user.click(await within(listbox).findByRole("option", { name: option }));
}

const ROW_HEIGHT = 200;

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

function rowOf(askId: string): HTMLElement {
  const row = screen.getByTestId(`ask-${askId}`).closest<HTMLElement>("[data-inbox-row]");
  if (row === null) throw new Error(`${askId} row missing`);
  return row;
}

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
    await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
    expect(rowIds()).toEqual(["ask-mine"]);
    expect(headings()).toEqual(["Waiting on you (1)"]);
    expect((await filterTrigger(user)).textContent).toBe("AssigneeYou");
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
    await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
    expect(headings()).toEqual(["Waiting on you (1)"]);

    await toggleAssignee(user, /bob/);
    await toggleAssignee(user, /alice/);

    await within(screen.getByTestId("inbox-list")).findByText("Bob's question?");
    expect(filterAddress()).toBe("/?assignee=bob&group=waiting-on");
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
    expect([...rowIds()].sort()).toEqual(["ask-1", "ask-bob", "ask-mine", "ask-orphan"]);
    expect((await filterTrigger(user)).textContent).toBe("AssigneeEveryone");
    expect(screen.getByRole("button", { name: "Filter · 1" })).toBeInTheDocument();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("?assignee=unassigned lists nothing, and the two rows without explicit recipients are their project's", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const unheld = renderInbox("/?assignee=unassigned");
  try {
    expect(await screen.findByText("Nothing matches these filters")).toBeTruthy();
    expect(rowIds()).toEqual([]);
    expect((await filterTrigger(user)).textContent).toBe("AssigneeUnassigned");
  } finally {
    unheld.unmount();
  }

  const theirs = renderInbox(`/?assignee=${FIXTURE_PROJECT_DEFAULT}`);
  try {
    await screen.findByText("Orphan question?");
    expect([...rowIds()].sort()).toEqual(["ask-1", "ask-orphan"]);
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
    expect(await screen.findByText("Nothing matches these filters")).toBeTruthy();
    expect(rowIds()).toEqual([]);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect((await filterTrigger(user)).textContent).toBe("Assigneezoe@example.com");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

async function openAssignee(user: UserEvent): Promise<HTMLElement> {
  const trigger = await filterTrigger(user);
  if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
  return trigger;
}

async function assigneeOptionTexts(): Promise<string[]> {
  return listRows(await screen.findByRole("listbox", { name: "Assignee options" }));
}

test("the assignee control's trigger counts a selection of several rather than naming one", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?assignee=alice&assignee=bob");
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Bob's question?");
    expect((await filterTrigger(user)).textContent).toBe("AssigneeYou +1");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the Assignee row lists the people both in the Filter panel and in Inbox options on a phone", async () => {
  const user = userEvent.setup();
  const listUsers = mockPeople();
  try {
    const rows = filterRows();
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads(rows);
    const { unmount } = renderInbox();
    try {
      await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
      await openAssignee(user);
      const panel = await screen.findByRole("listbox", { name: "Assignee options" });
      expect(await within(panel).findByRole("option", { name: /^bob/ })).toBeInTheDocument();
    } finally {
      unmount();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }

    const restore = await renderPhoneInbox();
    try {
      await user.click(screen.getByRole("button", { name: "Inbox options" }));
      await user.click(await screen.findByRole("button", { name: "Filter by assignee" }));
      const phone = await screen.findByRole("listbox", { name: "Assignee options" });
      expect(await within(phone).findByRole("option", { name: /^bob/ })).toBeInTheDocument();
    } finally {
      restore();
    }
  } finally {
    listUsers.mockRestore();
  }
});

test("the assignee control reads people on opening and refreshes on reopening, never on ordinary renders", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const { queryClient, unmount } = renderInbox();
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
    expect(listUsers).not.toHaveBeenCalled();
    await act(async () => {
      queryClient.setQueryData(
        ["inbox"],
        rows.map((row) =>
          row.id === "ask-mine" ? { ...row, question: "Which approach now?" } : row
        )
      );
    });
    await screen.findAllByText("Which approach now?");
    expect(listUsers).not.toHaveBeenCalled();

    const trigger = await openAssignee(user);
    await screen.findByRole("option", { name: /bob/ });
    expect(listUsers).toHaveBeenCalledTimes(1);
    const search = screen.getByRole("combobox", { name: "Search people" });
    await user.type(search, "bo");
    await user.clear(search);
    expect(listUsers).toHaveBeenCalledTimes(1);

    await user.click(trigger);
    listUsers.mockResolvedValue([{ login: "alice" }, { login: "bob" }, { login: "bea" }]);
    await user.click(trigger);
    await screen.findByRole("option", { name: /bea/ });
    expect(listUsers).toHaveBeenCalledTimes(2);
    await user.type(screen.getByRole("combobox", { name: "Search people" }), "be");
    expect(listUsers).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("unchecking Everyone, the last chosen assignee, drops ?assignee= and keeps the project, so the row and a copied address follow their reader", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const { unmount } = renderInbox("/?assignee=everyone&project=CORE");
  try {
    await screen.findByText("Bob's question?");
    const trigger = await openAssignee(user);
    const options = await screen.findByRole("listbox", { name: "Assignee options" });
    await user.click(within(options).getByRole("option", { name: "Everyone" }));
    const query = new URLSearchParams(address().split("?")[1] ?? "");
    expect(query.getAll("assignee")).toEqual([]);
    expect(query.getAll("project")).toEqual(["CORE"]);
    expect(trigger.textContent).toBe("AssigneeYou");
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("unchecking the one person chosen as assignee drops ?assignee= and keeps the project, so the row and a copied address follow their reader", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const { unmount } = renderInbox("/?assignee=bob&project=CORE");
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Bob's question?");
    const trigger = await openAssignee(user);
    const options = await screen.findByRole("listbox", { name: "Assignee options" });
    await user.click(within(options).getByRole("option", { name: /^bob\b/ }));
    const query = new URLSearchParams(address().split("?")[1] ?? "");
    expect(query.getAll("assignee")).toEqual([]);
    expect(query.getAll("project")).toEqual(["CORE"]);
    expect(trigger.textContent).toBe("AssigneeYou");
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the assignee options list Everyone, Unassigned, then the logins, and detail the reader's own row", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const { unmount } = renderInbox("/?assignee=everyone");
  try {
    await screen.findByText("Bob's question?");
    await openAssignee(user);
    expect(await assigneeOptionTexts()).toEqual([
      "✓Everyone",
      "Unassigned0",
      "aliceyou · 1",
      "bob1",
    ]);

    await user.type(screen.getByRole("combobox", { name: "Search people" }), "unas");
    expect(await assigneeOptionTexts()).toEqual(["Unassigned0"]);
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("text typed that hides a row leaves that row counted in the Filter panel", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const { unmount } = renderInbox("/?assignee=everyone");
  try {
    await screen.findByText("Bob's question?");
    await user.type(screen.getByRole("searchbox", { name: "Search asks" }), "Bob");
    await waitFor(() => expect(rowIds()).toEqual(["ask-bob"]));
    await openAssignee(user);
    expect(await assigneeOptionTexts()).toEqual([
      "✓Everyone",
      "Unassigned0",
      "aliceyou · 1",
      "bob1",
    ]);
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

async function fieldOptionNames(user: UserEvent, label: string): Promise<string[]> {
  await openFilterFields(user);
  await user.click(screen.getByRole("button", { name: `Filter by ${label.toLowerCase()}` }));
  const names = optionNames(await screen.findByRole("listbox", { name: `${label} options` }));
  await user.keyboard("{Escape}");
  return names;
}

function answerCheckIns(answers: () => Promise<void> = async () => undefined) {
  const quiet = replyRow("quiet", {
    check_in: {
      id: "check-in-1",
      mark: { kind: "", since: null },
      next_due_at: null,
      state: "paused",
    },
  });
  return spyOn(api, "getMyInbox").mockImplementation(async (query) => {
    const read = await answerMyInbox(query);
    if (!query?.check_ins) return read;
    await answers();
    return {
      ...read,
      answer: {
        ...read.answer,
        items: [
          {
            at: read.asOf,
            kind: "thread",
            labels: [],
            thread: { ...quiet, issue_status: "todo" },
            type: "thread",
          },
        ],
        total: 1,
      },
    };
  });
}

test("the Type filter counts Check-ins after their rows have been read", async () => {
  const user = userEvent.setup();
  const getMyInbox = answerCheckIns();
  const { queryClient, unmount } = renderInbox("/");
  try {
    await waitFor(() =>
      expect(queryClient.getQueryState(inboxThreadsQuery().queryKey)?.status).toBe("success")
    );
    await openFilterFields(user);
    await user.click(screen.getByRole("button", { name: "Filter by type" }));
    const list = await screen.findByRole("listbox", { name: "Type options" });
    await within(list).findByRole("option", { name: "Threads, 0 rows" });
    const option = within(list).getByRole("option", { name: /^Check-ins/ });
    expect(getMyInbox.mock.calls.some(([query]) => query?.check_ins)).toBe(false);
    expect(option).toHaveAccessibleName("Check-ins");
    expect(option).toHaveTextContent("Check-ins");
    expect(option).not.toHaveTextContent("0");

    await user.click(option);
    await waitFor(() => expect(rowIds()).toEqual(["reply:quiet"]));
    expect(getMyInbox.mock.calls.some(([query]) => query?.check_ins)).toBe(true);
    if (screen.queryByRole("listbox", { name: "Type options" })) await user.keyboard("{Escape}");
    expect(await fieldOptionNames(user, "Type")).toContain("Check-ins, 1 rows");
  } finally {
    unmount();
    getMyInbox.mockRestore();
  }
});

test("the check-ins of the Inbox stay where a later read of them gets no answer, with one line whose Retry reads them again", async () => {
  const user = userEvent.setup();
  let down = false;
  const getMyInbox = answerCheckIns(async () => {
    if (down) throw new ApiError(503, { code: "TEST_DOWN", error: "down" });
  });
  const { queryClient, unmount } = renderInbox("/?type=check-in");
  const readAgain = () =>
    act(() => queryClient.refetchQueries({ exact: true, queryKey: checkInThreadsKey }));
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:quiet"]));
    down = true;
    await readAgain();
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(rowIds()).toEqual(["reply:quiet"]);

    down = false;
    await user.click(retry);
    await waitFor(() => expect(retry).not.toBeInTheDocument());
    expect(rowIds()).toEqual(["reply:quiet"]);
  } finally {
    unmount();
    getMyInbox.mockRestore();
  }
});

const COUNTED = /, \d+ rows?$/;

test("no field draws a count while the thread read is out or refused, the Type list's ask types included, and the read's counts once it answers", async () => {
  const user = userEvent.setup();
  const asks = [
    issueAsk({ id: "ask-1", question: "First question?" }),
    issueAsk({ id: "ask-2", question: "Second question?" }),
  ];
  const threads = [replyRow("c1"), replyRow("c2")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(asks);
  const getAsk = mockAskReads(asks);
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const listMyReplies = spyOn(api, "listMyReplies");
  const listUsers = mockPeople();
  try {
    for (const how of ["held", "refused"] as const) {
      listMyReplies.mockReset();
      if (how === "held") listMyReplies.mockReturnValue(new Promise<never>(() => {}));
      else {
        listMyReplies.mockRejectedValue(
          new ApiError(500, { code: "TEST_REFUSED", error: "test refusal" })
        );
      }
      const { queryClient, unmount } = renderInbox("/", { asksReadBefore: asks });
      try {
        await screen.findByText("Second question?");
        await waitFor(() => expect(listMyReplies).toHaveBeenCalled());
        await waitFor(() =>
          expect(queryClient.getQueryState(inboxThreadsQuery().queryKey)?.status).toBe(
            how === "held" ? "pending" : "error"
          )
        );
        expect(rowIds()).toHaveLength(2);
        expect(await fieldOptionNames(user, "Type"), `thread read ${how}`).toEqual([
          "Question",
          "Decision",
          "Approval",
          "Threads",
          "Check-ins",
        ]);
        for (const label of ["Priority", "Assignee"]) {
          const names = await fieldOptionNames(user, label);
          expect(names.length, `thread read ${how}: ${label}'s values`).toBeGreaterThan(0);
          expect(
            names.filter((name) => COUNTED.test(name)),
            `thread read ${how}: ${label} counts asks and threads`
          ).toEqual([]);
        }
      } finally {
        unmount();
      }
    }
    listMyReplies.mockReset();
    listMyReplies.mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 200,
      offset: 0,
      rows: threads,
      total: threads.length,
    });
    const { unmount } = renderInbox();
    try {
      await waitFor(() => expect(rowIds()).toHaveLength(4));
      expect(await fieldOptionNames(user, "Type")).toEqual([
        "Question, 2 rows",
        "Decision, 0 rows",
        "Approval, 0 rows",
        "Threads, 2 rows",
        "Check-ins",
      ]);
      const priorities = await fieldOptionNames(user, "Priority");
      expect(priorities.length, "Priority's values").toBeGreaterThan(0);
      expect(priorities.filter((name) => !COUNTED.test(name))).toEqual([]);
      const people = await fieldOptionNames(user, "Assignee");
      expect(people.length, "Assignee's values").toBeGreaterThan(1);
      expect(people.filter((name) => COUNTED.test(name))).toEqual([
        expect.stringMatching(/^alice, you, /),
      ]);
    } finally {
      unmount();
    }
  } finally {
    listUsers.mockRestore();
    listMyReplies.mockRestore();
    getComment.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test.each([
  { answers: "answered", dismissed: "out" },
  { answers: "out", dismissed: "answered" },
  { answers: "answered", dismissed: "refused" },
  { answers: "refused", dismissed: "answered" },
  { answers: "answered", dismissed: "answered" },
] as const)(
  "Done drops Blocked on you and counts types only with both reads: answers $answers, dismissed $dismissed",
  async ({ answers, dismissed }) => {
    const user = userEvent.setup();
    const rows = [issueAsk()];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads([...rows, issueAsk({ id: "ask-done" })]);
    const listReplies = api.listMyReplies.bind(api);
    const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (page) => {
      if (page.state !== "dismissed") return listReplies(page);
      if (dismissed === "refused") throw new ApiError(500, { code: "TEST_REFUSED" });
      if (dismissed === "out") return new Promise<never>(() => {});
      return {
        as_of: "2026-10-12T00:00:00Z",
        limit: 50,
        offset: 0,
        rows: [replyRow("d1"), replyRow("d2")],
        total: 2,
      };
    });
    const listMyAnswers = spyOn(api, "listMyAnswers").mockImplementation(async () => {
      if (answers === "refused") throw new ApiError(500, { code: "TEST_REFUSED" });
      if (answers === "out") return new Promise<never>(() => {});
      return answersPage([answerEntry({ ask_id: "ask-done", event_id: undefined })]);
    });
    const restoreLayout = layDismissedRows("inbox-list", false);
    const { queryClient, unmount } = renderInbox("/?section=needs-you&group=none");
    try {
      await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
      const doneControl = screen.getByRole("button", { name: "Done" });
      expect(doneControl).toHaveAttribute("aria-pressed", "false");
      await user.click(doneControl);
      expect(filterAddress()).toBe("/?show=done&group=none");
      expect(screen.getByRole("button", { name: "Done" })).toHaveAttribute("aria-pressed", "true");
      expect(screen.queryByRole("group", { name: "Inbox section" })).not.toBeInTheDocument();
      const status = (how: "out" | "refused" | "answered") =>
        how === "out" ? "pending" : how === "refused" ? "error" : "success";
      await waitFor(() =>
        expect(queryClient.getQueryState(dismissedThreadsQuery().queryKey)?.status).toBe(
          status(dismissed)
        )
      );
      await waitFor(() =>
        expect(queryClient.getQueryState(myAnswersQuery().queryKey)?.status).toBe(status(answers))
      );
      const drawn =
        dismissed === "out" || answers === "out"
          ? []
          : [
              ...(answers === "answered" ? ["ask-done"] : []),
              ...(dismissed === "answered" ? ["reply:d1", "reply:d2"] : []),
            ];
      await waitFor(() => expect(rowIds().sort()).toEqual(drawn.sort()));
      const failed = (marker: string) => document.querySelector(marker)?.textContent ?? null;
      expect(failed("[data-done-dismissed-failed]")).toEqual(
        dismissed === "refused"
          ? expect.stringContaining("Could not load your dismissed threads")
          : null
      );
      expect(failed("[data-done-answers-failed]")).toEqual(
        answers === "refused" ? expect.stringContaining("Could not load your answers") : null
      );
      const allCounted = dismissed === "answered" && answers === "answered";
      expect(await fieldOptionNames(user, "Type")).toEqual(
        allCounted
          ? [
              "Question, 1 rows",
              "Decision, 0 rows",
              "Approval, 0 rows",
              "Threads, 2 rows",
              "Check-ins",
            ]
          : ["Question", "Decision", "Approval", "Threads", "Check-ins"]
      );
    } finally {
      unmount();
      restoreLayout();
      listMyAnswers.mockRestore();
      listMyReplies.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each([
  {
    answers: "empty",
    dismissed: "empty",
    line: "Nothing matches these filters",
    narrows: "project=CORE",
    says: true,
  },
  {
    answers: "refused",
    dismissed: "empty",
    line: "Nothing matches these filters",
    narrows: "project=CORE",
    says: false,
  },
  {
    answers: "empty",
    dismissed: "refused",
    line: "Nothing matches these filters",
    narrows: "project=CORE",
    says: false,
  },
  {
    answers: "empty",
    dismissed: "empty",
    line: "Nothing matches this text",
    narrows: "q=missing",
    says: true,
  },
  {
    answers: "refused",
    dismissed: "empty",
    line: "Nothing matches this text",
    narrows: "q=missing",
    says: false,
  },
] as const)(
  "an empty Done narrowed by $narrows says nothing matches only when it read both: answers $answers, dismissed $dismissed",
  async ({ answers, dismissed, line, narrows, says }) => {
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (input) => {
      if (input?.state === "dismissed" && dismissed === "refused") {
        throw new ApiError(403, { code: "TEST_REFUSED" });
      }
      return { as_of: "2026-10-12T00:00:00Z", limit: 50, offset: 0, rows: [], total: 0 };
    });
    const listMyAnswers = spyOn(api, "listMyAnswers").mockImplementation(async () => {
      if (answers === "refused") throw new ApiError(403, { code: "TEST_REFUSED" });
      return answersPage([]);
    });
    const { queryClient, unmount } = renderInbox(`/?show=done&${narrows}`);
    try {
      const status = (how: "empty" | "refused") => (how === "refused" ? "error" : "success");
      await waitFor(() =>
        expect(queryClient.getQueryState(dismissedThreadsQuery().queryKey)?.status).toBe(
          status(dismissed)
        )
      );
      await waitFor(() =>
        expect(queryClient.getQueryState(myAnswersQuery().queryKey)?.status).toBe(status(answers))
      );
      const list = await screen.findByTestId("inbox-list");
      if (says) {
        await within(list).findByText(line);
      } else {
        await screen.findAllByRole("alert");
        expect(within(list).queryByText(line)).not.toBeInTheDocument();
        expect(
          within(list).queryByRole("button", { name: "Clear filters" })
        ).not.toBeInTheDocument();
      }
    } finally {
      unmount();
      listMyAnswers.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each(["answers", "dismissed"] as const)(
  "a failed Done read of the %s offers Retry, which reads it again and keeps the keyboard's focus off the page",
  async (failed) => {
    const user = userEvent.setup();
    let refuse = true;
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (input) => {
      if (input?.state === "dismissed" && failed === "dismissed" && refuse) {
        throw new ApiError(503, { code: "TEST_DOWN" });
      }
      return { as_of: "2026-10-12T00:00:00Z", limit: 50, offset: 0, rows: [], total: 0 };
    });
    const listMyAnswers = spyOn(api, "listMyAnswers").mockImplementation(async () => {
      if (failed === "answers" && refuse) throw new ApiError(503, { code: "TEST_DOWN" });
      return answersPage([]);
    });
    const read = failed === "answers" ? listMyAnswers : listMyReplies;
    const { unmount } = renderInbox("/?show=done", { main: true });
    try {
      const line = await waitFor(() => {
        const found = document.querySelector<HTMLElement>(`[data-done-${failed}-failed]`);
        expect(found).not.toBeNull();
        return found as HTMLElement;
      });
      const retry = within(line).getByRole("button", { name: "Retry" });
      const reads = read.mock.calls.length;
      refuse = false;
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry.isConnected).toBe(false));
      await afterFrameAndTasks();
      expect({
        alerts: screen.queryAllByRole("alert").length,
        newMessage: screen.getByRole("button", { name: "New message" }) === document.activeElement,
        read: read.mock.calls.length > reads,
      }).toEqual({ alerts: 0, newMessage: true, read: true });
    } finally {
      unmount();
      listMyAnswers.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each([
  { answers: "answered", dismissed: "answered", says: true },
  { answers: "refused", dismissed: "answered", says: false },
  { answers: "answered", dismissed: "refused", says: false },
] as const)(
  "Done's Project list says no project matches only when it read both: answers $answers, dismissed $dismissed",
  async ({ answers, dismissed, says }) => {
    const user = userEvent.setup();
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (input) => {
      if (input?.state === "dismissed" && dismissed === "refused") {
        throw new ApiError(403, { code: "TEST_REFUSED" });
      }
      return { as_of: "2026-10-12T00:00:00Z", limit: 50, offset: 0, rows: [], total: 0 };
    });
    const listMyAnswers = spyOn(api, "listMyAnswers").mockImplementation(async () => {
      if (answers === "refused") throw new ApiError(403, { code: "TEST_REFUSED" });
      return answersPage([]);
    });
    const { queryClient, unmount } = renderInbox("/?show=done");
    try {
      const status = (how: "answered" | "refused") => (how === "refused" ? "error" : "success");
      await waitFor(() =>
        expect(queryClient.getQueryState(dismissedThreadsQuery().queryKey)?.status).toBe(
          status(dismissed)
        )
      );
      await waitFor(() =>
        expect(queryClient.getQueryState(myAnswersQuery().queryKey)?.status).toBe(status(answers))
      );
      await openFilterFields(user);
      await user.click(screen.getByRole("button", { name: "Filter by project" }));
      const listbox = await screen.findByRole("listbox", { name: "Project options" });
      await user.type(screen.getByRole("combobox", { name: "Search project" }), "KEEP");
      await waitFor(() => expect(within(listbox).queryAllByRole("option")).toEqual([]));
      expect(screen.queryByText("No matching project.") !== null).toBe(says);
    } finally {
      unmount();
      listMyAnswers.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    }
  }
);

const PROJECT_ROWS_FAILED = "Could not load every row, so a project may be missing.";
const PROJECT_ROWS_MORE = "More rows to read, so a project may be missing.";

async function searchProjects(user: UserEvent, text: string): Promise<HTMLElement> {
  await openFilterFields(user);
  await user.click(screen.getByRole("button", { name: "Filter by project" }));
  const listbox = await screen.findByRole("listbox", { name: "Project options" });
  await user.type(screen.getByRole("combobox", { name: "Search project" }), text);
  return listbox;
}

async function searchProjectsForNone(user: UserEvent, text: string): Promise<HTMLElement> {
  const listbox = await searchProjects(user, text);
  await waitFor(() => expect(within(listbox).queryAllByRole("option")).toEqual([]));
  return listbox;
}

function projectNote(): { empty: boolean; failed: boolean; loading: boolean; more: boolean } {
  const says = (words: string) => screen.queryByText(words) !== null;
  return {
    empty: says("No matching project."),
    failed: says(PROJECT_ROWS_FAILED),
    loading: says("Loading projects…"),
    more: says(PROJECT_ROWS_MORE),
  };
}

const INBOX_NOT_REFRESHED = "Could not refresh your inbox. Showing what was last loaded.";

test("the Inbox's Project list, after a refresh of the replies that got no answer, says its rows did not all load, not that no project matches", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  let down = false;
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () => {
    if (down) throw noAnswer();
    return threadsAnswer([replyRow("c1")]);
  });
  const { queryClient, unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toHaveLength(1));
    down = true;
    await act(() => queryClient.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey }));
    await waitFor(() => expect(alertsSaying(INBOX_NOT_REFRESHED)).toHaveLength(1));
    expect(rowIds()).toHaveLength(1);
    await searchProjectsForNone(user, "REVD");
    expect(projectNote()).toEqual({ empty: false, failed: true, loading: false, more: false });
  } finally {
    unmount();
    listMyReplies.mockRestore();
    getComment.mockRestore();
    getIssue.mockRestore();
    getInbox.mockRestore();
  }
});

test("Done's Project list, while a page of dismissed threads is out, says more rows are still to read, and lists that page's project once it lands", async () => {
  const user = userEvent.setup();
  const nextPage = Promise.withResolvers<MyRepliesResponse>();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const listMyAnswers = spyOn(api, "listMyAnswers").mockResolvedValue(answersPage([]));
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation((input) => {
    if (input?.state !== "dismissed") return Promise.resolve(threadsAnswer([]));
    if (input.cursor === "next") return nextPage.promise;
    return Promise.resolve({
      ...threadsAnswer([replyRow("c1", { dismissed_at: "2026-10-12T01:00:00Z" })]),
      next_cursor: "next",
    });
  });
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(address()).toContain("item=reply%3Ac1"));
    const showMore = screen.queryByRole("button", { name: "Show more" });
    if (showMore !== null) await user.click(showMore);
    await waitFor(() =>
      expect(listMyReplies.mock.calls.some(([input]) => input?.cursor === "next")).toBe(true)
    );
    const listbox = await searchProjectsForNone(user, "REVD");
    expect(projectNote()).toEqual({ empty: false, failed: false, loading: false, more: true });
    await act(async () =>
      nextPage.resolve(
        threadsAnswer([
          replyRow("r1", {
            dismissed_at: "2026-10-11T01:00:00Z",
            issue: { key: "REVD-1", title: "Review" },
            project: "REVD",
            ref: "/issues/REVD-1/comments/r1",
          }),
        ])
      )
    );
    await within(listbox).findByRole("option", { name: /^REVD/ });
  } finally {
    unmount();
    listMyReplies.mockRestore();
    listMyAnswers.mockRestore();
    getComment.mockRestore();
    getIssue.mockRestore();
    getInbox.mockRestore();
  }
});

test.each(["held", "refused"] as const)(
  "with the replies' first read %s, the Project list says so where no project matches, and Type, Priority and Urgency still list every value",
  async (how) => {
    const user = userEvent.setup();
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(() =>
      how === "held"
        ? new Promise<never>(() => {})
        : Promise.reject(new ApiError(500, { code: "TEST_REFUSED", error: "test refusal" }))
    );
    const { queryClient, unmount } = renderInbox("/", { asksReadBefore: [] });
    try {
      await waitFor(() =>
        expect(queryClient.getQueryState(inboxThreadsQuery().queryKey)?.status).toBe(
          how === "held" ? "pending" : "error"
        )
      );
      await searchProjectsForNone(user, "REVD");
      expect(projectNote()).toEqual({
        empty: false,
        failed: how === "refused",
        loading: how === "held",
        more: false,
      });
      await user.keyboard("{Escape}");
      for (const [label, values] of [
        ["Type", 5],
        ["Priority", 5],
        ["Urgency", 5],
      ] as const) {
        await user.click(screen.getByRole("button", { name: `Filter by ${label.toLowerCase()}` }));
        const listbox = screen.getByRole("listbox", { name: `${label} options` });
        expect(
          {
            notes: within(listbox).queryAllByText(/Loading|Could not load|may be missing/).length,
            values: within(listbox).getAllByRole("option").length,
          },
          `${label}, replies ${how}`
        ).toEqual({ notes: 0, values });
        if (label === "Type") {
          expect(within(listbox).getByRole("option", { name: /^Check-ins$/ })).toBeVisible();
        }
        await user.keyboard("{Escape}");
      }
    } finally {
      unmount();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    }
  }
);

function travelOnRows(): void {
  if (screen.queryByTestId("inbox-list")?.querySelector("ul") != null) travel();
}

test("the Inbox's Project list, with the pointer holding the rows that a refresh with no answer left standing, says its rows did not all load", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  let down = false;
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () => {
    if (down) throw noAnswer();
    return threadsAnswer([replyRow("c1")]);
  });
  const { queryClient, unmount } = renderInbox();
  let moving: number | undefined;
  try {
    await waitFor(() => expect(rowIds()).toHaveLength(1));
    travel();
    moving = window.setInterval(travelOnRows, 50);
    down = true;
    await act(() => queryClient.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey }));
    await waitFor(() =>
      expect(queryClient.getQueryState(inboxThreadsQuery().queryKey)?.status).toBe("error")
    );
    expect({
      lines: alertsSaying(INBOX_NOT_REFRESHED).length,
      rows: rowIds().length,
    }).toEqual({ lines: 1, rows: 1 });
    await searchProjectsForNone(user, "REVD");
    expect(projectNote()).toEqual({ empty: false, failed: true, loading: false, more: false });
  } finally {
    window.clearInterval(moving);
    unmount();
    listMyReplies.mockRestore();
    getComment.mockRestore();
    getIssue.mockRestore();
    getInbox.mockRestore();
  }
});

test("Done's Project list, opened from the Inbox while the pointer holds the Inbox's rows, says it is reading Done's", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const listMyAnswers = spyOn(api, "listMyAnswers").mockResolvedValue(answersPage([]));
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation((input) =>
    input?.state === "dismissed"
      ? new Promise<never>(() => {})
      : Promise.resolve(threadsAnswer([replyRow("c1")]))
  );
  const { queryClient, unmount } = renderInbox();
  let moving: number | undefined;
  try {
    await waitFor(() => expect(rowIds()).toHaveLength(1));
    travel();
    moving = window.setInterval(travelOnRows, 50);
    act(() => screen.getByRole("button", { name: DONE_WORDS.name }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(address()).toContain("show=done"));
    await waitFor(() =>
      expect(queryClient.getQueryState(dismissedThreadsQuery().queryKey)?.status).toBe("pending")
    );
    await searchProjectsForNone(user, "REVD");
    expect(projectNote()).toEqual({ empty: false, failed: false, loading: true, more: false });
  } finally {
    window.clearInterval(moving);
    unmount();
    listMyReplies.mockRestore();
    listMyAnswers.mockRestore();
    getComment.mockRestore();
    getIssue.mockRestore();
    getInbox.mockRestore();
  }
});

test("Done's Project list, with the answers read refused while the dismissed read is still out, says its rows did not all load", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listMyAnswers = spyOn(api, "listMyAnswers").mockRejectedValue(
    new ApiError(403, { code: "TEST_REFUSED" })
  );
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation((input) =>
    input?.state === "dismissed" ? new Promise<never>(() => {}) : Promise.resolve(threadsAnswer([]))
  );
  const { queryClient, unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() =>
      expect(queryClient.getQueryState(myAnswersQuery().queryKey)?.status).toBe("error")
    );
    expect(queryClient.getQueryState(dismissedThreadsQuery().queryKey)?.status).toBe("pending");
    await searchProjectsForNone(user, "REVD");
    expect(projectNote()).toEqual({ empty: false, failed: true, loading: false, more: false });
  } finally {
    unmount();
    listMyReplies.mockRestore();
    listMyAnswers.mockRestore();
    getInbox.mockRestore();
  }
});

test("the Project list says the rows are still being read beside the projects it already lists", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk({ id: "ask-1" })]);
  const getAsk = mockAskReads([issueAsk({ id: "ask-1" })]);
  const getIssue = mockIssueReads();
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(
    () => new Promise<never>(() => {})
  );
  const { unmount } = renderInbox("/", { asksReadBefore: [issueAsk({ id: "ask-1" })] });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    const listbox = await searchProjects(user, "CORE");
    await within(listbox).findByRole("option", { name: /^CORE/ });
    expect(projectNote()).toEqual({ empty: false, failed: false, loading: true, more: false });
  } finally {
    unmount();
    listMyReplies.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Done's Project list says more rows are still to read beside the projects it already lists", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const listMyAnswers = spyOn(api, "listMyAnswers").mockResolvedValue(answersPage([]));
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation((input) => {
    if (input?.state !== "dismissed") return Promise.resolve(threadsAnswer([]));
    return Promise.resolve({
      ...threadsAnswer([replyRow("c1", { dismissed_at: "2026-10-12T01:00:00Z", project: "CORE" })]),
      next_cursor: "next",
    });
  });
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(address()).toContain("item=reply%3Ac1"));
    const listbox = await searchProjects(user, "CORE");
    await within(listbox).findByRole("option", { name: /^CORE/ });
    expect(projectNote()).toEqual({ empty: false, failed: false, loading: false, more: true });
  } finally {
    unmount();
    listMyReplies.mockRestore();
    listMyAnswers.mockRestore();
    getComment.mockRestore();
    getIssue.mockRestore();
    getInbox.mockRestore();
  }
});

test.each([
  ["refused", "no row", 403, false],
  ["refused", "an answered row", 403, false],
  ["failed", "no row", 503, true],
  ["failed", "an answered row", 503, true],
] as const)(
  "a %s Done read of the dismissed threads with %s says so once, on its own line, and only a failed one offers Retry",
  async (_, shown, status, offersRetry) => {
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const getIssue = mockIssueReads();
    const getAsk = mockAskReads([issueAsk({ id: "ask-1" })]);
    const listMyAgreements = spyOn(api, "listMyAgreements").mockResolvedValue({
      limit: 200,
      offset: 0,
      rows: [],
      total: 0,
    });
    const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (input) => {
      if (input?.state === "dismissed") throw new ApiError(status, { code: "TEST_REFUSED" });
      return threadsAnswer([]);
    });
    const listMyAnswers = spyOn(api, "listMyAnswers").mockResolvedValue(
      answersPage(shown === "no row" ? [] : [answerEntry()])
    );
    const { unmount } = renderInbox("/?show=done");
    try {
      const line = await waitFor(() => {
        const found = document.querySelector<HTMLElement>("[data-done-dismissed-failed]");
        expect(found).not.toBeNull();
        return found as HTMLElement;
      });
      if (shown !== "no row") await waitFor(() => expect(address()).toContain("item=ask-1"));
      await afterFrameAndTasks();
      expect({
        replies: alertsSaying("Could not load your replies.").length,
        retry: within(line).queryByRole("button", { name: "Retry" }) !== null,
      }).toEqual({ replies: 0, retry: offersRetry });
    } finally {
      unmount();
      listMyAnswers.mockRestore();
      listMyReplies.mockRestore();
      listMyAgreements.mockRestore();
      getAsk.mockRestore();
      getIssue.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each(["listed", "refused"] as const)(
  "the assignee list says no person matches only when the people list was read: people %s",
  async (people) => {
    const user = userEvent.setup();
    const rows = filterRows();
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads(rows);
    const listUsers =
      people === "listed"
        ? mockPeople()
        : spyOn(api, "listUsers").mockRejectedValue(new Error("users unreachable"));
    const { unmount } = renderInbox("/?assignee=everyone");
    try {
      await screen.findByText("Bob's question?");
      await openAssignee(user);
      if (people === "refused") await screen.findByText("Could not load the people list.");
      else await screen.findByRole("option", { name: /^bob/ });
      await user.type(screen.getByRole("combobox", { name: "Search people" }), "zed");
      const listbox = screen.getByRole("listbox", { name: "Assignee options" });
      await waitFor(() => expect(within(listbox).queryAllByRole("option")).toEqual([]));
      expect(screen.queryByText("No matching person.") !== null).toBe(people === "listed");
    } finally {
      unmount();
      listUsers.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("a failed people read says so and leaves the assignee filter working from the address", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = spyOn(api, "listUsers").mockRejectedValue(new Error("users unreachable"));
  const { unmount } = renderInbox("/?assignee=carol@example.com");
  try {
    await screen.findByText("Nothing matches these filters");
    await openAssignee(user);
    await screen.findByText("Could not load the people list.");
    expect(await assigneeOptionTexts()).toEqual(["Everyone", "Unassigned", "✓carol@example.com0"]);

    const listbox = await screen.findByRole("listbox", { name: "Assignee options" });
    await user.click(within(listbox).getByRole("option", { name: /carol/ }));
    expect(filterAddress()).toBe("/");
    await user.click(within(listbox).getByRole("option", { name: /Unassigned/ }));
    expect(filterAddress()).toBe("/?assignee=alice&assignee=unassigned");
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("while an Assignee pick's read is out the page and its panel stay, with no count and no empty state, and its rows and counts once it answers", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const [mine, bobs] = rows;
  if (mine === undefined || bobs === undefined) throw new Error("filterRows lost its first rows");
  let answer: InboxRow[] = [mine];
  const held: (() => void)[] = [];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => {
    const answered = answer;
    if (getInbox.mock.calls.length > 1) {
      const { promise, resolve } = Promise.withResolvers<void>();
      held.push(resolve);
      await promise;
    }
    return answered;
  });
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const { unmount } = renderInbox("/");
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
    await openAssignee(user);
    expect(await assigneeOptionTexts()).toEqual(["Everyone", "Unassigned", "✓aliceyou · 1", "bob"]);
    const listbox = screen.getByRole("listbox", { name: "Assignee options" });

    answer = rows;
    await user.click(within(listbox).getByRole("option", { name: /bob/ }));
    expect(filterAddress()).toBe("/?assignee=alice&assignee=bob");
    await waitFor(() => expect(held).toHaveLength(1));
    expect(listbox.isConnected).toBe(true);
    expect(await assigneeOptionTexts()).toEqual(["Everyone", "Unassigned", "✓aliceyou", "✓bob"]);
    expect(rowIds()).toEqual(["ask-mine"]);

    answer = [bobs];
    await user.click(within(listbox).getByRole("option", { name: /alice/ }));
    expect(filterAddress()).toBe("/?assignee=bob");
    await waitFor(() => expect(held).toHaveLength(2));
    expect(listbox.isConnected).toBe(true);
    expect(rowIds()).toEqual([]);
    expect(screen.queryByText("Nothing matches this filter")).not.toBeInTheDocument();
    expect(screen.getByRole("status", { name: "Loading your inbox" })).toBeTruthy();

    for (const release of held) release();
    await within(screen.getByTestId("inbox-list")).findByText("Bob's question?");
    expect(rowIds()).toEqual(["ask-bob"]);
    expect(await assigneeOptionTexts()).toEqual(["Everyone", "Unassigned", "aliceyou", "✓bob1"]);
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an Assignee pick whose read gets no answer keeps the panel and the threads, and its Retry, held while it reads, draws no row of the last choice", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const [mine, bobs] = rows;
  if (mine === undefined || bobs === undefined) throw new Error("filterRows lost its first rows");
  const later = Promise.withResolvers<InboxRow[]>();
  const down = new ApiError(503, { code: "TEST_DOWN", error: "down" });
  const getInbox = spyOn(api, "getInbox").mockResolvedValueOnce([mine]);
  const getAsk = mockAskReads(rows);
  const getComment = mockCommentThreadReads([]);
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue(
    threadsAnswer([replyRow("c1")])
  );
  const listUsers = mockPeople();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { unmount } = renderInbox("/", { client });
  try {
    await waitFor(() => expect(rowIds()).toHaveLength(2));
    const [thread] = rowIds().filter((id) => id !== mine.id);
    if (thread === undefined) throw new Error("the list drew no thread");
    getInbox.mockRejectedValueOnce(down);
    await openAssignee(user);
    const search = screen.getByRole("combobox", { name: "Search people" });
    await user.type(search, "bob{Enter}");
    const failure = await screen.findByText("Could not load the questions.");
    const alert = failure.closest<HTMLElement>('[role="alert"]');
    if (alert === null) throw new Error("the questions' error is no alert");
    expect(rowIds()).toEqual([thread]);
    expect(search).toHaveFocus();

    getInbox.mockReturnValueOnce(later.promise);
    const retry = within(alert).getByRole("button", { name: "Retry" });
    await user.click(retry);
    expect(retry).toHaveAttribute("aria-disabled", "true");
    expect(rowIds()).toEqual([thread]);
    await act(async () => later.resolve([mine, bobs]));
    await waitFor(() => expect(rowIds()).toHaveLength(3));
    expect(screen.queryByText("Could not load the questions.")).not.toBeInTheDocument();
  } finally {
    unmount();
    listUsers.mockRestore();
    listMyReplies.mockRestore();
    getComment.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test.each([
  {
    how: "by a click",
    pick: async (user: UserEvent) => {
      const listbox = screen.getByRole("listbox", { name: "Assignee options" });
      await user.click(within(listbox).getByRole("option", { name: /bob/ }));
    },
  },
  {
    how: "by a typed name and Enter",
    pick: (user: UserEvent) =>
      user.type(screen.getByRole("combobox", { name: "Search people" }), "bob{Enter}"),
  },
  {
    how: "by a click, with the panel closed before the answer",
    pick: async (user: UserEvent) => {
      const listbox = screen.getByRole("listbox", { name: "Assignee options" });
      await user.click(within(listbox).getByRole("option", { name: /bob/ }));
      await user.keyboard("{Escape}");
      expect(screen.getByRole("button", { name: "Filter by assignee" })).toHaveFocus();
    },
  },
])(
  "a refused Assignee pick $how takes every row and the panel away, and the error's place gets the focus",
  async ({ pick }) => {
    const user = userEvent.setup();
    const rows = filterRows();
    const [mine] = rows;
    if (mine === undefined) throw new Error("filterRows lost its first row");
    const getInbox = spyOn(api, "getInbox").mockResolvedValueOnce([mine]);
    const getAsk = mockAskReads(rows);
    const getComment = mockCommentThreadReads([]);
    const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue(
      threadsAnswer([replyRow("c1")])
    );
    const listUsers = mockPeople();
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const { unmount } = renderInbox("/", { client, main: true });
    try {
      await waitFor(() => expect(rowIds()).toHaveLength(2));
      const refused = Promise.withResolvers<InboxRow[]>();
      getInbox.mockReturnValue(refused.promise);
      await openAssignee(user);
      await pick(user);
      for (const _ of [0, 1, 2]) await afterFrameAndTasks();
      await act(async () =>
        refused.reject(new ApiError(403, { code: "TEST_REFUSED", error: "Not yours" }))
      );
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent("Could not load your inbox.");
      expect(rowIds()).toEqual([]);
      expect(screen.queryByRole("listbox", { name: "Assignee options" })).not.toBeInTheDocument();
      await waitFor(() => expectReplaced("Could not load your inbox."));
    } finally {
      unmount();
      listUsers.mockRestore();
      listMyReplies.mockRestore();
      getComment.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

interface ChoiceReads {
  readonly client: DispatchQueryClient;
  readonly getInbox: ReturnType<typeof spyOn<typeof api, "getInbox">>;
  readonly listMyReplies: ReturnType<typeof spyOn<typeof api, "listMyReplies">>;
  readonly thread: string;
}

async function withChoiceReads(
  route: string,
  first: readonly InboxRow[] | Error,
  run: (reads: ChoiceReads) => Promise<void>
): Promise<void> {
  const getInbox = spyOn(api, "getInbox");
  if (first instanceof Error) getInbox.mockRejectedValueOnce(first).mockResolvedValue([]);
  else getInbox.mockResolvedValueOnce([...first]);
  const getAsk = mockAskReads(filterRows());
  const getComment = mockCommentThreadReads([]);
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue(
    threadsAnswer([replyRow("c1")])
  );
  const listUsers = mockPeople();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { unmount } = renderInbox(route, { client, main: true });
  try {
    await run({ client, getInbox, listMyReplies, thread: "reply:c1" });
  } finally {
    unmount();
    listUsers.mockRestore();
    listMyReplies.mockRestore();
    getComment.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
}

const DOWN = new ApiError(503, { code: "TEST_DOWN", error: "down" });

async function threadsAnswerAlone({ client }: ChoiceReads): Promise<void> {
  await screen.findByText("Could not load your inbox.");
  await act(() => client.refetchQueries({ queryKey: inboxThreadsQuery().queryKey }));
}

const CHOICE_PRESSES: { lands: string | RegExp; name: string | RegExp }[] = [
  { name: "Clear filters", lands: "Filter" },
  { name: /^Blocked on you/, lands: /^Blocked on you/ },
];

test.each(
  CHOICE_PRESSES.flatMap((press) =>
    (["is refused", "gets no answer", "answers"] as const).map((ending) => ({ ...press, ending }))
  )
)(
  "a press on $name, which chooses another list, keeps the focus off the page body when that list's read $ending",
  async ({ ending, lands, name }) => {
    const user = userEvent.setup();
    const [mine, bobs] = filterRows();
    if (mine === undefined || bobs === undefined) throw new Error("filterRows lost its first rows");
    await withChoiceReads("/?assignee=bob", [bobs], async ({ getInbox }) => {
      await waitFor(() => expect(rowIds()).toEqual([bobs.id]));
      const own = Promise.withResolvers<InboxRow[]>();
      getInbox.mockReturnValue(own.promise);
      await user.click(screen.getByRole("button", { name }));
      for (const _ of [0, 1, 2]) await afterFrameAndTasks();
      expect(screen.getByRole("button", { name: lands })).toHaveFocus();
      await act(async () => {
        if (ending === "answers") own.resolve([mine]);
        else if (ending === "gets no answer") own.reject(DOWN);
        else own.reject(new ApiError(403, { code: "TEST_REFUSED", error: "Not yours" }));
      });
      if (ending === "is refused") {
        await screen.findByText("Could not load your inbox.");
        await waitFor(() => expectReplaced("Could not load your inbox."));
        return;
      }
      if (ending === "answers") await waitFor(() => expect(rowIds()).toContain(mine.id));
      else await screen.findByText("Could not load the questions.");
      for (const _ of [0, 1, 2]) await afterFrameAndTasks();
      expect(screen.getByRole("button", { name: lands })).toHaveFocus();
    });
  }
);

test("the next choice's first read shows no row of a choice that Dispatch refused", async () => {
  const [, bobs] = filterRows();
  if (bobs === undefined) throw new Error("filterRows lost its second row");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([bobs]);
  const getAsk = mockAskReads([bobs]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const everyone = <Link to="/?assignee=everyone">All questions</Link>;
  const { unmount } = renderInbox("/?assignee=bob", { beside: everyone, client });
  try {
    await waitFor(() => expect(rowIds()).toEqual([bobs.id]));
    getInbox.mockRejectedValue(refusal());
    await act(() => client.refetchQueries({ queryKey: ["inbox"] }));
    await screen.findByText("Could not load your inbox.");
    getInbox.mockReturnValue(new Promise(() => {}));
    await userEvent.setup().click(screen.getByRole("link", { name: "All questions" }));
    for (const _ of [0, 1, 2]) await afterFrameAndTasks();
    expect(screen.queryByText("Could not load your inbox.")).toBeNull();
    expect(rowIds()).toEqual([]);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

const THREADS_PRESSES: { kept: boolean; lands: string; name: string; opens: string }[] = [
  { kept: false, lands: "All", name: "All", opens: "/?section=needs-you" },
  { kept: false, lands: "Filter", name: "Clear filters", opens: "/?agent=session-1" },
  {
    kept: false,
    lands: "Filter",
    name: "Clear filters",
    opens: "/?agent=session-1&type=question",
  },
  { kept: true, lands: "Done", name: "Done", opens: "/?show=done" },
];

test.each(THREADS_PRESSES)(
  "a press on $name at $opens, which starts the first read of the threads, leaves the focus beside the error when that read is refused, or where it is on a control that stays",
  async ({ kept, lands, name, opens }) => {
    const user = userEvent.setup();
    const mine = issueAsk({ author: { id: "session-1", kind: "session" }, id: "ask-mine" });
    const layout = layDismissedRows("inbox-list", false);
    await withChoiceReads(opens, [mine], async ({ client, getInbox, listMyReplies }) => {
      await waitFor(() => expect(rowIds()).toHaveLength(1));
      const { queryKey } = inboxThreadsQuery();
      expect(client.getQueryState(queryKey)?.dataUpdateCount ?? 0).toBe(0);
      const threads = Promise.withResolvers<MyRepliesResponse>();
      getInbox.mockResolvedValue([mine]);
      listMyReplies.mockReturnValue(threads.promise);
      await user.click(screen.getByRole("button", { name }));
      await waitFor(() => expect(client.getQueryState(queryKey)?.fetchStatus).toBe("fetching"));
      for (const _ of [0, 1, 2]) await afterFrameAndTasks();
      await act(() => Bun.sleep(150));
      expect(screen.getByRole("button", { name: lands })).toHaveFocus();
      await act(async () =>
        threads.reject(new ApiError(403, { code: "TEST_REFUSED", error: "Not yours" }))
      );
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent("Could not load your inbox.");
      for (const _ of [0, 1, 2]) await afterFrameAndTasks();
      if (kept) expect(screen.getByRole("button", { name: lands })).toHaveFocus();
      else expectReplaced("Could not load your inbox.");
    }).finally(layout);
  }
);

test.each(CHOICE_PRESSES)(
  "after a choice whose read got no answer, a press on $name keeps the frame and the focus while the next choice's read is out",
  async ({ lands, name }) => {
    const user = userEvent.setup();
    const [mine] = filterRows();
    if (mine === undefined) throw new Error("filterRows lost its first row");
    await withChoiceReads("/?assignee=bob", DOWN, async (reads) => {
      const { getInbox, thread } = reads;
      await threadsAnswerAlone(reads);
      await screen.findByText("Could not load the questions.");
      expect(rowIds()).toEqual([]);
      const own = Promise.withResolvers<InboxRow[]>();
      getInbox.mockReturnValue(own.promise);
      await user.click(screen.getByRole("button", { name }));
      for (const _ of [0, 1, 2]) await afterFrameAndTasks();
      expect(screen.queryByText("Could not load the questions.")).not.toBeInTheDocument();
      expect(
        within(screen.getByTestId("inbox-list")).getByRole("status", { name: "Loading your inbox" })
      ).toBeTruthy();
      if (typeof name === "string") expect(rowIds()).toEqual([thread]);
      expect(screen.getByRole("button", { name: lands })).toHaveFocus();
      await act(async () => own.resolve([mine]));
      await waitFor(() => expect(rowIds()).toContain(mine.id));
      expect(screen.queryByRole("status", { name: "Loading your inbox" })).not.toBeInTheDocument();
    });
  }
);

test("Blocked on you keeps the page where the reader's own questions got no answer and the threads did", async () => {
  const user = userEvent.setup();
  await withChoiceReads("/", DOWN, async (reads) => {
    const { thread } = reads;
    await threadsAnswerAlone(reads);
    await screen.findByText("Could not load the questions.");
    expect(rowIds()).toEqual([thread]);
    const blocked = screen.getByRole("button", { name: /^Blocked on you/ });
    await user.click(blocked);
    for (const _ of [0, 1, 2]) await afterFrameAndTasks();
    expect(blocked).toHaveFocus();
    expect(screen.getByText("Could not load the questions.")).toBeInTheDocument();
    expect(screen.queryByText("Could not load your inbox.")).not.toBeInTheDocument();
  });
});

test("Done opened on a choice whose read got no answer keeps its rows and its filter while the next choice's read is out", async () => {
  const user = userEvent.setup();
  const layout = layDismissedRows("inbox-list", false);
  await withChoiceReads("/?show=done&assignee=bob", DOWN, async ({ getInbox, thread }) => {
    const clear = await screen.findByRole("button", { name: "Clear filters" });
    getInbox.mockReturnValue(new Promise(() => {}));
    await user.click(clear);
    for (const _ of [0, 1, 2]) await afterFrameAndTasks();
    expect(rowIds()).toEqual([thread]);
    expect(screen.getByRole("button", { name: "Filter" })).toHaveFocus();
    expect(screen.queryByRole("status", { name: "Loading your inbox" })).not.toBeInTheDocument();
    expect(screen.queryByText("Could not load the questions.")).not.toBeInTheDocument();
  }).finally(layout);
});

test("where a pick's questions and the threads both got no answer, one line stands, and its Retry reads both", async () => {
  const user = userEvent.setup();
  const [mine, bobs] = filterRows();
  if (mine === undefined || bobs === undefined) throw new Error("filterRows lost its first rows");
  await withChoiceReads("/", [mine], async ({ client, getInbox, listMyReplies, thread }) => {
    await waitFor(() => expect(rowIds()).toHaveLength(2));
    getInbox.mockRejectedValue(DOWN);
    listMyReplies.mockRejectedValueOnce(DOWN);
    await openAssignee(user);
    await user.type(screen.getByRole("combobox", { name: "Search people" }), "bob{Enter}");
    await screen.findByText("Could not load the questions.");
    await act(() => client.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey }));
    await screen.findByText("Could not load the questions. Showing the threads last loaded.");
    const threadReads = () =>
      listMyReplies.mock.calls.filter(([page]) => page.state === "inbox").length;
    const before = threadReads();
    expect(rowIds()).toEqual([thread]);
    expect(screen.queryByText(/^Could not refresh your inbox/)).not.toBeInTheDocument();
    const retry = within(screen.getByTestId("inbox-list")).getByRole("button", { name: "Retry" });
    getInbox.mockResolvedValue([mine, bobs]);
    await user.click(retry);
    await waitFor(() => expect(rowIds()).toHaveLength(3));
    expect(threadReads()).toBe(before + 1);
    expect(retry).not.toBeInTheDocument();
  });
});

test("where a choice's questions and the threads both got no answer and the choice draws no thread, the line does not say that threads are shown", async () => {
  await withChoiceReads("/?assignee=bob", DOWN, async (reads) => {
    const { client, getInbox, listMyReplies } = reads;
    await threadsAnswerAlone(reads);
    await screen.findByText("Could not load the questions.");
    getInbox.mockRejectedValue(DOWN);
    listMyReplies.mockRejectedValue(DOWN);
    const { queryKey } = inboxThreadsQuery();
    await act(() => client.invalidateQueries({ queryKey }));
    await waitFor(() => expect(readState(client, queryKey).kind).toBe("old"));
    for (const _ of [0, 1, 2]) await afterFrameAndTasks();
    expect(rowIds()).toEqual([]);
    expect(screen.getByText("Could not load the questions.")).toBeInTheDocument();
    expect(screen.queryByText(/^Could not refresh your inbox/)).not.toBeInTheDocument();
  });
});

test("the Assignee panel counts a person only where the list's read holds their asks: the reader on their own list, every person under Everyone", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const [mine] = rows;
  if (mine === undefined) throw new Error("filterRows lost its first row");
  let answer: InboxRow[] = [mine];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => answer);
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const { unmount } = renderInbox("/");
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
    await openAssignee(user);
    expect(await assigneeOptionTexts()).toEqual(["Everyone", "Unassigned", "✓aliceyou · 1", "bob"]);

    answer = rows;
    await user.click(screen.getByRole("button", { name: "Clear assignee" }));
    expect(filterAddress()).toBe("/?assignee=everyone");
    await within(screen.getByTestId("inbox-list")).findByText("Bob's question?");
    expect(await assigneeOptionTexts()).toEqual([
      "✓Everyone",
      "Unassigned0",
      "aliceyou · 1",
      "bob1",
    ]);
  } finally {
    unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a selected person the people list does not hold is still a row of the assignee control", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = mockPeople();
  const { unmount } = renderInbox("/?assignee=carol@example.com");
  try {
    await screen.findByText("Nothing matches these filters");
    await openAssignee(user);
    expect(await assigneeOptionTexts()).toEqual([
      "Everyone",
      "Unassigned",
      "aliceyou",
      "bob",
      "✓carol@example.com0",
    ]);
  } finally {
    unmount();
    listUsers.mockRestore();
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
  const { unmount } = renderInbox(["/agents", "/"], { routed: true });
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
    await toggleAssignee(user, /bob/);
    await waitFor(() => expect(filterAddress()).toBe("/?assignee=alice&assignee=bob"));

    await user.click(screen.getByRole("button", { name: "History back" }));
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
          pane={false}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByText("Which approach?");
    await toggleAssignee(user, /bob/);
    expect(changes).toEqual([{ assignees: ["alice", "bob"] }]);
    expect(screen.getByTestId("location").textContent).toBe("/");
    expect(screen.queryByText("Bob's question?")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    listUsers.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Show more in the Dismissed view keeps the focus while the next page is read", async () => {
  const restoreViewport = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const user = userEvent.setup();
  const answer = Promise.withResolvers<MyRepliesResponse>();
  const firstPage = {
    as_of: "2026-10-12T02:00:00Z",
    limit: INBOX_DISMISSED_PAGE,
    offset: 0,
    rows: [replyRow("c1")],
    total: 2,
  };
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const read = spyOn(api, "listMyReplies").mockImplementation((input) =>
    input?.cursor === "next"
      ? answer.promise
      : Promise.resolve({ ...firstPage, next_cursor: "next" })
  );
  const view = renderInbox("/?show=dismissed");
  try {
    const button = await screen.findByRole("button", { name: "Loading…" });
    const nextReads = () => read.mock.calls.filter(([input]) => input?.cursor === "next").length;
    expect(nextReads()).toBe(1);
    act(() => button.focus());
    await user.keyboard("{Enter}");
    expect(nextReads()).toBe(1);
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button.hasAttribute("disabled")).toBe(false);
    expect(button).toHaveFocus();
  } finally {
    await act(async () => answer.resolve({ ...firstPage, offset: 1, rows: [replyRow("c2")] }));
    view.unmount();
    restoreViewport();
    view.queryClient.clear();
    read.mockRestore();
    getInbox.mockRestore();
  }
});

test("Show more in the Dismissed view, pressed from the keyboard, keeps the focus from the press through the read it starts", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const restoreLayout = layDismissedRows("inbox-list", false);
  const nextPage = Promise.withResolvers<MyRepliesResponse>();
  const listReplies = spyOn(api, "listMyReplies").mockImplementation((input) => {
    if (input?.state !== "dismissed") return Promise.resolve(threadsAnswer([]));
    if (input.cursor === "next") return nextPage.promise;
    return Promise.resolve({ ...threadsAnswer(dismissedThreads(40)), next_cursor: "next" });
  });
  const reads = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    mockIssueReads(),
    mockCommentThreadReads([]),
  ];
  const stopFixup = emulateChromiumFocusFixup();
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/?show=dismissed"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <RouteProbe />
          <main>
            <Inbox />
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const nextReads = () =>
    listReplies.mock.calls.filter(
      ([input]) => input?.state === "dismissed" && input.cursor === "next"
    ).length;
  try {
    await waitFor(() => expect(rowIds()).toContain(dismissedId(1)));
    await endWindowScroll();
    const button = screen.getByRole("button", { name: "Show more" });
    act(() => button.focus({ preventScroll: true }));
    expect(button).toHaveFocus();
    expect(nextReads()).toBe(0);

    await user.keyboard("{Enter}");
    expect(nextReads()).toBe(1);
    await waitFor(() => expect(button).toHaveTextContent("Loading…"));
    expect(screen.getByRole("button", { name: "Loading…" })).toBe(button);
    expect(button).toHaveFocus();
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button.hasAttribute("disabled")).toBe(false);

    await user.keyboard("{Enter}");
    expect(nextReads()).toBe(1);
    expect(button).toHaveFocus();
  } finally {
    await act(async () => nextPage.resolve(threadsAnswer(dismissedThreads(10, 41))));
    view.unmount();
    client.clear();
    stopFixup();
    listReplies.mockRestore();
    for (const read of reads) read.mockRestore();
    restoreLayout();
    narrow();
  }
});

test("Assign to me keeps the focus while the assignment runs", async () => {
  const user = userEvent.setup();
  const orphan = issueAsk(
    { issue: { assignee: null, key: "CORE-1", title: "Nobody's issue" } },
    null
  );
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([orphan]);
  const getAsk = mockAskReads([orphan]);
  const answer = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockReturnValue(answer.promise);
  const view = renderInbox("/?assignee=unassigned", { pane: false });
  try {
    const name = "Assign CORE-1 to me";
    const button = await screen.findByRole("button", { name });
    await pressHeld(user, button, { name, sent: () => patch.mock.calls.length });
    expect(button).toHaveTextContent("Assigning…");
  } finally {
    getInbox.mockResolvedValue([]);
    await act(async () => answer.resolve(narrowIssueOf(orphan, "alice")));
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Assign to me PATCHes the viewer's lowercase login and keeps its row until the save lands", async () => {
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
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=unassigned", { pane: false });
  try {
    await screen.findByText("Orphan question?");
    await user.click(screen.getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Assigning CORE-3 to you…" })).toHaveTextContent(
        "Assigning…"
      )
    );
    expect(rowIds()).toEqual(["ask-orphan"]);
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
    await waitFor(() => expect(rowIds()).toEqual([]));
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Assign to me hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const orphan = (id: string, key: string) =>
    issueAsk(
      { id, issue: { assignee: null, key, title: "Unassigned issue" }, issue_key: key },
      null
    );
  const first = { ...orphan("ask-a", "CORE-1"), asked_of: "" };
  const second = orphan("ask-b", "CORE-2");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([first, second]);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const reread = Promise.withResolvers<InboxRow[]>();
  const patch = answerIssuePatches().mockReturnValue(save.promise);
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInboxFocusRegion("/?item=ask-a&assignee=unassigned", true);
  let notifications: HeldNotifications | undefined;
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const button = within(pane).getByRole("button", { name: "Assign CORE-1 to me" });
    act(() => button.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    expect(button).toHaveFocus();
    expect(rowIds()).toContain("ask-a");
    await afterFrameAndTasks();
    const confirmed = [
      {
        ...first,
        asked_of: null,
        issue: narrowIssueOf(first, "alice"),
        waiting_on_person: "alice",
      },
      second,
    ];
    getInbox.mockReturnValue(reread.promise);
    const reads = getInbox.mock.calls.length;
    notifications = holdNotifications();
    await act(async () => save.resolve(narrowIssueOf(first, "alice")));
    notifications.tell();
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(reads));
    await afterFrameAndTasks();
    expect(button).toHaveFocus();
    await act(async () => reread.resolve(confirmed));
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    await afterFrameAndTasks();
    expect(button).not.toBeInTheDocument();
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
  } finally {
    notifications?.tell();
    await act(async () => {
      save.resolve(narrowIssueOf(first, "alice"));
      reread.resolve([first, second]);
    });
    unmount();
    stopFixup();
    narrow();
    patch.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Assign to me pressed again after a stopped save, from another row, hands the focus on once its write lands", async () => {
  const narrow = widenToReadingPane();
  const orphan = (id: string, key: string) =>
    issueAsk(
      { id, issue: { assignee: null, key, title: "Unassigned issue" }, issue_key: key },
      null
    );
  const first = orphan("ask-a", "CORE-1");
  const second = orphan("ask-b", "CORE-2");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([first, second]);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const patch = answerIssuePatches().mockRejectedValue(
    new RequestTimeoutError("/api/v1/issues/CORE-1", KEYED_SEND_ATTEMPT_MS)
  );
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, unmount } = renderInbox("/?item=ask-a&assignee=unassigned");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const button = within(pane).getByRole("button", { name: "Assign CORE-1 to me" });
    jest.useFakeTimers();
    const user = userOnFakeClock();
    act(() => button.focus());
    await user.keyboard("{Enter}");
    act(() => screen.getByRole("checkbox", { name: /CORE-2/ }).focus());
    await stopTheLateWrite(queryClient);
    const attempts = patch.mock.calls.length;
    expect(selectedIds()).toEqual(["ask-a"]);

    const save = Promise.withResolvers<Issue>();
    patch.mockReturnValue(save.promise);
    act(() => button.focus());
    await user.keyboard("{Enter}");
    await tick(1_000);
    expect(patch).toHaveBeenCalledTimes(attempts + 1);
    expect(button).toHaveFocus();

    const assigned = narrowIssueOf(first, "alice");
    getInbox.mockResolvedValue([{ ...first, issue: assigned, waiting_on_person: "alice" }, second]);
    await act(async () => save.resolve(assigned));
    await tick(2_000);
    expect(rowIds()).toEqual(["ask-b"]);
    expect(button).not.toBeInTheDocument();
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
  } finally {
    realClock();
    unmount();
    stopFixup();
    narrow();
    patch.mockRestore();
    getIssue.mockRestore();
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
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Assigning CORE-3 to you…" })).toHaveTextContent(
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

function drawnChanges(commits: readonly { readonly drawn: string }[]): string[] {
  return commits
    .map(({ drawn }) => drawn)
    .filter((drawn, at, all) => at === 0 || all[at - 1] !== drawn);
}

function drawnAssign(askId: string): string {
  const row = document.querySelector(`[data-inbox-row="${askId}"]`);
  if (row === null) return "(no row)";
  const button = row.querySelector("button[data-inbox-assign], [data-head-assign] button");
  if (button === null) return "(no button)";
  const held = button.getAttribute("aria-disabled") === "true" ? "held" : "free";
  return `${held} ${button.textContent}`;
}

test("Assign to me stays held until it goes with its row, in the commit that draws its answer", async () => {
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
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([orphan]);
  const getAsk = mockAskReads([orphan]);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const commits = recordCommits<null>(() => drawnAssign("ask-orphan"));
  const { unmount } = renderInbox("/?assignee=unassigned", { commits, pane: false });
  try {
    await screen.findByText("Orphan question?");
    const button = screen.getByRole("button", { name: "Assign CORE-3 to me" });
    const fromPress = commits.markAt(button, "click");
    await user.click(button);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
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
    await waitFor(() => expect(rowIds()).toEqual([]));

    expect(drawnChanges(fromPress())).toEqual(["held Assigning…", "(no row)"]);
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an Assign to me that lands as its row goes, after the reader's press ended, still hands the focus its row held to the list's own stop", async () => {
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
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([orphan]);
  const getAsk = mockAskReads([orphan]);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=unassigned", { pane: false });
  try {
    await screen.findByText("Orphan question?");
    const button = screen.getByRole("button", { name: "Assign CORE-3 to me" });
    await user.click(button);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    expect(button).toHaveFocus();
    fireEvent.pointerDown(document.body);
    expect(button).toHaveFocus();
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
    await waitFor(() => expect(rowIds()).toEqual([]));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByTestId("inbox-list"));
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Assign to me goes with its row in the commit that draws its answer, though a second row shares its band", async () => {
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
  const other = issueAsk(
    {
      id: "ask-other",
      issue: { assignee: null, key: "CORE-5", title: "Nobody else's issue" },
      issue_key: "CORE-5",
      question: "Which format?",
    },
    null
  );
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([orphan, other]);
  const getAsk = mockAskReads([orphan, other]);
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const commits = recordCommits<null>(() => drawnAssign("ask-orphan"));
  const { unmount } = renderInbox("/?assignee=unassigned", { commits, pane: false });
  try {
    await screen.findByText("Orphan question?");
    expect(headings()).toEqual(["No priority (2)"]);
    expect(rowIds()).toEqual(["ask-orphan", "ask-other"]);
    const button = screen.getByRole("button", { name: "Assign CORE-3 to me" });
    const fromPress = commits.markAt(button, "click");
    await user.click(button);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    getInbox.mockResolvedValue([
      {
        ...orphan,
        issue: { assignee: "alice", key: "CORE-3", title: "Nobody's issue" },
        waiting_on_person: "alice",
      },
      other,
    ]);
    await act(async () => {
      save.resolve(narrowIssueOf(orphan, "alice"));
      await save.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-other"]));

    expect(drawnChanges(fromPress())).toEqual(["held Assigning…", "(no row)"]);
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a refused hand-on keeps its row in the reader's own list, with the reason and a working Retry", async () => {
  const user = userEvent.setup();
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
  const handAskTo = answerAskHandOns().mockImplementation(async () => {
    attempts += 1;
    return attempts === 1 ? firstHandOn.promise : handedBack;
  });
  const { unmount } = renderInbox("/", { pane: false });
  try {
    await screen.findByText("Hand this on?");
    await handOnFromMenu(user, rowOf("ask-mine"), "bob");
    await waitFor(() =>
      expect(handAskTo).toHaveBeenCalledWith("ask-mine", { asked_of: "bob" }, keyedAttempt)
    );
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

function renderInboxFocusRegion(route = "/", pane = false) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  return render(
    <MemoryRouter initialEntries={[route]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <main>{pane ? <Inbox /> : <Inbox keymapScope={DIALOG_SCOPE} pane={false} />}</main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("Hand to hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const mine = issueAsk({
    asked_of: "alice",
    id: "ask-mine",
    issue: { assignee: "bob", key: "CORE-4", title: "Bob's issue" },
    issue_key: "CORE-4",
    question: "Hand this on?",
  });
  const handedBack = { ...mine, asked_of: null, waiting_on_person: "bob" };
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([mine]);
  const getAsk = mockAskReads([mine]);
  const people = mockPeople();
  const landing = Promise.withResolvers<InboxRow>();
  const handAskTo = answerAskHandOns().mockReturnValue(landing.promise);
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInboxFocusRegion();
  let notifications: HeldNotifications | undefined;
  try {
    const more = await screen.findByRole("button", { name: "More actions" });
    await user.click(more);
    await user.click(await screen.findByRole("menuitem", { name: "Hand this question to…" }));
    const picker = await screen.findByRole("dialog", { name: "Hand this question to" });
    await user.click(await within(picker).findByRole("option", { name: /^bob\b/ }));
    expect(handAskTo).toHaveBeenCalledTimes(1);
    expect(more).toHaveFocus();
    await afterFrameAndTasks();
    getInbox.mockResolvedValue([handedBack]);
    notifications = holdNotifications();
    await act(async () => landing.resolve(handedBack));
    notifications.tell();
    await afterFrameAndTasks();
    expect(more).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Inbox list" }));
  } finally {
    notifications?.tell();
    await act(async () => landing.resolve(handedBack));
    unmount();
    stopFixup();
    people.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a hand-on Retry that lands takes its row out of the reader's list, though a second row shares its band", async () => {
  const user = userEvent.setup();
  const mine = issueAsk({
    asked_of: "alice",
    id: "ask-mine",
    issue: { assignee: "bob", key: "CORE-4", title: "Bob's issue" },
    issue_key: "CORE-4",
    question: "Hand this on?",
  });
  const other = issueAsk({
    id: "ask-other",
    issue: { assignee: "alice", key: "CORE-6", title: "Alice's issue" },
    issue_key: "CORE-6",
    question: "Keep this one?",
  });
  const rows = [mine, other];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const people = mockPeople();
  const firstHandOn = Promise.withResolvers<InboxRow>();
  let attempts = 0;
  const handedBack = { ...mine, asked_of: null, waiting_on_person: "bob" };
  const handAskTo = answerAskHandOns().mockImplementation(async () => {
    attempts += 1;
    return attempts === 1 ? firstHandOn.promise : handedBack;
  });
  const { unmount } = renderInbox("/", { pane: false });
  try {
    await screen.findByText("Hand this on?");
    expect(headings()).toEqual(["No priority (2)"]);
    expect(rowIds()).toEqual(["ask-mine", "ask-other"]);
    await handOnFromMenu(user, rowOf("ask-mine"), "bob");
    await waitFor(() =>
      expect(handAskTo).toHaveBeenCalledWith("ask-mine", { asked_of: "bob" }, keyedAttempt)
    );
    await waitFor(() => expect(screen.getByText("Handing on…")).toBeTruthy());
    expect(rowIds()).toEqual(["ask-mine", "ask-other"]);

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
    expect(rowIds()).toEqual(["ask-mine", "ask-other"]);

    getInbox.mockResolvedValue([handedBack, other]);
    await user.click(within(alert).getByRole("button", { name: /Retry/ }));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(rowIds()).toEqual(["ask-other"]));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    unmount();
    handAskTo.mockRestore();
    people.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test.each([
  ["an", "Assign to me", "hand-on"],
  ["a", "hand-on", "Assign to me"],
] as const)(
  "%s %s that lands takes its row out of the Unassigned list after Dispatch refused its %s, though a second row shares its band",
  async (_article, landing, refused) => {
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
    const other = issueAsk(
      {
        id: "ask-other",
        issue: { assignee: null, key: "CORE-5", title: "Nobody else's issue" },
        issue_key: "CORE-5",
        question: "Which format?",
      },
      null
    );
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([orphan, other]);
    const getAsk = mockAskReads([orphan, other]);
    const people = mockPeople();
    const save = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
    const handOn = Promise.withResolvers<InboxRow>();
    const handAskTo = answerAskHandOns().mockImplementation(() => handOn.promise);
    const handedOn = { ...orphan, asked_of: "bob", waiting_on_person: "bob" };
    const takes = {
      "Assign to me": {
        code: "ISSUE_CLOSED",
        land: async () => {
          save.resolve(narrowIssueOf(orphan, "alice"));
          await save.promise;
        },
        press: () => user.click(screen.getByRole("button", { name: "Assign CORE-3 to me" })),
        read: {
          ...orphan,
          issue: { assignee: "alice", key: "CORE-3", title: "Nobody's issue" },
          waiting_on_person: "alice",
        },
        refusal: "CORE-3 is closed; reopen it first",
        refuse: async (error: ApiError) => {
          save.reject(error);
          await save.promise.catch(() => undefined);
        },
        request: patchIssue,
      },
      "hand-on": {
        code: "ASK_NOT_OPEN",
        land: async () => {
          handOn.resolve(handedOn);
          await handOn.promise;
        },
        press: () => handOnFromMenu(user, rowOf("ask-orphan"), "bob"),
        read: handedOn,
        refusal: "only open asks may be handed to another person",
        refuse: async (error: ApiError) => {
          handOn.reject(error);
          await handOn.promise.catch(() => undefined);
        },
        request: handAskTo,
      },
    };
    const { unmount } = renderInbox("/?assignee=unassigned", { pane: false });
    try {
      await screen.findByText("Orphan question?");
      expect(headings()).toEqual(["No priority (2)"]);
      expect(rowIds()).toEqual(["ask-orphan", "ask-other"]);

      const first = takes[refused];
      await first.press();
      await waitFor(() => expect(first.request).toHaveBeenCalledTimes(1));
      await act(() => first.refuse(new ApiError(409, { code: first.code, error: first.refusal })));
      expect(await screen.findByRole("alert")).toHaveTextContent(first.refusal);
      expect(rowIds()).toEqual(["ask-orphan", "ask-other"]);

      const second = takes[landing];
      await second.press();
      await waitFor(() => expect(second.request).toHaveBeenCalledTimes(1));
      getInbox.mockResolvedValue([second.read, other]);
      await act(() => second.land());
      await waitFor(() => expect(rowIds()).toEqual(["ask-other"]));
    } finally {
      unmount();
      handAskTo.mockRestore();
      patchIssue.mockRestore();
      people.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("a press on a card's More actions closes the open Filter panel, and another card's open menu", async () => {
  const user = userEvent.setup();
  const rows = [
    issueAsk({ id: "ask-a", question: "First question?" }),
    issueAsk({
      id: "ask-b",
      issue: { assignee: "alice", key: "CORE-2", title: "Other thing" },
      issue_key: "CORE-2",
      question: "Second question?",
    }),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const people = mockPeople();
  const { unmount } = renderInbox("/", { pane: false });
  const moreActions = (askId: string) =>
    within(rowOf(askId)).getByRole("button", { name: "More actions" });
  const menus = () => screen.queryAllByRole("menu", { name: "More actions" });
  try {
    await screen.findByText("Second question?");
    await openFilterFields(user);
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeTruthy();
    await user.click(moreActions("ask-a"));
    expect(
      screen.queryByRole("dialog", { name: "Filter" }),
      "a press on More actions left the Filter panel open"
    ).toBeNull();
    await waitFor(() => expect(menus()).toHaveLength(1));
    const first = menus()[0];

    await user.click(moreActions("ask-b"));
    expect(
      first,
      "a press on another card's More actions left the first menu open"
    ).not.toBeInTheDocument();
    expect(menus()).toHaveLength(1);
    expect(moreActions("ask-b")).toHaveAttribute("aria-expanded", "true");
  } finally {
    unmount();
    people.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a sibling ask of the same issue leaving the list does not drop an in-flight Assign to me: its refusal still shows", async () => {
  const user = userEvent.setup();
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
    await waitFor(() =>
      expect(
        within(rowA() as HTMLElement).getByRole("button", { name: "Assigning CORE-3 to you…" })
      ).toHaveTextContent("Assigning…")
    );
    expect(
      within(rowOf("ask-b")).queryByRole("button", { name: /Assign .* to me/ })
    ).not.toBeInTheDocument();

    act(() => {
      queryClient.setQueriesData<InboxRow[]>({ queryKey: ["inbox"] }, (current) =>
        current?.filter((row) => row.id !== "ask-b")
      );
    });
    await waitFor(() => expect(screen.queryByText("Question B?")).not.toBeInTheDocument());
    expect(
      within(rowA() as HTMLElement).getByRole("button", { name: "Assigning CORE-3 to you…" })
    ).toBeTruthy();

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
    await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
    expect(rowIds()).toEqual(["ask-mine"]);
    expect(screen.getByRole("button", { name: /Blocked on you: 1 item/ })).toBeTruthy();
  } finally {
    own.unmount();
  }
  const everyone = renderInbox("/?assignee=everyone");
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Bob's question?");
    expect([...rowIds()].sort()).toEqual(["ask-bob", "ask-mine", "ask-orphan"]);
    expect(screen.getByRole("button", { name: /Blocked on you: 1 item/ })).toBeTruthy();
  } finally {
    everyone.unmount();
  }
  const getMyInbox = spyOn(api, "getMyInbox").mockImplementation((query) =>
    answerMyInbox(query, 1)
  );
  const narrowed = renderInbox(`/?assignee=${FIXTURE_PROJECT_DEFAULT}`);
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Orphan question?");
    expect(await screen.findByRole("button", { name: /Blocked on you: 1 item/ })).toBeTruthy();
  } finally {
    narrowed.unmount();
    getMyInbox.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Un-snooze keeps the focus while the un-snooze runs", async () => {
  const user = userEvent.setup();
  const ask = issueAsk({ snoozed_until: new Date(Date.now() + 60_000).toISOString() });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const getAsk = mockAskReads([ask]);
  const answer = Promise.withResolvers<void>();
  const unsnooze = answerAskUnsnoozes().mockReturnValue(answer.promise);
  const view = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await user.click(await screen.findByRole("button", { name: /^Snoozed \(1\)/ }));
    const name = `Un-snooze CORE-1: ${ask.question}`;
    const button = await screen.findByRole("button", { name });
    await pressHeld(user, button, { name, sent: () => unsnooze.mock.calls.length });
    expect(button).toHaveTextContent("Un-snoozing…");
  } finally {
    getInbox.mockResolvedValue([{ ...ask, snoozed_until: null }]);
    await act(async () => answer.resolve());
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    unsnooze.mockRestore();
  }
});

test("choosing Blocked on you narrows the list to what waits on the reader, with no chip and no count, and All takes it off", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?assignee=everyone");
  try {
    await screen.findByText("Bob's question?");
    const all = screen.getByRole("button", { name: "All" });
    expect(all).toHaveAttribute("aria-pressed", "true");
    await user.click(screen.getByRole("button", { name: /Blocked on you: 1 item/ }));

    await waitFor(() => expect(filterAddress()).toBe("/?section=needs-you"));
    expect(rowIds()).toEqual(["ask-mine"]);
    expect(screen.getByRole("button", { name: /Blocked on you: 1 item/ })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect(screen.queryByRole("button", { name: /^Remove .+ filter$/ })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Filter" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Clear filters" })).not.toBeInTheDocument();
    await user.click(all);
    await waitFor(() => expect(filterAddress()).toBe("/"));
    expect(all).toHaveAttribute("aria-pressed", "true");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("choosing Blocked on you takes the fields and the search off, so the list holds every ask it counts", async () => {
  const user = userEvent.setup();
  const rows = [
    issueAsk({ id: "ask-mine" }),
    inboxIssue("ask-urgent", "CORE-4", "Ship the fix tonight?", { priority: 0 }),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?priority=P0&q=ship&sort=urgency&group=waiting-on");
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Ship the fix tonight?");
    expect(rowIds()).toEqual(["ask-urgent"]);
    await user.click(screen.getByRole("button", { name: /^Blocked on you: 2 items/ }));

    await waitFor(() =>
      expect(filterAddress()).toBe("/?section=needs-you&sort=urgency&group=waiting-on")
    );
    expect([...rowIds()].sort()).toEqual(["ask-mine", "ask-urgent"]);
    expect(screen.getByRole("searchbox", { name: "Search asks" })).toHaveValue("");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Clear filters under Blocked on you takes the field off and keeps the section", async () => {
  const user = userEvent.setup();
  const rows = filterRows();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox(
    "/?section=needs-you&q=approach&sort=urgency&group=none&type=question"
  );
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Which approach?");
    expect(screen.getByRole("button", { name: "Filter · 1" })).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Clear filters" }));
    await waitFor(() =>
      expect(filterAddress()).toBe("/?section=needs-you&q=approach&sort=urgency&group=none")
    );
    expect(screen.getByRole("button", { name: /^Blocked on you\b/ })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Snooze folds a row into Snoozed until the reader un-snoozes it", async () => {
  const user = userEvent.setup();
  const askA = issueAsk({ id: "ask-a" });
  const askB = issueAsk({
    id: "ask-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    question: "Which format?",
  });
  let served: InboxRow[] = [askA, askB];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const unsnoozeAsk = answerAskUnsnoozes().mockImplementation(async (id) => {
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: null } : row));
  });
  const getAsk = mockAskReads([askA, askB]);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which format?");
    expect(headings()).toEqual(["Waiting on you (2)"]);
    expect(screen.getByRole("button", { name: /Blocked on you: 2 items/ })).toBeTruthy();

    const row = screen.getByTestId("ask-ask-b").closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-b row missing");
    const picked = new Date();
    setSystemTime(picked);
    await pickIn(
      user,
      () => within(row).getByLabelText("Snooze CORE-2: Which format?"),
      "Tomorrow"
    );

    await waitFor(() => expect(headings()).toEqual(["Waiting on you (1)", "Snoozed (1)"]));
    expect(rowIds()).toEqual(["ask-a"]);
    expect(screen.getByRole("button", { name: /Blocked on you: 1 item/ })).toBeTruthy();
    expect(snoozeAsk).toHaveBeenCalledTimes(1);
    const [, body] = snoozeAsk.mock.calls[0] ?? [];
    const nextMorning = new Date(picked);
    nextMorning.setDate(nextMorning.getDate() + 1);
    nextMorning.setHours(9, 0, 0, 0);
    expect(body?.snoozed_until).toBe(nextMorning.toISOString());

    await user.click(screen.getByRole("button", { name: /^Snoozed \(1\)/ }));
    const later = screen.getByTestId("ask-ask-b").closest<HTMLElement>("[data-inbox-row]");
    expect(later?.getAttribute("data-inbox-section")).toBe("later");

    await user.click(
      within(later as HTMLElement).getByRole("button", { name: "Un-snooze CORE-2: Which format?" })
    );
    await waitFor(() => expect(headings()).toEqual(["Waiting on you (2)"]));
    expect(unsnoozeAsk).toHaveBeenCalledWith("ask-b", { snoozed_until: null }, keyedAttempt);
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(screen.getByRole("button", { name: /Blocked on you: 2 items/ })).toBeTruthy();
  } finally {
    setSystemTime();
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
    unsnoozeAsk.mockRestore();
  }
});

test("an agent's reply on a snoozed row leaves it in Snoozed and off Waiting on you", async () => {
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
    await waitFor(() => expect(headings()).toEqual(["Snoozed (1)"]));
    expect(rowIds()).toEqual([]);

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

    expect(headings()).toEqual(["Snoozed (1)"]);
    expect(screen.queryByText("Waiting on you")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Blocked on you" })).toHaveTextContent(
      /^Blocked on you$/
    );
    expect(rowIds()).toEqual([]);

    await user.click(screen.getByRole("button", { name: /^Snoozed \(1\)/ }));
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
    await within(await screen.findByTestId("inbox-list")).findByText("Which format?");
    expect(headings()).toEqual(["Waiting on you (1)"]);
    expect(rowIds()).toEqual(["ask-lapsed"]);
    expect(screen.getByRole("button", { name: /Blocked on you: 1 item/ })).toBeTruthy();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a snooze still saving says Snoozing…, not Un-snoozing…, in the band its row is leaving", async () => {
  const user = userEvent.setup();
  const row = issueAsk({ id: "ask-b", question: "Which format?" });
  let served: InboxRow[] = [row];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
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
    const snooze = screen.getByLabelText("Snooze CORE-1: Which format?");
    await pickIn(user, () => snooze, "Tomorrow");

    await waitFor(() => expect(document.querySelector("[data-inbox-snoozed-until]")).toBeTruthy());
    expect(screen.getByText("Snoozing…")).toBeTruthy();
    expect(screen.queryByText("Un-snoozing…")).not.toBeInTheDocument();

    await act(async () => {
      settle?.();
      await Promise.resolve();
    });
    await waitFor(() => expect(headings()).toEqual(["Snoozed (1)"]));
    await user.click(screen.getByRole("button", { name: /^Snoozed \(1\)/ }));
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
    const snooze = screen.getByLabelText("Snooze CORE-1: Which format?");
    await pickIn(user, () => snooze, "Tomorrow");

    await waitFor(() => expect(headings()).toEqual(["Waiting on you (1)"]));
    expect(rowIds()).toEqual(["ask-b"]);
    expect(screen.getByText("snoozed_until must be in the future")).toBeTruthy();
    expect(screen.getByRole("button", { name: /Blocked on you: 1 item/ })).toBeTruthy();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a snooze the reader stopped says what Retry does, not a message's words", async () => {
  const row = issueAsk({ id: "ask-b", question: "Which format?" });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([row]);
  const snoozeAsk = answerAskSnoozes().mockRejectedValue(
    new NetworkError("/api/v2/me/marks/ask/ask-b", new TypeError("Failed to fetch"))
  );
  const getAsk = mockAskReads([row]);
  const { queryClient, unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which format?");
    jest.useFakeTimers();
    const snooze = screen.getByLabelText("Snooze CORE-1: Which format?");
    await pickIn(userOnFakeClock(), () => snooze, "Tomorrow");
    await stopTheLateWrite(queryClient);

    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the snooze", "saved", {
        method: "PATCH",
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

test("a snooze's Retry is of the ask its press was of, under its key, from the control drawn for that ask again", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const snoozeAsk = answerAskSnoozes().mockRejectedValue(
    new NetworkError("/api/v2/me/marks/ask/ask-a", new TypeError("Failed to fetch"))
  );
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const drawn = (askId: string) => (
    <QueryClientProvider client={queryClient}>
      <SnoozeWrites>
        <SnoozeControl askId={askId} label={askId} snoozedUntil={null} />
      </SnoozeWrites>
    </QueryClientProvider>
  );
  const view = render(drawn("ask-a"));
  try {
    const snooze = screen.getByLabelText("Snooze ask-a");
    await pickIn(user, () => snooze, "Tomorrow");
    await stopTheLateWrite(queryClient);
    const stoppedKey = snoozeAsk.mock.calls[0]?.[2]?.key;
    const stopped = snoozeAsk.mock.calls.length;

    view.rerender(drawn("ask-b"));
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();

    view.rerender(drawn("ask-a"));
    snoozeAsk.mockImplementation((_id, { snoozed_until }) => {
      const { promise, resolve } = Promise.withResolvers<AskSnoozeMark>();
      setTimeout(() => resolve({ snoozed_until }), 100);
      return promise;
    });
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(1_000);
    expect(screen.getByRole("status").textContent).toBe("");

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

test("a snooze out when the control is drawn for another ask holds the row of the ask it was pressed on", async () => {
  const user = userEvent.setup();
  const landing = Promise.withResolvers<{ snoozed_until: string }>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(() => landing.promise);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const held: string[][] = [];
  const onOut = (out: ReadonlySet<string>) => {
    held.push([...out]);
  };
  const drawn = (askId: string) => (
    <QueryClientProvider client={queryClient}>
      <SnoozeWrites onOut={onOut}>
        <SnoozeControl askId={askId} label={askId} snoozedUntil={null} />
      </SnoozeWrites>
    </QueryClientProvider>
  );
  const view = render(drawn("ask-a"));
  try {
    const snooze = screen.getByLabelText("Snooze ask-a");
    await pickIn(user, () => snooze, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    expect(held).toEqual([[], ["ask-a"]]);

    view.rerender(drawn("ask-b"));
    expect(held).toEqual([[], ["ask-a"]]);

    landing.resolve({ snoozed_until: "2026-11-17T09:00:00Z" });
    await waitFor(() => expect(held.length).toBe(3));
    expect(held).toEqual([[], ["ask-a"], []]);
  } finally {
    view.unmount();
    snoozeAsk.mockRestore();
  }
});

function drawnSnooze(askId: string, label: string): string {
  const row = document.querySelector<HTMLElement>(`[data-inbox-row="${askId}"]`);
  if (row === null) return "(no row)";
  const control =
    within(row).queryByLabelText(`Snooze ${label}`) ??
    [...row.querySelectorAll("button[aria-label]")].find((button) =>
      [`Un-snooze ${label}`, `Un-snoozing… ${label}`].includes(
        button.getAttribute("aria-label") ?? ""
      )
    ) ??
    null;
  if (control === null) return "(no control)";
  const held = control.getAttribute("aria-disabled") === "true" ? "held" : "free";
  return `${control.matches("[data-inbox-snooze]") ? "Snooze" : "Un-snooze"} ${held}`;
}

async function pressDrawnSnooze(user: UserEvent, askId: string, label: string): Promise<void> {
  const row = rowOf(askId);
  const unsnooze = within(row).queryByRole("button", { name: `Un-snooze ${label}` });
  if (unsnooze === null) {
    const trigger = within(row).getByLabelText(`Snooze ${label}`);
    await user.click(trigger);
    if (trigger.getAttribute("aria-expanded") === "true") {
      await user.click(within(panelOf(trigger)).getByRole("option", { name: "Next week" }));
    }
  } else {
    await user.click(unsnooze);
  }
}

test("a Snooze pick keeps its row in its band, held, through the commit after its answer, and its row folds away with the trigger still held", async () => {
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
    question: "Which owner?",
  });
  let served: InboxRow[] = [askA, askB, askC];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads([askA, askB, askC]);
  const commits = recordCommits<null>(() => drawnSnooze("ask-b", "CORE-2: Which format?"));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <main>
            <commits.Recorded host={null}>
              <Inbox pane={false} />
            </commits.Recorded>
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByText("Which format?");
    const bands = headings();
    const band = rowOf("ask-b").getAttribute("data-inbox-group");
    const trigger = within(rowOf("ask-b")).getByLabelText("Snooze CORE-2: Which format?");
    act(() => trigger.focus());
    await user.click(trigger);
    const tomorrow = within(panelOf(trigger)).getByRole("option", { name: "Tomorrow" });
    const fromPick = commits.markAt(tomorrow, "click");
    await user.click(tomorrow);
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(trigger).toHaveFocus();
    expect(headings()).toEqual(bands);
    expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]);
    expect(rowOf("ask-b").getAttribute("data-inbox-group")).toBe(band);
    expect(rowOf("ask-b").querySelector("[data-inbox-snoozed-until]")).not.toBeNull();

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-c"]));
    expect(drawnChanges(fromPick())).toEqual(["Snooze held", "(no row)"]);
    expect(screen.getByRole("button", { name: /^Snoozed \(1\)/ })).toBeTruthy();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("an Un-snooze press keeps its button held in Snoozed through the commit after its answer, and its row leaves Snoozed with the button still held", async () => {
  const user = userEvent.setup();
  const askA = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const askB = inboxIssue("ask-b", "CORE-2", "Which format?", { snoozed_until: soon() });
  const askC = inboxIssue("ask-c", "CORE-3", "Which owner?", { snoozed_until: soon() });
  let served: InboxRow[] = [askA, askB, askC];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const unsnoozeAsk = answerAskUnsnoozes().mockImplementation(async (id) => {
    await landing.promise;
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: null } : row));
  });
  const getAsk = mockAskReads([askA, askB, askC]);
  const commits = recordCommits<null>(() => drawnSnooze("ask-b", "CORE-2: Which format?"));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/?group=waiting-on"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <main>
            <commits.Recorded host={null}>
              <Inbox pane={false} />
            </commits.Recorded>
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByText("Which approach?");
    await user.click(screen.getByRole("button", { name: /^Waiting on you \(1\)/ }));
    await user.click(screen.getByRole("button", { name: /^Snoozed \(2\)/ }));
    const button = await screen.findByRole("button", { name: "Un-snooze CORE-2: Which format?" });
    act(() => button.focus());
    const fromPress = commits.markAt(button, "click");
    await user.click(button);
    await waitFor(() => expect(unsnoozeAsk).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(rowIds()).toEqual(["ask-b", "ask-c"]);
    expect(rowOf("ask-b")).toHaveAttribute("data-inbox-section", "later");

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-c"]));
    await afterFrameAndTasks();
    expect(drawnChanges(fromPress())).toEqual(["Un-snooze held", "(no row)"]);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    unsnoozeAsk.mockRestore();
  }
});

test("the bar's Snooze keeps its rows in their band until its write lands", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which owner?");
    await user.click(within(rowOf("ask-a")).getByRole("checkbox", { name: /^Select / }));
    await user.click(within(rowOf("ask-b")).getByRole("checkbox", { name: /^Select / }));
    await screen.findByText("2 selected");
    const picker = screen.getByLabelText("Snooze selected asks");
    await pickIn(user, () => picker, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));

    expect(screen.getByText("Snoozing 2…")).toBeTruthy();
    expect(headings()).toEqual(["Waiting on you (3)"]);
    expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]);

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-c"]));
    expect(headings()).toEqual(["Waiting on you (1)", "Snoozed (2)"]);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a bulk Snooze deep in a long list hands the focus to the row that moves up into the place of the row marked last, with no scroll", async () => {
  const user = userEvent.setup();
  const rows = Array.from({ length: 20 }, (_, index) =>
    inboxIssue(`ask-${index + 1}`, `CORE-${index + 1}`, `Question ${index + 1}?`)
  );
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const laidOut = layRowsOut("[data-inbox-row]", 9);
  const moves = watchMoves();
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Question 20?");
    const [marked, last, next] = rowIds().slice(11, 14);
    await user.click(within(rowOf(marked)).getByRole("checkbox", { name: /^Select / }));
    await user.click(within(rowOf(last)).getByRole("checkbox", { name: /^Select / }));
    await screen.findByText("2 selected");
    const landing = rowOf(next);
    const picker = screen.getByLabelText("Snooze selected asks");
    await pickIn(user, () => picker, "Tomorrow");
    await waitFor(() => expect(rowIds()).not.toContain(last));
    expect(screen.queryByRole("toolbar", { name: "Selected rows" })).not.toBeInTheDocument();
    await waitFor(() => expect(landing).toHaveFocus());
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: landing });
    expect(moves.scrolled).toEqual([]);
  } finally {
    unmount();
    moves.restore();
    laidOut();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

function scrollWindowFrom(scrollY: number): () => void {
  const scrollYWas = Object.getOwnPropertyDescriptor(window, "scrollY");
  const scrollByWas = window.scrollBy;
  const scrollTo = (value: number) =>
    Object.defineProperty(window, "scrollY", { configurable: true, value, writable: true });
  scrollTo(scrollY);
  window.scrollBy = ((x: number | ScrollToOptions, y?: number) => {
    const by = typeof x === "number" ? y : x.top;
    if (by !== undefined) scrollTo(window.scrollY + by);
  }) as typeof window.scrollBy;
  return () => {
    window.scrollBy = scrollByWas;
    if (scrollYWas === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollYWas);
    }
  };
}

const LAID_ROW_PX = 100;

function layRowsDown(scrollY: number, above: () => number = () => 0): () => void {
  const real = Element.prototype.getBoundingClientRect;
  const scrolled = scrollWindowFrom(scrollY);
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.matches('[data-testid="inbox-list"] > *')) {
      const count = document.querySelectorAll("[data-inbox-row]").length;
      return new DOMRect(0, above() - window.scrollY, 200, count * LAID_ROW_PX);
    }
    const row = this.matches('[data-inbox-row], [role="checkbox"]')
      ? this.closest("[data-inbox-row]")
      : null;
    if (row === null) return real.call(this);
    const rows = [...document.querySelectorAll("[data-inbox-row]")];
    const top = above() + rows.indexOf(row) * LAID_ROW_PX - window.scrollY;
    return new DOMRect(0, top, 200, LAID_ROW_PX);
  });
  return () => {
    rect.mockRestore();
    scrolled();
  };
}

function listThreads(count: number, asks: readonly InboxRow[] = []): () => void {
  const threads = Array.from({ length: count }, (_, index) => replyRow(`c${index + 1}`));
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([...asks]),
    mockAskReads(asks),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 200,
      offset: 0,
      rows: threads,
      total: threads.length,
    }),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    mockCommentThreadReads([]),
  ];
  return () => {
    for (const mock of mocks) mock.mockRestore();
  };
}

test("a bulk Dismiss lets the row it is taking away go though the hand-off parked the focus in it", async () => {
  const user = userEvent.setup();
  const reads = listThreads(12);
  const settle = Promise.withResolvers<{ dismissed: number }>();
  answerInboxDismisses().mockReturnValue(settle.promise);
  const laidOut = layRowsDown(0);
  const moves = watchMoves();
  const { unmount } = renderInbox("/?group=none");
  try {
    await waitFor(() => expect(rowIds()).toHaveLength(12));
    const order = rowIds();
    const marked = order.slice(2, 4);
    for (const id of [...marked].reverse()) await user.click(markOf(id));
    await screen.findByText("2 selected");

    const parked = markOf(marked[0] as string);

    await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
    await waitFor(() => expect(moves.focused.map((move) => move.target)).toContain(parked));
    await waitFor(() => expect(rowIds()).toEqual(order.filter((id) => !marked.includes(id))));
    const landing = shortRow(order[4] as string);
    await waitFor(() => expect(landing).toHaveFocus());
  } finally {
    await act(async () => {
      settle.resolve({ dismissed: 2 });
    });
    unmount();
    moves.restore();
    laidOut();
    reads();
  }
});

test("a bulk Snooze lets the row it is taking away go though the hand-off parked the focus in it", async () => {
  const user = userEvent.setup();
  const rows = Array.from({ length: 12 }, (_, index) =>
    inboxIssue(`ask-${index + 1}`, `CORE-${index + 1}`, `Question ${index + 1}?`)
  );
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landed = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landed.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const laidOut = layRowsDown(0);
  const moves = watchMoves();
  const { unmount } = renderInbox("/?group=waiting-on");
  try {
    await screen.findByText("Question 12?");
    const order = rowIds();
    const marked = order[2] as string;
    await user.click(markOf(marked));
    await screen.findByText("1 selected");
    const picker = screen.getByLabelText("Snooze selected asks");
    await pickIn(user, () => picker, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    const parked = markOf(marked);
    await waitFor(() => expect(moves.focused.map((move) => move.target)).toContain(parked));

    await act(async () => {
      landed.resolve();
      await landed.promise;
    });
    await waitFor(() => expect(rowIds()).not.toContain(marked));
    const landing = shortRow(order[3] as string);
    await waitFor(() => expect(landing).toHaveFocus());
  } finally {
    unmount();
    moves.restore();
    laidOut();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("after a refused bulk Snooze, Clear selection lands on the row marked last and owes nothing", async () => {
  const user = userEvent.setup();
  const rows = Array.from({ length: 12 }, (_, index) =>
    inboxIssue(`ask-${index + 1}`, `CORE-${index + 1}`, `Question ${index + 1}?`)
  );
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => rows);
  const snoozeAsk = answerAskSnoozes().mockRejectedValue(new ApiError(409, { error: "conflict" }));
  const getAsk = mockAskReads(rows);
  const laidOut = layRowsDown(0);
  const { unmount } = renderInbox("/?group=waiting-on");
  try {
    await screen.findByText("Question 12?");
    const order = rowIds();
    const marked = order[2] as string;
    await user.click(markOf(marked));
    await screen.findByText("1 selected");
    const picker = screen.getByLabelText("Snooze selected asks");
    await pickIn(user, () => picker, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    await screen.findByText(/Could not snooze 1 of 1/u);

    await user.click(screen.getByRole("button", { name: "Clear selection" }));
    await waitFor(() => expect(markOf(marked)).toHaveFocus());
    document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    await afterFrameAndTasks();
    expect(markOf(marked)).toHaveFocus();
  } finally {
    unmount();
    laidOut();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

function heldReadsAndSnoozes(rows: readonly InboxRow[]) {
  let served: InboxRow[] = [...rows];
  let holding = false;
  const heldReads: (() => void)[] = [];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => {
    if (holding) {
      const held = Promise.withResolvers<void>();
      heldReads.push(held.resolve);
      await held.promise;
    }
    return served;
  });
  const verdicts = new Map<string, (taken: boolean) => void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    const verdict = Promise.withResolvers<boolean>();
    verdicts.set(id, verdict.resolve);
    if (!(await verdict.promise)) {
      throw new ApiError(400, {
        code: "SNOOZE_INPUT",
        error: "snoozed_until must be in the future",
      });
    }
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const decide = async (id: string, taken: boolean) => {
    await act(async () => {
      verdicts.get(id)?.(taken);
    });
  };
  return {
    hold: () => {
      holding = true;
    },
    land: (id: string) => decide(id, true),
    refuse: (id: string) => decide(id, false),
    release: () => {
      holding = false;
      for (const answer of heldReads.splice(0)) answer();
    },
    restore: () => {
      getInbox.mockRestore();
      snoozeAsk.mockRestore();
    },
    serve: (next: (rows: InboxRow[]) => InboxRow[]) => {
      served = next(served);
    },
    snoozeAsk,
  };
}

async function snoozeRow(user: UserEvent, askId: string, label: string): Promise<void> {
  await pickIn(user, () => within(rowOf(askId)).getByLabelText(`Snooze ${label}`), "Tomorrow");
}

async function clearSelectionUntilTheRead(
  user: UserEvent,
  marked: string,
  release: () => void
): Promise<void> {
  await user.click(screen.getByRole("button", { name: /^Snoozed \(1\)/ }));
  const mark = () => within(rowOf(marked)).getByRole("checkbox", { name: /^Select / });
  await user.click(mark());
  await screen.findByText("1 selected");
  await user.click(screen.getByRole("button", { name: "Clear selection" }));
  const stop = screen.getByTestId("inbox-list");
  await waitFor(() => expect(stop).toHaveFocus());
  await afterFrameAndTasks();
  expect(stop).toHaveFocus();

  await act(async () => {
    release();
  });
  await waitFor(() => expect(mark()).toHaveFocus());
}

test("a row's Snooze that lands while the reads are held names its row until a read answers, past another write's optimistic update", async () => {
  const user = userEvent.setup();
  const declined = inboxIssue("ask-b", "CORE-2", "Which format?");
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    declined,
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  const inbox = heldReadsAndSnoozes(rows);
  const getAsk = mockAskReads(rows);
  const declineAsk = answerAskDeclines().mockImplementation(async () => {
    inbox.serve((served) => served.filter((row) => row.id !== "ask-b"));
    return {
      ...declined,
      resolution: {
        actor: { id: "alice", kind: "user" },
        at: "2026-09-11T03:00:00Z",
        dispatch_words: "The person chose not to answer this question.",
        kind: "declined",
        reason: "",
      },
      state: "resolved",
    };
  });
  const laidOut = layRowsDown(10 * LAID_ROW_PX);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which owner?");
    await snoozeRow(user, "ask-a", "CORE-1: Which approach?");
    await waitFor(() => expect(inbox.snoozeAsk).toHaveBeenCalledTimes(1));
    inbox.hold();
    await inbox.land("ask-a");
    await waitFor(() => expect(rowIds()).toEqual(["ask-b", "ask-c"]));

    const card = screen.getByTestId("ask-ask-b");
    await user.click(within(card).getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    await waitFor(() => expect(declineAsk).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(rowIds()).toEqual(["ask-c"]));

    await clearSelectionUntilTheRead(user, "ask-c", inbox.release);
  } finally {
    unmount();
    inbox.release();
    laidOut();
    declineAsk.mockRestore();
    getAsk.mockRestore();
    inbox.restore();
  }
});

test("a refused row Snooze rolls back its own ask alone: another ask whose Snooze landed meanwhile stays out of the list, named until a read answers", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  const inbox = heldReadsAndSnoozes(rows);
  const getAsk = mockAskReads(rows);
  const laidOut = layRowsDown(10 * LAID_ROW_PX);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which owner?");
    await snoozeRow(user, "ask-b", "CORE-2: Which format?");
    await waitFor(() => expect(inbox.snoozeAsk).toHaveBeenCalledTimes(1));
    await snoozeRow(user, "ask-a", "CORE-1: Which approach?");
    await waitFor(() => expect(inbox.snoozeAsk).toHaveBeenCalledTimes(2));
    inbox.hold();
    await inbox.land("ask-a");
    await waitFor(() => expect(rowIds()).toEqual(["ask-b", "ask-c"]));

    await inbox.refuse("ask-b");
    await screen.findByText("snoozed_until must be in the future");
    await waitFor(() =>
      expect(rowOf("ask-b").querySelector("[data-inbox-snoozed-until]")).toBeNull()
    );
    expect(rowIds()).toEqual(["ask-b", "ask-c"]);

    await clearSelectionUntilTheRead(user, "ask-c", inbox.release);
  } finally {
    unmount();
    inbox.release();
    laidOut();
    getAsk.mockRestore();
    inbox.restore();
  }
});

test("after a refused bulk Dismiss, Clear selection lands on a row that came back and owes nothing", async () => {
  const user = userEvent.setup();
  const reads = listThreads(12);
  const refusal = Promise.withResolvers<{ dismissed: number }>();
  answerInboxDismisses().mockReturnValue(refusal.promise);
  const laidOut = layRowsDown(0);
  const { unmount } = renderInbox("/?group=none");
  try {
    await waitFor(() => expect(rowIds()).toHaveLength(12));
    const order = rowIds();
    const marked = order.slice(2, 4);
    for (const id of [...marked].reverse()) await user.click(markOf(id));
    await screen.findByText("2 selected");
    await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
    await waitFor(() => expect(rowIds()).toEqual(order.filter((id) => !marked.includes(id))));
    const landing = shortRow(order[4] as string);
    await waitFor(() => expect(landing).toHaveFocus());

    await act(async () => {
      refusal.reject(new ApiError(409, { error: "conflict" }));
    });
    await screen.findByText(/could not dismiss/iu);
    await waitFor(() => expect(rowIds()).toEqual(order));
    expect(landing).toHaveFocus();

    const back = marked[1] as string;
    await user.click(markOf(back));
    await screen.findByText("1 selected");
    await user.click(screen.getByRole("button", { name: "Clear selection" }));
    await afterFrameAndTasks();
    expect(screen.queryByText("1 selected")).toBeNull();
    expect(markOf(back)).toHaveFocus();
    document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    await afterFrameAndTasks();
    expect(markOf(back)).toHaveFocus();
  } finally {
    unmount();
    laidOut();
    reads();
  }
});

test("the bar's Dismiss of the list's last threads lands the focus once, on the empty message, and never by the bar's landing and the list's own both", async () => {
  const user = userEvent.setup();
  const reads = listThreads(2);
  const settle = Promise.withResolvers<{ dismissed: number }>();
  answerInboxDismisses().mockReturnValue(settle.promise);
  const real = HTMLElement.prototype.focus;
  const moves: { standing: boolean; to: string }[] = [];
  let watching = false;
  const focus = spyOn(HTMLElement.prototype, "focus").mockImplementation(function (
    this: HTMLElement,
    options?: FocusOptions
  ) {
    if (watching) {
      moves.push({
        standing: document.querySelector("[data-inbox-row]") !== null,
        to: this.getAttribute("aria-label") ?? this.tagName,
      });
    }
    real.call(this, options);
  });
  const { unmount } = renderInbox("/?group=none");
  try {
    await waitFor(() => expect(rowIds()).toHaveLength(2));
    for (const id of rowIds()) await user.click(markOf(id));
    await screen.findByText("2 selected");
    const dismiss = screen.getByRole("button", { name: "Dismiss selected threads" });
    act(() => dismiss.focus());
    watching = true;
    await user.keyboard("{Enter}");
    const empty = await screen.findByRole("region", { name: "Inbox empty state" });
    await waitFor(() => expect(empty).toHaveFocus());
    await afterFrameAndTasks();
    expect(empty).toHaveFocus();
    expect(
      moves.filter(({ standing }) => !standing).map(({ to }) => to),
      "the focus moves made once the threads had gone"
    ).toEqual(["Inbox empty state"]);
    expect(
      moves.filter(({ standing }) => standing).map(({ to }) => to),
      "the focus moves made while the threads stood"
    ).toEqual(["Inbox list"]);
  } finally {
    await act(async () => {
      settle.resolve({ dismissed: 2 });
    });
    unmount();
    focus.mockRestore();
    reads();
  }
});

test("beside the column, the reader's own Dismiss of the last row from the column's head puts the focus on the list's own stop", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const reads = listThreads(1);
  const settle = Promise.withResolvers<{ dismissed: number }>();
  answerInboxDismisses().mockReturnValue(settle.promise);
  const { unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1"]));
    await user.click(shortRow("reply:c1"));
    await waitFor(() => expect(selectedIds()).toEqual(["reply:c1"]));
    const pane = within(await screen.findByTestId("inbox-pane"));
    await user.click(pane.getByRole("button", { name: /^Dismiss: / }));
    await waitFor(() => expect(rowIds()).toEqual([]));
    await afterFrameAndTasks();
    expect(screen.queryByTestId("inbox-pane")).toBeNull();
    expect(document.activeElement).toBe(screen.getByTestId("inbox-list"));
  } finally {
    await act(async () => {
      settle.resolve({ dismissed: 1 });
    });
    unmount();
    reads();
    narrow();
  }
});

test("beside the column, a live read that takes the last row away with nothing of the reader's armed leaves the focus on the body and scrolls nothing", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  let threads = [replyRow("c1")];
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listMyReplies").mockImplementation(async () => threadsAnswer(threads)),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    mockCommentThreadReads([]),
  ];
  const { queryClient, unmount } = renderInbox();
  const moves = watchMoves();
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1"]));
    await user.click(shortRow("reply:c1"));
    await waitFor(() => expect(selectedIds()).toEqual(["reply:c1"]));
    const scroller = await screen.findByTestId("inbox-pane-scroller");
    act(() => scroller.focus());
    await act(async () => rest());
    const scrollY = window.scrollY;
    const focusedBefore = moves.focused.length;
    const scrolledBefore = moves.scrolled.length;

    threads = [];
    await act(async () => {
      await queryClient.invalidateQueries();
    });
    await waitFor(() => expect(rowIds()).toEqual([]));
    await afterFrameAndTasks();
    expect(screen.queryByTestId("inbox-pane")).toBeNull();
    expect(document.activeElement).toBe(document.body);
    expect(moves.focused.slice(focusedBefore)).toEqual([]);
    expect(moves.scrolled.slice(scrolledBefore)).toEqual([]);
    expect(window.scrollY).toBe(scrollY);
  } finally {
    unmount();
    moves.restore();
    for (const mock of mocks) mock.mockRestore();
    narrow();
  }
});

test.each(lateEndings)(
  "a Mark all read %s says that the marks may have been saved",
  async (_ending, { end, stopped }) => {
    const reads = listThreads(1);
    const opened = spyOn(api, "getComment").mockImplementation(() => new Promise<never>(() => {}));
    const marks = answerInboxReads().mockRejectedValue(
      new NetworkError("/api/v1/me/inbox/read", new TypeError("Failed to fetch"))
    );
    const { queryClient, unmount } = renderInbox("/?group=none");
    try {
      const user = userEvent.setup();
      const bar = await waitFor(() => {
        const found = document.querySelector<HTMLElement>('[data-control="control-row"]');
        if (found === null) throw new Error("expected the list's control row");
        return found;
      });
      await user.click(await within(bar).findByRole("button", { name: "More" }));
      const markAll = await screen.findByRole("menuitem", { name: "Mark all read" });
      expect(markAll).toHaveTextContent(/^Mark all read$/);
      expect(markAll.querySelector('svg[data-icon="check"]')).not.toBeNull();
      jest.useFakeTimers();
      await userOnFakeClock().click(markAll);
      await end(queryClient, marks);

      expect(screen.getByRole("alert").textContent).toBe(
        stoppedWriteNote("the read mark", "saved", {
          anew: "The Inbox is read again from Dispatch, and Mark all read sends a new mark for any thread still unread.",
          stopped,
        })
      );
    } finally {
      realClock();
      unmount();
      reads();
      opened.mockRestore();
    }
  }
);

test("a Labels pick keeps the threads carrying every picked label, counts beside each label, and offers no Mark all read", async () => {
  const user = userEvent.setup();
  const labeled = (id: string, labels: readonly string[]): MyReplyRow =>
    ({ ...replyRow(id), labels: [...labels] }) as MyReplyRow;
  const threads = [
    labeled("c1", ["Frontend", "ops"]),
    labeled("c2", ["frontend"]),
    labeled("c3", ["Backend"]),
  ];
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    mockAskReads([]),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 200,
      offset: 0,
      rows: threads,
      total: threads.length,
    }),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    mockCommentThreadReads([]),
  ];
  const bar = () => {
    const found = document.querySelector<HTMLElement>('[data-control="control-row"]');
    if (found === null) throw new Error("expected the list's control row");
    return found;
  };
  const markAllOffered = async (): Promise<boolean> => {
    const more = within(bar()).queryByRole("button", { name: "More" });
    if (more === null) return false;
    await user.click(more);
    const offered = screen.queryByRole("menuitem", { name: "Mark all read" }) !== null;
    await user.keyboard("{Escape}");
    return offered;
  };
  const labelOptions = async (): Promise<HTMLElement> => {
    await openFilterFields(user);
    const trigger = screen.getByRole("button", { name: "Filter by label" });
    if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
    return screen.findByRole("listbox", { name: "Labels options" });
  };
  const { unmount } = renderInbox("/?group=none");
  try {
    await waitFor(() => expect(rowIds()).toHaveLength(3));
    const of = (...threadIds: string[]) =>
      rowIds().filter((id) => threadIds.some((thread) => id.endsWith(thread)));
    const frontend = of("c1", "c2");
    expect(frontend).toHaveLength(2);
    expect(await markAllOffered()).toBe(true);

    let options = await labelOptions();
    expect(optionNames(options)).toEqual(["Backend, 1 rows", "Frontend, 2 rows", "ops, 1 rows"]);
    await user.click(within(options).getByRole("option", { name: /^Frontend/ }));
    await waitFor(() => expect(rowIds()).toEqual(frontend));
    expect(filterAddress()).toBe("/?group=none&label=Frontend");
    options = await labelOptions();
    expect(optionNames(options)).toEqual(["Backend, 0 rows", "Frontend, 2 rows", "ops, 1 rows"]);
    await user.click(within(options).getByRole("option", { name: /^ops/ }));
    await waitFor(() => expect(rowIds()).toEqual(of("c1")));
    expect(rowIds()).toHaveLength(1);
    expect(filterAddress()).toBe("/?group=none&label=Frontend&label=ops");
    expect(screen.getByRole("button", { name: "Filter · 2" })).toBeTruthy();
    await user.keyboard("{Escape}");
    await user.keyboard("{Escape}");

    expect(await markAllOffered()).toBe(false);
  } finally {
    unmount();
    for (const mock of mocks) mock.mockRestore();
  }
});

test.each([...OWN_SEND_SIZES])(
  "a Reply from its card in the drawer with %s listed, its thread dismissed elsewhere, leaves the focus on the body as its row goes",
  async (size) => {
    const user = userEvent.setup();
    const next = inboxIssue("ask-b", "CORE-2", "Second question?");
    const settled = issueAsk({
      answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "Ship it.", user: "bob" },
      id: "ask-done",
      issue: { assignee: "bob", key: "CORE-3", title: "Bob's issue" },
      issue_key: "CORE-3",
      question: "Which approach?",
      state: "answered",
    });
    const thread = replyRow("ask-done", {
      issue: { key: "CORE-3", title: "Bob's issue" },
      kind: "ask",
      ref: "/issues/CORE-3/asks/ask-done",
      subject: "Which approach?",
    });
    const others = size === "two rows" ? [next] : [];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(others);
    const getAsk = mockAskReads([next, settled]);
    const getIssue = mockIssueReads();
    const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue(threadsAnswer([thread]));
    const landing = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments().mockReturnValue(landing.promise);
    const moves = watchMoves();
    const { queryClient, unmount } = renderInbox("/?group=none", { pane: false });
    try {
      const listed = ["reply:ask-done", ...others.map((ask) => ask.id)];
      await waitFor(() => expect(rowIds()).toEqual(listed));
      const row = shortRow("reply:ask-done");
      await user.click(await within(row).findByRole("textbox", { name: "Reply" }));
      await user.paste("Thanks, shipping it.");
      const send = within(row).getByRole<HTMLButtonElement>("button", { name: "Reply" });
      await user.click(send);
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      expect(send).toHaveFocus();

      listMyReplies.mockResolvedValue(threadsAnswer([]));
      await act(async () => {
        await queryClient.invalidateQueries();
      });
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      expect(rowIds()).toEqual(listed);
      expect(heldNotDisabled(send, "Replying…")).toBe(true);
      expect(send).toHaveFocus();

      const before = {
        focused: moves.focused.length,
        scrolled: moves.scrolled.length,
        scrollY: window.scrollY,
      };
      await act(async () => {
        landing.resolve(postedComment("CORE-3", "ask-done", "Thanks, shipping it."));
        await landing.promise;
      });
      await waitFor(() => expect(rowIds()).toEqual(listed.slice(1)));
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      await afterFrameAndTasks();
      expect({
        focused: moves.focused.length - before.focused,
        focusLost: focusLost(),
        scrolled: moves.scrolled.length - before.scrolled,
        scrollY: window.scrollY,
      }).toEqual({ focused: 0, focusLost: true, scrolled: 0, scrollY: before.scrollY });
    } finally {
      unmount();
      moves.restore();
      createComment.mockRestore();
      listMyReplies.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("a bulk Snooze that lands while the pointer travels over the list lets the rows it took go once the pointer rests, and only the landing scrolls", async () => {
  const user = userEvent.setup();
  const rows = Array.from({ length: 12 }, (_, index) =>
    inboxIssue(`ask-${index + 1}`, `CORE-${index + 1}`, `Question ${index + 1}?`)
  );
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landed = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landed.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const laidOut = layRowsDown(5 * LAID_ROW_PX);
  const scrolled = spyOn(window, "scrollBy");
  const { unmount } = renderInbox("/?group=waiting-on");
  let moving: number | undefined;
  try {
    await screen.findByText("Question 12?");
    const [marked, last, nextRow, , , , resting] = rowIds().slice(2, 9) as [
      string,
      string,
      string,
      string,
      string,
      string,
      string,
    ];
    await user.click(markOf(marked));
    await user.click(markOf(last));
    await screen.findByText("2 selected");
    const row = document.querySelector<HTMLElement>(`[data-inbox-row="${resting}"]`);
    if (row === null) throw new Error(`${resting} row missing`);
    await user.hover(row);
    const before = row.getBoundingClientRect().top;
    /** The pointer travelling on over the list: the motion hold's own pointermove. */
    const travel = () => fireEvent.pointerMove(row);

    const trigger = screen.getByRole("button", { name: "Snooze selected asks" });
    act(() => trigger.focus());
    await user.keyboard("{Enter}");
    travel();
    moving = window.setInterval(travel, 100);
    await user.keyboard("tom");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
    await act(async () => {
      landed.resolve();
      await landed.promise;
    });
    await waitFor(() =>
      expect(screen.queryByRole("toolbar", { name: "Selected rows" })).not.toBeInTheDocument()
    );
    await waitFor(() => expect(screen.getByTestId("inbox-list")).toHaveFocus());
    expect(rowIds()).toContain(last);
    scrolled.mockClear();

    window.clearInterval(moving);
    await waitFor(() => expect(rowIds()).not.toContain(last));
    const after = shortRow(nextRow);
    await waitFor(() => expect(after).toHaveFocus());
    expect(rowIds()).not.toContain(marked);
    expect<readonly unknown[]>(scrolled.mock.calls).toEqual([[0, -3 * LAID_ROW_PX]]);
    expect(after.getBoundingClientRect().top).toBe(0);
    expect(row.getBoundingClientRect().top).toBe(before + LAID_ROW_PX);
    expect(window.scrollY).toBe(2 * LAID_ROW_PX);
  } finally {
    window.clearInterval(moving);
    unmount();
    scrolled.mockRestore();
    laidOut();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

const LAID_HEADING_PX = 40;

function layItemsDown(scrollY: number): () => void {
  const real = Element.prototype.getBoundingClientRect;
  const scrolled = scrollWindowFrom(scrollY);
  const laid = () => {
    let bottom = 0;
    return [...document.querySelectorAll('[data-testid="inbox-list"] > * > ul > li')].map(
      (item) => {
        const top = bottom;
        bottom += item.matches("[data-inbox-row]") ? LAID_ROW_PX : LAID_HEADING_PX;
        return { bottom, item, top };
      }
    );
  };
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const items = laid();
    if (this.matches('[data-testid="inbox-list"] > *')) {
      return new DOMRect(0, -window.scrollY, 200, items.at(-1)?.bottom ?? 0);
    }
    const at = items.find(({ item }) => item.contains(this));
    if (at === undefined) return real.call(this);
    return new DOMRect(0, at.top - window.scrollY, 200, at.bottom - at.top);
  });
  const point = spyOn(document, "elementFromPoint").mockImplementation((_x, y) => {
    const page = y + window.scrollY;
    return laid().find(({ bottom, top }) => top <= page && page < bottom)?.item ?? null;
  });
  return () => {
    rect.mockRestore();
    point.mockRestore();
    scrolled();
  };
}

const PRIORITY_BANDS: readonly InboxRow[] = [
  ...[1, 2].map((n) => inboxIssue(`ask-p0-${n}`, `CORE-${n}`, `Urgent ${n}?`, { priority: 0 })),
  ...[3, 4].map((n) => inboxIssue(`ask-p1-${n}`, `CORE-${n}`, `Soon ${n}?`, { priority: 1 })),
  ...[5, 6, 7, 8, 9, 10].map((n) =>
    inboxIssue(`ask-p2-${n}`, `CORE-${n}`, `Later ${n}?`, { priority: 2 })
  ),
];

test("a row a live update draws above the list's centre row after a band's unfold is made up for, and the toggle stays where it stood", async () => {
  const restoreViewport = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const user = userEvent.setup();
  const live = inboxIssue("ask-p0-11", "CORE-11", "Urgent 11?", { priority: 0 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([...PRIORITY_BANDS]);
  const getAsk = mockAskReads([...PRIORITY_BANDS, live]);
  const laidOut = layItemsDown(LAID_HEADING_PX + 2 * LAID_ROW_PX);
  const { queryClient, unmount } = renderInbox();
  try {
    await screen.findByText("Later 10?");
    const toggle = screen.getByRole("button", { name: "P1 (2)" });
    await user.click(toggle);
    await waitFor(() => expect(toggle).toHaveAttribute("aria-expanded", "false"));
    await user.click(toggle);
    await waitFor(() => expect(toggle).toHaveAttribute("aria-expanded", "true"));
    const stood = toggle.getBoundingClientRect().top;
    const scrolled = window.scrollY;

    act(() => {
      queryClient.setQueryData<InboxRow[]>(["inbox"], [...PRIORITY_BANDS, live]);
    });
    await waitFor(() => expect(rowIds()).toContain("ask-p0-11"));
    expect(window.scrollY).toBe(scrolled + LAID_ROW_PX);
    expect(toggle.getBoundingClientRect().top).toBe(stood);
  } finally {
    unmount();
    restoreViewport();
    laidOut();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the bar's Snooze holds each marked row's own Snooze, saying it is snoozing, until the rows move into Snoozed", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const marked = [
    ["ask-a", "CORE-1: Which approach?"],
    ["ask-b", "CORE-2: Which format?"],
  ] as const;
  const commits = recordCommits<null>(() =>
    marked.map(([askId, label]) => drawnSnooze(askId, label)).join(", ")
  );
  const { unmount } = renderInbox("/?group=waiting-on", { commits, pane: false });
  try {
    await screen.findByText("Which owner?");
    for (const [askId] of marked) {
      await user.click(within(rowOf(askId)).getByRole("checkbox", { name: /^Select / }));
    }
    await screen.findByText("2 selected");
    const picker = screen.getByLabelText("Snooze selected asks");
    await user.click(picker);
    const tomorrow = within(panelOf(picker)).getByRole("option", { name: "Tomorrow" });
    const fromPick = commits.markAt(tomorrow, "click");
    await user.click(tomorrow);
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));

    for (const [askId, label] of marked) {
      const row = rowOf(askId);
      expect(drawnSnooze(askId, label)).toBe("Snooze held");
      expect(within(row).queryByRole("button", { name: `Un-snooze ${label}` })).toBeNull();
      expect(row.querySelector("[data-inbox-snoozed-until]")).not.toBeNull();
      expect(within(row).getByText("Snoozing…")).toBeTruthy();
      expect(within(row).getByText(`Snoozing ${label}…`)).toHaveAttribute("role", "status");
    }

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-c"]));
    expect(headings()).toEqual(["Waiting on you (1)", "Snoozed (2)"]);
    expect(drawnChanges(fromPick())).toEqual(["Snooze held, Snooze held", "(no row), (no row)"]);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a press on the Snooze of a row the bar's Snooze is saving writes nothing, in its band or in Snoozed", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?", { snoozed_until: soon() }),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const unsnoozeAsk = answerAskUnsnoozes().mockResolvedValue(undefined);
  const getAsk = mockAskReads(rows);
  const marked = [
    ["ask-a", "CORE-1: Which approach?"],
    ["ask-b", "CORE-2: Which format?"],
  ] as const;
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which approach?");
    await user.click(screen.getByRole("button", { name: /^Snoozed \(1\)/ }));
    await screen.findByText("Which format?");
    for (const [askId] of marked) {
      await user.click(within(rowOf(askId)).getByRole("checkbox", { name: /^Select / }));
    }
    await screen.findByText("2 selected");
    const picker = screen.getByLabelText("Snooze selected asks");
    await pickIn(user, () => picker, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));

    for (const [askId, label] of marked) await pressDrawnSnooze(user, askId, label);

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(screen.queryByText("Snoozing 2…")).not.toBeInTheDocument());
    expect(snoozeAsk).toHaveBeenCalledTimes(2);
    expect(unsnoozeAsk).not.toHaveBeenCalled();
    await waitFor(() => expect(headings()).toEqual(["Snoozed (2)"]));
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
    unsnoozeAsk.mockRestore();
  }
});

test("a refused bar Snooze leaves its refused row where it was, with its own Snooze enabled", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    if (id === "ask-b") {
      throw new ApiError(400, {
        code: "SNOOZE_INPUT",
        error: "snoozed_until must be in the future",
      });
    }
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const label = "CORE-2: Which format?";
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which owner?");
    for (const askId of ["ask-a", "ask-b"]) {
      await user.click(within(rowOf(askId)).getByRole("checkbox", { name: /^Select / }));
    }
    await screen.findByText("2 selected");
    const picker = screen.getByLabelText("Snooze selected asks");
    await pickIn(user, () => picker, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
    expect(drawnSnooze("ask-b", label)).toBe("Snooze held");

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await screen.findByText("Could not snooze 1 of 2: snoozed_until must be in the future.");
    await waitFor(() => expect(rowIds()).toEqual(["ask-b", "ask-c"]));
    expect(headings()).toEqual(["Waiting on you (2)", "Snoozed (1)"]);
    const row = rowOf("ask-b");
    expect(within(row).getByRole("checkbox", { name: /^Select / })).toBeChecked();
    await waitFor(() => expect(drawnSnooze("ask-b", label)).toBe("Snooze free"));
    expect(row.querySelector("[data-inbox-snoozed-until]")).toBeNull();
    expect(within(row).getByText("Snooze")).toBeTruthy();
    expect(within(row).queryByText(`Snoozing ${label}…`)).toBeNull();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("Escape from the bulk picker while its snooze is out passes over the rows it is taking away to the bar, and a second Escape clears the selection", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  const mark = (askId: string) => within(rowOf(askId)).getByRole("checkbox", { name: /^Select / });
  try {
    await screen.findByText("Which format?");
    await user.click(mark("ask-a"));
    await user.click(mark("ask-b"));
    await screen.findByText("2 selected");
    await user.keyboard("h");
    const picker = screen.getByLabelText("Snooze selected asks");
    expect(picker).toHaveFocus();
    await pickIn(user, () => picker, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
    expect(screen.getByText("Snoozing 2…")).toBeTruthy();
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);

    await user.keyboard("{Escape}");
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(mark("ask-a")).not.toBeChecked();
    expect(mark("ask-b")).not.toBeChecked();
    expect(screen.getByText("Snoozing 2…")).toBeTruthy();

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual([]));
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("Escape from the bar's Snooze list while its write is out goes to the row h was pressed on, else to the first row the write is not taking away", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
    inboxIssue("ask-d", "CORE-4", "Which date?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  let landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  const mark = (askId: string) => within(rowOf(askId)).getByRole("checkbox", { name: /^Select / });
  const snoozeFromHere = async () => {
    await user.keyboard("h");
    const picker = screen.getByLabelText("Snooze selected asks");
    expect(picker).toHaveFocus();
    await pickIn(user, () => picker, "Tomorrow");
  };
  const land = async () => {
    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
  };
  try {
    await screen.findByText("Which date?");
    await user.click(mark("ask-a"));
    await user.click(mark("ask-b"));
    await screen.findByText("2 selected");
    await user.keyboard("jj");
    expect(rowOf("ask-d")).toHaveFocus();
    await snoozeFromHere();
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
    expect(screen.getByText("Snoozing 2…")).toBeTruthy();
    expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c", "ask-d"]);
    await user.keyboard("{Escape}");
    expect(rowOf("ask-d")).toHaveFocus();
    await land();
    await waitFor(() => expect(rowIds()).toEqual(["ask-c", "ask-d"]));

    landing = Promise.withResolvers<void>();
    await user.click(mark("ask-c"));
    await screen.findByText("1 selected");
    await snoozeFromHere();
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(3));
    expect(screen.getByText("Snoozing 1…")).toBeTruthy();
    expect(rowIds()).toEqual(["ask-c", "ask-d"]);
    await user.keyboard("{Escape}");
    expect(rowOf("ask-d")).toHaveFocus();
    await land();
    await waitFor(() => expect(rowIds()).toEqual(["ask-d"]));
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("Escape onto a row whose own snooze is saving leaves the focus on the body once the write folds the row away, and j from there moves to the first row", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which owner?");
    const trigger = within(rowOf("ask-b")).getByLabelText("Snooze CORE-2: Which format?");
    act(() => trigger.focus());
    await pickIn(user, () => trigger, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    expect(drawnSnooze("ask-b", "CORE-2: Which format?")).toBe("Snooze held");
    expect(trigger).toHaveFocus();
    const mark = within(rowOf("ask-b")).getByRole("checkbox", { name: /^Select / });
    act(() => mark.focus());

    await user.keyboard("{Escape}");
    expect(rowOf("ask-b")).toHaveFocus();
    await afterFrameAndTasks();

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-c"]));
    await afterFrameAndTasks();
    expect(document.body).toHaveFocus();

    await user.keyboard("j");
    expect(rowOf("ask-a")).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a snooze whose write never answers keeps its row where it was, and the stop at the deadline gives its Snooze list back with the stopped write's note", async () => {
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const snoozeAsk = answerAskSnoozes().mockImplementation(() => {
    const silent = Promise.withResolvers<{ snoozed_until: string }>();
    setTimeout(
      () =>
        silent.reject(new RequestTimeoutError("/api/v2/me/marks/ask/ask-b", KEYED_SEND_ATTEMPT_MS)),
      KEYED_SEND_ATTEMPT_MS
    );
    return silent.promise;
  });
  const getAsk = mockAskReads(rows);
  const { queryClient, unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which format?");
    jest.useFakeTimers();
    await pickIn(
      userOnFakeClock(),
      () => within(rowOf("ask-b")).getByLabelText("Snooze CORE-2: Which format?"),
      "Tomorrow"
    );
    await tick(1_000);
    expect(headings()).toEqual(["Waiting on you (2)"]);
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(drawnSnooze("ask-b", "CORE-2: Which format?")).toBe("Snooze held");

    await stopTheLateWrite(queryClient);

    expect(headings()).toEqual(["Waiting on you (2)"]);
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(drawnSnooze("ask-b", "CORE-2: Which format?")).toBe("Snooze free");
    expect(within(rowOf("ask-b")).getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the snooze", "saved", {
        method: "PATCH",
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

test("a refused snooze keeps its row where it was while it is out, and leaves it there enabled, with the reason", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const refusal = Promise.withResolvers<never>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(() => refusal.promise);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which format?");
    await pickIn(
      user,
      () => within(rowOf("ask-b")).getByLabelText("Snooze CORE-2: Which format?"),
      "Tomorrow"
    );
    await waitFor(() =>
      expect(rowOf("ask-b").querySelector("[data-inbox-snoozed-until]")).not.toBeNull()
    );
    expect(headings()).toEqual(["Waiting on you (2)"]);
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(drawnSnooze("ask-b", "CORE-2: Which format?")).toBe("Snooze held");

    await act(async () => {
      refusal.reject(
        new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until must be in the future" })
      );
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(within(rowOf("ask-b")).getByRole("alert")).toHaveTextContent(
        "snoozed_until must be in the future"
      )
    );
    expect(headings()).toEqual(["Waiting on you (2)"]);
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    await waitFor(() => expect(drawnSnooze("ask-b", "CORE-2: Which format?")).toBe("Snooze free"));
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a refused snooze holds nothing, so a read in which another device snoozed the row puts it in Snoozed", async () => {
  const user = userEvent.setup();
  const askA = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const askB = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served: InboxRow[] = [askA, askB];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockRejectedValue(
    new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until must be in the future" })
  );
  const getAsk = mockAskReads([askA, askB]);
  const { queryClient, unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which format?");
    await pickIn(
      user,
      () => within(rowOf("ask-b")).getByLabelText("Snooze CORE-2: Which format?"),
      "Tomorrow"
    );
    await waitFor(() =>
      expect(within(rowOf("ask-b")).getByRole("alert")).toHaveTextContent(
        "snoozed_until must be in the future"
      )
    );
    await user.click(screen.getByRole("searchbox", { name: "Search asks" }));

    served = [askA, { ...askB, snoozed_until: soon() }];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });

    await waitFor(() => expect(headings()).toEqual(["Waiting on you (1)", "Snoozed (1)"]));
    expect(rowIds()).toEqual(["ask-a"]);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a refused snooze holds nothing, so a read that turns the row to an agent draws it under Waiting on agents", async () => {
  const user = userEvent.setup();
  const askA = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const askB = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served: InboxRow[] = [askA, askB];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockRejectedValue(
    new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until must be in the future" })
  );
  const getAsk = mockAskReads([askA, askB]);
  const { queryClient, unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which format?");
    await pickIn(
      user,
      () => within(rowOf("ask-b")).getByLabelText("Snooze CORE-2: Which format?"),
      "Tomorrow"
    );
    await waitFor(() =>
      expect(within(rowOf("ask-b")).getByRole("alert")).toHaveTextContent(
        "snoozed_until must be in the future"
      )
    );
    await user.click(screen.getByRole("searchbox", { name: "Search asks" }));

    served = [askA, { ...askB, waiting_on: "agent" }];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });

    await waitFor(() => expect(rowOf("ask-b")).toHaveAttribute("data-inbox-group", "agent"));
    expect(headings()).toEqual(["Waiting on you (1)", "Waiting on agents (1)"]);
    expect(within(rowOf("ask-b")).getByRole("alert")).toHaveTextContent(
      "snoozed_until must be in the future"
    );
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a snooze or an un-snooze out says so in the control's status, which says nothing once the write lands", async () => {
  const user = userEvent.setup();
  const snoozed = Promise.withResolvers<{ snoozed_until: string }>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(() => snoozed.promise);
  const unsnoozed = Promise.withResolvers<void>();
  const unsnoozeAsk = answerAskUnsnoozes().mockImplementation(() => unsnoozed.promise);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const drawn = (snoozedUntil: string | null) => (
    <QueryClientProvider client={queryClient}>
      <SnoozeWrites>
        <SnoozeControl askId="ask-a" label="CORE-1" snoozedUntil={snoozedUntil} />
      </SnoozeWrites>
    </QueryClientProvider>
  );
  const view = render(drawn(null));
  try {
    expect(screen.getByRole("status").textContent).toBe("");
    const snooze = screen.getByLabelText("Snooze CORE-1");
    await pickIn(user, () => snooze, "Tomorrow");
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe("Snoozing CORE-1…"));
    await act(async () => {
      snoozed.resolve({ snoozed_until: soon() });
      await snoozed.promise;
    });
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe(""));

    view.rerender(drawn(soon()));
    await user.click(screen.getByRole("button", { name: "Un-snooze CORE-1" }));
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe("Un-snoozing CORE-1…"));
    await act(async () => {
      unsnoozed.resolve();
      await unsnoozed.promise;
    });
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe(""));
  } finally {
    view.unmount();
    snoozeAsk.mockRestore();
    unsnoozeAsk.mockRestore();
  }
});

test("a row's Snooze list opens with a text box, a typed word narrows the presets, and a pick snoozes the row", async () => {
  const user = userEvent.setup();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (_id, { snoozed_until }) => ({
    snoozed_until,
  }));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <SnoozeWrites>
        <SnoozeControl askId="ask-a" label="CORE-1" snoozedUntil={null} />
      </SnoozeWrites>
    </QueryClientProvider>
  );
  try {
    const trigger = screen.getByRole("button", { name: "Snooze CORE-1" });
    expect(textBoxes().length).toBe(0);
    await user.click(trigger);
    const panel = panelOf(trigger);
    const box = within(panel).getByRole("combobox", { name: "Search snooze times" });
    expect(textBoxes().length).toBe(1);
    expect(box).toHaveFocus();
    expect(listRows(panel)).toEqual(["Later today", "Tomorrow", "Next week", "Until I clear it"]);
    await user.keyboard("week");
    expect(listRows(panel)).toEqual(["Next week"]);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    const [askId, body] = snoozeAsk.mock.calls[0] ?? [];
    expect(askId).toBe("ask-a");
    expect(Date.parse(body?.snoozed_until ?? "")).toBeGreaterThan(Date.now());
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
    snoozeAsk.mockRestore();
  }
});

test("the bar's Snooze list opens with a text box, a typed word narrows the presets, and a pick snoozes every marked ask", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which owner?");
    for (const askId of ["ask-a", "ask-b"]) {
      await user.click(within(rowOf(askId)).getByRole("checkbox", { name: /^Select / }));
    }
    await screen.findByText("2 selected");
    const trigger = screen.getByRole("button", { name: "Snooze selected asks" });
    const boxes = textBoxes().length;
    await user.click(trigger);
    const panel = panelOf(trigger);
    const box = within(panel).getByRole("combobox", { name: "Search snooze times" });
    expect(textBoxes().length).toBe(boxes + 1);
    expect(box).toHaveFocus();
    expect(listRows(panel)).toEqual(["Later today", "Tomorrow", "Next week", "Until I clear it"]);
    await user.keyboard("tom");
    expect(listRows(panel)).toEqual(["Tomorrow"]);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
    expect(snoozeAsk.mock.calls.map(([id]) => id).sort()).toEqual(["ask-a", "ask-b"]);
    for (const [, body] of snoozeAsk.mock.calls) {
      expect(Date.parse(body.snoozed_until)).toBeGreaterThan(Date.now());
    }
    await waitFor(() => expect(rowIds()).toEqual(["ask-c"]));
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("the bar's Snooze, held while its write is out, keeps the focus and sends nothing", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which owner?");
    for (const askId of ["ask-a", "ask-b"]) {
      await user.click(within(rowOf(askId)).getByRole("checkbox", { name: /^Select / }));
    }
    await screen.findByText("2 selected");
    await user.keyboard("h");
    const trigger = screen.getByRole("button", { name: "Snooze selected asks" });
    expect(trigger).toHaveFocus();
    await pickIn(user, () => trigger, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
    expect(trigger).toHaveFocus();
    expect(heldNotDisabled(trigger as HTMLButtonElement, "the bar's Snooze")).toBe(true);

    for (const keys of ["{Enter}", " ", "{ArrowDown}", "n"]) {
      await user.keyboard(keys);
      expect(trigger).toHaveAttribute("aria-expanded", "false");
      expect(trigger).toHaveFocus();
    }
    await user.click(trigger);
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(trigger).toHaveFocus();
    expect(document.querySelector('[role="listbox"]')).toBeNull();
    expect(snoozeAsk).toHaveBeenCalledTimes(2);

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-c"]));
    expect(snoozeAsk).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("from the split width the Inbox is two columns: short rows in the list, the question in the pane", async () => {
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "# Which approach?\n\nThe detail.");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  const rows = [first, second];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  setSystemTime(new Date(Date.parse(first.created_at) + 90 * 60_000));
  const { unmount } = renderInbox();

  try {
    const list = await screen.findByTestId("inbox-list");
    const pane = await screen.findByTestId("inbox-pane");
    expect(screen.getByRole("separator", { name: "Resize the list" })).toBeVisible();
    expect(list.compareDocumentPosition(pane) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(within(list).queryByTestId("ask-ask-a")).not.toBeInTheDocument();
    expect(within(pane).getByTestId("ask-ask-a")).toBeTruthy();
    const row = shortRow("ask-a");
    expect(within(row).getByText("Which approach? The detail.")).toBeTruthy();
    expect(within(row).getByRole("img", { name: "Question" })).toBeTruthy();
    expect(within(row).getByText("CORE-1")).toBeTruthy();
    expect(row.querySelector("time")?.getAttribute("datetime")).toBe(first.created_at);
    expect(row.querySelector("time")?.textContent).toBe("1h");
    expect(row.querySelectorAll("time")).toHaveLength(1);
    expect(row.querySelector("time")?.parentElement).toBe(
      row.querySelector<HTMLElement>("[data-inbox-row-head]")
    );
    expect(row.querySelector("time")).toHaveAttribute("data-list-part", "age");
    expect(row.querySelector("time")).toHaveAttribute("data-list-form", "compact");
    expect(selectedIds()).toEqual(["ask-a"]);
    expect(address()).toBe("/?item=ask-a");
    expect(shortRow("ask-b").getAttribute("data-inbox-selected")).toBeNull();
  } finally {
    unmount();
    setSystemTime();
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
  const { unmount } = renderInbox("/?group=priority&item=own-p0", { asksReadBefore: rows });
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
        needs: [],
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

function bindingApplies(scope: string, id: string): boolean {
  return appKeymap
    .describe()
    .some((entry) => entry.scope === scope && entry.id === id && entry.enabled);
}

function inboxAt(width: "the reading column" | "a row's own card"): {
  readonly cardScope: string;
  readonly listScope: string;
  readonly narrow: () => void;
  readonly unmount: () => void;
} {
  const column = width === "the reading column";
  const narrow = column ? widenToReadingPane() : () => {};
  const { unmount } = renderInbox("/", { pane: column });
  return {
    cardScope: column ? "ask" : DIALOG_SCOPE,
    listScope: column ? "inbox" : DIALOG_SCOPE,
    narrow,
    unmount,
  };
}

for (const width of ["the reading column", "a row's own card"] as const) {
  test(`with ${width}, no two bindings of a key act at once, from the row or inside the card`, async () => {
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?", {
        options: [{ label: "Ship" }, { label: "Hold" }],
      }),
    ];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { cardScope, narrow, unmount } = inboxAt(width);
    try {
      const card = await screen.findByTestId("ask-ask-a");
      const option = await within(card).findByRole("radio", { name: "Ship" });
      act(() => shortRow("ask-a").focus());
      expect(appKeymap.conflicts()).toEqual([]);
      expect(bindingApplies(cardScope, "rewrite")).toBe(true);
      expect(bindingApplies(cardScope, "option")).toBe(true);

      act(() => option.focus());
      expect(appKeymap.conflicts()).toEqual([]);
      expect(bindingApplies(cardScope, "rewrite")).toBe(true);
      expect(bindingApplies(cardScope, "option")).toBe(true);
    } finally {
      unmount();
      narrow();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  });
}

for (const width of ["the reading column", "a row's own card"] as const) {
  test(`with ${width} and rows marked, Escape from inside a card goes back to the row before it clears the selection`, async () => {
    const user = userEvent.setup();
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?", {
        options: [{ label: "Ship" }, { label: "Hold" }],
      }),
    ];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { listScope, narrow, unmount } = inboxAt(width);
    try {
      const card = await screen.findByTestId("ask-ask-a");
      const option = await within(card).findByRole("radio", { name: "Ship" });
      act(() => shortRow("ask-a").focus());
      await user.keyboard("x");
      await screen.findByText("1 selected");

      act(() => option.focus());
      expect(appKeymap.conflicts()).toEqual([]);
      expect(bindingApplies(listScope, "back")).toBe(true);
      expect(bindingApplies(listScope, "clear-selection")).toBe(false);

      await user.keyboard("{Escape}");
      expect(shortRow("ask-a")).toHaveFocus();
      expect(screen.getByText("1 selected")).toBeTruthy();
      expect(appKeymap.conflicts()).toEqual([]);

      await user.keyboard("{Escape}");
      expect(document.body).toHaveFocus();
      expect(screen.getByText("1 selected")).toBeTruthy();
      expect(appKeymap.conflicts()).toEqual([]);
      expect(bindingApplies(listScope, "clear-selection")).toBe(true);

      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByText("1 selected")).not.toBeInTheDocument());
    } finally {
      unmount();
      narrow();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  });
}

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
  const getComment = mockCommentThreadReads([]);
  const threads = holdThreadsRead();
  const { unmount } = renderInbox("/?item=reply:c1", { asksReadBefore: rows });

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    expect(selectedIds()).toEqual([]);
    expect(address()).toBe("/?item=reply:c1");

    const thread = replyRow("c1");
    await threads.land([thread]);
    await waitFor(() => expect(selectedIds()).toEqual(["reply:c1"]));
    expect(address()).toBe("/?item=reply:c1");
    const row = shortRow("reply:c1");
    expect(row.querySelectorAll("time")).toHaveLength(1);
    expect(row.querySelector("time")).toHaveAttribute("datetime", thread.reply.created_at);
    expect(row.querySelector("time")?.parentElement).toBe(
      row.querySelector<HTMLElement>("[data-inbox-row-head]")
    );
    expect(row.querySelector("time")).toHaveAttribute("data-list-part", "age");
    expect(row.querySelector("time")).toHaveAttribute("data-list-form", "relative");
  } finally {
    unmount();
    narrow();
    threads.restore();
    getComment.mockRestore();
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
  const getComment = mockCommentThreadReads([]);
  const threads = holdThreadsRead();
  const { unmount } = renderInbox("/?item=reply:c1", { asksReadBefore: rows });

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    // this hold arms on.
    fireEvent.pointerMove(shortRow("ask-a"));
    await threads.land([replyRow("c1")]);
    expect(rowIds()).toEqual(["ask-a"]);
    expect(selectedIds()).toEqual([]);
    expect(address()).toBe("/?item=reply:c1");

    await waitFor(() => expect(selectedIds()).toEqual(["reply:c1"]));
    expect(address()).toBe("/?item=reply:c1");
  } finally {
    unmount();
    narrow();
    threads.restore();
    getComment.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a thread read held during a row press cannot open the default pane before that row's click", async () => {
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const threads = holdThreadsRead();
  const { unmount } = renderInbox("/?assignee=everyone", { asksReadBefore: rows });

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    const age = shortRow("ask-b").querySelector("time");
    if (age === null) throw new Error("ask-b has no age to press");
    // before the down. A complete user-event click cannot insert the read at that boundary.
    fireEvent.pointerMove(age);
    await threads.land([]);
    expect(selectedIds()).toEqual([]);
    fireEvent.pointerDown(age);
    expect(selectedIds()).toEqual([]);
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    // Release the raw press that let the read land between its stages; user-event would add another press.
    fireEvent.pointerUp(age);
    // Send only this press's click in the release's task, before the hold's release timer can run.
    fireEvent.click(age);
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b&assignee=everyone");
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
  } finally {
    unmount();
    narrow();
    threads.restore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a thread read that answers no rows at all (`rows: null`) still lets the column take its first row", async () => {
  const narrow = widenToReadingPane();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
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

async function landAsksWhileThreadsAreOut(
  asks: ReturnType<typeof Promise.withResolvers<InboxRow[]>>,
  rows: InboxRow[],
  queryClient: QueryClient
): Promise<void> {
  await waitFor(() => {
    expect(api.listMyReplies).toHaveBeenCalledWith(expect.objectContaining({ state: "inbox" }));
    expect(queryClient.getQueryState(credentialPendingQuery().queryKey)?.status).toBe("success");
  });
  await act(async () => {
    asks.resolve(rows);
    await asks.promise;
  });
  await screen.findByRole("region", { name: "Inbox list" });
}

test("a view of thread rows says nothing needs the reader only once its thread read has answered", async () => {
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const asks = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockReturnValue(asks.promise);
  const getAsk = mockAskReads(rows);
  const threads = holdThreadsRead();
  const { queryClient, unmount } = renderInbox("/?type=reply", { asksReadBefore: rows });

  try {
    await landAsksWhileThreadsAreOut(asks, rows, queryClient);
    expect(screen.queryByRole("region", { name: "Inbox empty state" })).not.toBeInTheDocument();
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
    expect(screen.getByRole("status", { name: "Loading your inbox" })).toBeTruthy();

    await threads.land([replyRow("c1")]);
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1"]));
    expect(screen.queryByRole("region", { name: "Inbox empty state" })).not.toBeInTheDocument();
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
  } finally {
    unmount();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a view of thread rows whose thread read answers none says nothing matches its filters", async () => {
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const asks = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockReturnValue(asks.promise);
  const getAsk = mockAskReads(rows);
  const threads = holdThreadsRead();
  const { queryClient, unmount } = renderInbox("/?type=reply", { asksReadBefore: rows });

  try {
    await landAsksWhileThreadsAreOut(asks, rows, queryClient);
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();

    await threads.land([]);
    const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
    expect(within(emptyState).getByText("Nothing matches these filters")).toBeTruthy();
    expect(screen.queryByRole("status", { name: "Loading your inbox" })).not.toBeInTheDocument();
    expect(rowIds()).toEqual([]);
  } finally {
    unmount();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a view of Questions waits for the thread read, since an answered question's thread is a Question row", async () => {
  const rows = [approvalRow("ask-a", "CORE-1")];
  const asks = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockReturnValue(asks.promise);
  const getAsk = mockAskReads(rows);
  const threads = holdThreadsRead();
  const { queryClient, unmount } = renderInbox("/?type=question", { asksReadBefore: rows });

  try {
    await landAsksWhileThreadsAreOut(asks, rows, queryClient);
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
    expect(screen.getByRole("status", { name: "Loading your inbox" })).toBeTruthy();

    await threads.land([
      replyRow("q1", { ask_type: "question", kind: "ask" }),
      replyRow("c1", { kind: "comment" }),
    ]);
    await waitFor(() => expect(rowIds()).toEqual(["reply:q1"]));
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
  } finally {
    unmount();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a view whose assignee filter names somebody else says nothing matches it once its one read answers", async () => {
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const asks = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockReturnValue(asks.promise);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?assignee=bob");

  try {
    await act(async () => {
      asks.resolve(rows);
      await asks.promise;
    });
    await screen.findByRole("region", { name: "Inbox list" });
    const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
    expect(within(emptyState).getByText("Nothing matches these filters")).toBeTruthy();
    expect(screen.queryByRole("status", { name: "Loading your inbox" })).not.toBeInTheDocument();
    expect(rowIds()).toEqual([]);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a view whose Urgency filter leaves out every row says nothing matches its filters without waiting for the thread read", async () => {
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?", { urgency: "med" })];
  const asks = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockReturnValue(asks.promise);
  const getAsk = mockAskReads(rows);
  const threads = holdThreadsRead();
  const { queryClient, unmount } = renderInbox("/?urgency=high", { asksReadBefore: rows });

  try {
    await landAsksWhileThreadsAreOut(asks, rows, queryClient);
    const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
    expect(within(emptyState).getByText("Nothing matches these filters")).toBeTruthy();
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
    expect(screen.queryByRole("status", { name: "Loading your inbox" })).not.toBeInTheDocument();
    expect(rowIds()).toEqual([]);
  } finally {
    unmount();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a remembered field filter that leaves out every row says so at the plain address, and its Clear filters from the keyboard brings the rows back with the focus on the list", async () => {
  const user = userEvent.setup();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?", { urgency: "med" })];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  localStorage.setItem("dispatch.inbox.view:alice", "?urgency=high");
  const { unmount } = renderInbox("/");
  try {
    const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
    expect(within(emptyState).getByText("Nothing matches these filters")).toBeTruthy();
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
    expect(filterAddress()).toBe("/?urgency=high");
    const clear = within(emptyState).getByRole("button", { name: "Clear filters" });
    act(() => clear.focus());
    await user.keyboard("{Enter}");

    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    expect(filterAddress()).toBe("/");
    expect(screen.queryByRole("region", { name: "Inbox empty state" })).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Inbox list" }));
  } finally {
    unmount();
    localStorage.removeItem("dispatch.inbox.view:alice");
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a matching row that arrives while the focus rests on the empty state's Clear filters moves the focus nowhere", async () => {
  const quiet = inboxIssue("ask-a", "CORE-1", "Which approach?", { urgency: "med" });
  const urgent = inboxIssue("ask-b", "CORE-2", "Ship the fix tonight?", { urgency: "high" });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([quiet]);
  const getAsk = mockAskReads([quiet, urgent]);
  const { queryClient, unmount } = renderInbox("/?urgency=high");
  try {
    const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
    const clear = within(emptyState).getByRole("button", { name: "Clear filters" });
    act(() => clear.focus());
    getInbox.mockResolvedValue([quiet, urgent]);
    await act(async () => queryClient.invalidateQueries({ queryKey: ["inbox"] }));

    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    expect(filterAddress()).toBe("/?urgency=high");
    expect(document.activeElement).not.toBe(screen.getByRole("region", { name: "Inbox list" }));
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test.each([
  ["Priority", "/?type=reply&priority=P0", { priority: 0, resolved_priority: 0 }],
  ["Project", "/?type=reply&project=CORE", { project: "CORE" }],
] as const)(
  "Threads with a %s filter waits for the thread read because matching comment rows can still arrive",
  async (_field, path, fields) => {
    const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 0 })];
    const asks = Promise.withResolvers<InboxRow[]>();
    const getInbox = spyOn(api, "getInbox").mockReturnValue(asks.promise);
    const getAsk = mockAskReads(rows);
    const threads = holdThreadsRead();
    const { queryClient, unmount } = renderInbox(path, { asksReadBefore: rows });

    try {
      await landAsksWhileThreadsAreOut(asks, rows, queryClient);
      expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
      expect(screen.getByRole("status", { name: "Loading your inbox" })).toBeTruthy();
      await threads.land([replyRow("matching", fields)]);
      await waitFor(() => expect(rowIds()).toEqual(["reply:matching"]));
    } finally {
      unmount();
      threads.restore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("a view of Threads with no priority waits for its thread read before showing an empty state", async () => {
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const asks = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockReturnValue(asks.promise);
  const getAsk = mockAskReads(rows);
  const threads = holdThreadsRead();
  const { queryClient, unmount } = renderInbox("/?type=agent&priority=none", {
    asksReadBefore: rows,
  });

  try {
    await landAsksWhileThreadsAreOut(asks, rows, queryClient);
    expect(screen.queryByRole("region", { name: "Inbox empty state" })).not.toBeInTheDocument();
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
    expect(screen.getByRole("status", { name: "Loading your inbox" })).toBeTruthy();

    await threads.land([]);
    const emptyState = await screen.findByRole("region", { name: "Inbox empty state" });
    expect(within(emptyState).getByText("Nothing matches these filters")).toBeTruthy();
    expect(screen.queryByRole("status", { name: "Loading your inbox" })).not.toBeInTheDocument();
  } finally {
    unmount();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a view whose Urgency filter leaves out none selects its first row beside the list without waiting for the thread read", async () => {
  const narrow = widenToReadingPane();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?", { urgency: "med" })];
  const asks = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockReturnValue(asks.promise);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const threads = holdThreadsRead();
  const { queryClient, unmount } = renderInbox("/?type=question&urgency=med", {
    asksReadBefore: rows,
  });

  try {
    await landAsksWhileThreadsAreOut(asks, rows, queryClient);
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-a")).toBeTruthy();
  } finally {
    unmount();
    narrow();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a view of Threads and questions with a specific urgency selects the linked ask without waiting for threads", async () => {
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?", { urgency: "high" }),
    inboxIssue("ask-b", "CORE-2", "Which rollout?", { urgency: "high" }),
  ];
  const asks = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockReturnValue(asks.promise);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const threads = holdThreadsRead();
  const { queryClient, unmount } = renderInbox("/?type=agent,question&urgency=high&item=ask-b", {
    asksReadBefore: rows,
  });

  try {
    await landAsksWhileThreadsAreOut(asks, rows, queryClient);
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
  } finally {
    unmount();
    narrow();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a dismiss of the last row beside the column leaves the address naming no row", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  let threads = [replyRow("thread-1")];
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () => ({
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: threads,
    total: threads.length,
  }));
  const getComment = mockCommentThreadReads([]);
  const getIssue = mockIssueReads();
  const dismissed = answerInboxDismisses().mockImplementation(async () => {
    threads = [];
    return { dismissed: 1 };
  });
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["reply:thread-1"]));
    expect(address()).toBe("/?item=reply%3Athread-1");

    await user.keyboard("e");

    await screen.findByRole("region", { name: "Inbox empty state" });
    expect(dismissed).toHaveBeenCalledTimes(1);
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    await waitFor(() => expect(address()).toBe("/"));
  } finally {
    unmount();
    narrow();
    dismissed.mockRestore();
    getComment.mockRestore();
    listMyReplies.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a search that leaves no row keeps the selection and ?item=, so clearing it is back on the item being read", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?item=ask-b");

  try {
    await screen.findByTestId("inbox-pane");
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(selectedIds()).toEqual(["ask-b"]);

    await user.keyboard("f");
    const box = screen.getByRole("searchbox", { name: "Search asks" });
    expect(box).toHaveFocus();
    await user.keyboard("zephyr");
    const empty = await screen.findByRole("region", { name: "Inbox empty state" });
    expect(empty).toHaveTextContent("Nothing matches this text");
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(address()).toBe("/?item=ask-b&q=zephyr");

    await user.clear(box);
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(address()).toBe("/?item=ask-b");
    expect(within(await screen.findByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("?item= naming a row in the folded Snoozed band opens the band and selects it", async () => {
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
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-later"]));
    expect(selectedIds()).toEqual(["ask-later"]);
    expect(screen.getByRole("button", { name: /^Snoozed \(1\)/ })).toHaveAttribute(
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
    expect(document.body).toHaveFocus();

    await user.keyboard("k");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(address()).toBe("/?item=ask-a");
    const ticked = () =>
      rowIds().filter((row) => markOf(row).getAttribute("aria-checked") === "true");
    const marked: string[] = [];
    for (const [id, key] of [
      ["ask-a", "k"],
      ["ask-b", "j"],
    ] as const) {
      await user.click(shortRow(id));
      await user.keyboard("x");
      marked.push(id);
      expect(ticked()).toEqual(marked);
      const scroller = screen.getByTestId("inbox-pane-scroller");
      act(() => scroller.focus());
      for (const press of [key, `{Shift>}${key}{/Shift}`]) {
        await user.keyboard(press);
        expect(selectedIds()).toEqual([id]);
        expect(address()).toBe(`/?item=${id}`);
        expect(scroller).toHaveFocus();
        expect(ticked()).toEqual(marked);
      }
    }
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("bulk Snooze select hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const ask = issueAsk();
  const landing = Promise.withResolvers<void>();
  let served = [ask];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([ask]);
  const snooze = answerAskSnoozes().mockImplementation(async (_id, { snoozed_until }) => {
    await landing.promise;
    served = [{ ...ask, snoozed_until }];
    return { snoozed_until };
  });
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInboxFocusRegion();
  try {
    await screen.findByTestId(`ask-${ask.id}`);
    act(() => rowOf(ask.id).focus());
    await user.keyboard("xh");
    const picker = screen.getByLabelText("Snooze selected asks");
    expect(picker).toHaveFocus();
    await user.keyboard("{Enter}");
    await user.keyboard("tom");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(snooze).toHaveBeenCalledTimes(1));
    expect(picker).toHaveAttribute("aria-disabled", "true");
    await afterFrameAndTasks();
    await act(async () => landing.resolve());
    await afterFrameAndTasks();
    expect(picker).not.toBeInTheDocument();
    expect(screen.getByTestId("inbox-list").contains(document.activeElement)).toBe(true);
  } finally {
    await act(async () => landing.resolve());
    unmount();
    stopFixup();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snooze.mockRestore();
  }
});

function stubScheduler(): {
  posted: Array<{ run: () => void; priority?: string; signal: AbortSignal }>;
  restore: () => void;
} {
  const saved = Object.getOwnPropertyDescriptor(window, "scheduler");
  const posted: Array<{ run: () => void; priority?: string; signal: AbortSignal }> = [];
  Object.defineProperty(window, "scheduler", {
    configurable: true,
    value: {
      postTask: (
        run: () => void,
        { priority, signal }: { priority?: string; signal: AbortSignal }
      ) => {
        posted.push({ priority, run, signal });
        return Promise.resolve();
      },
    },
  });
  return {
    posted,
    restore: () => {
      if (saved === undefined) Reflect.deleteProperty(window, "scheduler");
      else Object.defineProperty(window, "scheduler", saved);
    },
  };
}

test("a burst selects its landing before the pane and address change", async () => {
  const narrow = widenToReadingPane();
  const rows = ["a", "b", "c", "d"].map((id, index) =>
    inboxIssue(`ask-${id}`, `ACME-${index + 1}`, `Question ${id}?`)
  );
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue(rows),
    mockAskReads(rows),
    mockIssueReads(),
  ];
  const { unmount } = renderInbox("/?item=ask-a");
  const { posted, restore: restoreScheduler } = stubScheduler();
  try {
    const pane = within(await screen.findByTestId("inbox-pane"));
    await pane.findByTestId("ask-ask-a");
    // which gives React a commit after each key rather than one burst.
    act(() => {
      flushSync(() => {
        for (const key of ["j", "j", "j", "k"]) fireEvent.keyDown(document.body, { key });
      });
      expect(selectedIds()).toEqual(["ask-c"]);
      expect(pane.getByTestId("ask-ask-a")).toBeTruthy();
      expect(address()).toBe("/?item=ask-a");
    });
    const landing = posted[0];
    expect(posted).toHaveLength(1);
    expect(landing?.priority).toBe("user-blocking");
    // The next key changes the highlight and makes the superseded pane task ineligible.
    expect(landing?.signal.aborted).toBe(false);
    act(() => {
      flushSync(() => fireEvent.keyDown(document.body, { key: "k" }));
      expect(selectedIds()).toEqual(["ask-b"]);
      expect(landing?.signal.aborted).toBe(true);
      landing?.run();
      expect(address()).toBe("/?item=ask-a");
      expect(pane.getByTestId("ask-ask-a")).toBeTruthy();
    });
    expect(posted).toHaveLength(2);
    act(() => posted[1]?.run());
    await waitFor(() =>
      expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy()
    );
    expect(address()).toBe("/?item=ask-b");
    expect(document.body).toHaveFocus();
  } finally {
    unmount();
    restoreScheduler();
    narrow();
    for (const mock of mocks) mock.mockRestore();
  }
});

test.each([
  { from: "ask-a", key: "j", next: "ask-b" },
  { from: "ask-b", key: "k", next: "ask-a" },
])(
  "0 selects Other after $key while the next split pane is still pending",
  async ({ from, key, next }) => {
    const restoreWidth = setInboxViewport({ width: 1024 });
    const options = Array.from({ length: 9 }, (_, index) => ({ label: `Window ${index + 1}` }));
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which mirror first?", { options }),
      inboxIssue("ask-b", "CORE-2", "Which mirror next?", { options }),
    ];
    const mocks = [
      spyOn(api, "getInbox").mockResolvedValue(rows),
      mockAskReads(rows),
      mockIssueReads(),
    ];
    const { posted, restore: restoreScheduler } = stubScheduler();
    const { unmount } = renderInbox(`/?group=none&item=${from}`);
    try {
      const pane = within(await screen.findByTestId("inbox-pane"));
      await pane.findByTestId(`ask-${from}`);
      act(() => fireEvent.keyDown(document.body, { key }));
      expect(selectedIds()).toEqual([next]);
      expect(pane.getByTestId(`ask-${from}`)).toBeTruthy();
      expect(posted.at(-1)?.signal.aborted).toBe(false);

      act(() => fireEvent.keyDown(document.body, { key: "0" }));
      const card = await pane.findByTestId(`ask-${next}`, {}, { timeout: 2000 });
      expect(within(card).getByRole("radio", { name: "Other" })).toBeChecked();
      expect(card.querySelector("[data-ask-answer]")).toHaveFocus();
    } finally {
      unmount();
      restoreScheduler();
      restoreWidth();
      for (const mock of mocks) mock.mockRestore();
    }
  }
);

test("pointer Dismiss writes the displayed thread while the next pane has not committed", async () => {
  const narrow = widenToReadingPane();
  const restore = listThreads(2);
  const dismiss = answerInboxDismisses();
  const { unmount } = renderInbox("/?group=none&item=reply%3Ac1");
  try {
    const pane = within(await screen.findByTestId("inbox-pane"));
    await pane.findByText("Could not load this thread.");
    // keyboard cannot do.
    act(() => {
      flushSync(() => fireEvent.keyDown(document.body, { key: "j" }));
      expect(selectedIds()).toEqual(["reply:c2"]);
      const button = within(screen.getByTestId("inbox-pane")).getByRole("button", {
        name: /^Dismiss:/,
      });
      expect(button).toHaveAttribute("data-inbox-dismiss", "reply:c1");
      button.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      button.dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 }));
    });
    await waitFor(() => expect(dismiss).toHaveBeenCalledTimes(1));
    expect(dismiss.mock.calls[0]?.[0].threads).toEqual(["reply:c1"]);
  } finally {
    unmount();
    dismiss.mockRestore();
    restore();
    narrow();
  }
});

test("Dismiss pressed from the keyboard on the drawn pane before a j move's pane draws hands the focus to the next thread's row", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const restore = listThreads(2);
  const dismiss = answerInboxDismisses();
  const { posted, restore: restoreScheduler } = stubScheduler();
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInbox("/?group=none&item=reply%3Ac1");
  try {
    const pane = within(await screen.findByTestId("inbox-pane"));
    await pane.findByText("Could not load this thread.");
    await user.keyboard("j");
    expect(selectedIds()).toEqual(["reply:c2"]);
    const drawn = within(screen.getByTestId("inbox-pane")).getByRole("button", {
      name: /^Dismiss:/,
    });
    expect(drawn).toHaveAttribute("data-inbox-dismiss", "reply:c1");
    act(() => drawn.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(dismiss).toHaveBeenCalledTimes(1));
    expect(dismiss.mock.calls[0]?.[0].threads).toEqual(["reply:c1"]);
    act(() => {
      for (const task of posted) if (!task.signal.aborted) task.run();
    });
    await waitFor(() =>
      expect(
        screen.getByTestId("inbox-pane").querySelector('[data-inbox-dismiss="reply:c2"]')
      ).not.toBeNull()
    );
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(shortRow("reply:c2"));
  } finally {
    disarm();
    unmount();
    restoreScheduler();
    stopFixup();
    dismiss.mockRestore();
    restore();
    narrow();
  }
});

test("a new Inbox thread does not reuse the previous thread's pointer target", async () => {
  const narrow = widenToReadingPane();
  const restore = listThreads(2);
  const user = userEvent.setup();
  const { unmount } = renderInbox("/?group=none&item=reply%3Ac1");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const old = pane.querySelector('[data-inbox-dismiss="reply:c1"]');
    expect(old).not.toBeNull();
    await user.keyboard("j");
    await waitFor(() =>
      expect(pane.querySelector('[data-inbox-dismiss="reply:c2"]')).not.toBeNull()
    );
    expect(old).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
    narrow();
  }
});

test.each(["Space", "Enter"] as const)(
  "%s activates the visible row control after a keyboard step",
  async (key) => {
    const user = userEvent.setup();
    const narrow = widenToReadingPane();
    const rows = [
      inboxIssue("ask-a", "ACME-1", "First question?"),
      inboxIssue("ask-b", "ACME-2", "Second question?"),
    ];
    const mocks = [
      spyOn(api, "getInbox").mockResolvedValue(rows),
      mockAskReads(rows),
      mockIssueReads(),
    ];
    const { unmount } = renderInbox("/?item=ask-a");
    try {
      await screen.findByTestId("ask-ask-a");
      const first = shortRow("ask-a");
      const checkbox = within(first).getByRole("checkbox");
      const button = document.createElement("button");
      button.type = "button";
      button.textContent = "Action on first row";
      let activations = 0;
      button.addEventListener("click", () => activations++);
      first.append(button);
      await user.keyboard("j");
      expect(selectedIds()).toEqual(["ask-b"]);
      const control = key === "Space" ? checkbox : button;
      act(() => control.focus());
      await user.keyboard(key === "Space" ? "[Space]" : "{Enter}");
      expect(control).toHaveFocus();
      if (key === "Space") expect(checkbox).toBeChecked();
      else expect(activations).toBe(1);
      expect(within(shortRow("ask-b")).getByRole("checkbox")).not.toBeChecked();
    } finally {
      unmount();
      narrow();
      for (const mock of mocks) mock.mockRestore();
    }
  }
);

test.each([false, true])(
  "Back then Forward keeps its address (interrupted step: %j)",
  async (step) => {
    const narrow = widenToReadingPane();
    const rows = [
      inboxIssue("ask-a", "ACME-1", "First question?"),
      inboxIssue("ask-b", "ACME-2", "Second question?"),
    ];
    const mocks = [
      spyOn(api, "getInbox").mockResolvedValue(rows),
      mockAskReads(rows),
      mockIssueReads(),
    ];
    let go = (_delta: number) => {};
    function BrowserHistory() {
      const navigate = useNavigate();
      go = (delta) => navigate(delta);
      return null;
    }
    const previous = "/?item=ask-a&assignee=everyone";
    const current = "/?item=ask-a";
    const { unmount } = renderInbox([previous, current], { beside: <BrowserHistory /> });
    try {
      const pane = within(await screen.findByTestId("inbox-pane"));
      await pane.findByTestId("ask-ask-a");
      // pending step; user-event awaits after the key and the task would run first.
      act(() => {
        if (step) {
          flushSync(() => fireEvent.keyDown(document.body, { key: "j" }));
          expect(selectedIds()).toEqual(["ask-b"]);
          expect(pane.getByTestId("ask-ask-a")).toBeTruthy();
          expect(address()).toBe(current);
        }
        go(-1);
      });
      expect(address()).toBe(previous);
      expect(selectedIds()).toEqual(["ask-a"]);
      expect(pane.getByTestId("ask-ask-a")).toBeTruthy();
      await act(async () => go(1));
      expect(address()).toBe(current);
      expect(selectedIds()).toEqual(["ask-a"]);
    } finally {
      unmount();
      narrow();
      for (const mock of mocks) mock.mockRestore();
    }
  }
);

test.each([
  ["1", true],
  ["1", false],
  ["2", false],
  ["3", false],
  ["4", false],
  ["5", false],
  ["6", false],
  ["7", false],
  ["8", false],
  ["9", false],
  ["n", true],
  ["n", false],
] as const)("pane key %s reaches the selected ask (pane settled: %j)", async (key, settled) => {
  const width = widenToReadingPane();
  const rows = ["a", "b"].map((row, index) =>
    inboxIssue(`ask-${row}`, `ACME-${index + 1}`, `Question ${row}?`, {
      options: Array.from({ length: 9 }, (_, option) => ({ label: `${row} choice ${option + 1}` })),
    })
  );
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue(rows),
    mockAskReads(rows),
    mockIssueReads(),
  ];
  const { unmount } = renderInbox("/?item=ask-a");
  // runs; user-event's awaited keyboard would let the pane switch first.
  const press = () => fireEvent.keyDown(document.body, { key });
  try {
    await screen.findByRole("radio", { name: "a choice 1" });
    // As above: the step commits in one flushSync while its pane task is held.
    act(() => {
      flushSync(() => fireEvent.keyDown(document.body, { key: "j" }));
      expect(selectedIds()).toEqual(["ask-b"]);
      expect(address()).toBe("/?item=ask-a");
      if (!settled) press();
    });
    const second = within(await screen.findByTestId("ask-ask-b"));
    if (settled) act(press);
    if (key === "n") {
      expect(screen.getByRole("dialog", { name: "Decline to answer" })).toBeTruthy();
      expect(screen.queryByRole("dialog", { hidden: true, name: "New message" })).toBeNull();
    } else {
      expect(second.getByRole("radio", { name: `b choice ${key}` })).toBeChecked();
    }
  } finally {
    unmount();
    width();
    for (const mock of mocks) mock.mockRestore();
  }
});

test.each(["Enter", "o", "e", "x"] as const)(
  "a separate %s key acts on the row selected by j",
  async (key) => {
    const user = userEvent.setup();
    const narrow = widenToReadingPane();
    const asks = [
      inboxIssue("ask-a", "ACME-1", "First question?"),
      inboxIssue("ask-b", "ACME-2", "Second question?"),
    ];
    const restore = key === "e" ? listThreads(2) : listThreads(0, asks);
    const dismiss = key === "e" ? answerInboxDismisses() : undefined;
    const { unmount } = key === "o" ? renderRoutedInbox() : renderInbox();
    try {
      await screen.findByTestId("inbox-pane");
      const [first, second] = rowIds();
      if (first === undefined || second === undefined) throw new Error("expected two rows");
      act(() => shortRow(first).focus());
      await user.keyboard("j");
      expect(selectedIds()).toEqual([second]);
      await user.keyboard(key === "Enter" ? "{Enter}" : key);
      if (key === "o") {
        await waitFor(() => expect(address()).toBe("/issues/ACME-2/asks/ask-b"));
      } else if (key === "Enter") {
        const card = await screen.findByTestId("ask-ask-b");
        expect(within(card).getByLabelText("Your answer")).toHaveFocus();
      } else if (key === "x") {
        expect(within(shortRow(second)).getByRole("checkbox")).toBeChecked();
        expect(within(shortRow(first)).getByRole("checkbox")).not.toBeChecked();
      } else {
        await waitFor(() => expect(dismiss?.mock.calls[0]?.[0].threads).toEqual([second]));
      }
    } finally {
      unmount();
      dismiss?.mockRestore();
      restore();
      narrow();
    }
  }
);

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
    await user.click(within(shortRow("ask-b")).getByText("Which format?"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b");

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
    expect(within(shortRow("ask-b")).getByRole("checkbox")).toBeChecked();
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

test("Escapes inside the View menu close its open field, then the menu, and clear nothing; the next Escape clears the selection", async () => {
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
    const mark = within(shortRow("ask-b")).getByRole("checkbox");
    await user.click(mark);
    await screen.findByText("1 selected");

    const trigger = screen.getByRole("button", { name: "View" });
    await user.click(trigger);
    const menu = screen.getByRole("dialog", { name: "View" });
    const sortRow = within(menu).getByRole("button", { name: "Sort by" });
    await user.click(sortRow);
    expect(within(menu).getByRole("listbox", { name: "Sort options" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(within(menu).queryByRole("listbox")).not.toBeInTheDocument();
    expect(sortRow).toHaveFocus();
    expect(screen.getByText("1 selected")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).not.toBeInTheDocument();
    await waitFor(() => expect(trigger).toHaveFocus());
    expect(screen.getByText("1 selected")).toBeInTheDocument();
    expect(mark).toBeChecked();

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByText("1 selected")).not.toBeInTheDocument());
    expect(mark).not.toBeChecked();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

function countReadsOf(getMyInbox: Mock<typeof api.getMyInbox>): number {
  return getMyInbox.mock.calls.filter(([query]) => query?.shape === "counts").length;
}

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
  const getMyInbox = spyOn(api, "getMyInbox").mockImplementation((query) =>
    answerMyInbox(query, 1)
  );
  const answerAsk = answerAskAnswers().mockImplementation(async () => {
    served = [second];
    return {
      ...first,
      answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
      state: "answered",
    };
  });
  const { queryClient, unmount } = renderInbox();
  const stopCountReader = new QueryObserver(queryClient, myInboxCountQuery()).subscribe(() => {});

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledWith({ shape: "counts" }));
    const countReads = countReadsOf(getMyInbox);
    await user.click(await within(pane).findByRole("radio", { name: "Ship" }));
    await user.click(within(pane).getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b");
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
    expect(answerAsk).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(countReadsOf(getMyInbox)).toBeGreaterThan(countReads));
  } finally {
    stopCountReader();
    unmount();
    narrow();
    answerAsk.mockRestore();
    getMyInbox.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("an answer's Send stays in the column's foot with the focus until the Inbox's read brings the next question, whose stop then has it", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  const answered: InboxRow = {
    ...first,
    answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
    state: "answered",
  };
  const asks = [first, second];
  const readBack = Promise.withResolvers<void>();
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => {
    if (asks[0] === first) return [first, second];
    await readBack.promise;
    return [second];
  });
  const getAsk = mockAskReads(asks);
  const getIssue = mockIssueReads();
  const answerAsk = answerAskAnswers().mockImplementation(async () => {
    asks[0] = answered;
    return answered;
  });
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, unmount } = renderInbox();
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await user.click(await within(pane).findByRole("radio", { name: "Ship" }));
    const send = within(pane).getByRole("button", { name: "Answer" });
    expect(send.closest("[data-held-foot]")).not.toBeNull();
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(asks[0]).toBe(answered));
    const event = {
      actor: { id: "alice", kind: "user" },
      created_at: "2026-09-11T03:00:00Z",
      id: 1,
      issue_key: "CORE-1",
      notify: false,
      payload: { ...answered },
      seq: 1,
      type: "ask.answered",
    } as DispatchEvent;
    await act(async () => refreshQueries(queryClient, eventRefreshTargets(event, "alice")));
    await waitFor(() =>
      expect(queryClient.getQueryData<AskRead>(["ask-thread", "ask-a"])?.ask.state).toBe("answered")
    );
    await afterFrameAndTasks();

    expect(rowIds()).toContain("ask-a");
    expect(send).toBeInTheDocument();
    expect(send.closest("[data-held-foot]")).not.toBeNull();
    expect(document.activeElement).toBe(send);

    await act(async () => readBack.resolve());
    await screen.findByTestId("ask-ask-b");
    await afterFrameAndTasks();
    expect(send).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByTestId("inbox-pane-scroller"));
  } finally {
    await act(async () => readBack.resolve());
    unmount();
    narrow();
    stopFixup();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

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
  const answerAsk = answerAskAnswers().mockImplementation(() => refusal.promise);
  const getMyInbox = spyOn(api, "getMyInbox").mockImplementation((query) =>
    answerMyInbox(query, 1)
  );
  const { queryClient, unmount } = renderInbox();
  const stopCountReader = new QueryObserver(queryClient, myInboxCountQuery()).subscribe(() => {});

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledWith({ shape: "counts" }));
    const countReads = countReadsOf(getMyInbox);
    await user.click(await within(pane).findByRole("radio", { name: "Ship" }));
    await user.click(within(pane).getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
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

    const refused = await waitFor(() =>
      within(screen.getByTestId("inbox-pane")).getByRole("alert")
    );
    expect(refused).toHaveTextContent("expected_edited_at is required");
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    expect(selectedIds()).toEqual(["ask-a"]);
    expect(address()).toBe("/?item=ask-a");
    await waitFor(() => expect(countReadsOf(getMyInbox)).toBeGreaterThan(countReads));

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
    stopCountReader();
    unmount();
    narrow();
    answerAsk.mockRestore();
    getMyInbox.mockRestore();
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
    await user.keyboard("j");
    expect(selectedIds()).toEqual(["ask-b"]);

    served = [first, third];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds()).toEqual(["ask-a", "ask-c"]);

    expect(selectedIds()).toEqual(["ask-c"]);
    expect(address()).toBe("/?item=ask-c");
    const pane = screen.getByTestId("inbox-pane");
    expect(within(pane).getByTestId("ask-ask-c")).toBeTruthy();
    expect(within(pane).queryByTestId("ask-ask-b")).not.toBeInTheDocument();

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

test("Snooze keeps the focus on its held list at its press, and hands it on once the row goes", async () => {
  const user = userEvent.setup();
  const rows = [
    issueAsk({ id: "ask-a" }),
    issueAsk({ id: "ask-b", question: "Already snoozed", snoozed_until: soon() }),
    issueAsk({ id: "ask-c", question: "Which mirror?" }),
  ];
  let served = rows;
  const landing = Promise.withResolvers<void>();
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const snooze = answerAskSnoozes().mockImplementation(async (id, { snoozed_until }) => {
    await landing.promise;
    served = rows.map((row) => (row.id === id ? { ...row, snoozed_until } : row));
    return { snoozed_until };
  });
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInboxFocusRegion();
  try {
    await screen.findByTestId("ask-ask-a");
    const later = screen.getByRole("button", { name: /^Snoozed \(1\)/ });
    expect(later).toHaveAttribute("aria-expanded", "false");
    const picker = within(rowOf("ask-a")).getByRole("button", { name: /^Snooze / });
    act(() => picker.focus());
    await user.keyboard("{Enter}");
    await user.keyboard("tom");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(snooze).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect(picker).toHaveFocus();
    expect(picker).toHaveAttribute("aria-disabled", "true");
    await act(async () => landing.resolve());
    expect(await screen.findByRole("button", { name: /^Snoozed \(2\)/ })).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await waitFor(() => expect(picker).not.toBeInTheDocument());
    expect(document.activeElement).toBe(rowOf("ask-c"));
  } finally {
    await act(async () => landing.resolve());
    unmount();
    stopFixup();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snooze.mockRestore();
  }
});

test("Decline to answer hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which release path?"),
    inboxIssue("ask-b", "CORE-2", "Which mirror?"),
  ];
  const [open, next] = rows;
  const declined: Ask = {
    ...open,
    resolution: {
      actor: { id: "alice", kind: "user" },
      at: "2026-09-11T03:00:00Z",
      kind: "declined",
      reason: "",
    },
    state: "resolved",
  };
  const landing = Promise.withResolvers<void>();
  let served = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const decline = answerAskDeclines().mockImplementation(async () => {
    await landing.promise;
    served = [next];
    return declined;
  });
  const stopFixup = emulateChromiumFocusFixup();
  const narrow = widenToReadingPane();
  const { unmount } = renderInbox();
  try {
    const card = await screen.findByTestId("ask-ask-a");
    const opener = within(card).getByRole("button", { name: "More actions" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    const dialog = within(screen.getByRole("dialog", { name: "Decline to answer" }));
    const confirm = dialog.getByRole("button", { name: "Decline to answer" });
    act(() => confirm.focus());
    await user.keyboard("{Enter}");
    expect(await dialog.findByRole("button", { name: "Declining…" })).toBe(confirm);
    expect(confirm).toHaveFocus();

    await act(async () => landing.resolve());
    await screen.findByTestId("ask-ask-b");
    await afterFrameAndTasks();
    expect(confirm).not.toBeInTheDocument();
    expect(opener).not.toBeInTheDocument();
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(document.activeElement).toBe(screen.getByTestId("inbox-pane-scroller"));
  } finally {
    await act(async () => landing.resolve());
    unmount();
    narrow();
    stopFixup();
    decline.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("Decline to answer of the drawer's last question leaves the focus on the empty list", async () => {
  const user = userEvent.setup();
  const row = issueAsk();
  const declined: Ask = {
    ...row,
    resolution: {
      actor: { id: "alice", kind: "user" },
      at: "2026-09-11T03:00:00Z",
      kind: "declined",
      reason: "",
    },
    state: "resolved",
  };
  const landing = Promise.withResolvers<void>();
  let served = [row];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([row]);
  const decline = answerAskDeclines().mockImplementation(async () => {
    await landing.promise;
    served = [];
    return declined;
  });
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInbox("/", { pane: false });
  try {
    const card = within(await screen.findByTestId("ask-ask-a"));
    const opener = await card.findByRole("button", { name: "More actions" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    const dialog = within(screen.getByRole("dialog", { name: "Decline to answer" }));
    act(() => dialog.getByRole("button", { name: "Decline to answer" }).focus());
    await user.keyboard("{Enter}");
    await dialog.findByRole("button", { name: "Declining…" });

    await act(async () => landing.resolve());
    await waitFor(() => expect(opener).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(screen.getByTestId("inbox-list")).toHaveFocus();
  } finally {
    await act(async () => landing.resolve());
    unmount();
    stopFixup();
    decline.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox drawer Cancel of Decline to answer restores focus to the opener", async () => {
  const user = userEvent.setup();
  const rows = [issueAsk(), issueAsk({ id: "ask-b", question: "Which mirror?" })];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const decline = answerAskDeclines();
  const { unmount } = renderInbox("/", { pane: false });
  try {
    const card = within(await screen.findByTestId("ask-ask-a"));
    const opener = await card.findByRole("button", { name: "More actions" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    act(() => within(dialog).getByRole("button", { name: "Cancel" }).focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();

    expect(dialog).not.toBeInTheDocument();
    expect(decline).not.toHaveBeenCalled();
    expect(opener).toHaveFocus();
  } finally {
    unmount();
    decline.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox drawer Confirm of Unfollow keeps focus on the held opener while the write runs", async () => {
  const user = userEvent.setup();
  const followers = [{ session_id: "0123456789abcdef", since: "2026-09-14T10:00:00Z" }];
  const ask = issueAsk();
  if (!ask.thread) throw new Error("missing ask thread");
  const rows = [
    { ...ask, thread: { ...ask.thread, followers } },
    issueAsk({ id: "ask-b", question: "Which mirror?" }),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const landing = Promise.withResolvers<void>();
  const unfollow = spyOn(api, "removeAskFollower").mockReturnValue(landing.promise);
  const { unmount } = renderInbox("/", { pane: false });
  try {
    const card = await screen.findByTestId("ask-ask-a");
    const reaches = await waitFor(() => {
      const disclosure = card.querySelector<HTMLElement>("[data-ask-reaches]");
      if (disclosure === null) throw new Error("the card drew no recipients disclosure");
      return disclosure;
    });
    await user.click(reaches);
    const opener = await screen.findByRole("button", { name: "Unfollow" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Unfollow" });
    act(() => within(dialog).getByRole("button", { name: "Confirm" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(unfollow).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();

    expect(dialog).not.toBeInTheDocument();
    expect(opener).toHaveAccessibleName("Unfollowing…");
    expect(opener).toHaveAttribute("aria-disabled", "true");
    expect(opener).toHaveFocus();
  } finally {
    unmount();
    await act(async () => landing.resolve());
    unfollow.mockRestore();
    getInbox.mockRestore();
  }
});

test("Snooze select hands the focus on once its write lands with Later folded", async () => {
  const user = userEvent.setup();
  const rows = [issueAsk({ id: "ask-a" }), issueAsk({ id: "ask-c", question: "Which mirror?" })];
  let served = rows;
  const landing = Promise.withResolvers<void>();
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const snooze = answerAskSnoozes().mockImplementation(async (id, { snoozed_until }) => {
    await landing.promise;
    served = rows.map((row) => (row.id === id ? { ...row, snoozed_until } : row));
    return { snoozed_until };
  });
  const stopFixup = emulateChromiumFocusFixup();
  const { unmount } = renderInboxFocusRegion();
  try {
    await screen.findByTestId("ask-ask-a");
    const picker = within(rowOf("ask-a")).getByRole("button", { name: /^Snooze / });
    act(() => picker.focus());
    await user.keyboard("{Enter}");
    await user.keyboard("tom");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(snooze).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await act(async () => landing.resolve());
    await waitFor(() => expect(screen.queryByTestId("ask-ask-a")).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement?.tagName).not.toBe("BODY");
  } finally {
    await act(async () => landing.resolve());
    unmount();
    stopFixup();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snooze.mockRestore();
  }
});

test("Snooze select with Later folded gives the focus to the next item once its write lands", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which mirror?"),
    inboxIssue("ask-later", "CORE-3", "Already snoozed", { snoozed_until: soon() }),
  ];
  let served = rows;
  const landing = Promise.withResolvers<void>();
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const snooze = answerAskSnoozes().mockImplementation(async (id, { snoozed_until }) => {
    await landing.promise;
    served = rows.map((row) => (row.id === id ? { ...row, snoozed_until } : row));
    return { snoozed_until };
  });
  const stopFixup = emulateChromiumFocusFixup();
  const narrow = widenToReadingPane();
  const { unmount } = renderInboxFocusRegion("/", true);
  try {
    const pane = within(await screen.findByTestId("inbox-pane"));
    expect(screen.getByRole("button", { name: /^Snoozed \(1\)/ })).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    const picker = pane.getByLabelText("Snooze CORE-1: Which approach?");
    act(() => picker.focus());
    await user.keyboard("{Enter}");
    await user.keyboard("tom");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(snooze).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect(picker).toHaveFocus();
    expect(picker).toHaveAttribute("aria-disabled", "true");

    await act(async () => landing.resolve());
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    await afterFrameAndTasks();
    expect(picker).not.toBeInTheDocument();
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(document.activeElement).toBe(screen.getByTestId("inbox-pane-scroller"));
  } finally {
    await act(async () => landing.resolve());
    unmount();
    narrow();
    stopFixup();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snooze.mockRestore();
  }
});

test("a live update that takes the open item away after the press redraw settled leaves the focus on the body", async () => {
  const restoreViewport = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const user = userEvent.setup();
  const rows = [replyRow("c1"), replyRow("c9", { subject: "Second thread" })];
  let served = rows;
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getReplies = spyOn(api, "listMyReplies").mockImplementation(async () => ({
    as_of: "2026-10-12T02:00:00Z",
    limit: 200,
    offset: 0,
    rows: served,
    total: served.length,
  }));
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const dismiss = answerInboxDismisses().mockImplementation(async () => {
    served = rows.slice(1);
    return { dismissed: 1 };
  });
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, unmount } = renderInbox("/?item=reply:c1");
  try {
    const first = await screen.findByTestId("inbox-reading-view");
    const firstStop = within(first).getByTestId("inbox-pane-scroller");
    act(() => firstStop.focus());
    const pressedAt = performance.now();
    await user.keyboard("e");
    await waitFor(() => expect(dismiss).toHaveBeenCalledTimes(1));
    const next = await waitFor(() => {
      const view = screen.getByTestId("inbox-reading-view");
      expect(view).toHaveAttribute("data-inbox-reading-row", "reply:c9");
      return view;
    });
    await afterFrameAndTasks();
    expect(within(next).getByTestId("inbox-pane-scroller")).toHaveFocus();

    served = [];
    const event = {
      actor: { id: "alice", kind: "user" },
      created_at: "2026-10-12T02:01:00Z",
      id: 1,
      issue_key: null,
      notify: false,
      payload: { login: "alice" },
      seq: 1,
      type: "user_thread_state.updated",
    } as DispatchEvent;
    await act(async () => refreshQueries(queryClient, eventRefreshTargets(event, "alice")));
    await waitFor(() => expect(next).not.toBeInTheDocument());
    expect(performance.now() - pressedAt).toBeLessThan(SEND_DEADLINE_MS);
    expect(document.activeElement).toBe(document.body);
  } finally {
    unmount();
    restoreViewport();
    queryClient.clear();
    stopFixup();
    dismiss.mockRestore();
    getReplies.mockRestore();
    getComment.mockRestore();
    getIssue.mockRestore();
    getInbox.mockRestore();
  }
});

test.each([
  ["whose read then fails", false],
  ["whose read had failed before", true],
])(
  "beside the list, another person's removal of the thread that the reader's own dismiss had opened, while that dismiss is out, leaves the focus on the body when the next thread, %s, draws its error",
  async (_what, failedBefore) => {
    const user = userEvent.setup();
    const narrow = widenToReadingPane();
    const rows = [
      replyRow("c1"),
      replyRow("c5", { subject: "Second thread" }),
      replyRow("c9", { subject: "Third thread" }),
    ];
    let served = rows;
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const getReplies = spyOn(api, "listMyReplies").mockImplementation(async () => ({
      as_of: "2026-10-12T02:00:00Z",
      limit: 200,
      offset: 0,
      rows: served,
      total: served.length,
    }));
    const getIssue = mockIssueReads();
    const getComment = mockCommentThreadReads([]);
    const sent = Promise.withResolvers<void>();
    const dismiss = answerInboxDismisses().mockImplementation(async () => {
      await sent.promise;
      return { dismissed: 1 };
    });
    const stopFixup = emulateChromiumFocusFixup();
    const { queryClient, unmount } = renderInbox("/?item=reply:c1", {
      client: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
      main: true,
    });
    try {
      const first = await screen.findByTestId("inbox-pane-scroller");
      if (failedBefore) {
        const failed = { queryFn: () => api.getComment("c9"), queryKey: ["comment", "c9"] };
        await act(() => queryClient.fetchQuery(failed).catch(() => undefined));
      }
      act(() => first.focus());
      await user.keyboard("e");
      await waitFor(() => expect(dismiss).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(selectedIds()).toEqual(["reply:c5"]));
      for (const _ of [0, 1]) await afterFrameAndTasks();
      expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();

      served = rows.slice(2);
      const event = {
        actor: { id: "alice", kind: "user" },
        created_at: "2026-10-12T02:01:00Z",
        id: 1,
        issue_key: null,
        notify: false,
        payload: { login: "alice" },
        seq: 1,
        type: "user_thread_state.updated",
      } as DispatchEvent;
      await act(async () => {
        hearLiveEvent(queryClient, event, "alice");
        refreshQueries(queryClient, eventRefreshTargets(event, "alice"));
      });
      await waitFor(() => expect(selectedIds()).toEqual(["reply:c9"]));
      await screen.findByText("Could not load this thread.");
      for (const _ of [0, 1]) await afterFrameAndTasks();
      expect(document.activeElement).toBe(document.body);
    } finally {
      await act(async () => sent.resolve());
      unmount();
      queryClient.clear();
      stopFixup();
      narrow();
      dismiss.mockRestore();
      getReplies.mockRestore();
      getComment.mockRestore();
      getIssue.mockRestore();
      getInbox.mockRestore();
    }
  }
);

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

    served = [second];
    getAsk.mockImplementation(async (id: string) =>
      id === "ask-a" ? retracted(first) : { ...retracted(second), ask: second }
    );
    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-a"], retracted(first));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds()).toEqual(["ask-b"]);

    const kept = within(screen.getByTestId("inbox-pane"));
    expect(
      screen.getByTestId("inbox-pane").querySelector("[data-ask-head-status] [data-ask-state]")
        ?.textContent
    ).toBe("Retracted");
    expect(kept.queryByRole("button", { name: "Answer" })).not.toBeInTheDocument();
    expect(document.querySelector("[data-ask-answer]")).toBeNull();
    expect(kept.getByTestId("ask-unsent-answer")).toHaveTextContent(typed);

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    const after = within(screen.getByTestId("inbox-pane"));
    expect(after.getByTestId("ask-ask-b")).toBeTruthy();
    expect(after.queryByTestId("ask-ask-a")).not.toBeInTheDocument();
    expect(after.queryByTestId("ask-unsent-answer")).not.toBeInTheDocument();

    const lastTyped = "Two attempts, then the mirror takes over.";
    const lastDraft = after.getByLabelText("Your answer");
    await user.clear(lastDraft);
    await user.click(lastDraft);
    await user.paste(lastTyped);
    served = [];
    getAsk.mockImplementation(async (id: string) => retracted(id === "ask-a" ? first : second));
    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-b"], retracted(second));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(rowIds()).toEqual([]));
    const last = within(screen.getByTestId("inbox-pane"));
    expect(
      screen.getByTestId("inbox-pane").querySelector("[data-ask-head-status] [data-ask-state]")
        ?.textContent
    ).toBe("Retracted");
    expect(last.getByTestId("ask-unsent-answer")).toHaveTextContent(lastTyped);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("in the reading column, a question withdrawn under the reader's focus hands it to the column's focus stop, and j then selects the next row", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <main>
            <Inbox />
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-a"]);
    const draft = within(pane).getByLabelText("Your answer");
    await user.clear(draft);
    await user.click(draft);
    await user.paste("Only on a cold start, and only back to the last lease.");
    await afterFrameAndTasks();
    expect(draft).toHaveFocus();
    scrolls.length = 0;

    served = [second];
    getAsk.mockImplementation(async (id: string) =>
      id === "ask-a" ? retracted(first) : { ...retracted(second), ask: second }
    );
    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-a"], retracted(first));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds()).toEqual(["ask-b"]);
    const kept = screen.getByTestId("inbox-pane");
    expect(kept.querySelector("[data-ask-head-status] [data-ask-state]")?.textContent).toBe(
      "Retracted"
    );
    expect(draft).not.toBeInTheDocument();
    await afterFrameAndTasks();

    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
    expect(document.activeElement?.closest("[data-inbox-row]") ?? null).toBeNull();
    expect(scrolls).toEqual([]);

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
  } finally {
    view.unmount();
    narrow();
    stopWatching();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("in the reading column, a question withdrawn under the reader's focus while the column moves on to the next question leaves the focus on the body", async () => {
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <main>
            <Inbox />
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-a"]);
    const draft = within(pane).getByLabelText("Your answer");
    expect((draft as HTMLTextAreaElement).value).toBe("");
    act(() => draft.focus());
    await afterFrameAndTasks();
    expect(draft).toHaveFocus();
    scrolls.length = 0;
    const stop = within(pane).getByTestId("inbox-pane-scroller");

    served = [second];
    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-a"], retracted(first));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds()).toEqual(["ask-b"]);
    await waitFor(() =>
      expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy()
    );
    expect(draft).not.toBeInTheDocument();
    expect(stop.isConnected).toBe(false);
    await afterFrameAndTasks();

    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);
  } finally {
    view.unmount();
    narrow();
    stopWatching();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("in the reading column, an address that moves the column to another question under the focus in an answer field leaves the focus on the body", async () => {
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([first, second]);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  const { unmount } = renderInbox(["/?item=ask-b", "/?item=ask-a"]);
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const draft = await within(pane).findByLabelText("Your answer");
    expect((draft as HTMLTextAreaElement).value).toBe("");
    act(() => draft.focus());
    await afterFrameAndTasks();
    expect(draft).toHaveFocus();
    const stop = within(pane).getByTestId("inbox-pane-scroller");
    scrolls.length = 0;

    act(() => screen.getByRole("button", { name: "History back" }).click());
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(within(pane).getByTestId("ask-ask-b")).toBeTruthy();
    expect(draft).not.toBeInTheDocument();
    expect(pane.isConnected).toBe(true);
    expect(screen.getByTestId("inbox-pane")).toBe(pane);
    expect(stop.isConnected).toBe(false);
    await afterFrameAndTasks();

    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);
  } finally {
    unmount();
    narrow();
    stopWatching();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("in the reading column, a j taken before the Inbox's read drops a withdrawn question leaves its row to go when that read lands", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <main>
            <Inbox />
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-a"]);
    const draft = within(pane).getByLabelText("Your answer");
    await user.clear(draft);
    await user.click(draft);
    await user.paste("Only on a cold start, and only back to the last lease.");
    await afterFrameAndTasks();
    expect(draft).toHaveFocus();

    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-a"], retracted(first));
    });
    const kept = screen.getByTestId("inbox-pane");
    expect(kept.querySelector("[data-ask-head-status] [data-ask-state]")?.textContent).toBe(
      "Retracted"
    );
    await afterFrameAndTasks();
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
    expect(document.activeElement?.closest("[data-inbox-row]") ?? null).toBeNull();

    served = [second];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds()).toEqual(["ask-b"]);
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    view.unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("in the reading column, a question taken off the list under the focus in its answer box with no press of the reader's leaves the focus on the body, scrolls nothing, and j then selects the next row", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  const third = inboxIssue("ask-c", "CORE-3", "Which owner?");
  let served = [first, second, third];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second, third]);
  const getIssue = mockIssueReads();
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <main>
            <Inbox />
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-a"]);
    const answer = within(pane).getByLabelText("Your answer");
    act(() => answer.focus());
    await afterFrameAndTasks();
    expect(answer).toHaveFocus();
    scrolls.length = 0;

    served = [second, third];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(rowIds()).toEqual(["ask-b", "ask-c"]);
    expect(answer).not.toBeInTheDocument();
    await afterFrameAndTasks();

    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-c")).toBeTruthy();
  } finally {
    view.unmount();
    narrow();
    stopWatching();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("in the reading column, j from the page after a control went from the column with no render of the Inbox's leaves the focus on the page", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <main>
            <Inbox />
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-a"]);
    const control = document.createElement("button");
    control.type = "button";
    control.textContent = "Show more";
    screen.getByTestId("inbox-pane-scroller").append(control);
    act(() => control.focus());
    await afterFrameAndTasks();
    expect(control).toHaveFocus();
    control.remove();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(within(screen.getByTestId("inbox-pane")).getByTestId("ask-ask-b")).toBeTruthy();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a Snooze pick in the column's head hands the focus to the next question's focus stop, and j, k and Enter answer from there", async () => {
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
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <main>
            <Inbox />
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-a"]);
    const snooze = within(pane).getByLabelText("Snooze CORE-1: Which approach?");
    act(() => snooze.focus());
    await afterFrameAndTasks();

    await pickIn(user, () => snooze, "Tomorrow");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(snoozeAsk).toHaveBeenCalledTimes(1);
    expect(rowIds()).toEqual(["ask-b", "ask-c"]);
    expect(within(screen.getByTestId("inbox-pane")).getByLabelText("Your answer")).toBeTruthy();
    await afterFrameAndTasks();

    const scroller = () => screen.getByTestId("inbox-pane-scroller");
    expect(scroller()).toHaveFocus();
    expect(scrolls).toEqual([]);

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));

    await user.keyboard("l");
    expect(scroller()).toHaveFocus();
    await user.keyboard("k");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));

    await user.keyboard("l");
    expect(scroller()).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(within(screen.getByTestId("inbox-pane")).getByLabelText("Your answer")).toHaveFocus();
  } finally {
    view.unmount();
    narrow();
    stopWatching();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("from the split width, Enter from the focus stop a Snooze in the column handed the focus to puts the caret in the next question's answer box", async () => {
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
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <main>
            <Inbox />
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-a"]);
    const snooze = within(pane).getByLabelText("Snooze CORE-1: Which approach?");
    act(() => snooze.focus());
    await afterFrameAndTasks();

    await pickIn(user, () => snooze, "Tomorrow");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(snoozeAsk).toHaveBeenCalledTimes(1);
    await afterFrameAndTasks();
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();

    await user.keyboard("{Enter}");
    expect(within(screen.getByTestId("inbox-pane")).getByLabelText("Your answer")).toHaveFocus();
  } finally {
    view.unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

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

    await user.keyboard("1");
    await waitFor(() =>
      expect((within(pane).getByRole("radio", { name: "Ship" }) as HTMLInputElement).checked).toBe(
        true
      )
    );

    await user.keyboard("{Enter}");
    const answerBox = pane.querySelector("[data-ask-answer]");
    expect(answerBox).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();

    await user.keyboard("h");
    expect(document.activeElement?.matches("[data-inbox-snooze]")).toBe(true);
    expect(pane.contains(document.activeElement)).toBe(true);

    shortRow("ask-a").focus();
    await user.keyboard("x");
    await screen.findByText("1 selected");
    expect(within(shortRow("ask-a")).getByRole("checkbox")).toBeChecked();
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("the Inbox's range keys", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const rangeKeys = (scope: string) =>
    appKeymap
      .describe()
      .filter(
        (entry) =>
          entry.scope === scope &&
          ["select-range", "next-in-range", "previous-in-range", "compose"].includes(entry.id)
      )
      .map((entry) => [entry.id, entry.keys]);
  const restoreViewport = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const page = renderInbox();
  try {
    await screen.findByText("Which owner?");
    const status = document.querySelector('[data-inbox-selection-count][role="status"]');
    expect(status).toBeInTheDocument();
    expect(status).toBeEmptyDOMElement();
    expect(rangeKeys("inbox")).toEqual([
      ["compose", ["n"]],
      ["select-range", ["Shift+X"]],
      ["next-in-range", ["Shift+J"]],
      ["previous-in-range", ["Shift+K"]],
    ]);

    expect(document.activeElement).toBe(document.body);
    await user.keyboard("{Shift>}X{/Shift}{Shift>}J{/Shift}{Shift>}K{/Shift}");
    expect(document.activeElement).toBe(document.body);
    expect(screen.queryByRole("toolbar", { name: "Selected rows" })).not.toBeInTheDocument();
    expect(screen.getAllByRole("checkbox", { checked: false })).toHaveLength(rows.length);
    expect(screen.queryAllByRole("checkbox", { checked: true })).toEqual([]);
    await user.keyboard("{Shift>}");
    await user.click(markOf("ask-c"));
    await user.keyboard("{/Shift}");
    await screen.findByText("1 selected");
    expect(markOf("ask-c")).toHaveFocus();
    expect(
      screen
        .getAllByRole("checkbox", { checked: true })
        .map((box) => box.closest("[data-inbox-row]")?.getAttribute("data-inbox-row"))
    ).toEqual(["ask-c"]);

    shortRow("ask-a").focus();
    const rangeAndMark = ["select", "select-range", "next-in-range", "previous-in-range"];
    expect(
      appKeymap
        .describe()
        .filter((entry) => entry.scope === "inbox" && rangeAndMark.includes(entry.id))
        .map((entry) => [entry.id, entry.enabled])
    ).toEqual([
      ["select", true],
      ["select-range", true],
      ["next-in-range", true],
      ["previous-in-range", true],
    ]);
    const offered = appKeymap
      .actions()
      .filter((action) => action.scope === "inbox")
      .map((action) => action.id);
    expect(offered).not.toContain("search");
    expect(offered.filter((id) => rangeAndMark.includes(id))).toEqual([]);
    expect(offered).toContain("compose");

    await user.keyboard("{Shift>}X{/Shift}");
    expect(status).toHaveTextContent("3 rows selected");
    expect(screen.getAllByText("3 selected")).toHaveLength(1);
    await user.keyboard("{Shift>}J{/Shift}");
    expect(status).toHaveTextContent("2 rows selected");
    expect(shortRow("ask-b")).toHaveFocus();
    await user.keyboard("{Shift>}K{/Shift}");
    expect(status).toHaveTextContent("3 rows selected");
    expect(shortRow("ask-a")).toHaveFocus();
  } finally {
    page.unmount();
    restoreViewport();
  }

  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const drawer = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <Inbox filter={{}} keymapScope={DIALOG_SCOPE} onFilterChange={() => {}} pane={false} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByText("Which owner?");
    expect(rangeKeys(DIALOG_SCOPE)).toEqual([
      ["compose", ["n"]],
      ["select-range", ["Shift+X"]],
      ["next-in-range", ["Shift+J"]],
      ["previous-in-range", ["Shift+K"]],
    ]);
    await user.click(markOf("ask-a"));
    await user.keyboard("{Shift>}");
    await user.click(markOf("ask-c"));
    await user.keyboard("{/Shift}");
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toHaveTextContent("3 selected");
    expect(markOf("ask-c")).toHaveFocus();
  } finally {
    drawer.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Shift+X includes a listed row held in its old priority band", async () => {
  const restoreViewport = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 });
  const held = inboxIssue("ask-b", "CORE-2", "Which format?", { priority: 2 });
  const rows = [first, held];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { queryClient, unmount } = renderInbox("/?group=priority");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(markOf("ask-a"));
    const row = shortRow("ask-b");
    row.focus();

    getInbox.mockResolvedValue([first, { ...held, priority: 0 }]);
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(row).toHaveFocus();
    expect(markOf("ask-b")).not.toBeChecked();

    await user.keyboard("{Shift>}X{/Shift}");
    expect(markOf("ask-a")).toBeChecked();
    expect(markOf("ask-b")).toBeChecked();
  } finally {
    unmount();
    restoreViewport();
    getAsk.mockRestore();
    getInbox.mockRestore();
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
    expect(
      appKeymap
        .describe()
        .filter((entry) => entry.id === "read-pane" || entry.id === "search")
        .map((entry) => [entry.scope, entry.id, entry.keys])
    ).toEqual([
      ["inbox", "read-pane", ["l"]],
      ["inbox", "search", ["f"]],
    ]);

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();

    const scroller = () => screen.getByTestId("inbox-pane-scroller");
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-b"]);

    await user.keyboard("l");
    const more = within(screen.getByTestId("inbox-pane")).getByRole("button", {
      name: /^More for /,
    });
    act(() => more.focus());
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("menuitem", { name: "Open page" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(more).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();

    await user.keyboard("l");
    expect(scroller()).toHaveFocus();
    await user.keyboard("k");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(shortRow("ask-a")).toHaveFocus();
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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    box.focus();
    expect(box).toHaveFocus();
    scroller().focus();
    await user.keyboard("{Escape}");
    expect(shortRow("ask-b")).toHaveFocus();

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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    act(() => scroller().blur());
    expect(document.body).toHaveFocus();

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

test("an unmount inside the column keeps the record: the focus falls to the body and comes back in", async () => {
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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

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

    await waitFor(() => expect(assign).not.toBeInTheDocument());
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(document.body).toHaveFocus();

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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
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
    await waitFor(() => expect(assign).not.toBeInTheDocument());
    expect(document.body).toHaveFocus();

    await user.keyboard("f");
    expect(screen.getByRole("searchbox", { name: "Search asks" })).toHaveFocus();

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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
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
    await waitFor(() => expect(assign).not.toBeInTheDocument());
    expect(document.body).toHaveFocus();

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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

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
  const answerAsk = answerAskAnswers().mockImplementation(async () => {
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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    const pane = screen.getByTestId("inbox-pane");
    await user.click(await within(pane).findByRole("radio", { name: "Ship" }));
    await user.click(within(pane).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));
    expect(rowIds()).toEqual(["ask-a", "ask-c"]);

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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    await user.keyboard("h");
    const snooze = document.activeElement;
    expect(snooze?.matches("[data-inbox-snooze]")).toBe(true);
    await pickIn(user, () => snooze as HTMLElement, "Tomorrow");

    await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));
    expect(rowIds()).toEqual(["ask-a", "ask-c"]);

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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    served = rows.filter((row) => row.id !== "ask-b");
    await act(async () => {
      queryClient.setQueryData<AskRead>(["ask-thread", "ask-b"], retracted(rows[1] as InboxRow));
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-c"]));
    expect(selectedIds()).toEqual(["ask-c"]);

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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
    expect(address()).toBe("/?item=ask-b");
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    act(() => width.setWidth(PHONE_LAYOUT_WIDTH));
    const view = await screen.findByTestId("inbox-reading-view");
    expect(within(view).getByTestId("ask-ask-b")).toBeTruthy();
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).not.toBeNull();
    expect(address()).toBe("/?item=ask-b");
    expect(document.body).toHaveFocus();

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

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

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

    await user.keyboard("j");
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(scroller()).toHaveFocus();

    await user.keyboard("k");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(shortRow("ask-b")).toHaveFocus();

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

test("Enter from an option or its list row puts the caret in the selected answer box", async () => {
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
    const option = await within(pane).findByRole("radio", { name: "Ship" });
    option.focus();
    await user.keyboard("{Enter}");
    expect(pane.querySelector("[data-ask-answer]")).toHaveFocus();

    act(() => shortRow("ask-a").focus());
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
    const link = shortRow("ask-b").querySelector<HTMLElement>("[data-inbox-owner]");
    if (link === null) throw new Error("the ask-b row has no owner link");
    link.focus();
    // user-event sends no event whose survival a test can read; only fireEvent returns it.
    expect(fireEvent.keyDown(link, { key: "Enter" })).toBe(true);
    expect(link).toHaveFocus();
    expect(pane.contains(document.activeElement)).toBe(false);

    const filter = await filterTrigger(user);
    filter.focus();
    // user-event sends no event whose survival a test can read; only fireEvent returns it.
    expect(fireEvent.keyDown(filter, { key: "Enter" })).toBe(true);
    expect(filter).toHaveFocus();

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

test("a drawer card reads its request's documents once it nears the screen, and none before", async () => {
  const watched = installIntersectionObserver();
  const request = inboxIssue("ask-a", "CORE-1", "Approve the spec and its verification?", {
    approval: {
      artifact_id: "artifact-1",
      documents: [
        { artifact_id: "artifact-1", name: "spec.md", requested_version: 1, version: 1 },
        { artifact_id: "artifact-2", name: "verification.md", requested_version: 1, version: 1 },
      ],
      name: "spec.md",
      requested_version: 1,
      version: 1,
    },
    kind: "approval",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([request]);
  const getAsk = mockAskReads([request]);
  const getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockResolvedValue(
    SPEC_DOCUMENT
  );
  const { unmount } = renderInbox("/", { pane: false });
  try {
    await screen.findByText("Approve the spec and its verification?");
    await afterFrameAndTasks();
    expect(getArtifactWithVersions).not.toHaveBeenCalled();

    act(() => {
      for (const target of watched.observed()) watched.show(target);
    });
    await waitFor(() =>
      expect(new Set(getArtifactWithVersions.mock.calls.map(([id]) => id))).toEqual(
        new Set(["artifact-1", "artifact-2"])
      )
    );
  } finally {
    unmount();
    watched.restore();
    getArtifactWithVersions.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the answer keys act on the selected decision block, not the first one in the document", async () => {
  const user = userEvent.setup();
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
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(documentRow(SPEC_DOCUMENT));
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "",
    version: null,
    unsettled: true,
  });
  const getArtifactTextWithBlocks = spyOn(api, "getArtifactTextWithBlocks").mockRejectedValue(
    new Error("no document seeded")
  );
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue(
    rows.map((row) => ({ ...row, last_reply: null }))
  );
  const { unmount } = renderInbox("/?item=ask-b", {
    runtime: withAskBlocksDrawn(fake.runtime, [
      ["block-a", first.question],
      ["block-b", second.question],
    ]),
  });

  try {
    const pane = await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-b"]);
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    act(() => fake.sync());
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the column mounted no editor");
    const selectedCard = await within(pane).findByTestId("ask-ask-b");
    const firstCard = within(pane).getByTestId("ask-ask-a");

    await user.keyboard("1");
    await waitFor(() =>
      expect(
        (within(selectedCard).getByRole("radio", { name: "Rename" }) as HTMLInputElement).checked
      ).toBe(true)
    );
    expect(
      (within(firstCard).getByRole("radio", { name: "Ship" }) as HTMLInputElement).checked
    ).toBe(false);

    await user.keyboard("{Enter}");
    const answerBox = selectedCard.querySelector("[data-held-foot] [data-ask-answer]");
    expect(answerBox).not.toBeNull();
    expect(answerBox?.closest("[data-ask-card]")).toBe(selectedCard);
    expect(firstCard.querySelector("[data-ask-answer]")).not.toHaveFocus();
    expect(answerBox).toHaveFocus();
  } finally {
    unmount();
    narrow();
    getArtifact.mockRestore();
    getArtifactBlocks.mockRestore();
    getArtifactText.mockRestore();
    getArtifactTextWithBlocks.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
  }
});

function withAskBlocksDrawn(
  runtime: DocumentRuntimeValue,
  blocks: readonly (readonly [blockId: string, question: string])[]
): DocumentRuntimeValue {
  return {
    ...runtime,
    createEditor: async (root, options) => {
      const handle = await runtime.createEditor(root, options);
      const nodeViews = handle.view.props.nodeViews as Record<
        string,
        (node: ProseMirrorNode) => { dom: HTMLElement; destroy(): void }
      >;
      const construct = nodeViews.ask;
      if (construct === undefined) throw new Error("the ask node view was not installed");
      for (const [blockId, question] of blocks) {
        root.append(construct(askBlockNode(blockId, question)).dom);
      }
      return handle;
    },
  };
}

function decisionRow(id: string, blockId: string, question: string): InboxRow {
  return inboxIssue(id, "CORE-1", question, {
    block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
    block_id: blockId,
  });
}

function mockDocumentColumnReads(rows: readonly InboxRow[]) {
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(documentRow(SPEC_DOCUMENT));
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
    spyOn(api, "getArtifactTextWithBlocks").mockRejectedValue(new Error("no document seeded")),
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
  const { unmount } = renderInbox("/?item=ask-a", {
    runtime: withAskBlocksDrawn(fake.runtime, [["block-a", ask.question]]),
  });

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    const scroller = screen.getByTestId("inbox-pane-scroller");
    scroller.scrollTop = 240;
    act(() => fake.sync());
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the column mounted no editor");
    await waitFor(() => expect(scroller.scrollTop).toBe(0));
    expect(scroller.contains(editor.root)).toBe(true);
  } finally {
    unmount();
    narrow();
    reads.restore();
  }
});

test("a question's document whose later read gets no answer stays drawn where the reader left it, and so does the next good read", async () => {
  const narrow = widenToReadingPane();
  const ask = decisionRow("ask-a", "block-a", "Ship behind a flag?");
  const rows = [ask];
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const reads = mockDocumentColumnReads(rows);
  const { queryClient, unmount } = renderInbox("/?item=ask-a", {
    runtime: withAskBlocksDrawn(fake.runtime, [["block-a", ask.question]]),
  });

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    const scroller = screen.getByTestId("inbox-pane-scroller");
    scroller.scrollTop = 240;
    act(() => fake.sync());
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the column mounted no editor");
    await waitFor(() => expect(scroller.scrollTop).toBe(0));
    expect(scroller.contains(editor.root)).toBe(true);
    // the offset it leaves (user-event has no wheel).
    fireEvent.wheel(editor.root);
    scroller.scrollTop = 240;

    reads.getArtifact.mockRejectedValue(noAnswer());
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["artifact", "artifact-1"] });
    });
    expect(queryClient.getQueryState(artifactRowQuery("artifact-1").queryKey)?.status).toBe(
      "error"
    );
    await afterFrameAndTasks();
    expect(fake.connections[0]?.destroyed).toBe(false);
    expect(scroller.contains(editor.root)).toBe(true);
    expect(scroller.scrollTop).toBe(240);

    reads.getArtifact.mockResolvedValue(documentRow(SPEC_DOCUMENT));
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["artifact", "artifact-1"] });
    });
    await afterFrameAndTasks();

    expect(fake.connections).toHaveLength(1);
    expect(scroller.contains(editor.root)).toBe(true);
    expect(scroller.scrollTop).toBe(240);
  } finally {
    unmount();
    narrow();
    reads.restore();
  }
});

test("a question's document whose later read Dispatch refuses gives its place to the error, and the next good read draws it again", async () => {
  const narrow = widenToReadingPane();
  const ask = decisionRow("ask-a", "block-a", "Ship behind a flag?");
  const rows = [ask];
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const reads = mockDocumentColumnReads(rows);
  const { queryClient, unmount } = renderInbox("/?item=ask-a", {
    runtime: withAskBlocksDrawn(fake.runtime, [["block-a", ask.question]]),
  });
  const readAgain = () =>
    act(() => queryClient.invalidateQueries({ queryKey: ["artifact", "artifact-1"] }));

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    act(() => fake.sync());
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the column mounted no editor");
    expect(pane.contains(editor.root)).toBe(true);

    reads.getArtifact.mockRejectedValue(
      new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: "the document cannot be loaded" })
    );
    await readAgain();
    const error = await within(pane).findByRole("alert");
    expect(error).toHaveTextContent("Could not open spec.md.");
    expect(within(error).queryByRole("button", { name: "Retry" })).toBeNull();
    expect(pane.contains(editor.root)).toBe(false);
    expect(within(pane).getByText(ask.question)).toBeVisible();

    reads.getArtifact.mockResolvedValue(documentRow(SPEC_DOCUMENT));
    await readAgain();
    await waitFor(() => expect(within(pane).queryByRole("alert")).toBeNull());
    expect(fake.connections).toHaveLength(2);
  } finally {
    unmount();
    narrow();
    reads.restore();
  }
});

test("opening another question arms a placement of its own", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = decisionRow("ask-a", "block-a", "Ship behind a flag?");
  const second = decisionRow("ask-b", "block-b", "Rename the flag?");
  const rows = [first, second];
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const reads = mockDocumentColumnReads(rows);
  const { unmount } = renderInbox("/?item=ask-a", {
    runtime: withAskBlocksDrawn(fake.runtime, [
      ["block-a", first.question],
      ["block-b", second.question],
    ]),
  });

  try {
    await screen.findByTestId("inbox-pane");
    expect(selectedIds()).toEqual(["ask-a"]);
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    const scroller = screen.getByTestId("inbox-pane-scroller");
    scroller.scrollTop = 240;
    act(() => fake.sync());
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the column mounted no editor");
    await waitFor(() => expect(scroller.scrollTop).toBe(0));
    expect(scroller.contains(editor.root)).toBe(true);
    // the offset it leaves (user-event has no wheel).
    fireEvent.wheel(editor.root);
    scroller.scrollTop = 240;

    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(scroller.isConnected).toBe(false);
    const next = screen.getByTestId("inbox-pane-scroller");
    next.scrollTop = 240;
    act(() => fake.sync());
    await waitFor(() => expect(next.scrollTop).toBe(0));
    expect(fake.editors.some((each) => next.contains(each.root))).toBe(true);
  } finally {
    unmount();
    narrow();
    reads.restore();
  }
});

test("a refused hand-on from the column's decision block keeps the row, with the reason on that card", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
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
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(documentRow(SPEC_DOCUMENT));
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
  const getArtifactTextWithBlocks = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
    blocks: [],
    markdown: "",
  } as never);
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = answerAskHandOns().mockImplementation(() => handOn.promise);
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
    await afterFrameAndTasks();
    const card = await within(pane).findByTestId("ask-ask-mine");

    await handOnFromMenu(user, card, "bob");
    await waitFor(() =>
      expect(handAskTo).toHaveBeenCalledWith("ask-mine", { asked_of: "bob" }, keyedAttempt)
    );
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
    getArtifactTextWithBlocks.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
  }
});

test("a refused hand-on from a Reply-thread card leaves the reader's own list as it was", async () => {
  const user = userEvent.setup();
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
  const handAskTo = answerAskHandOns().mockImplementation(() => handOn.promise);
  const { unmount } = renderInbox("/", { pane: false });
  try {
    const row = await waitFor(() => {
      const found = document.querySelector<HTMLElement>('[data-inbox-row="reply:ask-theirs"]');
      if (found === null) throw new Error("the Reply row has not rendered");
      return found;
    });
    await within(row).findByRole("button", { name: "More actions" });
    expect(rowIds()).toEqual(["reply:ask-theirs"]);

    await handOnFromMenu(user, row, "carol");
    await waitFor(() =>
      expect(handAskTo).toHaveBeenCalledWith("ask-theirs", { asked_of: "carol" }, keyedAttempt)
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
    await user.keyboard("x");
    await user.keyboard("j");
    await user.keyboard("x");
    await screen.findByText("2 selected");
    await user.keyboard("h");
    const list = screen.getByTestId("inbox-list");
    const picker = screen.getByLabelText("Snooze selected asks");
    expect(picker).toHaveFocus();

    await pickIn(user, () => picker, "Tomorrow");
    expect(screen.getByLabelText("Snooze selected asks")).toBe(picker);
    expect(picker).toHaveFocus();

    await act(async () => {
      landing.resolve();
      await Promise.resolve();
    });
    await waitFor(() => expect(rowIds()).toEqual([]));
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(screen.getByTestId("inbox-list")).toBe(list);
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

test("a pending bulk Snooze does not advance the reading view when another device dismisses its row", async () => {
  const restoreViewport = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
    inboxIssue("ask-d", "CORE-4", "Which date?"),
  ];
  const remaining = rows.filter(({ id }) => id !== "ask-c");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (_id, { snoozed_until }) => {
    await landing.promise;
    return { snoozed_until };
  });
  const { queryClient, unmount } = renderInbox("/?group=none");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c", "ask-d"]));
    await user.click(markOf("ask-a"));
    await user.click(markOf("ask-b"));

    await user.click(shortRow("ask-c"));
    const view = await screen.findByTestId("inbox-reading-view");
    expect(within(view).getByTestId("ask-ask-c")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "More selection actions" }));
    await onFakeClock(async () => {
      await pickIn(
        userOnFakeClock(),
        () => screen.getByLabelText("Snooze selected asks"),
        "Tomorrow"
      );
      await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
      await screen.findByText("Snoozing 2…");

      getInbox.mockResolvedValue(remaining);
      await act(async () => {
        const beforeHeldRead = getInbox.mock.calls.length;
        const read = queryClient.refetchQueries({ queryKey: ["inbox"] });
        await jump(0);
        expect(getInbox.mock.calls.length, "the Inbox read is still held").toBe(beforeHeldRead);
        await jump(SEND_DEADLINE_MS);
        expect(
          getInbox.mock.calls.length,
          "the held Inbox read starts when the send deadline passes"
        ).toBeGreaterThan(beforeHeldRead);
        await read;
      });
    });
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(screen.getByText("This item left your Inbox.")).toHaveAttribute("role", "status");
    expect(screen.getByText("Snoozing 2…")).toBeInTheDocument();
  } finally {
    unmount();
    restoreViewport();
    await act(async () => landing.resolve());
    snoozeAsk.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a bulk Snooze that lands after its pick's frame, at the reading column's width, hands the focus to the row now at the place of the row marked last, never the body", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
    inboxIssue("ask-d", "CORE-4", "Which date?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?group=waiting-on");
  try {
    await screen.findByTestId("inbox-pane");
    await user.click(markOf("ask-c"));
    await user.click(markOf("ask-b"));
    await screen.findByText("2 selected");
    expect(selectedIds()).toEqual(["ask-a"]);
    const picker = screen.getByLabelText("Snooze selected asks");
    await pickIn(user, () => picker, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
    expect(picker).toHaveFocus();
    await afterFrameAndTasks();

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-d"]));
    expect(screen.queryByRole("toolbar", { name: "Selected rows" })).not.toBeInTheDocument();
    await waitFor(() => expect(shortRow("ask-d")).toHaveFocus());
    expect(selectedIds()).toEqual(["ask-d"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("at the reading column's width the list box keeps its own overflow-anchor none through the anchor's hold for a bulk Dismiss and its release", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const reads = listThreads(4);
  const settle = Promise.withResolvers<{ dismissed: number }>();
  answerInboxDismisses().mockReturnValue(settle.promise);
  const laidOut = layListColumnDown();
  const { unmount } = renderInbox("/?group=none");
  const writes: unknown[][] = [];
  let unwatch = () => {};
  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(rowIds()).toHaveLength(4));
    const list = screen.getByTestId("inbox-list");
    expect(list.style.getPropertyValue("overflow-anchor")).toBe("none");
    const { style } = list;
    const setProperty = style.setProperty.bind(style);
    const removeProperty = style.removeProperty.bind(style);
    style.setProperty = (...args: Parameters<CSSStyleDeclaration["setProperty"]>) => {
      if (args[0] === "overflow-anchor") writes.push(["setProperty", ...args]);
      setProperty(...args);
    };
    style.removeProperty = (property) => {
      if (property === "overflow-anchor") writes.push(["removeProperty", property]);
      return removeProperty(property);
    };
    unwatch = () => {
      style.setProperty = setProperty;
      style.removeProperty = removeProperty;
    };
    const [marked, after] = rowIds().slice(1, 3) as [string, string];
    await user.click(markOf(marked));
    await screen.findByText("1 selected");

    await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
    await waitFor(() => expect(rowIds()).not.toContain(marked));
    await waitFor(() => expect(shortRow(after)).toHaveFocus());
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(writes[0]).toEqual(["setProperty", "overflow-anchor", "none"]);
    expect(writes.at(-1)).toEqual(["setProperty", "overflow-anchor", "none", ""]);
    expect(list.style.getPropertyValue("overflow-anchor")).toBe("none");
  } finally {
    unwatch();
    await act(async () => {
      settle.resolve({ dismissed: 1 });
    });
    unmount();
    laidOut();
    narrow();
    reads();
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
    await pickIn(
      user,
      () => within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
    );
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    expect(headings()).toEqual(["Waiting on you (2)"]);
    expect(selectedIds()).toEqual(["ask-a"]);
    expect(shortRow("ask-a")).toHaveAttribute("data-inbox-section", "human");
    expect(within(screen.getByTestId("inbox-pane")).getByText("Snoozing…")).toBeTruthy();

    await act(async () => {
      refusal.reject(
        new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until must be in the future" })
      );
      await Promise.resolve();
    });

    const head = await waitFor(() => within(screen.getByTestId("inbox-pane")).getByRole("alert"));
    expect(head).toHaveTextContent("snoozed_until must be in the future");
    expect(
      within(screen.getByTestId("inbox-pane")).queryByRole("button", { name: "Retry" })
    ).toBeNull();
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
    await pickIn(
      user,
      () => within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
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
    await pickIn(
      user,
      () => within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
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

test("a snooze from the column's head keeps its row in its band after the selection moves, and a refusal shows its reason on that row", async () => {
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
    await pickIn(
      user,
      () => within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
    );
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(headings()).toEqual(["Waiting on you (2)"]);
    expect(shortRow("ask-a")).toHaveAttribute("data-inbox-section", "human");
    expect(within(shortRow("ask-a")).getByText("Snoozing…")).toBeTruthy();

    await act(async () => {
      refusal.reject(
        new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until must be in the future" })
      );
      await refusal.promise.catch(() => undefined);
    });

    await waitFor(() =>
      expect(within(shortRow("ask-a")).getByRole("alert")).toHaveTextContent(
        "snoozed_until must be in the future"
      )
    );
    expect(headings()).toEqual(["Waiting on you (2)"]);
    expect(shortRow("ask-a")).toHaveAttribute("data-inbox-section", "human");
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a snooze from the column's head moves its row into Snoozed once it lands after the selection moved, not before", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?group=waiting-on");

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await pickIn(
      user,
      () => within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
    );
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(headings()).toEqual(["Waiting on you (2)"]);
    expect(shortRow("ask-a")).toHaveAttribute("data-inbox-section", "human");

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });

    await waitFor(() => expect(headings()).toEqual(["Waiting on you (1)", "Snoozed (1)"]));
    expect(rowIds()).toEqual(["ask-b"]);
    expect(selectedIds()).toEqual(["ask-b"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a snooze from the column's head that lands after the reader clicked away and back, the head that click drew again held, leaves the focus on the body and scrolls nothing", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?group=waiting-on");
  const scrolls: WatchedScroll[] = [];
  let stopWatching = () => {};

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await pickIn(
      user,
      () => within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
    );
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(shortRow("ask-a")).toHaveFocus();
    expect(
      within(screen.getByTestId("inbox-pane")).getByLabelText("Snooze CORE-1: Which approach?")
    ).toHaveAttribute("aria-disabled", "true");
    await afterFrameAndTasks();

    stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(headings()).toEqual(["Waiting on you (1)", "Snoozed (1)"]));
    await afterFrameAndTasks();
    expect({
      onBody: document.activeElement === document.body,
      rows: rowIds(),
      scrolls,
      selected: selectedIds(),
    }).toEqual({ onBody: true, rows: ["ask-b"], scrolls: [], selected: ["ask-b"] });
  } finally {
    stopWatching();
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("a hand-on from the column's card keeps its row while it is out after the selection moves, shows a refusal on the row and in the card drawn again, and lets the row go once it lands", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const mine = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    asked_of: "alice",
    issue: { assignee: "bob", key: "CORE-1", title: "Bob's issue" },
  });
  const other = inboxIssue("ask-b", "CORE-2", "Which format?");
  const handedBack: InboxRow = { ...mine, asked_of: null, waiting_on_person: "bob" };
  let served: InboxRow[] = [mine, other];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([mine, other]);
  const getIssue = mockIssueReads();
  const people = mockPeople();
  const refusal = Promise.withResolvers<InboxRow>();
  const landing = Promise.withResolvers<InboxRow>();
  const handAskTo = answerAskHandOns()
    .mockImplementationOnce(() => refusal.promise)
    .mockImplementationOnce(() => landing.promise);
  const { unmount } = renderInbox();

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await handOnFromMenu(user, pane, "bob");
    await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(1));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(within(shortRow("ask-a")).getByText("Handing on…")).toBeTruthy();

    await act(async () => {
      refusal.reject(
        new ApiError(409, {
          code: "ASK_NOT_OPEN",
          error: "only open asks may be handed to another person",
        })
      );
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(within(shortRow("ask-a")).getByRole("alert")).toHaveTextContent(
        "only open asks may be handed to another person"
      )
    );
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(selectedIds()).toEqual(["ask-b"]);

    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const refused = within(screen.getByTestId("inbox-pane")).getByRole("alert");
    expect(refused).toHaveTextContent("only open asks may be handed to another person");
    await user.click(within(refused).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(2));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);

    served = [handedBack, other];
    await act(async () => {
      landing.resolve(handedBack);
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    expect(handAskTo.mock.calls.map(([askId, body]) => [askId, body])).toEqual([
      ["ask-a", { asked_of: "bob" }],
      ["ask-a", { asked_of: "bob" }],
    ]);
  } finally {
    unmount();
    narrow();
    handAskTo.mockRestore();
    people.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("an answer from the column's card keeps its row while it is out after the selection moves, shows a refusal on the row and in the card drawn again, and lets the row go once it lands", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served: InboxRow[] = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const refusal = Promise.withResolvers<never>();
  const landing = Promise.withResolvers<void>();
  const answerAsk = answerAskAnswers()
    .mockImplementationOnce(() => refusal.promise)
    .mockImplementationOnce(async () => {
      await landing.promise;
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
    await user.click(await within(pane).findByRole("radio", { name: "Ship" }));
    await user.click(within(pane).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(within(shortRow("ask-a")).getByText("Answering…")).toBeTruthy();

    await act(async () => {
      refusal.reject(new ApiError(400, { error: "Dispatch refused this answer." }));
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(within(shortRow("ask-a")).getByRole("alert")).toHaveTextContent(
        "Dispatch refused this answer."
      )
    );
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(selectedIds()).toEqual(["ask-b"]);

    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const refused = await within(screen.getByTestId("inbox-pane")).findByRole("alert");
    expect(refused).toHaveTextContent("Dispatch refused this answer.");
    await user.click(within(refused).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    expect(selectedIds()).toEqual(["ask-b"]);
    expect(answerAsk.mock.calls.map(([askId]) => askId)).toEqual(["ask-a", "ask-a"]);
  } finally {
    unmount();
    narrow();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a decline from the column's card keeps its row while it is out after the selection moves, shows a refusal on the row and in the card drawn again, and lets the row go once it lands", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served: InboxRow[] = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const refusal = Promise.withResolvers<never>();
  const declineAsk = answerAskDeclines()
    .mockImplementationOnce(() => refusal.promise)
    .mockImplementationOnce(async () => {
      served = [second];
      return { ...first, state: "resolved" };
    });
  const { unmount } = renderInbox(["/?item=ask-b", "/?item=ask-a"]);

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    await user.click(await within(pane).findByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.type(within(dialog).getByLabelText("Note (optional)"), "Not mine to say.");
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    await waitFor(() => expect(declineAsk).toHaveBeenCalledTimes(1));

    await user.click(screen.getByText("History back", { selector: "button" }));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(within(shortRow("ask-a")).getByText("Declining…")).toBeTruthy();

    await act(async () => {
      refusal.reject(new ApiError(409, { code: "ASK_CLOSED", error: "This ask is closed." }));
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(within(shortRow("ask-a")).getByRole("alert")).toHaveTextContent("This ask is closed.")
    );
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(selectedIds()).toEqual(["ask-b"]);

    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const card = screen.getByTestId("inbox-pane");
    expect(within(card).getByRole("alert")).toHaveTextContent("This ask is closed.");
    await user.click(within(card).getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    const again = screen.getByRole("dialog", { name: "Decline to answer" });
    expect(within(again).getByRole("alert")).toHaveTextContent("This ask is closed.");
    expect(within(again).getByLabelText<HTMLTextAreaElement>("Note (optional)").value).toBe(
      "Not mine to say."
    );
    await user.click(within(again).getByRole("button", { name: "Decline to answer" }));

    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    expect(declineAsk.mock.calls.map(([askId, input]) => [askId, input])).toEqual([
      ["ask-a", { note: "Not mine to say." }],
      ["ask-a", { note: "Not mine to say." }],
    ]);
  } finally {
    unmount();
    narrow();
    declineAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

function approvalRow(id: string, key: string): InboxRow {
  return inboxIssue(id, key, "Approve spec.md (version 4)?", {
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
}

const REVIEWED_APPROVAL: InboxRow = {
  ...approvalRow("ask-c", "CORE-3"),
  options: [{ label: "Approve" }, { label: "Request changes" }],
};

const REVIEWED_ROWS: readonly InboxRow[] = [
  inboxIssue("ask-a", "CORE-1", "First question?"),
  inboxIssue("ask-b", "CORE-2", "Second question?"),
  REVIEWED_APPROVAL,
  inboxIssue("ask-d", "CORE-4", "Fourth question?"),
  inboxIssue("ask-e", "CORE-5", "Fifth question?"),
  inboxIssue("ask-f", "CORE-6", "Sixth question?"),
  inboxIssue("ask-g", "CORE-7", "Seventh question?"),
  inboxIssue("ask-h", "CORE-8", "Eighth question?"),
];

const REVIEWED_DOCUMENT: Artifact = {
  ...SPEC_DOCUMENT,
  approval: { carries_version: null, latest_version: 4, state: "awaiting" },
  versions: [
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-10T00:00:00Z",
      named: false,
      number: 4,
      summary: null,
    },
  ],
};

const CHANGE_REASON = "Needs another pass";

const CHANGES_REQUESTED: InboxRow = {
  ...REVIEWED_APPROVAL,
  answer: {
    at: "2026-09-11T00:00:00Z",
    selected: ["Request changes"],
    text: CHANGE_REASON,
    user: "alice",
  },
  state: "answered",
};

const REVIEWED_TEXT: ArtifactVersionText = {
  authors: [{ id: "alice", kind: "user" }],
  created_at: "2026-09-10T00:00:00Z",
  markdown: "# Spec\n",
  named: false,
  number: 4,
  summary: null,
};

function mockReviewColumnReads(
  rows: readonly InboxRow[] = REVIEWED_ROWS,
  text?: ArtifactVersionText
): () => void {
  const mocks = [
    mockAskReads(rows),
    mockIssueReads(),
    spyOn(api, "getArtifactWithVersions").mockResolvedValue(REVIEWED_DOCUMENT),
    spyOn(api, "getArtifactVersion").mockReturnValue(
      text === undefined ? new Promise<never>(() => {}) : Promise.resolve(text)
    ),
  ];
  return () => {
    for (const mock of mocks) mock.mockRestore();
  };
}

test("Reviews opened from a row stays open, and its row stays, when a read drops the approval", async () => {
  const width = movableReadingPaneWidth(1440);
  const user = userEvent.setup();
  const first = approvalRow("ask-c", "CORE-3");
  const second = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const getInbox = spyOn(api, "getInbox")
    .mockResolvedValueOnce([first, second])
    .mockResolvedValue([second]);
  const reviews = spyOn(api, "listArtifactReviews").mockResolvedValue([]);
  const restoreReads = mockReviewColumnReads([first, second]);
  const { queryClient, unmount } = renderInbox("/?item=ask-c", { pane: false });

  try {
    const card = within(await screen.findByTestId("ask-ask-c"));
    const before = rowIds();
    expect(before).toContain("ask-c");
    await user.click(await card.findByRole("button", { name: /^More for CORE-3/u }));
    await user.click(await screen.findByRole("menuitem", { name: "Reviews" }));
    const dialog = await screen.findByRole("dialog", { name: "Reviews" });
    await waitFor(() => expect(dialog.contains(document.activeElement)).toBe(true));
    await user.hover(dialog);

    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["inbox"] });
    });
    expect(getInbox).toHaveBeenCalledTimes(2);
    await afterFrameAndTasks();
    expect(rowIds()).toEqual(before);
    expect(screen.getByRole("dialog", { name: "Reviews" })).toBe(dialog);
  } finally {
    unmount();
    width.restore();
    restoreReads();
    reviews.mockRestore();
    getInbox.mockRestore();
  }
});

test("Reviews opened from the column leaves the record on the row the reader came from", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?"), approvalRow("ask-c", "CORE-3")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const reviews = spyOn(api, "listArtifactReviews").mockResolvedValue([]);
  const restoreReads = mockReviewColumnReads(rows);
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await user.keyboard("j");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));
    shortRow("ask-a").focus();
    await user.keyboard("l");
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();

    const more = await waitFor(() => {
      const found = screen
        .getByTestId("inbox-pane")
        .querySelector<HTMLElement>("[data-ask-card-head] [data-ask-more]");
      if (found === null) throw new Error("the card head has no More");
      return found;
    });
    await user.click(more);
    await user.click(await screen.findByRole("menuitem", { name: "Reviews" }));
    const dialog = await screen.findByRole("dialog", { name: "Reviews" });
    await waitFor(() => expect(dialog.contains(document.activeElement)).toBe(true));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(more).toHaveFocus());
    await user.keyboard("{Escape}");
    expect(shortRow("ask-a")).toHaveFocus();
    expect(selectedIds()).toEqual(["ask-c"]);
  } finally {
    unmount();
    narrow();
    restoreReads();
    reviews.mockRestore();
    getInbox.mockRestore();
  }
});

test("Inbox list summaries are batched while the selected approval's document is pending", async () => {
  const restoreWidth = widenToReadingPane();
  const ask = inboxIssue("ask-a", "CORE-1", "Original question");
  const approval = approvalRow("ask-c", "CORE-3");
  const rows = [ask, approval];
  const keys = Array.from({ length: 16 }, (_, index) => `CORE-${index + 10}`);
  const changed = { ...ask, question: `Read ${keys.join(" ")}` };
  const getInbox = spyOn(api, "getInbox")
    .mockResolvedValueOnce(rows)
    .mockResolvedValue([changed, approval]);
  const restoreReads = mockReviewColumnReads(rows);
  const getSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: `Issue ${key}`,
  }));
  const getBatches = spyOn(api, "getReferenceReads");
  const { queryClient, unmount } = renderInbox("/?group=none", { pageReads: true });
  try {
    await waitFor(() => expect(rowIds()).toContain(approval.id));
    await userEvent.setup().click(shortRow(approval.id));
    expect(await screen.findByText("Loading version…")).toBeVisible();
    await act(async () => queryClient.refetchQueries({ exact: true, queryKey: ["inbox"] }));
    const paths = keys.map((key) => `/api/v1/issues/${key}/summary`);
    await waitFor(
      () => {
        const batches = getBatches.mock.calls
          .map(([reads]) => reads.filter((path) => paths.includes(path)))
          .filter((reads) => reads.length > 0);
        expect(batches).toEqual([paths]);
      },
      { timeout: 1_000 }
    );
    await waitFor(() =>
      expect(
        shortRow(ask.id).querySelector('[data-dispatch-ref="dispatch://CORE-10"]')
      ).not.toBeNull()
    );
    expect(screen.getByText("Loading version…")).toBeVisible();
  } finally {
    unmount();
    restoreWidth();
    getBatches.mockRestore();
    getSummary.mockRestore();
    restoreReads();
    getInbox.mockRestore();
  }
});

const LIST_COLUMN_PX = 600;

const LIST_SCROLLED_PX = 250;

function layListColumnDown(): () => void {
  const real = Element.prototype.getBoundingClientRect;
  const column = () => document.querySelector<HTMLElement>('[data-testid="inbox-list"]');
  const rows = () => [...document.querySelectorAll("[data-inbox-row]")];
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scrolled = column()?.scrollTop ?? 0;
    if (this === column()) return new DOMRect(0, 0, 400, LIST_COLUMN_PX);
    if (this.matches('[data-testid="inbox-list"] > *')) {
      return new DOMRect(0, -scrolled, 400, rows().length * LAID_ROW_PX);
    }
    const row = this.closest("[data-inbox-row]");
    const index = row === null ? -1 : rows().indexOf(row);
    if (index === -1) return real.call(this);
    return new DOMRect(0, index * LAID_ROW_PX - scrolled, 400, LAID_ROW_PX);
  });
  const point = spyOn(document, "elementFromPoint").mockImplementation((_x, y) => {
    if (y < 0 || y >= LIST_COLUMN_PX) return null;
    return rows()[Math.floor((y + (column()?.scrollTop ?? 0)) / LAID_ROW_PX)] ?? null;
  });
  return () => {
    rect.mockRestore();
    point.mockRestore();
  };
}

function catchListAnchor(): { named: (id: string) => boolean; restore: () => void } {
  const mount = ViewportAnchor.prototype.componentDidMount;
  let list: ViewportAnchor | undefined;
  const caught = spyOn(ViewportAnchor.prototype, "componentDidMount").mockImplementation(function (
    this: ViewportAnchor
  ) {
    if (this.props.item === "data-inbox-row") list = this;
    mount.call(this);
  });
  return {
    named: (id) => list?.props.leaving?.(id) === true,
    restore: () => caught.mockRestore(),
  };
}

async function sendChangeRequest(user: UserEvent, requestChanges: HTMLElement): Promise<void> {
  await waitFor(() => expect(requestChanges).not.toHaveAttribute("aria-disabled"));
  await user.click(requestChanges);
  const pane = within(screen.getByTestId("inbox-pane"));
  await user.click(await pane.findByRole("textbox", { name: "Reason (required)" }));
  await user.paste(CHANGE_REASON);
  await user.click(pane.getByRole("button", { name: "Send request for changes" }));
}

test("Request changes from the card's foot marks its row as leaving until removal without scrolling the list", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  let served: readonly InboxRow[] = REVIEWED_ROWS;
  let held: Promise<void> | undefined;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => {
    await held;
    return [...served];
  });
  const reads = mockReviewColumnReads(REVIEWED_ROWS, REVIEWED_TEXT);
  const landing = Promise.withResolvers<InboxRow>();
  const answerAsk = answerAskAnswers().mockReturnValue(landing.promise);
  const anchor = catchListAnchor();
  const laidOut = layListColumnDown();
  const moves = watchMoves();
  const { unmount } = renderInbox("/?group=none&item=ask-c");
  try {
    await waitFor(() => expect(rowIds()).toEqual(REVIEWED_ROWS.map((row) => row.id)));
    const pane = await screen.findByTestId("inbox-pane");
    const requestChanges = await within(pane).findByRole("button", { name: "Request changes" });
    const list = screen.getByTestId("inbox-list");
    act(() => {
      list.scrollTop = LIST_SCROLLED_PX;
    });
    const centre = shortRow("ask-f");
    const place = centre.getBoundingClientRect().top;
    expect(anchor.named("ask-c")).toBe(false);

    await sendChangeRequest(user, requestChanges);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[1]).toMatchObject({
      selected: ["Request changes"],
      text: CHANGE_REASON,
    });
    expect(anchor.named("ask-c")).toBe(true);

    const reread = Promise.withResolvers<void>();
    held = reread.promise;
    served = REVIEWED_ROWS.filter((row) => row.id !== "ask-c");
    const readsBefore = getInbox.mock.calls.length;
    await act(async () => {
      landing.resolve(CHANGES_REQUESTED);
      await landing.promise;
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(readsBefore));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-d"]));
    expect(rowIds()).toContain("ask-c");
    expect(anchor.named("ask-c")).toBe(true);

    await act(async () => {
      reread.resolve();
      await reread.promise;
    });
    await waitFor(() => expect(rowIds()).not.toContain("ask-c"));
    expect(selectedIds()).toEqual(["ask-d"]);
    expect(centre.getBoundingClientRect().top).toBe(place - LAID_ROW_PX);
    expect(list.scrollTop).toBe(LIST_SCROLLED_PX);
    expect(anchor.named("ask-c")).toBe(false);
  } finally {
    unmount();
    narrow();
    moves.restore();
    laidOut();
    anchor.restore();
    answerAsk.mockRestore();
    reads();
    getInbox.mockRestore();
  }
});

test.each([
  ["the reading column", true, REVIEWED_ROWS],
  ["the reading view", false, REVIEWED_ROWS],
  ["the reading view of their last question", false, REVIEWED_ROWS.slice(2, 3)],
] as const)(
  "a reader who pressed Approve in %s, and then o, stays on the page that o opened when the approval lands",
  async (_where, wide, rows) => {
    const user = userEvent.setup();
    const restoreLayout = wide
      ? widenToReadingPane()
      : setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
    const row = approvalRow("ask-c", "CORE-3");
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([...rows]);
    const reads = mockReviewColumnReads(rows, REVIEWED_TEXT);
    const landing = Promise.withResolvers<Ask>();
    const answerAsk = answerAskAnswers().mockReturnValue(landing.promise);
    const { unmount } = renderInbox(wide ? "/?group=none&item=ask-c" : "/?group=none");
    try {
      if (!wide) {
        await waitFor(() => expect(rowIds()).toEqual(rows.map(({ id }) => id)));
        await user.keyboard(`${"j".repeat(rows.findIndex(({ id }) => id === "ask-c") + 1)}{Enter}`);
      }
      const item = await screen.findByTestId(wide ? "inbox-pane" : "inbox-reading-view");
      const approve = await within(item).findByRole("button", { name: "Approve" });
      await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled"));
      act(() => approve.focus());
      await user.tab({ shift: true });
      await user.tab();
      expect(approve).toHaveFocus();
      await user.keyboard("{Enter}");
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      await user.keyboard("o");
      const opened = address();
      expect(opened).toStartWith("/issues/");

      await act(async () =>
        landing.resolve({
          ...(row as Ask),
          answer: { at: "2026-09-11T03:00:00Z", selected: ["Approve"], text: "", user: "alice" },
          state: "answered",
        })
      );
      await afterFrameAndTasks();
      expect(address()).toBe(opened);
    } finally {
      unmount();
      restoreLayout();
      answerAsk.mockRestore();
      reads();
      getInbox.mockRestore();
    }
  }
);

test("when Dispatch refuses Request changes from the card's foot, the row and selection stay in place", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([...REVIEWED_ROWS]);
  const reads = mockReviewColumnReads(REVIEWED_ROWS, REVIEWED_TEXT);
  const refusal = Promise.withResolvers<never>();
  const answerAsk = answerAskAnswers().mockReturnValue(refusal.promise);
  const anchor = catchListAnchor();
  const laidOut = layListColumnDown();
  const moves = watchMoves();
  const { unmount } = renderInbox("/?group=none&item=ask-c");
  try {
    await waitFor(() => expect(rowIds()).toEqual(REVIEWED_ROWS.map((row) => row.id)));
    const pane = await screen.findByTestId("inbox-pane");
    const requestChanges = await within(pane).findByRole("button", { name: "Request changes" });
    const list = screen.getByTestId("inbox-list");
    act(() => {
      list.scrollTop = LIST_SCROLLED_PX;
    });
    const reviewed = shortRow("ask-c");
    const stood = reviewed.getBoundingClientRect().top;
    const centre = shortRow("ask-f");
    const place = centre.getBoundingClientRect().top;

    await sendChangeRequest(user, requestChanges);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(anchor.named("ask-c")).toBe(true);

    await act(async () => {
      refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "not a reviewer of CORE-3" }));
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() => expect(anchor.named("ask-c")).toBe(false));
    expect(rowIds()).toEqual(REVIEWED_ROWS.map((row) => row.id));
    expect(selectedIds()).toEqual(["ask-c"]);
    expect(reviewed.getBoundingClientRect().top).toBe(stood);
    expect(centre.getBoundingClientRect().top).toBe(place);
    expect(list.scrollTop).toBe(LIST_SCROLLED_PX);
  } finally {
    unmount();
    narrow();
    moves.restore();
    laidOut();
    anchor.restore();
    answerAsk.mockRestore();
    reads();
    getInbox.mockRestore();
  }
});

test("an Assign to me from the column's head keeps its row while it is out after the selection moves, shows a refusal on the row and in the head drawn again, and lets the row go once it lands", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = issueAsk(
    {
      id: "ask-a",
      issue: { assignee: null, key: "CORE-1", title: "Nobody's issue" },
      issue_key: "CORE-1",
      question: "Which approach?",
    },
    null
  );
  const second = issueAsk(
    {
      id: "ask-b",
      issue: { assignee: null, key: "CORE-2", title: "Nobody's other issue" },
      issue_key: "CORE-2",
      question: "Which format?",
    },
    null
  );
  let served: InboxRow[] = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const refusal = Promise.withResolvers<Issue>();
  const landing = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => refusal.promise)
    .mockImplementationOnce(() => landing.promise);
  const { unmount } = renderInbox("/?assignee=unassigned");

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    await user.click(within(pane).getByRole("button", { name: "Assign CORE-1 to me" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(
      within(shortRow("ask-a")).getByRole("button", { name: "Assigning CORE-1 to you…" })
        .textContent
    ).toBe("Assigning…");

    await act(async () => {
      refusal.reject(
        new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed; reopen it first" })
      );
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(within(shortRow("ask-a")).getByRole("alert")).toHaveTextContent(
        "CORE-1 is closed; reopen it first"
      )
    );
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(selectedIds()).toEqual(["ask-b"]);

    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const refused = within(screen.getByTestId("inbox-pane")).getByRole("alert");
    expect(refused).toHaveTextContent("CORE-1 is closed; reopen it first");
    await user.click(within(refused).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(
      within(shortRow("ask-a")).getByRole("button", { name: "Assigning CORE-1 to you…" })
        .textContent
    ).toBe("Assigning…");

    served = [
      {
        ...first,
        issue: { assignee: "alice", key: "CORE-1", title: "Nobody's issue" },
        waiting_on_person: "alice",
      },
      second,
    ];
    await act(async () => {
      landing.resolve(narrowIssueOf(first, "alice"));
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    expect(patchIssue.mock.calls.map(([key, input]) => [key, input])).toEqual([
      ["CORE-1", { assignee: "alice" }],
      ["CORE-1", { assignee: "alice" }],
    ]);
  } finally {
    unmount();
    narrow();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a question back from the column's card keeps its row while it is out after the selection moves, shows a refusal on the row and in the card drawn again, and lets the row go once it lands", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served: InboxRow[] = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const refusal = Promise.withResolvers<Comment>();
  const landing = Promise.withResolvers<Comment>();
  const createComment = answerIssueComments()
    .mockImplementationOnce(() => refusal.promise)
    .mockImplementationOnce(() => landing.promise);
  const { queryClient, unmount } = renderInbox();

  try {
    const pane = await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    await user.click(within(pane).getByLabelText("Your answer"));
    await user.paste("Ship what, exactly?");
    await user.click(within(pane).getByRole("button", { name: "Answer" }));
    await user.click(await within(pane).findByRole("button", { name: "Ask back instead" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(within(shortRow("ask-a")).getByText("Asking back…")).toBeTruthy();

    await act(async () => {
      refusal.reject(new ApiError(400, { error: "Dispatch refused this comment." }));
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(within(shortRow("ask-a")).getByRole("alert")).toHaveTextContent(
        "Dispatch refused this comment."
      )
    );
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(selectedIds()).toEqual(["ask-b"]);

    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const refused = await within(screen.getByTestId("inbox-pane")).findByRole("alert");
    expect(refused).toHaveTextContent("Dispatch refused this comment.");
    await user.click(within(refused).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    served = [{ ...second, question: "Which format, again?" }];
    await act(async () => {
      await queryClient.invalidateQueries();
    });
    await within(shortRow("ask-b")).findByText("Which format, again?");
    expect(rowIds()).toEqual(["ask-a", "ask-b"]);
    expect(within(shortRow("ask-a")).getByText("Asking back…")).toBeTruthy();

    await act(async () => {
      landing.resolve(postedComment("CORE-1", "ask-a", "Ship what, exactly?"));
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    expect(createComment.mock.calls.map(([issueKey, input]) => [issueKey, input])).toEqual([
      ["CORE-1", { ask_id: "ask-a", body: "Ship what, exactly?" }],
      ["CORE-1", { ask_id: "ask-a", body: "Ship what, exactly?" }],
    ]);
  } finally {
    unmount();
    narrow();
    createComment.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a thread Reply keeps its focus and remounted refusal, and its pane keeps the held form when a live read removes its row during Retry", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const open = inboxIssue("ask-b", "CORE-2", "Which format?");
  const settled = issueAsk({
    answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "Ship it.", user: "bob" },
    id: "ask-done",
    issue: { assignee: "bob", key: "CORE-3", title: "Bob's issue" },
    issue_key: "CORE-3",
    question: "Which approach?",
    state: "answered",
  });
  const thread = replyRow("ask-done", {
    issue: { key: "CORE-3", title: "Bob's issue" },
    kind: "ask",
    ref: "/issues/CORE-3/asks/ask-done",
    subject: "Which approach?",
  });
  const threads = (rows: MyReplyRow[]) => ({
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows,
    total: rows.length,
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([open]);
  const getAsk = mockAskReads([open, settled]);
  const getIssue = mockIssueReads();
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue(threads([thread]));
  const refusal = Promise.withResolvers<Comment>();
  const landing = Promise.withResolvers<Comment>();
  const createComment = answerIssueComments()
    .mockImplementationOnce(() => refusal.promise)
    .mockImplementationOnce(() => landing.promise);
  const { queryClient, unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(rowIds()).toContain("reply:ask-done"));
    await user.click(shortRow("reply:ask-done"));
    await waitFor(() => expect(selectedIds()).toEqual(["reply:ask-done"]));
    const pane = screen.getByTestId("inbox-pane");
    await user.click(await within(pane).findByRole("textbox", { name: "Reply" }));
    await user.paste("Thanks, shipping it.");
    const send = within(pane).getByRole("button", { name: "Reply" });
    await user.click(send);
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(send.textContent).toBe("Replying…"));
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(send).not.toBeDisabled();
    expect(send).toHaveFocus();

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(within(shortRow("reply:ask-done")).getByText("Replying…")).toBeTruthy();

    await act(async () => {
      refusal.reject(new ApiError(400, { error: "Dispatch refused this comment." }));
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(within(shortRow("reply:ask-done")).getByRole("alert")).toHaveTextContent(
        "Dispatch refused this comment."
      )
    );
    expect(selectedIds()).toEqual(["ask-b"]);

    await user.click(shortRow("reply:ask-done"));
    await waitFor(() => expect(selectedIds()).toEqual(["reply:ask-done"]));
    const refused = await within(screen.getByTestId("inbox-pane")).findByRole("alert");
    expect(refused).toHaveTextContent("Dispatch refused this comment.");
    await user.click(within(refused).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));

    const retrySend = await within(screen.getByTestId("inbox-pane")).findByRole<HTMLButtonElement>(
      "button",
      { name: "Replying…" }
    );
    const retryForm = retrySend.closest("form");
    expect(retryForm).not.toBeNull();
    act(() => retrySend.focus());
    listMyReplies.mockResolvedValue(threads([replyRow("c-fresh", { subject: "Fresh thread" })]));
    await act(async () => {
      await queryClient.invalidateQueries();
    });
    await waitFor(() => expect(rowIds()).toContain("reply:c-fresh"));
    expect(rowIds()).not.toContain("reply:ask-done");
    expect(screen.getByTestId("inbox-pane")).toContainElement(retryForm);
    expect(
      within(screen.getByTestId("inbox-pane")).getByRole("button", { name: "Replying…" })
    ).toBe(retrySend);
    expect(new URLSearchParams(address().split("?")[1]).get("item")).toBe("reply:ask-done");
    expect(heldNotDisabled(retrySend, "Replying…")).toBe(true);
    expect(retrySend).toHaveFocus();

    await afterFrameAndTasks();
    expect(new URLSearchParams(address().split("?")[1]).get("item")).toBe("reply:ask-done");
    expect(screen.getByTestId("inbox-pane")).toContainElement(retryForm);
    expect(
      within(screen.getByTestId("inbox-pane")).getByRole("button", { name: "Replying…" })
    ).toBe(retrySend);
    expect(heldNotDisabled(retrySend, "Replying…")).toBe(true);
    expect(retrySend).toHaveFocus();
    const readBack = Promise.withResolvers<InboxRow[]>();
    getInbox.mockReturnValue(readBack.promise);
    await act(async () => {
      landing.resolve(postedComment("CORE-3", "ask-done", "Thanks, shipping it."));
      await landing.promise;
    });

    await waitFor(() => expect(retrySend.textContent).toBe("Reply"));
    const column = screen.getByTestId("inbox-pane");
    expect(new URLSearchParams(address().split("?")[1]).get("item")).toBe("reply:ask-done");
    expect(column).toContainElement(retryForm);
    expect(within(column).getByRole("button", { name: "Reply" })).toBe(retrySend);
    const field = within(column).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    expect(retryForm).toContainElement(field);
    expect(field).toHaveValue("");
    expect(field.readOnly).toBe(true);
    expect(heldNotDisabled(retrySend, "Reply")).toBe(true);
    expect(retrySend).toHaveFocus();

    await act(async () => readBack.resolve([open]));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(rowIds()).not.toContain("reply:ask-done");
    expect(retryForm).not.toBeInTheDocument();
    expect(createComment.mock.calls.map(([issueKey, input]) => [issueKey, input])).toEqual([
      ["CORE-3", { ask_id: "ask-done", body: "Thanks, shipping it." }],
      ["CORE-3", { ask_id: "ask-done", body: "Thanks, shipping it." }],
    ]);
  } finally {
    unmount();
    narrow();
    createComment.mockRestore();
    listMyReplies.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

interface KeptRetryRoute {
  readonly mock: { readonly calls: readonly unknown[] };
  readonly mockImplementation: (answer: () => Promise<never>) => unknown;
  readonly mockRestore: () => void;
}

interface InboxRetrySurface {
  readonly name: string;
  readonly a: string;
  readonly route: string;
  readonly kept: Parameters<typeof keptBeforeReload>[0];
  readonly code: string;
  readonly words: string;
  readonly out: string;
  readonly answered: () => KeptRetryRoute;
  readonly reads: () => () => void;
  readonly withoutKey?: { readonly status: number; readonly said: string; readonly retry: boolean };
  readonly doubt: { readonly made: string; readonly what: string };
}

function questionColumnReads(rows: readonly InboxRow[]): () => () => void {
  return () => {
    const reads = [
      spyOn(api, "getInbox").mockResolvedValue([...rows]),
      mockAskReads(rows),
      mockIssueReads(),
    ];
    return () => {
      for (const read of reads) read.mockRestore();
    };
  };
}

const RETRY_QUESTION = inboxIssue("ask-a", "CORE-1", "Which approach?", {
  options: [{ label: "Ship" }, { label: "Hold" }],
});
const RETRY_OTHER = inboxIssue("ask-b", "CORE-2", "Which format?");
const RETRY_QUESTIONS: readonly InboxRow[] = [RETRY_QUESTION, RETRY_OTHER];

const RETRY_SETTLED = issueAsk({
  answer: { at: "2026-09-11T03:00:00Z", selected: [], text: "Ship it.", user: "bob" },
  id: "ask-done",
  issue: { assignee: "bob", key: "CORE-3", title: "Bob's issue" },
  issue_key: "CORE-3",
  question: "Which approach?",
  state: "answered",
});
const RETRY_THREAD = replyRow("ask-done", {
  issue: { key: "CORE-3", title: "Bob's issue" },
  kind: "ask",
  ref: "/issues/CORE-3/asks/ask-done",
  subject: "Which approach?",
});

const RETRY_APPROVAL = approvalRow("ask-c", "CORE-3");
const RETRY_APPROVAL_ROWS: readonly InboxRow[] = [RETRY_APPROVAL, RETRY_OTHER];

const INBOX_RETRY_SURFACES: readonly InboxRetrySurface[] = [
  {
    a: "ask-a",
    answered: answerAskAnswers,
    code: "CAP_EXCEEDED",
    doubt: { made: "saved", what: "your answer" },
    kept: {
      label: "Answer to “Which approach?”",
      request: answerAskRequest("ask-a", answerAskInput(RETRY_QUESTION, ["Ship"], "")),
      subject: "answer:ask-a",
    },
    name: "the answer card",
    out: "Answering…",
    reads: questionColumnReads(RETRY_QUESTIONS),
    route: "/?item=ask-a",
    words: "the answer's document would be too large to load",
  },
  {
    a: "ask-a",
    answered: answerIssueComments,
    code: "COMMENT_INVALID",
    doubt: { made: "sent", what: "your clarification" },
    kept: {
      label: "Question back on “Which approach?”",
      request: askCommentRequest(RETRY_QUESTION, "Ship what, exactly?"),
      subject: "clarification:ask-a",
    },
    name: "the question back",
    out: "Sending…",
    reads: questionColumnReads(RETRY_QUESTIONS),
    route: "/?item=ask-a",
    words: "this ask takes no question back now",
  },
  {
    a: "reply:ask-done",
    answered: answerIssueComments,
    code: "COMMENT_INVALID",
    doubt: { made: "posted", what: "your reply" },
    kept: {
      label: "Reply on “Which approach?”",
      request: askCommentRequest(RETRY_SETTLED, "Thanks, shipping it."),
      subject: "reply:ask-done",
    },
    name: "the reply",
    out: "Replying…",
    reads: () => {
      const reads = [
        spyOn(api, "getInbox").mockResolvedValue([RETRY_OTHER]),
        mockAskReads([RETRY_OTHER, RETRY_SETTLED]),
        mockIssueReads(),
        spyOn(api, "listMyReplies").mockResolvedValue({
          as_of: "2026-10-12T00:00:00Z",
          limit: 200,
          offset: 0,
          rows: [RETRY_THREAD],
          total: 1,
        }),
      ];
      return () => {
        for (const read of reads) read.mockRestore();
      };
    },
    route: "/?item=reply:ask-done",
    words: "this thread takes no reply now",
  },
  {
    a: "ask-a",
    answered: answerAskHandOns,
    code: "ASK_NOT_OPEN",
    doubt: { made: "made", what: "the hand-on of this question" },
    kept: {
      label: "Ask handed to bob",
      request: askHandOnRequest("ask-a", "bob"),
      subject: "hand-on:ask-a",
    },
    name: "the hand-on",
    out: "Handing on…",
    reads: questionColumnReads(RETRY_QUESTIONS),
    route: "/?item=ask-a",
    withoutKey: {
      retry: true,
      said: 'Dispatch has not confirmed the hand-on of this question: it may have been made. Dispatch\'s last answer: "only open asks may be handed to another person".',
      status: 409,
    },
    words: "only open asks may be handed to another person",
  },
  {
    a: "ask-a",
    answered: answerAskSnoozes,
    code: "SNOOZE_INVALID",
    doubt: { made: "saved", what: "the snooze" },
    kept: {
      label: "Ask snoozed",
      request: askSnoozeRequest("ask-a", "2026-11-20T09:00:00Z"),
      subject: "snooze:ask-a",
    },
    name: "the snooze",
    out: "Snoozing…",
    reads: questionColumnReads(RETRY_QUESTIONS),
    route: "/?item=ask-a",
    words: "this ask cannot be snoozed",
  },
  {
    a: "ask-c",
    answered: answerAskAnswers,
    code: "CAP_EXCEEDED",
    doubt: { made: "recorded", what: "your approval" },
    kept: {
      about: "artifact-1@4",
      label: "Approval of spec.md",
      request: answerAskRequest("ask-c", answerAskInput(RETRY_APPROVAL, ["Approve"], "")),
      subject: "approval:ask-c",
    },
    name: "the Inbox's Approve (scope request-approval)",
    out: "Approving…",
    reads: () => {
      const getInbox = spyOn(api, "getInbox").mockResolvedValue([...RETRY_APPROVAL_ROWS]);
      const restore = mockReviewColumnReads(RETRY_APPROVAL_ROWS, REVIEWED_TEXT);
      return () => {
        restore();
        getInbox.mockRestore();
      };
    },
    route: "/?group=none&item=ask-c",
    words: "the request's documents would be too large to load",
  },
];

function expectPendingChangesQuiet(): void {
  const corner = screen.queryByTestId("pending-writes");
  if (corner !== null) expect(within(corner).queryByRole("alert")).toBeNull();
}

async function selectRow(user: UserEvent, id: string): Promise<void> {
  await user.click(shortRow(id));
  await waitFor(() => expect(selectedIds()).toEqual([id]));
}

async function expectShownAgainAsText(words: string, retry: boolean): Promise<void> {
  const said = await within(screen.getByTestId("inbox-pane")).findByText(words);
  const offered = within(said.parentElement as HTMLElement).queryAllByRole("button", {
    name: "Retry",
  });
  expect(offered).toHaveLength(retry ? 1 : 0);
  expect(alertsSaying(words)).toHaveLength(0);
}

for (const surface of INBOX_RETRY_SURFACES) {
  for (const order of [1, 2, 3] as const) {
    const when =
      order === 1
        ? "order 1, refused after the move: A's row says it as its one alert, and the card drawn again says it as text"
        : order === 2
          ? "order 2, refused before the move: the card where Retry was pressed says it as its one alert, and A's row and the card drawn again say it as text"
          : "order 3, refused after the move and the return: the card drawn again says it as its one alert, and A's row and the card drawn after that say it as text";
    test(`refused own Retry in the Inbox: ${surface.name}, ${when}, and Pending changes has no alert`, async () => {
      const user = userEvent.setup();
      const narrow = widenToReadingPane();
      const restoreReads = surface.reads();
      const sent = surface.answered();
      sent.mockImplementation(() => new Promise<never>(() => {}));
      const { key, kept } = await keptBeforeReload(surface.kept);
      const { client, writes } = reloadWith(key, kept);
      const { unmount } = renderInbox(surface.route, {
        beside: <PendingWritesIndicator />,
        client,
      });
      try {
        await waitFor(() => expect(selectedIds()).toEqual([surface.a]));
        const pane = screen.getByTestId("inbox-pane");
        const discard = await within(pane).findByRole("button", { name: "Discard" });
        const note = discard.parentElement as HTMLElement;
        expect(screen.queryByRole("alert")).toBeNull();
        const refused = Promise.withResolvers<never>();
        sent.mockImplementation(() => refused.promise);
        const offered = within(note).getByRole("button", { name: "Retry" });
        await waitFor(() => expect(offered).not.toHaveAttribute("aria-disabled"));
        await user.click(offered);
        await waitFor(() => expect(sent.mock.calls).toHaveLength(2));
        const { code, withoutKey, words } = surface;
        const { retry, said } = withoutKey ?? { retry: code !== "CAP_EXCEEDED", said: words };
        const refuse = async () => {
          await act(async () => {
            refused.reject(
              withoutKey === undefined
                ? new ApiError(422, { code, error: words })
                : refusedNamingNoKey(withoutKey.status, code, words)
            );
            await refused.promise.catch(() => undefined);
          });
        };

        if (order === 1) {
          await selectRow(user, RETRY_OTHER.id);
          await refuse();
          const [alert] = await waitFor(() => {
            const alerts = alertsSaying(said);
            expect(alerts).toHaveLength(1);
            return alerts;
          });
          expect(shortRow(surface.a)).toContainElement(alert ?? null);
          expect(within(shortRow(surface.a)).getByText(said)).toBeInTheDocument();
          expectPendingChangesQuiet();
          await selectRow(user, surface.a);
          await expectShownAgainAsText(said, retry);
          expectPendingChangesQuiet();
          return;
        }

        if (order === 3) {
          await selectRow(user, RETRY_OTHER.id);
          await selectRow(user, surface.a);
          await within(screen.getByTestId("inbox-pane")).findByText(surface.out);
          expect(sent.mock.calls).toHaveLength(2);
        }

        await refuse();
        const [alert] = await waitFor(() => {
          const alerts = alertsSaying(said);
          expect(alerts).toHaveLength(1);
          return alerts;
        });
        expect(screen.getByTestId("inbox-pane")).toContainElement(alert ?? null);
        expect(shortRow(surface.a)).not.toContainElement(alert ?? null);
        expectPendingChangesQuiet();
        await selectRow(user, RETRY_OTHER.id);
        expect(await within(shortRow(surface.a)).findByText(said)).toBeInTheDocument();
        expect(alertsSaying(said)).toHaveLength(0);
        expectPendingChangesQuiet();
        await selectRow(user, surface.a);
        await expectShownAgainAsText(said, retry);
        expectPendingChangesQuiet();
      } finally {
        unmount();
        narrow();
        writes.clear();
        sent.mockRestore();
        restoreReads();
      }
    });
  }
}

async function withKeptRetry(
  surface: InboxRetrySurface,
  body: (page: {
    readonly client: QueryClient;
    readonly refuseWith: (refusal: () => ApiError) => void;
    readonly retryOf: (place: HTMLElement) => Promise<HTMLElement | null>;
    readonly sent: KeptRetryRoute;
    readonly user: UserEvent;
  }) => Promise<void>
): Promise<void> {
  const narrow = widenToReadingPane();
  const restoreReads = surface.reads();
  const sent = surface.answered();
  sent.mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload(surface.kept);
  const { client, writes } = reloadWith(key, kept);
  const { unmount } = renderInbox(surface.route, { beside: <PendingWritesIndicator />, client });
  try {
    await waitFor(() => expect(selectedIds()).toEqual([surface.a]));
    await body({
      client,
      refuseWith: (refusal) => sent.mockImplementation(() => Promise.reject(refusal())),
      retryOf: async (place) => {
        const discard = await within(place).findByRole("button", { name: "Discard" });
        const retry = within(discard.parentElement as HTMLElement).queryByRole("button", {
          name: "Retry",
        });
        if (retry !== null) await waitFor(() => expect(retry).not.toHaveAttribute("aria-disabled"));
        return retry;
      },
      sent,
      user: userEvent.setup(),
    });
  } finally {
    unmount();
    narrow();
    writes.clear();
    sent.mockRestore();
    restoreReads();
  }
}

for (const surface of INBOX_RETRY_SURFACES) {
  const { doubt } = surface;
  if (surface.withoutKey !== undefined) continue;
  test(`a Retry in the Inbox refused before its key was read: ${surface.name}, A's row and the card drawn again still say that it may have been ${doubt.made}, and once a Retry is refused for good none of them offers another`, async () => {
    await withKeptRetry(surface, async ({ refuseWith, retryOf, sent, user }) => {
      const said = (words: string) =>
        `Dispatch has not confirmed ${doubt.what}: it may have been ${doubt.made}. Dispatch's last answer: "${words}".`;
      const refusals = [
        {
          offers: true,
          refusal: refusedBeforeKey,
          text: `${said("This attempt was forbidden")} With a Retry, it can be ${doubt.made} twice.`,
        },
        {
          offers: false,
          refusal: () => new ApiError(413, { code: "CAP_EXCEEDED", error: surface.words }),
          text: said(surface.words),
        },
      ];
      for (const [index, { offers, refusal, text }] of refusals.entries()) {
        refuseWith(refusal);
        const retry = await retryOf(screen.getByTestId("inbox-pane"));
        await user.click(retry as HTMLElement);
        await waitFor(() => expect(sent.mock.calls).toHaveLength(index + 2));
        await waitFor(() => expect(alertsSaying(refusal().message)).toHaveLength(1));

        await selectRow(user, RETRY_OTHER.id);
        expect(await within(shortRow(surface.a)).findByText(text)).toBeInTheDocument();
        await selectRow(user, surface.a);
        await expectShownAgainAsText(text, offers);
        const inPending = await retryOf(screen.getByTestId("pending-writes"));
        expect(inPending === null).toBe(!offers);
      }
    });
  });
}

const doubtOf = ({ doubt: { made, what } }: InboxRetrySurface) =>
  `Dispatch has not confirmed ${what}: it may have been ${made}.`;

test.each(
  INBOX_RETRY_SURFACES.flatMap((surface) =>
    (surface.withoutKey === undefined ? KEPT_ORDERS : ORDERS_WITHOUT_KEY).map((order) => ({
      ...order,
      ...surface,
    }))
  )
)(
  "$name kept over a reload says in the column what its row in Pending changes says, sent again by $order",
  async ({ order: _order, steps, ...surface }) => {
    await withKeptRetry(surface, async ({ client, retryOf, sent }) => {
      const place = () => screen.getByTestId("inbox-pane");
      await retryOf(place());
      await onFakeClock(() =>
        walkKeptRefusals({ client, doubt: doubtOf(surface), place, sent, steps })
      );
    });
  }
);

test.each([...INBOX_RETRY_SURFACES])(
  "$name whose first Retry goes from Pending changes while another row is selected says the refusal in its row and in the column drawn again",
  async (surface) => {
    await withKeptRetry(surface, async ({ refuseWith, retryOf, sent, user }) => {
      const said = `${doubtOf(surface)} Dispatch's last answer: "This attempt was forbidden".`;
      await retryOf(screen.getByTestId("inbox-pane"));
      await selectRow(user, RETRY_OTHER.id);
      refuseWith(refusedBeforeKey);
      await user.click((await retryOf(screen.getByTestId("pending-writes"))) as HTMLElement);
      await waitFor(() => expect(sent.mock.calls).toHaveLength(2));
      await waitFor(() => expect(shortRow(surface.a).textContent).toContain(said));
      await selectRow(user, surface.a);
      await retryOf(screen.getByTestId("inbox-pane"));
      expect(screen.getByTestId("inbox-pane").textContent).toContain(said);
      expect(alertsSaying(said)).toHaveLength(0);
    });
  }
);

test.each([...INBOX_RETRY_SURFACES])(
  "$name refused in the column and again from Pending changes while another row is selected says so in its row and in the column drawn again",
  async (surface) => {
    await withKeptRetry(surface, async ({ refuseWith, retryOf, sent, user }) => {
      const said = `${doubtOf(surface)} Dispatch's last answer: "This attempt was forbidden".`;
      refuseWith(refusedBeforeKey);
      await user.click((await retryOf(screen.getByTestId("inbox-pane"))) as HTMLElement);
      await waitFor(() => expect(alertsSaying(said)).toHaveLength(1));

      await selectRow(user, RETRY_OTHER.id);
      await user.click((await retryOf(screen.getByTestId("pending-writes"))) as HTMLElement);
      await waitFor(() => expect(sent.mock.calls).toHaveLength(3));
      await waitFor(() => expect(shortRow(surface.a).textContent).toContain(said));
      await selectRow(user, surface.a);
      await retryOf(screen.getByTestId("inbox-pane"));
      expect(screen.getByTestId("inbox-pane").textContent).toContain(said);
      expect(alertsSaying(said)).toHaveLength(0);
    });
  }
);

test("the Inbox's Approve, refused before its key was read and then for the form of The Spec from Pending changes, gives the findings after the doubt, with no Retry there nor in Pending changes", async () => {
  const surface = INBOX_RETRY_SURFACES.find(({ a }) => a === RETRY_APPROVAL.id);
  if (surface === undefined) throw new Error("no surface draws the approval request");
  await withKeptRetry(surface, async ({ refuseWith, retryOf, user }) => {
    const pane = screen.getByTestId("inbox-pane");
    refuseWith(refusedBeforeKey);
    await user.click((await retryOf(pane)) as HTMLElement);
    await waitFor(() => expect(alertsSaying("This attempt was forbidden")).toHaveLength(1));

    refuseWith(specFormRefusal);
    await user.click((await retryOf(screen.getByTestId("pending-writes"))) as HTMLElement);
    await waitFor(() => expect(alertsSaying(specFormRefusalBody.refusal)).toHaveLength(1));
    expect(await retryOf(screen.getByTestId("pending-writes"))).toBeNull();
    expect(alertsSaying("").map((alert) => alert.textContent)).toEqual([
      `Dispatch has not confirmed your approval: it may have been recorded. ${specFormRefusalBody.refusal}\nTo send these findings to the author, choose Send request for changes.`,
    ]);
    expect(within(pane).queryByRole("button", { name: "Retry" })).toBeNull();
  });
});

test("an Approve of the Inbox that is refused says so as an approval in its row, once another row is selected", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([...RETRY_APPROVAL_ROWS]);
  const restore = mockReviewColumnReads(RETRY_APPROVAL_ROWS, REVIEWED_TEXT);
  const refused = new ApiError(403, { code: "FORBIDDEN", error: "only a reviewer approves" });
  answerAskAnswers().mockImplementation(() => Promise.reject(refused));
  const { unmount } = renderInbox("/?group=none&item=ask-c");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const approve = await within(pane).findByRole("button", { name: "Approve" });
    await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled", "true"));
    await user.click(approve);
    expect(await within(pane).findByRole("alert")).toHaveTextContent("only a reviewer approves");
    const other = RETRY_APPROVAL_ROWS.find(({ id }) => id !== "ask-c")?.id ?? "";
    await selectRow(user, other);
    expect(within(shortRow("ask-c")).getByRole("alert").textContent).toBe(
      "only a reviewer approves"
    );
  } finally {
    unmount();
    narrow();
    restore();
    getInbox.mockRestore();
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
    await pickIn(
      user,
      () => within(pane).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
    );

    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    expect(address()).toBe("/?item=ask-b");

    await pickIn(
      user,
      () => within(screen.getByTestId("inbox-pane")).getByLabelText("Snooze CORE-2: Which format?"),
      "Tomorrow"
    );

    await waitFor(() => expect(address()).toBe("/"));
    expect(selectedIds()).toEqual([]);
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(headings()).toEqual(["Snoozed (2)"]);
  } finally {
    unmount();
    narrow();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("the head's search box shows its f hint, and f focuses it", async () => {
  const user = userEvent.setup();
  const rows = [inboxIssue("ask-a", "CORE-1", "Ship it?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    const box = screen.getByRole("searchbox", { name: "Search asks" });
    expect(box).toHaveAttribute("data-control", "search-box");
    expect(box).toHaveAttribute("placeholder", "Search");
    expect(box).toHaveAttribute("aria-keyshortcuts", "f");
    const wrapper = box.parentElement;
    if (wrapper === null) throw new Error("the search box is drawn in no wrapper");
    const hint = wrapper.querySelector("kbd");
    expect(hint).toHaveTextContent("f");
    expect(hint?.closest('[aria-hidden="true"]')).not.toBeNull();

    const head = box.closest<HTMLElement>("[data-inbox-head]");
    if (head === null) throw new Error("the search box is in no head");
    expect(within(head).getByRole("heading", { level: 1, name: "Inbox" })).toHaveClass("sr-only");
    const bar = box.closest<HTMLElement>('[data-control="control-row"]');
    if (bar === null || !head.contains(bar)) throw new Error("the search box is in no head's bar");
    const done = screen.getByRole("button", { name: "Done" });
    expect(bar.contains(done)).toBe(true);
    expect(wrapper.compareDocumentPosition(done) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(done).toHaveAttribute("aria-pressed", "false");
    expect(document.querySelectorAll("[data-inbox-header-line]")).toHaveLength(0);
    expect(document.querySelectorAll('[data-control="search-box"]')).toHaveLength(1);

    box.blur();
    expect(document.body).toHaveFocus();
    await user.keyboard("f");
    expect(box).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

function narrowToPhone(): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 390 });
  return () => window_.happyDOM.setViewport({ width: was });
}

test.each([
  ["on a phone", narrowToPhone],
  ["beside the reading pane", widenToReadingPane],
])(
  "%s, f puts the focus in the search box while the list stands after a refresh that got no answer",
  async (_layout, resize) => {
    const user = userEvent.setup();
    const width = resize();
    const rows = [inboxIssue("ask-a", "CORE-1", "Ship it?")];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const { unmount } = renderInbox("/", { client });
    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
      getInbox.mockRejectedValue(noAnswer());
      await act(() => client.refetchQueries({ queryKey: ["inbox"] }));
      await screen.findByText("Could not refresh your inbox. Showing what was last loaded.");
      expect(rowIds()).toEqual(["ask-a"]);

      await user.keyboard("f");
      const box = screen.queryByRole("searchbox", { name: "Search asks" });
      expect(box === null ? "no search box" : focusedName(box, "the search box")).toBe(
        "the search box"
      );
    } finally {
      unmount();
      client.clear();
      width();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each([
  ["before the Inbox's first answer", undefined],
  ["while Dispatch refuses the Inbox", refusal],
])("on a phone, f opens no search box %s", async (_when, ending) => {
  const user = userEvent.setup();
  const width = narrowToPhone();
  const rows = [inboxIssue("ask-a", "CORE-1", "Ship it?")];
  const answer = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockReturnValue(answer.promise);
  const getAsk = mockAskReads(rows);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { unmount } = renderInbox("/", { client });
  try {
    await screen.findByLabelText("Loading your inbox");
    if (ending !== undefined) {
      await act(async () => answer.resolve(rows));
      await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
      getInbox.mockRejectedValue(ending());
      await act(() => client.refetchQueries({ queryKey: ["inbox"] }));
      await screen.findByText("Could not load your inbox.");
    }

    await user.keyboard("f");
    expect(screen.queryByRole("searchbox", { name: "Search asks" })).toBeNull();

    getInbox.mockResolvedValue(rows);
    await act(async () => answer.resolve(rows));
    await act(() => client.refetchQueries({ queryKey: ["inbox"] }));
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    expect(screen.queryByRole("searchbox", { name: "Search asks" })).toBeNull();
  } finally {
    unmount();
    client.clear();
    width();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

async function renderPhoneInbox(): Promise<() => void> {
  const widthWas = narrowToPhone();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?", { urgency: "high" }),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=none");
  await screen.findByText("Which format?");
  await screen.findByRole("button", { name: "Inbox options" });
  return () => {
    unmount();
    widthWas();
    getAsk.mockRestore();
    getInbox.mockRestore();
  };
}

const LIBRARY_WAIT_MS = 1000;

test("New message is the last control in the phone bar and returns focus on close", async () => {
  const user = userEvent.setup();
  const restore = await renderPhoneInbox();
  try {
    const action = screen.getByRole("button", { name: "New message" });
    const bar = action.closest("[data-inbox-phone-bar]");
    expect(bar).not.toBeNull();
    if (!(bar instanceof HTMLElement)) throw new Error("New message is outside the phone bar");
    expect(within(bar).getAllByRole("button").at(-1)).toBe(action);
    expect(action).toHaveAttribute("aria-label", "New message");
    expect(action).not.toHaveTextContent("✎");
    expect(action.querySelector('svg[data-icon="pencil"]')).not.toBeNull();
    await user.click(action);
    expect(
      await screen.findByRole("dialog", { name: "New message" }, { timeout: LIBRARY_WAIT_MS })
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog", { name: "New message" })).not.toBeInTheDocument();
    await waitFor(() => expect(action).toHaveFocus());

    await user.click(screen.getByRole("button", { name: "Inbox search" }));
    const field = within(bar).getByRole("searchbox");
    await user.type(field, "n");
    expect(field).toHaveValue("n");
    expect(screen.queryByRole("dialog", { name: "New message" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Close search" }));
    await user.keyboard("n");
    expect(await screen.findByRole("dialog", { name: "New message" })).toBeInTheDocument();
  } finally {
    restore();
  }
});

test.each([
  {
    open: async (action: HTMLElement) => {
      act(() => action.click());
    },
    title:
      "a press that leaves New message unfocused, as Safari's does, still hands the focus back to it on close",
  },
  {
    open: async (action: HTMLElement, user: UserEvent) => {
      act(() => action.focus());
      await user.keyboard("{Enter}");
    },
    title: "New message opened from the keyboard hands the focus back to it on close",
  },
])("$title", async ({ open }) => {
  const user = userEvent.setup();
  const restore = await renderPhoneInbox();
  try {
    const action = screen.getByRole("button", { name: "New message" });
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    await open(action, user);
    expect(
      await screen.findByRole("dialog", { name: "New message" }, { timeout: LIBRARY_WAIT_MS })
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog", { name: "New message" })).not.toBeInTheDocument();
    await waitFor(() => expect(action).toHaveFocus());
    expect(screen.getByRole("button", { name: "New message" })).toBe(action);
  } finally {
    restore();
  }
});

function flowAboveList(): string[] {
  const first = document.querySelector("[data-inbox-row]");
  if (first === null) throw new Error("the list draws no row");
  const drawn: string[] = [];
  for (const element of document.body.querySelectorAll("*")) {
    if (element === first) break;
    if (first.contains(element) || element.contains(first)) continue;
    if (element.matches("[data-base-ui-focus-guard], span[aria-owns]")) continue;
    const marks = [...element.attributes]
      .filter((mark) => mark.name.startsWith("data-") || mark.name === "role")
      .map((mark) => `[${mark.name}=${mark.value}]`)
      .join("");
    drawn.push(`${element.tagName.toLowerCase()}${marks}`);
  }
  return drawn;
}

test("on a phone, Inbox options opens its panel over the list, and nothing above the first row moves it", async () => {
  const user = userEvent.setup();
  const done = await renderPhoneInbox();
  try {
    const options = screen.getByRole("button", { name: "Inbox options" });
    expect(screen.queryByRole("button", { name: "Filter" })).toBeNull();
    const before = flowAboveList();
    await user.click(options);
    const panel = screen.getByRole("dialog", { name: "Inbox options" });
    expect(options).toHaveAttribute("aria-expanded", "true");
    expect(options).toHaveAttribute("aria-controls", panel.id);
    expect(panel.closest("body > *")).not.toBe(options.closest("body > *"));
    expect(
      panel.compareDocumentPosition(shortRow("ask-a")) & Node.DOCUMENT_POSITION_PRECEDING
    ).toBe(Node.DOCUMENT_POSITION_PRECEDING);
    expect(flowAboveList()).toEqual(before);
    const doneControl = within(panel).getByRole("button", { name: "Done" });
    expect(doneControl).toHaveAttribute("aria-pressed", "false");
    const section = within(panel).getByRole("group", { name: "Inbox section" });
    expect(doneControl.compareDocumentPosition(section) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING
    );
    expect(within(section).getByRole("button", { name: "All" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    const blocked = await within(section).findByRole("button", {
      name: /^Blocked on you: 2 items/,
    });
    expect(blocked).toHaveTextContent("Blocked on you 2");
    expect(within(panel).queryByRole("button", { name: /^Filter(?: · \d+)?$/ })).toBeNull();
    expect(within(panel).queryByRole("button", { name: "View" })).toBeNull();
    expect(
      within(panel)
        .getAllByRole("group")
        .map(
          (group) =>
            group.getAttribute("aria-label") ??
            document.getElementById(group.getAttribute("aria-labelledby") ?? "")?.textContent
        )
    ).toEqual(["Inbox section", "Filter", "List", "Threads"]);
    expect(within(panel).getByRole("button", { name: "Filter by type" })).toBeTruthy();
    expect(within(panel).getByRole("button", { name: "Sort by" })).toBeTruthy();
  } finally {
    done();
  }
});

test("on a phone, Escape and a press outside close Inbox options' panel, and Escape hands the focus back to Inbox options", async () => {
  const user = userEvent.setup();
  const done = await renderPhoneInbox();
  try {
    const options = screen.getByRole("button", { name: "Inbox options" });
    await user.click(options);
    const panel = screen.getByRole("dialog", { name: "Inbox options" });
    expect(panel.contains(document.activeElement)).toBe(true);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Inbox options" })).toBeNull();
    expect(options).toHaveAttribute("aria-expanded", "false");
    expect(options).toHaveFocus();

    await user.click(options);
    expect(screen.getByRole("dialog", { name: "Inbox options" })).toBeTruthy();
    await user.click(within(shortRow("ask-a")).getByRole("checkbox"));
    expect(screen.queryByRole("dialog", { name: "Inbox options" })).toBeNull();
    expect(options).toHaveAttribute("aria-expanded", "false");
  } finally {
    done();
  }
});

test("on a phone, a Filter field opens in place in Inbox options: a pick keeps the sheet, and each Escape closes the innermost", async () => {
  const user = userEvent.setup();
  const done = await renderPhoneInbox();
  try {
    const options = screen.getByRole("button", { name: "Inbox options" });
    await user.click(options);
    const sheet = screen.getByRole("dialog", { name: "Inbox options" });
    const type = within(sheet).getByRole("button", { name: "Filter by type" });
    await user.click(type);
    const list = within(sheet).getByRole("listbox", { name: "Type options" });
    await user.click(within(list).getAllByRole("option")[0] as HTMLElement);
    expect(options).toHaveTextContent("1");
    expect(options).toHaveAttribute("aria-description", "1 active filter");
    expect(screen.getByRole("dialog", { name: "Inbox options" })).toBe(sheet);
    expect(within(sheet).getByRole("button", { name: "Clear filters" })).toBeTruthy();

    await user.keyboard("{Escape}");
    expect(within(sheet).queryByRole("listbox", { name: "Type options" })).toBeNull();
    expect(type).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "Inbox options" })).toBe(sheet);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Inbox options" })).toBeNull();
    expect(options).toHaveFocus();
  } finally {
    done();
  }
});

test("on a phone the reading strip holds no urgency label, and the question's card names its urgency", async () => {
  const user = userEvent.setup();
  const done = await renderPhoneInbox();
  try {
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    const strip = view.querySelector<HTMLElement>("[data-inbox-reading-bar]");
    if (strip === null) throw new Error("the opened item is missing its strip");
    expect(within(strip).getByRole("button", { name: "Back to the Inbox list" })).toBeTruthy();
    const card = await within(view).findByTestId("ask-ask-a");
    expect(card).toHaveAttribute("aria-label", "Urgency: High");
    expect(within(strip).queryByText("HIGH")).toBeNull();
  } finally {
    done();
  }
});

test("on a phone Mark all read is an Inbox options action, not another menu", async () => {
  const user = userEvent.setup();
  const widthWas = narrowToPhone();
  const reads = listThreads(1);
  const { unmount } = renderInbox("/?group=none");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1"]));
    expect(screen.queryByRole("button", { name: "Mark all read" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Inbox options" }));
    const options = screen.getByRole("dialog", { name: "Inbox options" });
    expect(within(options).getByRole("button", { name: "Mark all read" })).toBeTruthy();
    expect(within(options).queryByRole("button", { name: "More" })).toBeNull();
  } finally {
    unmount();
    reads();
    widthWas();
  }
});

function focusPlace(): string {
  const focused = document.activeElement;
  if (!(focused instanceof HTMLElement) || focused === document.body) return "the body";
  const row = focused.closest<HTMLElement>("[data-inbox-row]")?.dataset.inboxRow;
  const what = focused.matches("[data-inbox-row]")
    ? "the row"
    : focused.matches('[role="checkbox"]')
      ? "the mark"
      : (focused.getAttribute("aria-label") ?? focused.tagName);
  return row === undefined ? what : `${what} of ${row}`;
}

async function snoozeMarkedCardsOnAPhone(
  whileOut: (user: UserEvent, heldSnooze: HTMLElement) => Promise<void>
): Promise<string> {
  const user = userEvent.setup();
  const widthWas = narrowToPhone();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
    inboxIssue("ask-d", "CORE-4", "Which date?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landing.promise;
    served = served.map((each) => (each.id === id ? { ...each, snoozed_until: until } : each));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?group=waiting-on", { pane: false });
  try {
    await screen.findByText("Which date?");
    await user.click(markOf("ask-c"));
    await user.click(markOf("ask-b"));
    await screen.findByText("2 selected");
    await pickIn(user, () => screen.getByLabelText("Snooze selected asks"), "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
    expect(drawnSnooze("ask-b", "CORE-2: Which format?")).toBe("Snooze held");
    await whileOut(user, within(rowOf("ask-b")).getByLabelText("Snooze CORE-2: Which format?"));
    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-d"]));
    expect(screen.queryByRole("toolbar", { name: "Selected rows" })).not.toBeInTheDocument();
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    return focusPlace();
  } finally {
    unmount();
    disarm();
    widthWas();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
}

test("on a phone, a second press on a marked card's held Snooze while the bar's Snooze is out lands where the pick alone lands", async () => {
  const landed: Record<string, string> = {};
  landed["no second press"] = await snoozeMarkedCardsOnAPhone(async () => undefined);
  landed["a double click on the held Snooze"] = await snoozeMarkedCardsOnAPhone((user, held) =>
    user.dblClick(held)
  );
  landed["a click on the held Snooze, then Enter"] = await snoozeMarkedCardsOnAPhone(
    async (user, held) => {
      await user.click(held);
      await user.keyboard("{Enter}");
    }
  );
  expect(landed).toEqual({
    "a click on the held Snooze, then Enter": "the row of ask-d",
    "a double click on the held Snooze": "the row of ask-d",
    "no second press": "the row of ask-d",
  });
});

test("on a phone, another row's own Dismiss pressed while the bar's Snooze is out ends the bar's press", async () => {
  const user = userEvent.setup();
  const widthWas = narrowToPhone();
  const asks = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  const reads = listThreads(1, asks);
  const landing = Promise.withResolvers<void>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (_id, { snoozed_until: until }) => {
    await landing.promise;
    return { snoozed_until: until };
  });
  const dismissed = Promise.withResolvers<{ dismissed: number }>();
  answerInboxDismisses().mockReturnValue(dismissed.promise);
  const { unmount } = renderInbox("/?group=none", { pane: false });
  try {
    await waitFor(() => expect(rowIds()).toHaveLength(4));
    await user.click(markOf("ask-c"));
    await user.click(markOf("ask-b"));
    await screen.findByText("2 selected");
    const bar = screen.getByRole("toolbar", { name: "Selected rows" });
    await pickIn(user, () => screen.getByLabelText("Snooze selected asks"), "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
    const whileOut = pressMadeIn(bar);
    const thread = rowIds().find((id) => !id.startsWith("ask-")) ?? "";
    const dismiss = document.querySelector<HTMLElement>(`[data-inbox-dismiss="${thread}"]`);
    if (dismiss === null) throw new Error(`${thread} Dismiss missing`);
    await user.click(dismiss);
    expect({ afterTheDismiss: pressMadeIn(bar), whileOut }).toEqual({
      afterTheDismiss: false,
      whileOut: true,
    });
  } finally {
    await act(async () => {
      landing.resolve();
      dismissed.resolve({ dismissed: 1 });
    });
    unmount();
    disarm();
    widthWas();
    reads();
    snoozeAsk.mockRestore();
  }
});

describe("selection bar line pointer focus and Inbox keymap", () => {
  test("j, k, h, ? and Escape answer with focus on the Inbox selection bar's line after a pointer press", async () => {
    const user = userEvent.setup();
    const asks = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
      inboxIssue("ask-c", "CORE-3", "Which owner?"),
    ];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(asks);
    const getAsk = mockAskReads(asks);
    let helpOpened = 0;
    const unregisterHelp = appKeymap.register("global", [
      {
        effect: "moves nothing",
        id: "help",
        keys: "?",
        label: "Keyboard shortcuts",
        run: () => (helpOpened += 1),
      },
    ]);
    const restoreViewport = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
    const { unmount } = renderInbox("/?group=none");
    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
      await user.click(markOf("ask-b"));
      await screen.findByText("1 selected");
      const bar = screen.getByRole("toolbar", { name: "Selected rows" });
      const line = within(bar).getByRole("button", { name: "Clear selection" }).parentElement;
      if (line === null) throw new Error("the selection bar draws no line around its actions");
      expect(line.getAttribute("tabindex")).toBe("-1");
      const focusLineByPointer = () => {
        act(() => {
          line.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
          line.focus();
          line.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
          line.click();
        });
        expect(document.activeElement === line).toBe(true);
      };

      focusLineByPointer();
      await user.keyboard("j");
      expect(shortRow("ask-a")).toHaveFocus();

      focusLineByPointer();
      await user.keyboard("k");
      expect(shortRow("ask-c")).toHaveFocus();

      focusLineByPointer();
      await user.keyboard("h");
      expect(screen.getByLabelText("Snooze selected asks")).toHaveFocus();

      focusLineByPointer();
      await user.keyboard("?");
      expect(helpOpened).toBe(1);

      focusLineByPointer();
      await user.keyboard("{Escape}");
      await waitFor(() =>
        expect(screen.queryByRole("toolbar", { name: "Selected rows" })).not.toBeInTheDocument()
      );
      await waitFor(() => expect(markOf("ask-b")).toHaveFocus());
    } finally {
      unregisterHelp();
      unmount();
      restoreViewport();
      disarm();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  });
});

function blurOnRemoval(): () => void {
  const remove = Node.prototype.removeChild;
  const removal = spyOn(Node.prototype, "removeChild").mockImplementation(function <T extends Node>(
    this: Node,
    child: T
  ): T {
    const focused = document.activeElement;
    if (focused instanceof HTMLElement && child.contains(focused)) focused.blur();
    return remove.call(this, child) as T;
  });
  return () => removal.mockRestore();
}

function metaKeyDown(target: Element, key: string, code: string): void {
  act(() => {
    target.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, code: "MetaLeft", key: "Meta", metaKey: true })
    );
    target.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, code, key, metaKey: true }));
  });
}

async function pressFor100ms(
  target: Element,
  focus: HTMLElement | null,
  end: "pointercancel" | "pointerup"
): Promise<void> {
  pressDown(target, focus);
  await act(() => Bun.sleep(100));
  act(() => {
    target.dispatchEvent(new PointerEvent(end, { bubbles: true }));
    if (end === "pointerup" && target instanceof HTMLElement) target.click();
  });
}

interface PressedRows {
  readonly before: string;
  readonly last: string;
  readonly next: string;
  readonly other: string;
}

interface HeldPress extends PressedRows {
  readonly letGo: () => Promise<void>;
}

interface OwedPress extends HeldPress {
  readonly focused: readonly FocusMove[];
  readonly scrolled: () => readonly string[];
}

type InboxReader = (user: UserEvent, held: HeldPress) => Promise<void>;

const LIST_WIDTHS = [
  ["the Inbox list", false],
  ["the Inbox list beside the reading column", true],
] as const;

for (const [host, column] of LIST_WIDTHS) {
  describe(`the selection bar's hand-off over ${host}, by each rule and each kind of the reader's act`, () => {
    const restores: (() => unknown)[] = [];
    afterEach(async () => {
      for (const restore of restores.splice(0).reverse()) await restore();
      disarm();
    });

    async function owedDismiss(
      user: UserEvent,
      scrollY = 0,
      page: Parameters<typeof renderInbox>[1] = {}
    ): Promise<OwedPress> {
      if (column) restores.push(widenToReadingPane());
      restores.push(listThreads(12));
      const settle = Promise.withResolvers<{ dismissed: number }>();
      answerInboxDismisses().mockReturnValue(settle.promise);
      restores.push(() =>
        act(async () => {
          settle.resolve({ dismissed: 2 });
        })
      );
      restores.push(layRowsDown(scrollY));
      const moves = watchMoves();
      restores.push(moves.restore);
      const { queryClient, unmount } = renderInbox("/?group=none", page);
      restores.push(unmount);
      await waitFor(() => expect(rowIds()).toHaveLength(12));
      if (column) {
        await waitFor(() => expect(document.querySelector("[data-inbox-selected]")).not.toBeNull());
        act(() => window.scrollBy(0, scrollY - window.scrollY));
      }
      const [before = "", last = "", other = "", next = ""] = rowIds().slice(1, 5);
      await user.click(markOf(other));
      await user.click(markOf(last));
      await screen.findByText("2 selected");
      const apply = Promise.withResolvers<void>();
      const cancel = spyOn(queryClient, "cancelQueries").mockReturnValue(apply.promise);
      restores.push(() => cancel.mockRestore());
      const scrolledBefore = moves.scrolled.length;
      await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
      expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
      await waitFor(() => expect(document.activeElement).not.toBe(document.body));
      let released = false;
      const letGo = async () => {
        if (released) return;
        released = true;
        cancel.mockRestore();
        await act(async () => {
          apply.resolve();
          await apply.promise;
        });
        await waitFor(() => expect(rowIds()).not.toContain(last));
      };
      const scrolled = () => moves.scrolled.slice(scrolledBefore).map(focusedInboxRowOf);
      return { before, focused: moves.focused, last, letGo, next, other, scrolled };
    }

    async function heldSnooze(user: UserEvent): Promise<HeldPress> {
      if (column) restores.push(widenToReadingPane());
      const rows = Array.from({ length: 12 }, (_, index) =>
        inboxIssue(`ask-${index + 1}`, `CORE-${index + 1}`, `Question ${index + 1}?`)
      );
      let served: InboxRow[] = rows;
      const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
      const landing = Promise.withResolvers<void>();
      const snoozeAsk = answerAskSnoozes().mockImplementation(
        async (id, { snoozed_until: until }) => {
          await landing.promise;
          served = served.map((each) =>
            each.id === id ? { ...each, snoozed_until: until } : each
          );
          return { snoozed_until: until };
        }
      );
      const getAsk = mockAskReads(rows);
      const getIssue = mockIssueReads();
      restores.push(() => {
        getAsk.mockRestore();
        getInbox.mockRestore();
        getIssue.mockRestore();
        snoozeAsk.mockRestore();
      });
      restores.push(layRowsDown(0));
      const { unmount } = renderInbox("/?group=none");
      restores.push(unmount);
      await waitFor(() => expect(rowIds()).toHaveLength(12));
      const [before = "", last = "", other = "", next = ""] = rowIds().slice(1, 5);
      await user.click(markOf(other));
      await user.click(markOf(last));
      await screen.findByText("2 selected");
      await pickIn(user, () => screen.getByLabelText("Snooze selected asks"), "Tomorrow");
      await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(2));
      await screen.findByText("Snoozing 2…");
      let released = false;
      const letGo = async () => {
        if (released) return;
        released = true;
        await act(async () => {
          landing.resolve();
          await landing.promise;
        });
        await waitFor(() => expect(rowIds()).not.toContain(last));
      };
      return { before, last, letGo, next, other };
    }

    async function landsOn(id: string): Promise<void> {
      await waitFor(() => expect(focusPlace()).toBe(`the row of ${id}`));
      await afterFrameAndTasks();
      expect(focusPlace()).toBe(`the row of ${id}`);
    }

    test("Owed: the bar gone while its rows are drawn parks the focus on the mark of the row marked last, with no scroll", async () => {
      const user = userEvent.setup();
      const held = await owedDismiss(user);
      const parkedOn = held.focused.at(-1);
      expect(
        parkedOn && `${focusedInboxRowOf(parkedOn.target)} ${JSON.stringify(parkedOn.options)}`
      ).toBe(`${held.last} {"preventScroll":true}`);
      expect(parkedOn?.target === markOf(held.last)).toBe(true);
      const from = held.focused.length;
      await afterFrameAndTasks();
      expect(focusPlace()).toBe(`the mark of ${held.last}`);
      expect(held.focused.length).toBe(from);
      expect(held.scrolled()).toEqual([]);
      expect(window.scrollY).toBe(0);
    });

    test("Owed: with the mark of the row marked last scrolled out of sight, the bar's going parks the focus on the list's own stop, with no scroll", async () => {
      const user = userEvent.setup();
      const held = await owedDismiss(user, 4 * LAID_ROW_PX);
      const stop = screen.getByTestId("inbox-list");
      await waitFor(() => expect(stop).toHaveFocus());
      const parkedOn = held.focused.at(-1);
      expect(parkedOn?.target === stop).toBe(true);
      expect(parkedOn?.options).toEqual({ preventScroll: true });
      expect(held.scrolled()).toEqual([]);
      expect(window.scrollY).toBe(4 * LAID_ROW_PX);
    });

    test("Owed: a read Dispatch refuses while the focus is parked on the mark of the row marked last hands it to the error's place", async () => {
      const user = userEvent.setup();
      const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
      const held = await owedDismiss(user, 0, { client, main: true });
      expect(focusPlace()).toBe(`the mark of ${held.last}`);
      spyOn(api, "getInbox").mockRejectedValue(refusal());
      await act(async () => {
        await client.refetchQueries({ queryKey: ["inbox"] });
      });
      await screen.findByText("Could not load your inbox.");
      await afterFrameAndTasks();
      expectReplaced("Could not load your inbox.");
    });

    test("Owed: once the reader has scrolled the parked mark out of sight, its row's going hands the focus to the list's own stop before the landing, and the row they scrolled to stays at its place", async () => {
      const user = userEvent.setup();
      const held = await owedDismiss(user);
      const stop = screen.getByTestId("inbox-list");
      const mark = markOf(held.last);
      expect(focusPlace()).toBe(`the mark of ${held.last}`);
      act(() => {
        mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
        window.scrollBy(0, 4 * LAID_ROW_PX);
      });
      await act(afterTask);
      await afterFrameAndTasks();
      expect(focusPlace()).toBe(`the mark of ${held.last}`);
      expect(outOfSight(mark)).toBe(true);
      expect(shortRow(held.next).getBoundingClientRect().top).toBe(0);
      const from = held.focused.length;
      await held.letGo();
      await landsOn(held.next);
      const moves = held.focused.slice(from).map(({ options, target }) => {
        const to = target === stop ? "the stop" : focusedInboxRowOf(target);
        return `${to} ${JSON.stringify(options)}`;
      });
      expect(moves).toEqual([
        'the stop {"preventScroll":true}',
        `${held.next} {"preventScroll":true}`,
      ]);
      expect(shortRow(held.next).getBoundingClientRect().top).toBe(0);
    });

    test("Landed: once the two rows have gone, the focus lands once on the row after them, with no scroll", async () => {
      const user = userEvent.setup();
      const held = await owedDismiss(user);
      const from = held.focused.length;
      await held.letGo();
      await landsOn(held.next);
      expect(
        held.focused
          .slice(from)
          .map((move) => `${focusedInboxRowOf(move.target)} ${JSON.stringify(move.options)}`)
      ).toEqual([`${held.next} {"preventScroll":true}`]);
      expect(held.scrolled()).toEqual([]);
      expect(window.scrollY).toBe(0);
    });

    test("Handed on: the page's own move of the focus to the mark of a row that stays, while the landing is owed, ends it unmade", async () => {
      const user = userEvent.setup();
      const held = await owedDismiss(user);
      act(() => markOf(held.before).focus());
      await held.letGo();
      await afterFrameAndTasks();
      expect(focusPlace()).toBe(`the mark of ${held.before}`);
    });

    const remembered: readonly (readonly [string, InboxReader])[] = [
      [
        "Space on the mark of the row marked last, a key with its own keyup, which unticks it",
        async (user, held) => {
          act(() => markOf(held.last).focus());
          await user.keyboard(" ");
          expect(markOf(held.last)).not.toBeChecked();
        },
      ],
      [
        "⌘C on the mark of the row marked last, whose keyup never comes",
        async (_user, held) => {
          act(() => markOf(held.last).focus());
          metaKeyDown(markOf(held.last), "c", "KeyC");
          await act(afterTask);
        },
      ],
      [
        "a press held 100 ms on the mark of the row marked last, whose click unticks it",
        async (_user, held) => {
          const mark = markOf(held.last);
          await pressFor100ms(mark, mark, "pointerup");
          expect(mark).not.toBeChecked();
        },
      ],
      [
        "a press on the mark of the row marked last that the engine cancels",
        async (_user, held) => {
          const mark = markOf(held.last);
          await pressFor100ms(mark, mark, "pointercancel");
        },
      ],
      [
        "a wheel over the focused mark of the row marked last",
        async (_user, held) => {
          const mark = markOf(held.last);
          act(() => mark.focus());
          act(() => {
            mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
          });
          await act(afterTask);
        },
      ],
      [
        "the focused mark of the row marked last taken out of the page with the engine's focusout (Chromium, WebKit)",
        async (_user, held) => {
          act(() => markOf(held.last).focus());
          restores.push(blurOnRemoval());
        },
      ],
      [
        "the focused mark of the row marked last taken out of the page with no focusout (Firefox)",
        async (_user, held) => {
          act(() => markOf(held.last).focus());
        },
      ],
      [
        "a window blur with the focus on the mark of the row marked last",
        async (_user, held) => {
          act(() => markOf(held.last).focus());
          act(() => {
            window.dispatchEvent(new Event("blur"));
          });
        },
      ],
    ];
    for (const [what, reader] of remembered) {
      test(`Remembered: ${what} while the bar is up is remembered, and the bar's going with that row owes the landing at the marked rows' place`, async () => {
        const user = userEvent.setup();
        const held = await heldSnooze(user);
        await reader(user, held);
        expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();
        await held.letGo();
        expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
        await landsOn(held.next);
      });
    }
  });
}

function focusedInboxRowOf(element: Element): string {
  return (
    element.closest<HTMLElement>("[data-inbox-row]")?.dataset.inboxRow ??
    element.getAttribute("aria-label") ??
    element.tagName
  );
}

describe("the approval mark", () => {
  const approved: ApprovalGateLine = {
    approval: { carries_version: null, latest_version: 1, state: "approved", version: 1 },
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
      mockCommentThreadReads([]),
    ];
    return () => {
      for (const read of reads) read.mockRestore();
    };
  }

  function marksOf(id: string): string[] {
    return [
      ...shortRow(id).querySelectorAll("[data-inbox-approval], [data-inbox-approval-state]"),
    ].map((mark) => mark.textContent ?? "");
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
        approval: {
          carries_version: null,
          latest_version: 1,
          state: "awaiting",
          waiting_on: "human",
        },
        artifact_id: "artifact-9",
        step: "thresholds",
      },
      approved,
    ]);
    const width = movableReadingPaneWidth(1440);
    try {
      const short = renderInbox("/", { pane: true });
      try {
        await waitFor(() => expect(rowIds()).toEqual(expect.arrayContaining(rows)));
        expect(rows.map(marksOf)).toEqual([["Awaiting approval"], ["Awaiting approval"]]);
      } finally {
        short.unmount();
      }
      const cards = renderInbox("/", { pane: false });
      try {
        await waitFor(() => expect(rowIds()).toEqual(expect.arrayContaining(rows)));
        expect(rows.map(marksOf)).toEqual([
          ["Awaiting approval", "Approved v1"],
          ["Awaiting approval", "Approved v1"],
        ]);
        for (const id of rows) {
          const line = shortRow(id).querySelector('[data-inbox-approval-line="thresholds"]');
          expect(line?.textContent, id).toBe("Awaiting approval");
        }
      } finally {
        cards.unmount();
      }
    } finally {
      width.restore();
      restore();
    }
  });

  test("an issue read with no gate field leaves the issue page's one chip", async () => {
    const spec: Artifact = {
      ...specArtifact,
      approval: {
        carries_version: null,
        latest_version: 1,
        state: "awaiting",
        waiting_on: "human",
      },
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
    client.setQueryData(projectsQuery().queryKey, projects);
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <MarginProvider>
            <IssueHeader
              documentArtifact={spec}
              documentPageVersion={undefined}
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

test("from the split width the page draws its search box while the Inbox loads, and the box keeps the reader's words and focus once the list lands", async () => {
  const user = userEvent.setup();
  const restore = widenToReadingPane();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const held = Promise.withResolvers<InboxRow[]>();
  const getInbox = spyOn(api, "getInbox").mockImplementation(() => held.promise);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();
  try {
    const box = await screen.findByRole("searchbox", { name: "Search asks" });
    expect(screen.queryByTestId("inbox-list")).toBeNull();
    await user.click(box);
    await user.keyboard("approach");
    await act(async () => {
      held.resolve(rows);
    });
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    const after = screen.getByRole("searchbox", { name: "Search asks" });
    expect(after).toBe(box);
    expect(after).toHaveFocus();
    expect(after).toHaveValue("approach");
  } finally {
    unmount();
    restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test.each([
  { headed: ["P1 (1)", "P2 (1)"], width: 1024 },
  { headed: ["P1 (1)", "P2 (1)"], width: 1279 },
  { headed: ["P1 (1)", "P2 (1)"], width: 1280 },
])("beside the column at $width px the bands' headings read $headed", async ({ headed, width }) => {
  const restoreViewport = setInboxViewport({ width });
  const rows = [
    inboxIssue("ask-p1", "CORE-1", "Ship it at P1?", { priority: 1 }),
    inboxIssue("ask-p2", "CORE-2", "Which format?", { priority: 2 }),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const { unmount } = renderInbox("/?priority=P1,P2");
  try {
    await within(await screen.findByTestId("inbox-list")).findByText("Ship it at P1?");
    expect(rowIds()).toEqual(["ask-p1", "ask-p2"]);
    expect(
      within(screen.getByTestId("inbox-list"))
        .queryAllByRole("heading", { level: 2 })
        .map((heading) => heading.textContent)
    ).toEqual([...headed]);
  } finally {
    unmount();
    restoreViewport();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});
