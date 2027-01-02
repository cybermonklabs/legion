import { beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type {
  ApprovalGateLine,
  ArtifactReview,
  Ask,
  IssueCoverage,
  IssueDetails,
  StatusChangeAnswer,
  Subscriber,
  UserIssueState,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event has no form for the events the title's and the actions group's cases send: a blur of the window and its focus as the reader comes back.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useRef } from "react";
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom";
import { issueCheckIn } from "../../__tests__/check-in-fixture";
import { COMPOSITION_MARKS } from "../../__tests__/composition-marks";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import {
  COMPOSING,
  KEY_CODE_229,
  pressAsInputMethod,
  pressInputMethodKey,
} from "../../__tests__/input-method-keys";
import { openChoices, pickIn } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { pickNamed, rows } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import {
  artifactRecordHandler,
  decisionsAndReadMarkHandlers,
} from "../../__tests__/proof-document";
import { answerArtifactReviews, answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError, type SubscriberList } from "../../api/client";
import { issueQuery, userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap, useKeymapScope } from "../../hooks/keymap";
import * as waitingItems from "../dashboard/useWaitingItems";
import {
  answerStatusChanges,
  fixtureAnswer,
  fixtureRefusal,
} from "../issue/parent-status/status-change-fixtures";
import { useDetailsFocusKeeper } from "../margin/details-focus-keeper";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssuePath } from "../refs/page-routes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { ACTION_WORDS } from "./approval-chip-box";
import { emptyDetailsReads } from "./details-reads-fixture";
import { PIN_CONTROL } from "./HeaderActs";
import { SCROLLED_TITLE_ATTRIBUTE } from "./IssueIdentityRow";
import {
  DETAILS_ATTRIBUTE,
  FilledMarginSlot,
  type MarginDrawer,
  MarginSlotProvider,
  useMarginSlotFill,
} from "./margin-slot";
import { ANSWER_LINES, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { PULL_REQUEST_STATE_WORDS } from "./page-words-n";
import { FollowingReaderActsProvider } from "./reader-acts";
import { DetailsSlot } from "./slots/details";
import { HeaderSlot } from "./slots/header";
import { renderAtBrowserEntry } from "./slots/stage-fixtures";
import { titleWrittenElsewhere } from "./title-elsewhere-fixture";
import { IssueWritesProvider } from "./useIssueHeaderWrites";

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
  due_date: null,
  status: "todo",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  rank: "U",
  title: "Review the spec",
  updated_at: "2026-09-09T00:00:00Z",
  verification_artifact_id: "",
} satisfies IssueDetails;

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
  waiting_on_person: "alice",
  urgency: "med",
};

function approvalAsk(): NonNullable<IssueDetails["open_asks"]>[number] {
  return {
    ...openIssueAsk,
    artifact_id: issue.artifacts[0]?.id ?? null,
    id: "ask-approval",
    kind: "approval",
    last_reply: null,
    question: "Approve the spec?",
  };
}

let stubbedIssue: IssueDetails = issue;

function stubHeader(
  nextIssue: IssueDetails,
  state: UserIssueState = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 }
): () => void {
  const originalGetIssue = api.getIssue;
  const originalGetMyState = api.getMyState;
  const originalListComments = api.listComments;
  const originalListProjects = api.listProjects;
  stubbedIssue = nextIssue;
  api.getIssue = async () => nextIssue;
  api.getMyState = async () => ({ "CORE-1": state });
  api.listComments = async () => [];
  api.listProjects = async () => [];
  return () => {
    api.getIssue = originalGetIssue;
    api.getMyState = originalGetMyState;
    api.listComments = originalListComments;
    api.listProjects = originalListProjects;
    stubbedIssue = issue;
  };
}

function answerHeaderReads(): void {
  answerRequests(
    http.get("/api/v1/issues/:key/coverage", ({ params }) =>
      Response.json({
        gaps: [],
        has_plan: false,
        issue: String(params.key),
        requirements: [],
        spec_artifact_id: "",
      } satisfies IssueCoverage)
    ),
    http.get("/api/v1/issues/:key/asks", () =>
      Response.json((stubbedIssue.open_asks ?? []).filter((ask) => ask.state === "open"))
    ),
    artifactRecordHandler((id) => (stubbedIssue.artifacts ?? []).find((each) => each.id === id)),
    ...decisionsAndReadMarkHandlers()
  );
}

beforeEach(answerHeaderReads);

function HeaderAlone(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const read = useQuery(issueQuery(route?.key));
  if (route === undefined || read.data === undefined) return null;
  return (
    <IssueWritesProvider issue={read.data}>
      <HeaderSlot issue={read.data} route={route} />
    </IssueWritesProvider>
  );
}

function headerClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

function IssueScope(): null {
  useKeymapScope("issue");
  return null;
}

function headerTree(path: string, queryClient: QueryClient, inMain?: ReactNode): ReactNode {
  const routes = (
    <Routes>
      <Route path="/issues/:key/*" element={<HeaderAlone />} />
    </Routes>
  );
  return (
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssueScope />
          {inMain === undefined ? (
            routes
          ) : (
            <main>
              {routes}
              {inMain}
            </main>
          )}
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function renderHeader(path = "/issues/CORE-1", queryClient = headerClient(), inMain?: ReactNode) {
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  return render(headerTree(path, queryClient, inMain));
}

function renderHeaderAtBrowserEntry(path: string, queryClient: QueryClient) {
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  return renderAtBrowserEntry(
    path,
    <QueryClientProvider client={queryClient}>
      <KeymapProvider>
        <IssueScope />
        <HeaderAlone />
      </KeymapProvider>
    </QueryClientProvider>
  );
}

const OPEN_DETAILS: MarginDrawer = {
  closedByReader: () => false,
  open: true,
  setOpen: () => undefined,
  setPage: () => undefined,
};

function PageAlone(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const read = useQuery(issueQuery(route?.key));
  if (route === undefined || read.data === undefined) return null;
  return (
    <IssueWritesProvider issue={read.data}>
      <HeaderSlot issue={read.data} route={route} />
      <DetailsSlot issue={read.data} route={route} />
    </IssueWritesProvider>
  );
}

function DetailsDrawer(): ReactNode {
  const box = useRef<HTMLElement>(null);
  useDetailsFocusKeeper(box, true);
  return (
    <aside aria-label="Details" ref={box} {...{ [DETAILS_ATTRIBUTE]: "" }}>
      <FilledMarginSlot fill={useMarginSlotFill()}>{null}</FilledMarginSlot>
    </aside>
  );
}

function pageClient(): QueryClient {
  return new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

function renderPage(
  path = "/issues/CORE-1",
  queryClient = pageClient(),
  projects: typeof api.listProjects = async () => []
) {
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const reads = emptyDetailsReads();
  reads.pinReads.asks.mockImplementation(async () =>
    (stubbedIssue.open_asks ?? []).filter((ask) => ask.state === "open")
  );
  const listProjects = spyOn(api, "listProjects").mockImplementation(projects);
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssueScope />
          <MarginProvider>
            <MarginSlotProvider drawer={OPEN_DETAILS} drawsSlot>
              <FollowingReaderActsProvider>
                <Routes>
                  <Route path="/issues/:key/*" element={<PageAlone />} />
                </Routes>
              </FollowingReaderActsProvider>
              <DetailsDrawer />
            </MarginSlotProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    listProjects,
    unmount: () => {
      view.unmount();
      listProjects.mockRestore();
      reads.restore();
    },
  };
}

async function reviewGroup(): Promise<HTMLElement> {
  return screen.findByTestId("issue-review");
}

async function openIssueActions(): Promise<void> {
  const user = userEvent.setup();
  const control = await screen.findByRole("button", { name: "Issue actions" });
  if (control.getAttribute("aria-expanded") !== "true") {
    await user.click(control);
  }
}

const STATUS = { name: /^Status / } as const;

test("the header follows issue and user-state cache updates after a preset-only address change", async () => {
  const restore = stubHeader(issue);
  const queryClient = headerClient();
  const view = renderHeaderAtBrowserEntry("/issues/CORE-1/plan", queryClient);
  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(screen.getByRole("button", { name: CONTROL_LABELS.pin_issue })).not.toHaveAttribute(
      "aria-pressed"
    );

    view.follow("/issues/CORE-1/spec");
    act(() => {
      queryClient.setQueryData(issueQuery(issue.key).queryKey, {
        ...issue,
        primary_artifact_id: "",
        title: "Review the updated spec",
      });
    });
    await screen.findByRole("heading", { level: 1, name: "Review the updated spec" });
    expect(screen.getByRole("button", { name: CONTROL_LABELS.pin_issue })).toBeInTheDocument();
    act(() => {
      queryClient.setQueryData(userStateQuery().queryKey, {
        [issue.key]: { dismissed: [], last_read_seq: 0, pinned: true, seq: 1 },
      });
    });
    expect(
      await screen.findByRole("button", { name: CONTROL_LABELS.unpin_issue })
    ).not.toHaveAttribute("aria-pressed");
  } finally {
    view.unmount();
    restore();
  }
});

test("Review follows an issue cache update that drops the primary document, and its Not requested goes", async () => {
  const restore = stubHeader(issue);
  const queryClient = pageClient();
  const view = renderPage("/issues/CORE-1/spec", queryClient);
  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    expect(
      await within(await reviewGroup()).findByText(CONTROL_LABELS.not_requested)
    ).toBeInTheDocument();
    act(() => {
      queryClient.setQueryData(issueQuery(issue.key).queryKey, {
        ...issue,
        primary_artifact_id: "",
        title: "Review the updated spec",
      });
    });
    await screen.findByRole("heading", { level: 1, name: "Review the updated spec" });
    await waitFor(() =>
      expect(screen.queryByText(CONTROL_LABELS.not_requested)).not.toBeInTheDocument()
    );
  } finally {
    view.unmount();
    restore();
  }
});

test("the header updates whose turn when a human clarification is latest", async () => {
  const waitingIssue = {
    ...issue,
    open_asks: [{ ...openIssueAsk, last_reply: null, waiting_on: "human" as const }],
  };
  const restore = stubHeader(waitingIssue);
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    expect((await screen.findByTestId("issue-whose-turn")).textContent).toBe("Waiting on you · 1");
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
      queryClient.setQueryData(
        ["asks", "CORE-1", "open"],
        queryClient.getQueryData<IssueDetails>(["issue", "CORE-1"])?.open_asks
      );
    });
    await waitFor(() =>
      expect(screen.getByTestId("issue-whose-turn").textContent).toBe("Waiting on agents · 1")
    );
  } finally {
    view.unmount();
    restore();
  }
});

test("the header hides whose turn when the server sent open asks without waiting_on", async () => {
  const restore = stubHeader({
    ...issue,
    open_asks: [{ ...openIssueAsk, last_reply: null, waiting_on: undefined }],
  });
  const view = renderHeader("/issues/CORE-1");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    expect(screen.queryByText(/^Waiting on (you|agents)/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

function Address(): ReactNode {
  const { key, pathname } = useLocation();
  return (
    <output aria-label="address" data-entry={key}>
      {pathname}
    </output>
  );
}

function Back(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      back
    </button>
  );
}

function stubThreadAndStaleApproval(): () => void {
  const restore = stubHeader({
    ...issue,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: {
          at: "2026-09-10T00:00:00Z",
          by: { id: "alice", kind: "user" as const },
          carries_version: null,
          latest_version: 3,
          state: "stale",
          version: 2,
        },
      },
    ],
  });
  answerRequests(
    http.get("/api/v1/me/replies", () =>
      Response.json({
        limit: 0,
        offset: 0,
        rows: [
          {
            issue: { key: "CORE-1", title: issue.title },
            kind: "comment",
            project: "CORE",
            read_through: "2026-09-10T00:00:00Z",
            ref: "/issues/CORE-1/comments/comment-thread",
            reply: {
              author: { id: "session-1", kind: "session" },
              created_at: "2026-09-11T00:00:00Z",
              first_line: "A reply the reader has not read.",
              id: "comment-reply",
              kind: "reply",
            },
            root_author: { id: "alice", kind: "user" },
            subject: "A thread the reader began.",
            thread_id: "comment-thread",
            unread: true,
            unread_count: 1,
            version: 1,
          },
        ],
        total: 1,
      })
    )
  );
  return restore;
}

async function drawCountOfTwo(path: string) {
  const restore = stubThreadAndStaleApproval();
  const queryClient = headerClient();
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssueScope />
          <Routes>
            <Route path="/issues/:key/*" element={<HeaderAlone />} />
          </Routes>
          <Address />
          <Back />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const count = await screen.findByTestId("issue-whose-turn");
    await waitFor(() => expect(count.textContent).toBe("Waiting on you · 2"));
    return { count, restore, view };
  } catch (error) {
    view.unmount();
    restore();
    throw error;
  }
}

