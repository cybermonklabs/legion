import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { ApiError, api } from "../api/client";
import type { Agent, IssueDetails, UserAgentState } from "../api/types";
import { AuthGate } from "../app";
import { CONTROL } from "../components/control-names";
import { controlBar } from "./chips-line";
import { jump, onFakeClock } from "./fake-clock";
import { nextFrame } from "./frames";
import { statesOf } from "./registry-states";
import { installResizeObserver } from "./scroll-box";
import { answerAgentStates } from "./send-answers";
import { test } from "./unmounting-test";
import { userOnFakeClock } from "./user";
import { noCoverage, noDecisions } from "./waiting-reads";
// The issue page is a lazy route of the app, and the live view's page and the margin lazy parts
// of the shell (`MountedLiveViews.tsx`, `MarginColumn.tsx`, which mounts the margin on the first
// route where it draws). A module's first compile is not what a wait is for, and a load a row
// starts and ends before lands in a later row as React's report of a suspended resource outside
// `act`. These modules are loaded here, with the test file, and no row starts or waits for that
// load.
import "../features/agent-view/AgentConversationPage";
import "../features/issue-page/IssuePage";
import "../features/issue-page/IssueOutlinePage";
import "../features/margin/Margin";
import { ISSUE_PAGE_DRAWN_ATTRIBUTE } from "../features/issue-page/issue-page-drawn";
import { stubReads } from "../features/issue-page/slots/stage-fixtures";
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
  needs: [],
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
  getAsksWaitingCount: api.getAsksWaitingCount,
  getCredentialPending: api.getCredentialPending,
  getIssue: api.getIssue,
  getIssueCoverage: api.getIssueCoverage,
  getIssueDecisions: api.getIssueDecisions,
  getIssueReferences: api.getIssueReferences,
  getIssueSubscribers: api.getIssueSubscribers,
  getMyAgentState: api.getMyAgentState,
  getMyState: api.getMyState,
  listAgentMessages: api.listAgentMessages,
  listAgentStates: api.listAgentStates,
  listAgents: api.listAgents,
  listArtifacts: api.listArtifacts,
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

/** The shell at `width`, at `at`, signed in as alice: `waiting` is what the count of the asks
 *  waiting on her answers, `unreadThreads` the threads she has not read, and `listedAgents` the
 *  sessions Dispatch lists. The Inbox is not answered: a read of it reaches the network, which
 *  fails the row. */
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
  api.getAsksWaitingCount = async () => ({ count: waiting });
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
  // The header counts what waits on the reader from its own reads (`useWaitingItems`, the
  // design's 11.1 row 6): nothing waits on the reader here.
  api.getIssueDecisions = async () => noDecisions();
  api.getIssueCoverage = async () => noCoverage("CORE-1");
  api.listComments = async () => [];
  api.listAgents = async () => listedAgents;
  api.listAgentStates = statesOf(() => listedAgents);
  // The issue page under the shell reads these of its own; no test here asserts them.
  api.getIssueSubscribers = async () => [];
  api.listProjectArchitectureSources = async () => [];

  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[at]}>
        <AuthGate />
        <Steer />
      </MemoryRouter>
    </QueryClientProvider>
  );
  return queryClient;
}

/** The router's own navigation, for a row that moves the shell to another address as a link
 *  followed does. */
const steer: { navigate?: NavigateFunction } = {};
function Steer(): null {
  steer.navigate = useNavigate();
  return null;
}

