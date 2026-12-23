import { beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import {
  ID_AMBIGUOUS,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
} from "@legion/contracts/dispatch-api-constants";
import type { ConnectionCallbacks } from "@legion/proof-editor/transport";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { Link, MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom";
import { commentDeliveryFields, commentThreadPage } from "../../__tests__/comment-fixture";
import { correction } from "../../__tests__/correction-feed";
import {
  type FakeDocumentRuntime,
  type FakeEditor,
  fakeDocumentRuntime,
  markedText,
} from "../../__tests__/document-runtime";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import {
  closeIssueDetails,
  issueSidebarFold,
  openIssueDetails,
  sidebarRow,
} from "../../__tests__/issue-details";
import { answerIssuePageReads } from "../../__tests__/issue-page-reads";
import { pickIn, pickRepo } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { listOf, panelOf, pickNamed, rows, textBoxes } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { createQueryClient } from "../../__tests__/proof-document";
import { statesOf } from "../../__tests__/registry-states";
import { coverageRow, drawRequirement } from "../../__tests__/requirement-blocks";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { AGENT_LIST_REFILLING, AnswerNotKeptError, ApiError, api } from "../../api/client";
import { markCorrectedPost } from "../../api/corrected-post";
import { issueCoverageQuery } from "../../api/queries";
import type {
  Agent,
  ApprovalGateLine,
  Ask,
  IssueAskRow,
  IssueCoverage,
  IssueDetails,
  Project,
  RequirementCoverage,
  Subscriber,
  UserIssueState,
  Version,
} from "../../api/types";
import * as conversationCards from "../conversation/ConversationCards";
import * as conversationTurns from "../conversation/ConversationTurns";
import { openAsksQuery } from "../dashboard/useWaitingItems";
import { thePageLeftItThere } from "../doc/readers-place";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap } from "../shell/keymap";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { IssuePage } from "./IssuePage";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue = {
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
      created_at: "2026-09-09T00:00:00Z",
      created_by: { id: "alice", kind: "user" },
      id: "artifact-1",
      issue_key: "CORE-1",
      project: "CORE",
      kind: "doc",
      name: "spec.md",
      primary: true,
      ref_key: "CORE-1/spec",
      session_id: null,
      slug: "spec",
      versions: [],
    },
  ],
  children: [],
  closed_at: null,
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  design_gates: [],
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 250,
  number: 1,
  open_asks: [],
  progress: { tasks: null, children: null },
  parent: null,
  blocked_by: [],
  needs: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  plan_artifact_id: "",
  decisions_artifact_id: "",
  primary_artifact_id: "artifact-1",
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
  title: "Review the spec",
  updated_at: "2026-09-09T00:00:00Z",
  verification_artifact_id: "",
  // `satisfies`, not an annotation: the tests below read `issue.artifacts[0]` and spread the
  // list, which the route table's `Artifact[] | null` would not let them.
} satisfies IssueDetails;

const itemComment = {
  // Anchored: the landing has to wait on the issue to learn which document the anchor names,
  // which is the case that turned a failed issue read into a permanent "Loading issue…".
  anchor: {
    artifact_id: "artifact-1",
    block_id: null,
    mark_id: "m-1",
    orphaned: false,
    quote: "spec",
    version: 1,
  },
  ask_id: null,
  author: { id: "alice", kind: "user" as const },
  body: "Anchored note.",
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "comment-1",
  issue_key: "CORE-1",
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
  ...commentDeliveryFields(),
};

function subscriber(sessionId: string, title: string, live = true): Subscriber {
  return {
    last_seen: 1,
    live,
    removable: true,
    session_id: sessionId,
    title,
    topics: [],
  };
}

function listedAgent(sessionId: string, title: string): Agent {
  return {
    capabilities: [],
    dir: "/workspaces/legion",
    host: "example-host-devbox",
    last_activity: null,
    last_seen: 1_700_000_000_000,
    machine_id: "example-host-devbox",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title,
  };
}

const openIssueAsk: Ask = {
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
  id: "ask-open",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Should this ship?",
  state: "open",
  waiting_on: "human",
  urgency: "med",
};

function issueWithExternalLink(url: string): IssueDetails {
  return { ...issue, external_links: [{ url }] };
}

/** The issue the file's stub is answering for, so the handlers below hand a panel that re-reads
 *  one of its documents the same document the test stubbed. */
let stubbedIssue: IssueDetails = issue;

/** Answers the issue page's reads of `nextIssue`, `asks` the issue's own ask list, which the
 *  margin reads, and answers what puts them back. */
function stubIssuePage(
  nextIssue: IssueDetails,
  asks: IssueAskRow[] = [],
  subscribers: Subscriber[] = [],
  state: UserIssueState = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
  agents: Agent[] = []
): () => void {
  const originalGetIssue = api.getIssue;
  const originalGetIssueEvents = api.getIssueEvents;
  const originalListIssueAsks = api.listIssueAsks;
  const originalListIssueAskThreads = api.listIssueAskThreads;
  const originalListComments = api.listComments;
  const originalListCommentThreads = api.listCommentThreads;
  const originalListIssueMessages = api.listIssueMessages;
  const originalListHandoffs = api.listHandoffs;
  const originalGetMyState = api.getMyState;
  const originalListAgents = api.listAgents;
  const originalListAgentStates = api.listAgentStates;
  const originalGetIssueSubscribers = api.getIssueSubscribers;
  const originalListProjects = api.listProjects;
  stubbedIssue = nextIssue;
  api.getIssue = async () => nextIssue;
  api.getMyState = async () => ({ "CORE-1": state });
  api.getIssueEvents = async () => [];
  // The Conversation builds its list from the issue's own asks, comments, messages and handoffs;
  // it asks the ask list for each thread, where the margin reads the same route without one, and
  // reads the comments a page of threads at a time, where the margin reads them in one list.
  api.listIssueAsks = async () => asks;
  api.listIssueAskThreads = async () => [];
  api.listComments = async () => [];
  api.listCommentThreads = async () => commentThreadPage([]);
  api.listIssueMessages = async () => [];
  api.listHandoffs = async () => [];
  api.listAgents = async () => agents;
  api.listAgentStates = statesOf(agents);
  api.getIssueSubscribers = async () => subscribers;
  // The repository control in Details also uses this list.
  api.listProjects = async () => [];
  return () => {
    api.getIssue = originalGetIssue;
    api.getMyState = originalGetMyState;
    api.getIssueEvents = originalGetIssueEvents;
    api.listIssueAsks = originalListIssueAsks;
    api.listIssueAskThreads = originalListIssueAskThreads;
    api.listComments = originalListComments;
    api.listCommentThreads = originalListCommentThreads;
    api.listIssueMessages = originalListIssueMessages;
    api.listHandoffs = originalListHandoffs;
    api.listAgents = originalListAgents;
    api.listAgentStates = originalListAgentStates;
    api.getIssueSubscribers = originalGetIssueSubscribers;
    api.listProjects = originalListProjects;
    stubbedIssue = issue;
  };
}

// The document the page re-reads is the one the stubbed issue carries.
beforeEach(() =>
  answerIssuePageReads((id) => (stubbedIssue.artifacts ?? []).find((each) => each.id === id))
);

function CurrentRoute() {
  const location = useLocation();
  return <output data-testid="current-route">{`${location.pathname}${location.search}`}</output>;
}

function renderIssuePage(
  path = "/issues/CORE-1",
  navigateTo?: string,
  seedText?: string,
  queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  })
) {
  const runtime = fakeDocumentRuntime({ text: seedText });
  // Each document connection is told once that it has synced: by the timer below if the page has
  // opened it by then, else by a row that waits for the connection and then calls
  // `syncOpenedDocuments` itself. The page opens a document's connection only once that document's
  // reads have answered, which can be after the timer.
  const told = new Set<ConnectionCallbacks>();
  const syncOpenedDocuments = () => {
    for (const callbacks of runtime.callbacks) {
      if (told.has(callbacks)) continue;
      told.add(callbacks);
      callbacks.onSynced();
    }
  };
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <DocumentRuntime.Provider value={runtime.runtime}>
            <MarginProvider>
              <CurrentRoute />
              {navigateTo === undefined ? null : (
                <Link to={navigateTo}>Navigate to test route</Link>
              )}
              <Routes>
                <Route path="/issues/:key/*" element={<IssuePage />} />
              </Routes>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  window.setTimeout(syncOpenedDocuments);
  return { ...view, runtime, syncOpenedDocuments };
}

/** The agents following the issue, opened as a reader does: the "⋯" menu's row, which says how
 *  many there are and which the header draws only once their read has answered (the design's
 *  Part 2, 11.3). The list stands under the header's first line, and nothing draws it until
 *  that press. */
async function openSubscribedAgents(count: number) {
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "More" }));
  const item = await screen.findByRole("button", { name: `Agents following ${count}` });
  expect(screen.queryByRole("region", { name: "Subscribed agents" })).not.toBeInTheDocument();
  await user.click(item);
  return screen.findByRole("region", { name: "Subscribed agents" });
}

async function expectCreator(label: string): Promise<HTMLElement> {
  const details = await openIssueDetails(userEvent.setup());
  // `AgentName` draws the name; the span around it carries the whole label as its `title`.
  const creator = await within(details).findByTitle(label);
  expect(creator.textContent).toBe(label);
  // The row says who opened the issue and when, the day after the name (step 9's review, fix
  // 19; the design's 11.2, About), so the name is where the value starts.
  expect(sidebarRow(details, "Opened by").textContent).toStartWith(`Opened by${label}`);
  return creator;
}

test("IssuePage shows a session creator's live title and personal-token owner", async () => {
  const restore = stubIssuePage(
    {
      ...issue,
      created_by: {
        id: "creator-session",
        kind: "session",
        origin: { session_title: "Stamped title" },
        owner: "sami",
      },
    },
    [],
    [],
    undefined,
    [
      {
        capabilities: [],
        dir: "/workspaces/chief-of-staff",
        host: "example-host-devbox",
        last_activity: null,
        last_seen: 1_700_000_000_000,
        machine_id: "example-host-devbox",
        open_asks: 0,
        roles: [],
        session_id: "creator-session",
        state: "live",
        title: "chief of staff",
      },
    ]
  );
  const view = renderIssuePage();

  try {
    const creator = await expectCreator("chief of staff (for sami)");
    expect(within(creator).getByRole("link", { name: "chief of staff" })).toHaveAttribute(
      "href",
      "/agents/creator-session/live"
    );
    expect(creator.querySelector("[data-agent-name]")?.getAttribute("data-agent-state")).toBe(
      "running"
    );
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage shows a human creator by login", async () => {
  const restore = stubIssuePage(issue);
  const view = renderIssuePage();

  try {
    const creator = await expectCreator("alice");
    expect(within(creator).queryByRole("link")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage omits creator metadata for historical issues", async () => {
  const restore = stubIssuePage({ ...issue, created_by: null });
  const view = renderIssuePage();

  try {
    await screen.findByText(issue.title);
    const details = await openIssueDetails(userEvent.setup());
    // Every field of the sidebar shows, its empty value said in words (the design's 11.2).
    expect(sidebarRow(details, "Opened by").textContent).toStartWith("Opened byUnknown");
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage's header warns when nobody holds the route, and adds nothing when it is live", async () => {
  // A route nobody holds stands on the header's own state line, which no reader can fold away.
  // The quieter markers stand in the sidebar's Messages go to row (the design's Part 2, 11.1
  // row 3 and 11.2).
  const stateRow = async () => screen.findByTestId("issue-state");
  const routeRow = async () =>
    sidebarRow(await openIssueDetails(userEvent.setup()), "Messages go to");

  const unheld = stubIssuePage({ ...issue, route: "role:sre", route_status: "no_holder" });
  const unheldView = renderIssuePage();
  try {
    const marker = within(await stateRow()).getByTestId("issue-route-unreachable");
    expect(marker).toHaveTextContent("role:sre:");
    expect(marker).toHaveTextContent("Messages on this issue reach nobody");
  } finally {
    unheldView.unmount();
    unheld();
  }

  const live = stubIssuePage({
    ...issue,
    route: "role:sre",
    route_status: "live",
    route_holder: "ses-sre",
  });
  const liveView = renderIssuePage();
  try {
    const row = await stateRow();
    expect(within(row).queryByTestId("issue-route-unreachable")).not.toBeInTheDocument();
    expect(within(await routeRow()).queryByTestId("issue-route-unknown")).not.toBeInTheDocument();
  } finally {
    liveView.unmount();
    live();
  }

  const unjudged = stubIssuePage({
    ...issue,
    route: "role:sre",
    route_status: "unknown",
    route_status_reason: "unreachable",
  });
  const unjudgedView = renderIssuePage();
  try {
    const route = await routeRow();
    expect(within(route).getByTestId("issue-route-unknown").textContent).toBe(
      "Route reach unknown"
    );
    expect(within(route).queryByTestId("issue-route-refilling")).not.toBeInTheDocument();
    expect(
      within(await stateRow()).queryByTestId("issue-route-unreachable")
    ).not.toBeInTheDocument();
  } finally {
    unjudgedView.unmount();
    unjudged();
  }

  // A listener that is refilling its agent list says so: the route is unknown for that reason,
  // never unheld.
  const refilling = stubIssuePage({
    ...issue,
    route: "role:sre",
    route_status: "unknown",
    route_status_reason: "refilling",
  });
  const refillingView = renderIssuePage();
  try {
    const route = await routeRow();
    expect(within(route).getByTestId("issue-route-refilling").textContent).toBe(
      `Route reach unknown: ${AGENT_LIST_REFILLING}`
    );
    expect(within(route).queryByTestId("issue-route-unknown")).not.toBeInTheDocument();
    expect(
      within(await stateRow()).queryByTestId("issue-route-unreachable")
    ).not.toBeInTheDocument();
  } finally {
    refillingView.unmount();
    refilling();
  }
});

/** The Repository list's trigger in the open sidebar `details`. */
const repositoryTrigger = (details: HTMLElement) => () =>
  within(details).getByRole("button", { name: pickNamed(`Repository of ${issue.key}`) });

/** Give the target a box. happy-dom otherwise lays out no scroll target. */
function watchWindowScrollTo(selector: string, top = 300) {
  const root = document.documentElement;
  const oldHeight = Object.getOwnPropertyDescriptor(root, "clientHeight");
  Object.defineProperty(root, "clientHeight", { configurable: true, value: 200 });
  const box = new DOMRect(0, top, 120, 40);
  const boxes = Object.assign([box], { item: (index: number) => (index === 0 ? box : null) });
  const rect = HTMLElement.prototype.getBoundingClientRect;
  const rects = HTMLElement.prototype.getClientRects;
  const bounds = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.matches(selector) ? box : rect.call(this);
  });
  const visible = spyOn(HTMLElement.prototype, "getClientRects").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.matches(selector) && this.closest("[hidden]") === null
      ? (boxes as DOMRectList)
      : rects.call(this);
  });
  const scroll = spyOn(window, "scrollBy").mockImplementation(() => {});
  return {
    restore() {
      scroll.mockRestore();
      visible.mockRestore();
      bounds.mockRestore();
      if (oldHeight === undefined) Reflect.deleteProperty(root, "clientHeight");
      else Object.defineProperty(root, "clientHeight", oldHeight);
    },
    scroll,
  };
}

test.each([300, 70])(
  "IssuePage scrolls to Code only if it is out of view (top %d)",
  async (top) => {
    const user = userEvent.setup();
    const restore = stubIssuePage({
      ...issue,
      external_links: [
        { url: "https://github.com/acme/widgets/pull/7" },
        { url: "https://github.com/acme/widgets/pull/8" },
      ],
    });
    answerRequests(
      http.get("/api/github/rest/repos/acme/widgets/pulls/7", () =>
        Response.json({ state: "open", title: "First change" })
      ),
      http.get("/api/github/rest/repos/acme/widgets/pulls/8", () =>
        Response.json({ state: "open", title: "Second change" })
      )
    );
    const view = renderIssuePage();
    try {
      const more = await screen.findByRole("link", { name: "+1 more" });
      const fold = issueSidebarFold();
      const code = document.getElementById("issue-sidebar-code");
      if (code === null) throw new Error("the Code group was not mounted");
      expect(fold).toHaveAttribute("aria-expanded", "false");
      expect(code).not.toBeVisible();
      const { scroll, restore: restoreScroll } = watchWindowScrollTo("#issue-sidebar-code", top);
      try {
        await user.click(more);
        await waitFor(() => expect(fold).toHaveAttribute("aria-expanded", "true"));
        expect(scroll.mock.calls).toEqual(top === 300 ? [[0, 140]] : []);
      } finally {
        restoreScroll();
      }
    } finally {
      view.unmount();
      restore();
    }
  }
);

test("IssuePage opens the folded sidebar on a refused assignee write", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const users = spyOn(api, "listUsers").mockResolvedValue([{ login: "alice" }]);
  const save = Promise.withResolvers<IssueDetails>();
  const patch = answerIssuePatches().mockReturnValue(save.promise);
  const view = renderIssuePage();
  try {
    const details = await openIssueDetails(user);
    const assignee = sidebarRow(details, "Assignee");
    await pickIn(
      user,
      () => within(assignee).getByRole("button", { name: /^Assignee of CORE-1\b/ }),
      "alice"
    );
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    const fold = issueSidebarFold();
    await user.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");

    await act(async () =>
      save.reject(new ApiError(400, { code: "INVALID_ISSUE", error: "Assignee refused" }))
    );
    await waitFor(() => expect(fold).toHaveAttribute("aria-expanded", "true"));
    expect(within(assignee).getByRole("alert")).toHaveTextContent("Assignee refused");
  } finally {
    view.unmount();
    patch.mockRestore();
    users.mockRestore();
    restore();
  }
});

test("IssuePage keeps keyboard focus on More after picking Agents following", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue, [], [subscriber("0123456789abcdef", "Planner")]);
  const view = renderIssuePage();
  try {
    const more = await screen.findByRole("button", { name: "More" });
    await user.click(more);
    await user.tab();
    expect(screen.getByRole("button", { name: "Agents following 1" })).toHaveFocus();
    await user.keyboard("{Enter}");

    expect(await screen.findByRole("region", { name: "Subscribed agents" })).toBeVisible();
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage Escape closes the title editor without also closing Agents following", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue, [], [subscriber("0123456789abcdef", "Planner")]);
  const view = renderIssuePage();
  try {
    const subscribers = await openSubscribedAgents(1);
    await user.click(screen.getByRole("button", { name: "Edit title" }));
    expect(screen.getByRole("textbox", { name: "Issue title" })).toHaveFocus();
    await user.keyboard("{Escape}");

    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
    expect(subscribers).toBeVisible();
  } finally {
    view.unmount();
    restore();
  }
});

test.each(["Parent", "Message route"] as const)(
  "IssuePage Escape closes the %s editor without also closing Agents following",
  async (box) => {
    const user = userEvent.setup();
    const restore = stubIssuePage(issue, [], [subscriber("0123456789abcdef", "Planner")]);
    const view = renderIssuePage();
    try {
      const subscribers = await openSubscribedAgents(1);
      if (box === "Parent") {
        await user.click(screen.getByRole("button", { name: "More" }));
        await user.click(await screen.findByRole("button", { name: "Set the parent" }));
      } else {
        const sidebar = await openIssueDetails(user);
        await user.click(
          within(sidebar).getByRole("button", { name: "Messages default to no route" })
        );
      }
      expect(await screen.findByRole("textbox", { name: box })).toHaveFocus();
      await user.keyboard("{Escape}");

      expect(screen.queryByRole("textbox", { name: box })).not.toBeInTheDocument();
      expect(subscribers).toBeVisible();
    } finally {
      view.unmount();
      restore();
    }
  }
);