function whereTheReaderIs(): { readonly entry: string | undefined; readonly path: string } {
  const where = screen.getByRole("status", { name: "address" });
  return { entry: where.dataset.entry, path: where.textContent ?? "" };
}

test("a press of the count from another view pushes Dashboard's address, where only a thread and a stale approval wait", async () => {
  const user = userEvent.setup();
  const { count, restore, view } = await drawCountOfTwo("/issues/CORE-1/conversation");
  try {
    const before = whereTheReaderIs();
    expect(before.path).toBe("/issues/CORE-1/conversation");
    await user.click(count);
    const after = whereTheReaderIs();
    expect(after.path).toBe("/issues/CORE-1/dashboard");
    expect(after.entry, "the press wrote no history entry").not.toBe(before.entry);
    await user.click(screen.getByRole("button", { name: "back" }));
    expect(whereTheReaderIs().path, "the press replaced the view's entry").toBe(
      "/issues/CORE-1/conversation"
    );
  } finally {
    view.unmount();
    restore();
  }
});

test("Enter on the count from another view pushes Dashboard's address as the pointer does", async () => {
  const user = userEvent.setup();
  const { count, restore, view } = await drawCountOfTwo("/issues/CORE-1/decisions");
  try {
    await act(async () => count.focus());
    await user.keyboard("{Enter}");
    expect(whereTheReaderIs().path).toBe("/issues/CORE-1/dashboard");
    await user.click(screen.getByRole("button", { name: "back" }));
    expect(whereTheReaderIs().path).toBe("/issues/CORE-1/decisions");
  } finally {
    view.unmount();
    restore();
  }
});

for (const path of ["/issues/CORE-1", "/issues/CORE-1/dashboard"]) {
  test(`a press of the count at ${path} writes no history entry`, async () => {
    const user = userEvent.setup();
    const { count, restore, view } = await drawCountOfTwo(path);
    try {
      const before = whereTheReaderIs();
      await user.click(count);
      expect(whereTheReaderIs()).toEqual(before);
    } finally {
      view.unmount();
      restore();
    }
  });
}

test("the count draws no control where nothing waits", async () => {
  const restore = stubHeader(issue);
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1/conversation", queryClient);
  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(screen.queryByTestId("issue-whose-turn")).toBeNull();
    expect(screen.queryByRole("button", { name: /^Waiting on you/ })).toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

test("a preset switch draws the header's state line no more", async () => {
  const restore = stubThreadAndStaleApproval();
  const queryClient = headerClient();
  const draws = spyOn(waitingItems, "useWaitingItems");
  const view = renderHeaderAtBrowserEntry("/issues/CORE-1/plan", queryClient);
  try {
    const count = await screen.findByTestId("issue-whose-turn");
    await waitFor(() => expect(count.textContent).toBe("Waiting on you · 2"));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    const drawn = draws.mock.calls.length;
    view.follow("/issues/CORE-1/spec");
    expect(draws.mock.calls.length, "the preset switch drew the state line again").toBe(drawn);
    expect(screen.getByTestId("issue-whose-turn"), "the switch drew a new count").toBe(count);
  } finally {
    view.unmount();
    draws.mockRestore();
    restore();
  }
});

test("the header keeps state actions available while approval awaits", async () => {
  const restore = stubHeader({
    ...issue,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: { carries_version: null, latest_version: 1, state: "awaiting" },
      },
    ],
    open_asks: [approvalAsk()],
  });
  const view = renderPage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    expect(screen.getByRole("button", { name: "Pin issue" })).not.toHaveAttribute("aria-pressed");
    expect(screen.getByRole("button", { name: "Close issue" })).not.toHaveAttribute(
      "aria-disabled"
    );

    const stateActions = screen.getByTestId("issue-state-actions");
    expect(within(stateActions).getByRole("combobox", STATUS)).not.toBeNull();
    expect(
      within(stateActions).getByRole("button", { name: pickNamed("Priority of CORE-1") })
    ).not.toBeNull();
    const review = await reviewGroup();
    expect(await within(review).findByRole("button", { name: "Awaiting approval" })).not.toBeNull();
    expect(await within(review).findByRole("button", { name: "Approve" })).not.toBeNull();
    expect(stateActions.querySelector("[data-approval-artifact]")).toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

const HELD: typeof api.listProjects = () => new Promise(() => undefined);

const unwrittenSteps: ApprovalGateLine[] = [
  { approval: null, artifact_id: null, step: "criteria" },
];

test("Review draws a gated root issue's steps in place of the document's one chip, while the project list is still out", async () => {
  const spec = {
    ...issue.artifacts[0],
    approval: { carries_version: null, latest_version: 1, state: "awaiting" },
  };
  const restore = stubHeader({
    ...issue,
    approval_gate: [
      ...unwrittenSteps,
      { approval: spec.approval, artifact_id: spec.id, step: "spec" },
    ],
    artifacts: [spec],
    open_asks: [approvalAsk()],
  });
  const view = renderPage("/issues/CORE-1/conversation", pageClient(), HELD);

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const steps = await within(await reviewGroup()).findByTestId("issue-details-approval-steps");
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["criteria", "spec"]);
    expect(await within(steps).findByRole("button", { name: "Awaiting approval" })).not.toBeNull();
    expect(await within(steps).findByRole("button", { name: "Approve" })).not.toBeNull();
    expect(within(steps).getAllByText("Not requested").length).toBe(1);
    expect(screen.queryAllByRole("button", { name: "Awaiting approval" }).length).toBe(1);
    expect(screen.queryAllByRole("button", { name: "Approve" }).length).toBe(1);
    expect(view.listProjects, "Details did not ask for the project list").toHaveBeenCalled();
  } finally {
    view.unmount();
    restore();
  }
});

test("Review draws the steps of a root whose parent is in another project while the project list is still out", async () => {
  const restore = stubHeader({
    ...issue,
    approval_gate: [
      ...unwrittenSteps,
      { approval: null, artifact_id: issue.primary_artifact_id, step: "spec" },
    ],
    parent: "OTHR-6",
  });
  const view = renderPage("/issues/CORE-1/conversation", pageClient(), HELD);

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const steps = await within(await reviewGroup()).findByTestId("issue-details-approval-steps");
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["criteria", "spec"]);
    expect(view.listProjects, "Details did not ask for the project list").toHaveBeenCalled();
  } finally {
    view.unmount();
    restore();
  }
});

test("Review keeps the primary document's chip when no gated step reviews it, while the project list is still out", async () => {
  const restore = stubHeader({
    ...issue,
    approval_gate: unwrittenSteps,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: { carries_version: null, latest_version: 1, state: "awaiting" },
      },
    ],
    open_asks: [approvalAsk()],
  });
  const view = renderPage("/issues/CORE-1/conversation", pageClient(), HELD);

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const review = await reviewGroup();
    const steps = await within(review).findByTestId("issue-details-approval-steps");
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["spec", "criteria"]);
    expect(within(steps).getAllByText("Not requested").length).toBe(1);
    const spec = steps.querySelector<HTMLElement>('[data-approval-step="spec"]');
    expect(spec, "Review draws no spec step").not.toBeNull();
    expect(
      await within(spec as HTMLElement).findByRole("button", { name: "Awaiting approval" })
    ).not.toBeNull();
    expect(await within(review).findByRole("button", { name: "Approve" })).not.toBeNull();
    expect(within(review).getByRole("button", { name: "Request changes" })).not.toBeNull();
    expect(view.listProjects, "Details did not ask for the project list").toHaveBeenCalled();
  } finally {
    view.unmount();
    restore();
  }
});

test("the header's pin says what its press does once the issue is pinned", async () => {
  const restore = stubHeader(issue, {
    dismissed: [],
    last_read_seq: 0,
    pinned: true,
    seq: 0,
  });
  const view = renderHeader("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const pin = await screen.findByRole("button", { name: "Unpin issue" });
    expect(pin).not.toHaveAttribute("aria-pressed");
    expect(pin).toHaveTextContent(/^Unpin$/);
  } finally {
    view.unmount();
    restore();
  }
});

test.each(lateEndings)(
  "a title save %s says it may have been saved, not that it failed",
  async (_ending, { end, stopped }) => {
    const restore = stubHeader(issue);
    const patchIssue = answerIssuePatches().mockRejectedValue(
      new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
    );
    const queryClient = headerClient();
    const view = renderHeader("/issues/CORE-1", queryClient);

    try {
      await editTitle(userEvent.setup(), "Review the plan");
      jest.useFakeTimers();
      await userOnFakeClock().keyboard("{Enter}");
      await end(queryClient, patchIssue);
      expect(
        within(view.container).getByText(/^Dispatch has not confirmed this change/).textContent
      ).toBe(
        stoppedWriteNote("this change to the issue", "saved", {
          anew: "Retry sends what the field holds now as a new write.",
          stopped,
        })
      );
      expect(within(view.container).queryByText("Could not update this issue.")).toBeNull();
    } finally {
      realClock();
      view.unmount();
      patchIssue.mockRestore();
      restore();
    }
  }
);

test("a pin the reader stopped says it may have been saved, not that it failed", async () => {
  const restore = stubHeader(issue);
  const state = spyOn(api, "getMyState").mockResolvedValue({});
  const putIssueState = spyOn(api, "putIssueState").mockRejectedValue(
    new NetworkError("/api/v1/me/issues/CORE-1/state", new TypeError("Failed to fetch"))
  );
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    await within(view.container).findByRole("heading", { level: 1, name: issue.title });
    const pin = within(view.container).getByRole("button", { name: "Pin issue" });
    jest.useFakeTimers();
    await userOnFakeClock().click(pin);
    await stopTheLateWrite(queryClient);
    expect(
      within(view.container).getByText(/^Dispatch has not confirmed the pin status/).textContent
    ).toBe(
      stoppedWriteNote("the pin status", "saved", {
        method: "PUT",
        stopped: new SendStoppedError(),
      })
    );
    expect(within(view.container).queryByText("Could not save pin status.")).toBeNull();
  } finally {
    realClock();
    view.unmount();
    putIssueState.mockRestore();
    state.mockRestore();
    restore();
  }
});

test("a stopped pin's line goes once the shell's Retry of it lands", async () => {
  const restore = stubHeader(issue);
  const state = spyOn(api, "getMyState").mockResolvedValue({});
  const putIssueState = spyOn(api, "putIssueState").mockRejectedValue(
    new NetworkError("/api/v1/me/issues/CORE-1/state", new TypeError("Failed to fetch"))
  );
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    await within(view.container).findByRole("heading", { level: 1, name: issue.title });
    const pin = within(view.container).getByRole("button", { name: "Pin issue" });
    jest.useFakeTimers();
    await userOnFakeClock().click(pin);
    await stopTheLateWrite(queryClient);
    expect(
      within(view.container).queryByText(/^Dispatch has not confirmed the pin status/)
    ).not.toBeNull();
    const stoppedTries = putIssueState.mock.calls.length;
    putIssueState.mockResolvedValue({ dismissed: [], last_read_seq: 0, pinned: true, seq: 1 });
    const [row] = writesOf(queryClient).rows();
    act(() => writesOf(queryClient).retry(row?.id ?? 0));
    await tick(1_000);
    expect(putIssueState.mock.calls.length, "the shell's Retry sent the pin again").toBe(
      stoppedTries + 1
    );
    expect(writesOf(queryClient).rows(), "the shell's Retry of the pin did not land").toEqual([]);
    expect(
      within(view.container).queryByText(/^Dispatch has not confirmed the pin status/),
      "the stopped pin's line stayed after the shell's Retry of it landed"
    ).toBeNull();
  } finally {
    realClock();
    view.unmount();
    putIssueState.mockRestore();
    state.mockRestore();
    restore();
  }
});

function renderHeaderInMain(path: string, queryClient: QueryClient) {
  return renderHeader(path, queryClient, <button type="button">Conversation</button>);
}

function whereFocusIs(): string {
  const active = document.activeElement;
  if (!(active instanceof HTMLElement) || active === document.body) return "the body";
  const name = active.getAttribute("aria-label") ?? active.textContent?.trim();
  return `${active.tagName.toLowerCase()} ${name}`;
}

async function retryLandsOnPin(
  user: UserEvent,
  line: string,
  sent: () => number,
  land: () => void
): Promise<void> {
  const retry = await screen.findByRole("button", { name: "Retry" });
  act(() => retry.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(sent()).toBe(2));
  await afterFrameAndTasks();
  expect(whereFocusIs(), `${line} Retry, while its write was out again`).toBe("button Retry");
  await act(async () => land());
  await waitFor(() => expect(retry).not.toBeInTheDocument());
  await afterFrameAndTasks();
  expect(
    document.activeElement,
    `${line} line, gone once its write landed, left the focus on ${whereFocusIs()}`
  ).toBe(document.querySelector(PIN_CONTROL));
}

