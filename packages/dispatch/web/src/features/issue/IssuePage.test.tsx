import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type {
  Agent,
  ApprovalGateLine,
  Artifact,
  ArtifactReview,
  ArtifactText,
  Ask,
  AskRead,
  CommentRead,
  IssueAskRow,
  IssueCheckResults,
  IssueCoverage,
  IssueDetails,
  RequirementCoverage,
  Subscriber,
  UserIssueState,
  Version,
} from "@legion/contracts";
import {
  ID_AMBIGUOUS,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
} from "@legion/contracts/dispatch-api-constants";
import type { ConnectionCallbacks } from "@legion/proof-editor/transport";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useLayoutEffect, useRef } from "react";
import { Link, MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom";
import { commentDeliveryFields, commentThreadPage } from "../../__tests__/comment-fixture";
import { correction } from "../../__tests__/correction-feed";
import {
  type FakeDocumentRuntime,
  type FakeEditor,
  fakeDocumentRuntime,
  markedText,
} from "../../__tests__/document-runtime";
import { onFakeClock, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import {
  expectWords,
  focusedName,
  heldNotDisabled,
  pressHeld,
  tabComesBackTo,
} from "../../__tests__/held-press";
import { expectSaidUnderClosedDetails } from "../../__tests__/in-details";
import { ALICE_DETAILS_KEY, openIssueDetails } from "../../__tests__/issue-details";
import { answerIssuePageReads } from "../../__tests__/issue-page-reads";
import { pickIn, pickRepo } from "../../__tests__/issue-picks";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { listOf, panelOf, pickNamed, rows, textBoxes } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { createQueryClient } from "../../__tests__/proof-document";
import { statesOf } from "../../__tests__/registry-states";
import { coverageRow, drawRequirement } from "../../__tests__/requirement-blocks";
import { savePriority } from "../../__tests__/save-priority";
import { watchScrolls } from "../../__tests__/scroll-box";
import {
  answerArtifactReviews,
  answerIssuePatches,
  answerVersionReviews,
} from "../../__tests__/send-answers";
import { stopTheLateWrite, untilAttempted } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import {
  AGENT_LIST_REFILLING,
  AnswerNotKeptError,
  ApiError,
  api,
  NetworkError,
} from "../../api/client";
import { markCorrectedPost } from "../../api/corrected-post";
import { legionIssueQuery } from "../../api/legion-issue";
import { issueCoverageQuery, issueQuery, standingResultsQuery } from "../../api/queries";
import { APP_QUERY_DEFAULTS, DispatchQueryClient, readOut } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useFocusAfterPress } from "../../components/press-focus";
import { RETRYING } from "../../components/QueryError";
import { appKeymap } from "../../hooks/keymap";
import { LAYER_INSET } from "../../hooks/useFootInset";
import { thePageLeftItThere } from "../../lib/readers-place";
import * as conversationCards from "../conversation/ConversationCards";
import * as conversationTurns from "../conversation/ConversationTurns";
import { conversationTreeKey } from "../conversation-tree/conversation-wire";
import { answered, conversationPage, IDS, treeNode } from "../conversation-tree/tree-fixtures";
import asksOpenBody from "../dashboard/fixtures/asks-open.json";
import configuredFalse from "../dashboard/fixtures/legion-issue/configured-false.json";
import { DocumentRuntime } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import {
  artifact,
  entryOf,
  personDecision,
} from "../issue-page/decisions-filter/decisions-fixtures";
import {
  COMMIT,
  check,
  result,
  VERIFICATION_SLUG,
} from "../issue-page/verification-filter/verification-fixtures";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PAGE_FOOT_ATTRIBUTE } from "../refs/page-foot";
import { treeRowPath } from "../refs/page-routes";
import { FootNotice } from "../shell/FootNotice";
import { stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { IssuePage } from "./IssuePage";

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
  referenced_by_count: null,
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
} satisfies IssueDetails;

const itemComment = {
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

function focusedWords(): string | null | undefined {
  const { activeElement } = document;
  if (activeElement?.matches("body, main") === true) return activeElement.tagName;
  return activeElement?.getAttribute("aria-label") ?? activeElement?.textContent;
}

function layPageFootBelowWindow(): () => void {
  const measured = Element.prototype.getBoundingClientRect;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.closest(`[${PAGE_FOOT_ATTRIBUTE}]`) === null
      ? measured.call(this)
      : new DOMRect(0, window.innerHeight + 100, 100, 44);
  });
  return () => boxes.mockRestore();
}

let stubbedIssue: IssueDetails = issue;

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
  api.listIssueAsks = async () => asks;
  api.listIssueAskThreads = async () => [];
  api.listComments = async () => [];
  api.listCommentThreads = async () => commentThreadPage([]);
  api.listHandoffs = async () => [];
  api.listAgents = async () => agents;
  api.listAgentStates = statesOf(agents);
  api.getIssueSubscribers = async () => ({ rows: subscribers });
  api.listProjects = async () => [];
  return () => {
    api.getIssue = originalGetIssue;
    api.getMyState = originalGetMyState;
    api.getIssueEvents = originalGetIssueEvents;
    api.listIssueAsks = originalListIssueAsks;
    api.listIssueAskThreads = originalListIssueAskThreads;
    api.listComments = originalListComments;
    api.listCommentThreads = originalListCommentThreads;
    api.listHandoffs = originalListHandoffs;
    api.listAgents = originalListAgents;
    api.listAgentStates = originalListAgentStates;
    api.getIssueSubscribers = originalGetIssueSubscribers;
    api.listProjects = originalListProjects;
    stubbedIssue = issue;
  };
}

beforeEach(() =>
  answerIssuePageReads((id) => (stubbedIssue.artifacts ?? []).find((each) => each.id === id))
);

function CurrentRoute() {
  const location = useLocation();
  return <output data-testid="current-route">{`${location.pathname}${location.search}`}</output>;
}

function BackButton() {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      Back
    </button>
  );
}

function renderIssuePage(
  path = "/issues/CORE-1",
  navigateTo?: string,
  seedText?: string,
  queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  }),
  back = false
) {
  const runtime = fakeDocumentRuntime({ text: seedText });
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
              {back ? <BackButton /> : null}
              {navigateTo === undefined ? null : (
                <Link to={navigateTo}>Navigate to test route</Link>
              )}
              <main>
                <Routes>
                  <Route path="/issues/:key/*" element={<IssuePage />} />
                </Routes>
              </main>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  window.setTimeout(syncOpenedDocuments);
  return { ...view, queryClient, runtime, syncOpenedDocuments };
}

type ViewName = "Conversation" | "Spec" | "Verification" | "Decisions" | "Plan";

function viewTab(name: ViewName): HTMLElement {
  return within(screen.getByRole("tablist", { name: "Issue detail" })).getByRole("tab", { name });
}

function viewPanel(name: ViewName): HTMLElement {
  const panel = document.getElementById(`issue-${name.toLowerCase()}-panel`);
  if (panel === null) throw new Error(`the page draws no ${name} panel`);
  return panel;
}

function expectView(name: ViewName): void {
  expect(viewTab(name)).toHaveAttribute("aria-selected", "true");
  expect(viewPanel(name).hidden, `the ${name} panel is hidden`).toBe(false);
}

async function findView(name: ViewName): Promise<void> {
  await waitFor(() => expectView(name));
}

async function openView(user: UserEvent, name: ViewName): Promise<void> {
  const tab = viewTab(name);
  if (tab.getAttribute("aria-selected") !== "true") await user.click(tab);
}

afterEach(() => window.localStorage.removeItem(ALICE_DETAILS_KEY));

async function openSubscribedAgents(count: number) {
  const user = userEvent.setup();
  await openIssueDetails(user);
  const toggle = await screen.findByRole("button", { name: `Subscribers: ${count}` });
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  return screen.findByRole("region", { name: "Subscribed agents" });
}

async function expectCreator(label: string): Promise<HTMLElement> {
  const details = await openIssueDetails(userEvent.setup());
  const creator = await within(details).findByTitle(label);
  expect(creator.textContent).toBe(label);
  expect(within(details).getByTestId("issue-details-opened-by").textContent).toBe(
    `Opened by${label}`
  );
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
    expect(within(details).queryByTestId("issue-details-opened-by")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage's header warns when nobody holds the route, and adds nothing when it is live", async () => {
  const stateRow = async () => screen.findByTestId("issue-state-actions");

  const unheld = stubIssuePage({ ...issue, route: "role:sre", route_status: "no_holder" });
  const unheldView = renderIssuePage();
  try {
    const marker = within(await stateRow()).getByTestId("issue-route-unreachable");
    expect(marker).toHaveTextContent("role:sre:");
    expect(marker).toHaveTextContent("Nobody holds it right now");
    expect(marker.querySelector('svg[data-icon="warning"]')).not.toBeNull();
    expect(marker.textContent).not.toContain("⚠");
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
    expect(within(row).queryByTestId("issue-route-unknown")).not.toBeInTheDocument();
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
    const row = await stateRow();
    expect(within(row).getByTestId("issue-route-unknown").textContent).toBe("Route reach unknown");
    expect(within(row).queryByTestId("issue-route-refilling")).not.toBeInTheDocument();
    expect(within(row).queryByTestId("issue-route-unreachable")).not.toBeInTheDocument();
  } finally {
    unjudgedView.unmount();
    unjudged();
  }

  const refilling = stubIssuePage({
    ...issue,
    route: "role:sre",
    route_status: "unknown",
    route_status_reason: "refilling",
  });
  const refillingView = renderIssuePage();
  try {
    const row = await stateRow();
    expect(within(row).getByTestId("issue-route-refilling").textContent).toBe(
      `Route reach unknown: ${AGENT_LIST_REFILLING}`
    );
    expect(within(row).queryByTestId("issue-route-unknown")).not.toBeInTheDocument();
    expect(within(row).queryByTestId("issue-route-unreachable")).not.toBeInTheDocument();
  } finally {
    refillingView.unmount();
    refilling();
  }
});

const repositoryTrigger = (details: HTMLElement) => () =>
  within(details).getByRole("button", { name: pickNamed(`Repository of ${issue.key}`) });

test("IssuePage says a refused Details write under the header while Details is closed, and keeps it in its row", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, { code: "INVALID_ISSUE", error: "repo zed/elsewhere is not allowed" })
  );
  const view = renderIssuePage();
  try {
    const details = await openIssueDetails(user);
    await pickRepo(user, repositoryTrigger(details), "zed/elsewhere");
    const row = within(details).getByTestId("issue-details-repository");
    expect(await within(row).findByRole("alert")).toHaveTextContent(
      "repo zed/elsewhere is not allowed"
    );
    expect(screen.queryByTestId("issue-details-refusals")).not.toBeInTheDocument();

    const toggle = within(screen.getByTestId("issue-header")).getByRole("button", {
      name: "Details",
    });
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(details).not.toBeVisible();
    expect(await screen.findByTestId("issue-details-refusals")).toHaveTextContent(
      "Repository: repo zed/elsewhere is not allowed"
    );

    await user.click(toggle);
    expect(within(row).getByRole("alert")).toHaveTextContent("repo zed/elsewhere is not allowed");
    expect(screen.queryByTestId("issue-details-refusals")).not.toBeInTheDocument();
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test.each(lateEndings)(
  "IssuePage's closed Details says what a repository write %s may have done, unless the reader stopped it",
  async (_ending, { end, stopped }) => {
    const restore = stubIssuePage(issue);
    const patchIssue = answerIssuePatches().mockRejectedValue(
      new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
    );
    const view = renderIssuePage();
    try {
      const details = await openIssueDetails(userEvent.setup());
      jest.useFakeTimers();
      await pickRepo(userOnFakeClock(), repositoryTrigger(details), "zed/elsewhere");
      await end(view.queryClient, patchIssue);
      const said = within(within(details).getByTestId("issue-details-repository"));
      const words = stoppedWriteNote("the repository of CORE-1", "saved", {
        method: "PATCH",
        stopped,
      });
      expect(said.getByRole("alert")).toHaveTextContent(words);
      expectSaidUnderClosedDetails("Repository", words, stopped);
    } finally {
      realClock();
      view.unmount();
      patchIssue.mockRestore();
      restore();
    }
  }
);

test("IssuePage's closed Details says nothing of a name the open Repository list refused, which wrote nothing", async () => {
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
    expect(screen.queryByTestId("issue-details-refusals")).not.toBeInTheDocument();

    const toggle = within(screen.getByTestId("issue-header")).getByRole("button", {
      name: "Details",
    });
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(details).not.toBeVisible();
    expect(
      screen.queryByRole("listbox", { name: `Repository of ${issue.key} options` })
    ).toBeNull();
    expect(screen.queryByTestId("issue-details-refusals")).not.toBeInTheDocument();
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("IssuePage says a repository write Dispatch refused under the closed Details by its words alone, with no Retry", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, { code: "INVALID_ISSUE", error: "repo zed/elsewhere is not allowed" })
  );
  const view = renderIssuePage();
  try {
    const details = await openIssueDetails(user);
    await pickRepo(user, repositoryTrigger(details), "zed/elsewhere");
    const row = within(details).getByTestId("issue-details-repository");
    expect(await within(row).findByRole("alert")).toHaveTextContent(
      "repo zed/elsewhere is not allowed"
    );
    expect(within(row).getByRole("button", { name: "Retry" })).toBeDefined();

    await user.click(
      within(screen.getByTestId("issue-header")).getByRole("button", { name: "Details" })
    );
    const refusals = await screen.findByTestId("issue-details-refusals");
    expect(refusals.textContent).toBe("Repository: repo zed/elsewhere is not allowed");
    expect(within(refusals).queryByRole("button")).toBeNull();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("IssuePage keeps a failed read of the priorities in its Details row, not under the closed header", async () => {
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
    const row = within(details).getByTestId("issue-details-advances");
    expect(await within(row).findByText("Could not load the priorities.")).toBeDefined();
    await user.click(
      within(screen.getByTestId("issue-header")).getByRole("button", { name: "Details" })
    );
    expect(details).not.toBeVisible();
    expect(screen.queryByTestId("issue-details-refusals")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

test("IssuePage's Details, closed over an open priorities picker, closes the picker and saves its pick", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const priorities = spyOn(api, "listPriorities").mockResolvedValue({
    items: [{ id: "priority-1", order: 1, project: "CORE", title: "Ship the layout rule" }],
    limit: 200,
    offset: 0,
    total: 1,
  } as never);
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    advances: [{ id: "priority-1", inherited: false }],
  });
  const view = renderIssuePage();
  try {
    const details = await openIssueDetails(user);
    const row = within(details).getByTestId("issue-details-advances");
    await user.click(within(row).getByRole("button", { name: "Edit priorities" }));
    await user.click(await screen.findByRole("option", { name: /Ship the layout rule/ }));

    await user.click(
      within(screen.getByTestId("issue-header")).getByRole("button", { name: "Details" })
    );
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

test("IssuePage hides the route's warning only while a route save is in flight, and shows it again when the save is refused", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({ ...issue, route: "role:sre", route_status: "no_holder" });
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const view = renderIssuePage();
  try {
    const stateRow = await screen.findByTestId("issue-state-actions");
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
    await user.click(
      within(screen.getByTestId("issue-header")).getByRole("button", { name: "Details" })
    );
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toHaveTextContent(
      "Nobody holds it right now"
    );
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});
test("IssuePage hides the route's warnings after a save with no answer until the issue is read again", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({ ...issue, route: "role:sre", route_status: "no_holder" });
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new AnswerNotKeptError(IDEMPOTENCY_ANSWER_NOT_KEPT, 200, "Dispatch did not keep the answer")
  );
  const view = renderIssuePage();
  try {
    const stateRow = await screen.findByTestId("issue-state-actions");
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toBeDefined();
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Messages default to role:sre" }));
    const routeInput = await screen.findByLabelText("Message route");
    await user.clear(routeInput);
    await user.type(routeInput, "role:other");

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

test("IssuePage's Details, closed over a route edit not saved, gives the edit up and shows the route's warning again", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage({ ...issue, route: "role:sre", route_status: "no_holder" });
  const patchIssue = answerIssuePatches().mockResolvedValue(issue);
  const view = renderIssuePage();
  try {
    const stateRow = await screen.findByTestId("issue-state-actions");
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toBeDefined();

    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Messages default to role:sre" }));
    const routeInput = await screen.findByLabelText("Message route");
    await user.clear(routeInput);
    await user.type(routeInput, "role:draft");
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toBeDefined();

    const details = within(screen.getByTestId("issue-header")).getByRole("button", {
      name: "Details",
    });
    await user.click(details);
    expect(details).toHaveAttribute("aria-expanded", "false");
    expect(within(stateRow).getByTestId("issue-route-unreachable")).toHaveTextContent(
      "Nobody holds it right now"
    );

    await user.click(details);
    expect(
      await screen.findByRole("button", { name: "Messages default to role:sre" })
    ).toBeDefined();
    expect(screen.queryByDisplayValue("role:draft")).not.toBeInTheDocument();
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("IssuePage's header marks an unresponsive route holder apart from an unheld and a refilling route", async () => {
  const stateRow = async () => screen.findByTestId("issue-state-actions");

  const stalled = stubIssuePage({
    ...issue,
    route: "role:sre",
    route_status: "holder_unresponsive",
    route_holder: "ses-sre",
  });
  const stalledView = renderIssuePage();
  try {
    const row = await stateRow();
    const marker = within(row).getByTestId("issue-route-unresponsive");
    expect(marker).toHaveTextContent("role:sre:");
    expect(marker).toHaveTextContent("Unresponsive, still reached");
    expect(marker.getAttribute("title")).toContain("waits until it answers");
    expect(within(row).queryByTestId("issue-route-unreachable")).not.toBeInTheDocument();
    expect(within(row).queryByTestId("issue-route-unknown")).not.toBeInTheDocument();
    expect(within(row).queryByTestId("issue-route-refilling")).not.toBeInTheDocument();
  } finally {
    stalledView.unmount();
    stalled();
  }

  for (const reach of [
    { route_status: "no_holder" } as const,
    { route_status: "unknown", route_status_reason: "refilling" } as const,
  ]) {
    const other = stubIssuePage({ ...issue, route: "role:sre", ...reach });
    const otherView = renderIssuePage();
    try {
      expect(
        within(await stateRow()).queryByTestId("issue-route-unresponsive")
      ).not.toBeInTheDocument();
    } finally {
      otherView.unmount();
      other();
    }
  }
});

test("IssuePage omits creator metadata when an issue response omits it", async () => {
  const issueWithoutCreator = { ...issue, created_by: undefined } as unknown as IssueDetails;
  const restore = stubIssuePage(issueWithoutCreator);
  const view = renderIssuePage();

  try {
    await screen.findByText(issue.title);
    const details = await openIssueDetails(userEvent.setup());
    expect(within(details).queryByTestId("issue-details-opened-by")).not.toBeInTheDocument();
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
    expect(unsubscribeButton).toHaveAttribute("aria-disabled", "true");
    expect(unsubscribeButton).toHaveAccessibleDescription(
      "Subscribed only via notifications.dispatch.>, which also covers other issues and documents — cannot unsubscribe just this one"
    );
    await userEvent.click(unsubscribeButton);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(await tabComesBackTo(userEvent.setup(), unsubscribeButton)).toBe(false);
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
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({
    labels: ["BUG", " frontend ", "backend", "docs"],
  });
  const view = renderIssuePage();

  try {
    await user.click(await screen.findByRole("button", { name: "Edit labels" }));
    const input = await screen.findByRole("combobox", { name: "Search or create label" });
    await waitFor(() => expect(getProjectLabels).toHaveBeenCalledWith("CORE"));
    expect(screen.getByRole("option", { name: "bug" })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByRole("option", { name: /^BUG$/ })).not.toBeInTheDocument();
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
    getProjectLabels.mockRestore();
    restore();
  }
});

test("IssuePage creates a label from the multi-select and saves the final draft once on close", async () => {
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["bug"] };
  const restore = stubIssuePage(labeledIssue);
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({
    labels: ["bug", "frontend"],
  });
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...labeledIssue,
    labels: ["bug", "urgent"],
  });
  const view = renderIssuePage();

  try {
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
    getProjectLabels.mockRestore();
    restore();
  }
});

test("IssuePage shows the labels the server stored after a save, so s and ſ show as one", async () => {
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["s"] };
  const restore = stubIssuePage(labeledIssue);
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: ["s"] });
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const view = renderIssuePage();

  try {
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
    await waitFor(() => expectWords(trigger, { words: "Saving labels…" }));
    await act(async () => {
      save.resolve({ ...labeledIssue, labels: ["s"] });
      await save.promise;
    });
    await waitFor(() => expectWords(trigger, { name: "Edit labels", words: "+" }));

    const row = screen.getByTestId("issue-labels");
    expect(within(row).getByText("s")).toBeDefined();
    expect(within(row).queryByText("\u017f")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getProjectLabels.mockRestore();
    patchIssue.mockRestore();
    restore();
  }
});

test("IssuePage does not save after a label is toggled off and back on", async () => {
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["bug", "api"] };
  const restore = stubIssuePage(labeledIssue);
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({
    labels: ["bug", "api"],
  });
  const patchIssue = answerIssuePatches().mockResolvedValue(labeledIssue);
  const view = renderIssuePage();

  try {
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
    getProjectLabels.mockRestore();
    patchIssue.mockRestore();
    restore();
  }
});

test("IssuePage returns focus to the label trigger when Escape closes an unchanged draft", async () => {
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["bug"] };
  const restore = stubIssuePage(labeledIssue);
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: ["bug"] });
  const patchIssue = answerIssuePatches().mockResolvedValue(labeledIssue);
  const view = renderIssuePage();

  try {
    const trigger = await screen.findByRole("button", { name: "Edit labels" });
    await user.click(trigger);
    await screen.findByRole("combobox", { name: "Search or create label" });
    await user.keyboard("{Escape}");

    expect(screen.queryByRole("listbox", { name: "Label options" })).not.toBeInTheDocument();
    expect(document.activeElement === trigger).toBe(true);
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getProjectLabels.mockRestore();
    patchIssue.mockRestore();
    restore();
  }
});

test("IssuePage offers no `l` while the labels trigger is held by its save, and `l` opens nothing", async () => {
  const user = userEvent.setup();
  const labeledIssue = { ...issue, labels: ["bug"] };
  const restore = stubIssuePage(labeledIssue);
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: ["bug"] });
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
  const view = renderIssuePage();
  const labelsKey = () =>
    appKeymap.describe().find((entry) => entry.scope === "issue" && entry.id === "labels");

  try {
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
    getProjectLabels.mockRestore();
    restore();
  }
});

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