test("IssuePage waits for the projects read before naming the inherited repository source", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({ ...issue, parent: "CORE-2", resolved_repo: "acme/widgets" });
  const projects = Promise.withResolvers<Project[]>();
  const read = spyOn(api, "listProjects").mockReturnValue(projects.promise);
  const view = renderIssuePage();
  try {
    const details = await openIssueDetails(user);
    const repository = repositoryTrigger(details);
    await waitFor(() => expect(read).toHaveBeenCalled());
    expect(repository()).toHaveAccessibleDescription("acme/widgets");
    expect(within(details).queryByText("from CORE-2")).not.toBeInTheDocument();

    projects.resolve([
      {
        created_at: issue.created_at,
        default_repo: "acme/widgets",
        gated_steps: [],
        key: "CORE",
        name: "Core",
        open_asks: 0,
        proven_sessions: false,
      },
    ]);
    await waitFor(() =>
      expect(repository()).toHaveAccessibleDescription("acme/widgets, from the project")
    );
    expect(within(details).getByText("from the project")).toBeVisible();
  } finally {
    view.unmount();
    read.mockRestore();
    restore();
  }
});

// A write Dispatch refuses while the sidebar is folded away (761 to 1279 px) opens the fold to the
// row that holds the refusal, so a write refused out of sight is never lost (the plan's Review
// Focus 2; the design's Part 2, 11.6). The header holds no list of refusals of its own.
test("IssuePage opens the folded sidebar to the row whose write Dispatch refused while it was folded", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const view = renderIssuePage();
  try {
    const details = await openIssueDetails(user);
    await pickRepo(user, repositoryTrigger(details), "zed/elsewhere");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));

    const fold = issueSidebarFold();
    await user.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(details).not.toBeVisible();

    const row = sidebarRow(details, "Repository");
    const { scroll, restore: restoreScroll } = watchWindowScrollTo(
      '[data-sidebar-row="Repository"]'
    );
    // Let a frame be due before React's next commit, to check that scrolling waits for the
    // fold's DOM to open rather than depending on the timing of a frame callback.
    const frame = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
      callback(performance.now());
      return 0;
    });
    try {
      await act(async () =>
        save.reject(
          new ApiError(400, { code: "INVALID_ISSUE", error: "repo zed/elsewhere is not allowed" })
        )
      );
      await waitFor(() => expect(fold).toHaveAttribute("aria-expanded", "true"));
      expect(details).toBeVisible();
      expect(scroll.mock.calls).toEqual([[0, 140]]);
    } finally {
      frame.mockRestore();
      restoreScroll();
    }
    expect(within(row).getByRole("alert")).toHaveTextContent("repo zed/elsewhere is not allowed");
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

// A name that is no `owner/name` is refused in the open Repository list, under its options, and
// writes nothing. Folding the sidebar is a press outside the list, which closes it with the
// typed text given up; that refusal is no write Dispatch refused, so the fold stays closed.
test("IssuePage's folded sidebar stays folded over a name the open Repository list refused, which wrote nothing", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue(issue);
  const view = renderIssuePage();
  try {
    const details = await openIssueDetails(user);
    const trigger = repositoryTrigger(details);
    await user.click(trigger());
    const panel = within(panelOf(trigger()));
    await user.click(panel.getByRole("combobox"));
    await user.paste("not a repository");
    await user.keyboard("{Enter}");
    expect(panel.getByText("Write the repository as owner/name.")).toBeVisible();

    const fold = issueSidebarFold();
    await user.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(details).not.toBeVisible();
    expect(
      screen.queryByRole("listbox", { name: `Repository of ${issue.key} options` })
    ).toBeNull();
    await afterFrameAndTasks();
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

// A repository write Dispatch refuses shows its words and a Retry in its row. A refusal the reader
// has seen there does not open the fold again once they fold the sidebar over it, and it waits in
// its row, with its Retry, for the fold to open.
test("IssuePage keeps a refused repository write's words and Retry in its row while the reader folds the sidebar over it", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, { code: "INVALID_ISSUE", error: "repo zed/elsewhere is not allowed" })
  );
  const view = renderIssuePage();
  try {
    const details = await openIssueDetails(user);
    await pickRepo(user, repositoryTrigger(details), "zed/elsewhere");
    const row = sidebarRow(details, "Repository");
    expect(await within(row).findByRole("alert")).toHaveTextContent(
      "repo zed/elsewhere is not allowed"
    );
    expect(within(row).getByRole("button", { name: "Retry" })).toBeDefined();

    await closeIssueDetails(user);
    await afterFrameAndTasks();
    expect(issueSidebarFold()).toHaveAttribute("aria-expanded", "false");
    expect(details).not.toBeVisible();

    await user.click(issueSidebarFold());
    expect(within(row).getByRole("alert")).toHaveTextContent("repo zed/elsewhere is not allowed");
    expect(within(row).getByRole("button", { name: "Retry" })).toBeDefined();
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

// A failed read is no refusal: the priorities that could not be read say so in their row, and
// the sidebar folded over it stays folded.
test("IssuePage keeps a failed read of the priorities in its sidebar row, and the folded sidebar stays folded", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({
    ...issue,
    advances: [{ id: "priority-1", inherited: false }],
  } as IssueDetails);
  const priorities = spyOn(api, "listPriorities").mockRejectedValue(
    new ApiError(500, { code: "SERVER_ERROR", error: "boom" })
  );
  const view = renderIssuePage();
  try {
    const details = await openIssueDetails(user);
    const row = sidebarRow(details, "Advances");
    expect(await within(row).findByText("Could not load the priorities.")).toBeDefined();
    await closeIssueDetails(user);
    expect(details).not.toBeVisible();
    await afterFrameAndTasks();
    expect(issueSidebarFold()).toHaveAttribute("aria-expanded", "false");
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

// The priorities' picker saves what it staged as it closes, whichever way it closes (#4316). A
// press on the sidebar's fold is a press outside it, so folding the sidebar over an open picker
// closes the picker first and saves its pick: the reader loses nothing they ticked, and the
// groups fold away with no picker left open in them.
test("IssuePage's sidebar, folded over an open priorities picker, closes the picker and saves its pick", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const priorities = spyOn(api, "listPriorities").mockResolvedValue({
    priorities: [{ id: "priority-1", order: 1, project: "CORE", title: "Ship the layout rule" }],
  } as never);
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    advances: [{ id: "priority-1", inherited: false }],
  });
  const view = renderIssuePage();
  try {
    const details = await openIssueDetails(user);
    const row = sidebarRow(details, "Advances");
    // In a row of Details the trigger says what it adds while the issue advances none, with
    // the issue's key in its name (the design's 11.2, Where it sits; step 9's review, fix 29);
    // "Edit priorities" is its name everywhere else.
    await user.click(within(row).getByRole("button", { name: "Add a priority to CORE-1" }));
    await user.click(await screen.findByRole("option", { name: /Ship the layout rule/ }));

    await closeIssueDetails(user);
    expect(screen.queryByRole("listbox", { name: "Priorities options" })).toBeNull();
    expect(details).not.toBeVisible();
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue.mock.calls[0]?.[1]).toMatchObject({ advances: ["priority-1"] });
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

// The route's warnings speak for the saved route: they hide only while a route save is in
// flight, and a refused save leaves the saved route, so its warning is back at once, with the
// sidebar open or folded.
test("IssuePage hides the route's warning only while a route save is in flight, and shows it again when the save is refused", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({ ...issue, route: "role:sre", route_status: "no_holder" });
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const view = renderIssuePage();
  try {
    const stateRow = await screen.findByTestId("issue-state");
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Messages default to role:sre" }));
    const routeInput = await screen.findByLabelText("Message route");
    await user.clear(routeInput);
    await user.type(routeInput, "role:other");
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toBeDefined();

    await user.click(screen.getByRole("button", { name: "Save route" }));
    await waitFor(() =>
      expect(within(stateRow).queryByTestId("issue-route-unreachable")).not.toBeInTheDocument()
    );

    save.reject(new Error("The route was refused."));
    await waitFor(() =>
      expect(within(stateRow).getByTestId("issue-route-unreachable")).toBeDefined()
    );
    await closeIssueDetails(user);
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toHaveTextContent(
      "Messages on this issue reach nobody"
    );
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});
// A route save that lands with no answer kept by Dispatch is read back with the issue: until
// that read returns, the issue the page holds still names the route before the save, and the
// warnings must not judge that old route as the saved one (dispatch://INFRA-5200). They come back
// for the route the read brings.
test("IssuePage hides the route's warnings after a save with no answer until the issue is read again", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({ ...issue, route: "role:sre", route_status: "no_holder" });
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new AnswerNotKeptError(IDEMPOTENCY_ANSWER_NOT_KEPT, 200, "Dispatch did not keep the answer")
  );
  const view = renderIssuePage();
  try {
    const stateRow = await screen.findByTestId("issue-state");
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toBeDefined();
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Messages default to role:sre" }));
    const routeInput = await screen.findByLabelText("Message route");
    await user.clear(routeInput);
    await user.type(routeInput, "role:other");

    // The read the save starts is held, so the page keeps the issue as it was.
    const reread = Promise.withResolvers<IssueDetails>();
    api.getIssue = () => reread.promise;
    await user.click(screen.getByRole("button", { name: "Save route" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Messages default to role:other" })).toBeDefined()
    );
    expect(within(stateRow).queryByTestId("issue-route-unreachable")).not.toBeInTheDocument();

    reread.resolve({ ...issue, last_seq: 251, route: "role:other", route_status: "no_holder" });
    await waitFor(() =>
      expect(within(stateRow).getByTestId("issue-route-unreachable")).toHaveTextContent(
        "role:other"
      )
    );
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

// The route editor lives in the sidebar, which stays mounted while it is folded away, so an
// edit not saved lives through a fold and the groups open as the reader left them
// (`SidebarFold`). The header's warning speaks for the saved route throughout, and nothing is
// written.
test("IssuePage's sidebar, folded over a route edit not saved, keeps the edit and shows the route's warning", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({ ...issue, route: "role:sre", route_status: "no_holder" });
  const patchIssue = answerIssuePatches().mockResolvedValue(issue);
  const view = renderIssuePage();
  try {
    const stateRow = await screen.findByTestId("issue-state");
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toBeDefined();

    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Messages default to role:sre" }));
    const routeInput = await screen.findByLabelText("Message route");
    await user.clear(routeInput);
    await user.type(routeInput, "role:draft");
    // A draft changes nothing saved, so the saved route's warning stays on the header.
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toBeDefined();

    const fold = issueSidebarFold();
    await user.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toHaveTextContent(
      "Messages on this issue reach nobody"
    );

    // Opened again, the row holds the edit the reader left in it, and the saved route is still
    // what the header judges.
    await user.click(fold);
    expect(await screen.findByDisplayValue("role:draft")).toBeDefined();
    expect(
      screen.queryByRole("button", { name: "Messages default to role:sre" })
    ).not.toBeInTheDocument();
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

// A route whose holder has missed its heartbeats is neither unreachable nor unjudged: the
// listener judged it and said the session is stalled, and what is sent to the issue waits for
// it. Folding that into either of the other two markers tells a reader to re-staff a role that
// is still held, or hides that anything is wrong at all (dispatch://INFRA-392).
test("IssuePage marks an unresponsive route holder apart from an unheld and a refilling route", async () => {
  const routeRow = async () =>
    sidebarRow(await openIssueDetails(userEvent.setup()), "Messages go to");

  const stalled = stubIssuePage({
    ...issue,
    route: "role:sre",
    route_status: "holder_unresponsive",
    route_holder: "ses-sre",
  });
  const stalledView = renderIssuePage();
  try {
    const row = await routeRow();
    const marker = within(row).getByTestId("issue-route-unresponsive");
    expect(marker).toHaveTextContent("role:sre:");
    expect(marker).toHaveTextContent("Unresponsive, still reached");
    expect(marker.getAttribute("title")).toContain("waits until it answers");
    expect(
      within(await screen.findByTestId("issue-state")).queryByTestId("issue-route-unreachable")
    ).not.toBeInTheDocument();
    expect(within(row).queryByTestId("issue-route-unknown")).not.toBeInTheDocument();
    expect(within(row).queryByTestId("issue-route-refilling")).not.toBeInTheDocument();
  } finally {
    stalledView.unmount();
    stalled();
  }

  // The other two states leave this marker off, so the three never read as one another.
  for (const reach of [
    { route_status: "no_holder" } as const,
    { route_status: "unknown", route_status_reason: "refilling" } as const,
  ]) {
    const other = stubIssuePage({ ...issue, route: "role:sre", ...reach });
    const otherView = renderIssuePage();
    try {
      expect(
        within(await routeRow()).queryByTestId("issue-route-unresponsive")
      ).not.toBeInTheDocument();
    } finally {
      otherView.unmount();
      other();
    }
  }
});

test("IssuePage omits creator metadata when an issue response omits it", async () => {
  // IssueDetails models the supported wire contract; this fixture probes a future raw response
  // that omits the optional value rather than serializing it as null.
  const issueWithoutCreator = { ...issue, created_by: undefined } as unknown as IssueDetails;
  const restore = stubIssuePage(issueWithoutCreator);
  const view = renderIssuePage();

  try {
    await screen.findByText(issue.title);
    const details = await openIssueDetails(userEvent.setup());
    expect(sidebarRow(details, "Opened by").textContent).toStartWith("Opened byUnknown");
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage shows subscribed agents with their title and their running state from the agent registry", async () => {
  const restore = stubIssuePage(
    issue,
    [],
    [
      subscriber("0123456789abcdef", "Planner (live)", true),
      // The subscribers endpoint's own `live` is a second snapshot of the listener; the chip
      // shows the registry's state, as every agent on the page does.
      subscriber("fedcba9876543210", "Historical (offline)", true),
    ],
    undefined,
    [listedAgent("0123456789abcdef", "Planner (live)")]
  );
  const view = renderIssuePage();

  try {
    const subscribed = await openSubscribedAgents(2);
    expect(within(subscribed).getAllByRole("listitem")).toHaveLength(2);
    const planner = within(subscribed).getByRole("link", { name: "Planner (live)" });
    expect(planner).toHaveAttribute("href", "/agents/0123456789abcdef/live");
    expect(planner.closest("[title]")?.getAttribute("title")).toBe("0123456789abcdef");
    expect(within(subscribed).getByRole("link", { name: "Historical (offline)" })).toBeDefined();
    const states = () =>
      [...subscribed.querySelectorAll("[data-agent-name]")].map((agent) => [
        agent.getAttribute("data-agent-name"),
        agent.getAttribute("data-agent-state"),
      ]);
    await waitFor(() =>
      expect(states()).toEqual([
        ["0123456789abcdef", "running"],
        ["fedcba9876543210", "not-running"],
      ])
    );
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage disables Unsubscribe and explains why for a subscriber reachable only via a broader wildcard", async () => {
  const restore = stubIssuePage(
    issue,
    [],
    [
      {
        last_seen: 1,
        live: true,
        removable: false,
        session_id: "0123456789abcdef",
        title: "Wide",
        topics: ["notifications.dispatch.>"],
        via: "notifications.dispatch.>",
      },
    ]
  );
  const view = renderIssuePage();

  try {
    const subscribed = await openSubscribedAgents(1);
    expect(within(subscribed).getByText("via notifications.dispatch.>")).toBeDefined();
    const unsubscribeButton = within(subscribed).getByRole("button", { name: "Unsubscribe" });
    expect(unsubscribeButton).toHaveProperty("disabled", true);
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage shortens a subscriber id when its title is blank", async () => {
  const restore = stubIssuePage(issue, [], [subscriber("0123456789abcdef", " ")]);
  const view = renderIssuePage();

  try {
    const subscribed = await openSubscribedAgents(1);
    const label = within(subscribed).getByText("session:01234567…");
    expect(label.closest("[title]")?.getAttribute("title")).toBe("0123456789abcdef");
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage hides the Subscribed agents header when there are no subscribers", async () => {
  const restore = stubIssuePage(issue);
  const view = renderIssuePage();

  try {
    await screen.findByText(issue.title);
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: "Subscribed agents" })).not.toBeInTheDocument()
    );
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage lists project labels with issue labels selected and filters them", async () => {
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["bug"] };
  const restore = stubIssuePage(labeledIssue);
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([
    { ...labeledIssue, open_asks: 0 },
    { ...issue, key: "CORE-2", labels: ["frontend", "backend"], open_asks: 0 },
    { ...issue, key: "CORE-3", labels: ["docs"], open_asks: 0 },
  ]);
  const view = renderIssuePage();

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Edit labels" }));
    const input = await screen.findByRole("combobox", { name: "Search or create label" });
    await waitFor(() => expect(listIssues).toHaveBeenCalledWith({ project: "CORE" }));
    expect(screen.getByRole("option", { name: "bug" })).toHaveAttribute("aria-selected", "true");
    // "frontend" is a label of the project's list, which the picker draws once that request has
    // answered, not when it is made; "bug" is the issue's own and is drawn at once.
    expect(await screen.findByRole("option", { name: "frontend" })).toHaveAttribute(
      "aria-selected",
      "false"
    );

    await user.click(input);
    await user.paste("front");

    expect(screen.getByRole("option", { name: "frontend" })).toBeDefined();
    expect(screen.queryByRole("option", { name: "backend" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    listIssues.mockRestore();
    restore();
  }
});

test("IssuePage creates a label from the multi-select and saves the final draft once on close", async () => {
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["bug"] };
  const restore = stubIssuePage(labeledIssue);
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([
    { ...labeledIssue, open_asks: 0 },
    { ...issue, key: "CORE-2", labels: ["frontend"], open_asks: 0 },
  ]);
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...labeledIssue,
    labels: ["bug", "urgent"],
  });
  const view = renderIssuePage();

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Edit labels" }));
    const input = await screen.findByRole("combobox", { name: "Search or create label" });
    await user.click(input);
    await user.paste("urgent");
    await user.keyboard("{Enter}");

    expect(screen.getByRole("option", { name: "urgent" })).toHaveAttribute("aria-selected", "true");
    await user.click(screen.getByRole("button", { name: "Edit labels" }));

    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { labels: ["bug", "urgent"] }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    listIssues.mockRestore();
    restore();
  }
});

test("IssuePage shows the labels the server stored after a save, so s and ſ show as one", async () => {
  // Dispatch keeps two labels as one where Go's `strings.EqualFold` matches them, and it matches
  // "ſ" (U+017F) with "s". The editor compares labels with `toLowerCase`, which keeps them apart,
  // so it sends both. The page must then show the labels in Dispatch's answer, not its own draft.
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["s"] };
  const restore = stubIssuePage(labeledIssue);
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([
    { ...labeledIssue, open_asks: 0 },
  ]);
  // The test holds the answer until the save shows as in flight. Before the answer lands, the
  // closed editor shows the issue's old labels. A check made then passes with any answer.
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const view = renderIssuePage();

  try {
    await openIssueDetails(user);
    const trigger = await screen.findByRole("button", { name: "Edit labels" });
    await user.click(trigger);
    const input = await screen.findByRole("combobox", { name: "Search or create label" });
    await user.click(input);
    await user.paste("\u017f");
    await user.keyboard("{Enter}");

    expect(screen.getByRole("option", { name: "\u017f" })).toHaveAttribute("aria-selected", "true");
    await user.click(trigger);

    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { labels: ["s", "\u017f"] }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(trigger).toHaveTextContent("Saving labels…"));
    await act(async () => {
      save.resolve({ ...labeledIssue, labels: ["s"] });
      await save.promise;
    });
    // The save ends only after its answer is in the issue's cache.
    await waitFor(() => expect(trigger).not.toHaveTextContent("Saving labels…"));

    const row = screen.getByTestId("issue-labels");
    expect(within(row).getByText("s")).toBeDefined();
    expect(within(row).queryByText("\u017f")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    listIssues.mockRestore();
    restore();
  }
});

test("IssuePage does not save after a label is toggled off and back on", async () => {
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["bug", "api"] };
  const restore = stubIssuePage(labeledIssue);
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([
    { ...labeledIssue, open_asks: 0 },
  ]);
  const patchIssue = answerIssuePatches().mockResolvedValue(labeledIssue);
  const view = renderIssuePage();

  try {
    await openIssueDetails(user);
    const trigger = await screen.findByRole("button", { name: "Edit labels" });
    await user.click(trigger);
    await screen.findByRole("combobox", { name: "Search or create label" });
    await user.click(screen.getByRole("option", { name: "bug" }));
    await act(async () => {
      await Promise.resolve();
    });
    await user.click(screen.getByRole("option", { name: "bug" }));
    await user.click(trigger);
    await act(async () => {
      await Promise.resolve();
    });

    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    listIssues.mockRestore();
    restore();
  }
});

test("IssuePage returns focus to the label trigger when Escape closes an unchanged draft", async () => {
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["bug"] };
  const restore = stubIssuePage(labeledIssue);
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([
    { ...labeledIssue, open_asks: 0 },
  ]);
  const patchIssue = answerIssuePatches().mockResolvedValue(labeledIssue);
  const view = renderIssuePage();

  try {
    await openIssueDetails(user);
    const trigger = await screen.findByRole("button", { name: "Edit labels" });
    await user.click(trigger);
    await screen.findByRole("combobox", { name: "Search or create label" });
    await user.keyboard("{Escape}");

    expect(screen.queryByRole("listbox", { name: "Label options" })).not.toBeInTheDocument();
    expect(document.activeElement === trigger).toBe(true);
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    listIssues.mockRestore();
    restore();
  }
});

// A single key whose header control is held does nothing and is not offered: while the labels'
// save is out their trigger is held (`aria-disabled`, `IssueLabels`), so `l` opens no labels
// list, the shortcut help lists `Edit labels` as not applying now, and the palette offers no row
// for it. Once the save lands the key is offered again.
test("IssuePage offers no `l` while the labels trigger is held by its save, and `l` opens nothing", async () => {
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["bug"] };
  const restore = stubIssuePage(labeledIssue);
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([
    { ...labeledIssue, open_asks: 0 },
  ]);
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
  const view = renderIssuePage();
  const labelsKey = () =>
    appKeymap.describe().find((entry) => entry.scope === "issue" && entry.id === "labels");

  try {
    // The labels stand in the page's sidebar (the design's 11.2), which this width folds under
    // the header, as every other row of this file that reaches them opens it.
    await openIssueDetails(user);
    const trigger = await screen.findByRole("button", { name: "Edit labels" });
    expect(labelsKey()?.enabled).toBe(true);
    await user.click(trigger);
    await screen.findByRole("combobox", { name: "Search or create label" });
    await user.click(screen.getByRole("option", { name: "bug" }));
    await user.click(trigger);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { labels: [] }, keyedAttempt)
    );
    await waitFor(() => expect(trigger).toHaveAttribute("aria-disabled", "true"));

    await user.keyboard("l");
    expect(
      screen.queryByRole("combobox", { name: "Search or create label" })
    ).not.toBeInTheDocument();
    expect(labelsKey()?.enabled).toBe(false);
    expect(appKeymap.actions().some((action) => action.id === "labels")).toBe(false);

    await act(async () => save.resolve({ ...labeledIssue, labels: [] }));
    await waitFor(() => expect(trigger).not.toHaveAttribute("aria-disabled"));
    expect(labelsKey()?.enabled).toBe(true);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    listIssues.mockRestore();
    restore();
  }
});