test("a keyboard Retry of the refused pin leaves the focus on the pin once its write lands", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<UserIssueState>();
  const putIssueState = spyOn(api, "putIssueState")
    .mockRejectedValueOnce(new ApiError(400, { code: "INVALID_INPUT", error: "refused" }))
    .mockReturnValueOnce(landing.promise);
  const view = renderHeaderInMain("/issues/CORE-1/conversation", headerClient());

  try {
    await within(view.container).findByRole("heading", { level: 1, name: issue.title });
    act(() => within(view.container).getByRole("button", { name: "Pin issue" }).focus());
    await user.keyboard("{Enter}");
    await retryLandsOnPin(
      user,
      "the pin's",
      () => putIssueState.mock.calls.length,
      () => landing.resolve({ dismissed: [], last_read_seq: 0, pinned: true, seq: 1 })
    );
  } finally {
    view.unmount();
    putIssueState.mockRestore();
    restore();
  }
});

test("a keyboard Retry of the refused title leaves the focus on the pin once its write lands", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches()
    .mockRejectedValueOnce(new ApiError(400, { code: "INVALID_INPUT", error: "refused" }))
    .mockImplementationOnce(() => landing.promise);
  const view = renderHeaderInMain("/issues/CORE-1/conversation", headerClient());

  try {
    await within(view.container).findByRole("heading", { level: 1, name: issue.title });
    act(() => editTitleButton().focus());
    await user.keyboard("{Enter}");
    const editor = await screen.findByRole("textbox", { name: "Issue title" });
    await waitFor(() => expect(editor).toHaveFocus());
    await user.keyboard("{End} again{Enter}");
    await retryLandsOnPin(
      user,
      "the issue's",
      () => patchIssue.mock.calls.length,
      () => landing.resolve({ ...issue, title: `${issue.title} again` })
    );
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("the header's pin refreshes the sidebar's pinned list once the pin is saved", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const saved = { dismissed: [], last_read_seq: 0, pinned: true, seq: 1 };
  const putIssueState = spyOn(api, "putIssueState").mockResolvedValue(saved);
  const queryClient = headerClient();
  queryClient.setQueryData(["issues", "pinned"], []);
  const view = renderHeader("/issues/CORE-1/conversation", queryClient);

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

test("Review keeps an unrequested draft approval passive", async () => {
  const restore = stubHeader({
    ...issue,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: { carries_version: null, latest_version: 1, state: "draft" },
      },
    ],
  });
  const view = renderPage("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    expect(
      await within(await reviewGroup()).findByText(CONTROL_LABELS.not_requested)
    ).toBeInTheDocument();
    expect(
      within(screen.getByTestId("issue-state-actions")).queryByText(CONTROL_LABELS.not_requested)
    ).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Draft" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Approve$/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Request changes" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

test("the header closes an issue and reopens it into Backlog", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const closeSave = Promise.withResolvers<IssueDetails>();
  const reopenSave = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) => {
    if (input.status === "done") return closeSave.promise;
    if (input.status === "backlog") return reopenSave.promise;
    throw new Error(`Unexpected issue update: ${JSON.stringify(input)}`);
  });
  const view = renderHeader();

  try {
    const openStatus = await screen.findByRole("combobox", { name: "Status Todo" });
    expect(rows(await openChoices(user, openStatus))).not.toContain("Done");
    await user.keyboard("{Escape}");

    const close = screen.getByRole("button", { name: CONTROL_LABELS.close_issue });
    await user.click(close);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "done" }, keyedAttempt)
    );
    expect(close).toHaveTextContent(/^Closing…$/);
    expect(close).toHaveAttribute("aria-disabled", "true");
    await act(async () => {
      closeSave.resolve({ ...issue, closed_at: "2026-09-12T10:00:00Z", status: "done" });
      await closeSave.promise;
    });

    expect(await screen.findByText("This issue is closed.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: CONTROL_LABELS.close_issue })).toBeNull();
    const closedStatus = screen.getByRole("combobox", { name: "Status Done" });
    expect(closedStatus).toHaveAttribute("aria-disabled", "true");
    expect(closedStatus).toHaveTextContent(/^Done$/);
    await user.click(closedStatus);
    expect(closedStatus).toHaveAttribute("aria-expanded", "false");

    const reopen = screen.getByRole("button", { name: CONTROL_LABELS.reopen_into_backlog });
    await user.click(reopen);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
    );
    expect(reopen).toHaveTextContent(/^Reopening…$/);
    expect(reopen).toHaveAttribute("aria-disabled", "true");
    await act(async () => {
      reopenSave.resolve({ ...issue, status: "backlog" });
      await reopenSave.promise;
    });

    await waitFor(() =>
      expect(screen.queryByText("This issue is closed.")).not.toBeInTheDocument()
    );
    expect(await screen.findByRole("combobox", { name: "Status Backlog" })).toHaveTextContent(
      /^Backlog$/
    );
    expect(screen.getByRole("button", { name: CONTROL_LABELS.close_issue })).not.toHaveAttribute(
      "aria-disabled"
    );
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("the header offers every open status of a Todo issue, in the board's order", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const view = renderHeader("/issues/CORE-1/conversation");

  try {
    const status = await screen.findByRole("combobox", { name: "Status Todo" });
    expect(status).toHaveTextContent(/^Todo$/);
    expect(rows(await openChoices(user, status))).toEqual([
      "Triage",
      "Icebox",
      "Backlog",
      "Todo",
      "In progress",
      "Testing",
      "Needs review",
      "Retro",
    ]);
  } finally {
    view.unmount();
    restore();
  }
});

test.each([
  ["Triage", "triage"],
  ["Icebox", "icebox"],
  ["Backlog", "backlog"],
  ["Todo", "todo"],
  ["In progress", "in_progress"],
  ["Testing", "testing"],
  ["Needs review", "needs_review"],
  ["Retro", "retro"],
] as const)("the row %s of Status writes %s", async (row, value) => {
  const user = userEvent.setup();
  const restore = stubHeader({ ...issue, status: value === "todo" ? "backlog" : "todo" });
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, status: value });
  const view = renderHeader();

  try {
    await screen.findByRole("combobox", STATUS);
    await pickIn(user, () => screen.getByRole("combobox", STATUS), row);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: value }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("Close issue pressed while a title save is out is kept, goes once that save lands, and both answers leave the new title and Done", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const titleSave = Promise.withResolvers<IssueDetails>();
  const closeSave = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
    input.status === "done" ? closeSave.promise : titleSave.promise
  );
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);
  const bodies = () => patchIssue.mock.calls.map(([, input]) => input);

  try {
    const { heading } = await editTitle(user, "Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(editTitleButton()).toHaveFocus());
    await waitFor(() => expect(bodies()).toEqual([{ title: "Review the plan" }]));
    const close = screen.getByRole("button", { name: CONTROL_LABELS.close_issue });
    expect(close, "Close issue was refused while the title's save was out").not.toHaveAttribute(
      "aria-disabled"
    );
    await user.click(close);
    await waitFor(() => expect(close).toHaveTextContent(/^Closing…$/));
    await afterFrameAndTasks();
    expect(bodies(), "the close went out while the title's save was held").toEqual([
      { title: "Review the plan" },
    ]);
    expect(
      writesOf(queryClient)
        .rows()
        .map((write) => write.status)
    ).toEqual(["sending", "queued"]);

    await act(async () => {
      titleSave.resolve({ ...issue, title: "Review the plan" });
      await titleSave.promise;
    });
    await waitFor(() =>
      expect(bodies()).toEqual([{ title: "Review the plan" }, { status: "done" }])
    );
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { status: "done" }, keyedAttempt);
    await act(async () => {
      closeSave.resolve({
        ...issue,
        closed_at: "2026-09-12T10:00:00Z",
        status: "done",
        title: "Review the plan",
      });
      await closeSave.promise;
    });

    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(await screen.findByText("This issue is closed.")).toBeInTheDocument();
    expect(heading).toHaveTextContent(/^Review the plan$/);
    expect(screen.getByRole("combobox", { name: "Status Done" })).toHaveTextContent(/^Done$/);
    expect(queryClient.getQueryData<IssueDetails>(["issue", "CORE-1"])).toMatchObject({
      status: "done",
      title: "Review the plan",
    });
    expect(patchIssue).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

function keyApplies(id: string): boolean | undefined {
  return appKeymap.describe().find((key) => key.scope === "issue" && key.id === id)?.enabled;
}

test("Shift+P is offered with the actions menu shut, and pins the issue", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const putIssueState = spyOn(api, "putIssueState").mockResolvedValue({
    dismissed: [],
    last_read_seq: 0,
    pinned: true,
    seq: 1,
  });
  const view = renderHeader();

  try {
    const heading = await screen.findByRole("heading", { level: 1, name: issue.title });
    const control = screen.getByRole("button", { name: CONTROL_LABELS.issue_actions });
    expect(control).toHaveAttribute("aria-expanded", "false");
    expect(keyApplies("pin"), "Shift+P is off while the actions menu is shut").toBe(true);
    act(() => heading.focus());
    await user.keyboard("{Shift>}P{/Shift}");
    await waitFor(() =>
      expect(putIssueState, "Shift+P with the actions menu shut sent no pin").toHaveBeenCalledWith(
        "CORE-1",
        { pinned: true },
        keyedAttempt
      )
    );
    expect(control, "Shift+P opened the actions menu").toHaveAttribute("aria-expanded", "false");
  } finally {
    view.unmount();
    putIssueState.mockRestore();
    restore();
  }
});

test("0 to 3 set the priority and Shift+P pins while a switch beside the header has the focus", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) => ({
    ...issue,
    priority: input.priority ?? null,
  }));
  const putIssueState = spyOn(api, "putIssueState").mockResolvedValue({
    dismissed: [],
    last_read_seq: 0,
    pinned: true,
    seq: 1,
  });
  const view = renderHeader(
    "/issues/CORE-1",
    headerClient(),
    <button aria-checked="false" role="switch" type="button">
      A switch beside the header
    </button>
  );

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const beside = screen.getByRole("switch", { name: "A switch beside the header" });
    act(() => beside.focus());
    const priorities = [0, 1, 2, 3];
    for (const priority of priorities) {
      await user.keyboard(String(priority));
      await waitFor(() =>
        expect(patchIssue, `${priority} on the switch set no priority`).toHaveBeenCalledTimes(
          priority + 1
        )
      );
    }
    expect(patchIssue.mock.calls.map(([, input]) => input.priority)).toEqual(priorities);
    await user.keyboard("{Shift>}P{/Shift}");
    await waitFor(() =>
      expect(putIssueState, "Shift+P on the switch sent no pin").toHaveBeenCalledWith(
        "CORE-1",
        { pinned: true },
        keyedAttempt
      )
    );
    expect(beside).toHaveFocus();
  } finally {
    view.unmount();
    putIssueState.mockRestore();
    restore();
  }
});

test("Shift+P is off while the pin's write is out", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const saved = Promise.withResolvers<UserIssueState>();
  const putIssueState = spyOn(api, "putIssueState").mockImplementation(() => saved.promise);
  const view = renderHeader();

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const pin = screen.getByRole("button", { name: CONTROL_LABELS.pin_issue });
    await user.click(pin);
    await waitFor(() => expect(putIssueState).toHaveBeenCalledTimes(1));
    expect(keyApplies("pin"), "Shift+P is offered while the pin's write is out").toBe(false);
    expect(pin).toHaveAccessibleName(CONTROL_LABELS.unpin_issue);
    expect(pin, "the pin can be pressed while its write is out").toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await user.click(pin);
    expect(putIssueState).toHaveBeenCalledTimes(1);
  } finally {
    saved.resolve({ dismissed: [], last_read_seq: 0, pinned: true, seq: 1 });
    view.unmount();
    putIssueState.mockRestore();
    restore();
  }
});

test("s is off while the status select is aria-disabled", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const view = renderHeader();

  try {
    const heading = await screen.findByRole("heading", { level: 1, name: issue.title });
    const status = within(screen.getByTestId("issue-state-actions")).getByRole("combobox", STATUS);
    expect(keyApplies("status"), "s is off while the status select takes a press").toBe(true);
    act(() => status.setAttribute("aria-disabled", "true"));
    expect(keyApplies("status"), "s is offered while the status select is busy").toBe(false);
    act(() => heading.focus());
    await user.keyboard("s");
    expect(status, "s focused a busy status select").not.toHaveFocus();
  } finally {
    view.unmount();
    restore();
  }
});

const CHANGE_REASON = "Name the rollback path.";

function awaitingApprovalIssue(): IssueDetails {
  return {
    ...issue,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: { carries_version: null, latest_version: 1, state: "awaiting" },
      },
    ],
    open_asks: [approvalAsk()],
  };
}

function answeredApprovalIssue(state: "approved" | "changes_requested"): IssueDetails {
  return {
    ...issue,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: { carries_version: null, latest_version: 1, state, version: 1 },
      },
    ],
    open_asks: [],
  };
}

