import { afterEach, beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter, useLocation } from "react-router-dom";

import { ApiError, api } from "../api/client";
import type { Agent, InboxRow, IssueDetails, UserAgentState } from "../api/types";
import { AuthGate } from "../app";
import { jump, onFakeClock } from "./fake-clock";
import { answerRequests } from "./network";
import { decisionsAndReadMarkHandlers } from "./proof-document";
import { answerAgentStates } from "./send-answers";
// The issue page is a lazy route of the app, and the live view's page and the margin lazy parts
// of the shell (`MountedLiveViews.tsx`, `MarginColumn.tsx`, which mounts the margin on every
// route). A module's first compile is not what a wait is for, and a load a row starts and ends
// before lands in a later row as React's report of a suspended resource outside `act`. So the
// three modules are loaded here, with the test file, and no row starts or waits for that load.
import "../features/agent-view/AgentConversationPage";
import "../features/issue-page/IssuePage";
import "../features/margin/Margin";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { COMPACT_VIEWPORT_QUERY } from "../features/shell/useDialog";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue: IssueDetails = {
  route_status: null,
  route_holder: null,
  route_status_reason: null,
  holder_state: null,
  last_seen: null,
  takeable_at: null,
  advances: [],
  advances_revision: 0,
  artifacts: [
    {
      created_at: "2026-09-10T00:00:00Z",
      created_by: { id: "alice", kind: "user" },
      id: "artifact-1",
      issue_key: "CORE-1",
      project: "CORE",
      kind: "doc",
      name: "Spec",
      primary: true,
      ref_key: "CORE-1/spec",
      session_id: null,
      slug: "spec",
      versions: [],
    },
  ],
  children: [],
  closed_at: null,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  design_gates: [],
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 0,
  number: 1,
  open_asks: [],
  progress: { tasks: null, children: null },
  parent: null,
  blocked_by: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  decisions_artifact_id: "",
  plan_artifact_id: "",
  primary_artifact_id: "artifact-1",
  verification_artifact_id: "",
  project: "CORE",
  referenced_by_count: 0,
  route: null,
  repo: null,
  resolved_repo: null,
  status: "todo",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  rank: "U",
  title: "Responsive shell",
  updated_at: "2026-09-10T00:00:00Z",
};

const originalApi = {
  getAsk: api.getAsk,
  getCredentialPending: api.getCredentialPending,
  getInbox: api.getInbox,
  getIssue: api.getIssue,
  getIssueSubscribers: api.getIssueSubscribers,
  getMyAgentState: api.getMyAgentState,
  getMyState: api.getMyState,
  listAgentMessages: api.listAgentMessages,
  listAgents: api.listAgents,
  listComments: api.listComments,
  listIssueAsks: api.listIssueAsks,
  listIssues: api.listIssues,
  listMyReplies: api.listMyReplies,
  listProjectArchitectureSources: api.listProjectArchitectureSources,
  listProjects: api.listProjects,
  whoAmI: api.whoAmI,
};
const originalMatchMedia = window.matchMedia;

function setViewport(width: number): void {
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query === COMPACT_VIEWPORT_QUERY && width < 1280,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
}

// Where this browser keeps alice's choice of the new issue page (`features/issue-page/choice.ts`).
const NEW_PAGE_KEY = "dispatch.issue.page:alice";

/** The address the shell is at, written where a row can read it (a `MemoryRouter` has no URL bar). */
function LocationProbe() {
  const location = useLocation();
  return <output data-testid="location">{`${location.pathname}${location.search}`}</output>;
}

