import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter, useNavigate } from "react-router-dom";

import { ApiError, api } from "../api/client";
import { whoAmIQuery } from "../api/queries";
import { AuthGate } from "../app";
import { CONTROL } from "../components/control-names";
import { armHeldControl, pressArmed, pressOfWrite, pressWriteOut } from "../components/focus-place";
import { useInboxPhonePage } from "../components/list-pane/useInboxLayout";
import { controlBar } from "./chips-line";
import { commentThreadPage } from "./comment-fixture";
import { jump, onFakeClock, onRealTurns } from "./fake-clock";
import { nextFrame } from "./frames";
import { tabComesBackTo } from "./held-press";
import { answerMyInbox, answerRequests } from "./network";
import { statesOf } from "./registry-states";
import { installResizeObserver } from "./scroll-box";
import { answerAgentStates } from "./send-answers";
import { test } from "./unmounting-test";
import { userOnFakeClock } from "./user";
import "../features/agent-view/AgentConversationPage";
import "../features/issue-page/IssuePage";
import "../features/issue-page/IssueOutlinePage";
import "../features/margin/Margin";
import type {
  Agent,
  InboxRow,
  IssueDetails,
  UserAgentState,
  UserAgentStates,
} from "@legion/contracts";
import {
  conversationPage,
  IDS,
  READ_MARK_ANSWERS,
  treeNode,
} from "../features/conversation-tree/tree-fixtures";
import { BLOCK_ID_ATTRIBUTE } from "../features/doc/block-id";
import { stubReads } from "../features/issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { treeRowPath } from "../features/refs/page-routes";
import { notePageSelection, readHeldSelection } from "../features/search/bar-scope";
import {
  askInPanel,
  closePanel,
  newConversation,
  resetPanel,
} from "../features/search/panel/panel-store";
import { NO_PLACE } from "../features/search/plan-card/run-api";
import { FIRST_BACKOFF_MS } from "../features/writes/keyed-write";
import { userPreferenceStorageKey } from "../hooks/userPreference";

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
  needs: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  decisions_artifact_id: "",
  plan_artifact_id: "",
  primary_artifact_id: "artifact-1",
  verification_artifact_id: "",
  project: "CORE",
  referenced_by_count: null,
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
  getInbox: api.getInbox,
  getCredentialPending: api.getCredentialPending,
  getIssue: api.getIssue,
  getIssueReferences: api.getIssueReferences,
  getIssueSubscribers: api.getIssueSubscribers,
  getMyAgentState: api.getMyAgentState,
  getMyInbox: api.getMyInbox,
  getMyState: api.getMyState,
  listAgentComments: api.listAgentComments,
  listAgentStates: api.listAgentStates,
  listAgents: api.listAgents,
  listArtifacts: api.listArtifacts,
  listComments: api.listComments,
  listCommentThreads: api.listCommentThreads,
  listIssueAsks: api.listIssueAsks,
  listIssues: api.listIssues,
  listMyReplies: api.listMyReplies,
  listProjectArchitectureSources: api.listProjectArchitectureSources,
  listProjects: api.listProjects,
  whoAmI: api.whoAmI,
};
const { happyDOM, innerWidth } = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};
function setViewport(width: number): void {
  window.dispatchEvent(new Event("resize"));
  happyDOM.setViewport({ width });
}

function renderShellAt(
  width: number,
  waiting = 0,
  unreadThreads = 0,
  listedAgents: Agent[] = [],
  at = "/issues/CORE-1/children",
  readIssue: () => Promise<IssueDetails> = async () => issue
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
      needs: issue.needs,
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
  api.getIssue = readIssue;
  api.getMyInbox = (query) => answerMyInbox(query, waiting);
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
  api.listCommentThreads = async () => commentThreadPage([]);
  api.listAgents = async () => listedAgents;
  api.listAgentStates = statesOf(() => listedAgents);
  api.getIssueSubscribers = async () => ({ rows: [] });
  api.listProjectArchitectureSources = async () => [];

  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[at]}>
        <AuthGate />
      </MemoryRouter>
    </QueryClientProvider>
  );
  return queryClient;
}

afterEach(() => {
  cleanup();
  Object.assign(api, originalApi);
  setViewport(innerWidth);
  window.sessionStorage.removeItem("dispatch.agents.open:alice");
  window.localStorage.removeItem("dispatch.shell.sidebar:alice");
});

test("tablet uses the drawer and bottom-sheet controls instead of hidden desktop landmarks", async () => {
  renderShellAt(800);

  await waitFor(() =>
    expect(screen.queryByRole("button", { name: "Open navigation" })).not.toBeNull()
  );
  await waitFor(() =>
    expect(screen.queryByRole("button", { name: /Open review panel/ })).not.toBeNull()
  );
  expect(screen.queryByRole("navigation", { name: "Issues" })).not.toBeInTheDocument();
  expect(screen.queryByRole("complementary", { name: "Review margin" })).not.toBeInTheDocument();
});

test("the compact header holds the counts and no Search control of its own", async () => {
  renderShellAt(390);

  await waitFor(() =>
    expect(screen.queryByRole("button", { name: "Open navigation" })).not.toBeNull()
  );
  expect(screen.queryByRole("button", { name: "Search and actions" })).toBeNull();
});