const changeRequest: ArtifactReview = {
  actor: { id: "alice", kind: "user" },
  artifact_id: "artifact-1",
  ask_id: "ask-approval",
  carries_version: null,
  content_sha256: null,
  content_sha256_source: null,
  created_at: "2026-09-11T00:00:00Z",
  id: "review-1",
  kind: "person",
  reason: CHANGE_REASON,
  state: "changes_requested",
  version: 1,
};

async function openRequestChanges(
  user: UserEvent
): Promise<{ readonly dialog: HTMLElement; readonly review: HTMLElement }> {
  const review = await reviewGroup();
  const requestChanges = await within(review).findByRole("button", {
    name: "Request changes",
  });
  act(() => requestChanges.focus());
  await user.keyboard("{Enter}");
  const dialog = await screen.findByRole("dialog", { name: "Request changes" });
  const reason = within(dialog).getByRole("textbox", { name: "Reason" });
  await waitFor(() => expect(reason).toHaveFocus());
  await user.keyboard(CHANGE_REASON);
  return { dialog, review };
}

function reviewActions(review: HTMLElement): HTMLElement[] {
  const patterns = Object.values(ACTION_WORDS);
  return within(review)
    .queryAllByRole("button", { hidden: true })
    .filter(
      (button) =>
        patterns.some((pattern) => pattern.test(button.textContent ?? "")) &&
        button.closest('[role="dialog"]') === null
    );
}

function requestChangesAction(review: HTMLElement): HTMLElement | undefined {
  return reviewActions(review).find((action) =>
    ACTION_WORDS["request-changes"].test(action.textContent ?? "")
  );
}

function documentChip(review: HTMLElement): HTMLElement {
  const chip = review.querySelector<HTMLElement>('[data-approval-artifact="artifact-1"]');
  if (chip === null) throw new Error("Review draws no approval chip for the document");
  return chip;
}

function answerChangeRequest(landing: Promise<void> = Promise.resolve()): {
  readonly createArtifactReview: Mock<typeof api.createArtifactReview>;
  readonly restore: () => void;
} {
  let read = awaitingApprovalIssue();
  const restoreHeader = stubHeader(read);
  const getIssue = spyOn(api, "getIssue").mockImplementation(async () => read);
  const createArtifactReview = answerArtifactReviews().mockImplementation(async () => {
    await landing;
    read = answeredApprovalIssue("changes_requested");
    stubbedIssue = read;
    return changeRequest;
  });
  return {
    createArtifactReview,
    restore: () => {
      createArtifactReview.mockRestore();
      getIssue.mockRestore();
      restoreHeader();
    },
  };
}

test("a change request sent by Enter on the dialog's submit leaves the focus on Request changes, which stays on the primary document", async () => {
  const user = userEvent.setup();
  const { createArtifactReview, restore } = answerChangeRequest();
  const view = renderPage();

  try {
    const { dialog, review } = await openRequestChanges(user);
    expect(reviewActions(review).length).toBe(2);
    const submit = within(dialog).getByRole("button", { name: "Request changes" });
    act(() => submit.focus());
    await user.keyboard("{Enter}");

    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
    expect(createArtifactReview).toHaveBeenCalledWith(
      "artifact-1",
      { reason: CHANGE_REASON, state: "changes_requested" },
      keyedAttempt
    );
    await waitFor(() => expect(documentChip(review)).toHaveTextContent("Changes requested"));
    expect(reviewActions(review).length).toBe(2);
    await waitFor(() => expect(requestChangesAction(review)).toHaveFocus());
  } finally {
    view.unmount();
    restore();
  }
});

test("a change request sent by Ctrl+Enter in the dialog's text box leaves the focus on Request changes, which stays on the primary document", async () => {
  const user = userEvent.setup();
  const { createArtifactReview, restore } = answerChangeRequest();
  const view = renderPage();

  try {
    const { dialog, review } = await openRequestChanges(user);
    expect(reviewActions(review).length).toBe(2);
    const reason = within(dialog).getByRole("textbox", { name: "Reason" });
    expect(reason).toHaveFocus();
    await user.keyboard("{Control>}{Enter}{/Control}");

    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
    expect(createArtifactReview).toHaveBeenCalledWith(
      "artifact-1",
      { reason: CHANGE_REASON, state: "changes_requested" },
      keyedAttempt
    );
    await waitFor(() => expect(documentChip(review)).toHaveTextContent("Changes requested"));
    expect(reviewActions(review).length).toBe(2);
    await waitFor(() => expect(requestChangesAction(review)).toHaveFocus());
  } finally {
    view.unmount();
    restore();
  }
});

test("a change request closed by Escape while its write is out keeps the focus on Request changes, which takes a press again once the answer lands", async () => {
  const user = userEvent.setup();
  const landing = Promise.withResolvers<void>();
  const { createArtifactReview, restore } = answerChangeRequest(landing.promise);
  const view = renderPage();

  try {
    const { dialog, review } = await openRequestChanges(user);
    expect(reviewActions(review).length).toBe(2);
    const requestChanges = reviewActions(review).find((action) =>
      ACTION_WORDS["request-changes"].test(action.textContent ?? "")
    );
    const submit = within(dialog).getByRole("button", { name: "Request changes" });
    act(() => submit.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(submit).toHaveTextContent("Submitting…"));
    expect(submit).toHaveFocus();
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    expect(createArtifactReview).toHaveBeenCalledWith(
      "artifact-1",
      { reason: CHANGE_REASON, state: "changes_requested" },
      keyedAttempt
    );

    await user.keyboard("{Escape}");
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    await waitFor(() => expect(requestChanges).toHaveFocus());
    expect(requestChanges).toHaveAttribute("aria-disabled", "true");
    expect(createArtifactReview).toHaveBeenCalledTimes(1);

    await act(async () => {
      landing.resolve();
      await landing.promise;
    });
    await waitFor(() => expect(documentChip(review)).toHaveTextContent("Changes requested"));
    expect(reviewActions(review).length).toBe(2);
    await waitFor(() => expect(requestChanges).not.toHaveAttribute("aria-disabled"));
    expect(requestChanges).toHaveFocus();
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
  } finally {
    landing.resolve();
    view.unmount();
    restore();
  }
});

test.each(["Cancel", "Escape"])(
  "the Request changes dialog shut by %s after its request was approved elsewhere leaves the focus on Request changes, which stays on the primary document",
  async (shutBy) => {
    const user = userEvent.setup();
    const restore = stubHeader(awaitingApprovalIssue());
    const queryClient = pageClient();
    const view = renderPage("/issues/CORE-1", queryClient);

    try {
      const { dialog, review } = await openRequestChanges(user);
      expect(reviewActions(review).length).toBe(2);
      act(() => {
        queryClient.setQueryData<IssueDetails>(
          ["issue", "CORE-1"],
          answeredApprovalIssue("approved")
        );
        queryClient.setQueryData(["asks", "CORE-1", "open"], []);
      });
      await waitFor(() =>
        expect(reviewActions(review).map((action) => action.textContent)).toEqual([
          "Request changes",
        ])
      );
      const requestChanges = requestChangesAction(review);
      expect(dialog).toBeInTheDocument();

      if (shutBy === "Cancel") {
        const cancel = within(dialog).getByRole("button", { name: "Cancel" });
        act(() => cancel.focus());
        await user.keyboard("{Enter}");
      } else {
        expect(within(dialog).getByRole("textbox", { name: "Reason" })).toHaveFocus();
        await user.keyboard("{Escape}");
      }

      await waitFor(() => expect(dialog).not.toBeInTheDocument());
      await waitFor(() => expect(requestChanges).toHaveFocus());
    } finally {
      view.unmount();
      restore();
    }
  }
);

test.each(["waits on the reader", "is answered"])(
  "Status keeps the focus and says that it cannot be used as the issue turns closed while the document's request %s, and the chip in Review takes nothing",
  async (request) => {
    const open =
      request === "is answered" ? answeredApprovalIssue("approved") : awaitingApprovalIssue();
    const restore = stubHeader(open);
    const queryClient = pageClient();
    const view = renderPage("/issues/CORE-1", queryClient);

    try {
      const stateActions = await screen.findByTestId("issue-state-actions");
      const status = within(stateActions).getByRole("combobox", STATUS);
      const review = await reviewGroup();
      await waitFor(() =>
        expect(reviewActions(review).length).toBe(request === "is answered" ? 1 : 2)
      );
      const chip = documentChip(review);
      act(() => status.focus());
      act(() => {
        queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], {
          ...open,
          closed_at: "2026-09-12T10:00:00Z",
          status: "done",
        });
      });
      await waitFor(() => expect(status).toHaveAttribute("aria-disabled", "true"));
      await afterFrameAndTasks();
      expect(status).toHaveFocus();
      expect(status).toHaveTextContent(/^Done$/);
      expect(chip).toBeInTheDocument();
    } finally {
      view.unmount();
      restore();
    }
  }
);

test("Tab goes past the Status of a closed issue, from Reopen into Backlog to Priority", async () => {
  const user = userEvent.setup();
  const restore = stubHeader({ ...issue, closed_at: "2026-09-12T10:00:00Z", status: "done" });
  const view = renderHeader();

  try {
    const stateActions = await screen.findByTestId("issue-state-actions");
    const status = within(stateActions).getByRole("combobox", STATUS);
    expect(status).toHaveAttribute("aria-disabled", "true");
    act(() => screen.getByRole("button", { name: CONTROL_LABELS.reopen_into_backlog }).focus());
    await user.tab();
    expect(
      within(stateActions).getByRole("button", { name: pickNamed("Priority of CORE-1") })
    ).toHaveFocus();
  } finally {
    view.unmount();
    restore();
  }
});

test("Escape leaves the Status whose issue closed while it had the focus", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const stateActions = await screen.findByTestId("issue-state-actions");
    const status = within(stateActions).getByRole("combobox", STATUS);
    act(() => status.focus());
    act(() => {
      queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], {
        ...issue,
        closed_at: "2026-09-12T10:00:00Z",
        status: "done",
      });
    });
    await waitFor(() => expect(status).toHaveAttribute("aria-disabled", "true"));
    await afterFrameAndTasks();
    expect(status).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(status).not.toHaveFocus();
  } finally {
    view.unmount();
    restore();
  }
});

function editTitleButton(): HTMLElement {
  return screen.getByRole("button", { name: CONTROL_LABELS.edit_title });
}

async function openTitleEditor(
  user: UserEvent,
  title = issue.title
): Promise<{ editor: HTMLElement; heading: HTMLElement }> {
  const heading = await screen.findByRole("heading", { level: 1, name: title });
  await user.click(editTitleButton());
  const editor = await screen.findByRole("textbox", { name: "Issue title" });
  await waitFor(() => expect(editor).toHaveFocus());
  return { editor, heading };
}

test("the title's heading takes no Tab stop, and Tab reaches Edit title, a button described by the title whose activation opens the editor", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const view = renderHeader();

  try {
    const heading = await screen.findByRole("heading", { level: 1, name: issue.title });
    expect(heading).not.toHaveAttribute("tabindex");
    const status = within(screen.getByTestId("issue-state-actions")).getByRole("combobox", STATUS);
    const stops: Element[] = [];
    for (let press = 0; press < 30 && document.activeElement !== status; press += 1) {
      await user.tab();
      if (document.activeElement !== null) stops.push(document.activeElement);
    }
    expect(status).toHaveFocus();
    expect(stops).not.toContain(heading);
    const edit = editTitleButton();
    expect(stops).toContain(edit);
    expect(edit).toHaveAccessibleName(CONTROL_LABELS.edit_title);
    expect(edit).toHaveAccessibleDescription(issue.title);
    expect(edit).toHaveAttribute("type", "button");
    expect(edit.textContent).toBe("");
    expect(heading).toHaveAccessibleName(issue.title);

    const activations: Record<string, () => Promise<void>> = {
      click: () => user.click(editTitleButton()),
      Enter: () => user.keyboard("{Enter}"),
      Space: () => user.keyboard(" "),
    };
    for (const [by, activate] of Object.entries(activations)) {
      act(() => editTitleButton().focus());
      expect(editTitleButton(), by).toHaveFocus();
      expect(
        screen.queryByRole("textbox", { name: "Issue title" }),
        `the focus on Edit title before its ${by} opened the editor`
      ).not.toBeInTheDocument();
      await activate();
      const editor = await screen.findByRole("textbox", { name: "Issue title" });
      await waitFor(() => expect(editor, by).toHaveFocus());
      expect(editor, by).toHaveValue(issue.title);
      await user.keyboard("{Escape}");
      await waitFor(() => expect(editTitleButton(), by).toHaveFocus());
    }
  } finally {
    view.unmount();
    restore();
  }
});