// The labels stand in the sidebar, which this width folds under the header (761 to 1279 px). A
// folded row's trigger is in a `hidden` box, where a press of it would open a list nobody sees,
// so `l` is offered only once the fold is open.
test("IssuePage offers no `l` while the sidebar is folded, and offers it once the fold opens", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({ ...issue, labels: ["bug"] });
  const view = renderIssuePage();
  const labelsKey = () =>
    appKeymap.describe().find((entry) => entry.scope === "issue" && entry.id === "labels");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    await waitFor(() => expect(document.querySelector("[data-issue-sidebar]")).not.toBeNull());
    expect(issueSidebarFold()).toHaveAttribute("aria-expanded", "false");
    expect(labelsKey()?.enabled).toBe(false);
    await user.keyboard("l");
    expect(screen.queryByRole("combobox", { name: "Search or create label" })).toBeNull();

    await openIssueDetails(user);
    await screen.findByRole("button", { name: "Edit labels" });
    expect(labelsKey()?.enabled).toBe(true);
  } finally {
    view.unmount();
    restore();
  }
});

// `e` presses the header's Edit title button, the control a click reaches, and the button opens
// the title's editor with the focus in it. The key is the binding's and not text, so the editor
// holds the title as it was.
test("IssuePage's `e` opens the title's editor through the Edit title button", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const view = renderIssuePage();

  try {
    const edit = await screen.findByRole("button", { name: "Edit title" });
    let presses = 0;
    edit.addEventListener("click", () => {
      presses += 1;
    });
    await user.keyboard("e");
    const editor = await screen.findByRole("textbox", { name: "Issue title" });
    expect(editor).toHaveFocus();
    expect(editor).toHaveValue(issue.title);
    expect(presses).toBe(1);
  } finally {
    view.unmount();
    restore();
  }
});

// The issue's Assignee is an option list's trigger, which takes the keys a select takes. It
// opens the list on a typed character, with that character as the list's search, so a digit
// or a letter of a page binding typed on the closed trigger does nothing else on the page: no
// priority, no title editor, no labels list, no pin, no tab chord. The same digit pressed on the
// page writes the priority, which shows the binding was there to fire. The pick stands in the
// page's sidebar now (the design's 11.2), which this width folds under the header.
test("IssuePage takes a digit or a binding's letter typed on the closed Assignee trigger as the list's search, and the digit writes the priority from the page", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, priority: 3 });
  // Reaching for the trigger reads the people it lists.
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([]);
  const view = renderIssuePage();

  try {
    const sidebar = await openIssueDetails(user);
    const assignee = within(sidebar).getByRole("button", { name: /^Assignee of CORE-1\b/ });
    // Focused with no press, so the trigger's list stays shut: a closed trigger is the case.
    await act(async () => assignee.focus());
    expect(document.activeElement === assignee).toBe(true);
    for (const [keys, typed] of [
      ["2", "2"],
      ["e", "e"],
      ["l", "l"],
      ["t", "t"],
      ["{Shift>}P{/Shift}", "P"],
    ] as const) {
      await user.keyboard(keys);
      const search = await screen.findByRole("combobox", { name: "Search people" });
      expect((search as HTMLInputElement).value, typed).toBe(typed);
      expect(screen.queryByRole("textbox", { name: "Issue title" }), typed).toBeNull();
      expect(screen.queryByRole("combobox", { name: "Search or create label" }), typed).toBeNull();
      await user.keyboard("{Escape}");
      expect(document.activeElement === assignee, typed).toBe(true);
    }
    expect(screen.getByRole("button", { name: "Pin issue" })).toBeTruthy();
    expect(screen.getByRole("tab", { name: "Spec", selected: true })).toBeTruthy();
    await act(async () => assignee.blur());
    await user.keyboard("3");

    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 3 }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    listUsers.mockRestore();
    restore();
  }
});

test("IssuePage shows a retryable error and hides the section when the subscribers lookup fails", async () => {
  const restore = stubIssuePage(issue);
  api.getIssueSubscribers = async () => {
    throw new Error("Envoy unavailable");
  };
  const view = renderIssuePage();

  try {
    await screen.findByText(issue.title);
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: "Subscribed agents" })).not.toBeInTheDocument()
    );
    await screen.findByText("Subscribed agents unavailable — Envoy listener unreachable.");
  } finally {
    view.unmount();
    restore();
  }
});

// A refilling agent list is not an unreachable listener, and a failed read counts nobody: the
// "⋯" menu leaves Agents following out rather than say the issue has no subscribers.
test("IssuePage says the agent list is refilling and offers no Agents following from a failed read", async () => {
  const restore = stubIssuePage(issue);
  api.getIssueSubscribers = async () => {
    throw new ApiError(503, { code: "ENVOY_REFILLING", error: AGENT_LIST_REFILLING });
  };
  const view = renderIssuePage();

  try {
    await screen.findByText(issue.title);
    const notice = await screen.findByTestId("agent-list-refilling");
    expect(notice.textContent).toBe(AGENT_LIST_REFILLING);
    expect(
      screen.queryByText("Subscribed agents unavailable — Envoy listener unreachable.")
    ).not.toBeInTheDocument();
    await userEvent.setup().click(screen.getByRole("button", { name: "More" }));
    expect(screen.queryByRole("button", { name: /^Agents following/ })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage unsubscribes an agent after confirming the dialog", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  let currentSubscribers = [subscriber("0123456789abcdef", "Planner (live)")];
  api.getIssueSubscribers = async () => currentSubscribers;
  const unsubscribeCalls: [string, string][] = [];
  api.unsubscribeIssueSession = async (key, sessionId) => {
    unsubscribeCalls.push([key, sessionId]);
    currentSubscribers = [];
  };
  const view = renderIssuePage();

  try {
    const subscribed = await openSubscribedAgents(1);
    await within(subscribed).findByText("Planner (live)");
    await user.click(within(subscribed).getByRole("button", { name: "Unsubscribe" }));

    const dialog = await screen.findByRole("dialog", { name: "Unsubscribe" });
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));

    await waitFor(() => expect(unsubscribeCalls).toEqual([["CORE-1", "0123456789abcdef"]]));
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: "Subscribed agents" })).not.toBeInTheDocument()
    );
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage cancels an unsubscribe confirmation without calling the mutation", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue, [], [subscriber("0123456789abcdef", "Planner (live)")]);
  let unsubscribeCalled = false;
  api.unsubscribeIssueSession = async () => {
    unsubscribeCalled = true;
  };
  const view = renderIssuePage();

  try {
    const subscribed = await openSubscribedAgents(1);
    await user.click(within(subscribed).getByRole("button", { name: "Unsubscribe" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(unsubscribeCalled).toBe(false);
    expect(within(subscribed).getByText("Planner (live)")).toBeDefined();
  } finally {
    view.unmount();
    restore();
  }
});

const prTitleOnPullRequest = { check_suite_id: 10, event: "pull_request", name: "PR Title" };

for (const fixture of [
  {
    checkRuns: [{ check_suite: { id: 10 }, conclusion: "success", status: "completed" }],
    checks: "success",
    name: "success checks",
    workflowRuns: [prTitleOnPullRequest],
  },
  {
    checkRuns: [{ check_suite: { id: 10 }, conclusion: "failure", status: "completed" }],
    checks: "failure",
    name: "failure checks",
    workflowRuns: [prTitleOnPullRequest],
  },
  {
    checkRuns: [{ check_suite: { id: 10 }, conclusion: null, status: "in_progress" }],
    checks: "pending",
    name: "pending checks",
    workflowRuns: [prTitleOnPullRequest],
  },
  // A run a newer run of the same check, workflow and event replaced does not count, as GitHub's
  // merge reads it.
  {
    checkRuns: [
      { check_suite: { id: 10 }, conclusion: "cancelled", id: 1, status: "completed" },
      { check_suite: { id: 11 }, conclusion: "success", id: 3, status: "completed" },
      { check_suite: { id: 12 }, conclusion: "success", id: 2, name: "lint", status: "completed" },
    ],
    checks: "success",
    name: "a cancelled check its newer run passed",
    workflowRuns: [
      prTitleOnPullRequest,
      { ...prTitleOnPullRequest, check_suite_id: 11 },
      { check_suite_id: 12, event: "pull_request", name: "CI" },
    ],
  },
  // A failed run of one event still blocks beside a passing run of the same check on another.
  {
    checkRuns: [
      { check_suite: { id: 10 }, conclusion: "failure", id: 1, status: "completed" },
      { check_suite: { id: 11 }, conclusion: "success", id: 2, status: "completed" },
    ],
    checks: "failure",
    name: "a check failed for one event and passed for another",
    workflowRuns: [
      prTitleOnPullRequest,
      { ...prTitleOnPullRequest, check_suite_id: 11, event: "pull_request_review" },
    ],
  },
  // GitHub leaves a run whose event it does not evaluate out of a pull request's checks (an inline
  // review comment's run on sjawhar/legion#2234 and #2059): its failure or wait does not count.
  {
    checkRuns: [
      { check_suite: { id: 10 }, conclusion: "success", id: 1, status: "completed" },
      { check_suite: { id: 11 }, conclusion: "failure", id: 2, status: "completed" },
      { check_suite: { id: 12 }, conclusion: null, id: 3, status: "queued" },
    ],
    checks: "success",
    name: "a failed and a waiting check of an event GitHub does not evaluate",
    workflowRuns: [
      prTitleOnPullRequest,
      { ...prTitleOnPullRequest, check_suite_id: 11, event: "pull_request_review_comment" },
      { ...prTitleOnPullRequest, check_suite_id: 12, event: "workflow_dispatch" },
    ],
  },
  // A check run no workflow run made (an external App's) is its name and App: the App's newer run
  // replaces its older one.
  {
    checkRuns: [
      {
        app: { id: 50 },
        check_suite: { id: 20 },
        conclusion: "failure",
        id: 1,
        status: "completed",
      },
      {
        app: { id: 50 },
        check_suite: { id: 21 },
        conclusion: "success",
        id: 2,
        status: "completed",
      },
    ],
    checks: "success",
    name: "an external App's failed check its newer run passed",
    workflowRuns: [prTitleOnPullRequest],
  },
  // The same check name from two Apps is two checks: one App's failure still blocks.
  {
    checkRuns: [
      {
        app: { id: 50 },
        check_suite: { id: 20 },
        conclusion: "failure",
        id: 1,
        status: "completed",
      },
      {
        app: { id: 51 },
        check_suite: { id: 21 },
        conclusion: "success",
        id: 2,
        status: "completed",
      },
    ],
    checks: "failure",
    name: "one check name failed for one external App and passed for another",
    workflowRuns: [prTitleOnPullRequest],
  },
  // A run of GitHub Actions whose suite the workflow listing lacks is its name and suite: with its
  // workflow unknown, nothing says two such suites are one workflow's runs, so the newer success
  // of one workflow does not hide the older failure of another.
  {
    checkRuns: [
      {
        app: { id: 15368 },
        check_suite: { id: 20 },
        conclusion: "failure",
        id: 1,
        status: "completed",
      },
      {
        app: { id: 15368 },
        check_suite: { id: 21 },
        conclusion: "success",
        id: 2,
        status: "completed",
      },
    ],
    checks: "failure",
    name: "one check name failed in an older Actions workflow and passed in a newer one, both unlisted",
    workflowRuns: [prTitleOnPullRequest],
  },
  // A run that names no App may be GitHub Actions', so it is keyed the same way.
  {
    checkRuns: [
      { app: null, check_suite: { id: 20 }, conclusion: "failure", id: 1, status: "completed" },
      { app: null, check_suite: { id: 21 }, conclusion: "success", id: 2, status: "completed" },
    ],
    checks: "failure",
    name: "one check name failed in an older suite of no App and passed in a newer one, both unlisted",
    workflowRuns: [prTitleOnPullRequest],
  },
  // A newer run of an unlisted Actions suite, a rerun's, replaces its older run in that suite.
  {
    checkRuns: [
      {
        app: { id: 15368 },
        check_suite: { id: 20 },
        conclusion: "failure",
        id: 1,
        status: "completed",
      },
      {
        app: { id: 15368 },
        check_suite: { id: 20 },
        conclusion: "success",
        id: 2,
        status: "completed",
      },
    ],
    checks: "success",
    name: "an unlisted Actions suite's failed check its newer run in the suite passed",
    workflowRuns: [prTitleOnPullRequest],
  },
  // Two checks of one unlisted Actions suite stay two checks: the key holds the name beside the
  // suite.
  {
    checkRuns: [
      {
        app: { id: 15368 },
        check_suite: { id: 20 },
        conclusion: "failure",
        id: 1,
        name: "build",
        status: "completed",
      },
      {
        app: { id: 15368 },
        check_suite: { id: 20 },
        conclusion: "success",
        id: 2,
        name: "test",
        status: "completed",
      },
    ],
    checks: "failure",
    name: "two checks of one unlisted Actions suite, the older one failed",
    workflowRuns: [prTitleOnPullRequest],
  },
  // A GitHub Actions run whose suite is listed is keyed by its workflow, not its suite, so the
  // newer run of the same workflow and event replaces it.
  {
    checkRuns: [
      {
        app: { id: 15368 },
        check_suite: { id: 10 },
        conclusion: "cancelled",
        id: 1,
        status: "completed",
      },
      {
        app: { id: 15368 },
        check_suite: { id: 11 },
        conclusion: "success",
        id: 2,
        status: "completed",
      },
    ],
    checks: "success",
    name: "a cancelled Actions check its newer run of the same listed workflow passed",
    workflowRuns: [prTitleOnPullRequest, { ...prTitleOnPullRequest, check_suite_id: 11 }],
  },
]) {
  test(`IssuePage renders a merged pull request with ${fixture.name}`, async () => {
    const restore = stubIssuePage(
      issueWithExternalLink("https://github.com/owner/repository/pull/7")
    );
    const checkRuns = fixture.checkRuns.map((run) => ({ id: 1, name: "pr-title", ...run }));
    const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
      if (path === "repos/owner/repository/pulls/7") {
        return new Response(
          JSON.stringify({
            head: { sha: "abcdef" },
            merged: true,
            state: "closed",
            title: "Merge native Dispatch",
          }),
          { headers: { "Content-Type": "application/json" } }
        );
      }
      if (path === "repos/owner/repository/commits/abcdef/check-runs?per_page=100&page=1") {
        return new Response(JSON.stringify({ check_runs: checkRuns }), {
          headers: { "Content-Type": "application/json" },
        });
      }
      if (path === "repos/owner/repository/actions/runs?head_sha=abcdef&per_page=100&page=1") {
        return new Response(JSON.stringify({ workflow_runs: fixture.workflowRuns }), {
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ state: "closed", title: "Wrong GitHub endpoint" }), {
        headers: { "Content-Type": "application/json" },
      });
    });
    const view = renderIssuePage();

    try {
      // The issue's pull requests are a row of the sidebar's Code group.
      const details = await openIssueDetails(userEvent.setup());
      const pullRequests = sidebarRow(details, "Pull requests");
      await within(pullRequests).findByText("Merge native Dispatch");
      expect(within(pullRequests).getByText("merged")).toBeDefined();
      expect(await within(pullRequests).findByText(`checks: ${fixture.checks}`)).toBeDefined();
    } finally {
      view.unmount();
      githubRest.mockRestore();
      restore();
    }
  });
}

test("IssuePage keeps a pull request's title and state when only its check-runs lookup fails", async () => {
  const restore = stubIssuePage(
    issueWithExternalLink("https://github.com/owner/repository/pull/7")
  );
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    if (path === "repos/owner/repository/pulls/7") {
      return new Response(
        JSON.stringify({
          head: { sha: "abcdef" },
          merged: false,
          state: "open",
          waiting_on: "human",
          title: "Keep the title when checks vanish",
        }),
        { headers: { "Content-Type": "application/json" } }
      );
    }
    throw new Error("check-runs unavailable");
  });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage("/issues/CORE-1", undefined, undefined, queryClient);

  try {
    const details = await openIssueDetails(userEvent.setup());
    // Only once the check-runs query has failed does the assertion mean anything: while it is
    // still pending the pre-fix code showed the title too.
    await waitFor(() =>
      expect(
        queryClient.getQueryState([
          "github-link-checks",
          "https://github.com/owner/repository/pull/7",
          "abcdef",
        ])?.status
      ).toBe("error")
    );
    // The failed check-runs read says the checks are unavailable where their result would stand
    // (INFRA-5200, c-review F5); the loaded title and state stay.
    const link = within(sidebarRow(details, "Pull requests")).getByRole("link", {
      name: /#7 Keep the title when checks vanish/,
    });
    expect(within(link).getByText("Keep the title when checks vanish")).toBeDefined();
    // The state and the checks are chips beside the link, which is words of its line.
    const line = link.parentElement;
    if (line === null) throw new Error("the pull request link has no line");
    expect(within(line).getByText("open")).toBeDefined();
    expect(within(line).getByText("checks: unavailable")).toBeDefined();
    expect(link).toHaveAttribute("title", "owner/repository#7: Keep the title when checks vanish");
  } finally {
    view.unmount();
    githubRest.mockRestore();
    restore();
  }
});