test("the outline issue page on a phone holds no Search control in its header", async () => {
  renderShellAt(390, 0, 0, [], "/issues/CORE-1?issue_page=new");
  const outlineReads = stubOutlineReads();
  try {
    const row = (await screen.findByTestId("issue-header")).querySelector("[data-identity-block]");
    expect(row?.querySelector('[aria-label="Open navigation"]')).not.toBeNull();
    expect(row?.querySelector('[aria-label="Search and actions"]')).toBeNull();
  } finally {
    for (const read of outlineReads) read.mockRestore();
  }
});

test("the issue page beside the rail starts its header row with the project, not a Search control", async () => {
  renderShellAt(1440, 0, 0, [], "/issues/CORE-1?issue_page=new");
  const outlineReads = stubOutlineReads();
  try {
    const row = (await screen.findByTestId("issue-header")).querySelector("[data-identity-block]");
    expect(row?.querySelector('[aria-label="Search and actions"]')).toBeNull();
    expect(row?.querySelector('[aria-label="Open navigation"]')).toBeNull();
    expect(row?.firstElementChild?.textContent?.startsWith("CORE")).toBe(true);
  } finally {
    for (const read of outlineReads) read.mockRestore();
  }
});

test("beside the new issue page the icon rail's Search opens the bar in one press, with no tooltip", async () => {
  const user = userEvent.setup();
  renderShellAt(1024, 0, 0, [], "/issues/CORE-1?issue_page=new");
  const outlineReads = stubOutlineReads();
  try {
    const rail = await screen.findByTestId("icon-rail");
    const search = within(rail).getByRole("button", { name: "Search and actions" });
    expect(search.getAttribute("title")).toBeNull();
    expect(search.getAttribute("aria-expanded")).toBe("false");
    await user.click(search);
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Search" })).not.toBeNull());
  } finally {
    for (const read of outlineReads) read.mockRestore();
  }
});

test("desktop exposes the persistent sidebar navigation and review margin", async () => {
  renderShellAt(1280);

  await waitFor(() =>
    expect(screen.queryByRole("navigation", { name: "Navigation" })).not.toBeNull()
  );
  await waitFor(() =>
    expect(screen.queryByRole("complementary", { name: "Review margin" })).not.toBeNull()
  );
  expect(screen.queryByRole("button", { name: "Open navigation" })).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: /Open review panel/ })).not.toBeInTheDocument();
});

test("with the new page stored, a link to a row of the tree draws today's page with the tree, no frame of the new page and no margin", async () => {
  const pageKey = userPreferenceStorageKey("alice", "issue.page");
  window.localStorage.setItem(pageKey, "outline");
  const post = treeNode({ id: IDS.post, kind: "comment", text: "An invented post." });
  const row = `comment/${IDS.post}`;
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    return conversationPage([post]);
  }) as never);
  answerRequests(...READ_MARK_ANSWERS);
  api.getInbox = async () => [];
  try {
    renderShellAt(1280, 0, 0, [], treeRowPath(issue.key, row));

    await waitFor(() =>
      expect(document.querySelector(`[data-issue-page], [data-tree-row="${row}"]`)).not.toBeNull()
    );
    expect(document.querySelector("[data-issue-page]")).toBeNull();
    expect(document.querySelector("[data-shell-layout]")).toHaveAttribute(
      "data-shell-layout",
      "standard"
    );
    expect(screen.queryByRole("complementary", { name: "Review margin" })).not.toBeInTheDocument();
  } finally {
    get.mockRestore();
    window.localStorage.removeItem(pageKey);
  }
});

test("compact top bar draws the count read's number", async () => {
  renderShellAt(800, 1);

  expect(await screen.findByText("Inbox 1")).not.toBeNull();
});

test("the compact header's one Inbox link counts the unread threads too, opens the Inbox, and stands alone", async () => {
  api.getMyAgentState = async () => ({ planner: { unread_replies: 1 } });
  renderShellAt(800, 0, 2);

  const inbox = await screen.findByRole("link", { name: "Inbox 2" });
  expect(inbox).toHaveAttribute("href", "/");
  expect(screen.queryByRole("link", { name: "New reply 1" })).toBeNull();
});

test("the compact header's Inbox link is plain while nothing waits and nothing is unread", async () => {
  renderShellAt(800, 0, 0);

  await waitFor(() =>
    expect(screen.queryByRole("button", { name: "Open navigation" })).not.toBeNull()
  );
  expect(screen.getByRole("link", { name: "Inbox" })).toHaveAttribute("href", "/");
});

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
    await onFakeClock(() => jump(50));
    expect(putAgentState.mock.calls.map(([session]) => session)).toEqual(["planner-session"]);
    expect(window.localStorage.getItem(PINS_KEY)).toBe(kept);
  } finally {
    window.localStorage.removeItem(PINS_KEY);
    putAgentState.mockRestore();
  }
});