test("Escape and Enter each end the title's edit with the focus back on Edit title, from which e opens it again", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, title: "Review the plan" });
  const view = renderHeader();
  const editor = () => screen.getByRole("textbox", { name: "Issue title" });

  try {
    const heading = await screen.findByRole("heading", { level: 1, name: issue.title });
    expect(document.activeElement).toBe(document.body);
    await user.keyboard("e");
    await waitFor(() => expect(editor()).toHaveFocus());
    expect(editor()).toHaveValue(issue.title);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(editTitleButton()).toHaveFocus());
    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
    expect(heading).toHaveTextContent(issue.title);
    expect(patchIssue).not.toHaveBeenCalled();

    await user.keyboard("e");
    await waitFor(() => expect(editor()).toHaveFocus());
    expect(editor()).toHaveValue(issue.title);
    await user.clear(editor());
    await user.keyboard("Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(editTitleButton()).toHaveFocus());
    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a head whose boxes have no size yet keeps its path in the first line and the title it shows on scroll hidden", async () => {
  const restore = stubHeader(issue);
  const view = renderHeader();

  try {
    const heading = await screen.findByRole("heading", { level: 1, name: issue.title });
    const path = screen.getByTestId("issue-path");
    const scrolled = screen
      .getByTestId("issue-identity")
      .querySelector<HTMLElement>(`[${SCROLLED_TITLE_ATTRIBUTE}]`);
    expect(path.getBoundingClientRect().height, "the path has a size").toBe(0);
    expect(heading.getBoundingClientRect().height, "the title has a size").toBe(0);
    await afterFrameAndTasks();
    expect(path.closest("[inert]"), "the path is inert").toBeNull();
    expect(path.closest("[aria-hidden]"), "the path is hidden").toBeNull();
    expect(scrolled?.getAttribute(SCROLLED_TITLE_ATTRIBUTE)).toBe("hidden");
    expect(scrolled).toHaveAttribute("inert");
    expect(scrolled).toHaveAttribute("aria-hidden", "true");
    const copyKey = within(path).getByRole("button", { name: /^Copy issue key CORE-1/ });
    act(() => copyKey.focus());
    expect(copyKey).toHaveFocus();
  } finally {
    view.unmount();
    restore();
  }
});

test("a title pasted on two lines into the middle of the old one leaves the caret after it", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const view = renderHeader();
  try {
    const { editor } = await openTitleEditor(user);
    const [start, rest] = [issue.title.slice(0, 3), issue.title.slice(3)];
    (editor as HTMLTextAreaElement).setSelectionRange(3, 3);
    await user.paste("A\n  B");
    expect(editor).toHaveValue(`${start}A B${rest}`);
    await user.keyboard("X");
    expect(editor).toHaveValue(`${start}A BX${rest}`);
    await user.keyboard("{Escape}");
  } finally {
    view.unmount();
    restore();
  }
});