// The CLI and an agent send a link as its address alone, and the server stores it as kind `url`:
// a pull request linked that way is a pull request all the same, told by its address.
test("IssuePage lists a pull request stored as kind url under Pull requests with its checks, and another address under Links", async () => {
  const restore = stubIssuePage({
    ...issue,
    external_links: [
      { kind: "url", url: "https://github.com/owner/repository/pull/7" },
      { kind: "url", url: "https://example.com/design-notes" },
    ],
  });
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    if (path === "repos/owner/repository/pulls/7") {
      return new Response(
        JSON.stringify({
          head: { sha: "abcdef" },
          merged: false,
          state: "open",
          title: "Link sent with no kind",
        }),
        { headers: { "Content-Type": "application/json" } }
      );
    }
    if (path === "repos/owner/repository/commits/abcdef/check-runs?per_page=100&page=1") {
      return new Response(
        JSON.stringify({
          check_runs: [
            {
              check_suite: { id: 11 },
              conclusion: "success",
              id: 21,
              name: "ci",
              status: "completed",
            },
          ],
        }),
        { headers: { "Content-Type": "application/json" } }
      );
    }
    if (path === "repos/owner/repository/actions/runs?head_sha=abcdef&per_page=100&page=1") {
      return new Response(
        JSON.stringify({
          workflow_runs: [{ check_suite_id: 11, event: "pull_request", id: 31, name: "CI" }],
        }),
        { headers: { "Content-Type": "application/json" } }
      );
    }
    throw new Error(`unexpected GitHub read ${path}`);
  });
  const view = renderIssuePage();

  try {
    const details = await openIssueDetails(userEvent.setup());
    const pullRequests = sidebarRow(details, "Pull requests");
    const link = await within(pullRequests).findByRole("link", {
      name: /#7 Link sent with no kind/,
    });
    // The state and the checks are chips beside the link, which is words of its line.
    const line = link.parentElement;
    if (line === null) throw new Error("the pull request link has no line");
    expect(within(line).getByText("open")).toBeDefined();
    expect(await within(line).findByText("checks: success")).toBeDefined();
    const links = sidebarRow(details, "Links");
    expect(within(links).getByRole("link", { name: /example\.com\/design-notes/ })).toHaveAttribute(
      "href",
      "https://example.com/design-notes"
    );
    expect(within(links).queryByRole("link", { name: /#7/ })).toBeNull();
  } finally {
    view.unmount();
    githubRest.mockRestore();
    restore();
  }
});

test("IssuePage continues to unfurl GitHub issues through the issues endpoint", async () => {
  const restore = stubIssuePage(
    issueWithExternalLink("https://github.com/owner/repository/issues/9")
  );
  const githubRest = spyOn(api, "githubRest").mockResolvedValue(
    new Response(JSON.stringify({ state: "open", title: "Issue remains an issue" }), {
      headers: { "Content-Type": "application/json" },
    })
  );
  const view = renderIssuePage();

  try {
    const details = await openIssueDetails(userEvent.setup());
    const links = sidebarRow(details, "Links");
    await within(links).findByText("Issue remains an issue");
    expect(within(links).getByText("open")).toBeDefined();
    expect(githubRest).toHaveBeenCalledWith("repos/owner/repository/issues/9");
  } finally {
    view.unmount();
    githubRest.mockRestore();
    restore();
  }
});

test("IssuePage opens the Spec tab and leaves open asks out of the main column", async () => {
  const restore = stubIssuePage(issue, [{ ...openIssueAsk, last_reply: null }]);
  const view = renderIssuePage("/issues/CORE-1");

  try {
    await screen.findByRole("tab", { name: "Spec", selected: true });
    expect(screen.getByRole("tab", { name: "Conversation", selected: false })).toBeDefined();
    expect(screen.getByRole("tab", { name: "Children", selected: false })).toBeDefined();
    expect(screen.getByRole("tab", { name: "Activity", selected: false })).toBeDefined();
    expect(screen.queryByLabelText("Issue board")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

// `t a` is already Artifacts, so Activity's chord is `t v`; it reaches the same tablist button a
// click does, and the route it lands on is the tab's own.
test("IssuePage opens the Activity tab with the t v chord", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const view = renderIssuePage("/issues/CORE-1/spec");

  try {
    await screen.findByRole("tab", { name: "Spec", selected: true });
    await user.keyboard("t");
    await user.keyboard("v");

    await screen.findByRole("tab", { name: "Activity", selected: true });
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1/activity");
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage opens the Decisions tab with the t d chord", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue({
    decisions: [],
    document: null,
    entries: [],
    open_questions: [],
  });
  const view = renderIssuePage("/issues/CORE-1/spec");

  try {
    await screen.findByRole("tab", { name: "Spec", selected: true });
    await user.keyboard("t");
    await user.keyboard("d");

    await screen.findByRole("tab", { name: "Decisions", selected: true });
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1/decisions");
    await waitFor(() => expect(decisions).toHaveBeenCalledWith("CORE-1"));
  } finally {
    view.unmount();
    decisions.mockRestore();
    restore();
  }
});

// `s` is the Spec's and `t` starts the chord, so the Steps tab takes the next letter of its name.
test("IssuePage opens the Steps tab with the t e chord", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const steps = spyOn(api, "listSteps").mockResolvedValue({ issue: "CORE-1", tasks: [] });
  const view = renderIssuePage("/issues/CORE-1/spec");

  try {
    await screen.findByRole("tab", { name: "Spec", selected: true });
    await user.keyboard("t");
    await user.keyboard("e");

    await screen.findByRole("tab", { name: "Steps", selected: true });
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1/steps");
    await screen.findByText("No step of this issue has run in Legion.");
    expect(steps).toHaveBeenCalledWith("CORE-1");
  } finally {
    view.unmount();
    steps.mockRestore();
    restore();
  }
});

// The page keeps the Steps tab mounted once shown and hides its panel, so the page tells the tab
// when it is shown: a Steps tab the reader left reads nothing more, however long the page stays
// open, and catches up once it is shown again.
test("IssuePage stops the Steps tab's reads while another tab is shown, and restarts them when Steps is", async () => {
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    const restore = stubIssuePage(issue);
    const steps = spyOn(api, "listSteps").mockResolvedValue({ issue: "CORE-1", tasks: [] });
    const view = renderIssuePage("/issues/CORE-1/steps");
    try {
      await tick(0);
      expect(screen.getByRole("tab", { name: "Steps", selected: true })).toBeDefined();
      expect(steps).toHaveBeenCalledTimes(1);

      await user.click(screen.getByRole("tab", { name: "Activity" }));
      await tick(0);
      expect(screen.getByRole("tab", { name: "Activity", selected: true })).toBeDefined();
      const left = steps.mock.calls.length;
      await tick(600_000, 1_000);
      expect(steps).toHaveBeenCalledTimes(left);

      await user.click(screen.getByRole("tab", { name: "Steps" }));
      await tick(300_000, 1_000);
      expect(steps).toHaveBeenCalledTimes(left + 7);
    } finally {
      view.unmount();
      steps.mockRestore();
      restore();
    }
  });
});

test("IssuePage opens the Collaborators tab with the t o chord", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const collaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue({
    agents: [],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  });
  const view = renderIssuePage("/issues/CORE-1/spec");

  try {
    await screen.findByRole("tab", { name: "Spec", selected: true });
    await user.keyboard("t");
    await user.keyboard("o");

    await screen.findByRole("tab", { name: "Collaborators", selected: true });
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1/collaborators");
    await waitFor(() => expect(collaborators).toHaveBeenCalledWith("CORE-1"));
  } finally {
    view.unmount();
    collaborators.mockRestore();
    restore();
  }
});

test("IssuePage renders a not-found view for an unrecognized tab suffix without fetching the issue", async () => {
  const getIssueSpy = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getMyStateSpy = spyOn(api, "getMyState").mockResolvedValue({
    "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
  });
  const view = renderIssuePage("/issues/CORE-1/not-a-tab");

  try {
    await screen.findByRole("heading", { name: "Page not found" });
    expect(screen.getByRole("link", { name: "Back to inbox" })).toBeDefined();
    expect(screen.queryByRole("tablist", { name: "Issue detail" })).not.toBeInTheDocument();
    expect(document.title).toBe("Not found · Dispatch");
    expect(getIssueSpy).not.toHaveBeenCalled();
    expect(getMyStateSpy).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getIssueSpy.mockRestore();
    getMyStateSpy.mockRestore();
  }
});

// dispatch://INFRA-5704/spec#b-r-today-unchanged (R18): Threads' addresses are the new page's
// alone, so today's page draws for each of them what it draws on main, its not-found page, and
// reads no issue for them.
test("IssuePage renders a not-found view for Threads' addresses without fetching the issue", async () => {
  const getIssueSpy = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getMyStateSpy = spyOn(api, "getMyState").mockResolvedValue({
    "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
  });
  try {
    for (const path of [
      "/issues/CORE-1/threads",
      "/issues/CORE-1/threads/0b6f3c1e-58a4-4d6e-9c41-7f2d8e1a9b30",
    ]) {
      const view = renderIssuePage(path);
      try {
        await screen.findByRole("heading", { name: "Page not found" });
        expect(
          screen.queryByRole("tablist", { name: "Issue detail" }),
          `today's page draws its tabs at ${path}`
        ).not.toBeInTheDocument();
      } finally {
        view.unmount();
      }
    }
    expect(getIssueSpy, "today's page read the issue at a Threads address").not.toHaveBeenCalled();
    expect(getMyStateSpy).not.toHaveBeenCalled();
  } finally {
    getIssueSpy.mockRestore();
    getMyStateSpy.mockRestore();
  }
});

test("IssuePage keeps the Spec mounted across tabs", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({
    ...issue.artifacts[0],
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "The mounted specification",
    version: 1,
    unsettled: false,
    token: "sha256:mounted-specification",
  });
  const view = renderIssuePage("/issues/CORE-1/spec", undefined, "The mounted specification");

  try {
    await screen.findByRole("tab", { name: "Spec", selected: true });
    // The document draws its text once its connection has synced, and the page opens that
    // connection only once the document's reads have answered.
    await waitFor(() => expect(view.runtime.connections).toHaveLength(1));
    act(() => view.syncOpenedDocuments());
    await waitFor(() =>
      expect(within(view.container).getByRole("article")).toHaveTextContent(
        "The mounted specification"
      )
    );

    await user.click(screen.getByRole("tab", { name: "Conversation" }));
    await screen.findByRole("tab", { name: "Conversation", selected: true });
    await user.click(screen.getByRole("tab", { name: "Spec" }));
    await screen.findByRole("tab", { name: "Spec", selected: true });

    expect(within(view.container).getByRole("article")).toHaveTextContent(
      "The mounted specification"
    );
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    restore();
  }
});

// The Spec panel's coverage read (`GET /api/v1/issues/{key}/coverage`): each requirement block of
// the live spec carries its marks in the slots of its own node view, the panel draws one line
// under the document when the read failed or found no requirement, and a mount of the panel makes
// one read. The page's room is the fake one (`fakeDocumentRuntime`), whose editor draws a
// requirement where a row asks it to, as ProseMirror draws one (`drawRequirements`). The marks'
// own rows are in `features/doc/ProofDocument.requirement-coverage.test.tsx`.

/** The words of each requirement of the rows' spec. */
const REQUIREMENT_WORDS = {
  r1: "Every requirement of the spec is drawn once.",
  r2: "A requirement nothing serves carries its gap mark.",
} as const;

/** The id of a requirement of the rows' spec. */
type RequirementId = keyof typeof REQUIREMENT_WORDS;

/** The coverage read's answer for CORE-1's spec, whose requirements are `requirements`. */
function coverageAnswer(requirements: readonly RequirementCoverage[]): IssueCoverage {
  return {
    gaps: [],
    has_plan: true,
    issue: "CORE-1",
    requirements: [...requirements],
    spec_artifact_id: "artifact-1",
  };
}

/** A read that answers: `r1` lacks nothing, and `r2` lacks a check and a plan task. */
const ANSWERED = coverageAnswer([
  coverageRow("r1", REQUIREMENT_WORDS.r1, []),
  coverageRow("r2", REQUIREMENT_WORDS.r2, ["has no check", "has no plan task"]),
]);

/** The coverage read's key in the page's cache (`issueCoverageQuery`). */
const COVERAGE_KEY = issueCoverageQuery("CORE-1").queryKey;

/** What one coverage read of the page is answered with: an answer, `500` for a read the server
 *  fails, or a promise of either, for a read the row holds until it lets it go. */
type CoverageAnswer = IssueCoverage | 500 | Promise<IssueCoverage | 500>;

/** Answers the page's coverage reads in turn with `answers`, the last one for every read after
 *  it. Answers how many reads the page has sent. */
function answerCoverageReads(...answers: readonly CoverageAnswer[]): () => number {
  let sent = 0;
  answerRequests(
    http.get("/api/v1/issues/:key/coverage", async () => {
      const answer = answers[Math.min(sent, answers.length - 1)];
      sent += 1;
      const settled = await answer;
      return settled === 500
        ? Response.json({ code: "INTERNAL", error: "coverage unavailable" }, { status: 500 })
        : Response.json(settled);
    })
  );
  return () => sent;
}

/** The Spec panel the page draws. */
function specPanel(container: HTMLElement): HTMLElement {
  const panel = container.querySelector<HTMLElement>("#issue-spec-panel");
  if (panel === null) throw new Error("the page draws no Spec panel");
  return panel;
}

/** The live spec's editor, once the page's room has synced and the page has shown the editor.
 *  It is the editor in the document's article; a past version's is drawn outside it
 *  (`VersionView`). `view` is what `renderIssuePage` answers. */
async function liveSpecEditor(view: {
  readonly runtime: FakeDocumentRuntime;
  readonly syncOpenedDocuments: () => void;
}): Promise<FakeEditor> {
  await waitFor(() => expect(view.runtime.connections).toHaveLength(1));
  act(() => view.syncOpenedDocuments());
  return waitFor(() => {
    const live = view.runtime.editors.find(
      (editor) => editor.root.closest('article[aria-label="Document"]') !== null
    );
    expect(live?.revealed).toBe(true);
    return live as FakeEditor;
  });
}

/** `editor` draws each requirement of `blockIds` as ProseMirror draws one: its node view, the
 *  block's words in the view's content hole, and the block last in the editor's root. */
async function drawRequirements(
  editor: FakeEditor,
  blockIds: readonly RequirementId[]
): Promise<void> {
  for (const blockId of blockIds) {
    await drawRequirement(editor, blockId, REQUIREMENT_WORDS[blockId]);
  }
}

/** The live spec's article in `panel`, where the page shows it; a role query skips it while it
 *  is hidden. */
function liveSpec(panel: HTMLElement): HTMLElement {
  return within(panel).getByRole("article", { name: "Document" });
}

/** The gap marks the block of the requirement `blockId` carries, by their words, in order. */
function gapsOf(panel: HTMLElement, blockId: RequirementId): (string | null)[] {
  const block = panel.querySelector<HTMLElement>(
    `[data-proof-block-type="requirement"][data-block-id="${blockId}"]`
  );
  if (block === null)
    throw new Error(`the Spec panel draws no block of the requirement ${blockId}`);
  return within(block)
    .queryAllByTestId("requirement-gap")
    .map((gap) => gap.textContent);
}

/** How many times `words` stand in the text of `panel`, its hidden parts included. */
function timesIn(panel: HTMLElement, words: string): number {
  return (panel.textContent ?? "").split(words).length - 1;
}

/** What the Spec panel draws of the coverage read anywhere in it, its hidden parts included: the
 *  words of every gap mark, every Referenced by toggle, and each line that can stand under the
 *  document - the failure line, the empty state, and the loading line that the list under the
 *  document drew before each requirement's block carried its own marks. */
function coverageDrawn(panel: HTMLElement) {
  return {
    empty: timesIn(panel, "This spec marks no requirements."),
    failed: timesIn(panel, "Could not load the requirement coverage."),
    gaps: timesIn(panel, "has no check") + timesIn(panel, "has no plan task"),
    loading: timesIn(panel, "Loading requirements…"),
    toggles: within(panel).queryAllByRole("button", { hidden: true, name: "Referenced by" }).length,
  };
}

/** A Spec panel that draws nothing of the coverage read. */
const NOTHING_DRAWN = { empty: 0, failed: 0, gaps: 0, loading: 0, toggles: 0 };

test("one mount of the Spec panel reads the issue's coverage once", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const reads = answerCoverageReads(ANSWERED);
  const view = renderIssuePage("/issues/CORE-1");

  try {
    await screen.findByRole("tab", { name: "Spec", selected: true });
    await drawRequirements(await liveSpecEditor(view), ["r1", "r2"]);
    const panel = specPanel(view.container);
    await waitFor(() => expect(timesIn(panel, "has no check")).toBeGreaterThan(0));

    await user.click(screen.getByRole("tab", { name: "Conversation" }));
    await screen.findByRole("tab", { name: "Conversation", selected: true });
    await user.click(screen.getByRole("tab", { name: "Spec" }));
    await screen.findByRole("tab", { name: "Spec", selected: true });

    expect(reads()).toBe(1);
  } finally {
    view.unmount();
    restore();
  }
});

test("while the coverage read is out, the Spec panel draws the spec and no line under it", async () => {
  const restore = stubIssuePage(issue);
  const held = Promise.withResolvers<IssueCoverage | 500>();
  const reads = answerCoverageReads(held.promise);
  const view = renderIssuePage("/issues/CORE-1");

  try {
    await drawRequirements(await liveSpecEditor(view), ["r1", "r2"]);
    const panel = specPanel(view.container);
    await waitFor(() => expect(reads()).toBe(1));

    expect(liveSpec(panel)).toHaveTextContent(REQUIREMENT_WORDS.r1);
    expect(liveSpec(panel)).toHaveTextContent(REQUIREMENT_WORDS.r2);
    expect(coverageDrawn(panel)).toEqual(NOTHING_DRAWN);
  } finally {
    view.unmount();
    held.resolve(ANSWERED);
    restore();
  }
});

test("a coverage read that fails leaves the spec drawn, says so once under it, and marks nothing", async () => {
  const restore = stubIssuePage(issue);
  answerCoverageReads(500);
  const view = renderIssuePage("/issues/CORE-1");

  try {
    await drawRequirements(await liveSpecEditor(view), ["r1", "r2"]);
    const panel = specPanel(view.container);
    await within(panel).findByText("Could not load the requirement coverage.");

    expect(liveSpec(panel)).toHaveTextContent(REQUIREMENT_WORDS.r1);
    expect(liveSpec(panel)).toHaveTextContent(REQUIREMENT_WORDS.r2);
    expect(coverageDrawn(panel)).toEqual({ ...NOTHING_DRAWN, failed: 1 });
  } finally {
    view.unmount();
    restore();
  }
});

// `?v=1` on the issue's own address names no version: `parseIssuePath` reads it as the issue's
// route, and the panel draws the live spec there.
test("at the issue's own address with a `?v=1`, a coverage read that fails is said once under the live spec", async () => {
  const restore = stubIssuePage(issue);
  answerCoverageReads(500);
  const view = renderIssuePage("/issues/CORE-1?v=1");

  try {
    await drawRequirements(await liveSpecEditor(view), ["r1", "r2"]);
    const panel = specPanel(view.container);
    await within(panel).findByText("Could not load the requirement coverage.");

    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1?v=1");
    expect(liveSpec(panel)).toHaveTextContent(REQUIREMENT_WORDS.r1);
    expect(coverageDrawn(panel)).toEqual({ ...NOTHING_DRAWN, failed: 1 });
  } finally {
    view.unmount();
    restore();
  }
});