test("the shell leaves out an old pin whose id cannot be marked, says nothing of it, and moves the others once", async () => {
  const user = userEvent.setup();
  const states: UserAgentStates = {};
  const putAgentState = answerAgentStates().mockImplementation(async (session, { pinned }) => {
    if (session === "hidden-session" || pinned !== true) {
      throw new ApiError(400, { code: "INVALID_STATE", error: "this id cannot be marked" });
    }
    const state = { pinned_at: "2026-09-14T12:00:01Z", unread_replies: 0 };
    states[session] = state;
    return state;
  });
  const old = ["planner-session", "hidden-session", "reviewer-session"];
  window.localStorage.setItem(PINS_KEY, JSON.stringify(old));
  api.getMyAgentState = async () => ({ ...states });

  try {
    renderShellAt(1280);
    await waitFor(() => expect(window.localStorage.getItem(PINS_KEY)).toBeNull());
    expect(putAgentState.mock.calls.map(([session]) => session)).toEqual(old);
    expect(Object.keys(states)).toEqual(["planner-session", "reviewer-session"]);
    expect(screen.queryByText(/^Not saved: /)).toBeNull();

    cleanup();
    renderShellAt(1280, 0, 0, [agent("planner-session", "Planner")]);
    const unpin = await screen.findByRole("button", { name: "Unpin Planner from the sidebar" });
    expect(putAgentState).toHaveBeenCalledTimes(3);

    await user.click(unpin);
    expect(await screen.findByText(/^Not saved: Unpin Planner — /)).toBeTruthy();
  } finally {
    window.localStorage.removeItem(PINS_KEY);
    putAgentState.mockRestore();
  }
});

test("an old pin that Dispatch cannot judge now holds the later ones back until its retry lands", async () => {
  const asked: string[] = [];
  let silent = true;
  const putAgentState = answerAgentStates().mockImplementation(async (session) => {
    asked.push(session);
    if (session === "waiting-session" && silent) {
      throw new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "the listener is silent" });
    }
    return { pinned_at: "2026-09-14T12:00:01Z", unread_replies: 0 };
  });
  window.localStorage.setItem(
    PINS_KEY,
    JSON.stringify(["planner-session", "waiting-session", "reviewer-session"])
  );
  api.getMyAgentState = async () => ({});

  try {
    await onFakeClock(async () => {
      renderShellAt(1280);
      await onRealTurns(() => asked.includes("waiting-session"), "the second old pin is sent");
      await jump(FIRST_BACKOFF_MS / 2);
      expect(asked).toEqual(["planner-session", "waiting-session"]);
      expect(window.localStorage.getItem(PINS_KEY)).toBe(
        JSON.stringify(["waiting-session", "reviewer-session"])
      );

      silent = false;
      await jump(FIRST_BACKOFF_MS);
      await onRealTurns(
        () => window.localStorage.getItem(PINS_KEY) === null,
        "every old pin lands"
      );
      expect(asked).toEqual([
        "planner-session",
        "waiting-session",
        "waiting-session",
        "reviewer-session",
      ]);
    });
  } finally {
    window.localStorage.removeItem(PINS_KEY);
    putAgentState.mockRestore();
  }
});

test("an old pin refused for good after one landed stays in the browser's old key with the later ones", async () => {
  const putAgentState = answerAgentStates().mockImplementation(async (session) => {
    if (session === "refused-session") {
      throw new ApiError(403, { code: "FORBIDDEN", error: "Dispatch refused it" });
    }
    return { pinned_at: "2026-09-14T12:00:01Z", unread_replies: 0 };
  });
  window.localStorage.setItem(
    PINS_KEY,
    JSON.stringify(["planner-session", "refused-session", "reviewer-session"])
  );
  api.getMyAgentState = async () => ({});

  try {
    renderShellAt(1280);
    expect(await screen.findByText(/^Not saved: Pin .* — Dispatch refused it/)).toBeTruthy();
    await onFakeClock(() => jump(50));
    expect(putAgentState.mock.calls.map(([session]) => session)).toEqual([
      "planner-session",
      "refused-session",
    ]);
    expect(window.localStorage.getItem(PINS_KEY)).toBe(
      JSON.stringify(["refused-session", "reviewer-session"])
    );
  } finally {
    window.localStorage.removeItem(PINS_KEY);
    putAgentState.mockRestore();
  }
});

for (const [name, left, asked] of [
  [
    "the shell moves no old pin that another tab moved meanwhile",
    JSON.stringify(["reviewer-session"]),
    ["planner-session", "reviewer-session"],
  ],
  [
    "the shell stops moving old pins where another tab removed the browser's old key",
    null,
    ["planner-session"],
  ],
] as const) {
  test(name, async () => {
    const planner = Promise.withResolvers<UserAgentState>();
    const putAgentState = answerAgentStates().mockImplementation(async (session) =>
      session === "planner-session"
        ? planner.promise
        : { pinned_at: "2026-09-14T12:00:01Z", unread_replies: 0 }
    );
    window.localStorage.setItem(
      PINS_KEY,
      JSON.stringify(["planner-session", "tester-session", "reviewer-session"])
    );
    api.getMyAgentState = async () => ({});

    try {
      renderShellAt(1280);
      await waitFor(() => expect(putAgentState).toHaveBeenCalledTimes(1));
      if (left === null) window.localStorage.removeItem(PINS_KEY);
      else window.localStorage.setItem(PINS_KEY, left);

      await act(async () => {
        planner.resolve({ pinned_at: "2026-09-14T12:00:00Z", unread_replies: 0 });
        await planner.promise;
      });
      await onFakeClock(() => jump(50));
      await waitFor(() => expect(window.localStorage.getItem(PINS_KEY)).toBeNull());
      expect(putAgentState.mock.calls.map(([session]) => session)).toEqual([...asked]);
    } finally {
      window.localStorage.removeItem(PINS_KEY);
      putAgentState.mockRestore();
    }
  });
}