test("a closed issue's title is its heading alone, with no Edit title", async () => {
  const user = userEvent.setup();
  const restore = stubHeader({ ...issue, closed_at: "2026-09-12T10:00:00Z", status: "done" });
  const view = renderHeader();

  try {
    const heading = await screen.findByRole("heading", { level: 1, name: issue.title });
    expect(heading).not.toHaveAttribute("tabindex");
    expect(
      screen.queryByRole("button", { name: CONTROL_LABELS.edit_title })
    ).not.toBeInTheDocument();
    await user.click(heading);
    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
    expect(
      appKeymap.describe().find((key) => key.scope === "issue" && key.id === "title")?.enabled
    ).toBe(false);
    await user.keyboard("e");
    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

async function editTitle(user: UserEvent, draft: string) {
  const { editor, heading } = await openTitleEditor(user);
  await user.clear(editor);
  if (draft !== "") await user.keyboard(draft);
  expect(editor).toHaveValue(draft);
  return { editor, heading };
}

function leaveWindow(focused: HTMLElement): () => void {
  const hasFocus = spyOn(document, "hasFocus").mockReturnValue(false);
  // also sends the focusout that React's `onBlur` hears.
  fireEvent.blur(focused, { relatedTarget: null });
  fireEvent.blur(window);
  return () => hasFocus.mockRestore();
}

function returnToWindow(): void {
  // The window's focus as the reader comes back: user-event has no form for it.
  fireEvent.focus(window);
}

function blurWindow(focused: HTMLElement, whileAway?: () => void): void {
  const comeBack = leaveWindow(focused);
  try {
    whileAway?.();
  } finally {
    comeBack();
  }
}

async function titleLanded(queryClient: QueryClient, title: string): Promise<void> {
  await waitFor(() =>
    expect(queryClient.getQueryData<IssueDetails>(["issue", "CORE-1"])?.title).toBe(title)
  );
}

async function endTitleEditByPress(user: UserEvent): Promise<void> {
  await user.click(document.body);
  await waitFor(() =>
    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument()
  );
}

test("a switch to another window sends the title's changed draft once and keeps the reader's text and caret as its write lands", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, title: "Review the plan" });
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { editor } = await editTitle(user, "Review the plan ");
    const place = editor as HTMLTextAreaElement;
    place.setSelectionRange(6, 6);
    blurWindow(editor);
    expect(editor).toHaveValue("Review the plan ");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    expect(editor).toBeInTheDocument();
    expect(editor).toHaveFocus();
    await titleLanded(queryClient, "Review the plan");

    returnToWindow();
    await waitFor(() => expect(editor).toHaveFocus());
    expect(editor).toHaveValue("Review the plan ");
    expect([place.selectionStart, place.selectionEnd]).toEqual([6, 6]);
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await endTitleEditByPress(user);
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a title a switch sent and Dispatch refused is not sent again by another switch, the reader's return or the end of the edit", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const refusal = "CORE-1 is closed; reopen it first";
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(409, { code: "ISSUE_CLOSED", error: refusal })
  );
  const view = renderHeader();

  try {
    const { editor } = await editTitle(user, "Review the plan");
    blurWindow(editor);
    await screen.findByText(refusal);
    expect(patchIssue).toHaveBeenCalledTimes(1);
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);

    returnToWindow();
    blurWindow(editor);
    returnToWindow();
    await waitFor(() => expect(editor).toHaveFocus());
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await endTitleEditByPress(user);
    expect(screen.getByText(refusal)).toBeInTheDocument();
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a title a switch sent and the reader writes back after another write changed it is sent again as the edit ends", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, title: "Review the plan" });
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { editor } = await editTitle(user, "Review the plan");
    blurWindow(editor);
    await titleLanded(queryClient, "Review the plan");
    expect(patchIssue).toHaveBeenCalledTimes(1);
    returnToWindow();
    titleWrittenElsewhere(queryClient, "Plan the review");
    await waitFor(() => expect(editor).toHaveValue("Plan the review"));

    await user.clear(editor);
    await user.keyboard("Review the plan");
    await endTitleEditByPress(user);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith(
      "CORE-1",
      { title: "Review the plan" },
      keyedAttempt
    );
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a character typed and taken back out leaves the title's editor following another reader's title, and the end of the edit sends nothing", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue(issue);
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { editor, heading } = await openTitleEditor(user);
    await user.keyboard("x{Backspace}");
    expect(editor).toHaveValue(issue.title);
    titleWrittenElsewhere(queryClient, "Plan the review");
    const shown = (editor as HTMLTextAreaElement).value;

    await endTitleEditByPress(user);
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect({ shown, heading: heading.textContent, writes: patchIssue.mock.calls }).toEqual({
      shown: "Plan the review",
      heading: "Plan the review",
      writes: [],
    });
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a character typed and taken back out while a switch's write of the title is out leaves the editor following another reader's title once that write lands, and the end of the edit sends nothing", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(() => landing.promise);
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { editor, heading } = await editTitle(user, "Review the plan");
    blurWindow(editor);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    returnToWindow();
    await waitFor(() => expect(editor).toHaveFocus());
    await user.keyboard("x{Backspace}");
    expect(editor).toHaveValue("Review the plan");

    await act(async () => {
      landing.resolve({ ...issue, title: "Review the plan" });
      await landing.promise;
    });
    await titleLanded(queryClient, "Review the plan");
    titleWrittenElsewhere(queryClient, "Plan the review");
    const shown = (editor as HTMLTextAreaElement).value;

    await endTitleEditByPress(user);
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect({ shown, heading: heading.textContent, writes: patchIssue.mock.calls }).toEqual({
      shown: "Plan the review",
      heading: "Plan the review",
      writes: [["CORE-1", { title: "Review the plan" }, keyedAttempt]],
    });
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a title a switch sent and Dispatch refused stays in the open editor as another reader sets the issue to it and then to a title of their own", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" })
  );
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { editor } = await editTitle(user, "Review the plan");
    blurWindow(editor);
    await screen.findByText("Could not update this issue.");
    expect(patchIssue).toHaveBeenCalledTimes(1);
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    returnToWindow();
    await waitFor(() => expect(editor).toHaveFocus());

    titleWrittenElsewhere(queryClient, "Review the plan");
    const matched = (editor as HTMLTextAreaElement).value;
    titleWrittenElsewhere(queryClient, "Plan the review");
    expect({ matched, shown: (editor as HTMLTextAreaElement).value }).toEqual({
      matched: "Review the plan",
      shown: "Review the plan",
    });
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a draft a switch queued behind a title's write that Dispatch then refuses is sent as the edit ends", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => landing.promise)
    .mockImplementationOnce(async () => ({ ...issue, title: "Plan the review" }));
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { heading } = await editTitle(user, "Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    await waitFor(() => expect(editTitleButton()).toHaveFocus());

    const { editor } = await openTitleEditor(user, "Review the plan");
    await user.clear(editor);
    await user.keyboard("Plan the review");
    blurWindow(editor);
    expect(editor).toHaveValue("Plan the review");
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await act(async () => {
      landing.reject(new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" }));
      await landing.promise.catch(() => undefined);
    });
    await screen.findByText("Could not update this issue.");
    expect(patchIssue).toHaveBeenCalledTimes(1);

    returnToWindow();
    await waitFor(() => expect(editor).toHaveFocus());
    await endTitleEditByPress(user);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith(
      "CORE-1",
      { title: "Plan the review" },
      keyedAttempt
    );
    await titleLanded(queryClient, "Plan the review");
    expect(heading).toHaveTextContent(/^Plan the review$/);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a draft a switch queued that went as the write ahead of it landed, and that Dispatch refused, is not sent again as the edit ends", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const first = Promise.withResolvers<IssueDetails>();
  const second = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    await editTitle(user, "Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(editTitleButton()).toHaveFocus());

    const { editor } = await openTitleEditor(user, "Review the plan");
    await user.clear(editor);
    await user.keyboard("Plan the review");
    blurWindow(editor);
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await act(async () => {
      first.resolve({ ...issue, title: "Review the plan" });
      await first.promise;
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith(
      "CORE-1",
      { title: "Plan the review" },
      keyedAttempt
    );
    await act(async () => {
      second.reject(new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" }));
      await second.promise.catch(() => undefined);
    });
    await screen.findByText("Could not update this issue.");

    returnToWindow();
    await waitFor(() => expect(editor).toHaveFocus());
    await endTitleEditByPress(user);
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(patchIssue).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a draft a switch queued behind a title's write that Dispatch then refuses is sent as the page is hidden", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => landing.promise)
    .mockImplementationOnce(async () => ({ ...issue, title: "Plan the review" }));
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    await editTitle(user, "Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    await waitFor(() => expect(editTitleButton()).toHaveFocus());

    const { editor } = await openTitleEditor(user, "Review the plan");
    await user.clear(editor);
    await user.keyboard("Plan the review");
    blurWindow(editor);
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await act(async () => {
      landing.reject(new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" }));
      await landing.promise.catch(() => undefined);
    });
    await screen.findByText("Could not update this issue.");
    expect(patchIssue).toHaveBeenCalledTimes(1);

    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    try {
      act(() => {
        document.dispatchEvent(new Event("visibilitychange"));
      });
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    } finally {
      Reflect.deleteProperty(document, "visibilityState");
    }
    expect(patchIssue).toHaveBeenLastCalledWith(
      "CORE-1",
      { title: "Plan the review" },
      keyedAttempt
    );
    expect(editor).toHaveValue("Plan the review");
    await titleLanded(queryClient, "Plan the review");
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a title a switch sent and Dispatch refused is sent again as a new edit opened on it ends", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches()
    .mockRejectedValueOnce(
      new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" })
    )
    .mockResolvedValueOnce({ ...issue, title: "Review the plan" });
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { editor } = await editTitle(user, "Review the plan");
    blurWindow(editor);
    await screen.findByText("Could not update this issue.");
    expect(patchIssue).toHaveBeenCalledTimes(1);
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    returnToWindow();
    await waitFor(() => expect(editor).toHaveFocus());
    await endTitleEditByPress(user);
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await openTitleEditor(user, "Review the plan");
    await endTitleEditByPress(user);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith(
      "CORE-1",
      { title: "Review the plan" },
      keyedAttempt
    );
    await titleLanded(queryClient, "Review the plan");
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("an Escape after the reader typed more while a switch's write of the title was out leaves the heading on the title that write lands with, and nothing sends a title again", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(() => landing.promise);
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { editor, heading } = await editTitle(user, "Review the plan");
    blurWindow(editor);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    returnToWindow();
    await waitFor(() => expect(editor).toHaveFocus());
    await user.keyboard(" today");
    expect(editor).toHaveValue("Review the plan today");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(editTitleButton()).toHaveFocus());
    expect(heading).toHaveTextContent(/^Review the plan$/);

    await act(async () => {
      landing.resolve({ ...issue, title: "Review the plan" });
      await landing.promise;
    });
    await titleLanded(queryClient, "Review the plan");
    expect(heading).toHaveTextContent(/^Review the plan$/);
    expect(patchIssue).toHaveBeenCalledTimes(1);

    const { editor: reopened } = await openTitleEditor(user, "Review the plan");
    expect(reopened).toHaveValue("Review the plan");
    await endTitleEditByPress(user);
    expect(heading).toHaveTextContent(/^Review the plan$/);
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("an Escape after a switch's write landed, another write changed the title and the reader typed more leaves the heading on that title", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, title: "Review the plan" });
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { editor, heading } = await editTitle(user, "Review the plan");
    blurWindow(editor);
    await titleLanded(queryClient, "Review the plan");
    returnToWindow();
    titleWrittenElsewhere(queryClient, "Plan the review");
    await waitFor(() => expect(editor).toHaveValue("Plan the review"));
    await user.keyboard(" today");
    expect(editor).toHaveValue("Plan the review today");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(editTitleButton()).toHaveFocus());
    expect(heading).toHaveTextContent(/^Plan the review$/);

    await openTitleEditor(user, "Plan the review");
    await endTitleEditByPress(user);
    expect(heading).toHaveTextContent(/^Plan the review$/);
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test.each([
  ["the title as it stands", issue.title],
  ["the title with a space after it", `${issue.title} `],
  ["an empty draft", ""],
])(
  "a switch to another window with %s sends no write and keeps the title's editor open",
  async (_draftName, draft) => {
    const user = userEvent.setup();
    const restore = stubHeader(issue);
    const patchIssue = answerIssuePatches().mockResolvedValue(issue);
    const view = renderHeader();

    try {
      const { editor } = await editTitle(user, draft);
      blurWindow(editor);
      expect(editor).toBeInTheDocument();
      expect(editor).toHaveValue(draft);
      expect(editor).toHaveFocus();

      returnToWindow();
      await waitFor(() => expect(editor).toHaveFocus());
      expect(editor).toHaveValue(draft);
      expect(screen.queryByText("Title is required.")).not.toBeInTheDocument();
      expect(patchIssue).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      patchIssue.mockRestore();
      restore();
    }
  }
);

test("a title typed back to the issue's title while a write of another is out stays in the editor as that write lands, and is sent as the edit ends", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => landing.promise)
    .mockImplementationOnce(async () => ({ ...issue, title: issue.title }));
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    await editTitle(user, "Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    await waitFor(() => expect(editTitleButton()).toHaveFocus());

    await user.click(editTitleButton());
    const reopened = await screen.findByRole("textbox", { name: "Issue title" });
    await waitFor(() => expect(reopened).toHaveFocus());
    await user.clear(reopened);
    await user.keyboard(issue.title);
    expect(reopened).toHaveValue(issue.title);

    await act(async () => {
      landing.resolve({ ...issue, title: "Review the plan" });
      await landing.promise;
    });
    await titleLanded(queryClient, "Review the plan");
    expect(reopened).toHaveValue(issue.title);

    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: issue.title }, keyedAttempt);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a space typed after a saved title while its write is out stays in the open editor as that write lands and another reader sets a title", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementationOnce(() => landing.promise);
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    await editTitle(user, "a");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "a" }, keyedAttempt);
    await waitFor(() => expect(editTitleButton()).toHaveFocus());

    const { editor } = await openTitleEditor(user, "a");
    await user.keyboard("{End} ");
    expect(editor).toHaveValue("a ");

    await act(async () => {
      landing.resolve({ ...issue, title: "a" });
      await landing.promise;
    });
    await titleLanded(queryClient, "a");
    const landed = (editor as HTMLTextAreaElement).value;
    titleWrittenElsewhere(queryClient, "Plan the review");
    expect({ landed, renamed: (editor as HTMLTextAreaElement).value }).toEqual({
      landed: "a ",
      renamed: "a ",
    });
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a title typed back to the issue's title and ended while a write of another is out is sent once that write lands", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => landing.promise)
    .mockImplementationOnce(async () => ({ ...issue, title: issue.title }));
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { heading } = await editTitle(user, "Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    await waitFor(() => expect(editTitleButton()).toHaveFocus());

    const { editor: reopened } = await openTitleEditor(user, "Review the plan");
    await user.clear(reopened);
    await user.keyboard(issue.title);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(editTitleButton()).toHaveFocus());
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await act(async () => {
      landing.resolve({ ...issue, title: "Review the plan" });
      await landing.promise;
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: issue.title }, keyedAttempt);
    await titleLanded(queryClient, issue.title);
    expect(heading).toHaveTextContent(/^Review the spec$/);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("an edit ended with nothing typed while a title's write is out leaves the heading on that title, and Retry sends it once that write is refused", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => landing.promise)
    .mockImplementationOnce(async () => ({ ...issue, title: "Review the plan" }));
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { heading } = await editTitle(user, "Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    await waitFor(() => expect(editTitleButton()).toHaveFocus());

    const { editor: reopened } = await openTitleEditor(user, "Review the plan");
    expect(reopened).toHaveValue("Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(editTitleButton()).toHaveFocus());
    expect(heading).toHaveTextContent(/^Review the plan$/);
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await act(async () => {
      landing.reject(new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" }));
      await landing.promise.catch(() => undefined);
    });
    await screen.findByText("Could not update this issue.");
    expect(heading).toHaveTextContent(/^Review the plan$/);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith(
      "CORE-1",
      { title: "Review the plan" },
      keyedAttempt
    );
    await titleLanded(queryClient, "Review the plan");
    expect(heading).toHaveTextContent(/^Review the plan$/);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a title an edit ended with nothing typed while its write was out stays the reader's after that write is refused and a status pick lands, and Retry sends it", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => landing.promise)
    .mockImplementationOnce(async () => ({ ...issue, status: "in_progress" }))
    .mockImplementationOnce(async () => ({
      ...issue,
      status: "in_progress",
      title: "Review the plan",
    }));
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { heading } = await editTitle(user, "Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(editTitleButton()).toHaveFocus());
    await openTitleEditor(user, "Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(editTitleButton()).toHaveFocus());

    await act(async () => {
      landing.reject(new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" }));
      await landing.promise.catch(() => undefined);
    });
    await screen.findByText("Could not update this issue.");
    expect(heading).toHaveTextContent(/^Review the plan$/);

    await pickIn(user, () => screen.getByRole("combobox", STATUS), "In progress");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "in_progress" }, keyedAttempt)
    );
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(["issue", "CORE-1"])?.status).toBe(
        "in_progress"
      )
    );
    expect(heading).toHaveTextContent(/^Review the plan$/);

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(3));
    expect(patchIssue).toHaveBeenLastCalledWith(
      "CORE-1",
      { title: "Review the plan" },
      keyedAttempt
    );
    await titleLanded(queryClient, "Review the plan");
    expect(heading).toHaveTextContent(/^Review the plan$/);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a title draft the reader never touched takes the title a status pick's write lands with, and an edit ended with nothing typed sends no title", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    status: "in_progress",
    title: "Plan the review",
  });
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const heading = await screen.findByRole("heading", { level: 1, name: issue.title });
    await screen.findByRole("combobox", STATUS);
    await pickIn(user, () => screen.getByRole("combobox", STATUS), "In progress");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "in_progress" }, keyedAttempt)
    );
    await titleLanded(queryClient, "Plan the review");
    expect(heading).toHaveTextContent(/^Plan the review$/);

    const { editor } = await openTitleEditor(user, "Plan the review");
    expect(editor).toHaveValue("Plan the review");
    await endTitleEditByPress(user);
    expect(heading).toHaveTextContent(/^Plan the review$/);
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a status pick that lands while a title saved after it waits behind it leaves the reopened editor on that title, and nothing sends a title again", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const pick = Promise.withResolvers<IssueDetails>();
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => pick.promise)
    .mockImplementationOnce(() => landing.promise);
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    await screen.findByRole("combobox", STATUS);
    await pickIn(user, () => screen.getByRole("combobox", STATUS), "In progress");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "in_progress" }, keyedAttempt)
    );
    const { heading } = await editTitle(user, "Review the plan");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(editTitleButton()).toHaveFocus());
    expect(patchIssue).toHaveBeenCalledTimes(1);

    const { editor: reopened } = await openTitleEditor(user, "Review the plan");
    await user.keyboard("s{Backspace}");
    expect(reopened).toHaveValue("Review the plan");

    await act(async () => {
      pick.resolve({ ...issue, status: "in_progress" });
      await pick.promise;
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith(
      "CORE-1",
      { title: "Review the plan" },
      keyedAttempt
    );
    expect(reopened).toHaveValue("Review the plan");
    await endTitleEditByPress(user);
    expect(heading).toHaveTextContent(/^Review the plan$/);

    await act(async () => {
      landing.resolve({ ...issue, status: "in_progress", title: "Review the plan" });
      await landing.promise;
    });
    await titleLanded(queryClient, "Review the plan");
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(heading).toHaveTextContent(/^Review the plan$/);
    expect(patchIssue).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a page hidden with the title's editor open sends its changed draft once, and neither a window blur after it nor the end of the edit sends it again", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const refusal = "CORE-1 is closed; reopen it first";
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(409, { code: "ISSUE_CLOSED", error: refusal })
  );
  const view = renderHeader();

  try {
    const { editor } = await editTitle(user, "Review the plan");
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    try {
      act(() => {
        document.dispatchEvent(new Event("visibilitychange"));
      });
      await screen.findByText(refusal);
      expect(patchIssue).toHaveBeenCalledTimes(1);
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
      expect(editor).toBeInTheDocument();
      expect(editor).toHaveValue("Review the plan");
      expect(editor).toHaveFocus();

      blurWindow(editor);
      expect(editor).toHaveValue("Review the plan");
    } finally {
      Reflect.deleteProperty(document, "visibilityState");
    }
    returnToWindow();
    await waitFor(() => expect(editor).toHaveFocus());
    await endTitleEditByPress(user);
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a focus moved while the window is away ends the title's edit as the reader comes back and sends the draft once", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, title: "Review the plan" });
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { editor } = await editTitle(user, "Review the plan");
    const control = screen.getByRole("button", { name: "Issue actions" });
    blurWindow(editor, () => {
      act(() => control.focus());
      act(() => {
        queryClient.setQueryData<IssueDetails>(
          ["issue", "CORE-1"],
          (current) => current && { ...current, updated_at: "2026-09-12T10:00:00Z" }
        );
      });
    });
    expect(control).toHaveFocus();
    expect(editor).toBeInTheDocument();
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);

    returnToWindow();
    await waitFor(() =>
      expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument()
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test.each([
  ["while the window is away", false],
  ["after the reader came back and typed more", true],
] as const)(
  "an issue closed %s ends the title's edit and keeps only the draft the switch sent",
  async (_when, typedMore) => {
    const user = userEvent.setup();
    const restore = stubHeader(issue);
    const patchIssue = answerIssuePatches().mockResolvedValue({
      ...issue,
      title: "Review the plan",
    });
    const queryClient = headerClient();
    const view = renderHeader("/issues/CORE-1", queryClient);
    const closeIssue = () =>
      act(() => {
        queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], {
          ...issue,
          closed_at: "2026-09-12T10:00:00Z",
          status: "done",
          title: "Review the plan",
        });
      });

    try {
      const { editor, heading } = await editTitle(user, "Review the plan");
      const comeBack = leaveWindow(editor);
      try {
        await titleLanded(queryClient, "Review the plan");
        if (!typedMore) closeIssue();
      } finally {
        comeBack();
      }
      if (typedMore) {
        returnToWindow();
        await user.keyboard(" today");
        expect(editor).toHaveValue("Review the plan today");
        closeIssue();
      }
      await waitFor(() =>
        expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument()
      );
      expect(heading).toHaveTextContent(/^Review the plan$/);
      expect(patchIssue).toHaveBeenCalledTimes(1);
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    } finally {
      view.unmount();
      patchIssue.mockRestore();
      restore();
    }
  }
);