function renderShellAt(
  width: number,
  inbox: InboxRow[] = [],
  unreadThreads = 0,
  listedAgents: Agent[] = [],
  at = "/issues/CORE-1/children"
): QueryClient {
  setViewport(width);
  api.whoAmI = async () => ({ event_head: "0", kind: "user", login: "alice" });
  api.listMyReplies = async (query) => ({
    as_of: "2026-10-12T00:00:00Z",
    limit: query.limit ?? 0,
    offset: 0,
    rows: [],
    total: unreadThreads,
  });
  // No secrets broker, which is a credential list that answered: the shell's one Inbox number
  // is drawn only once every read it adds up has answered (`useInboxCount`).
  api.getCredentialPending = async () => null;
  api.listIssues = async () => [
    {
      advances: [],
      advances_revision: 0,
      route: null,
      repo: null,
      resolved_repo: null,
      due_date: null,
      route_status: null,
      route_holder: null,
      route_status_reason: null,
      key: issue.key,
      open_asks: 0,
      progress: { tasks: null, children: null },
      last_seq: 0,
      labels: [],
      parent: issue.parent,
      blocked_by: issue.blocked_by,
      primary_artifact_id: issue.primary_artifact_id,
      assignee: issue.assignee,
      claim: null,
      components: issue.components,
      status: issue.status,
      priority: issue.priority,
      priority_from: issue.priority_from,
      resolved_priority: issue.resolved_priority,
      rank: issue.rank,
      title: issue.title,
      updated_at: issue.updated_at,
      closed_at: issue.closed_at,
      created_by: issue.created_by,
      created_at: issue.created_at,
    },
  ];
  api.getMyState = async () => ({
    "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
  });
  api.getIssue = async () => issue;
  api.getInbox = async () => inbox;
  api.listProjects = async () => [
    {
      created_at: "2026-09-10T00:00:00Z",
      key: "CORE",
      name: "Core",
      open_asks: 0,
      gated_steps: [],
      proven_sessions: false,
    },
  ];
  api.listIssueAsks = async () => [];
  api.listComments = async () => [];
  api.listAgents = async () => listedAgents;
  // The issue page under the shell reads these of its own; no test here asserts them.
  api.getIssueSubscribers = async () => [];
  api.listProjectArchitectureSources = async () => [];
  // Each ask card refreshes its own thread; the row the Inbox listed carries the one Dispatch
  // would answer with.
  api.getAsk = async (id) => {
    const row = inbox.find((ask) => ask.id === id);
    if (row === undefined) {
      throw new Error(`the Inbox lists no ask ${id}`);
    }
    const { thread, ...ask } = row;
    return { ...thread, ask };
  };

  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[at]}>
        <AuthGate />
        <LocationProbe />
      </MemoryRouter>
    </QueryClientProvider>
  );
  return queryClient;
}

afterEach(() => {
  cleanup();
  Object.assign(api, originalApi);
  window.matchMedia = originalMatchMedia;
  window.localStorage.removeItem(NEW_PAGE_KEY);
  window.sessionStorage.removeItem("dispatch.agents.open:alice");
});

test("tablet uses the drawer and bottom-sheet controls instead of hidden desktop landmarks", async () => {
  renderShellAt(800);

  await waitFor(() =>
    expect(screen.queryByRole("button", { name: "Open navigation" })).not.toBeNull()
  );
  // The margin's own code is fetched after the first paint (`features/margin/MarginColumn.tsx`),
  // so its control arrives on a later frame than the shell's.
  await waitFor(() =>
    expect(screen.queryByRole("button", { name: /Open review panel/ })).not.toBeNull()
  );
  expect(screen.queryByRole("navigation", { name: "Issues" })).not.toBeInTheDocument();
  expect(screen.queryByRole("complementary", { name: "Review margin" })).not.toBeInTheDocument();
});

test("desktop exposes the persistent sidebar navigation and review margin", async () => {
  renderShellAt(1280);

  await waitFor(() =>
    expect(screen.queryByRole("navigation", { name: "Navigation" })).not.toBeNull()
  );
  // As above: the margin lands once its chunk has.
  await waitFor(() =>
    expect(screen.queryByRole("complementary", { name: "Review margin" })).not.toBeNull()
  );
  expect(screen.queryByRole("button", { name: "Open navigation" })).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: /Open review panel/ })).not.toBeInTheDocument();
});
test("compact top bar shows only asks waiting on the viewer", async () => {
  renderShellAt(800, [
    {
      anchor: null,
      answer: null,
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: { id: "session-1", kind: "session" },
      block_id: null,
      created_at: "2026-09-10T00:00:00Z",
      edited_at: null,
      id: "ask-waiting",
      // The badge counts the questions waiting on the reader, which is what the server answers
      // in `waiting_on_person`; the shell signs in as `alice`.
      issue: { assignee: "alice", key: "CORE-1", title: "Responsive shell" },
      issue_key: "CORE-1",
      last_reply: null,
      waiting_on_person: "alice",
      kind: "question",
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
      priority: null,
      priority_from: null,
      resolved_priority: null,
      snoozed_until: null,
      question: "Choose a direction",
      state: "open",
      waiting_on: "human",
      urgency: "med",
    },
    {
      anchor: null,
      answer: null,
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: { id: "session-2", kind: "session" },
      block_id: null,
      created_at: "2026-09-10T00:00:00Z",
      edited_at: null,
      id: "ask-answered",
      issue_key: "CORE-1",
      kind: "question",
      last_reply: { author: { id: "alice", kind: "user" }, created_at: "2026-09-10T01:00:00Z" },
      multiple: false,
      opened_event_id: 2,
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
      priority: null,
      priority_from: null,
      resolved_priority: null,
      snoozed_until: null,
      question: "Clarify this",
      state: "open",
      waiting_on: "agent",
      urgency: "med",
    },
  ]);

  // One number now: the asks waiting on the reader and the threads they have not read.
  expect(await screen.findByText("Inbox 1")).not.toBeNull();
});