test("a phone finds the pinned agents in the sidebar sheet", async () => {
  const user = userEvent.setup();
  api.getMyAgentState = async () => ({
    "planner-session": { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 0 },
  });
  renderShellAt(800, 0, 0, [agent("planner-session", "Planner")]);

  await user.click(await screen.findByRole("button", { name: "Open navigation" }));
  const sheet = await screen.findByRole("dialog", { name: "Navigation" });
  await within(sheet).findByRole("link", { name: "Running Planner" });
  expect(
    within(sheet).getByRole("button", { name: "Unpin Planner from the sidebar" })
  ).toBeTruthy();
});

function stubOutlineReads(): { mockRestore(): void }[] {
  return [
    ...stubReads(),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: issue.key,
      legion_registry: "ok",
      people: [],
    }),
  ];
}

function openMenuBeforeInbox(): { bar: () => HTMLElement | null; read: () => Promise<void> } {
  const inbox = Promise.withResolvers<InboxRow[]>();
  api.getInbox = () => inbox.promise;
  renderShellAt(390, 0, 0, [], "/");
  const bar = () =>
    document.querySelector<HTMLElement>("[data-inbox-phone-bar] [aria-label='Open navigation']");
  return {
    bar,
    read: async () => {
      inbox.resolve([]);
      await waitFor(() => expect(bar()).not.toBeNull());
    },
  };
}

async function opensDrawerAsSafari(user: UserEvent, opener: HTMLElement): Promise<void> {
  opener.addEventListener("mousedown", (event) => event.preventDefault(), { once: true });
  await user.click(opener);
  await waitFor(() =>
    expect(screen.getByRole("button", { name: "Close navigation" })).toHaveFocus()
  );
}

async function pressMenuAsSafari(user: UserEvent): Promise<void> {
  await opensDrawerAsSafari(user, await screen.findByRole("button", { name: "Open navigation" }));
  expect(document.querySelector("[data-inbox-phone-bar]")).toBeNull();
}

test.each([
  { at: "/", bar: "[data-inbox-phone-bar]", on: "the Inbox" },
  {
    at: "/issues/CORE-1/conversation?issue_page=new",
    bar: "[data-issue-header]",
    on: "the new issue page",
  },
])(
  "Open navigation on $on, pressed as Safari presses it, gets the focus back when Escape closes the drawer",
  async ({ at, bar }) => {
    const user = userEvent.setup();
    api.getInbox = async () => [];
    const reads = stubOutlineReads();
    const opener = () =>
      document.querySelector<HTMLElement>(`${bar} [aria-label='Open navigation']`);
    try {
      renderShellAt(390, 0, 0, [], at);
      await waitFor(() => expect(opener()).not.toBeNull());
      await opensDrawerAsSafari(user, opener() as HTMLElement);
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("button", { name: "Close navigation" })).toBeNull();
      expect(opener()).toHaveFocus();
    } finally {
      cleanup();
      for (const read of reads) read.mockRestore();
    }
  }
);

test.each(["while the drawer is open", "once Escape has closed it"])(
  "Menu, pressed as Safari presses it before the Inbox is read, gives the focus to the Inbox bar's Open navigation when the Inbox comes %s",
  async (came) => {
    const user = userEvent.setup();
    const { bar, read } = openMenuBeforeInbox();
    await pressMenuAsSafari(user);
    if (came === "while the drawer is open") await read();
    await user.keyboard("{Escape}");
    await read();
    expect(bar()).toHaveFocus();
  }
);

test.each([1100, 390])(
  "the drawer that a window of %i px opens again gives the focus back to the control that had it, not to the button of an earlier press",
  async (width) => {
    const user = userEvent.setup();
    const { read } = openMenuBeforeInbox();
    await pressMenuAsSafari(user);
    await read();
    act(() => setViewport(1300));
    const skip = await screen.findByRole("link", { name: "Skip to content" });
    act(() => skip.focus());
    act(() => setViewport(width));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Close navigation" })).toHaveFocus()
    );
    await user.keyboard("{Escape}");
    expect(skip).toHaveFocus();
  }
);

test("Open navigation in the new issue page's rail, pressed as Safari presses it, gets the focus back when Escape closes the drawer", async () => {
  const user = userEvent.setup();
  const reads = stubOutlineReads();
  try {
    renderShellAt(1440, 0, 0, [], "/issues/CORE-1/conversation?issue_page=new");
    const opener = within(await screen.findByTestId("icon-rail")).getByRole("button", {
      name: "Open navigation",
    });
    await opensDrawerAsSafari(user, opener);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("button", { name: "Close navigation" })).toBeNull();
    expect(opener).toHaveFocus();
  } finally {
    cleanup();
    for (const read of reads) read.mockRestore();
  }
});