// The issue page stands under the shell on every row that draws an issue route, and its sidebar
// holds the Review group's place with a line that says it is loading until what stands above the
// group has settled: a quiet window of its own on a timer (`sidebar/ReviewGroup.tsx`,
// `useSettledAboveIt`, 200 ms). A row that ends before that window closes leaves the state it
// sets to land in whichever row runs next, outside act, so each row waits here for the group's
// settled state before it ends. A row that draws no issue page draws no group and waits for
// nothing.
afterEach(async () => {
  await waitFor(() => {
    const group = screen.queryByTestId("issue-review");
    if (group !== null) expect(group.querySelector("[data-approval-loading]")).toBeNull();
  });
  cleanup();
  Object.assign(api, originalApi);
  window.matchMedia = originalMatchMedia;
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

test("compact top bar draws the count read's number", async () => {
  renderShellAt(800, 1);

  expect(await screen.findByText("Inbox 1")).not.toBeNull();
});

test("the compact header's one Inbox link counts the unread threads too and opens the Inbox", async () => {
  api.getMyAgentState = async () => ({ planner: { unread_replies: 1 } });
  renderShellAt(800, 0, 2);

  const inbox = await screen.findByRole("link", { name: "Inbox 2" });
  expect(inbox).toHaveAttribute("href", "/");
  const agents = screen.getByRole("link", { name: "New reply 1" });
  expect(inbox.nextElementSibling).toBe(agents);
});

test("the compact header's Inbox link is plain while nothing waits and nothing is unread", async () => {
  renderShellAt(800, 0, 0);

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
  renderShellAt(800, 0, 0, [agent("planner-session", "Planner")]);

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

// Shift+S, the reader's own key in this tab, shows the sidebar at the same viewport while Upload,
// an action of the Artifacts tab's bar, holds the focus: the shell arms the bar's hand-off for that
// key (`armBarFor`), so the bar it narrows past 640 px hands the focus to More, where Upload now
// is. happy-dom lays out nothing, so the bar is drawn as wide as the sidebar's rail or the sidebar
// leaves it, and its observers are told it resized, as a browser tells them in the next frame.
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
    // The sidebar Shift+S showed reads what it lists; its answers land inside the row.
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
  const outlineReads = [
    ...stubReads(),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listSteps").mockResolvedValue({ issue: issue.key, tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
  ];
  const collaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue({
    agents: [],
    issue_key: issue.key,
    legion_registry: "ok",
    people: [],
  });
  try {
    await screen.findByText("Loading issue…");
    // The query starts its read when its observer subscribes, which can come after the commit
    // that draws the loading line, so the row waits for the read rather than reading the count.
    await waitFor(() => expect(reads, "the issue read was not held").toBeGreaterThan(0));
    expect(screen.queryByTestId("issue-column")).toBeNull();
    const drawer = screen.getByTestId("desktop-margin-shell");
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
    collaborators.mockRestore();
    for (const read of outlineReads) read.mockRestore();
  }
});

// The new issue page marks the document element (`issue-page-drawn.ts`) for the rules of
// `styles.css` that reach past the page's own element. The row checks that the mark is on while the
// page stands at its loading line, stays on through a move from one issue to another, and is taken
// away by a move to a page that is not the issue's. The issue read is held throughout.
test("the new issue page marks the document element while it is drawn, from one issue to another, and leaving it takes the mark away", async () => {
  const held = Promise.withResolvers<IssueDetails>();
  renderShellAt(1440, 0, 0, [], "/issues/CORE-1?issue_page=new", () => held.promise);
  const root = document.documentElement;
  try {
    await screen.findByText("Loading issue…");
    expect(document.querySelector("[data-issue-page]")).not.toBeNull();
    expect(root.hasAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE)).toBe(true);

    await act(async () => steer.navigate?.("/issues/CORE-2?issue_page=new"));
    await screen.findByText("Loading issue…");
    expect(document.querySelector("[data-issue-page]")).not.toBeNull();
    expect(root.hasAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE)).toBe(true);

    await act(async () => steer.navigate?.("/no-such-page"));
    await screen.findByText("Page not found");
    expect(document.querySelector("[data-issue-page]")).toBeNull();
    expect(root.hasAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE)).toBe(false);
  } finally {
    // The page is taken down before the held reads are answered, so an answer draws no slot that
    // reads more, and none of them is still out when the row ends.
    cleanup();
    await act(async () => held.resolve(issue));
    root.removeAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE);
  }
});