test("IssuePage takes a digit or a binding's letter typed on the closed Assignee trigger as the list's search, and the digit writes the priority from the page", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, priority: 3 });
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([]);
  const view = renderIssuePage();

  try {
    const assignee = await screen.findByRole("button", { name: /^Assignee of CORE-1\b/ });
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
    expectView("Spec");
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

test("the old issue page keeps its subscribers when a later read of them gets no answer, and gives them up when Dispatch refuses it", async () => {
  const restore = stubIssuePage(issue, [], [subscriber("0123456789abcdef", "Planner (live)")]);
  const queryClient = createQueryClient();
  const view = renderIssuePage("/issues/CORE-1", undefined, undefined, queryClient);
  const unavailable = "Subscribed agents unavailable — Envoy listener unreachable.";
  const readAgain = (error: Error) => {
    api.getIssueSubscribers = () => Promise.reject(error);
    return act(() => queryClient.invalidateQueries({ queryKey: ["subscribers"] }));
  };
  try {
    const subscribed = await openSubscribedAgents(1);
    const unsubscribe = within(subscribed).getByRole("button", { name: "Unsubscribe" });
    await readAgain(noAnswer());
    expect(screen.getByRole("button", { name: "Unsubscribe" })).toBe(unsubscribe);
    expect(screen.getByRole("button", { name: "Subscribers: 1" })).toBeVisible();
    expect(screen.queryByText(unavailable)).toBeNull();

    await readAgain(refusal());
    expect(screen.queryByRole("button", { name: "Unsubscribe" })).toBeNull();
    expect(screen.getByRole("button", { name: "Subscribers" })).toBeVisible();
    expect(screen.getByText(unavailable)).toBeVisible();
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage says the agent list is refilling and counts no subscribers from a failed read", async () => {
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
    await openIssueDetails(userEvent.setup());
    expect(screen.getByRole("button", { name: "Subscribers" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Subscribers: / })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage requests an agent's unsubscribe after confirming the dialog, and keeps the agent, marked", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  let currentSubscribers: Subscriber[] = [subscriber("0123456789abcdef", "Planner (live)")];
  api.getIssueSubscribers = async () => ({ rows: currentSubscribers });
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockImplementation(async () => {
    currentSubscribers = currentSubscribers.map((row) => ({ ...row, unsubscribe_requested: true }));
  });
  const view = renderIssuePage();

  try {
    const subscribed = await openSubscribedAgents(1);
    await within(subscribed).findByText("Planner (live)");
    const button = within(subscribed).getByRole("button", { name: "Unsubscribe" });
    expect(await tabComesBackTo(user, button)).toBe(true);
    await user.click(button);

    const dialog = await screen.findByRole("dialog", { name: "Unsubscribe" });
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));

    await waitFor(() =>
      expect(unsubscribe.mock.calls.map(([key, session]) => [key, session])).toEqual([
        ["CORE-1", "0123456789abcdef"],
      ])
    );
    expect(await within(subscribed).findByText("Unsubscribe requested")).toBeVisible();
    expect(within(subscribed).getByText("Planner (live)")).toBeVisible();
    expect(within(subscribed).queryByRole("button", { name: "Unsubscribe" })).toBeNull();
  } finally {
    view.unmount();
    unsubscribe.mockRestore();
    restore();
  }
});

test("an unsubscribe on the old issue page whose list Dispatch refuses after it hands the focus to that error's place", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const restore = stubIssuePage(issue, [], [subscriber("0123456789abcdef", "Planner (live)")]);
  api.unsubscribeIssueSession = async () => {
    api.getIssueSubscribers = () => Promise.reject(new ApiError(403, { error: "not yours" }));
  };
  const view = renderIssuePage();
  try {
    const subscribed = await openSubscribedAgents(1);
    const opener = within(subscribed).getByRole("button", { name: "Unsubscribe" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = await screen.findByRole("dialog", { name: "Unsubscribe" });
    act(() => within(dialog).getByRole("button", { name: "Confirm" }).focus());
    await user.keyboard("{Enter}");
    const words = "Subscribed agents unavailable — Envoy listener unreachable.";
    await screen.findByText(words);
    await afterFrameAndTasks();
    expectReplaced(words);
  } finally {
    view.unmount();
    restore();
    stopFocusFixup();
  }
});

test("IssuePage cancels an unsubscribe confirmation without calling the mutation", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue, [], [subscriber("0123456789abcdef", "Planner (live)")]);
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockResolvedValue(undefined);
  const view = renderIssuePage();

  try {
    const subscribed = await openSubscribedAgents(1);
    await user.click(within(subscribed).getByRole("button", { name: "Unsubscribe" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(unsubscribe).not.toHaveBeenCalled();
    expect(within(subscribed).getByText("Planner (live)")).toBeDefined();
  } finally {
    view.unmount();
    unsubscribe.mockRestore();
    restore();
  }
});

const prTitleOnPullRequest = {
  check_suite_id: 10,
  event: "pull_request",
  path: ".github/workflows/pr-title.yml",
};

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
      { check_suite_id: 12, event: "pull_request", path: ".github/workflows/ci.yml" },
    ],
  },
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
  {
    checkRuns: [
      { app: null, check_suite: { id: 20 }, conclusion: "failure", id: 1, status: "completed" },
      { app: null, check_suite: { id: 21 }, conclusion: "success", id: 2, status: "completed" },
    ],
    checks: "failure",
    name: "one check name failed in an older suite of no App and passed in a newer one, both unlisted",
    workflowRuns: [prTitleOnPullRequest],
  },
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
      await openIssueDetails(userEvent.setup());
      const pullRequests = await screen.findByTestId("issue-details-pull-requests");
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
    await openIssueDetails(userEvent.setup());
    await waitFor(() =>
      expect(
        queryClient.getQueryState([
          "github-link-checks",
          "https://github.com/owner/repository/pull/7",
          "abcdef",
        ])?.status
      ).toBe("error")
    );
    const link = screen.getByRole("link", { name: /#7 Keep the title when checks vanish/ });
    expect(within(link).getByText("Keep the title when checks vanish")).toBeDefined();
    expect(within(link).getByText("open")).toBeDefined();
    expect(within(link).getByText("checks: unavailable")).toBeDefined();
    expect(link).toHaveAttribute("title", "owner/repository#7: Keep the title when checks vanish");
  } finally {
    view.unmount();
    githubRest.mockRestore();
    restore();
  }
});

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
          workflow_runs: [
            { check_suite_id: 11, event: "pull_request", id: 31, path: ".github/workflows/ci.yml" },
          ],
        }),
        { headers: { "Content-Type": "application/json" } }
      );
    }
    throw new Error(`unexpected GitHub read ${path}`);
  });
  const view = renderIssuePage();

  try {
    const details = await openIssueDetails(userEvent.setup());
    const pullRequests = within(details).getByTestId("issue-details-pull-requests");
    const link = await within(pullRequests).findByRole("link", {
      name: /#7 Link sent with no kind/,
    });
    expect(within(link).getByText("open")).toBeDefined();
    expect(await within(link).findByText("checks: success")).toBeDefined();
    const links = within(details).getByTestId("issue-details-links");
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
    await openIssueDetails(userEvent.setup());
    const links = await screen.findByTestId("issue-details-links");
    await within(links).findByText("Issue remains an issue");
    expect(within(links).getByText("open")).toBeDefined();
    expect(githubRest).toHaveBeenCalledWith("repos/owner/repository/issues/9");
  } finally {
    view.unmount();
    githubRest.mockRestore();
    restore();
  }
});