test("a phone gives open agents their own sheet and sleeps a linked second pane", async () => {
  const user = userEvent.setup();
  api.getMyAgentState = async () => ({
    "planner-session": { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 0 },
  });
  api.listAgentComments = async () => [];
  renderShellAt(
    390,
    0,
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
    expect(screen.getByRole("region", { hidden: true, name: "Left pane" })).toHaveAttribute(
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

function expectRailControls(bar: HTMLElement, names: readonly string[]) {
  for (const name of names) within(bar).getByRole("button", { name });
  for (const button of within(bar).getAllByRole("button")) {
    const name = button.getAttribute("aria-label") ?? button.textContent;
    expect(button, `${name} is not the shared control`).toHaveAttribute("data-design-focus");
    expect(button, `${name} is not on the rail palette`).toHaveAttribute("data-palette", "rail");
  }
}

test("the phone header and its drawer draw their buttons with the shared controls in the rail's colours", async () => {
  const user = userEvent.setup();
  renderShellAt(390);
  const opener = await screen.findByRole("button", { name: "Open navigation" });
  const header = opener.closest("header");
  if (header === null) throw new Error("Open navigation stands in no header");
  expectRailControls(header, ["Peek at the inbox without leaving this page", "Open navigation"]);
  await user.click(opener);
  const drawer = screen.getByRole("dialog", { name: "Navigation" });
  await within(drawer).findByRole("link", { name: "Core" });
  expectRailControls(drawer, ["Close navigation", "Hide projects", "Search", "New issue"]);
  expect(
    within(drawer).getByRole("navigation", { name: "Navigation" }).closest("[data-palette]"),
    "the drawer's own markup reads no palette"
  ).toHaveAttribute("data-palette", "rail");
});

test("the column and the narrow rail draw their buttons with the shared controls in the rail's colours", async () => {
  const user = userEvent.setup();
  renderShellAt(1440);
  const hide = await screen.findByRole("button", { name: "Hide sidebar" });
  const column = hide.closest("aside");
  if (column === null) throw new Error("Hide sidebar stands in no column");
  expectRailControls(column, ["Dispatch", "Hide projects", "Hide sidebar"]);
  expect(
    within(column).getByRole("navigation", { name: "Navigation" }).closest("[data-palette]"),
    "the column's own markup reads no palette"
  ).toHaveAttribute("data-palette", "rail");
  await user.click(hide);
  expectRailControls(screen.getByTestId("sidebar-rail"), ["Show sidebar"]);
});

test("the open agents and their narrow rail draw their buttons with the shared controls in the rail's colours", async () => {
  const user = userEvent.setup();
  api.getMyAgentState = async () => ({});
  api.listAgentComments = async () => [];
  renderShellAt(1440, 0, 0, [agent("planner-session", "Planner")], "/agents/planner-session/live");
  const column = await screen.findByTestId("open-agents-column");
  const beside = await within(column).findByRole("button", { name: "Open Planner to the side" });
  expectRailControls(column, [
    "Collapse open agents",
    "Drag to reorder Planner",
    "Open Planner to the side",
    "Close Planner",
  ]);
  expect(beside).toHaveAccessibleDescription("The window is too narrow for two views.");
  expect(await tabComesBackTo(user, beside)).toBe(false);
  act(() => beside.focus());
  await user.keyboard("{Enter}");
  expect(screen.queryByRole("region", { name: "Right pane" })).not.toBeInTheDocument();
  expect(beside).toHaveFocus();
  await user.click(within(column).getByRole("button", { name: "Collapse open agents" }));
  expectRailControls(await screen.findByTestId("open-agents-rail"), ["Expand open agents"]);
  await user.click(screen.getByRole("button", { name: "Expand open agents" }));
  expect(await screen.findByTestId("open-agents-column")).toBeInTheDocument();
});

const drawn = (control: HTMLElement) => ({
  shape: control.querySelector("svg")?.getAttribute("data-icon"),
  text: control.textContent,
});

test("the Open agents button, an open agent's buttons and a pane's open beside draw their signs as shapes", async () => {
  api.getMyAgentState = async () => ({});
  api.listAgentComments = async () => [];
  renderShellAt(1440, 0, 0, [agent("planner-session", "Planner")], "/agents/planner-session/live");
  const column = await screen.findByTestId("open-agents-column");
  const button = (name: string) => within(column).findByRole("button", { name });
  expect(drawn(await button("Drag to reorder Planner"))).toEqual({ shape: "grip", text: "" });
  expect(drawn(await button("Open Planner to the side"))).toEqual({
    shape: "square-plus",
    text: "",
  });
  expect(drawn(await button("Close Planner"))).toEqual({ shape: "close", text: "" });
  expect(drawn(await button("Collapse open agents"))).toEqual({ shape: "chevron-right", text: "" });
  expect(drawn(await screen.findByRole("button", { name: "Open next agent to the side" }))).toEqual(
    { shape: "square-plus", text: "" }
  );

  cleanup();
  renderShellAt(1024, 0, 0, [agent("planner-session", "Planner")], "/agents/planner-session/live");
  expect(drawn(await screen.findByRole("button", { name: "Open agents" }))).toEqual({
    shape: "rows",
    text: "",
  });
});

test.each([
  ["with no other agent open, takes the focus, says why and opens nothing", ["planner-session"]],
  ["with another agent open, opens it in the right pane", ["planner-session", "reviewer-session"]],
] as const)("Open next agent to the side, %s", async (_, open) => {
  const user = userEvent.setup();
  api.getMyAgentState = async () => ({});
  api.listAgentComments = async () => [];
  window.sessionStorage.setItem("dispatch.agents.open:alice", JSON.stringify(open));
  const rect = Element.prototype.getBoundingClientRect;
  const wide = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.getAttribute("data-testid") === "agent-pane-area"
      ? new DOMRect(0, 0, 1000, 900)
      : rect.call(this);
  });
  try {
    renderShellAt(
      1440,
      0,
      0,
      [agent("planner-session", "Planner"), agent("reviewer-session", "Reviewer")],
      "/agents/planner-session/live"
    );
    const beside = await screen.findByRole("button", { name: "Open next agent to the side" });
    const reason = open.length === 1 ? "Open another agent first." : "";
    expect(beside).toHaveAccessibleDescription(reason);
    expect(beside.title).toBe(reason);
    expect(beside.getAttribute("aria-disabled")).toBe(open.length === 1 ? "true" : null);
    expect(await tabComesBackTo(user, beside)).toBe(open.length === 2);
    act(() => beside.focus());
    expect(beside).toHaveFocus();
    await user.keyboard("{Enter}");
    if (open.length === 1) {
      expect(screen.queryByRole("region", { name: "Right pane" })).not.toBeInTheDocument();
      expect(beside).toHaveFocus();
    } else {
      expect(await screen.findByRole("region", { name: "Right pane" })).toHaveAttribute(
        "data-session-id",
        "reviewer-session"
      );
    }
  } finally {
    wide.mockRestore();
  }
});

test("Open next agent to the side keeps the focus and says why when, on a wide window, the room for the panes becomes too narrow for two", async () => {
  api.getMyAgentState = async () => ({});
  api.listAgentComments = async () => [];
  window.sessionStorage.setItem(
    "dispatch.agents.open:alice",
    JSON.stringify(["planner-session", "reviewer-session"])
  );
  const sizes = installResizeObserver();
  let areaWidth = 1000;
  const rect = Element.prototype.getBoundingClientRect;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.getAttribute("data-testid") === "agent-pane-area"
      ? new DOMRect(0, 0, areaWidth, 900)
      : rect.call(this);
  });
  try {
    renderShellAt(
      1440,
      0,
      0,
      [agent("planner-session", "Planner"), agent("reviewer-session", "Reviewer")],
      "/agents/planner-session/live"
    );
    const beside = await screen.findByRole("button", { name: "Open next agent to the side" });
    expect(beside).toHaveAccessibleDescription("");
    act(() => beside.focus());
    expect(beside).toHaveFocus();

    areaWidth = 700;
    act(() => {
      setViewport(1300);
      sizes.resize();
    });
    await waitFor(() =>
      expect(beside).toHaveAccessibleDescription("The window is too narrow for two views.")
    );
    await act(() => nextFrame());
    expect(beside).toHaveFocus();
  } finally {
    boxes.mockRestore();
    sizes.restore();
  }
});