test("the compact header's one Inbox link counts the unread threads too and opens the Inbox", async () => {
  api.getMyAgentState = async () => ({ planner: { unread_replies: 1 } });
  renderShellAt(800, [], 2);

  const inbox = await screen.findByRole("link", { name: "Inbox 2" });
  expect(inbox).toHaveAttribute("href", "/");
  const agents = screen.getByRole("link", { name: "New reply 1" });
  expect(inbox.nextElementSibling).toBe(agents);
});

test("the compact header's Inbox link is plain while nothing waits and nothing is unread", async () => {
  renderShellAt(800, [], 0);

  await waitFor(() =>
    expect(screen.queryByRole("button", { name: "Open navigation" })).not.toBeNull()
  );
  expect(screen.getByRole("link", { name: "Inbox" })).toHaveAttribute("href", "/");
  expect(screen.queryByRole("link", { name: /^Replies/ })).not.toBeInTheDocument();
});

/** A session Dispatch lists, for the rail's pinned rows. */
function agent(sessionId: string, title: string): Agent {
  return {
    capabilities: ["aside"],
    dir: "/workspaces/legion",
    host: "build-host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "build-host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "running",
    title,
  };
}

const PINS_KEY = "dispatch.agents.pinned:alice";

// The pins were this browser's until INFRA-812 made them the person's. The shell writes each id
// the old key holds as a pin and removes the key, so the person's pins survive the change
// without being pinned again by hand, and each browser migrates only its own list.
//
// One write at a time, in the order the key kept them: Dispatch stamps each pin as it arrives
// and `pinned_at` is the order the rail draws. The key holds every id until the last of them
// has landed, so nothing in between - a reload, a build rolled back - loses a pin that was
// never written.
test("the shell writes the browser's old pins one at a time and forgets the key once they land", async () => {
  const planner = Promise.withResolvers<UserAgentState>();
  const putAgentState = answerAgentStates().mockImplementation(async (session) =>
    session === "planner-session"
      ? planner.promise
      : { pinned_at: "2026-09-14T12:00:01Z", unread_replies: 0 }
  );
  window.localStorage.setItem(PINS_KEY, JSON.stringify(["planner-session", "reviewer-session"]));
  api.getMyAgentState = async () => ({});

  try {
    renderShellAt(1280);
    // The first id is out on its own, and the key still holds both: nothing has landed yet.
    await waitFor(() => expect(putAgentState).toHaveBeenCalledTimes(1));
    expect(putAgentState.mock.calls[0]?.[0]).toBe("planner-session");
    expect(window.localStorage.getItem(PINS_KEY)).not.toBeNull();

    await act(async () => {
      planner.resolve({ pinned_at: "2026-09-14T12:00:00Z", unread_replies: 0 });
      await planner.promise;
    });
    await waitFor(() => expect(putAgentState).toHaveBeenCalledTimes(2));
    expect(putAgentState.mock.calls.map(([session, input]) => [session, input])).toEqual([
      ["planner-session", { pinned: true }],
      ["reviewer-session", { pinned: true }],
    ]);
    await waitFor(() => expect(window.localStorage.getItem(PINS_KEY)).toBeNull());

    // The next load of the same browser has nothing left to migrate, so it writes nothing.
    cleanup();
    renderShellAt(1280);
    await waitFor(() =>
      expect(screen.queryByRole("navigation", { name: "Navigation" })).not.toBeNull()
    );
    expect(putAgentState).toHaveBeenCalledTimes(2);
  } finally {
    window.localStorage.removeItem(PINS_KEY);
    putAgentState.mockRestore();
  }
});