test("a coverage read that answers after one that failed takes the failure line away and marks the blocks", async () => {
  const restore = stubIssuePage(issue);
  answerCoverageReads(500, ANSWERED);
  const queryClient = createQueryClient();
  const view = renderIssuePage("/issues/CORE-1", undefined, undefined, queryClient);

  try {
    await drawRequirements(await liveSpecEditor(view), ["r1", "r2"]);
    const panel = specPanel(view.container);
    await within(panel).findByText("Could not load the requirement coverage.");

    // The read again, as an `artifact.version` event asks it again (`api/event-refresh.ts`).
    await act(() => queryClient.invalidateQueries({ exact: true, queryKey: COVERAGE_KEY }));

    await waitFor(() => expect(gapsOf(panel, "r2")).toEqual(["has no check", "has no plan task"]));
    expect(gapsOf(panel, "r1")).toEqual([]);
    expect(coverageDrawn(panel)).toEqual({ ...NOTHING_DRAWN, gaps: 2, toggles: 2 });
  } finally {
    view.unmount();
    restore();
  }
});

// TanStack Query keeps the data of the last answer when a refetch fails, so the marks follow the
// state of the read as well as its data.
test("a refetch keeps the marks while it is out, and once it fails every mark goes and the failure is said once", async () => {
  const restore = stubIssuePage(issue);
  const refetch = Promise.withResolvers<IssueCoverage | 500>();
  const reads = answerCoverageReads(ANSWERED, refetch.promise);
  const queryClient = createQueryClient();
  const view = renderIssuePage("/issues/CORE-1", undefined, undefined, queryClient);

  try {
    await drawRequirements(await liveSpecEditor(view), ["r1", "r2"]);
    const panel = specPanel(view.container);
    await waitFor(() => expect(gapsOf(panel, "r2")).toEqual(["has no check", "has no plan task"]));

    // The read again, as an `artifact.version` event asks it again (`api/event-refresh.ts`), held.
    act(() => {
      void queryClient.invalidateQueries({ exact: true, queryKey: COVERAGE_KEY });
    });
    await waitFor(() => expect(reads()).toBe(2));
    expect(gapsOf(panel, "r2")).toEqual(["has no check", "has no plan task"]);
    expect(coverageDrawn(panel)).toEqual({ ...NOTHING_DRAWN, gaps: 2, toggles: 2 });

    await act(async () => refetch.resolve(500));
    await within(panel).findByText("Could not load the requirement coverage.");
    expect(liveSpec(panel)).toHaveTextContent(REQUIREMENT_WORDS.r1);
    expect(liveSpec(panel)).toHaveTextContent(REQUIREMENT_WORDS.r2);
    expect(coverageDrawn(panel)).toEqual({ ...NOTHING_DRAWN, failed: 1 });
  } finally {
    view.unmount();
    refetch.resolve(500);
    restore();
  }
});

test("a coverage read that finds no requirement says so once under the spec", async () => {
  const restore = stubIssuePage(issue);
  answerCoverageReads(coverageAnswer([]));
  const view = renderIssuePage("/issues/CORE-1", undefined, "A spec with no requirement");

  try {
    await liveSpecEditor(view);
    const panel = specPanel(view.container);
    await within(panel).findByText("This spec marks no requirements.");

    expect(liveSpec(panel)).toHaveTextContent("A spec with no requirement");
    expect(coverageDrawn(panel)).toEqual({ ...NOTHING_DRAWN, empty: 1 });
  } finally {
    view.unmount();
    restore();
  }
});

/** The words of the spec's first version, which the panel draws at that version's address. */
const FIRST_VERSION_WORDS = "The spec as its first version held it.";

/** At the address of the spec's first version (`?v=1` on the spec's own document route, as the
 *  version picker writes it), with the coverage read answered with `answer`, the whole Spec panel
 *  draws nothing of the read, its hidden parts included, once that version's words are drawn and
 *  the read has settled. The live spec, which the panel keeps hidden behind the version, draws
 *  the requirements `r1` and `r2`. */
async function expectNothingDrawnAtTheFirstVersion(answer: CoverageAnswer): Promise<void> {
  const restore = stubIssuePage(issue);
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: FIRST_VERSION_WORDS,
    markdown_tree: {
      content: [{ content: [{ text: FIRST_VERSION_WORDS, type: "text" }], type: "paragraph" }],
      type: "doc",
    },
    named: false,
    number: 1,
    summary: null,
  });
  const reads = answerCoverageReads(answer);
  const queryClient = createQueryClient();
  const view = renderIssuePage(
    "/issues/CORE-1/artifacts/spec?v=1",
    undefined,
    undefined,
    queryClient
  );

  try {
    const panel = await waitFor(() => specPanel(view.container));
    const version = await within(panel).findByTestId("version-view");
    await waitFor(() => expect(version).toHaveTextContent(FIRST_VERSION_WORDS));
    expect(panel.hidden).toBe(false);
    expect(version.closest("[hidden]")).toBeNull();
    await drawRequirements(await liveSpecEditor(view), ["r1", "r2"]);
    // The read has settled once the cache holds its answer or its failure. The cache tells the
    // page on a later turn (TanStack Query's `notifyManager`), which the last wait gives it.
    await waitFor(() => expect(reads()).toBe(1));
    await waitFor(() => {
      const state = queryClient.getQueryState(COVERAGE_KEY);
      expect(state?.fetchStatus).toBe("idle");
      expect(state?.status).not.toBe("pending");
    });
    await act(async () => {
      const turn = Promise.withResolvers<void>();
      setTimeout(turn.resolve, 0);
      await turn.promise;
    });

    expect(coverageDrawn(panel)).toEqual(NOTHING_DRAWN);
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
    restore();
  }
}

test("at a past version of the spec, a coverage read with gaps draws no gap mark and no toggle anywhere in the Spec panel", async () => {
  await expectNothingDrawnAtTheFirstVersion(ANSWERED);
});

test("at a past version of the spec, a coverage read that fails draws no failure line, no gap mark and no toggle anywhere in the Spec panel", async () => {
  await expectNothingDrawnAtTheFirstVersion(500);
});

test("at a past version of the spec, a coverage read that finds no requirement draws no empty state anywhere in the Spec panel", async () => {
  await expectNothingDrawnAtTheFirstVersion(coverageAnswer([]));
});

test("IssuePage preserves an in-progress Conversation composer draft across a tab round-trip", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("tab", { name: "Conversation", selected: true });
    const composer = (await screen.findByLabelText("Comment")) as HTMLTextAreaElement;
    await user.click(composer);
    await user.paste("Draft in progress");
    expect(composer.value).toBe("Draft in progress");

    await user.click(screen.getByRole("tab", { name: "Spec" }));
    await screen.findByRole("tab", { name: "Spec", selected: true });
    await user.click(screen.getByRole("tab", { name: "Conversation" }));
    await screen.findByRole("tab", { name: "Conversation", selected: true });

    expect((screen.getByLabelText("Comment") as HTMLTextAreaElement).value).toBe(
      "Draft in progress"
    );
  } finally {
    view.unmount();
    restore();
  }
});

// Every event of an issue reads the issue again, and the answer moves its sequence and its time
// at least. The header draws the issue's fields again; the Conversation shows none of these, so
// none of its list is drawn again.
test("a new answer of the issue read draws the header again and none of the Conversation's list", async () => {
  const restore = stubIssuePage(issue);
  api.listCommentThreads = async () => commentThreadPage([itemComment]);
  const lists = spyOn(conversationTurns, "DrawnTurns");
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage("/issues/CORE-1/conversation", undefined, undefined, queryClient);

  try {
    await screen.findByText("Anchored note.");
    const drawn = lists.mock.calls.length;
    act(() => {
      queryClient.setQueryData(["issue", "CORE-1"], {
        ...issue,
        last_seq: issue.last_seq + 1,
        updated_at: "2026-09-09T00:01:00Z",
      });
    });
    expect(lists, "the Conversation's list is not drawn again").toHaveBeenCalledTimes(drawn);

    act(() => {
      queryClient.setQueryData(["issue", "CORE-1"], {
        ...issue,
        title: "Review the spec again",
        updated_at: "2026-09-09T00:02:00Z",
      });
    });
    expect(await screen.findByText("Review the spec again")).toBeTruthy();
  } finally {
    view.unmount();
    lists.mockRestore();
    restore();
  }
});

// A comment's card reads where the document its anchor is in stands, for its link, and nothing
// else of the document. A new version of the document moves none of that, so no card is drawn
// again; a new address of it draws the card's link at the new address.
test("a document's new version draws no card of the Conversation, and its new address moves the card's link", async () => {
  const spec = issue.artifacts[0];
  const notes = {
    ...spec,
    id: "artifact-notes",
    name: "notes.md",
    primary: false,
    ref_key: "CORE-1/notes",
    slug: "notes",
  };
  const withNotes: IssueDetails = { ...issue, artifacts: [spec, notes] };
  const restore = stubIssuePage(withNotes);
  api.listCommentThreads = async () =>
    commentThreadPage([
      { ...itemComment, anchor: { ...itemComment.anchor, artifact_id: notes.id } },
    ]);
  const cards = spyOn(conversationCards, "CommentTurn");
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage("/issues/CORE-1/conversation", undefined, undefined, queryClient);
  const documentLink = () => screen.getByRole("link", { name: "Open in document" });

  try {
    await screen.findByText("Anchored note.");
    expect(documentLink().getAttribute("href")).toContain("/notes");
    const drawn = cards.mock.calls.length;
    act(() => {
      queryClient.setQueryData(["issue", "CORE-1"], {
        ...withNotes,
        artifacts: [spec, { ...notes, versions: [documentVersion(1, null)] }],
        last_seq: issue.last_seq + 1,
        updated_at: "2026-09-09T00:01:00Z",
      });
    });
    expect(cards, "no card is drawn again").toHaveBeenCalledTimes(drawn);

    act(() => {
      queryClient.setQueryData(["issue", "CORE-1"], {
        ...withNotes,
        artifacts: [
          spec,
          {
            ...notes,
            name: "meeting-notes.md",
            slug: "meeting-notes",
            versions: [documentVersion(1, null)],
          },
        ],
        last_seq: issue.last_seq + 2,
        updated_at: "2026-09-09T00:02:00Z",
      });
    });
    await waitFor(() => expect(documentLink().getAttribute("href")).toContain("/meeting-notes"));
  } finally {
    view.unmount();
    cards.mockRestore();
    restore();
  }
});

test("IssuePage remounts when switching issues, discarding unsaved local state", async () => {
  const user = userEvent.setup();
  const secondIssue: IssueDetails = {
    ...issue,
    artifacts: [
      {
        created_at: "2026-09-09T00:00:00Z",
        created_by: { id: "alice", kind: "user" },
        id: "artifact-2",
        issue_key: "CORE-2",
        project: "CORE",
        kind: "doc",
        name: "spec.md",
        primary: true,
        ref_key: "CORE-2/spec",
        session_id: null,
        slug: "spec",
        versions: [],
      },
    ],
    key: "CORE-2",
    primary_artifact_id: "artifact-2",
    route: "role:second-issue-route",
    title: "Second issue",
  };
  const originalGetIssue = api.getIssue;
  const originalGetIssueEvents = api.getIssueEvents;
  const originalGetMyState = api.getMyState;
  const originalGetIssueSubscribers = api.getIssueSubscribers;
  const originalListIssueAsks = api.listIssueAsks;
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  // Pre-warm CORE-2 so switching to it is an instant cache hit with no
  // pending/loading transition — the scenario where a stale-state leak would
  // otherwise go unnoticed by a naive loading-gate remount.
  queryClient.setQueryData(["issue", "CORE-2"], secondIssue);
  // The signed-in reader, as `renderIssuePage` caches it: Details keeps its open state per login.
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });

  try {
    api.getIssue = async (key: string) => (key === "CORE-2" ? secondIssue : issue);
    api.getMyState = async () => ({
      "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
      "CORE-2": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    });
    api.getIssueEvents = async () => [];
    api.getIssueSubscribers = async () => [];
    // A signed-in reader's page reads the issue's asks, for whose turn it is.
    api.listIssueAsks = async () => [];

    const view = render(
      <MemoryRouter initialEntries={["/issues/CORE-1"]}>
        <QueryClientProvider client={queryClient}>
          <MarginProvider>
            <Link to="/issues/CORE-2">Go to CORE-2</Link>
            <Routes>
              <Route path="/issues/:key/*" element={<IssuePage />} />
            </Routes>
          </MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );

    try {
      await openIssueDetails(user);
      await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
      expect(
        await screen.findByText(
          "New asks, comments, and messages on this issue wake this agent or role; replies inside a thread reach their participants directly. It is where messages go, not who is working the issue — that is the claim."
        )
      ).toBeDefined();
      const routeInput = await screen.findByLabelText("Message route");
      await user.click(routeInput);
      await user.paste("role:not-saved-draft");
      await screen.findByDisplayValue("role:not-saved-draft");

      await user.click(screen.getByRole("link", { name: "Go to CORE-2" }));

      await screen.findByRole("heading", { level: 1, name: "Second issue" });
      // No reader is signed in here, so nothing keeps Details open across the remount; it is
      // opened again, as such a reader would.
      await openIssueDetails(user);
      // The route field marks itself dirty on edit and, absent a remount,
      // skips resyncing to the newly loaded issue's own route — leaking
      // CORE-1's unsaved draft onto CORE-2's page instead of showing CORE-2's
      // own route.
      expect(screen.queryByDisplayValue("role:not-saved-draft")).not.toBeInTheDocument();
      expect(
        await screen.findByRole("button", { name: "Messages default to role:second-issue-route" })
      ).toBeDefined();
    } finally {
      view.unmount();
    }
  } finally {
    api.getIssue = originalGetIssue;
    api.getIssueEvents = originalGetIssueEvents;
    api.getMyState = originalGetMyState;
    api.getIssueSubscribers = originalGetIssueSubscribers;
    api.listIssueAsks = originalListIssueAsks;
  }
});

test("IssuePage highlights a historical quote from its comment deep link", async () => {
  const primaryArtifact = issue.artifacts?.[0];
  if (primaryArtifact === undefined) {
    throw new Error("IssuePage test fixture needs a primary document.");
  }
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({
    ...primaryArtifact,
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "SQLite is local",
    version: 1,
    unsettled: false,
    token: "sha256:sqlite-local",
  });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "SQLite is local",
    // The reading the server sends of that text, which the version page draws (`VersionView`).
    markdown_tree: {
      content: [{ content: [{ text: "SQLite is local", type: "text" }], type: "paragraph" }],
      type: "doc",
    },
    named: false,
    number: 1,
    summary: null,
  });
  const listComments = spyOn(api, "listComments").mockResolvedValue([
    {
      anchor: {
        artifact_id: primaryArtifact.id,
        block_id: null,
        mark_id: "m-1",
        orphaned: false,
        quote: "SQLit",
        version: 1,
      },
      ask_id: null,
      turn: null,
      author: { id: "alice", kind: "user" },
      body: "Check the storage engine.",
      created_at: "2026-09-09T00:00:00Z",
      id: "comment-1",
      issue_key: issue.key,
      reply_to: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      suggestion: null,
      ...commentDeliveryFields(),
    },
  ]);
  const view = renderIssuePage("/issues/CORE-1/artifact/spec?v=1&comment=comment-1");

  try {
    await waitFor(() =>
      expect(
        view.runtime.editors.some((editor) =>
          markedText(editor.documentJSON, "proofComment").includes("SQLit")
        )
      ).toBe(true)
    );
    expect(view.runtime.editors.some((editor) => editor.focused.includes("comment-1"))).toBe(true);
    expect(
      within(within(view.container).getByRole("tabpanel", { name: "Spec" })).getAllByRole("article")
    ).toHaveLength(1);
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    getArtifactVersion.mockRestore();
    listComments.mockRestore();
    restore();
  }
});

test("IssuePage reports an ambiguous historical quote as changed text", async () => {
  const primaryArtifact = issue.artifacts?.[0];
  if (primaryArtifact === undefined) {
    throw new Error("IssuePage test fixture needs a primary document.");
  }
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({
    ...primaryArtifact,
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "SQLite and SQLite",
    version: 1,
    unsettled: false,
    token: "sha256:sqlite",
  });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "SQLite and SQLite",
    markdown_tree: {
      content: [{ content: [{ text: "SQLite and SQLite", type: "text" }], type: "paragraph" }],
      type: "doc",
    },
    named: false,
    number: 1,
    summary: null,
  });
  const listComments = spyOn(api, "listComments").mockResolvedValue([
    {
      anchor: {
        artifact_id: primaryArtifact.id,
        mark_id: "m-1",
        block_id: null,
        orphaned: false,
        quote: "SQLit",
        version: 1,
      },
      ask_id: null,
      turn: null,
      author: { id: "alice", kind: "user" },
      body: "Check the storage engine.",
      created_at: "2026-09-09T00:00:00Z",
      id: "comment-1",
      issue_key: issue.key,
      reply_to: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      suggestion: null,
      ...commentDeliveryFields(),
    },
  ]);
  const view = renderIssuePage("/issues/CORE-1/artifact/spec?v=1&comment=comment-1");

  try {
    await within(view.container).findByText(
      "Text changed. The selected range no longer exists in this document."
    );
    expect(view.container.querySelector("mark.dispatch-anchor-history")).toBeNull();
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    getArtifactVersion.mockRestore();
    listComments.mockRestore();
    restore();
  }
});

test("IssuePage renders an image artifact in the Artifacts tab", async () => {
  const imageArtifact = {
    created_at: "2026-09-09T01:00:00Z",
    created_by: { id: "alice", kind: "user" as const },
    id: "artifact-image",
    issue_key: "CORE-1",
    project: "CORE",
    kind: "image" as const,
    name: "diagram.png",
    primary: false,
    ref_key: "CORE-1/diagram-png",
    session_id: null,
    slug: "diagram-png",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" as const }],
        created_at: "2026-09-09T01:00:00Z",
        mime: "image/png",
        named: false,
        number: 1,
        sha256: "image-sha",
        size: 10,
        summary: null,
      },
    ],
  };
  const restore = stubIssuePage({ ...issue, artifacts: [...issue.artifacts, imageArtifact] });
  const view = renderIssuePage("/issues/CORE-1/artifacts/diagram-png");

  try {
    await screen.findByRole("tab", { name: "Artifacts 2", selected: true });
    expect(screen.getByRole("img", { name: "diagram.png version 1" })).not.toBeNull();
    expect(screen.getByTestId("artifact-header").className).toContain("ring-2");
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage does not mount an image as the hidden Spec document", async () => {
  const user = userEvent.setup();
  const imageArtifact = {
    created_at: "2026-09-09T01:00:00Z",
    created_by: { id: "alice", kind: "user" as const },
    id: "artifact-image",
    issue_key: "CORE-1",
    project: "CORE",
    kind: "image" as const,
    name: "diagram.png",
    primary: false,
    ref_key: "CORE-1/diagram-png",
    session_id: null,
    slug: "diagram-png",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" as const }],
        created_at: "2026-09-09T01:00:00Z",
        mime: "image/png",
        named: false,
        number: 1,
        sha256: "image-sha",
        size: 10,
        summary: null,
      },
    ],
  };
  const restore = stubIssuePage({ ...issue, artifacts: [...issue.artifacts, imageArtifact] });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Primary",
    version: 1,
    unsettled: false,
    token: "sha256:primary",
  });
  const view = renderIssuePage("/issues/CORE-1/spec", "/issues/CORE-1/artifacts/diagram-png");

  try {
    await screen.findByRole("tab", { name: "Spec", selected: true });
    await waitFor(() => expect(getArtifactText).toHaveBeenCalledWith("artifact-1"));
    getArtifactText.mockClear();
    await user.click(screen.getByRole("link", { name: "Navigate to test route" }));
    await screen.findByRole("img", { name: "diagram.png version 1" });
    expect(getArtifactText).not.toHaveBeenCalledWith("artifact-image");
  } finally {
    view.unmount();
    getArtifactText.mockRestore();
    restore();
  }
});