test("IssuePage opens the Spec tab at the bare address and leaves open asks out of the main column", async () => {
  const restore = stubIssuePage(issue, [{ ...openIssueAsk, last_reply: null }]);
  const view = renderIssuePage("/issues/CORE-1");

  try {
    await findView("Spec");
    expect(screen.getByRole("tab", { name: "Conversation", selected: false })).toBeDefined();
    expect(screen.getByRole("tab", { name: "Children", selected: false })).toBeDefined();
    expect(screen.getByRole("tab", { name: "Activity", selected: false })).toBeDefined();
    expect(screen.queryByLabelText("Issue board")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

test.each([
  { tab: "Dashboard", pass: "1/1", unread: "0/1" },
  { tab: "Verification", pass: "yes", unread: "unknown" },
] as const)(
  "legacy $tab rereads issue results when reopened without a check event",
  async ({ tab, pass, unread }) => {
    const verification = {
      ...artifact("artifact-verification", VERIFICATION_SLUG),
      role: "verification",
    } as const;
    const restore = stubIssuePage({
      ...issue,
      artifacts: [...issue.artifacts, verification],
      verification_artifact_id: verification.id,
    });
    const run = "browser-tests";
    const block = check({ block_id: "c-ci", ci_check: run, run: "" });
    const recorded = result({
      actor: { kind: "github_app", id: "github-actions" },
      check_block_id: block.block_id,
      id: "ci-run:9001",
      role: "ci",
      run,
      session: "",
    });
    const ci = { commit: COMMIT, repo: "acme/widgets", run };
    let available = true;
    let requests = 0;
    answerRequests(
      http.get(`/api/v1/issues/${issue.key}/results`, () => {
        requests++;
        return Response.json({
          checks: [
            available
              ? {
                  ...block,
                  ci: {
                    ...ci,
                    case: "success",
                    detail: `CI run ${run} passed.`,
                    line: `- Check ${block.block_id} passed`,
                    result: recorded.id,
                    state: "pass",
                  },
                  pass_stands: { answer: "yes", roles: ["ci"] },
                  results: [recorded],
                }
              : {
                  ...block,
                  ci: {
                    ...ci,
                    case: "read_failed",
                    detail: `Dispatch could not read CI run ${run}.`,
                    line: `- Check ${block.block_id} has no result (read_failed)`,
                    state: "unread",
                  },
                  pass_stands: { answer: "unknown", reason: "read_failed" },
                },
          ],
          issue: issue.key,
          verification_artifact_id: verification.id,
        } satisfies IssueCheckResults);
      }),
      http.get("/api/v1/reference-targets", () => Response.json({ targets: [] }))
    );
    const client = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
    client.setQueryData(legionIssueQuery(issue.key).queryKey, {
      ...configuredFalse,
      issue: issue.key,
      project: issue.project,
    });
    const key = standingResultsQuery(issue.key, tab === "Verification").queryKey;
    const user = userEvent.setup();
    const view = renderIssuePage(`/issues/${issue.key}/spec`, undefined, undefined, client);

    function statusElement(panel: HTMLElement): HTMLElement {
      const contents = within(panel);
      return tab === "Dashboard"
        ? contents.getByRole("meter", { name: "Checks passed" })
        : contents.getByTestId("verification-check");
    }

    function statusOf(panel: HTMLElement) {
      const status = statusElement(panel);
      return tab === "Dashboard"
        ? `${status.getAttribute("aria-valuenow")}/${status.getAttribute("aria-valuemax")}`
        : status.getAttribute("data-pass-stands");
    }

    async function open(): Promise<HTMLElement> {
      if (tab === "Dashboard") {
        await user.click(screen.getByRole("tab", { name: tab }));
        await screen.findByRole("tab", { name: tab, selected: true });
        return screen.getByRole("tabpanel", { name: tab });
      }
      await openView(user, tab);
      await findView(tab);
      const panel = view.container.querySelector<HTMLElement>("#issue-verification-panel");
      if (panel === null) throw new Error("the page draws no Verification panel");
      return panel;
    }

    async function reopen(panel: HTMLElement, canRead: boolean) {
      const before = requests;
      const drawn = statusElement(panel);
      await openView(user, "Spec");
      await findView("Spec");
      expect(panel).not.toBeVisible();
      expect(drawn).toBeInTheDocument();
      available = canRead;
      await open();
      await act(async () => {
        await readOut(client, key);
      });
      return { requests: requests - before, status: statusOf(panel) };
    }

    try {
      await findView("Spec");
      const panel = await open();
      await waitFor(() => {
        expect(statusOf(panel)).toBe(pass);
        expect(requests).toBe(1);
      });

      const duringOutage = await reopen(panel, false);
      const afterRecovery = await reopen(panel, true);
      expect({ duringOutage, afterRecovery }).toEqual({
        duringOutage: { requests: 1, status: unread },
        afterRecovery: { requests: 1, status: pass },
      });
    } finally {
      view.unmount();
      client.clear();
      restore();
    }
  }
);

test("IssuePage opens the Activity tab with the t v chord", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const view = renderIssuePage("/issues/CORE-1/spec");

  try {
    await findView("Spec");
    await user.keyboard("t");
    await user.keyboard("v");

    await screen.findByRole("tab", { name: "Activity", selected: true });
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1/activity");
  } finally {
    view.unmount();
    restore();
  }
});

const NO_DECISIONS = { decisions: [], document: null, entries: [], open_questions: [] };

const writtenIssue = {
  ...issue,
  artifacts: issue.artifacts.map((spec) => ({ ...spec, versions: [documentVersion(1, null)] })),
} satisfies IssueDetails;

function answerTree(nodes: Parameters<typeof conversationPage>[0]): void {
  answerRequests(
    http.get("/api/v2/issues/:key/tree", () => Response.json(conversationPage(nodes)))
  );
}

const EVERY_TAB = [
  ["dashboard", "Dashboard"],
  ["conversation", "Conversation"],
  ["spec", "Spec"],
  ["verification", "Verification"],
  ["decisions", "Decisions"],
  ["plan", "Plan"],
  ["artifacts", "Artifacts 1"],
  ["children", "Children"],
  ["activity", "Activity"],
  ["collaborators", "Collaborators"],
] as const;

function stubEveryPanel(): () => void {
  answerRequests(
    http.get("/api/v1/issues/:key/results", () =>
      Response.json({
        checks: [],
        issue: "CORE-1",
        verification_artifact_id: "",
      } satisfies IssueCheckResults)
    )
  );
  const spies = [
    spyOn(api, "listSteps").mockResolvedValue({ issue: "CORE-1", tasks: [] }),
    spyOn(api, "getIssueDecisions").mockResolvedValue(NO_DECISIONS),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: "CORE-1",
      legion_registry: "ok",
      people: [],
    }),
  ];
  return () => {
    for (const spy of spies) spy.mockRestore();
  };
}

function expectOnePanel(place: string, name: string): void {
  const shown = screen.getAllByRole("tabpanel");
  expect(
    shown.map((panel) => panel.id),
    `the panels shown at /${place}`
  ).toEqual([`issue-${place}-panel`]);
  expect(shown[0]?.getAttribute("aria-labelledby")).toBe(`issue-${place}-tab`);
  expect(screen.getByRole("tabpanel", { name })).toBe(shown[0] as HTMLElement);
}

test("each address of an issue selects its own tab and shows its panel alone, named by that tab", async () => {
  const restore = stubIssuePage(issue);
  const restorePanels = stubEveryPanel();
  try {
    for (const [place, name] of EVERY_TAB) {
      const view = renderIssuePage(`/issues/CORE-1/${place}`);
      try {
        await screen.findByRole("tab", { name, selected: true });
        expect(screen.getByTestId("current-route").textContent).toBe(`/issues/CORE-1/${place}`);
        await waitFor(() => expectOnePanel(place, name));
      } finally {
        view.unmount();
      }
    }
  } finally {
    restorePanels();
    restore();
  }
});

test("a version of the spec at its document address selects the Spec tab and shows that version in the Spec panel", async () => {
  const [spec] = issue.artifacts;
  if (spec === undefined) throw new Error("IssuePage test fixture needs a primary document.");
  const restore = stubIssuePage({
    ...issue,
    artifacts: [{ ...spec, versions: [documentVersion(1, "First"), documentVersion(2, null)] }],
  });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
    ...documentVersion(1, "First"),
    markdown: "# The first draft",
  });
  const view = renderIssuePage("/issues/CORE-1/artifacts/spec?v=1");
  try {
    await findView("Spec");
    expectOnePanel("spec", "Spec");
    expect(
      await within(viewPanel("Spec")).findByRole("region", { name: "Document version 1" })
    ).toHaveTextContent("The first draft");
    expect(screen.getByTestId("current-route").textContent).toBe(
      "/issues/CORE-1/artifacts/spec?v=1"
    );
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
    restore();
  }
});

test("a press on each tab opens its address and keeps ?conversation=tree, and Back opens each tab before it again", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  answerTree([]);
  const restorePanels = stubEveryPanel();
  const view = renderIssuePage(
    "/issues/CORE-1/spec?conversation=tree",
    undefined,
    undefined,
    undefined,
    true
  );
  const walk = [
    ["verification", "Verification"],
    ["decisions", "Decisions"],
    ["plan", "Plan"],
    ["conversation", "Conversation"],
    ["activity", "Activity"],
    ["spec", "Spec"],
  ] as const;
  const at = (place: string) =>
    waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe(
        `/issues/CORE-1/${place}?conversation=tree`
      )
    );
  try {
    await findView("Spec");
    for (const [place, name] of walk) {
      await user.click(screen.getByRole("tab", { name }));
      await at(place);
      await waitFor(() => expectOnePanel(place, name));
    }
    const before = [["spec", "Spec"], ...walk.slice(0, -1)].reverse();
    for (const [place, name] of before) {
      await user.click(screen.getByRole("button", { name: "Back" }));
      await at(place);
      await screen.findByRole("tab", { name, selected: true });
      expectOnePanel(place, name);
    }
  } finally {
    view.unmount();
    restorePanels();
    restore();
  }
});

test("t c, t s, t k, t d, t p and t e open their tabs from another tab, each with the Tab stop on it", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const restorePanels = stubEveryPanel();
  const view = renderIssuePage("/issues/CORE-1/activity");
  try {
    await screen.findByRole("tab", { name: "Activity", selected: true });
    for (const [keys, place, name] of [
      ["ts", "spec", "Spec"],
      ["tk", "verification", "Verification"],
      ["td", "decisions", "Decisions"],
      ["tp", "plan", "Plan"],
      ["tc", "conversation", "Conversation"],
      ["te", "plan", "Plan"],
    ] as const) {
      await user.click(screen.getByRole("tab", { name: "Children" }));
      await screen.findByRole("tab", { name: "Children", selected: true });
      act(() => (document.activeElement as HTMLElement | null)?.blur());
      await user.keyboard(keys);
      await findView(name);
      expect(screen.getByTestId("current-route").textContent, keys).toBe(`/issues/CORE-1/${place}`);
      expect(
        screen
          .getAllByRole("tab")
          .filter((tab) => tab.tabIndex === 0)
          .map((tab) => tab.textContent),
        `the Tab stop after ${keys}`
      ).toEqual([name]);
    }
    await waitFor(() => expect(api.getIssueDecisions).toHaveBeenCalledWith("CORE-1"));
  } finally {
    view.unmount();
    restorePanels();
    restore();
  }
});

test("each tab keeps its own place on the page, and the focus stays on the tab that was pressed", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const restorePanels = stubEveryPanel();
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const scrollTo = window.scrollTo;
  let scrolled = 0;
  Object.defineProperty(window, "scrollY", { configurable: true, get: () => scrolled });
  window.scrollTo = ((options?: ScrollToOptions | number, y?: number) => {
    const top = typeof options === "number" ? y : options?.top;
    if (top !== undefined) scrolled = top;
  }) as typeof window.scrollTo;
  const view = renderIssuePage("/issues/CORE-1/activity");
  const press = async (name: ViewName | "Activity") => {
    await user.click(screen.getByRole("tab", { name }));
    await screen.findByRole("tab", { name, selected: true });
    expect(screen.getByRole("tab", { name }), `the focus after a press on ${name}`).toHaveFocus();
  };
  try {
    await screen.findByRole("tab", { name: "Activity", selected: true });
    scrolled = 700;
    await press("Spec");
    scrolled = 300;
    await press("Decisions");
    scrolled = 120;
    await press("Plan");
    scrolled = 0;
    await press("Activity");
    await waitFor(() => expect(window.scrollY, "Activity's place").toBe(700));
    await press("Spec");
    await waitFor(() => expect(window.scrollY, "Spec's place").toBe(300));
    await press("Decisions");
    await waitFor(() => expect(window.scrollY, "Decisions' place").toBe(120));
  } finally {
    view.unmount();
    restorePanels();
    restore();
    window.scrollTo = scrollTo;
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

const ASK_READ = {
  answers: [],
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

test("the bare address of an open issue with no parent and no written document goes to Conversation, and stays on Spec with a written spec, or a ?comment= or an ?ask= of the spec", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  answerTree([]);
  const unwritten = stubIssuePage(issue);
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: itemComment,
    replies: [],
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({
    ...ASK_READ,
    ask: { ...openIssueAsk, anchor: itemComment.anchor },
  });
  try {
    const opened = renderIssuePage("/issues/CORE-1");
    try {
      await waitFor(() =>
        expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1/conversation")
      );
      await findView("Conversation");
    } finally {
      opened.unmount();
    }
    for (const search of ["?comment=comment-1", `?ask=${openIssueAsk.id}`]) {
      const linked = renderIssuePage(`/issues/CORE-1${search}`);
      try {
        await findView("Spec");
        await afterFrameAndTasks();
        expect(screen.getByTestId("current-route").textContent).toBe(`/issues/CORE-1${search}`);
      } finally {
        linked.unmount();
      }
    }
  } finally {
    getAsk.mockRestore();
    getComment.mockRestore();
    unwritten();
  }
  const written = stubIssuePage(writtenIssue);
  const view = renderIssuePage("/issues/CORE-1");
  try {
    await findView("Spec");
    await afterFrameAndTasks();
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1");
  } finally {
    view.unmount();
    written();
  }
});

test("with a requirement in the tree and a written spec, the Spec view draws the tree's Spec view and then the document", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  const words = "Each requirement stands under the answer that caused it.";
  answerTree([treeNode({ id: IDS.r1, kind: "requirement", text: words })]);
  const restore = stubIssuePage({ ...writtenIssue, conversation_nodes: true });
  const view = renderIssuePage("/issues/CORE-1/spec", undefined, "The written specification");
  try {
    await findView("Spec");
    const panel = specPanel(view.container);
    const tree = await waitFor(() => {
      const drawn = panel.querySelector<HTMLElement>('[data-tree-view="spec"]');
      expect(drawn?.textContent).toContain(words);
      return drawn as HTMLElement;
    });
    const spec = await within(panel).findByRole("article", { name: "Document" });
    expect(
      tree.compareDocumentPosition(spec) & Node.DOCUMENT_POSITION_FOLLOWING,
      "the document stands below the tree's Spec view"
    ).not.toBe(0);
  } finally {
    view.unmount();
    restore();
  }
});

for (const [end, refuses] of [
  ["gets no answer, both stay under the issue's one line", false],
  ["is refused, the tree goes and the document stays", true],
] as const) {
  test(`with the tree's Spec view above the written spec, when the tree's later read ${end}`, async () => {
    window.localStorage.removeItem("dispatch.conversation.page:alice");
    const words = "Each requirement stands under the answer that caused it.";
    const line = "Could not refresh this issue. Showing what was last loaded.";
    let read = () =>
      Promise.resolve(
        conversationPage([treeNode({ id: IDS.r1, kind: "requirement", text: words })])
      );
    const getTree = answerTreeRead(() => read());
    const restore = stubIssuePage({ ...writtenIssue, conversation_nodes: true });
    const queryClient = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const view = renderIssuePage(
      "/issues/CORE-1/spec",
      undefined,
      "The written specification",
      queryClient
    );
    try {
      await findView("Spec");
      const panel = within(specPanel(view.container));
      const requirement = await panel.findByText(words);
      const written = await panel.findByRole("article", { name: "Document" });
      read = () =>
        Promise.reject(refuses ? new ApiError(404, { error: "Issue not found" }) : noAnswer());
      await act(() => queryClient.refetchQueries({ queryKey: conversationTreeKey("CORE-1") }));
      if (refuses) {
        await waitFor(() => expect(panel.queryByText(words)).toBeNull());
        expect(screen.queryByText(line)).toBeNull();
      } else {
        await screen.findByText(line);
        expect(screen.getAllByText(line)).toHaveLength(1);
        expect(panel.getByText(words)).toBe(requirement);
      }
      expect(panel.getByRole("article", { name: "Document" })).toBe(written);
    } finally {
      view.unmount();
      queryClient.clear();
      getTree.mockRestore();
      restore();
    }
  });
}

test("with the tree's Spec view above the written spec, a document that Dispatch refuses says so in its own place, and the tree's view stays", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  const words = "Each requirement stands under the answer that caused it.";
  answerTree([treeNode({ id: IDS.r1, kind: "requirement", text: words })]);
  const readText = spyOn(api, "getArtifactText").mockRejectedValue(refusal());
  const restore = stubIssuePage({ ...writtenIssue, conversation_nodes: true });
  const view = renderIssuePage("/issues/CORE-1/spec", undefined, "The written specification");
  try {
    await findView("Spec");
    const panel = within(specPanel(view.container));
    await panel.findByText(words);
    expect(await panel.findByRole("alert")).toHaveTextContent("You cannot read this");
    expect(panel.getByText(words)).toBeVisible();
  } finally {
    view.unmount();
    readText.mockRestore();
    restore();
  }
});

test("a refused read of the tree leaves the Decisions view the answered question that only the tree had drawn", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  const question = "Which index should the table carry?";
  let refuses = false;
  const getTree = answerTreeRead(() =>
    refuses
      ? Promise.reject(new ApiError(404, { error: "Issue not found" }))
      : Promise.resolve(
          conversationPage([
            answered(treeNode({ id: openIssueAsk.id, kind: "ask", text: question })),
          ])
        )
  );
  const restore = stubIssuePage({ ...issue, conversation_nodes: true });
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue({
    ...NO_DECISIONS,
    entries: [
      {
        ...entryOf(personDecision(openIssueAsk.id)),
        answered_at: "2026-12-20T11:00:00Z",
        question,
      },
    ],
  });
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage("/issues/CORE-1/decisions", undefined, undefined, queryClient);
  try {
    await findView("Decisions");
    const panel = document.getElementById("issue-decisions-panel") as HTMLElement;
    const inTree = () => panel.querySelector('[data-tree-view="decisions"]');
    await waitFor(() => expect(inTree()?.textContent).toContain(question));
    expect(within(panel).getAllByText(question)).toHaveLength(1);
    refuses = true;
    await act(() => queryClient.refetchQueries({ queryKey: conversationTreeKey("CORE-1") }));
    await waitFor(() => expect(inTree()?.textContent ?? "").not.toContain(question));
    expect(await within(panel).findByText(question)).toBeVisible();
  } finally {
    view.unmount();
    queryClient.clear();
    getTree.mockRestore();
    decisions.mockRestore();
    restore();
  }
});