// A write Dispatch refuses is the reader's to retry or discard in the pending-writes list, and
// what they discard was never made: the key keeps every id it held, including the ids after the
// refused one, which this load does not write at all. The next load writes the lot again, in
// the same order.
test("a pin write Dispatch refuses leaves the browser's old key as it was", async () => {
  const kept = JSON.stringify(["planner-session", "reviewer-session"]);
  const putAgentState = answerAgentStates().mockImplementation(async (session) => {
    if (session === "planner-session") {
      throw new ApiError(400, { code: "AGENT_STATE_INPUT", error: "Dispatch refused it" });
    }
    return { pinned_at: "2026-09-14T12:00:01Z", unread_replies: 0 };
  });
  window.localStorage.setItem(PINS_KEY, kept);
  api.getMyAgentState = async () => ({});

  try {
    renderShellAt(1280);
    await waitFor(() => expect(putAgentState).toHaveBeenCalled());
    // Long enough for a second write to have gone out, had the refusal not stopped the run; the
    // 50 ms runs on the fake clock, so the wait costs no real time.
    await onFakeClock(() => jump(50));
    expect(putAgentState.mock.calls.map(([session]) => session)).toEqual(["planner-session"]);
    expect(window.localStorage.getItem(PINS_KEY)).toBe(kept);
  } finally {
    window.localStorage.removeItem(PINS_KEY);
    putAgentState.mockRestore();
  }
});

// Below 1280 pixels the rail is a sheet behind the Menu control, and the person's pinned agents
// are in that sheet (R1), not left behind on the desktop rail.
test("a phone finds the pinned agents in the sidebar sheet", async () => {
  const user = userEvent.setup();
  api.getMyAgentState = async () => ({
    "planner-session": { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 0 },
  });
  renderShellAt(800, [], 0, [agent("planner-session", "Planner")]);

  await user.click(await screen.findByRole("button", { name: "Open navigation" }));
  const sheet = await screen.findByRole("dialog", { name: "Navigation" });
  await within(sheet).findByRole("link", { name: "Planner" });
  expect(
    within(sheet).getByRole("button", { name: "Unpin Planner from the sidebar" })
  ).toBeTruthy();
});

test("a phone gives open agents their own sheet and sleeps a linked second pane", async () => {
  const user = userEvent.setup();
  api.getMyAgentState = async () => ({
    "planner-session": { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 0 },
  });
  api.listAgentMessages = async () => [];
  renderShellAt(
    390,
    [],
    0,
    [agent("planner-session", "Planner"), agent("reviewer-session", "Reviewer")],
    "/agents/planner-session/live?beside=reviewer-session"
  );
  await screen.findByTestId("agent-conversation");
  expect(screen.queryByRole("button", { name: "Close left pane" })).not.toBeInTheDocument();
  expect(screen.queryByTestId("open-agents-column")).not.toBeInTheDocument();
  const opener = screen.getByRole("button", { name: "Open agents" });
  await user.click(opener);
  const sheet = screen.getByRole("dialog", { name: "Open agents" });
  const reviewer = await within(sheet).findByRole("link", { name: "Reviewer" });
  expect(reviewer.closest("li")).toHaveAttribute("data-view-state", "asleep");
  await user.click(within(sheet).getByRole("button", { name: "Close Planner" }));
  await waitFor(() =>
    expect(screen.getByRole("region", { name: "Left pane" })).toHaveAttribute(
      "data-session-id",
      "reviewer-session"
    )
  );
  expect(within(sheet).queryByRole("link", { name: "Planner" })).not.toBeInTheDocument();
  await user.click(within(sheet).getByRole("button", { name: "Close Reviewer" }));
  expect(screen.queryByTestId("agent-conversation")).not.toBeInTheDocument();
  expect(screen.getByText("Open an agent from", { exact: false })).toBeInTheDocument();
  await user.keyboard("{Escape}");
  expect(opener).toHaveFocus();
  await user.click(screen.getByRole("button", { name: "Open navigation" }));
  expect(
    await within(screen.getByRole("dialog", { name: "Navigation" })).findByRole("button", {
      name: "Unpin Planner from the sidebar",
    })
  ).toBeInTheDocument();
});