test("IssuePage opens a non-spec document at its version route", async () => {
  const user = userEvent.setup();
  const documentArtifact = {
    created_at: "2026-09-09T01:00:00Z",
    created_by: { id: "alice", kind: "user" as const },
    id: "artifact-design",
    issue_key: "CORE-1",
    project: "CORE",
    kind: "doc" as const,
    name: "design.md",
    primary: false,
    ref_key: "CORE-1/design",
    session_id: null,
    slug: "design",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" as const }],
        created_at: "2026-09-09T01:00:00Z",
        mime: "text/markdown",
        named: true,
        number: 1,
        sha256: "document-sha",
        size: 10,
        summary: "Initial design",
      },
    ],
  };
  const restore = stubIssuePage({ ...issue, artifacts: [...issue.artifacts, documentArtifact] });
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({
    ...documentArtifact,
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Design",
    version: 1,
    unsettled: false,
    token: "sha256:design",
  });
  const view = renderIssuePage("/issues/CORE-1/artifacts/design");

  try {
    await screen.findByRole("tab", { name: "Artifacts 2", selected: true });
    expect(screen.getByRole("heading", { name: "design.md" })).not.toBeNull();
    expect(screen.getAllByRole("button", { name: pickNamed("Version") })).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: pickNamed("Version") }));
    await user.click(screen.getByRole("option", { name: "Version 1 — Initial design" }));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe(
        "/issues/CORE-1/artifacts/design?v=1"
      )
    );
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    restore();
  }
});

/** A document's version, as the issue's document list carries it. */
function documentVersion(number: number, summary: string | null) {
  return {
    authors: [{ id: "alice", kind: "user" as const }],
    created_at: `2026-09-09T0${number}:00:00Z`,
    mime: "text/markdown",
    named: summary !== null,
    number,
    sha256: `version-${number}-sha`,
    size: 10,
    summary,
  };
}

// INFRA-3135, R3: "Every list of options a reader picks from holds a text box that narrows the
// options." A document page's Version is such a list: its options are the document's versions,
// which grow as it is written. Opened, it holds a text box of its own, a word typed into it
// leaves only the versions that match, and a pick opens that version, pushed onto the history,
// with the focus on the Version control of the page it opened.
test("a document page's Version list holds a text box that narrows its versions", async () => {
  const user = userEvent.setup();
  const documentArtifact = {
    created_at: "2026-09-09T01:00:00Z",
    created_by: { id: "alice", kind: "user" as const },
    id: "artifact-design",
    issue_key: "CORE-1",
    project: "CORE",
    kind: "doc" as const,
    name: "design.md",
    primary: false,
    ref_key: "CORE-1/design",
    session_id: null,
    slug: "design",
    versions: [
      documentVersion(1, "Initial design"),
      documentVersion(2, null),
      documentVersion(3, "Settled design"),
    ],
  };
  const restore = stubIssuePage({ ...issue, artifacts: [...issue.artifacts, documentArtifact] });
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({ ...documentArtifact });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Design",
    version: 3,
    unsettled: false,
    token: "sha256:design",
  });
  const view = renderIssuePage("/issues/CORE-1/artifacts/design");

  try {
    await screen.findByRole("heading", { name: "design.md" });
    const before = new Set(textBoxes());
    await user.click(screen.getByLabelText("Version"));
    await waitFor(() =>
      expect(
        screen.queryAllByRole("option", { name: /^Version 1 — Initial design$/ }).length
      ).toBeGreaterThan(0)
    );
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, "the Version list holds no text box of its own").toHaveLength(1);
    const list = listOf(own[0] as HTMLElement);
    await user.type(own[0] as HTMLElement, "settled");
    await waitFor(() =>
      expect(
        within(list).queryAllByRole("option", { name: /^(Current|Version 1\b)/ }),
        `"settled" leaves Current and Version 1 in the Version list`
      ).toHaveLength(0)
    );
    await user.click(within(list).getByRole("option", { name: "Version 3 — Settled design" }));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe(
        "/issues/CORE-1/artifacts/design?v=3"
      )
    );
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Version Version 3 — Settled design" })
      ).toHaveFocus()
    );
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    restore();
  }
});

test("IssuePage shows an unavailable image version instead of the latest image", async () => {
  const imageArtifact = {
    created_at: "2026-09-09T01:00:00Z",
    created_by: { id: "alice", kind: "user" as const },
    id: "artifact-image",
    issue_key: "CORE-1",
    project: "CORE",
    kind: "image" as const,
    name: "diagram.png",
    primary: false,
    ref_key: "CORE-1/diagram-png",
    session_id: null,
    slug: "diagram-png",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" as const }],
        created_at: "2026-09-09T01:00:00Z",
        mime: "image/png",
        named: false,
        number: 1,
        sha256: "image-sha",
        size: 10,
        summary: null,
      },
    ],
  };
  const restore = stubIssuePage({ ...issue, artifacts: [...issue.artifacts, imageArtifact] });
  const view = renderIssuePage("/issues/CORE-1/artifacts/diagram-png?v=999");

  try {
    await screen.findByRole("tab", { name: "Artifacts 2", selected: true });
    expect(screen.getByText("Version 999 is not available for this artifact.")).not.toBeNull();
    expect(screen.queryByRole("img", { name: "diagram.png version 1" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage explains when an artifact slug does not exist", async () => {
  const restore = stubIssuePage(issue);
  const view = renderIssuePage("/issues/CORE-1/artifacts/missing");

  try {
    await screen.findByText("No artifact missing on CORE-1.");
    expect(screen.getByRole("link", { name: "View artifacts" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/artifacts"
    );
    expect(screen.getByRole("tablist", { name: "Issue detail" })).not.toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

// A document renamed to a slug-shaped name keeps the slug its first name gave it, and a reference
// written with its current name links to the page at that name: the page finds the document as
// the link did (`artifactAtAddress`), rather than answering that the issue holds no such artifact.
test("IssuePage opens a document at its current name when its slug kept an earlier one", async () => {
  const documentArtifact = {
    created_at: "2026-09-09T01:00:00Z",
    created_by: { id: "alice", kind: "user" as const },
    id: "artifact-notes",
    issue_key: "CORE-1",
    project: "CORE",
    kind: "doc" as const,
    name: "launch-notes",
    primary: false,
    ref_key: "CORE-1/notes-md",
    session_id: null,
    slug: "notes-md",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" as const }],
        created_at: "2026-09-09T01:00:00Z",
        mime: "text/markdown",
        named: false,
        number: 1,
        sha256: "notes-sha",
        size: 10,
        summary: null,
      },
    ],
  };
  const restore = stubIssuePage({ ...issue, artifacts: [...issue.artifacts, documentArtifact] });
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({ ...documentArtifact });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Notes",
    version: 1,
    token: "sha256:notes",
    unsettled: false,
  });
  const view = renderIssuePage("/issues/CORE-1/artifacts/launch-notes");

  try {
    await screen.findByRole("tab", { name: "Artifacts 2", selected: true });
    expect(screen.getByRole("heading", { name: "launch-notes" })).not.toBeNull();
    expect(screen.queryByText("No artifact launch-notes on CORE-1.")).toBeNull();
    await waitFor(() => expect(getArtifactText).toHaveBeenCalledWith("artifact-notes"));
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    restore();
  }
});

test("IssuePage hides the Artifacts panel after switching to Spec", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const view = renderIssuePage("/issues/CORE-1/artifacts");

  try {
    await screen.findByRole("tab", { name: "Artifacts 1", selected: true });
    await user.click(screen.getByRole("tab", { name: "Spec" }));
    await screen.findByRole("tab", { name: "Spec", selected: true });
    const artifactsPanel = view.container.querySelector<HTMLDivElement>("#issue-artifacts-panel");
    expect(artifactsPanel?.hidden).toBe(true);
    expect(artifactsPanel?.getAttribute("aria-hidden")).toBe("true");
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage encodes primary-document version selection in the artifact route", async () => {
  const user = userEvent.setup();
  const primaryArtifact = issue.artifacts[0];
  if (primaryArtifact === undefined) {
    throw new Error("IssuePage test fixture needs a primary document.");
  }
  const versionedIssue = {
    ...issue,
    artifacts: [
      {
        ...primaryArtifact,
        versions: [
          {
            authors: [{ id: "alice", kind: "user" as const }],
            created_at: "2026-09-09T01:00:00Z",
            mime: "text/markdown",
            named: true,
            number: 1,
            sha256: "primary-sha",
            size: 10,
            summary: "Initial spec",
          },
        ],
      },
    ],
  };
  const restore = stubIssuePage(versionedIssue);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({
    ...versionedIssue.artifacts[0],
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Primary",
    version: 1,
    unsettled: false,
    token: "sha256:primary",
  });
  const view = renderIssuePage("/issues/CORE-1/spec");

  try {
    await user.click(await screen.findByRole("button", { name: pickNamed("Version") }));
    await user.click(screen.getByRole("option", { name: "Version 1 — Initial spec" }));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe(
        "/issues/CORE-1/artifacts/spec?v=1"
      )
    );
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    restore();
  }
});

// INFRA-3135, R3, as the issue page's Spec tab draws it: the Spec's Version is a list of the
// spec's versions, which grow as it is written. Opened, it holds a text box of its own, a word
// typed into it leaves only the versions that match, and a pick opens that version with the
// focus on the Version control of the tab row it opened.
test("the Spec tab's Version list holds a text box that narrows its versions", async () => {
  const user = userEvent.setup();
  const primaryArtifact = issue.artifacts[0];
  if (primaryArtifact === undefined) {
    throw new Error("IssuePage test fixture needs a primary document.");
  }
  const versioned = {
    ...primaryArtifact,
    versions: [documentVersion(1, "Initial spec"), documentVersion(2, "Settled spec")],
  };
  const restore = stubIssuePage({ ...issue, artifacts: [versioned] });
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({ ...versioned });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Primary",
    version: 2,
    unsettled: false,
    token: "sha256:primary",
  });
  const view = renderIssuePage("/issues/CORE-1/spec");

  try {
    const tabs = await screen.findByTestId("issue-tabs");
    const before = new Set(textBoxes());
    await user.click(await within(tabs).findByLabelText("Version"));
    await waitFor(() =>
      expect(
        screen.queryAllByRole("option", { name: /^Version 1 — Initial spec$/ }).length
      ).toBeGreaterThan(0)
    );
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, "the Spec's Version list holds no text box of its own").toHaveLength(1);
    const list = listOf(own[0] as HTMLElement);
    await user.type(own[0] as HTMLElement, "settled");
    await waitFor(() =>
      expect(
        within(list).queryAllByRole("option", { name: /^(Current version|Version 1\b)/ }),
        `"settled" leaves Current version and Version 1 in the Spec's Version list`
      ).toHaveLength(0)
    );
    await user.click(within(list).getByRole("option", { name: "Version 2 — Settled spec" }));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe(
        "/issues/CORE-1/artifacts/spec?v=2"
      )
    );
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    await waitFor(() =>
      expect(
        within(screen.getByTestId("issue-tabs")).getByRole("button", {
          name: "Version Version 2 — Settled spec",
        })
      ).toHaveFocus()
    );
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    restore();
  }
});

test("IssuePage renders exactly one Version list on the Spec tab", async () => {
  const primaryArtifact = issue.artifacts[0];
  if (primaryArtifact === undefined) {
    throw new Error("IssuePage test fixture needs a primary document.");
  }
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({
    ...primaryArtifact,
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Primary",
    version: 1,
    unsettled: false,
    token: "sha256:primary",
  });
  const view = renderIssuePage("/issues/CORE-1/spec");

  try {
    await screen.findByRole("button", { name: pickNamed("Version") });
    expect(screen.getAllByRole("button", { name: pickNamed("Version") })).toHaveLength(1);
    expect(screen.queryByTestId("artifact-header")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    restore();
  }
});
test("IssuePage keeps version controls in the active Spec tab row", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({
    ...issue.artifacts[0],
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Primary",
    version: 1,
    unsettled: false,
    token: "sha256:primary",
  });
  const view = renderIssuePage("/issues/CORE-1/spec");

  try {
    const tabs = await screen.findByTestId("issue-tabs");
    expect(within(tabs).getByRole("button", { name: pickNamed("Version") })).not.toBeNull();
    expect(within(tabs).getByRole("button", { name: "Name version" })).not.toBeNull();
    expect(screen.queryByTestId("spec-document-toolbar")).not.toBeInTheDocument();

    for (const tab of ["Conversation", "Children", "Artifacts 1", "Activity"] as const) {
      await user.click(screen.getByRole("tab", { name: tab }));
      await screen.findByRole("tab", { name: tab, selected: true });
      expect(screen.queryByRole("button", { name: pickNamed("Version") })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Name version" })).not.toBeInTheDocument();
    }
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    restore();
  }
});

// The Spec tab's Name version is held, not disabled, while the version its dialog names is
// saving. The dialog gives the focus back to it as the dialog closes, in the commit before the
// page learns that the save has ended, and a disabled Name version took no focus there, so it
// fell to the page's body. Whether the save is answered or the reader cancels the dialog while it
// is out, the focus is on Name version once the dialog has gone.
test.each(["answered", "cancelled while it is out"] as const)(
  "the Spec tab's Name version takes the focus back from its dialog, the save %s",
  async (how) => {
    const user = userEvent.setup();
    const restore = stubIssuePage(issue);
    const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({ ...issue.artifacts[0] });
    const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "# Primary",
      version: 1,
      unsettled: false,
      token: "sha256:primary",
    });
    const answer = Promise.withResolvers<Version>();
    const createArtifactVersion = spyOn(api, "createArtifactVersion").mockReturnValue(
      answer.promise
    );
    const view = renderIssuePage("/issues/CORE-1/spec");
    const opener = () =>
      within(screen.getByTestId("issue-tabs")).getByRole<HTMLButtonElement>("button", {
        name: "Name version",
      });
    try {
      await screen.findByTestId("issue-tabs");
      await user.click(opener());
      const dialog = await screen.findByRole("dialog", { name: "Name this version" });
      const summary = within(dialog).getByLabelText("What changed?");
      await waitFor(() => expect(document.activeElement === summary).toBe(true));
      await user.paste("Settled the rollout");
      await user.keyboard("{Enter}");
      await waitFor(() => expect(createArtifactVersion).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(opener().getAttribute("aria-disabled")).toBe("true"));
      expect(opener().disabled).toBe(false);

      if (how === "answered") {
        await act(async () =>
          answer.resolve({
            authors: [{ id: "alice", kind: "user" }],
            created_at: "2026-09-11T00:00:00Z",
            named: true,
            number: 2,
            summary: "Settled the rollout",
          })
        );
      } else {
        await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      }
      await waitFor(() =>
        expect(screen.queryByRole("dialog", { name: "Name this version" })).not.toBeInTheDocument()
      );
      await afterFrameAndTasks();
      // What holds the focus, as a string a failed check prints whole.
      const active = document.activeElement;
      expect(active === document.body ? "the body" : active?.getAttribute("aria-label")).toBe(
        "Name version"
      );
    } finally {
      view.unmount();
      createArtifactVersion.mockRestore();
      getArtifact.mockRestore();
      getArtifactText.mockRestore();
      restore();
    }
  }
);

test("IssuePage copies the issue key on click, its reference on a modifier click, and the Spec's reference at the shown version", async () => {
  const user = userEvent.setup();
  const originalClipboard = navigator.clipboard;
  const writeText = spyOn({ writeText: async () => undefined }, "writeText");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({
    ...issue.artifacts[0],
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Primary",
    version: 1,
    unsettled: false,
    token: "sha256:primary",
  });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "# Primary v1",
    named: false,
    number: 1,
    summary: null,
  });
  const view = renderIssuePage("/issues/CORE-1/spec", "/issues/CORE-1/artifacts/spec?v=1");

  try {
    const keyButton = await screen.findByRole("button", { name: /^Copy issue key CORE-1 · / });
    await user.click(keyButton);
    await waitFor(() => expect(writeText).toHaveBeenLastCalledWith("CORE-1"));
    // A modifier click is the modifier held across the press: user-event's `click` takes no
    // modifier of its own.
    await user.keyboard("{Control>}");
    await user.click(keyButton);
    await user.keyboard("{/Control}");
    await waitFor(() => expect(writeText).toHaveBeenLastCalledWith("dispatch://CORE-1"));

    const tabs = await screen.findByTestId("issue-tabs");
    await user.click(
      within(tabs).getByRole("button", { name: "Copy reference dispatch://CORE-1/spec" })
    );
    await waitFor(() => expect(writeText).toHaveBeenLastCalledWith("dispatch://CORE-1/spec"));

    await user.click(screen.getByRole("link", { name: "Navigate to test route" }));
    await user.click(
      await within(tabs).findByRole("button", {
        name: "Copy reference dispatch://CORE-1/artifact/spec@v1",
      })
    );
    await waitFor(() =>
      expect(writeText).toHaveBeenLastCalledWith("dispatch://CORE-1/artifact/spec@v1")
    );
  } finally {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    getArtifactVersion.mockRestore();
    restore();
  }
});

test("IssuePage updates whose turn when a human clarification is latest", async () => {
  // The ask waits on the reader by name: the count of what waits is the Dashboard's items, and
  // an item is an ask whose turn is this reader's (`features/dashboard/useWaitingItems.ts`'s
  // `readersTurn`; the design's 11.1 row 6).
  const clarifying = {
    ...openIssueAsk,
    last_reply: null,
    waiting_on: "human" as const,
    waiting_on_person: "alice",
  };
  const waitingIssue = { ...issue, open_asks: [clarifying] };
  const restore = stubIssuePage(waitingIssue);
  // The count reads the issue's asks, which the page reads whole (`issueAsksQuery`), so the ask
  // stands there as the server would list it; the stub answers that read with none.
  api.listIssueAsks = async () => [clarifying];
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage("/issues/CORE-1", undefined, undefined, queryClient);

  try {
    // What waits on the reader is an orange dot and orange words, with no fill (the design's
    // Part 5, 22.4 fault 9: "what waits on the reader is an orange dot and orange words"; 21.2
    // rule 8: "One filled badge on the issue page (the status)"; Part 2, 11.1 row 6: "Waiting on
    // you · N" in the one orange).
    const waiting = await screen.findByTestId("issue-whose-turn");
    expect(waiting).toHaveTextContent(/^Waiting on you · 1$/);
    expect([...waiting.classList]).toContain("text-page-waiting-text");
    expect([...waiting.classList].filter((token) => /^(bg|border)-/.test(token))).toEqual([]);
    const dot = waiting.querySelector<HTMLElement>(":scope > [aria-hidden='true']");
    expect(dot?.className.split(" ")).toEqual(
      expect.arrayContaining(["size-2", "rounded-full", "bg-current"])
    );
    act(() => {
      // The reader answered: the ask waits on the agent now, in the issue read the header's
      // "Waiting on agents" counts and in the open asks read its "Waiting on you" counts
      // (`openAsksQuery`), as one answer leaves both; the page's whole asks read moves with them.
      const answered = {
        ...openIssueAsk,
        last_reply: {
          author: { id: "alice", kind: "user" } as const,
          created_at: "2026-09-11T01:00:00Z",
        },
        waiting_on: "agent" as const,
      };
      queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], {
        ...waitingIssue,
        open_asks: [answered],
      });
      queryClient.setQueryData(["asks", "CORE-1"], [answered]);
      queryClient.setQueryData(openAsksQuery("CORE-1").queryKey, [answered]);
    });
    expect(await screen.findByText("Waiting on agents · 1")).not.toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

// A press on "Waiting on you · N" opens the issue's Dashboard with its list of what waits on the
// reader in view (plan PR 5 row 12; the design's Part 2, 11.1 row 6), and N is that list's count.
test("IssuePage's Waiting on you opens the Dashboard at the list it counts", async () => {
  const user = userEvent.setup();
  const clarifying = {
    ...openIssueAsk,
    last_reply: null,
    waiting_on: "human" as const,
    waiting_on_person: "alice",
  };
  const restore = stubIssuePage({ ...issue, open_asks: [clarifying] });
  api.listIssueAsks = async () => [clarifying];
  // The Dashboard the press opens reads the checks' results for its tiles.
  const results = spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never);
  // And the targets of the references its list draws, which this row does not read.
  const targets = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const { scroll, restore: restoreScroll } = watchWindowScrollTo(
    'section[aria-label="Waiting on you"]'
  );
  scroll.mockImplementation(() => {
    expect(screen.getByTestId("dashboard-waiting-count")).toHaveTextContent("1");
  });
  const view = renderIssuePage("/issues/CORE-1");

  try {
    const waiting = await screen.findByRole("link", { name: "Waiting on you · 1" });
    expect(waiting).toHaveAttribute("href", "/issues/CORE-1/dashboard");
    await user.click(waiting);
    await waitFor(() =>
      expect(screen.getByTestId("current-route")).toHaveTextContent("/issues/CORE-1/dashboard")
    );
    const list = await screen.findByRole("region", { name: "Waiting on you" });
    expect(await within(list).findByTestId("dashboard-waiting-count")).toHaveTextContent("1");
    await waitFor(() => expect(scroll.mock.calls).toEqual([[0, 300]]));
  } finally {
    restoreScroll();
    results.mockRestore();
    targets.mockRestore();
    view.unmount();
    restore();
  }
});