test("with a tree and nothing written, the Decisions view draws the open questions below the tree's answered ones", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  answerTree([]);
  const restore = stubIssuePage(issue);
  const question = "Which index should the table carry?";
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue({
    ...NO_DECISIONS,
    entries: [
      {
        ...entryOf(personDecision(openIssueAsk.id)),
        answer: null,
        answer_state: "open",
        answered_at: null,
        answered_by: null,
        question,
      },
    ],
  });
  const view = renderIssuePage("/issues/CORE-1/decisions");
  try {
    await findView("Decisions");
    const panel = document.getElementById("issue-decisions-panel") as HTMLElement;
    const open = await within(panel).findByRole("region", { name: "Open questions" });
    expect(within(open).getByRole("link", { name: question }).getAttribute("href")).toBe(
      `/issues/CORE-1/asks/${openIssueAsk.id}`
    );
    const tree = await waitFor(() => {
      const drawn = panel.querySelector<HTMLElement>('[data-tree-view="decisions"]');
      expect(drawn).not.toBeNull();
      return drawn as HTMLElement;
    });
    expect(
      tree.compareDocumentPosition(open) & Node.DOCUMENT_POSITION_FOLLOWING,
      "the open questions stand below the tree's view"
    ).not.toBe(0);
  } finally {
    view.unmount();
    decisions.mockRestore();
    restore();
  }
});

test("the Verification view of an issue with nothing written shows the command for its document until the tree holds a requirement", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  const command = "dispatch artifact --issue CORE-1 --name verification.md";
  const words = "The log keeps every photo.";
  for (const [search, nodes] of [
    ["", []],
    ["?conversation=tree", []],
    ["", [treeNode({ id: IDS.r1, kind: "requirement", text: words })]],
  ] as const) {
    answerTree(nodes);
    const restore = stubIssuePage({ ...issue, conversation_nodes: nodes.length > 0 });
    const view = renderIssuePage(`/issues/CORE-1/verification${search}`);
    try {
      await findView("Verification");
      const panel = within(document.getElementById("issue-verification-panel") as HTMLElement);
      const [drawn, missing] = nodes.length > 0 ? [words, command] : [command, words];
      expect(await panel.findByText(drawn)).toBeVisible();
      expect(panel.queryByText(missing)).toBeNull();
    } finally {
      view.unmount();
      restore();
    }
  }
});

test("IssuePage opens legacy Steps links in Plan and reads the runs", async () => {
  const restore = stubIssuePage(issue);
  const steps = spyOn(api, "listSteps").mockResolvedValue({ issue: "CORE-1", tasks: [] });
  const view = renderIssuePage("/issues/CORE-1/steps");

  try {
    await findView("Plan");
    expect(screen.queryByRole("tab", { name: "Steps" })).toBeNull();
    await screen.findByRole("region", { name: "Other task runs empty state" });
    expect(steps).toHaveBeenCalledWith("CORE-1");
  } finally {
    view.unmount();
    steps.mockRestore();
    restore();
  }
});

test("IssuePage stops reading runs while Plan is hidden and catches up when it opens again", async () => {
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    const restore = stubIssuePage(issue);
    const steps = spyOn(api, "listSteps").mockResolvedValue({ issue: "CORE-1", tasks: [] });
    const view = renderIssuePage("/issues/CORE-1/steps");
    try {
      await tick(0);
      expectView("Plan");
      expect(steps).toHaveBeenCalledTimes(1);

      await user.click(screen.getByRole("tab", { name: "Activity" }));
      await tick(0);
      expect(screen.getByRole("tab", { name: "Activity", selected: true })).toBeDefined();
      const left = steps.mock.calls.length;
      await tick(600_000, 1_000);
      expect(steps).toHaveBeenCalledTimes(left);

      await openView(user, "Plan");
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
    await findView("Spec");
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

const TREE_READ = "/api/v2/issues/{key}/tree";

function answerTreeRead(answer: () => Promise<unknown>) {
  const sendGet = api.get.bind(api);
  return spyOn(api, "get").mockImplementation(((path: string, ...rest: unknown[]) =>
    path === TREE_READ
      ? answer()
      : (sendGet as (...args: unknown[]) => unknown)(path, ...rest)) as never);
}

function watchFor(present: () => boolean): { seen: () => boolean; stop: () => void } {
  let seen = false;
  const look = () => {
    if (present()) seen = true;
  };
  const observer = new MutationObserver(look);
  observer.observe(document.body, { childList: true, subtree: true });
  return {
    seen: () => {
      look();
      return seen;
    },
    stop: () => observer.disconnect(),
  };
}

function watchForNotFound(): { seen: () => boolean; stop: () => void } {
  return watchFor(() => screen.queryByRole("heading", { name: "Page not found" }) !== null);
}

const childIssue: IssueDetails = { ...issue, parent: "CORE-0" };

function answerThreadsTab() {
  const none = () => Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
  const page = () => Response.json({ before: null, remaining: 0, threads: [] });
  answerRequests(
    http.get("/api/v1/issues/:key/messages", page),
    http.get("/api/v1/issues/:key/asks", page),
    http.get("/api/v1/asks/:id", none),
    http.get("/api/v1/issues/:key/messages/:id", none),
    http.get("/api/v1/handoffs/:id", none),
    http.get("/api/v2/issues/:key/tree", () => Response.json(conversationPage([])))
  );
  return spyOn(api, "getInbox").mockResolvedValue([]);
}

test("an unanchored comment link that asks for the tree lands on its thread in Threads with the tree still asked, whatever the reader stored or the server turned off", async () => {
  const restore = stubIssuePage(issue);
  const getInbox = answerThreadsTab();
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: shortIdComment,
    replies: [],
  });
  try {
    for (const [search, treeOff] of [
      ["?conversation=tree", false],
      ["?conversation=tree&threads=1", false],
      ["?conversation=tree", true],
    ] as const) {
      const queryClient = new QueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      });
      const view = renderIssuePage(
        `/issues/CORE-1/comments/${WHOLE_ID}${search}`,
        undefined,
        undefined,
        queryClient
      );
      if (treeOff) {
        act(() =>
          queryClient.setQueryData(["whoami"], {
            conversation_tree_off: true,
            kind: "user",
            login: "alice",
          })
        );
      }
      try {
        await waitFor(() =>
          expect(screen.getByTestId("current-route").textContent).toBe(
            `/issues/CORE-1/threads/${WHOLE_ID}${search}`
          )
        );
        expect(
          await screen.findByRole("tab", { name: /^Threads/u, selected: true }),
          `the link with ${search} and the tree ${treeOff ? "off" : "on"} opens Threads`
        ).not.toBeNull();
        expect(screen.queryByRole("heading", { name: "Page not found" })).not.toBeInTheDocument();
      } finally {
        view.unmount();
      }
    }
  } finally {
    getComment.mockRestore();
    getInbox.mockRestore();
    restore();
  }
});

test("a child's Threads address that asks for the tree stays loading until the tree read answers, then opens Threads when the tree holds a post", async () => {
  const restore = stubIssuePage(childIssue);
  const getInbox = answerThreadsTab();
  const tree = Promise.withResolvers<unknown>();
  const getTree = answerTreeRead(() => tree.promise);
  const notFound = watchForNotFound();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage(
    "/issues/CORE-1/threads?conversation=tree",
    undefined,
    undefined,
    queryClient
  );
  try {
    await waitFor(() => expect(getTree).toHaveBeenCalled());
    await waitFor(() =>
      expect(queryClient.getQueryState(issueQuery("CORE-1").queryKey)?.status).toBe("success")
    );
    await afterFrameAndTasks();
    expect(notFound.seen(), "the page refused Threads before the tree read answered").toBe(false);
    expect(screen.getByText("Loading issue…")).not.toBeNull();

    await act(async () => {
      tree.resolve(
        conversationPage([treeNode({ id: IDS.post, kind: "comment", text: "An invented post." })])
      );
      await tree.promise;
    });
    expect(await screen.findByRole("tab", { name: /^Threads/u, selected: true })).not.toBeNull();
    expect(notFound.seen(), "the page refused Threads before the tree read answered").toBe(false);
  } finally {
    notFound.stop();
    view.unmount();
    getTree.mockRestore();
    getInbox.mockRestore();
    restore();
  }
});

test("a child's comment link that asks for the tree draws no page until the tree read answers, then lands on its thread in Threads", async () => {
  const restore = stubIssuePage(childIssue);
  const getInbox = answerThreadsTab();
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: shortIdComment,
    replies: [],
  });
  const tree = Promise.withResolvers<unknown>();
  const getTree = answerTreeRead(() => tree.promise);
  const view = renderIssuePage(`/issues/CORE-1/comments/${WHOLE_ID}?conversation=tree`);
  try {
    await waitFor(() => expect(getComment).toHaveBeenCalledWith(WHOLE_ID));
    await waitFor(() => expect(getTree).toHaveBeenCalled());
    await afterFrameAndTasks();
    expect(screen.queryByRole("tablist", { name: "Issue detail" })).not.toBeInTheDocument();
    expect(screen.getByText("Loading issue…")).not.toBeNull();

    await act(async () => {
      tree.resolve(
        conversationPage([treeNode({ id: IDS.post, kind: "comment", text: "An invented post." })])
      );
      await tree.promise;
    });
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe(
        `/issues/CORE-1/threads/${WHOLE_ID}?conversation=tree`
      )
    );
    expect(await screen.findByRole("tab", { name: /^Threads/u, selected: true })).not.toBeNull();
  } finally {
    view.unmount();
    getTree.mockRestore();
    getComment.mockRestore();
    getInbox.mockRestore();
    restore();
  }
});

test("a child's Threads address that asks for the tree ends on Page not found, not on loading, when the tree read fails or holds nothing", async () => {
  const restore = stubIssuePage(childIssue);
  try {
    for (const [name, answer] of [
      ["fails", () => Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "no tree" }))],
      ["holds nothing", () => Promise.resolve(conversationPage([]))],
    ] as const) {
      const getTree = answerTreeRead(answer);
      const view = renderIssuePage("/issues/CORE-1/threads?conversation=tree");
      try {
        expect(
          await screen.findByRole("heading", { name: "Page not found" }),
          `the page when the tree read ${name}`
        ).not.toBeNull();
        expect(getTree).toHaveBeenCalled();
        expect(screen.queryByText("Loading issue…")).not.toBeInTheDocument();
      } finally {
        view.unmount();
        getTree.mockRestore();
      }
    }
  } finally {
    restore();
  }
});

test("Threads opens behind a plain link on an issue with no parent under the rule, and behind ?threads=1 on today's page", async () => {
  const restore = stubIssuePage(issue);
  const getInbox = answerThreadsTab();
  try {
    for (const [path, stored] of [
      ["/issues/CORE-1/threads", null],
      ["/issues/CORE-1/threads?threads=1", "today"],
    ] as const) {
      if (stored === null) window.localStorage.removeItem("dispatch.conversation.page:alice");
      else window.localStorage.setItem("dispatch.conversation.page:alice", stored);
      const view = renderIssuePage(path);
      try {
        expect(
          await screen.findByRole("tab", { name: /^Threads/u, selected: true }),
          `Threads at ${path}`
        ).not.toBeNull();
        expect(screen.queryByRole("heading", { name: "Page not found" })).not.toBeInTheDocument();
      } finally {
        view.unmount();
      }
    }
  } finally {
    getInbox.mockRestore();
    restore();
  }
});

function todaysComposerDrawn(): boolean {
  const panel = document.getElementById("issue-conversation-panel");
  return panel !== null && within(panel).queryByRole("form", { name: "Comment composer" }) !== null;
}

const ROW_LINK = `/issues/CORE-1/conversation?conversation=tree&row=${IDS.post}`;

test("a child's copied row link draws the issue with a loading line in its Conversation panel until the tree read answers, then the tree, and never today's composer", async () => {
  const restore = stubIssuePage(childIssue);
  const issueRead = Promise.withResolvers<IssueDetails>();
  api.getIssue = () => issueRead.promise;
  const tree = Promise.withResolvers<unknown>();
  const getTree = answerTreeRead(() => tree.promise);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const composer = watchFor(todaysComposerDrawn);
  const view = renderIssuePage(ROW_LINK);
  try {
    expect(await screen.findByText("Loading issue…")).not.toBeNull();
    await act(async () => {
      issueRead.resolve(childIssue);
      await issueRead.promise;
    });
    await waitFor(() => expect(getTree).toHaveBeenCalled());
    await afterFrameAndTasks();
    expect(screen.getByRole("tablist", { name: "Issue detail" })).not.toBeNull();
    expect(screen.getByRole("tab", { name: "Conversation", selected: true })).not.toBeNull();
    expect(within(viewPanel("Conversation")).getByText("Loading conversation…")).not.toBeNull();
    expect(composer.seen(), "today's composer drew before the tree read answered").toBe(false);

    await act(async () => {
      tree.resolve(
        conversationPage([treeNode({ id: IDS.post, kind: "comment", text: "An invented post." })])
      );
      await tree.promise;
    });
    expect(await within(viewPanel("Conversation")).findByTestId("tree-tab")).not.toBeNull();
    expect(await within(viewPanel("Conversation")).findAllByText("An invented post.")).not.toEqual(
      []
    );
    expect(within(viewPanel("Conversation")).queryByText("Loading conversation…")).toBeNull();
    expect(composer.seen(), "today's composer drew before the tree").toBe(false);
  } finally {
    composer.stop();
    view.unmount();
    getTree.mockRestore();
    getInbox.mockRestore();
    restore();
  }
});

test("a child's row link whose tree read fails, and a child's plain Conversation address, end on today's page with no loading line", async () => {
  const restore = stubIssuePage(childIssue);
  try {
    for (const path of [ROW_LINK, "/issues/CORE-1/conversation"]) {
      const getTree = answerTreeRead(() =>
        Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "no tree" }))
      );
      const view = renderIssuePage(path);
      try {
        await screen.findByRole("tab", { name: "Conversation", selected: true });
        expect(
          await within(viewPanel("Conversation")).findByRole("form", { name: "Comment composer" }),
          `today's composer at ${path}`
        ).not.toBeNull();
        expect(within(viewPanel("Conversation")).queryByText("Loading conversation…")).toBeNull();
        expect(within(viewPanel("Conversation")).queryByTestId("tree-tab")).toBeNull();
      } finally {
        view.unmount();
        getTree.mockRestore();
      }
    }
  } finally {
    restore();
  }
});

test("the conversation tree's later read with no answer is said once by the issue's line, whose Retry reads it, on the tabs that draw the tree and on no other", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  let fails = false;
  const getTree = answerTreeRead(() =>
    fails
      ? Promise.reject(noAnswer())
      : Promise.resolve(
          conversationPage([
            treeNode({ id: IDS.post, kind: "comment", text: "An invented post." }),
            treeNode({ id: IDS.r1, kind: "requirement", text: "An invented requirement." }),
          ])
        )
  );
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const line = "Could not refresh this issue. Showing what was last loaded.";
  const view = renderIssuePage(
    "/issues/CORE-1/conversation?conversation=tree",
    undefined,
    undefined,
    queryClient
  );
  try {
    await screen.findByRole("tab", { name: "Conversation", selected: true });
    await within(viewPanel("Conversation")).findAllByText("An invented post.");
    fails = true;
    api.getIssue = () => Promise.reject(noAnswer());
    await act(() => queryClient.refetchQueries({ queryKey: conversationTreeKey("CORE-1") }));
    expect((await screen.findAllByText(line)).map((said) => said.textContent)).toEqual([line]);
    expect(within(viewPanel("Conversation")).queryAllByText("An invented post.")).not.toEqual([]);

    await act(() => queryClient.refetchQueries({ queryKey: ["issue", "CORE-1"] }));
    expect(screen.queryAllByText(line), "two failed reads, one line").toHaveLength(1);
    api.getIssue = () => Promise.resolve(issue);
    await act(() => queryClient.refetchQueries({ queryKey: ["issue", "CORE-1"] }));

    await openView(user, "Decisions");
    expect(screen.queryAllByText(line)).toHaveLength(1);
    await user.click(screen.getByRole("tab", { name: "Activity" }));
    await waitFor(() => expect(screen.queryByText(line)).toBeNull());
    await user.click(screen.getByRole("tab", { name: "Conversation" }));
    await screen.findByText(line);
    const retry = await screen.findByRole("button", { name: "Retry" });
    fails = false;
    const reads = getTree.mock.calls.length;
    await user.click(retry);
    await waitFor(() => expect(screen.queryByText(line)).toBeNull());
    expect(getTree.mock.calls.length).toBe(reads + 1);
  } finally {
    view.unmount();
    queryClient.clear();
    getTree.mockRestore();
    restore();
  }
});