test("a panel docked at the side folds the margin to its rail beside the panel, the rail opens it, and the column comes back when the panel closes", async () => {
  const user = userEvent.setup();
  const marginKey = userPreferenceStorageKey("alice", "shell.margin");
  renderShellAt(1440);
  try {
    await screen.findByRole("button", { name: "Hide margin" });
    act(() => newConversation());
    await screen.findByTestId("going-side-panel");
    const rail = await screen.findByTestId("margin-rail");
    expect(rail.style.right).toBe("420px");
    expect(screen.queryByRole("button", { name: "Hide margin" })).toBeNull();
    expect(window.localStorage.getItem(marginKey)).toBeNull();
    await user.click(within(rail).getByRole("button", { name: "Show margin" }));
    await screen.findByRole("button", { name: "Hide margin" });
    expect(window.localStorage.getItem(marginKey)).toBeNull();
    await user.click(screen.getByRole("button", { name: "Hide margin" }));
    await screen.findByTestId("margin-rail");
    act(() => closePanel());
    await screen.findByRole("button", { name: "Hide margin" });
    expect(screen.queryByTestId("margin-rail")).toBeNull();
  } finally {
    act(() => resetPanel());
  }
});

// If this test fails because it is brittle, delete it.
test("the desktop collapse control paints a rail and reserves its own gutter", async () => {
  const user = userEvent.setup();
  renderShellAt(1440, 0, 0, [], "/agents/workspace");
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

test("Shift+S that shows the sidebar and narrows the Artifacts bar under a focused Upload hands the focus to More", async () => {
  const sidebar = "dispatch.shell.sidebar:alice";
  window.localStorage.setItem(sidebar, "hidden");
  const sizes = installResizeObserver();
  const original = Element.prototype.getBoundingClientRect;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.getAttribute("data-control") !== CONTROL.controlRow) return original.call(this);
    return new DOMRect(0, 0, screen.queryByTestId("sidebar-rail") === null ? 600 : 800, 44);
  });
  api.listArtifacts = async () => [];
  api.getIssueReferences = () => Promise.reject(new ApiError(503, { error: "unavailable" }));
  try {
    const queryClient = renderShellAt(1280, 0, 0, [], "/issues/CORE-1/artifacts");
    const bar = await waitFor(() => controlBar("the Artifacts tab"));
    const upload = await within(bar).findByRole("button", { name: "Upload" });
    expect(screen.getByTestId("sidebar-rail")).toBeTruthy();
    act(() => upload.focus());
    expect(upload).toHaveFocus();
    await onFakeClock(async () => {
      const user = userOnFakeClock();
      await user.keyboard("{Shift>}S{/Shift}");
      expect(screen.queryByTestId("sidebar-rail")).toBeNull();
      sizes.resize();
      expect(within(bar).queryByRole("button", { name: "Upload" })).toBeNull();
      expect(within(bar).getByRole("button", { name: "More" })).toHaveFocus();
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
  } finally {
    boxes.mockRestore();
    sizes.restore();
    window.localStorage.removeItem(sidebar);
  }
});

test("Shift+M then Close before the issue read answers keeps the followed address from reopening Details", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<IssueDetails>();
  let reads = 0;
  const client = renderShellAt(
    1440,
    0,
    0,
    [],
    "/issues/CORE-1/collaborators?issue_page=new",
    () => {
      reads += 1;
      return answer.promise;
    }
  );
  const outlineReads = stubOutlineReads();
  try {
    await screen.findByText("Loading issue…");
    await waitFor(() => expect(reads, "the issue read was not held").toBeGreaterThan(0));
    expect(screen.queryByTestId("issue-column")).toBeNull();
    const drawer = await screen.findByTestId("desktop-margin-shell");
    expect(drawer).toHaveAttribute("hidden");
    await user.keyboard("{Shift>}M{/Shift}");
    expect(drawer, "Shift+M did not open Details before the read answered").not.toHaveAttribute(
      "hidden"
    );
    await user.click(screen.getByTestId("details-close"));
    expect(drawer, "Close did not close Details before the read answered").toHaveAttribute(
      "hidden"
    );
    const reader = screen.getByRole("link", { name: "Skip to content" });
    act(() => reader.focus());
    expect(reader).toHaveFocus();
    await act(async () => answer.resolve(issue));
    await screen.findByTestId("issue-column");
    await act(nextFrame);
    await act(nextFrame);
    expect(
      document.activeElement,
      "the held address reopened reader-closed Details and focused Close"
    ).toBe(reader);
    expect(drawer, "the held address reopened reader-closed Details").toHaveAttribute("hidden");
  } finally {
    cleanup();
    client.clear();
    for (const read of outlineReads) read.mockRestore();
  }
});