test("a title a switch sent that Dispatch refuses because the issue was closed meanwhile leaves the heading on the issue's title", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const refusal = "CORE-1 is closed; reopen it first";
  const landing = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockImplementation(() => landing.promise);
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { editor, heading } = await editTitle(user, "Review the plan");
    blurWindow(editor, () => {
      act(() => {
        queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], {
          ...issue,
          closed_at: "2026-09-12T10:00:00Z",
          status: "done",
        });
      });
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { title: "Review the plan" }, keyedAttempt);
    await waitFor(() =>
      expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument()
    );
    expect(heading).toHaveTextContent(/^Review the plan$/);

    await act(async () => {
      landing.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: refusal }));
      await landing.promise.catch(() => undefined);
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(heading).toHaveTextContent(/^Review the spec$/);
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test.each([
  ["Escape", "isComposing"],
  ["Enter", "isComposing"],
  ["Escape", "keyCode 229"],
  ["Enter", "keyCode 229"],
] as const)(
  "an %s that ends an IME composition, marked by %s, leaves the title's editor open with its draft and sends no write",
  async (key, mark) => {
    const user = userEvent.setup();
    const restore = stubHeader(issue);
    const patchIssue = answerIssuePatches().mockResolvedValue({
      ...issue,
      title: "Review the plan",
    });
    const view = renderHeader();

    try {
      const { editor, heading } = await editTitle(user, "Review the plan");
      pressInputMethodKey(editor, key, mark === "isComposing" ? COMPOSING : KEY_CODE_229);
      expect(editor).toBeInTheDocument();
      expect(editor).toHaveValue("Review the plan");
      expect(editor).toHaveFocus();
      expect(patchIssue).not.toHaveBeenCalled();

      await user.keyboard(`{${key}}`);
      await waitFor(() => expect(editTitleButton()).toHaveFocus());
      expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
      if (key === "Escape") {
        expect(heading).toHaveTextContent(issue.title);
        expect(patchIssue).not.toHaveBeenCalled();
      } else {
        await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
        expect(patchIssue).toHaveBeenCalledWith(
          "CORE-1",
          { title: "Review the plan" },
          keyedAttempt
        );
      }
    } finally {
      view.unmount();
      patchIssue.mockRestore();
      restore();
    }
  }
);

async function openIssueActionsByKey(user: UserEvent): Promise<{
  control: HTMLElement;
  first: HTMLElement;
  menu: HTMLElement;
}> {
  const control = await screen.findByRole("button", { name: "Issue actions" });
  act(() => control.focus());
  await user.keyboard("{Enter}");
  const menu = await screen.findByRole("menu", { name: "Issue actions" });
  const [first] = within(menu).getAllByRole("menuitem");
  if (first === undefined) throw new Error("the actions menu holds no action");
  await waitFor(() => expect(first).toHaveFocus());
  expect(control).toHaveAttribute("aria-expanded", "true");
  return { control, first, menu };
}

test("Issue actions is the shared menu: arrows, End, Home and a name move in it, and Escape gives the focus back", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const view = renderHeader();

  try {
    const { control, first, menu } = await openIssueActionsByKey(user);
    expect(control).toHaveAttribute("aria-haspopup", "menu");
    const items = within(menu).getAllByRole("menuitem");
    expect(items.map((item) => item.textContent)).toEqual([
      CONTROL_LABELS.set_parent,
      CONTROL_LABELS.agents_following,
      CONTROL_LABELS.copy_reference,
      CONTROL_LABELS.graph,
    ]);
    const [, agents, , graph] = items;
    for (const [keys, reached] of [
      ["{ArrowDown}", agents],
      ["{End}", graph],
      ["{ArrowDown}", first],
      ["{ArrowUp}", graph],
      ["{Home}", first],
      ["age", agents],
    ] as const) {
      await user.keyboard(keys);
      await waitFor(() => expect(document.activeElement, keys).toBe(reached ?? null));
    }
    await user.keyboard("{Escape}");
    await waitFor(() => expect(control).toHaveFocus());
    expect(control).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

test.each([
  ["Tab", false],
  ["Shift+Tab", true],
])("%s shuts the actions menu", async (_key, shift) => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const view = renderHeader();

  try {
    const { control } = await openIssueActionsByKey(user);
    await user.tab({ shift });
    await waitFor(() => expect(control).toHaveAttribute("aria-expanded", "false"));
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    restore();
  }
});

test("the actions menu shuts once a focus moved by code goes to a control outside it", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const view = renderHeader();

  try {
    const { control } = await openIssueActionsByKey(user);
    const status = within(screen.getByTestId("issue-state-actions")).getByRole("combobox", STATUS);
    act(() => status.focus());
    await waitFor(() => expect(control).toHaveAttribute("aria-expanded", "false"));
    await afterFrameAndTasks();
    expect(status).toHaveFocus();
  } finally {
    view.unmount();
    restore();
  }
});

test("an input method's Escape in the title's editor leaves the actions menu open, and a plain Escape closes it", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const view = renderHeader();

  try {
    const { control, first } = await openIssueActionsByKey(user);
    act(() => first.blur());
    expect(document.activeElement).toBe(document.body);
    await user.keyboard("e");
    const editor = await screen.findByRole("textbox", { name: "Issue title" });
    await waitFor(() => expect(editor).toHaveFocus());
    expect(control, "the title's editor closed the menu").toHaveAttribute("aria-expanded", "true");

    expect(
      pressAsInputMethod(editor, "Escape", {
        beforePlain: () => {
          expect(control, "an input method's Escape closed the menu").toHaveAttribute(
            "aria-expanded",
            "true"
          );
          expect(editor, "an input method's Escape took the focus from the editor").toHaveFocus();
        },
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    await waitFor(() => expect(control).toHaveAttribute("aria-expanded", "false"));
  } finally {
    view.unmount();
    restore();
  }
});

test.each([
  ["Enter", "{Enter>6/}"],
  ["Space", "[Space>6/]"],
])("%s held down on the pin pins the issue once and leaves the focus on it", async (_key, held) => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const saved = { dismissed: [], last_read_seq: 0, pinned: true, seq: 1 };
  const putIssueState = spyOn(api, "putIssueState").mockResolvedValue(saved);
  const myState = spyOn(api, "getMyState").mockImplementation(async () => ({
    "CORE-1":
      putIssueState.mock.calls.length === 0
        ? { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 }
        : saved,
  }));
  const view = renderHeader();

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const pin = screen.getByRole("button", { name: CONTROL_LABELS.pin_issue });
    act(() => pin.focus());
    await user.keyboard(held);
    await waitFor(() => expect(pin).toHaveAccessibleName(CONTROL_LABELS.unpin_issue));
    await afterFrameAndTasks();
    expect(putIssueState).toHaveBeenCalledTimes(1);
    expect(putIssueState).toHaveBeenCalledWith("CORE-1", { pinned: true }, keyedAttempt);
    expect(pin).toHaveFocus();
    expect(pin).toHaveAccessibleName(CONTROL_LABELS.unpin_issue);
  } finally {
    view.unmount();
    myState.mockRestore();
    putIssueState.mockRestore();
    restore();
  }
});

test.each([
  CONTROL_LABELS.set_parent,
  CONTROL_LABELS.agents_following,
  CONTROL_LABELS.copy_reference,
  CONTROL_LABELS.graph,
])("typing %s in Issue actions goes to that action and presses nothing", async (name) => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const putIssueState = spyOn(api, "putIssueState");
  const patchIssue = answerIssuePatches();
  const view = renderHeader();

  try {
    const { control, menu } = await openIssueActionsByKey(user);
    await user.keyboard(name);
    await afterFrameAndTasks();
    expect(within(menu).getByRole("menuitem", { name })).toHaveFocus();
    expect(control).toHaveAttribute("aria-expanded", "true");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByTestId("issue-following")).not.toBeInTheDocument();
    expect(screen.queryByText(ANSWER_LINES.copied)).not.toBeInTheDocument();
    expect(putIssueState).not.toHaveBeenCalled();
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    putIssueState.mockRestore();
    patchIssue.mockRestore();
    restore();
  }
});

test("an action whose words change while Issue actions is open is found by its new name, and the typed space presses nothing", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const putIssueState = spyOn(api, "putIssueState");
  const patchIssue = answerIssuePatches();
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    const { control, menu } = await openIssueActionsByKey(user);
    const agents = within(menu).getByRole("menuitem", { name: CONTROL_LABELS.agents_following });
    await user.keyboard("{ArrowDown}");
    await waitFor(() => expect(agents).toHaveFocus());
    act(() => {
      queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], { ...issue, parent: "CORE-2" });
    });
    const edit = await within(menu).findByRole("menuitem", { name: CONTROL_LABELS.edit_parent });
    await user.keyboard(CONTROL_LABELS.edit_parent);
    await afterFrameAndTasks();
    expect(
      screen.queryByTestId("issue-following"),
      "the typed space pressed Agents following"
    ).not.toBeInTheDocument();
    expect(patchIssue).not.toHaveBeenCalled();
    expect(putIssueState).not.toHaveBeenCalled();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(control).toHaveAttribute("aria-expanded", "true");
    expect(edit).toHaveFocus();
  } finally {
    view.unmount();
    putIssueState.mockRestore();
    patchIssue.mockRestore();
    restore();
  }
});

function AddressLine(): ReactNode {
  const { pathname, search } = useLocation();
  return <p data-testid="address">{`${pathname}${search}`}</p>;
}

test("Issue actions opens the thread that holds the issue's check-in, and offers nothing where no check-in stands", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const getIssueCheckIn = spyOn(api, "getIssueCheckIn").mockResolvedValue({ check_in: null });
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient, <AddressLine />);

  try {
    await waitFor(() => expect(getIssueCheckIn).toHaveBeenCalledWith("CORE-1"));
    await openIssueActions();
    await screen.findByRole("menuitem", { name: CONTROL_LABELS.agents_following });
    expect(
      screen.queryByRole("menuitem", { name: CONTROL_LABELS.see_check_in })
    ).not.toBeInTheDocument();

    getIssueCheckIn.mockResolvedValue({ check_in: issueCheckIn("comment-1") });
    await act(() => queryClient.invalidateQueries());
    await user.click(await screen.findByRole("menuitem", { name: CONTROL_LABELS.see_check_in }));
    expect(screen.getByTestId("address")).toHaveTextContent(
      "/issues/CORE-1/threads/comment-1?threads=1"
    );
  } finally {
    view.unmount();
    getIssueCheckIn.mockRestore();
    restore();
  }
});

test("on a closed issue the parent's action is refused and says why", async () => {
  const user = userEvent.setup();
  const restore = stubHeader({ ...issue, closed_at: "2026-09-12T10:00:00Z", status: "done" });
  const view = renderHeader();

  try {
    await openIssueActions();
    const parent = screen.getByRole("menuitem", { name: CONTROL_LABELS.set_parent });
    expect(parent).toHaveAttribute("aria-disabled", "true");
    expect(parent).toHaveAccessibleDescription(STATE_LINES.closed);
    await user.click(parent);
    act(() => parent.focus());
    await user.keyboard("{Enter}[Space]");
    expect(screen.getByRole("menu", { name: "Issue actions" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Reopen into Backlog" })).not.toHaveAttribute(
      "aria-disabled"
    );
  } finally {
    view.unmount();
    restore();
  }
});

function subscriber(session: string, title: string): Subscriber {
  return {
    last_seen: Date.parse("2026-11-15T10:00:00Z"),
    live: false,
    removable: true,
    session_id: session,
    title,
    topics: ["dispatch.issue.CORE-1"],
  };
}

test("Agents following in Issue actions reads the issue's agents only once pressed, lists them under the first line, and then counts them", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({
    rows: [subscriber("planner", "Planner"), subscriber("reviewer", "Reviewer")],
  });
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await openIssueActions();
    const agents = screen.getByRole("menuitem", { name: CONTROL_LABELS.agents_following });
    expect(getIssueSubscribers, "the page read the agents before the press").not.toHaveBeenCalled();
    expect(screen.queryByTestId("issue-following")).not.toBeInTheDocument();

    await user.click(agents);
    const following = await screen.findByTestId("issue-following");
    await waitFor(() => expect(within(following).getAllByRole("listitem")).toHaveLength(2));
    expect(within(following).getByText("Planner")).toBeInTheDocument();
    expect(within(following).getByText("Reviewer")).toBeInTheDocument();
    expect(getIssueSubscribers).toHaveBeenCalledTimes(1);
    expect(getIssueSubscribers).toHaveBeenCalledWith("CORE-1");
    expect(
      following.compareDocumentPosition(screen.getByTestId("issue-identity")) &
        Node.DOCUMENT_POSITION_PRECEDING
    ).toBeTruthy();

    await openIssueActions();
    expect(
      await screen.findByRole("menuitem", { name: `${CONTROL_LABELS.agents_following} (2)` })
    ).toBeInTheDocument();
    expect(getIssueSubscribers).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
    restore();
  }
});