test("IssuePage keeps the Spec mounted across tabs", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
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
    await findView("Spec");
    await waitFor(() => expect(view.runtime.connections).toHaveLength(1));
    act(() => view.syncOpenedDocuments());
    await waitFor(() =>
      expect(within(view.container).getByRole("article")).toHaveTextContent(
        "The mounted specification"
      )
    );

    await user.click(screen.getByRole("tab", { name: "Conversation" }));
    await findView("Conversation");
    await openView(user, "Spec");
    await findView("Spec");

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

const REQUIREMENT_WORDS = {
  r1: "Every requirement of the spec is drawn once.",
  r2: "A requirement nothing serves carries its gap mark.",
} as const;

type RequirementId = keyof typeof REQUIREMENT_WORDS;

function coverageAnswer(requirements: readonly RequirementCoverage[]): IssueCoverage {
  return {
    gaps: [],
    has_plan: true,
    issue: "CORE-1",
    requirements: [...requirements],
    spec_artifact_id: "artifact-1",
  };
}

const ANSWERED = coverageAnswer([
  coverageRow("r1", REQUIREMENT_WORDS.r1, []),
  coverageRow("r2", REQUIREMENT_WORDS.r2, ["has no check", "has no plan task"]),
]);

const COVERAGE_KEY = issueCoverageQuery("CORE-1", false).queryKey;

type CoverageEnd = IssueCoverage | 403 | 500;
type CoverageAnswer = CoverageEnd | Promise<CoverageEnd>;

function answerCoverageReads(...answers: readonly CoverageAnswer[]): () => number {
  let sent = 0;
  answerRequests(
    http.get("/api/v1/issues/:key/coverage", async () => {
      const answer = answers[Math.min(sent, answers.length - 1)];
      sent += 1;
      const settled = await answer;
      return typeof settled === "number"
        ? Response.json({ code: "REFUSED", error: "no coverage" }, { status: settled })
        : Response.json(settled);
    })
  );
  return () => sent;
}

function specPanel(container: HTMLElement): HTMLElement {
  const panel = container.querySelector<HTMLElement>("#issue-spec-panel");
  if (panel === null) throw new Error("the page draws no Spec panel");
  return panel;
}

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

async function drawRequirements(
  editor: FakeEditor,
  blockIds: readonly RequirementId[]
): Promise<void> {
  for (const blockId of blockIds) {
    await drawRequirement(editor, blockId, REQUIREMENT_WORDS[blockId]);
  }
}

function liveSpec(panel: HTMLElement): HTMLElement {
  return within(panel).getByRole("article", { name: "Document" });
}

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

function timesIn(panel: HTMLElement, words: string): number {
  return (panel.textContent ?? "").split(words).length - 1;
}

function coverageDrawn(panel: HTMLElement) {
  return {
    empty: timesIn(panel, "This spec marks no requirements."),
    failed: timesIn(panel, "Could not load the requirement coverage."),
    gaps: timesIn(panel, "has no check") + timesIn(panel, "has no plan task"),
    loading: timesIn(panel, "Loading requirements…"),
    toggles: within(panel).queryAllByRole("button", { hidden: true, name: "Referenced by" }).length,
  };
}

const NOTHING_DRAWN = { empty: 0, failed: 0, gaps: 0, loading: 0, toggles: 0 };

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

    await act(() => queryClient.invalidateQueries({ exact: true, queryKey: COVERAGE_KEY }));

    await waitFor(() => expect(gapsOf(panel, "r2")).toEqual(["has no check", "has no plan task"]));
    expect(gapsOf(panel, "r1")).toEqual([]);
    expect(coverageDrawn(panel)).toEqual({ ...NOTHING_DRAWN, gaps: 2, toggles: 2 });
  } finally {
    view.unmount();
    restore();
  }
});

test("the marks stay, with no line, while a later coverage read is out and when it gets no answer, and go at a refusal, which is said once", async () => {
  const restore = stubIssuePage(issue);
  const refetch = Promise.withResolvers<IssueCoverage | 500>();
  const reads = answerCoverageReads(ANSWERED, refetch.promise, 403, 500, ANSWERED);
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = renderIssuePage("/issues/CORE-1", undefined, undefined, queryClient);

  try {
    await drawRequirements(await liveSpecEditor(view), ["r1", "r2"]);
    const panel = specPanel(view.container);
    await waitFor(() => expect(gapsOf(panel, "r2")).toEqual(["has no check", "has no plan task"]));

    act(() => {
      void queryClient.invalidateQueries({ exact: true, queryKey: COVERAGE_KEY });
    });
    await waitFor(() => expect(reads()).toBe(2));
    expect(gapsOf(panel, "r2")).toEqual(["has no check", "has no plan task"]);
    expect(coverageDrawn(panel)).toEqual({ ...NOTHING_DRAWN, gaps: 2, toggles: 2 });

    const readAgain = () =>
      act(() => queryClient.invalidateQueries({ exact: true, queryKey: COVERAGE_KEY }));
    await act(async () => refetch.resolve(500));
    await waitFor(() => expect(queryClient.getQueryState(COVERAGE_KEY)?.status).toBe("error"));
    await afterFrameAndTasks();
    expect(gapsOf(panel, "r2")).toEqual(["has no check", "has no plan task"]);
    expect(coverageDrawn(panel)).toEqual({ ...NOTHING_DRAWN, gaps: 2, toggles: 2 });

    for (const ending of ["a refusal", "no answer after it"]) {
      await readAgain();
      await afterFrameAndTasks();
      expect(liveSpec(panel)).toHaveTextContent(REQUIREMENT_WORDS.r1);
      expect(liveSpec(panel)).toHaveTextContent(REQUIREMENT_WORDS.r2);
      expect(coverageDrawn(panel), ending).toEqual({ ...NOTHING_DRAWN, failed: 1 });
    }

    await readAgain();
    await waitFor(() => expect(gapsOf(panel, "r2")).toEqual(["has no check", "has no plan task"]));
    expect(coverageDrawn(panel)).toEqual({ ...NOTHING_DRAWN, gaps: 2, toggles: 2 });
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

const FIRST_VERSION_WORDS = "The spec as its first version held it.";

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

    await openView(user, "Spec");
    await findView("Spec");
    await user.click(screen.getByRole("tab", { name: "Conversation" }));
    await findView("Conversation");

    expect((screen.getByLabelText("Comment") as HTMLTextAreaElement).value).toBe(
      "Draft in progress"
    );
  } finally {
    view.unmount();
    restore();
  }
});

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
  queryClient.setQueryData(["issue", "CORE-2"], secondIssue);
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });

  try {
    api.getIssue = async (key: string) => (key === "CORE-2" ? secondIssue : issue);
    api.getMyState = async () => ({
      "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
      "CORE-2": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    });
    api.getIssueEvents = async () => [];
    api.getIssueSubscribers = async () => ({ rows: [] });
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
      await openIssueDetails(user);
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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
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
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: itemComment,
    replies: [],
  });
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
    expect(within(specPanel(view.container)).getAllByRole("article")).toHaveLength(1);
  } finally {
    view.unmount();
    getArtifact.mockRestore();
    getArtifactText.mockRestore();
    getArtifactVersion.mockRestore();
    listComments.mockRestore();
    getComment.mockRestore();
    restore();
  }
});

test("IssuePage reports an ambiguous historical quote as changed text", async () => {
  const primaryArtifact = issue.artifacts?.[0];
  if (primaryArtifact === undefined) {
    throw new Error("IssuePage test fixture needs a primary document.");
  }
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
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
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: itemComment,
    replies: [],
  });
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
    getComment.mockRestore();
    restore();
  }
});

test("an upload stopped while Dispatch refuses the reads that follow it keeps the page, the file, its summary and its key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const restore = stubIssuePage(issue);
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([]);
  const getIssueReferences = spyOn(api, "getIssueReferences").mockResolvedValue({
    linked_from: [],
    links: [],
    members: [],
    truncated: false,
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1/artifacts", new TypeError("Failed to fetch"))
  );
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage("/issues/CORE-1/artifacts", undefined, undefined, queryClient);
  const upload = () =>
    within(screen.getByText("data.bin").parentElement as HTMLElement).getByRole("button", {
      name: "Upload",
    });

  try {
    await tick(0);
    await user.upload(screen.getByLabelText("Upload artifact"), [new File(["b"], "data.bin")]);
    await tick(0);
    await user.type(screen.getByLabelText("Summary (optional)"), "First draft");
    await user.click(upload());
    await untilAttempted(uploadArtifact, 1);

    const down = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
    api.getIssue = async () => Promise.reject(down);
    api.getMyState = async () => Promise.reject(down);
    listArtifacts.mockRejectedValue(down);
    getIssueReferences.mockRejectedValue(down);
    await stopTheLateWrite(queryClient);

    expect(screen.getByText("data.bin")).toBeInTheDocument();
    expect(screen.getByLabelText("Summary (optional)")).toHaveValue("First draft");
    expect(screen.getByText(/^Dispatch has not confirmed the upload/)).toHaveAttribute(
      "role",
      "alert"
    );
    const line = "Could not refresh the artifacts. Showing what was last loaded.";
    const unread = screen.getByText(line).closest<HTMLElement>("[role=alert]");
    if (unread === null) throw new Error("the failed read of the list is no alert");

    const attempts = uploadArtifact.mock.calls.length;
    await user.click(upload());
    await untilAttempted(uploadArtifact, attempts + 1);
    const [first] = uploadArtifact.mock.calls;
    const again = uploadArtifact.mock.calls.at(-1);
    expect(again?.[2].key).toBe(first?.[2].key);
    expect(again?.[1].summary).toBe("First draft");

    listArtifacts.mockResolvedValue([]);
    await user.click(within(unread).getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(screen.queryByText(line)).not.toBeInTheDocument();
    expect(screen.getByText("data.bin")).toBeInTheDocument();
  } finally {
    view.unmount();
    writesOf(queryClient).clear();
    uploadArtifact.mockRestore();
    getIssueReferences.mockRestore();
    listArtifacts.mockRestore();
    restore();
    realClock();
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
    await findView("Spec");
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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
    ...documentArtifact,
  });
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

test("an issue opened from the cache in an outage shows its questions once Retry has brought the page back", async () => {
  const restore = stubIssuePage(issue);
  const question = asksOpenBody.find(
    ({ waiting_on, waiting_on_person }) => waiting_on === "human" && waiting_on_person === "alice"
  );
  if (question === undefined) throw new Error("the fixture holds no question for alice");
  api.getIssue = () => Promise.reject(noAnswer());
  api.listIssueAsks = () => Promise.reject(noAnswer());
  const results = spyOn(api, "getIssueResults").mockRejectedValue(noAnswer());
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issue", "CORE-1"], issue, { updatedAt: 1 });
  const view = renderIssuePage("/issues/CORE-1/dashboard", undefined, undefined, queryClient);
  try {
    const line = await screen.findByText(
      "Could not refresh this issue. Showing what was last loaded."
    );
    const alert = line.closest<HTMLElement>('[role="alert"]');
    if (alert === null) throw new Error("the line stands in no alert");
    const item = `dashboard-item-question-${question.id}`;
    expect(screen.queryByTestId(item)).toBeNull();

    api.getIssue = async () => issue;
    api.listIssueAsks = async () => [{ ...question, issue_key: "CORE-1" }] as never;
    await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByTestId(item)).toBeInTheDocument();
    expect(line).not.toBeInTheDocument();
  } finally {
    view.unmount();
    queryClient.clear();
    results.mockRestore();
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

const designDocument: Artifact = {
  ...issue.artifacts[0],
  id: "artifact-design",
  name: "design.md",
  primary: false,
  ref_key: "CORE-1/design",
  slug: "design",
  versions: [documentVersion(1, "Initial design")],
};

function openDesignDocument({ listed = true } = {}) {
  const stopFocusFixup = emulateChromiumFocusFixup();
  const restore = stubIssuePage({
    ...issue,
    artifact_count: 2,
    artifacts: listed ? [...issue.artifacts, designDocument] : issue.artifacts,
  });
  const read = spyOn(
    api,
    listed ? "getArtifactWithVersions" : "getIssueArtifact"
  ).mockResolvedValue(designDocument);
  const spies = [
    read,
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "# Design",
      token: "sha256:design",
      unsettled: false,
      version: 1,
    }),
  ];
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const queryKey = listed ? ["artifact", designDocument.id] : ["artifacts", "CORE-1", "design"];
  return {
    draw: (search = "") =>
      renderIssuePage(
        `/issues/CORE-1/artifacts/design${search}`,
        undefined,
        undefined,
        queryClient
      ),
    drawn: () => screen.queryByRole("heading", { name: "design.md" }) !== null,
    end() {
      cleanup();
      queryClient.clear();
      stopFocusFixup();
      for (const spy of spies) spy.mockRestore();
      restore();
    },
    queryClient,
    read,
    async readAgain(ending: ApiError | Artifact) {
      if (ending instanceof ApiError) read.mockRejectedValue(ending);
      else read.mockResolvedValue(ending);
      await act(() => queryClient.refetchQueries({ queryKey }));
      await afterFrameAndTasks();
    },
  };
}

test.each([
  [403, "Could not load this artifact."],
  [404, "No artifact design on CORE-1."],
] as const)(
  "a document at its issue's address stays through a read with no answer, goes at a %i, and stays away until a read succeeds",
  async (status, words) => {
    const page = openDesignDocument();
    try {
      page.draw();
      await screen.findByRole("heading", { name: "design.md" });
      const version = await screen.findByRole("button", { name: pickNamed("Version") });
      act(() => version.focus());
      await page.readAgain(noAnswer());
      expectKept("this issue", version, "Version");

      await page.readAgain(new ApiError(status, { error: "not yours" }));
      expect(await screen.findByText(words)).toBeInTheDocument();
      expect(page.drawn()).toBe(false);
      await page.readAgain(noAnswer());
      expect(screen.getByText(words)).toBeInTheDocument();
      expect(page.drawn()).toBe(false);

      await page.readAgain(designDocument);
      expect(page.drawn()).toBe(true);
    } finally {
      page.end();
    }
  }
);

test("a version and a comparison of a document at its issue's address say that they are old in the issue's one line, and only while they are shown", async () => {
  const user = userEvent.setup();
  const page = openDesignDocument();
  const versions = [1, 2].map((number) => documentVersion(number, `Saved ${number}`));
  const [first] = versions;
  if (first === undefined) throw new Error("no version");
  page.read.mockResolvedValue({ ...designDocument, versions });
  const answer = async (_id: string, number: number | string) => ({
    ...first,
    markdown: `Words of version ${number}.`,
    number: Number(number),
  });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(answer);
  const old = "Could not refresh this issue. Showing what was last loaded.";
  const lines = () => screen.queryAllByText(/^Could not refresh /).map((line) => line.textContent);
  const textFails = async (number: number) => {
    getArtifactVersion.mockRejectedValue(noAnswer());
    const queryKey = ["artifact", designDocument.id, "version", number];
    await act(() => page.queryClient.refetchQueries({ exact: true, queryKey }));
    await afterFrameAndTasks();
  };
  const readAgain = async () => {
    getArtifactVersion.mockImplementation(answer);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(lines()).toEqual([]));
  };
  try {
    page.draw("?v=1");
    await screen.findByTestId("version-view");
    await textFails(1);
    expect(lines()).toEqual([old]);
    await page.readAgain(noAnswer());
    expect(lines()).toEqual([old]);
    page.read.mockResolvedValue({ ...designDocument, versions });
    await readAgain();

    await user.click(screen.getByRole("button", { name: "Show comparison" }));
    await screen.findByTestId("change-view");
    await textFails(2);
    expect(lines()).toEqual([old]);
    await user.click(screen.getByRole("tab", { name: /^Activity/ }));
    await waitFor(() => expect(lines()).toEqual([]));
  } finally {
    page.end();
    getArtifactVersion.mockRestore();
  }
});

test("a document that its issue does not list goes when Dispatch refuses the read of it by its id, and its own read gets no answer", async () => {
  const page = openDesignDocument({ listed: false });
  try {
    page.draw();
    await screen.findByRole("heading", { name: "design.md" });
    await act(() =>
      page.queryClient
        .fetchQuery({
          queryFn: () => Promise.reject(new ApiError(404, { error: "no such artifact" })),
          queryKey: ["artifact", designDocument.id],
          staleTime: 0,
        })
        .catch(() => undefined)
    );
    await page.readAgain(noAnswer());
    expect(page.drawn()).toBe(false);
    expect(await screen.findByText("No artifact design on CORE-1.")).toBeInTheDocument();
  } finally {
    page.end();
  }
});

test.each([
  ["View artifacts, once the list of deleted documents answers", "answered"],
  ["the error's place, once Dispatch refuses the list of deleted documents", "refused"],
] as const)(
  "a document that is gone after a save hands the focus of a control in it to %s",
  async (_what, listRead) => {
    const page = openDesignDocument();
    const list = Promise.withResolvers<Artifact[]>();
    const listArtifacts = spyOn(api, "listArtifacts").mockImplementation(() => list.promise);
    try {
      page.draw();
      const version = await screen.findByRole("button", { name: pickNamed("Version") });
      act(() => version.focus());
      await savePriority(page.queryClient);
      await page.readAgain(new ApiError(404, { error: "no such artifact" }));
      expect(version).not.toBeInTheDocument();
      if (listRead === "answered") {
        await act(async () => list.resolve([]));
        const control = await screen.findByRole("link", { name: "View artifacts" });
        await waitFor(() => expect(control).toHaveFocus());
      } else {
        await act(async () => list.reject(refusal()));
        await screen.findByText("Could not load this document.");
        await afterFrameAndTasks();
        expectReplaced("Could not load this document.");
      }
    } finally {
      page.end();
      listArtifacts.mockRestore();
    }
  }
);

test("a deleted document keeps its own page through a later read with no answer", async () => {
  const page = openDesignDocument();
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue([
    {
      ...designDocument,
      deleted_at: "2026-11-30T10:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
    },
  ]);
  try {
    page.draw();
    await screen.findByRole("heading", { name: "design.md" });
    await page.readAgain(new ApiError(410, { code: "ARTIFACT_DELETED", error: "was deleted" }));
    const deleted = await screen.findByTestId("deleted-document");
    await page.readAgain(noAnswer());
    expect(deleted).toBeInTheDocument();
  } finally {
    page.end();
    listArtifacts.mockRestore();
  }
});

test.each([
  ["the page of a deleted document", true],
  ["the words that no document stands there", false],
] as const)(
  "%s stays when a later read of the deleted documents gets no answer, and goes when Dispatch refuses it",
  async (_what, deleted) => {
    const page = openDesignDocument();
    const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue(
      deleted ? [{ ...designDocument, deleted_at: "2026-11-30T10:00:00Z" }] : []
    );
    const drawn = () =>
      deleted
        ? screen.queryByTestId("deleted-document")
        : screen.queryByText("No artifact design on CORE-1.");
    const readAgain = async (error: ApiError) => {
      listArtifacts.mockRejectedValue(error);
      await act(() =>
        page.queryClient.refetchQueries({ queryKey: ["artifacts", "CORE-1", "include_deleted"] })
      );
      await afterFrameAndTasks();
    };
    try {
      page.draw();
      await screen.findByRole("heading", { name: "design.md" });
      await page.readAgain(new ApiError(404, { error: "no such artifact" }));
      await waitFor(() => expect(drawn()).toBeInTheDocument());
      const before = drawn();
      await readAgain(noAnswer());
      expect(drawn()).toBe(before);
      expect(
        screen.queryAllByText(/^Could not refresh .*Showing what was last loaded\.$/u)
      ).toHaveLength(1);

      await readAgain(refusal());
      expect(drawn()).not.toBeInTheDocument();
      expect(screen.getByText("Could not load this document.")).toBeInTheDocument();
    } finally {
      page.end();
      listArtifacts.mockRestore();
    }
  }
);

test.each([
  ["still holds the document as it was before its deletion", [designDocument]],
  ["was read before the document was made", []],
] as const)(
  "a list of deleted documents that %s, and then gets no answer, says so beside a Retry",
  async (_what, held) => {
    const page = openDesignDocument();
    const key = ["artifacts", "CORE-1", "include_deleted"];
    page.queryClient.setQueryData(key, [...held]);
    const listArtifacts = spyOn(api, "listArtifacts").mockRejectedValue(noAnswer());
    try {
      page.draw();
      await screen.findByRole("heading", { name: "design.md" });
      await page.readAgain(new ApiError(410, { code: "ARTIFACT_DELETED", error: "was deleted" }));
      await act(() => page.queryClient.refetchQueries({ queryKey: key }));
      await afterFrameAndTasks();
      const panel = document.getElementById("issue-artifacts-panel");
      expect(
        within(panel as HTMLElement).getByRole("button", { name: "Retry" })
      ).toBeInTheDocument();

      listArtifacts.mockResolvedValue([{ ...designDocument, deleted_at: "2026-11-30T10:00:00Z" }]);
      await userEvent
        .setup()
        .click(within(panel as HTMLElement).getByRole("button", { name: "Retry" }));
      expect(await screen.findByTestId("deleted-document")).toBeInTheDocument();
      await afterFrameAndTasks();
      expect(document.activeElement).not.toBe(document.body);
    } finally {
      page.end();
      listArtifacts.mockRestore();
    }
  }
);

test("Retry of a document that could not be loaded stays, held, while its read is out, and hands the focus on when the document comes", async () => {
  const page = openDesignDocument();
  page.read.mockRejectedValue(noAnswer());
  try {
    page.draw();
    const retry = await screen.findByRole("button", { name: "Retry" });
    const again = Promise.withResolvers<Artifact>();
    page.read.mockReturnValue(again.promise);
    const before = page.read.mock.calls.length;
    await pressHeld(userEvent.setup(), retry, {
      name: "Retry",
      sent: () => page.read.mock.calls.length - before,
    });
    expect(retry).toHaveTextContent("Retrying…");
    await act(async () => again.resolve(designDocument));
    await screen.findByRole("heading", { name: "design.md" });
    await afterFrameAndTasks();
    expect(focusedWords()).toBe("Download version 1");
  } finally {
    page.end();
  }
});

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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
    ...documentArtifact,
  });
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