test("IssuePage hides whose turn when the server sent open asks without waiting_on", async () => {
  const restore = stubIssuePage({
    ...issue,
    open_asks: [{ ...openIssueAsk, last_reply: null, waiting_on: undefined }],
  });
  const view = renderIssuePage("/issues/CORE-1");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    expect(screen.queryByText(/^Waiting on (you|agents)/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});
test("IssuePage keeps state actions available while approval awaits", async () => {
  const restore = stubIssuePage({
    ...issue,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: { carries_version: null, latest_version: 1, state: "awaiting" },
      },
    ],
  });
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const pin = screen.getByRole("button", { name: "Pin issue" });
    expect(pin).not.toBeNull();
    expect(pin).toHaveAttribute("aria-pressed", "false");
    expect(pin.querySelector("path")?.getAttribute("fill")).toBe("none");

    const stateRow = screen.getByTestId("issue-state");
    expect(within(stateRow).getByRole("button", { name: pickNamed("Status") })).not.toBeNull();
    expect(
      within(stateRow).getByRole("button", { name: pickNamed("Priority of CORE-1") })
    ).not.toBeNull();
    // The approval stands in the sidebar's Review group (the design's Part 2, 11.2). The group
    // draws its three controls once the page's reads have gone quiet, or at the bound of the
    // place it stands in (`IssueSidebarGroups`'s `useSettledAboveIt`), so they are awaited.
    const review = within(await openIssueDetails(userEvent.setup())).getByTestId("issue-review");
    expect(await within(review).findByRole("button", { name: "Awaiting approval" })).not.toBeNull();
    expect(within(review).getByRole("button", { name: "Approve" })).not.toBeNull();
    // Close is the header's action, at the end of its first line.
    expect(
      within(screen.getByTestId("issue-actions")).getByRole("button", { name: "Close issue" })
    ).not.toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

// The priorities an issue advances are chips with the picker's "+" after them, the value of the
// Advances row of the sidebar's Where it sits group at every width: Advances is one of the
// properties the sidebar holds, and the header's state line holds the issue's own status and
// P0-P3 tag, not the priorities it advances (`e2e/priorities.e2e.ts` reads them at a desktop's
// width and a phone's).
test("IssuePage draws the priorities' chips in the Advances row of the sidebar, not in the state row", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const stateRow = screen.getByTestId("issue-state");
    expect(within(stateRow).queryByTestId("issue-advances")).toBeNull();
    const row = sidebarRow(await openIssueDetails(user), "Advances");
    expect(within(row).getByText("Advances").tagName).toBe("SPAN");
    const line = within(row).getByTestId("issue-advances");
    expect(within(line).getByRole("button", { name: "Add a priority to CORE-1" })).not.toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

const unwrittenSteps: ApprovalGateLine[] = [
  { approval: null, artifact_id: null, step: "criteria" },
];

test("IssuePage draws a gated root issue's steps where the Review group's one chip sat", async () => {
  const spec = {
    ...issue.artifacts[0],
    approval: { carries_version: null, latest_version: 1, state: "awaiting" },
  };
  const restore = stubIssuePage({
    ...issue,
    approval_gate: [
      ...unwrittenSteps,
      { approval: spec.approval, artifact_id: spec.id, step: "spec" },
    ],
    artifacts: [spec],
  });
  const listProjects = spyOn(api, "listProjects");
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const review = within(await openIssueDetails(userEvent.setup())).getByTestId("issue-review");
    const steps = await within(review).findByTestId("issue-approval-steps");
    // One line per gated step, in the order the deployment published them.
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["criteria", "spec"]);
    // The primary document keeps today's chip and its review actions, inside its own step.
    expect(within(steps).getByRole("button", { name: "Awaiting approval" })).not.toBeNull();
    expect(within(steps).getByRole("button", { name: "Approve" })).not.toBeNull();
    // The step nobody has written says so, rather than borrowing the spec's state.
    expect(within(steps).getAllByText("Not requested").length).toBe(1);
    // The steps take the chip's place when one of them holds the primary document: the group
    // draws one approval area, not both, so it carries one pair of controls.
    expect(within(review).queryAllByRole("button", { name: "Awaiting approval" }).length).toBe(1);
    expect(within(review).queryAllByRole("button", { name: "Approve" }).length).toBe(1);
    // Repository still uses the project list; Review gets its gate from the issue read.
    expect(listProjects).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listProjects.mockRestore();
    restore();
  }
});

// The Review group names every gated document, and under a step whose approval the tree's gate
// waits on - the gate holds the tree there and the document is not approved - it says so (the
// design's 11.2, Review; step 9's review, fix 13). An approved step says nothing of it.
test("IssuePage's Review group says the tree waits on a held step's approval", async () => {
  const spec = {
    ...issue.artifacts[0],
    approval: { carries_version: null, latest_version: 1, state: "awaiting" },
  };
  const verification = {
    ...issue.artifacts[0],
    approval: { carries_version: 1, latest_version: 1, state: "approved" },
    id: "artifact-verification",
    kind: "verification",
    name: "verification.md",
  };
  const restore = stubIssuePage({
    ...issue,
    approval_gate: [
      { approval: spec.approval, artifact_id: spec.id, step: "spec" },
      { approval: verification.approval, artifact_id: verification.id, step: "criteria" },
    ],
    artifacts: [spec, verification],
    design_gates: [
      { artifact_id: spec.id, holds: true, step: "spec" },
      { artifact_id: verification.id, holds: true, step: "criteria" },
    ],
  } as IssueDetails);
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const review = within(await openIssueDetails(userEvent.setup())).getByTestId("issue-review");
    await within(review).findByTestId("issue-approval-steps");
    const waits = Array.from(review.querySelectorAll("[data-approval-step-waits]"));
    expect(waits.map((line) => line.getAttribute("data-approval-step-waits"))).toEqual(["spec"]);
    expect(waits[0]).toHaveTextContent("The tree waits on its approval.");
    expect(waits[0]).toBeVisible();
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage draws the steps of a root whose parent is in another project", async () => {
  // The issue read identifies CORE-1 as a root of CORE even under a parent in another project.
  const restore = stubIssuePage({
    ...issue,
    approval_gate: [
      ...unwrittenSteps,
      { approval: null, artifact_id: issue.primary_artifact_id, step: "spec" },
    ],
    parent: "OTHR-6",
  });
  const listProjects = spyOn(api, "listProjects");
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const review = within(await openIssueDetails(userEvent.setup())).getByTestId("issue-review");
    const steps = await within(review).findByTestId("issue-approval-steps");
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["criteria", "spec"]);
    expect(listProjects).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listProjects.mockRestore();
    restore();
  }
});

test("IssuePage keeps the primary document's chip when no gated step reviews it", async () => {
  const restore = stubIssuePage({
    ...issue,
    // A deployment can gate Verification without gating the spec.
    approval_gate: unwrittenSteps,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: { carries_version: null, latest_version: 1, state: "awaiting" },
      },
    ],
  });
  const listProjects = spyOn(api, "listProjects");
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const review = within(await openIssueDetails(userEvent.setup())).getByTestId("issue-review");
    const steps = await within(review).findByTestId("issue-approval-steps");
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["criteria"]);
    // The step holds no primary document, so it carries neither its state nor its actions.
    expect(within(steps).getAllByText("Not requested").length).toBe(1);
    expect(within(steps).queryByRole("button", { name: "Awaiting approval" })).toBeNull();
    // The primary document's own chip stays in the Review group, with both of its controls.
    expect(within(review).getByRole("button", { name: "Awaiting approval" })).not.toBeNull();
    expect(within(review).getByRole("button", { name: "Approve" })).not.toBeNull();
    expect(within(review).getByRole("button", { name: "Request changes" })).not.toBeNull();
    expect(listProjects).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listProjects.mockRestore();
    restore();
  }
});