test("an agent that another session unsubscribes takes its focused Unsubscribe away and leaves the focus on the page, not on Pin", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({
    rows: [subscriber("planner", "Planner")],
  });
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    await openIssueActions();
    await user.click(screen.getByRole("menuitem", { name: CONTROL_LABELS.agents_following }));
    const following = await screen.findByTestId("issue-following");
    const unsubscribe = await within(following).findByRole("button", { name: "Unsubscribe" });
    act(() => unsubscribe.focus());
    expect(unsubscribe).toHaveFocus();

    getIssueSubscribers.mockResolvedValue({ rows: [subscriber("reviewer", "Reviewer")] });
    await act(() => queryClient.invalidateQueries());
    await within(following).findByText("Reviewer");
    expect(unsubscribe).not.toBeInTheDocument();
    await act(() => new Promise((settled) => setTimeout(settled, 20)));
    expect(document.body).toHaveFocus();
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
    restore();
  }
});

test.each([
  { name: "outside a writing box, the box opens again", writing: false },
  { name: "in a writing box, Issue actions is marked until the box opens", writing: true },
])(
  "a failed read of the agents that lands after Agents following was shut reaches the reader: $name",
  async ({ writing }) => {
    const user = userEvent.setup();
    const restore = stubHeader(issue);
    let refuse: (error: Error) => void = () => undefined;
    const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(
      () =>
        new Promise<SubscriberList>((_resolve, reject) => {
          refuse = reject;
        })
    );
    const queryClient = headerClient();
    const view = renderHeader("/issues/CORE-1", queryClient, <input aria-label="Draft" />);

    try {
      await screen.findByRole("heading", { level: 1, name: issue.title });
      await openIssueActions();
      await user.click(screen.getByRole("menuitem", { name: CONTROL_LABELS.agents_following }));
      const following = await screen.findByTestId("issue-following");
      await waitFor(() => expect(getIssueSubscribers).toHaveBeenCalledTimes(1));
      await openIssueActions();
      await user.click(
        await screen.findByRole("menuitem", { name: CONTROL_LABELS.agents_following })
      );
      await waitFor(() => expect(following).not.toBeVisible());
      if (writing) act(() => screen.getByRole("textbox", { name: "Draft" }).focus());

      await act(async () => {
        refuse(new ApiError(500, { code: "unavailable", error: "unavailable" }));
      });
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));

      if (writing) {
        expect(following, "the box opened over the reader's writing").not.toBeVisible();
        expect(
          screen.getByRole("button", { name: "Issue actions" }),
          "Issue actions does not say that something failed"
        ).toHaveAttribute("aria-description", "1 failed");
        expect(screen.getByRole("textbox", { name: "Draft" })).toHaveFocus();
        await openIssueActions();
        await user.click(
          await screen.findByRole("menuitem", { name: CONTROL_LABELS.agents_following })
        );
      }
      await waitFor(() =>
        expect(following, "the failed read did not reach the reader").toBeVisible()
      );
      expect(
        within(following).getByText(STATE_LINES.subscribers_unreadable, { exact: false })
      ).toBeVisible();
      expect(screen.getByRole("button", { name: "Issue actions" })).not.toHaveAttribute(
        "aria-description",
        "1 failed"
      );
    } finally {
      view.unmount();
      getIssueSubscribers.mockRestore();
      restore();
    }
  }
);

test.each([
  { name: "outside a writing box", writing: false },
  { name: "in a writing box", writing: true },
])(
  "a failed read of the agents that nobody asked for here neither opens nor marks Agents following: $name",
  async ({ writing }) => {
    const user = userEvent.setup();
    const restore = stubHeader(issue);
    const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
    const queryClient = headerClient();
    const view = renderHeader("/issues/CORE-1", queryClient, <input aria-label="Draft" />);

    try {
      await screen.findByRole("heading", { level: 1, name: issue.title });
      if (writing) act(() => screen.getByRole("textbox", { name: "Draft" }).focus());
      await act(async () => {
        await queryClient.prefetchQuery({
          queryFn: () =>
            Promise.reject(new ApiError(503, { code: "unavailable", error: "unavailable" })),
          queryKey: ["subscribers", "CORE-1"],
          retry: false,
        });
      });
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));

      expect(
        screen.queryByTestId("issue-following"),
        "a read nobody asked for put Agents following on the page"
      ).toBeNull();
      expect(
        screen.getByRole("button", { name: "Issue actions" }),
        "a read nobody asked for marked Issue actions"
      ).not.toHaveAttribute("aria-description", "1 failed");
      expect(getIssueSubscribers).not.toHaveBeenCalled();

      await openIssueActions();
      await user.click(
        await screen.findByRole("menuitem", { name: CONTROL_LABELS.agents_following })
      );
      await waitFor(() =>
        expect(
          screen.getByTestId("issue-following"),
          "the first press on Agents following did not open it"
        ).toBeVisible()
      );
    } finally {
      view.unmount();
      getIssueSubscribers.mockRestore();
      restore();
    }
  }
);

test("Copy reference in Issue actions copies the issue's reference and says it did", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const view = renderHeader();

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    await openIssueActions();
    await user.click(screen.getByRole("menuitem", { name: CONTROL_LABELS.copy_reference }));
    expect(
      await within(screen.getByTestId("issue-identity")).findByText(ANSWER_LINES.copied)
    ).toBeInTheDocument();
    expect(await navigator.clipboard.readText()).toBe("dispatch://CORE-1");
  } finally {
    view.unmount();
    restore();
  }
});

test("the actions menu stays open as the window loses the focus from one of its actions", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const view = renderHeader();

  try {
    const { control, first: action } = await openIssueActionsByKey(user);
    blurWindow(action);
    expect(action).toHaveFocus();
    expect(control).toHaveAttribute("aria-expanded", "true");
  } finally {
    view.unmount();
    restore();
  }
});

const issueWithOpenChild: IssueDetails = {
  ...issue,
  children: [
    {
      active_at: "2026-09-09T00:00:00Z",
      blockers: [],
      external_links: [],
      key: "CORE-2",
      status: "todo",
      subtree_done: 0,
      subtree_total: 1,
      title: "Open child",
    },
  ],
  progress: { tasks: null, children: { done: 0, total: 1 } },
};

test("a close the rule would refuse asks the question, Keep as it is writes nothing, and a pick of another status goes with no dry run", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issueWithOpenChild);
  const statusChanges = answerStatusChanges().mockImplementation(async (_key, input) => {
    if (input.include_children === true || input.unlink_children === true) {
      return new Promise<StatusChangeAnswer>(() => {});
    }
    throw fixtureRefusal("conflict");
  });
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issueWithOpenChild,
    status: "backlog",
  });
  const view = renderHeader();

  try {
    const status = await screen.findByRole("combobox", STATUS);
    await user.click(screen.getByRole("button", { name: "Close issue" }));
    const question = await screen.findByRole("dialog", { name: "Move CORE-1 to Done?" });
    expect(patchIssue).not.toHaveBeenCalled();

    await user.click(within(question).getByRole("button", { name: "Keep as it is" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(status).toHaveTextContent(/^Todo$/);
    expect(patchIssue).not.toHaveBeenCalled();

    const checked = statusChanges.mock.calls.length;
    await pickIn(user, () => status, "Backlog");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
    );
    expect(statusChanges.mock.calls.slice(checked)).toEqual([]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a letter typed over the closed Status picks the status that starts with it at once", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, status: "backlog" });
  const view = renderHeader();

  try {
    const status = await screen.findByRole("combobox", STATUS);
    act(() => status.focus());
    await afterFrameAndTasks();
    await user.keyboard("b");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
    expect(status).toHaveAttribute("aria-expanded", "false");
    expect(status).toHaveFocus();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test.each(COMPOSITION_MARKS)(
  "a letter that an input method takes, marked by %s, writes nothing over the closed Status; the same letter alone does",
  async (_mark, form) => {
    const user = userEvent.setup();
    const restore = stubHeader(issue);
    const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, status: "backlog" });
    const view = renderHeader();

    try {
      const status = await screen.findByRole("combobox", STATUS);
      act(() => status.focus());
      await afterFrameAndTasks();
      pressInputMethodKey(status, "b", form);
      await afterFrameAndTasks();
      expect(status).toHaveTextContent(/^Todo$/);
      expect(patchIssue).not.toHaveBeenCalled();

      await user.keyboard("b");
      await waitFor(() =>
        expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
      );
      expect(patchIssue).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      patchIssue.mockRestore();
      restore();
    }
  }
);

test("a letter held down over the closed Status writes one status", async () => {
  const user = userEvent.setup();
  const restore = stubHeader({ ...issue, status: "backlog" });
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, status: "todo" });
  const view = renderHeader();

  try {
    const status = await screen.findByRole("combobox", STATUS);
    act(() => status.focus());
    await afterFrameAndTasks();
    await user.keyboard("{t>4/}");
    await afterFrameAndTasks();
    expect(patchIssue.mock.calls.map(([, input]) => input)).toEqual([{ status: "todo" }]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("an open Status list closes as the issue closes under it, and no report of a status writes one", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const patchIssue = answerIssuePatches();
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);
  const report = (status: IssueDetails["status"]) =>
    act(() => {
      queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], (shown) =>
        shown === undefined
          ? shown
          : { ...shown, closed_at: status === "done" ? "2026-09-12T10:00:00Z" : null, status }
      );
    });

  try {
    const status = await screen.findByRole("combobox", STATUS);
    await user.click(status);
    await waitFor(() => expect(status).toHaveAttribute("aria-expanded", "true"));
    report("done");
    await waitFor(() => expect(status).toHaveAttribute("aria-expanded", "false"));
    expect(status).toHaveTextContent(/^Done$/);
    report("backlog");
    await waitFor(() => expect(status).toHaveTextContent(/^Backlog$/));
    await afterFrameAndTasks();
    expect(status).toHaveAttribute("aria-expanded", "false");
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a close whose dry run is refused for another reason says why, and the status stays", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issueWithOpenChild);
  const refusal = fixtureRefusal("stale");
  answerStatusChanges().mockRejectedValue(refusal);
  const patchIssue = answerIssuePatches();
  const view = renderHeader();

  try {
    const status = await screen.findByRole("combobox", STATUS);
    await user.click(screen.getByRole("button", { name: "Close issue" }));
    expect(
      await screen.findByText(`Couldn't change the status of CORE-1 — ${refusal.message}`)
    ).toHaveAttribute("role", "alert");
    expect(status).toHaveTextContent(/^Todo$/);
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a status pick while a close's dry run is out shows at once, and both are written in order", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issueWithOpenChild);
  const firstCheck = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerStatusChanges().mockImplementation(() => firstCheck.promise);
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) => ({
    ...issueWithOpenChild,
    status: input.status ?? issueWithOpenChild.status,
  }));
  const view = renderHeader();

  try {
    const status = await screen.findByRole("combobox", STATUS);
    await user.click(screen.getByRole("button", { name: "Close issue" }));
    await waitFor(() => expect(statusChanges).toHaveBeenCalledTimes(1));
    await pickIn(user, () => status, "Needs review");
    expect(status).toHaveTextContent(/^Needs review$/);
    expect(statusChanges).toHaveBeenCalledTimes(1);
    expect(patchIssue).not.toHaveBeenCalled();

    await act(async () => {
      firstCheck.resolve(fixtureAnswer("dry-run"));
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue.mock.calls.map(([, input]) => input)).toEqual([
      { status: "done" },
      { status: "needs_review" },
    ]);
    expect(statusChanges.mock.calls.map(([, input]) => input)).toEqual([
      { dry_run: true, status: "done" },
    ]);
    await waitFor(() => expect(status).toHaveTextContent(/^Needs review$/));
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("the header links the issue's pull request by its number and its state", async () => {
  for (const [state, word] of [
    ["open", PULL_REQUEST_STATE_WORDS.open],
    ["merged", PULL_REQUEST_STATE_WORDS.merged],
    ["closed", PULL_REQUEST_STATE_WORDS.closed],
  ] as const) {
    const url = `https://github.com/cybermonklabs/legion/pull/5545`;
    const restore = stubHeader({
      ...issue,
      open_asks: [{ ...openIssueAsk, last_reply: null, waiting_on: "human" }],
      pull_request: { number: 5545, repo: "cybermonklabs/legion", state, url },
    });
    const view = renderHeader("/issues/CORE-1");
    try {
      const line = await screen.findByTestId("issue-state-actions");
      const links = within(line).getAllByRole("link");
      expect(links).toHaveLength(1);
      const link = links[0];
      expect(link).toHaveAttribute("href", url);
      expect(link).toHaveTextContent(`#5545`);
      expect(link).toHaveTextContent(word);
      const priority = within(line).getByRole("button", { name: pickNamed("Priority of CORE-1") });
      const count = within(line).getByTestId("issue-whose-turn");
      expect(
        priority.compareDocumentPosition(link) & Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
      expect(link.compareDocumentPosition(count) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    } finally {
      view.unmount();
      restore();
    }
  }
});

test("an issue with no pull request draws no link", async () => {
  const restore = stubHeader({ ...issue, pull_request: undefined });
  const view = renderHeader("/issues/CORE-1");
  try {
    const line = await screen.findByTestId("issue-state-actions");
    expect(within(line).queryAllByRole("link")).toEqual([]);
  } finally {
    view.unmount();
    restore();
  }
});