test("the ways back to the issue's artifacts, from a document and from one that is not there, keep ?conversation=tree", async () => {
  const user = userEvent.setup();
  const notes = {
    created_at: "2026-09-09T01:00:00Z",
    created_by: { id: "alice", kind: "user" as const },
    id: "artifact-notes",
    issue_key: "CORE-1",
    project: "CORE",
    kind: "doc" as const,
    name: "notes.md",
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
  const restore = stubIssuePage({ ...issue, artifacts: [...issue.artifacts, notes] });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Notes",
    token: "sha256:notes",
    unsettled: false,
    version: 1,
  });
  const followed: string[] = [];
  try {
    for (const [slug, name] of [
      ["notes-md", "All artifacts"],
      ["gone-md", "View artifacts"],
    ]) {
      for (const search of ["?conversation=tree", ""]) {
        const view = renderIssuePage(`/issues/CORE-1/artifacts/${slug}${search}`);
        await user.click(await screen.findByRole("link", { name }));
        followed.push(screen.getByTestId("current-route").textContent ?? "");
        view.unmount();
      }
    }
    expect(followed).toEqual([
      "/issues/CORE-1/artifacts?conversation=tree",
      "/issues/CORE-1/artifacts",
      "/issues/CORE-1/artifacts?conversation=tree",
      "/issues/CORE-1/artifacts",
    ]);
  } finally {
    getArtifactText.mockRestore();
    restore();
  }
});

test("IssuePage hides the Artifacts panel after switching to the Spec view", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const view = renderIssuePage("/issues/CORE-1/artifacts");

  try {
    await screen.findByRole("tab", { name: "Artifacts 1", selected: true });
    await openView(user, "Spec");
    await findView("Spec");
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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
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

test.each([
  ["its own", {}],
  [
    "a gated step's",
    { approval_gate: [{ approval: null, artifact_id: "artifact-1", step: "spec" }] },
  ],
])(
  "at an old version of the spec, %s buttons beside the title review nothing and say how to review the current one",
  async (_whose, gate) => {
    const user = userEvent.setup();
    const [spec] = issue.artifacts;
    if (spec === undefined) throw new Error("IssuePage test fixture needs a primary document.");
    const reviewed = {
      ...spec,
      approval: { carries_version: null, latest_version: 4, state: "awaiting" as const },
    };
    const restore = stubIssuePage({
      ...issue,
      artifacts: [reviewed],
      ...gate,
    });
    const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
      ...documentVersion(3, "Third draft"),
      markdown: "# Third draft",
    });
    const review = answerVersionReviews().mockImplementation(
      () => Promise.withResolvers<ArtifactReview>().promise
    );
    const view = renderIssuePage(
      "/issues/CORE-1/artifacts/spec?v=3",
      "/issues/CORE-1/artifacts/spec"
    );
    try {
      const header = within(await screen.findByTestId("issue-header"));
      const reason = "This page shows version 3. Open the current version to review it.";
      for (const name of ["Approve", "Request changes"]) {
        const button = await header.findByRole("button", { description: reason, name });
        expect(button).toHaveAttribute("aria-disabled", "true");
        await user.click(button);
        expect(button).toHaveFocus();
      }
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(review).not.toHaveBeenCalled();

      await user.click(screen.getByRole("link", { name: "Navigate to test route" }));
      await waitFor(() => expect(header.queryByText(reason)).toBeNull());
      await user.click(header.getByRole("button", { name: "Approve" }));
      await waitFor(() => expect(review.mock.calls.map(([, version]) => version)).toEqual(["4"]));
    } finally {
      view.unmount();
      getArtifactVersion.mockRestore();
      restore();
    }
  }
);