test("the desktop collapse control paints a rail and reserves its own gutter", async () => {
  const user = userEvent.setup();
  renderShellAt(1440, [], 0, [], "/agents/workspace");
  const expanded = await screen.findByTestId("open-agents-column");
  expect(expanded).toHaveStyle({ width: "240px" });
  await user.click(within(expanded).getByRole("button", { name: "Collapse open agents" }));
  expect(screen.queryByTestId("open-agents-column")).not.toBeInTheDocument();
  const rail = screen.getByTestId("open-agents-rail");
  expect(rail).toHaveClass("w-14");
  expect(screen.getByTestId("main-content")).toHaveClass("xl:pr-20");
  await user.click(within(rail).getByRole("button", { name: "Expand open agents" }));
  expect(screen.getByTestId("main-content")).not.toHaveClass("xl:pr-20");
});

const PEEK = "Peek at the inbox without leaving this page";

// Peek is the one control that opens the Inbox over a page. With the new page off the shell draws
// it where it always has: in the compact top bar below 1280 px, in the persistent sidebar from
// there up, and in the navigation drawer never.
test("with the new page off, the navigation draws Peek where it drew it and nowhere else", async () => {
  const user = userEvent.setup();
  renderShellAt(1280);
  const sidebar = await screen.findByRole("navigation", { name: "Navigation" });
  expect(within(sidebar).getAllByRole("button", { name: PEEK })).toHaveLength(1);
  expect(screen.getAllByRole("button", { name: PEEK })).toHaveLength(1);
  cleanup();

  renderShellAt(800);
  // The bar is the header that holds the Menu control, read once it has loaded: until then the
  // shell draws a skeleton of it, and the issue page draws a header of its own.
  const menu = await screen.findByRole("button", { name: "Open navigation" });
  const bar = menu.closest("header") as HTMLElement;
  expect(within(bar).getAllByRole("button", { name: PEEK })).toHaveLength(1);
  await user.click(within(bar).getByRole("button", { name: "Open navigation" }));
  const sheet = await screen.findByRole("dialog", { name: "Navigation" });
  expect(within(sheet).queryByRole("button", { name: PEEK })).toBeNull();
  expect(screen.getAllByRole("button", { name: PEEK })).toHaveLength(1);
});

// The new page has no top bar and no sidebar, so its navigation drawer carries Peek. A press opens
// the Inbox drawer over the page and leaves the navigation drawer under it; Escape closes the
// Inbox drawer and the focus goes back to Peek. The address is the page's own throughout.
test("in the new page's frame, the navigation drawer draws Peek, and Peek opens the Inbox drawer with the address unchanged", async () => {
  const user = userEvent.setup();
  // The new page's reads, each answered with the API's empty shape: the frame is what is asked
  // here, not what the page draws in it.
  answerRequests(
    http.get("/api/v1/issues/:key/coverage", ({ params }) =>
      Response.json({
        gaps: [],
        has_plan: false,
        issue: String(params.key),
        requirements: [],
        spec_artifact_id: "",
      })
    ),
    http.get("/api/v1/issues/:key/results", ({ params }) =>
      Response.json({ checks: [], issue: String(params.key), verification_artifact_id: "" })
    ),
    http.get("/api/v1/issues/:key/messages", () => Response.json([])),
    http.get("/api/v1/issues/:key/events", () => Response.json([])),
    http.get("/api/v1/reference-targets", () => Response.json({ targets: [] })),
    http.get("/api/v1/artifacts/:id/blocks", () => Response.json([])),
    ...decisionsAndReadMarkHandlers()
  );
  window.localStorage.setItem(NEW_PAGE_KEY, "outline");
  for (const width of [800, 1280]) {
    renderShellAt(width);
    const address = (await screen.findByTestId("location")).textContent;
    expect(address, `at ${width} px the page is an issue's`).toBe("/issues/CORE-1/children");
    expect(
      screen.queryByRole("button", { name: PEEK }),
      `at ${width} px the frame draws no Peek outside the navigation drawer`
    ).toBeNull();

    await user.click(await screen.findByRole("button", { name: "Open navigation" }));
    const sheet = await screen.findByRole("dialog", { name: "Navigation" });
    const peek = within(sheet).getByRole("button", { name: PEEK });
    await user.click(peek);

    const inbox = await screen.findByRole("dialog", { name: "Inbox" });
    expect(screen.getByTestId("location").textContent, `Peek at ${width} px`).toBe(address);
    expect(screen.getByRole("dialog", { name: "Navigation" })).toBeTruthy();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(inbox).not.toBeInTheDocument());
    expect(document.activeElement, `Escape at ${width} px`).toBe(peek);
    expect(screen.getByRole("dialog", { name: "Navigation" })).toBeTruthy();
    expect(screen.getByTestId("location").textContent).toBe(address);
    cleanup();
  }
});