test("IssuePage fills and marks the issue pin when it is pinned", async () => {
  const restore = stubIssuePage(issue, [], [], {
    dismissed: [],
    last_read_seq: 0,
    pinned: true,
    seq: 0,
  });
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const pin = screen.getByRole("button", { name: "Unpin issue" });
    expect(pin).toHaveAttribute("aria-pressed", "true");
    expect(pin.querySelector("path")?.getAttribute("fill")).toBe("currentColor");
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage's pin refreshes the sidebar's pinned list once the pin is saved", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const saved = { dismissed: [], last_read_seq: 0, pinned: true, seq: 1 };
  const putIssueState = spyOn(api, "putIssueState").mockResolvedValue(saved);
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  // The sidebar's read of the pinned issues, as it is cached beside the page.
  queryClient.setQueryData(["issues", "pinned"], []);
  const view = renderIssuePage("/issues/CORE-1/conversation", undefined, undefined, queryClient);

  try {
    await within(view.container).findByRole("heading", { level: 1, name: issue.title });
    expect(queryClient.getQueryState(["issues", "pinned"])?.isInvalidated).toBe(false);
    await user.click(within(view.container).getByRole("button", { name: "Pin issue" }));
    await waitFor(() =>
      expect(queryClient.getQueryState(["issues", "pinned"])?.isInvalidated).toBe(true)
    );
    // The pin is a keyed write of the page's store, so its bounds name the key it goes under.
    expect(putIssueState).toHaveBeenCalledWith(
      "CORE-1",
      { pinned: true },
      expect.objectContaining({ key: expect.any(String) })
    );
  } finally {
    view.unmount();
    putIssueState.mockRestore();
    restore();
  }
});
test("IssuePage keeps an unrequested draft approval passive", async () => {
  const restore = stubIssuePage({
    ...issue,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: { carries_version: null, latest_version: 1, state: "draft" },
      },
    ],
  });
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    expect(screen.queryByRole("button", { name: "Draft" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Approve$/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Request changes" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage shows a failed historical document version", async () => {
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({
    ...issue.artifacts[0],
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Primary",
    version: 1,
    unsettled: false,
    token: "sha256:primary",
  });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockRejectedValue(
    new Error("missing version")
  );
  const view = renderIssuePage("/issues/CORE-1/artifacts/spec?v=999");

  try {
    await screen.findByText("No version 999 of spec.md.");
    expect(screen.getByRole("link", { name: "View current version" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/spec"
    );
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    getArtifactVersion.mockRestore();
    restore();
  }
});

test("IssuePage closes an issue and reopens it into Backlog", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue({
    ...issue.artifacts[0],
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "The mounted specification",
    version: 1,
    unsettled: false,
    token: "sha256:mounted-specification",
  });
  const closeSave = Promise.withResolvers<IssueDetails>();
  const reopenSave = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) => {
    if (input.status === "done") return closeSave.promise;
    if (input.status === "backlog") return reopenSave.promise;
    throw new Error(`Unexpected issue update: ${JSON.stringify(input)}`);
  });
  const view = renderIssuePage();

  try {
    // An open issue's list offers no Done: an issue closes through Close issue.
    const openStatus = await findStatusTrigger();
    await user.click(openStatus);
    expect(rows(within(panelOf(openStatus)).getByRole("listbox"))).not.toContain("Done");
    await user.keyboard("{Escape}");
    expect(statusList()).toBeNull();

    await user.click(screen.getByRole("button", { name: "Close issue" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "done" }, keyedAttempt)
    );
    // While the write is in flight the control is held (`heldPress`), never disabled, so it keeps
    // the focus: a second press queues no second close.
    const close = screen.getByRole("button", { name: "Close issue" });
    expect(close).toHaveAttribute("aria-disabled", "true");
    const closes = patchIssue.mock.calls.length;
    await user.click(close);
    expect(patchIssue.mock.calls.length).toBe(closes);
    await act(async () => {
      closeSave.resolve({ ...issue, closed_at: "2026-09-12T10:00:00Z", status: "done" });
      await closeSave.promise;
    });

    expect(await screen.findByText("This issue is closed.")).toBeTruthy();
    // A closed issue's Status takes no pick: its trigger is held, never disabled.
    const closedStatus = statusTrigger();
    expect(closedStatus).toHaveAttribute("aria-disabled", "true");
    expect(closedStatus).toHaveAccessibleName("Status Done");

    await user.click(screen.getByRole("button", { name: "Reopen issue" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
    );
    const reopen = screen.getByRole("button", { name: "Reopen issue" });
    expect(reopen).toHaveAttribute("aria-disabled", "true");
    const reopens = patchIssue.mock.calls.length;
    await user.click(reopen);
    expect(patchIssue.mock.calls.length).toBe(reopens);
    await act(async () => {
      reopenSave.resolve({ ...issue, status: "backlog" });
      await reopenSave.promise;
    });

    await waitFor(() =>
      expect(screen.queryByText("This issue is closed.")).not.toBeInTheDocument()
    );
    await waitFor(() => expect(statusTrigger()).toHaveAccessibleName("Status Backlog"));
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    restore();
  }
});

test("IssuePage lets a human move a Todo issue to In progress", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    status: "in_progress",
  });
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    const status = await findStatusTrigger();
    expect(status).toHaveAccessibleName("Status Todo");
    await user.click(status);
    const list = within(panelOf(status)).getByRole("listbox", { name: "Status options" });
    expect(rows(list)).toEqual([
      "Triage",
      "Icebox",
      "Backlog",
      "✓Todo",
      "In progress",
      "Testing",
      "Needs review",
      "Retro",
    ]);

    await user.click(within(list).getByRole("option", { name: "In progress" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "in_progress" }, keyedAttempt)
    );
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

/** The issue header's Status: the shared list's single pick, named `Status` and then the status
 *  it shows (`MultiSelect`). Today's header draws no state line of its own - the design's 11.1
 *  puts the status, the priority and the turn on the header's own row - so the pick is found in
 *  the header (`data-issue-header`), where `main` found it in `issue-state-actions`. */
function statusTrigger(): HTMLElement {
  return within(screen.getByTestId("issue-header")).getByRole("button", {
    name: pickNamed("Status"),
  });
}

/** The header's Status, once the page has drawn the header. */
async function findStatusTrigger(): Promise<HTMLElement> {
  return within(await screen.findByTestId("issue-header")).findByRole("button", {
    name: pickNamed("Status"),
  });
}

/** The list the Status stands open on, or `null` while it is shut. */
function statusList(): HTMLElement | null {
  return screen.queryByRole("listbox", { name: "Status options" });
}

/** The `issue` scope's `s` as `?` lists it: enabled while the Status takes input. */
const statusKey = () =>
  appKeymap.describe().find((entry) => entry.scope === "issue" && entry.id === "status");

// The header's Status, one case per row of its states (INFRA-3135 t27): the shared list's single
// pick, whose text box narrows the statuses, held by `aria-disabled` while its write is out.

test("the header's Status holds a text box that narrows the statuses to the words typed in it", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const view = renderIssuePage();

  try {
    const trigger = await findStatusTrigger();
    expect(trigger).toHaveAccessibleName("Status Todo");
    await user.click(trigger);
    const box = await screen.findByRole("combobox", { name: "Search statuses" });
    expect(box).toHaveFocus();
    const list = listOf(box);
    expect(list).toHaveAccessibleName("Status options");
    expect(rows(list)).toHaveLength(8);

    await user.keyboard("re");
    expect(rows(list)).toEqual(["In progress", "Needs review", "Retro"]);
    await user.keyboard("t");
    expect(rows(list)).toEqual(["Retro"]);
    await user.keyboard("x");
    expect(within(list).queryAllByRole("option")).toEqual([]);
    expect(within(list).getByText("No status matches that.")).toBeTruthy();
  } finally {
    view.unmount();
    restore();
  }
});

test("a pick from the header's Status sends one write of that status, and a pick of the status it shows sends none", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, status: "in_progress" });
  const view = renderIssuePage();

  try {
    await findStatusTrigger();
    // As a select set to the value it holds fires nothing.
    await pickIn(user, statusTrigger, "Todo");
    expect(statusList()).toBeNull();
    expect(patchIssue).not.toHaveBeenCalled();

    await pickIn(user, statusTrigger, "In progress");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "in_progress" }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("while its write is out the header's Status is held by aria-disabled, keeps the focus, and is never disabled", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
  const view = renderIssuePage();

  try {
    const trigger = await findStatusTrigger();
    expect(trigger).not.toHaveAttribute("aria-disabled");
    await pickIn(user, statusTrigger, "In progress");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "in_progress" }, keyedAttempt)
    );

    expect(trigger).toHaveAttribute("aria-disabled", "true");
    expect(trigger).not.toHaveAttribute("disabled");
    expect(trigger).toHaveFocus();
    // It shows the status out while the write is.
    expect(trigger).toHaveAccessibleName("Status In progress");
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("while its write is out a press of the header's Status opens nothing, and a pick from the list that stood open sends no second write", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
  const view = renderIssuePage();

  try {
    const trigger = await findStatusTrigger();
    await user.click(trigger);
    const list = await screen.findByRole("listbox", { name: "Status options" });
    // A write of the issue's status goes out while the list stands open: the one the palette's
    // Close issue row sends.
    const close = appKeymap.actions().find((action) => action.id === "close");
    act(() => close?.run());
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "done" }, keyedAttempt)
    );
    expect(trigger).toHaveAttribute("aria-disabled", "true");

    await user.click(within(list).getByRole("option", { name: "Backlog" }));
    expect(trigger).toHaveFocus();
    for (const press of ["{Enter}", " ", "{ArrowDown}", "b"]) {
      await user.keyboard(press);
      expect(statusList(), press).toBeNull();
      expect(textBoxes(), press).toEqual([]);
    }
    await user.click(trigger);
    expect(statusList()).toBeNull();
    expect(trigger).toHaveFocus();
    expect(patchIssue.mock.calls.map((call) => call[1])).toEqual([{ status: "done" }]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("once its write is answered the header's Status shows the server's status and keeps the focus", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
  const view = renderIssuePage();

  try {
    const trigger = await findStatusTrigger();
    const header = within(screen.getByTestId("issue-header"));
    await pickIn(user, statusTrigger, "In progress");
    await waitFor(() => expect(trigger).toHaveAttribute("aria-disabled", "true"));
    expect(header.getByText("Saving…")).toBeTruthy();
    await act(async () => {
      save.resolve({ ...issue, status: "in_progress" });
      await save.promise;
    });

    await waitFor(() => expect(trigger).not.toHaveAttribute("aria-disabled"));
    expect(trigger).toHaveAccessibleName("Status In progress");
    expect(trigger).toHaveFocus();
    expect(header.queryByText("Saving…")).toBeNull();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a refused write of the header's Status is reported in the pending changes and not in the header, and the Status shows the issue's status again", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" })
  );
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage("/issues/CORE-1", undefined, undefined, queryClient);
  // The shell's indicator, which reports a status pick's refusal (`statusPickOnly`).
  const indicator = render(
    <QueryClientProvider client={queryClient}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );

  try {
    const trigger = await findStatusTrigger();
    await pickIn(user, statusTrigger, "Backlog");
    await waitFor(() =>
      expect(screen.getByTestId("pending-writes")).toHaveTextContent(
        "Not saved: CORE-1 set to backlog — the write was refused"
      )
    );

    const header = screen.getByTestId("issue-header");
    expect(within(header).queryByRole("alert")).toBeNull();
    expect(within(header).queryByText("Could not update this issue.")).toBeNull();
    expect(trigger).not.toHaveAttribute("aria-disabled");
    expect(trigger).toHaveAccessibleName("Status Todo");
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    indicator.unmount();
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a press of a closed issue's Status opens nothing", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({ ...issue, closed_at: "2026-09-12T10:00:00Z", status: "done" });
  const patchIssue = answerIssuePatches();
  const view = renderIssuePage();

  try {
    const trigger = await findStatusTrigger();
    expect(trigger).toHaveAccessibleName("Status Done");
    expect(trigger).toHaveAttribute("aria-disabled", "true");
    expect(trigger).not.toHaveAttribute("disabled");

    await user.click(trigger);
    expect(statusList()).toBeNull();
    await user.keyboard("{ArrowDown}");
    expect(statusList()).toBeNull();
    expect(textBoxes()).toEqual([]);
    expect(statusKey()?.enabled).toBe(false);
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("`s` puts the focus on the header's Status while it takes input, and is not offered while its write holds it", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
  const view = renderIssuePage();

  try {
    const trigger = await findStatusTrigger();
    expect(statusKey()?.enabled).toBe(true);
    await user.keyboard("s");
    expect(trigger).toHaveFocus();
    // Focused, not opened.
    expect(statusList()).toBeNull();

    await pickIn(user, statusTrigger, "In progress");
    await waitFor(() => expect(trigger).toHaveAttribute("aria-disabled", "true"));
    act(() => trigger.blur());
    expect(statusKey()?.enabled).toBe(false);
    await user.keyboard("s");
    expect(document.activeElement === document.body).toBe(true);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("Escape takes the focus off the focused header Status, whether its write holds it or not", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
  const view = renderIssuePage();

  try {
    const trigger = await findStatusTrigger();
    await user.keyboard("s");
    expect(trigger).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(document.activeElement === document.body).toBe(true);

    await pickIn(user, statusTrigger, "In progress");
    await waitFor(() => expect(trigger).toHaveAttribute("aria-disabled", "true"));
    expect(trigger).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(document.activeElement === document.body).toBe(true);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("IssuePage reports a failed issue read on an item deep link instead of loading forever", async () => {
  // The landing waits on the issue to tell it which document an anchor names, so a page that
  // read the landing's pending state before the issue's error showed "Loading issue…" for good.
  const restore = stubIssuePage(issue);
  api.getIssue = async () => {
    throw new ApiError(500, { code: "SERVER_ERROR", error: "boom" });
  };
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: { ...itemComment },
    replies: [],
  });
  const view = renderIssuePage(`/issues/CORE-1/comments/${itemComment.id}`);

  try {
    expect(await screen.findByText("Couldn't load this issue")).not.toBeNull();
    expect(screen.getByRole("button", { name: "Retry" })).not.toBeNull();
    expect(screen.queryByText("Loading issue…")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getComment.mockRestore();
    restore();
  }
});

// INFRA-869. An address may write an item's id short; the page resolves it, opens the item
// under the whole id, and rewrites the address to it.
const WHOLE_ID = "4c9f3e12-1111-4222-8333-444444444444";
const OTHER_ID = "4c9f3e12-5555-4666-8777-888888888888";
const SHORT_ID = "4c9f3e12";

/** The comment the ids above name: unanchored, so the landing opens its Conversation turn
 *  rather than a document. */
const shortIdComment = { ...itemComment, anchor: null, id: WHOLE_ID };

function GoBack(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      Go back
    </button>
  );
}

/** The issue page over a history of its own, so a test can go back from the address it opened
 *  and see what the page left behind it. */
function renderLandingHistory(entries: string[]) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const runtime = fakeDocumentRuntime({});
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={entries} initialIndex={entries.length - 1}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <DocumentRuntime.Provider value={runtime.runtime}>
            <MarginProvider>
              <CurrentRoute />
              <GoBack />
              <Routes>
                <Route path="/issues/:key/*" element={<IssuePage />} />
              </Routes>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  window.setTimeout(runtime.sync);
  return view;
}

test("IssuePage reads an item whose address writes its id whole without resolving anything", async () => {
  const restore = stubIssuePage(issue);
  const getReferences = spyOn(api, "getReferences");
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: shortIdComment,
    replies: [],
  });
  const view = renderIssuePage(`/issues/CORE-1/comments/${WHOLE_ID}`);

  try {
    await waitFor(() => expect(getComment).toHaveBeenCalledWith(WHOLE_ID));
    await screen.findByRole("tab", { name: /Conversation/ });
    // The whole id is read once, under itself, and nothing is resolved for it.
    expect(getComment.mock.calls).toEqual([[WHOLE_ID]]);
    expect(getReferences).not.toHaveBeenCalled();
    expect(screen.getByTestId("current-route").textContent).toBe(
      `/issues/CORE-1/comments/${WHOLE_ID}`
    );
  } finally {
    view.unmount();
    getComment.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("IssuePage resolves an address that writes an id short and replaces it with the whole id", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({
      id: WHOLE_ID,
      kind: "comment",
      ref: `dispatch://CORE-1/comment/${WHOLE_ID}`,
    }),
  });
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: shortIdComment,
    replies: [],
  });
  const view = renderLandingHistory(["/issues/CORE-1", `/issues/CORE-1/comments/${SHORT_ID}`]);

  try {
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe(
        `/issues/CORE-1/comments/${WHOLE_ID}`
      )
    );
    expect(getReferences).toHaveBeenCalledWith(`dispatch://CORE-1/comment/${SHORT_ID}`);
    // The item is read under the whole id alone: the prefix is no key anything is cached under.
    await waitFor(() => expect(getComment.mock.calls).toEqual([[WHOLE_ID]]));
    // The rewrite replaced the address, so Back leaves the page the reader came from rather
    // than returning to the short address.
    await user.click(screen.getByRole("button", { name: "Go back" }));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1")
    );
  } finally {
    view.unmount();
    getComment.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("IssuePage lists every item an ambiguous id names, each linking to its whole id", async () => {
  const restore = stubIssuePage(issue);
  const getReferences = spyOn(api, "getReferences").mockRejectedValue(
    new ApiError(409, {
      candidates: [
        {
          first_line: "The first note",
          id: WHOLE_ID,
          issue_key: "CORE-1",
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${WHOLE_ID}`,
        },
        {
          first_line: "The other note",
          id: OTHER_ID,
          issue_key: "CORE-1",
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${OTHER_ID}`,
        },
      ],
      code: ID_AMBIGUOUS,
      error: `the id prefix "${SHORT_ID}" names 2 items; write more of the id`,
    })
  );
  const getComment = spyOn(api, "getComment");
  const view = renderIssuePage(`/issues/CORE-1/comments/${SHORT_ID}`);

  try {
    await screen.findByText("Several items match that link");
    const first = await screen.findByRole("link", { name: "The first note" });
    const other = screen.getByRole("link", { name: "The other note" });
    expect(first).toHaveAttribute("href", `/issues/CORE-1/comments/${WHOLE_ID}`);
    expect(other).toHaveAttribute("href", `/issues/CORE-1/comments/${OTHER_ID}`);
    // The list is a view of the page at the address the reader followed, not a route of its own.
    expect(screen.getByTestId("current-route").textContent).toBe(
      `/issues/CORE-1/comments/${SHORT_ID}`
    );
    expect(getComment).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getComment.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("IssuePage lists a match the reader cannot open by its kind alone, with no empty line", async () => {
  const restore = stubIssuePage(issue);
  const getReferences = spyOn(api, "getReferences").mockRejectedValue(
    new ApiError(409, {
      candidates: [
        {
          first_line: "The first note",
          id: WHOLE_ID,
          issue_key: "CORE-1",
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${WHOLE_ID}`,
        },
        // A direct message: no address to open and no line the reader may read.
        { id: OTHER_ID, kind: "message", ref: "" },
      ],
      code: ID_AMBIGUOUS,
      error: `the id prefix "${SHORT_ID}" names 2 items; write more of the id`,
    })
  );
  const view = renderIssuePage(`/issues/CORE-1/messages/${SHORT_ID}`);

  try {
    await screen.findByText("Several items match that link");
    const rows = screen.getAllByRole("listitem");
    const unreadable = rows.find((row) => row.textContent?.includes("Message"));
    if (unreadable === undefined) throw new Error("the unreadable match is not listed");
    expect(unreadable.textContent?.trim()).toBe("Message");
    expect(unreadable.querySelector("a")).toBeNull();
  } finally {
    view.unmount();
    getReferences.mockRestore();
    restore();
  }
});

// A match that is a post prints the post's first line, so it carries the post's marks: a deleted
// comment has no first line left and its link reads as the deleted line, not its bare id; an
// edited one carries ` · edited` where it stands; one that stands unedited carries neither.
test("IssuePage lists a deleted match as deleted and marks an edited one", async () => {
  const restore = stubIssuePage(issue);
  const thirdId = "4c9f3e12-9999-4aaa-8bbb-cccccccccccc";
  const getReferences = spyOn(api, "getReferences").mockRejectedValue(
    new ApiError(409, {
      candidates: [
        // The deleted match was edited first, so ` · edited` can be drawn, and only the list's
        // own reading of the delete keeps it off.
        {
          deleted_at: "2026-09-09T03:00:00Z",
          deleted_by: { id: "alice", kind: "user" },
          edited_at: "2026-09-09T01:00:00Z",
          id: WHOLE_ID,
          issue_key: "CORE-1",
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${WHOLE_ID}`,
        },
        {
          edited_at: "2026-09-09T02:00:00Z",
          first_line: "The edited note",
          id: OTHER_ID,
          issue_key: "CORE-1",
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${OTHER_ID}`,
        },
        {
          first_line: "The standing note",
          id: thirdId,
          issue_key: "CORE-1",
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${thirdId}`,
        },
      ],
      code: ID_AMBIGUOUS,
      error: `the id prefix "${SHORT_ID}" names 3 items; write more of the id`,
    })
  );
  const view = renderIssuePage(`/issues/CORE-1/comments/${SHORT_ID}`);

  try {
    await screen.findByText("Several items match that link");
    const match = (href: string) => {
      const link = view.container.querySelector(`a[href="${href}"]`);
      const row = link?.closest("li");
      if (link === null || row === null || row === undefined) throw new Error(`${href} unlisted`);
      return { link, row };
    };
    const deleted = await waitFor(() => match(`/issues/CORE-1/comments/${WHOLE_ID}`));
    await waitFor(() => expect(deleted.link.textContent).toContain("Deleted by alice"));
    expect(deleted.link.textContent).not.toContain(WHOLE_ID);
    expect(deleted.row.textContent).not.toContain("edited");
    const edited = match(`/issues/CORE-1/comments/${OTHER_ID}`);
    expect(edited.row.textContent).toContain("CORE-1 · edited");
    expect(edited.link.textContent).toBe("The edited note");
    const standing = match(`/issues/CORE-1/comments/${thirdId}`);
    expect(standing.row.textContent).not.toContain("edited");
    expect(standing.row.querySelector("[data-post-deleted]")).toBeNull();
  } finally {
    view.unmount();
    getReferences.mockRestore();
    restore();
  }
});

// Census row 7.13 of dispatch://INFRA-1523, and the architect's ruling of 2026-11-21 03:47Z: the
// list of an id's matches is drawn from Dispatch's refusal, which the page holds as the read's
// error, not its answer. A match deleted after the list was drawn, and another edited, are
// corrected there as every other copy of a post is (`markCorrectedPost`): the deleted one draws
// the deleted line and none of its first line, the edited one its mark, with no read of the
// prefix since, and the list stays drawn.
test("IssuePage marks a match deleted, and another edited, once their corrections reach the list it drew before them", async () => {
  const restore = stubIssuePage(issue);
  const getReferences = spyOn(api, "getReferences").mockRejectedValue(
    new ApiError(409, {
      candidates: [
        {
          first_line: "The first note",
          id: WHOLE_ID,
          issue_key: "CORE-1",
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${WHOLE_ID}`,
        },
        {
          first_line: "The other note",
          id: OTHER_ID,
          issue_key: "CORE-1",
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${OTHER_ID}`,
        },
      ],
      code: ID_AMBIGUOUS,
      error: `the id prefix "${SHORT_ID}" names 2 items; write more of the id`,
    })
  );
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage(
    `/issues/CORE-1/comments/${SHORT_ID}`,
    undefined,
    undefined,
    queryClient
  );
  const row = (id: string) =>
    view.container.querySelector(`a[href="/issues/CORE-1/comments/${id}"]`)?.closest("li");

  try {
    await screen.findByRole("link", { name: "The first note" });
    const reads = getReferences.mock.calls.length;
    act(() => {
      markCorrectedPost(queryClient, correction("comment", WHOLE_ID, false));
      markCorrectedPost(queryClient, correction("comment", OTHER_ID, true));
    });
    await waitFor(() => expect(row(WHOLE_ID)?.textContent).toContain("Deleted by alice"));
    expect({
      deletedWords: view.container.textContent?.includes("The first note"),
      edited: row(OTHER_ID)?.textContent,
      list: screen.queryByText("Several items match that link") !== null,
      reads: getReferences.mock.calls.length,
    }).toEqual({
      deletedWords: false,
      edited: "CommentCORE-1 · editedThe other note",
      list: true,
      reads,
    });
  } finally {
    view.unmount();
    getReferences.mockRestore();
    restore();
  }
});

test("IssuePage shows its not-found view for an id prefix that names nothing", async () => {
  const restore = stubIssuePage(issue);
  const getReferences = spyOn(api, "getReferences").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: `no comment at ${SHORT_ID}` })
  );
  const getComment = spyOn(api, "getComment");
  const view = renderIssuePage(`/issues/CORE-1/comments/${SHORT_ID}`);

  try {
    expect(await screen.findByText("Comment not found")).not.toBeNull();
    expect(getComment).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getComment.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

// A reader returning to a tab lands where they left it, which is the page moving what it draws
// rather than the reader moving themselves: it goes through the one call that records the write
// (`putTheBoxAt`, `features/doc/readers-place.ts`), so a landing correction armed on this page
// goes on watching (`refocus-when-settled.ts`).
test("a tab put back where the reader left it is the page's own move", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const scrollTo = window.scrollTo;
  let scrolled = 0;
  Object.defineProperty(window, "scrollY", { configurable: true, get: () => scrolled });
  window.scrollTo = ((options?: ScrollToOptions | number, y?: number) => {
    const top = typeof options === "number" ? y : options?.top;
    if (top !== undefined) scrolled = top;
  }) as typeof window.scrollTo;
  const view = renderIssuePage("/issues/CORE-1/activity");

  try {
    await screen.findByRole("tab", { name: "Activity", selected: true });
    // The reader reads down the activity list, then opens another tab, which starts at its own
    // top.
    scrolled = 700;
    await user.click(screen.getByRole("tab", { name: "Children" }));
    await screen.findByRole("tab", { name: "Children", selected: true });
    scrolled = 0;

    await user.click(screen.getByRole("tab", { name: "Activity" }));

    await waitFor(() => expect(window.scrollY).toBe(700));
    expect(thePageLeftItThere(null)).toBe(true);

    // The reader scrolls on from there, and the correction stops.
    scrolled = 240;
    expect(thePageLeftItThere(null)).toBe(false);
  } finally {
    view.unmount();
    restore();
    window.scrollTo = scrollTo;
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

// The same page drawn in a reading column - an issue opened in a pane of its own - where the
// window's offset is a number the reader never moves. A tab's place is read down the box that
// scrolls the page and put back down the same box (`whereTheReaderIs` and `putTheBoxAt`,
// `features/doc/readers-place.ts`); read from the window there, every tab would be recorded at
// the same place and every return would land at the column's top. The row above is the same
// page on its own page, where that box is the page itself and the numbers are unchanged.
test("a tab's place is read down the column that scrolls the page, and put back down it", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  Object.defineProperty(window, "scrollY", { configurable: true, get: () => 0 });
  // happy-dom lays nothing out, computes no overflow and scrolls nothing, so what
  // `whatScrolls` reads to find the box - its overflow and its content standing taller than it
  // does - is stated here, as is the scroll it keeps.
  let scrolled = 0;
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  Object.defineProperty(column, "clientHeight", { configurable: true, get: () => 600 });
  Object.defineProperty(column, "scrollHeight", { configurable: true, get: () => 10_000 });
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = next;
    },
  });
  column.scrollTo = ((options?: ScrollToOptions | number, y?: number) => {
    const top = typeof options === "number" ? y : options?.top;
    if (top !== undefined) scrolled = top;
  }) as typeof column.scrollTo;
  document.body.append(column);
  const view = renderIssuePage("/issues/CORE-1/activity");
  column.append(view.container);

  try {
    await screen.findByRole("tab", { name: "Activity", selected: true });
    // The reader reads down the activity list in the column, then opens another tab, which
    // starts at its own top.
    scrolled = 700;
    await user.click(screen.getByRole("tab", { name: "Children" }));
    await screen.findByRole("tab", { name: "Children", selected: true });
    scrolled = 0;

    await user.click(screen.getByRole("tab", { name: "Activity" }));

    await waitFor(() => expect(column.scrollTop).toBe(700));
    // The page the column does not move stands where it stood, and the column's own move is
    // recorded as the page's own doing.
    expect(window.scrollY).toBe(0);
    expect(thePageLeftItThere(column)).toBe(true);

    // The reader scrolls on from there, and the correction stops.
    scrolled = 240;
    expect(thePageLeftItThere(column)).toBe(false);
  } finally {
    view.unmount();
    column.remove();
    restore();
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

// What references the issue stands at the page's foot as "Referenced by (N)" (the design's Part 2,
// 11.3), N the issue's own count, as today's Details drew it before any read; the list it opens is
// every reference that count holds, the issue's own comments, asks and messages among them, since
// today's page has no outline that holds them instead.
test("IssuePage's foot says Referenced by with the issue's own count, and lists every reference it counts", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({ ...issue, referenced_by_count: 2 });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [
      {
        created_at: "2026-09-10T00:00:00Z",
        direction: "in",
        kind: "mentions",
        node: graphNode({
          id: "OPS-2/spec",
          issue_key: "OPS-2",
          kind: "artifact",
          project: "OPS",
          ref: "dispatch://OPS-2/spec",
        }),
        source_seq: null,
      },
      {
        created_at: "2026-09-11T00:00:00Z",
        direction: "in",
        kind: "mentions",
        node: graphNode({
          id: "22222222-2222-4222-8222-222222222222",
          issue_key: "CORE-1",
          kind: "comment",
          project: "CORE",
          ref: "dispatch://CORE-1/comment/22222222-2222-4222-8222-222222222222",
        }),
        source_seq: null,
      },
    ],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: "dispatch://CORE-1" }),
  });
  const view = renderIssuePage();

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const control = await screen.findByRole("button", { name: "Referenced by (2)" });
    expect(getReferences).not.toHaveBeenCalled();
    await user.click(control);
    const references = await screen.findByRole("region", { name: "Referenced by" });
    // The list holds both, the issue's own comment among them, which the new page's outline holds
    // instead and its list leaves out. Its control names the count, so the list draws no heading.
    await waitFor(() =>
      expect(
        references.querySelector('a[href*="22222222-2222-4222-8222-222222222222"]')
      ).not.toBeNull()
    );
    expect(references.querySelector('a[href*="/issues/OPS-2"]')).not.toBeNull();
  } finally {
    view.unmount();
    getReferences.mockRestore();
    restore();
  }
});