test("the Spec view's Version list holds a text box that narrows its versions", async () => {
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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({ ...versioned });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Primary",
    version: 2,
    unsettled: false,
    token: "sha256:primary",
  });
  const view = renderIssuePage("/issues/CORE-1/spec");

  try {
    await findView("Spec");
    const before = new Set(textBoxes());
    await user.click(await within(viewPanel("Spec")).findByLabelText("Version"));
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
        within(viewPanel("Spec")).getByRole("button", {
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

test("IssuePage renders exactly one Version list in the Spec view", async () => {
  const primaryArtifact = issue.artifacts[0];
  if (primaryArtifact === undefined) {
    throw new Error("IssuePage test fixture needs a primary document.");
  }
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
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

test("IssuePage keeps version controls in the Spec panel, and no other tab draws them", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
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
    await findView("Spec");
    const spec = within(viewPanel("Spec"));
    expect(spec.getByRole("button", { name: pickNamed("Version") })).not.toBeNull();
    expect(spec.getByRole("button", { name: "Name version" })).not.toBeNull();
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

test.each(["answered", "cancelled while it is out"] as const)(
  "the Spec view's Name version takes the focus back from its dialog, the save %s",
  async (how) => {
    const user = userEvent.setup();
    const restore = stubIssuePage(issue);
    const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
      ...issue.artifacts[0],
    });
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
      within(viewPanel("Spec")).getByRole<HTMLButtonElement>("button", {
        hidden: true,
        name: /^(?:Name version|Naming version…)$/,
      });
    try {
      await findView("Spec");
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
      const active = document.activeElement;
      expect(active === document.body ? "the body" : active?.getAttribute("aria-label")).toMatch(
        /^(?:Name version|Naming version…)$/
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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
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
    await user.keyboard("{Control>}");
    await user.click(keyButton);
    await user.keyboard("{/Control}");
    await waitFor(() => expect(writeText).toHaveBeenLastCalledWith("dispatch://CORE-1"));

    await findView("Spec");
    await user.click(
      within(viewPanel("Spec")).getByRole("button", {
        name: "Copy reference dispatch://CORE-1/spec",
      })
    );
    await waitFor(() => expect(writeText).toHaveBeenLastCalledWith("dispatch://CORE-1/spec"));

    await user.click(screen.getByRole("link", { name: "Navigate to test route" }));
    await user.click(
      await within(viewPanel("Spec")).findByRole("button", {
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
  const waitingIssue = {
    ...issue,
    open_asks: [{ ...openIssueAsk, last_reply: null, waiting_on: "human" as const }],
  };
  const restore = stubIssuePage(waitingIssue);
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage("/issues/CORE-1", undefined, undefined, queryClient);

  try {
    const waiting = await screen.findByText("Waiting on you (1)");
    expect([...waiting.classList]).toEqual(
      expect.arrayContaining([
        "border-page-waiting",
        "bg-page-waiting-tint",
        "text-page-waiting-text",
      ])
    );
    act(() => {
      queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], {
        ...waitingIssue,
        open_asks: [
          {
            ...openIssueAsk,
            last_reply: {
              author: { id: "alice", kind: "user" },
              created_at: "2026-09-11T01:00:00Z",
            },
            waiting_on: "agent",
          },
        ],
      });
    });
    expect(await screen.findByText("Waiting on agents (1)")).not.toBeNull();
  } finally {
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
    expect(pin.querySelector("svg")?.getAttribute("fill")).toBe("none");

    const stateActions = screen.getByTestId("issue-state-actions");
    expect(within(stateActions).getByRole("button", { name: pickNamed("Status") })).not.toBeNull();
    expect(
      within(stateActions).getByRole("button", { name: pickNamed("Priority of CORE-1") })
    ).not.toBeNull();
    expect(within(stateActions).getByRole("button", { name: "Awaiting approval" })).not.toBeNull();
    expect(within(stateActions).getByRole("button", { name: "Approve" })).not.toBeNull();
    expect(
      within(screen.getByTestId("issue-actions")).getByRole("button", { name: "Close issue" })
    ).not.toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

test("IssuePage draws the priorities' chips in the Advances row of Details, not in the state row", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const stateActions = screen.getByTestId("issue-state-actions");
    expect(within(stateActions).queryByTestId("issue-advances")).toBeNull();
    await openIssueDetails(user);
    const row = screen.getByTestId("issue-details-advances");
    expect(within(row).getByText("Advances").tagName).toBe("DT");
    const line = within(row).getByTestId("issue-advances");
    expect(within(line).getByRole("button", { name: "Edit priorities" })).not.toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

const unwrittenSteps: ApprovalGateLine[] = [
  { approval: null, artifact_id: null, step: "criteria" },
];

test("IssuePage draws a gated root issue's steps where the header's one chip sat", async () => {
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
    const stateActions = screen.getByTestId("issue-state-actions");
    const steps = await within(stateActions).findByTestId("issue-approval-steps");
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["criteria", "spec"]);
    expect(within(steps).getByRole("button", { name: "Awaiting approval" })).not.toBeNull();
    expect(within(steps).getByRole("button", { name: "Approve" })).not.toBeNull();
    expect(within(steps).getAllByText("Not requested").length).toBe(1);
    expect(
      within(stateActions).queryAllByRole("button", { name: "Awaiting approval" }).length
    ).toBe(1);
    expect(within(stateActions).queryAllByRole("button", { name: "Approve" }).length).toBe(1);
    expect(listProjects).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listProjects.mockRestore();
    restore();
  }
});

test("IssuePage draws the steps of a root whose parent is in another project", async () => {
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
    const stateActions = screen.getByTestId("issue-state-actions");
    const steps = await within(stateActions).findByTestId("issue-approval-steps");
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
    const stateActions = screen.getByTestId("issue-state-actions");
    const steps = await within(stateActions).findByTestId("issue-approval-steps");
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["criteria"]);
    expect(within(steps).getAllByText("Not requested").length).toBe(1);
    expect(within(steps).queryByRole("button", { name: "Awaiting approval" })).toBeNull();
    expect(within(stateActions).getByRole("button", { name: "Awaiting approval" })).not.toBeNull();
    expect(within(stateActions).getByRole("button", { name: "Approve" })).not.toBeNull();
    expect(within(stateActions).getByRole("button", { name: "Request changes" })).not.toBeNull();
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
    expect(pin.querySelector("svg")?.getAttribute("fill")).toBe("currentColor");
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
  queryClient.setQueryData(["issues", "pinned"], []);
  const view = renderIssuePage("/issues/CORE-1/conversation", undefined, undefined, queryClient);

  try {
    await within(view.container).findByRole("heading", { level: 1, name: issue.title });
    expect(queryClient.getQueryState(["issues", "pinned"])?.isInvalidated).toBe(false);
    await user.click(within(view.container).getByRole("button", { name: "Pin issue" }));
    await waitFor(() =>
      expect(queryClient.getQueryState(["issues", "pinned"])?.isInvalidated).toBe(true)
    );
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

test("Pin keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const restore = stubIssuePage(issue);
  const answer = Promise.withResolvers<UserIssueState>();
  const putIssueState = spyOn(api, "putIssueState").mockReturnValue(answer.promise);
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    const pin = await screen.findByRole("button", { name: "Pin issue" });
    api.getMyState = () => Promise.reject(noAnswer());
    act(() => pin.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(putIssueState).toHaveBeenCalledTimes(1));
    await act(async () =>
      answer.resolve({ dismissed: [], last_read_seq: 0, pinned: true, seq: 1 })
    );
    await screen.findByText("Could not refresh this issue. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("this issue", pin, "Pin");
    expect(pin).toHaveAccessibleName("Unpin issue");
  } finally {
    view.unmount();
    stopFocusFixup();
    putIssueState.mockRestore();
    restore();
  }
});

test("Priority keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const restore = stubIssuePage(issue);
  const answer = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(answer.promise);
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    const priority = await screen.findByRole("button", { name: pickNamed("Priority of CORE-1") });
    api.getIssue = () => Promise.reject(noAnswer());
    act(() => priority.focus());
    await user.keyboard("{Enter}");
    await user.keyboard("P1");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 1 }, keyedAttempt)
    );
    await act(async () => answer.resolve({ ...issue, priority: 1, resolved_priority: 1 }));
    await screen.findByText("Could not refresh this issue. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("this issue", priority, "Priority");
    expect(priority).toHaveAccessibleName("Priority of CORE-1 P1");
  } finally {
    view.unmount();
    stopFocusFixup();
    patchIssue.mockRestore();
    restore();
  }
});

test.each([
  ["Issue title", "Edit title", "Review the plan"],
  ["Message route", "Messages default to no route", "role:reviewer"],
  ["Parent", "None, set parent issue", "CORE-9"],
  ["Due date of CORE-1", undefined, "2027-03-04"],
] as const)(
  "%s hands the focus to the error's Back to inbox when Dispatch refuses the read after it",
  async (field, opener, typed) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const restore = stubIssuePage(issue);
    const patchIssue = answerIssuePatches().mockImplementation(async () => {
      await frameAndTasks();
      await frameAndTasks();
      api.getIssue = () => Promise.reject(new ApiError(404, { error: "Issue not found" }));
      if (opener !== undefined) {
        throw new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
      }
      return issue;
    });
    const view = renderIssuePage("/issues/CORE-1/conversation");
    try {
      await openIssueDetails(user);
      if (opener !== undefined) {
        const button = await screen.findByRole("button", { name: opener });
        act(() => button.focus());
        await user.keyboard("{Enter}");
      }
      const box = await screen.findByLabelText(field);
      act(() => box.focus());
      await user.keyboard(`${typed}{Enter}`);
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      const landing = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
    } finally {
      view.unmount();
      stopFocusFixup();
      patchIssue.mockRestore();
      restore();
    }
  }
);

test("a click on Clear due date hands the focus to the error's Back to inbox when Dispatch refuses the read after it", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const dated = { ...issue, due_date: "2027-03-04" };
  const restore = stubIssuePage(dated);
  const patchIssue = answerIssuePatches().mockImplementation(async () => {
    await frameAndTasks();
    await frameAndTasks();
    api.getIssue = () => Promise.reject(new ApiError(404, { error: "Issue not found" }));
    return issue;
  });
  const view = renderIssuePage("/issues/CORE-1/conversation");
  try {
    await openIssueDetails(user);
    const box = await screen.findByLabelText("Due date of CORE-1");
    act(() => box.focus());
    await user.click(screen.getByRole("button", { name: "Clear the due date of CORE-1" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(focusedName(box, "Due date")).toBe("Due date");
    const landing = await screen.findByRole("link", { name: "Back to inbox" });
    await afterFrameAndTasks();
    expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
  } finally {
    view.unmount();
    stopFocusFixup();
    patchIssue.mockRestore();
    restore();
  }
});

test("Pin issue hands the focus to the error's Back to inbox when Dispatch refuses the read of the reader's pins after it", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const restore = stubIssuePage(issue);
  const putIssueState = spyOn(api, "putIssueState").mockImplementation(async () => {
    await frameAndTasks();
    await frameAndTasks();
    api.getMyState = () => Promise.reject(new ApiError(403, { error: "not yours" }));
    return { dismissed: [], last_read_seq: 0, pinned: true, seq: 0 };
  });
  const view = renderIssuePage("/issues/CORE-1/conversation");
  try {
    const pin = await screen.findByRole("button", { name: "Pin issue" });
    act(() => pin.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(putIssueState).toHaveBeenCalledTimes(1));
    const landing = await screen.findByRole("link", { name: "Back to inbox" });
    await afterFrameAndTasks();
    expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
  } finally {
    view.unmount();
    stopFocusFixup();
    putIssueState.mockRestore();
    restore();
  }
});

test("a refused read takes the issue's name off the tab until a read succeeds, and a read with no answer keeps it", async () => {
  const restore = stubIssuePage(issue);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage("/issues/CORE-1/conversation", undefined, undefined, queryClient);
  const readAgain = () =>
    act(() => queryClient.refetchQueries({ queryKey: issueQuery("CORE-1").queryKey }));

  try {
    await waitFor(() => expect(document.title).toBe("CORE-1 · Review the spec · Dispatch"));

    getIssue.mockRejectedValue(new ApiError(403, { error: "not yours" }));
    await readAgain();
    expect(document.title).toBe("Dispatch");

    getIssue.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("Dispatch");

    getIssue.mockResolvedValue(issue);
    await readAgain();
    expect(document.title).toBe("CORE-1 · Review the spec · Dispatch");

    getIssue.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("CORE-1 · Review the spec · Dispatch");
  } finally {
    view.unmount();
    queryClient.clear();
    getIssue.mockRestore();
    restore();
  }
});

test("the issue page goes when Dispatch refuses the issue's whole read and the page's own gets no answer", async () => {
  const restore = stubIssuePage(issue);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage("/issues/CORE-1/conversation", undefined, undefined, queryClient);
  const drawn = () => screen.queryByRole("heading", { name: "Review the spec" }) !== null;
  try {
    await waitFor(() => expect(drawn()).toBe(true));
    await act(() => queryClient.fetchQuery(issueQuery("CORE-1", true)));

    getIssue.mockImplementation(async (_key, query) => {
      throw query?.versions === undefined
        ? new ApiError(404, { error: "Issue not found" })
        : noAnswer();
    });
    await act(() =>
      queryClient.fetchQuery({ ...issueQuery("CORE-1", true), staleTime: 0 }).catch(() => undefined)
    );
    await act(() => queryClient.refetchQueries({ queryKey: issueQuery("CORE-1").queryKey }));
    expect(drawn()).toBe(false);
  } finally {
    view.unmount();
    queryClient.clear();
    getIssue.mockRestore();
    restore();
  }
});

test.each([
  ["answers", async () => issue, "Conversation"],
  ["is refused with a 403", () => Promise.reject(refusal()), "Back to inbox"],
  [
    "is refused with a 404",
    () => Promise.reject(new ApiError(404, { error: "Issue not found" })),
    "Back to inbox",
  ],
] as const)(
  "Retry of an issue that could not be loaded is held with no network, reads once when it is back, and leaves the focus on a control when that read %s",
  async (_ending, answer, landing) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const restoreBoxes = layPageFootBelowWindow();
    const restore = stubIssuePage(issue);
    const getIssue = spyOn(api, "getIssue").mockRejectedValue(noAnswer());
    const queryClient = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    renderIssuePage("/issues/CORE-1/conversation", undefined, undefined, queryClient);
    try {
      const retry = await screen.findByRole("button", { name: "Retry" });
      const before = getIssue.mock.calls.length;
      getIssue.mockImplementation(answer);
      act(() => onlineManager.setOnline(false));
      act(() => retry.focus());
      for (const _press of [1, 2]) {
        await user.keyboard("{Enter}");
        await afterFrameAndTasks();
        expect(focusedName(retry, "Retry")).toBe("Retry");
        expect(heldNotDisabled(retry as HTMLButtonElement, "Retry")).toBe(true);
        expect(retry).toHaveTextContent("Retrying…");
      }
      expect(getIssue.mock.calls.length).toBe(before);

      await act(async () => onlineManager.setOnline(true));
      await waitFor(() => expect(getIssue.mock.calls.length).toBe(before + 1));
      await waitFor(() => expect(screen.queryByText("Retrying…")).toBeNull());
      await afterFrameAndTasks();
      expect(focusedWords()).toBe(landing);
    } finally {
      onlineManager.setOnline(true);
      cleanup();
      queryClient.clear();
      restoreBoxes();
      stopFocusFixup();
      getIssue.mockRestore();
      restore();
    }
  }
);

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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
    ...issue.artifacts[0],
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Primary",
    version: 1,
    unsettled: false,
    token: "sha256:primary",
  });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockRejectedValue(
    new ApiError(404, { error: "missing version" })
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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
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
    const openStatus = await findStatusTrigger();
    await user.click(openStatus);
    expect(rows(within(panelOf(openStatus)).getByRole("listbox"))).not.toContain("Done");
    await user.keyboard("{Escape}");
    expect(statusList()).toBeNull();

    await user.click(screen.getByRole("button", { name: "Close issue" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "done" }, keyedAttempt)
    );
    const close = screen.getByRole<HTMLButtonElement>("button", { name: "Closing issue…" });
    expect(heldNotDisabled(close, "Close issue")).toBe(true);
    const closes = patchIssue.mock.calls.length;
    await user.click(close);
    expect(patchIssue.mock.calls.length).toBe(closes);
    await act(async () => {
      closeSave.resolve({ ...issue, closed_at: "2026-09-12T10:00:00Z", status: "done" });
      await closeSave.promise;
    });

    expect(await screen.findByText("This issue is closed.")).toBeTruthy();
    const closedStatus = statusTrigger() as HTMLButtonElement;
    expect(heldNotDisabled(closedStatus, "Status")).toBe(true);
    expect(closedStatus).toHaveAccessibleName("Status Done");

    await user.click(screen.getByRole("button", { name: "Reopen issue" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
    );
    const reopen = screen.getByRole<HTMLButtonElement>("button", { name: "Reopening issue…" });
    expect(heldNotDisabled(reopen, "Reopen issue")).toBe(true);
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

function statusTrigger(): HTMLElement {
  return within(screen.getByTestId("issue-state-actions")).getByRole("button", {
    name: pickNamed("Status"),
  });
}

async function findStatusTrigger(): Promise<HTMLElement> {
  return within(await screen.findByTestId("issue-state-actions")).findByRole("button", {
    name: pickNamed("Status"),
  });
}

function statusList(): HTMLElement | null {
  return screen.queryByRole("listbox", { name: "Status options" });
}

const statusKey = () =>
  appKeymap.describe().find((entry) => entry.scope === "issue" && entry.id === "status");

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

test.each([
  { state: "held", closed: false },
  { state: "closed", closed: true },
])("Escape takes focus out of the $state Status select", async ({ closed }) => {
  const user = userEvent.setup();
  const restore = stubIssuePage(
    closed ? { ...issue, closed_at: "2026-09-12T10:00:00Z", status: "done" } : issue
  );
  const save = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(save.promise);
  const view = renderIssuePage("/issues/CORE-1/conversation");

  try {
    const status = (await findStatusTrigger()) as HTMLButtonElement;
    act(() => status.focus());
    if (!closed) {
      await pickIn(user, statusTrigger, "In progress");
      await waitFor(() =>
        expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "in_progress" }, keyedAttempt)
      );
    }
    expect(heldNotDisabled(status, "Status")).toBe(true);
    expect(status).toHaveFocus();

    await user.keyboard("{Escape}");

    expect(document.body).toHaveFocus();
  } finally {
    await act(async () => save.resolve({ ...issue, status: "in_progress" }));
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("IssuePage reports a failed issue read on an item deep link instead of loading forever", async () => {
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

test("the issue page at a comment's address keeps the focus, and itself, when the comment's later read gets no answer, and goes when it is refused", async () => {
  const stopFocusFixup = emulateChromiumFocusFixup();
  const restore = stubIssuePage(issue);
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: { ...itemComment, anchor: null },
    replies: [],
  });
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderIssuePage(
    `/issues/CORE-1/comments/${itemComment.id}`,
    undefined,
    undefined,
    queryClient
  );
  const readAgain = async (ending: ApiError) => {
    getComment.mockRejectedValue(ending);
    await act(() => queryClient.refetchQueries({ queryKey: ["comment", itemComment.id] }));
    await afterFrameAndTasks();
  };
  try {
    const pin = await screen.findByRole("button", { name: "Pin issue" });
    act(() => pin.focus());
    await readAgain(noAnswer());
    expectKept("this issue", pin, "Pin");

    await readAgain(new ApiError(404, { error: "Comment not found" }));
    expect(pin).not.toBeInTheDocument();
    await readAgain(noAnswer());
    expect(screen.queryByRole("button", { name: "Pin issue" })).toBeNull();
  } finally {
    view.unmount();
    queryClient.clear();
    stopFocusFixup();
    getComment.mockRestore();
    restore();
  }
});

for (const [failure, error, stays] of [
  ["with no answer", new TypeError("Failed to fetch"), true],
  ["with 502", new ApiError(502, { code: "BAD_GATEWAY", error: "no server" }), true],
  ["with 403", new ApiError(403, { code: "FORBIDDEN", error: "not yours" }), false],
  ["with 404", new ApiError(404, { code: "NOT_FOUND", error: "no such issue" }), false],
] as const) {
  test(`a later read of the issue that fails ${failure} ${stays ? "leaves the page as it stands" : "takes the page away"}`, async () => {
    const restore = stubIssuePage(issue);
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const view = renderIssuePage("/issues/CORE-1", undefined, undefined, queryClient);
    const { queryKey } = issueQuery("CORE-1");
    try {
      const tabs = await screen.findByRole("tablist", { name: "Issue detail" });
      api.getIssue = async () => {
        throw error;
      };
      await act(() => queryClient.invalidateQueries({ exact: true, queryKey }));
      await waitFor(() => expect(queryClient.getQueryState(queryKey)?.status).toBe("error"));
      await afterFrameAndTasks();
      expect(tabs.isConnected).toBe(stays);
      expect(screen.queryByText(/^(?:Couldn't load this issue|Issue not found)$/u) === null).toBe(
        stays
      );
    } finally {
      view.unmount();
      restore();
    }
  });
}

const WHOLE_ID = "4c9f3e12-1111-4222-8333-444444444444";
const OTHER_ID = "4c9f3e12-5555-4666-8777-888888888888";
const SHORT_ID = "4c9f3e12";

const shortIdComment = { ...itemComment, anchor: null, id: WHOLE_ID };

const readAsk: AskRead = {
  answers: [],
  ask: openIssueAsk,
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

const ITEM_ADDRESSES = [
  ["ask", "asks/ask-open", () => spyOn(api, "getAsk"), readAsk, "Conversation"],
  [
    "comment",
    `comments/${WHOLE_ID}`,
    () => spyOn(api, "getComment"),
    { comment: shortIdComment, replies: [] },
    "Conversation",
  ],
  [
    "message",
    "messages/message-1",
    () => spyOn(api, "getComment"),
    { comment: { ...shortIdComment, id: "message-1" }, replies: [] },
    "Conversation",
  ],
  [
    "comment by a short id",
    `comments/${SHORT_ID}`,
    () => spyOn(api, "getReferences"),
    {
      edges: [],
      node: graphNode({
        id: WHOLE_ID,
        kind: "comment",
        ref: `dispatch://CORE-1/comment/${WHOLE_ID}`,
      }),
    },
    "MAIN",
  ],
] as const;

for (const answers of [true, false]) {
  for (const [kind, address, spy, answer, landing] of ITEM_ADDRESSES) {
    test(`at the address of one ${kind}, Retry of a read with no answer stays, held, while it reads again, and hands the focus on once Dispatch ${answers ? "answers" : "says that there is no such item"}`, async () => {
      const stopFocusFixup = emulateChromiumFocusFixup();
      const restoreBoxes = layPageFootBelowWindow();
      const restore = stubIssuePage(issue);
      const comment = spyOn(api, "getComment").mockResolvedValue({
        comment: shortIdComment,
        replies: [],
      });
      const read = spy().mockRejectedValue(noAnswer());
      const queryClient = new DispatchQueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      });
      renderIssuePage(`/issues/CORE-1/${address}`, undefined, undefined, queryClient);
      try {
        const retry = await screen.findByRole("button", { name: "Retry" });
        const again = Promise.withResolvers<never>();
        read.mockReturnValue(again.promise);
        const before = read.mock.calls.length;
        await pressHeld(userEvent.setup(), retry, {
          name: "Retry",
          sent: () => read.mock.calls.length - before,
        });
        expect(retry).toHaveTextContent("Retrying…");

        await act(async () => {
          if (answers) again.resolve(answer as never);
          else again.reject(new ApiError(404, { error: "no such item" }));
        });
        await waitFor(() => expect(retry).not.toBeInTheDocument());
        if (answers) await screen.findByRole("tab", { name: /Conversation/, selected: true });
        await afterFrameAndTasks();
        expect(focusedWords()).toBe(answers ? landing : "Back to CORE-1");
      } finally {
        cleanup();
        queryClient.clear();
        restoreBoxes();
        stopFocusFixup();
        read.mockRestore();
        comment.mockRestore();
        restore();
      }
    });
  }
}

function GoBack(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      Go back
    </button>
  );
}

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
    expect(getReferences).toHaveBeenCalledWith(`dispatch://CORE-1/comment/${SHORT_ID}`, {
      view: "node",
    });
    await waitFor(() => expect(getComment.mock.calls).toEqual([[WHOLE_ID]]));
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

test("IssuePage lists a deleted match as deleted and marks an edited one", async () => {
  const restore = stubIssuePage(issue);
  const thirdId = "4c9f3e12-9999-4aaa-8bbb-cccccccccccc";
  const getReferences = spyOn(api, "getReferences").mockRejectedValue(
    new ApiError(409, {
      candidates: [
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

const GONE_ID = "00000000-0000-0000-0000-000000000000";

test("an item's id as ?comment= or ?ask= on a tab lands where the item's own address lands: its row of the tree, its thread, its own address, or the document that draws it", async () => {
  const restore = stubIssuePage(issue);
  const getInbox = answerThreadsTab();
  answerTree([treeNode({ id: IDS.post, kind: "comment", text: "An invented post." })]);
  const placed = { ...itemComment, anchor: null, id: IDS.post };
  const anchoredAsk: Ask = { ...openIssueAsk, anchor: itemComment.anchor, id: "ask-anchored" };
  const getComment = spyOn(api, "getComment").mockImplementation(async (id) => ({
    comment: id === itemComment.id ? itemComment : placed,
    replies: [],
  }));
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id) => ({
    ...ASK_READ,
    ask: id === anchoredAsk.id ? anchoredAsk : openIssueAsk,
  }));
  try {
    for (const [from, lands, what, kept] of [
      [
        `/issues/CORE-1/spec?conversation=tree&comment=${IDS.post}`,
        treeRowPath("CORE-1", `comment/${IDS.post}`),
        "a comment the tree holds, under Spec",
        false,
      ],
      [
        `/issues/CORE-1/decisions?conversation=tree&ask=${openIssueAsk.id}`,
        `/issues/CORE-1/threads/${openIssueAsk.id}?conversation=tree`,
        "a question outside the tree, under Decisions",
        false,
      ],
      [
        `/issues/CORE-1/decisions?comment=${IDS.post}`,
        `/issues/CORE-1/comments/${IDS.post}`,
        "a comment under Decisions, on a page that draws no tree",
        false,
      ],
      [
        `/issues/CORE-1/decisions?conversation=tree&ask=${anchoredAsk.id}`,
        `/issues/CORE-1/spec?ask=${anchoredAsk.id}`,
        "a question of the spec, under Decisions",
        true,
      ],
      [
        `/issues/CORE-1/spec?conversation=tree&comment=${itemComment.id}`,
        `/issues/CORE-1/spec?conversation=tree&comment=${itemComment.id}`,
        "a comment of the spec, under Spec",
        true,
      ],
    ] as const) {
      getComment.mockClear();
      getAsk.mockClear();
      const view = renderIssuePage(from);
      const route = () => screen.getByTestId("current-route").textContent;
      try {
        await waitFor(() => expect(route(), `${what} lands at its place`).toBe(lands));
        await waitFor(() =>
          expect(
            getComment.mock.calls.length + getAsk.mock.calls.length,
            `${what} reads the item`
          ).toBeGreaterThan(0)
        );
        if (kept) {
          const reads = [...getComment.mock.results, ...getAsk.mock.results];
          await act(async () => void (await Promise.all(reads.map(({ value }) => value))));
          await afterFrameAndTasks();
          expect(route(), `${what} moves on from the document that draws it`).toBe(lands);
        }
      } finally {
        view.unmount();
      }
    }
  } finally {
    getAsk.mockRestore();
    getComment.mockRestore();
    getInbox.mockRestore();
    restore();
  }
});

test("an id the issue holds none of, as ?comment= under Spec, draws Comment not found in the Spec panel's place under the issue's header once its read answers, and moves no focus and scrolls nothing", async () => {
  const restore = stubIssuePage(issue);
  try {
    for (const [what, moveFocus] of [
      ["a control the reader focused", (control: HTMLElement) => control.focus()],
      [
        "the focus lost to the page's body",
        (control: HTMLElement) => {
          control.focus();
          control.blur();
        },
      ],
    ] as const) {
      const read = Promise.withResolvers<never>();
      read.promise.catch(() => undefined);
      const getComment = spyOn(api, "getComment").mockImplementation(() => read.promise);
      const view = renderIssuePage(`/issues/CORE-1/spec?comment=${GONE_ID}`);
      const scrolls: string[] = [];
      let unwatch: (() => void) | undefined;
      try {
        await findView("Spec");
        const control = await screen.findByRole("button", { name: "Edit title" });
        moveFocus(control);
        const focused = document.activeElement;
        unwatch = watchScrolls(({ how }) => scrolls.push(how));
        await act(async () => read.reject(new ApiError(404, { code: "NOT_FOUND", error: "gone" })));
        expect(
          await within(viewPanel("Spec")).findByRole("heading", { name: "Comment not found" }),
          `the gone comment's address under Spec, after ${what}, says nothing of it`
        ).not.toBeNull();
        expect(getComment).toHaveBeenCalledWith(GONE_ID);
        expect(screen.getByRole("tab", { name: "Spec", selected: true })).not.toBeNull();
        expect(screen.getByRole("button", { name: "Edit title" })).toBe(control);
        expect(document.activeElement, `the absent line moved ${what}`).toBe(focused);
        expect(scrolls, `the absent line scrolled after ${what}`).toEqual([]);
        expect(screen.getByTestId("current-route").textContent).toBe(
          `/issues/CORE-1/spec?comment=${GONE_ID}`
        );
      } finally {
        unwatch?.();
        view.unmount();
        getComment.mockRestore();
      }
    }
  } finally {
    restore();
  }
});

test("Comment not found under a tab keeps the issue's name in the browser's title, and is a heading below the issue's own", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const getComment = spyOn(api, "getComment").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "gone" })
  );
  const view = renderIssuePage(`/issues/CORE-1/spec?comment=${GONE_ID}`);
  const named = `CORE-1 · ${issue.title} · Dispatch`;
  try {
    await findView("Spec");
    await within(viewPanel("Spec")).findByRole("heading", {
      level: 2,
      name: "Comment not found",
    });
    expect(document.title, "the gone comment took the issue's title").toBe(named);
    await user.click(screen.getByRole("tab", { name: "Decisions" }));
    await screen.findByRole("tab", { name: "Decisions", selected: true });
    expect(screen.queryByRole("heading", { name: "Comment not found" })).toBeNull();
    expect(document.title).toBe(named);
  } finally {
    view.unmount();
    getComment.mockRestore();
    restore();
  }
});

test("a comment whose read the service refuses leaves each tab drawn and says so at the foot of the window, with Retry", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const getInbox = answerThreadsTab();
  const getComment = spyOn(api, "getComment");
  try {
    for (const [tab, name] of [
      ["spec", "Spec"],
      ["plan", "Plan"],
      ["verification", "Verification"],
      ["decisions", "Decisions"],
    ] as const) {
      const own = renderIssuePage(`/issues/CORE-1/${tab}`);
      await findView(name);
      await waitFor(() => expect(viewPanel(name).textContent).not.toBe(""));
      const drawn = viewPanel(name).textContent;
      own.unmount();
      getComment.mockReset();
      getComment.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "no answer" }));
      const view = renderIssuePage(`/issues/CORE-1/${tab}?comment=${IDS.post}`);
      try {
        await findView(name);
        const line = await screen.findByText("Couldn't load this comment.");
        await waitFor(() => expect(viewPanel(name).textContent).toBe(drawn ?? ""));
        expect(viewPanel(name).contains(line), `${name} holds the line in its flow`).toBe(false);
        const notice = line.closest<HTMLElement>("[data-foot-notice]");
        if (notice === null) throw new Error(`${name}: the line stands in no notice`);
        const read = getComment.mock.calls.length;
        await user.click(within(notice).getByRole("button", { name: "Retry" }));
        await waitFor(() => expect(getComment.mock.calls.length).toBe(read + 1));
      } finally {
        view.unmount();
      }
    }
  } finally {
    getComment.mockRestore();
    getInbox.mockRestore();
    restore();
  }
});

function PressFocus(): ReactNode {
  const main = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    main.current = document.querySelector("main");
  });
  useFocusAfterPress(main);
  return null;
}

test.each([
  ["Dismiss", "Enter"],
  ["Dismiss", "a click"],
  ["Retry with an answer", "Enter"],
  ["Retry with none, then with an answer", "Enter"],
] as const)(
  "%s by %s on the line of a failed read gives the focus to the nearest control before the line",
  async (press, by) => {
    const user = userEvent.setup();
    const restore = stubIssuePage(issue);
    const getInbox = answerThreadsTab();
    answerTree([treeNode({ id: IDS.post, kind: "comment", text: "An invented post." })]);
    const unanswered = new ApiError(503, { code: "UNAVAILABLE", error: "no answer" });
    const getComment = spyOn(api, "getComment").mockRejectedValue(unanswered);
    const queryClient = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const view = renderIssuePage(
      `/issues/CORE-1/spec?comment=${IDS.post}`,
      undefined,
      undefined,
      queryClient
    );
    const shell = render(
      <MemoryRouter>
        <PressFocus />
      </MemoryRouter>
    );
    const line = () => screen.queryByText("Couldn't load this comment.");
    const readAgain = async (ending: "an answer" | "none") => {
      const read = Promise.withResolvers<CommentRead>();
      getComment.mockReturnValueOnce(read.promise);
      await user.keyboard("{Enter}");
      expect(screen.getByRole("button", { name: RETRYING })).toHaveFocus();
      await act(async () => {
        if (ending === "none") read.reject(unanswered);
        else {
          read.resolve({
            comment: { ...itemComment, anchor: null, id: IDS.post },
            replies: [],
          });
        }
        await afterFrameAndTasks();
      });
    };
    try {
      await waitFor(() => expect(line()).not.toBeNull());
      const name = press === "Dismiss" ? "Dismiss" : "Retry";
      const control = screen.getByRole("button", { name });
      if (by === "a click") await user.click(control);
      else {
        act(() => control.focus());
        if (press === "Dismiss") await user.keyboard("{Enter}");
      }
      if (press === "Retry with none, then with an answer") {
        await readAgain("none");
        expect(control).toHaveFocus();
      }
      if (press !== "Dismiss") await readAgain("an answer");
      await waitFor(() => expect(line()).toBeNull());
      await act(afterFrameAndTasks);
      expect(screen.getByRole("button", { name: "Referenced by" })).toHaveFocus();
    } finally {
      shell.unmount();
      view.unmount();
      queryClient.clear();
      getComment.mockRestore();
      getInbox.mockRestore();
      restore();
    }
  }
);

test("the line of a failed read stands clear of the notice of a new version, and Dismiss takes it away", async () => {
  const user = userEvent.setup();
  const restore = stubIssuePage(issue);
  const getInbox = answerThreadsTab();
  const getComment = spyOn(api, "getComment").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "no answer" })
  );
  const measured = Element.prototype.getBoundingClientRect;
  const places = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.hasAttribute("data-foot-notice")
      ? new DOMRect(16, window.innerHeight - 66, 448, 50)
      : measured.call(this);
  });
  Object.defineProperty(document, "elementsFromPoint", { configurable: true, value: () => [] });
  const announced = render(
    <FootNotice aria-label="A new version is available" className="" layer="banner" role="status" />
  );
  const view = renderIssuePage(`/issues/CORE-1/spec?comment=${IDS.post}`);
  try {
    const line = await screen.findByText("Couldn't load this comment.");
    const notice = line.closest<HTMLElement>("[data-foot-notice]");
    if (notice === null) throw new Error("the line stands in no notice");
    const liftOf = (element: HTMLElement) =>
      Number.parseFloat(element.style.getPropertyValue(LAYER_INSET) || "0");
    const version = screen.getByRole("status", { name: "A new version is available" });
    expect(
      Math.abs(liftOf(notice) - liftOf(version)),
      "the two notices lie on each other"
    ).toBeGreaterThanOrEqual(50);
    await user.click(within(notice).getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByText("Couldn't load this comment.")).toBeNull();
    expect(version.isConnected).toBe(true);
  } finally {
    view.unmount();
    announced.unmount();
    Reflect.deleteProperty(document, "elementsFromPoint");
    places.mockRestore();
    getComment.mockRestore();
    getInbox.mockRestore();
    restore();
  }
});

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
    scrolled = 700;
    await user.click(screen.getByRole("tab", { name: "Children" }));
    await screen.findByRole("tab", { name: "Children", selected: true });
    scrolled = 0;

    await user.click(screen.getByRole("tab", { name: "Activity" }));

    await waitFor(() => expect(window.scrollY).toBe(700));
    expect(thePageLeftItThere(null)).toBe(true);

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