function answerInboxAndSettings(): void {
  api.getInbox = async () => [];
  api.getCredentialCapabilities = async () => ({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  api.getLegionDaemon = async () => null;
  api.getPushPublicKey = async () => ({ public_key: null });
  api.getSignIns = async () => [];
  api.listAgentTokens = async () => [];
  api.listProjectArchitectureSources = async () => [];
  api.listProjectDefaultAssignees = async () => [];
}

const GO_TO = [
  { at: "/", keys: "gi", page: "Inbox", stays: true },
  { at: "/settings", keys: "gs", page: "Settings", stays: true },
  { at: "/", keys: "gs", page: "Inbox", stays: false },
] as const;

for (const { at, keys, page, stays } of GO_TO) {
  test(`${keys} at ${at}, pressed while a write is out, ${stays ? "leaves the focus to be handed on when the landing takes its control away" : "ends the press before the next page is drawn"}`, async () => {
    const user = userEvent.setup();
    answerInboxAndSettings();
    const client = renderShellAt(1440, 0, 0, [], at);
    try {
      await screen.findByRole("heading", { level: 1, name: page });
      const main = screen.getByRole("main");
      const line = document.createElement("div");
      for (const label of ["One", "Two", "Three"]) {
        const button = document.createElement("button");
        button.type = "button";
        button.textContent = label;
        line.append(button);
      }
      main.append(line);
      const pressed = within(line).getByRole("button", { name: "Two" });
      act(() => pressed.focus());
      expect(pressed).toHaveFocus();
      armHeldControl(pressed);
      const landed = pressWriteOut(pressOfWrite());

      await user.keyboard(keys);
      expect(pressArmed()).toBe(stays);

      await act(async () => {
        pressed.remove();
        landed();
        await nextFrame();
      });
      expect(document.activeElement?.textContent === "Three").toBe(stays);
      line.remove();
    } finally {
      cleanup();
      client.clear();
    }
  });
}

async function pageUnderTheOpenPanel(width: number): Promise<HTMLElement> {
  renderShellAt(width);
  const main = await screen.findByTestId("main-content");
  expect(main).not.toHaveAttribute("inert");
  act(() => newConversation());
  await screen.findByTestId("going-side-panel");
  await act(() => nextFrame());
  return main;
}

test("beside a docked panel the page stays in reach of the keyboard", async () => {
  try {
    expect(await pageUnderTheOpenPanel(1440)).not.toHaveAttribute("inert");
  } finally {
    act(() => resetPanel());
  }
});

test("at 1024 px, where the navigation is a drawer, the panel stands beside the page and the page stays in reach", async () => {
  try {
    expect(await pageUnderTheOpenPanel(1024)).not.toHaveAttribute("inert");
    const shell = screen.getByTestId("app-shell").className;
    expect(shell).toContain("min-[56rem]:pr-[420px]");
    expect(shell).not.toContain("min-[56rem]:flex");
    const panel = screen.getByTestId("going-side-panel").className;
    expect(panel).toContain("min-[56rem]:left-auto");
    expect(panel).toContain("min-[56rem]:w-[420px]");
  } finally {
    act(() => resetPanel());
  }
});

test("at 1024 px the review sheet at the window's foot ends where the panel beside the page begins", async () => {
  try {
    await pageUnderTheOpenPanel(1024);
    expect((await screen.findByTestId("margin-sheet")).style.right).toBe("420px");
  } finally {
    act(() => resetPanel());
  }
});

test("at 1440 px the margin is a column of the page and takes no inset from the panel", async () => {
  try {
    await pageUnderTheOpenPanel(1440);
    expect((await screen.findByTestId("margin-sheet")).style.right).toBe("");
  } finally {
    act(() => resetPanel());
  }
});

test("on a screen the panel covers, the page under it is out of reach of the keyboard until the panel closes", async () => {
  try {
    const main = await pageUnderTheOpenPanel(800);
    expect(main).toHaveAttribute("inert");
    act(() => closePanel());
    await waitFor(() => expect(main).not.toHaveAttribute("inert"));
  } finally {
    act(() => resetPanel());
  }
});

test("a sign-out closes the panel and forgets its place and the held selection, and the next sign-in asks nothing again", async () => {
  const queryClient = renderShellAt(1440);
  const started: string[] = [];
  const send = spyOn(api, "send").mockImplementation((request) => {
    if (request.path === "/api/v2/going-runs") started.push(request.path);
    return new Promise(() => undefined);
  });
  const block = document.createElement("p");
  block.setAttribute(BLOCK_ID_ATTRIBUTE, "r1");
  block.textContent = "The sextant sights the horizon.";
  document.body.append(block);
  const whoAmI = () => act(() => queryClient.refetchQueries({ queryKey: whoAmIQuery().queryKey }));
  try {
    await screen.findByRole("button", { name: "Hide margin" });
    act(() =>
      askInPanel({ line: "ask", mode: undefined, place: NO_PLACE, words: "what is open on CORE-1" })
    );
    await screen.findByTestId("going-side-panel");
    await waitFor(() => expect(started).toEqual(["/api/v2/going-runs"]));
    await act(async () => {
      const range = document.createRange();
      range.selectNodeContents(block);
      window.getSelection()?.removeAllRanges();
      window.getSelection()?.addRange(range);
      notePageSelection("/issues/CORE-1/children");
      await nextFrame();
    });
    expect(readHeldSelection()).not.toBeUndefined();
    expect(window.sessionStorage.getItem("dispatch.going-panel")).not.toBeNull();
    api.whoAmI = async () => {
      throw new ApiError(401, { code: "AUTH_NO_IDENTITY", error: "sign in again" });
    };
    await whoAmI();
    await waitFor(() => expect(screen.queryByTestId("going-side-panel")).toBeNull());
    expect(window.sessionStorage.getItem("dispatch.going-panel")).toBeNull();
    expect(readHeldSelection()).toBeUndefined();
    api.whoAmI = async () => ({ event_head: "0", kind: "user", login: "alice" });
    await whoAmI();
    await screen.findByRole("button", { name: "Hide margin" });
    await act(() => nextFrame());
    expect(screen.queryByTestId("going-side-panel")).toBeNull();
    expect(started).toEqual(["/api/v2/going-runs"]);
  } finally {
    send.mockRestore();
    block.remove();
    window.getSelection()?.removeAllRanges();
    act(() => resetPanel());
  }
});

test("the Inbox layout reads the page column's width again when the address changes, before any resize is reported", async () => {
  const sizes = installResizeObserver();
  const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
  let columnWidth = 1400;
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.id === "main-content" ? columnWidth : (descriptor?.get?.call(this) ?? 0);
    },
  });
  function Layout() {
    const phone = useInboxPhonePage();
    const navigate = useNavigate();
    return (
      <button type="button" onClick={() => navigate("/inbox/next")}>
        {phone ? "phone" : "columns"}
      </button>
    );
  }
  try {
    render(
      <MemoryRouter initialEntries={["/inbox"]}>
        <main id="main-content">
          <Layout />
        </main>
      </MemoryRouter>
    );
    const button = await screen.findByRole("button", { name: "columns" });
    columnWidth = 600;
    act(() => button.click());
    expect(button, "the layout kept the width of the page before").toHaveTextContent("phone");
    sizes.resize();
    expect(button).toHaveTextContent("phone");
  } finally {
    if (descriptor === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientWidth");
    else Object.defineProperty(HTMLElement.prototype, "clientWidth", descriptor);
    sizes.restore();
  }
});