test.each([
  [
    "gets no answer",
    noAnswer,
    "single chip",
    undefined,
    "Could not refresh this document, so it may have a newer version. You can review it once it refreshes.",
  ],
  [
    "is refused",
    refusal,
    "approval steps",
    [
      ...unwrittenSteps,
      {
        approval: { carries_version: null, latest_version: 1, state: "awaiting" },
        artifact_id: issue.primary_artifact_id,
        step: "spec",
      },
    ] as ApprovalGateLine[],
    "This document can no longer be read. You can review it once it can be read again.",
  ],
] as const)(
  "while the Spec is compared with its current text, a read of that text that %s holds Approve and Request changes of the header's %s, until the comparison is closed",
  async (_ending, error, _place, approval_gate, why) => {
    const user = userEvent.setup();
    const spec = {
      ...issue.artifacts[0],
      approval: { carries_version: null, latest_version: 1, state: "awaiting" as const },
    };
    const restore = stubIssuePage({
      ...issue,
      ...(approval_gate === undefined ? {} : { approval_gate }),
      artifacts: [spec],
    });
    const current = Promise.withResolvers<ArtifactText>();
    const getArtifactText = spyOn(api, "getArtifactText").mockReturnValue(current.promise);
    const mocks = [
      getArtifactText,
      spyOn(api, "getArtifactWithVersions").mockResolvedValue(spec),
      spyOn(api, "getArtifactVersion").mockResolvedValue({
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-09-09T00:00:00Z",
        markdown: "# Primary v1",
        named: false,
        number: 1,
        summary: null,
      }),
    ];
    const review = answerArtifactReviews().mockImplementation(() => new Promise<never>(() => {}));
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const view = renderIssuePage("/issues/CORE-1/artifacts/spec?v=1", undefined, undefined, client);
    try {
      const actions = within(await screen.findByTestId("issue-state-actions"));
      const buttons = () =>
        ["Approve", "Request changes"].map((name) => actions.getByRole("button", { name }));
      const expectOffered = () => {
        for (const each of buttons()) expect(each).not.toHaveAttribute("aria-disabled");
      };
      await user.click(await screen.findByRole("button", { name: "Diff vs current" }));
      expect(screen.getByText("Loading version…")).toBeTruthy();
      expectOffered();
      await act(async () =>
        current.resolve({
          markdown: "# Primary",
          token: "sha256:primary",
          unsettled: false,
          version: 1,
        })
      );
      await screen.findByTestId("change-view");
      expectOffered();

      getArtifactText.mockRejectedValue(error());
      await act(() => client.refetchQueries({ queryKey: ["artifact", spec.id, "text"] }));
      for (const each of buttons()) {
        expect(each).toHaveAttribute("aria-disabled", "true");
        expect(each).toHaveAccessibleDescription(why);
        await user.click(each);
      }
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(review).not.toHaveBeenCalled();

      await user.click(screen.getByRole("button", { name: "Show version" }));
      expectOffered();
    } finally {
      view.unmount();
      client.clear();
      review.mockRestore();
      for (const mock of mocks) mock.mockRestore();
      restore();
    }
  }
);
