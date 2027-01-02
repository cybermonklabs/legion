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
import { deadlineFor } from "@legion/test-fixtures/deadline";
import { timeLeft } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event has no form for the events the title's and the actions group's cases send: a blur of the window and its focus as the reader comes back.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom";
import { COMPOSITION_MARKS } from "../../__tests__/composition-marks";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, nextFrame } from "../../__tests__/frames";
import { expectWords, pressHeld } from "../../__tests__/held-press";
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
import { installResizeObserver } from "../../__tests__/scroll-box";
import { answerArtifactReviews, answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { issueQuery, userStateQuery } from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap, useKeymapScope } from "../../hooks/keymap";
import * as waitingItems from "../dashboard/useWaitingItems";
import {
  answerStatusChanges,
  fixtureAnswer,
  fixtureRefusal,
} from "../issue/parent-status/status-change-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssuePath } from "../refs/page-routes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { ACTION_WORDS } from "./approval-chip-box";
import { producingMessages } from "./contents-entries";
import { PIN_CONTROL } from "./HeaderActs";
import { ContentsList } from "./IssueContents";
import { SCROLLED_TITLE_ATTRIBUTE } from "./IssueIdentityRow";
import { HeaderLabels, LABELS_MEASURE } from "./IssuePropertiesRow";
import type { TreeNode } from "./issue-tree";
import { ANSWER_LINES, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { PULL_REQUEST_STATE_WORDS } from "./page-words-n";
import { lineNamesOf } from "./projection-fixture";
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
    expect(screen.getByText(CONTROL_LABELS.not_requested)).toBeInTheDocument();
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
    expect(screen.queryByText(CONTROL_LABELS.not_requested)).not.toBeInTheDocument();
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

test("a preset switch draws the header's properties line no more", async () => {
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
    expect(draws.mock.calls.length, "the preset switch drew the properties line again").toBe(drawn);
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
  const view = renderHeader("/issues/CORE-1/conversation");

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
    expect(within(stateActions).getByRole("button", { name: "Awaiting approval" })).not.toBeNull();
    expect(within(stateActions).getByRole("button", { name: "Approve" })).not.toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

const unwrittenSteps: ApprovalGateLine[] = [
  { approval: null, artifact_id: null, step: "criteria" },
];

test("the header draws a gated root issue's steps where the header's one chip sat", async () => {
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
  const listProjects = spyOn(api, "listProjects");
  const view = renderHeader("/issues/CORE-1/conversation");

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
    expect(listProjects).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listProjects.mockRestore();
    restore();
  }
});

test("the header draws the steps of a root whose parent is in another project", async () => {
  const restore = stubHeader({
    ...issue,
    approval_gate: [
      ...unwrittenSteps,
      { approval: null, artifact_id: issue.primary_artifact_id, step: "spec" },
    ],
    parent: "OTHR-6",
  });
  const listProjects = spyOn(api, "listProjects");
  const view = renderHeader("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const stateActions = screen.getByTestId("issue-state-actions");
    const steps = await within(stateActions).findByTestId("issue-approval-steps");
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["criteria", "spec"]);
    expect(listProjects).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listProjects.mockRestore();
    restore();
  }
});

test("the header keeps the primary document's chip when no gated step reviews it", async () => {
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
  const listProjects = spyOn(api, "listProjects");
  const view = renderHeader("/issues/CORE-1/conversation");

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
    expect(listProjects).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listProjects.mockRestore();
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

test.each([
  ["Pin issue", "Pin", { name: "Pinning issue…", words: "Pinning…" }, false],
  ["Unpin issue", "Unpin", { name: "Unpinning issue…", words: "Unpinning…" }, true],
] as const)(
  "the header's %s says what was pressed while its write is out, though the pin is drawn at once, and has its own words back once Dispatch refuses it",
  async (name, words, busy, pinned) => {
    const restore = stubHeader(issue, { dismissed: [], last_read_seq: 0, pinned, seq: 0 });
    const answer = Promise.withResolvers<UserIssueState>();
    const putIssueState = spyOn(api, "putIssueState").mockReturnValue(answer.promise);
    const view = renderHeader();

    try {
      await screen.findByRole("heading", { level: 1, name: issue.title });
      const pin = await screen.findByRole("button", { name });
      await pressHeld(userEvent.setup(), pin, {
        busy,
        name,
        sent: () => putIssueState.mock.calls.length,
      });
      expect(putIssueState).toHaveBeenCalledWith("CORE-1", { pinned: !pinned }, keyedAttempt);

      await act(async () =>
        answer.reject(new ApiError(400, { code: "INVALID_INPUT", error: "refused" }))
      );
      await screen.findByRole("button", { name: "Retry" });
      expectWords(pin, { name, words });
    } finally {
      view.unmount();
      putIssueState.mockRestore();
      restore();
    }
  }
);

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
  expect(retry, `${line} Retry, while its write was out again`).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await user.keyboard("{Enter}");
  await afterFrameAndTasks();
  expect(sent(), `${line} Retry, pressed again while its write was out`).toBe(2);
  expect(whereFocusIs(), `${line} Retry, while its write was out again`).toBe("button Retrying…");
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

test("the header keeps an unrequested draft approval passive", async () => {
  const restore = stubHeader({
    ...issue,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: { carries_version: null, latest_version: 1, state: "draft" },
      },
    ],
  });
  const view = renderHeader("/issues/CORE-1/conversation");

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    expect(
      within(screen.getByTestId("issue-state-actions")).getByText(CONTROL_LABELS.not_requested)
    ).toBeInTheDocument();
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

test("the approval chip's keys press its own actions, and only while those take a press", async () => {
  const user = userEvent.setup();
  const restore = stubHeader({
    ...issue,
    artifacts: [
      {
        ...issue.artifacts[0],
        approval: { carries_version: null, latest_version: 2, state: "stale", version: 1 },
      },
    ],
    open_asks: [approvalAsk()],
  });
  const answered = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockImplementation(() => answered.promise);
  const view = renderHeader();
  const bothApply = () =>
    ["approve", "request-changes"].map(
      (id) => appKeymap.describe().find((key) => key.scope === "issue" && key.id === id)?.enabled
    );

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const stateActions = screen.getByTestId("issue-state-actions");
    const approve = await within(stateActions).findByRole("button", { name: "Approve v2" });
    const requestChanges = within(stateActions).getByRole("button", { name: "Request changes" });
    const chip = stateActions.querySelector<HTMLElement>("[data-approval-artifact]");
    if (chip === null) throw new Error("the header draws no approval chip");

    act(() => editTitleButton().focus());
    expect(bothApply()).toEqual([false, false]);
    await user.keyboard("a");
    expect(createArtifactReview).not.toHaveBeenCalled();

    for (const focused of [chip, approve, requestChanges]) {
      act(() => focused.focus());
      expect(bothApply()).toEqual([true, true]);
    }
    act(() => chip.focus());
    await user.keyboard("{Shift>}R{/Shift}");
    expect(await screen.findByRole("dialog", { name: "Request changes" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Request changes" })).not.toBeInTheDocument()
    );
    expect(document.activeElement).toBe(chip);

    await user.keyboard("a");
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    expect(createArtifactReview).toHaveBeenCalledWith(
      "artifact-1",
      { state: "approved" },
      keyedAttempt
    );
    await waitFor(() => expect(approve).toHaveAttribute("aria-disabled", "true"));
    expect(requestChanges).toHaveAttribute("aria-disabled", "true");
    expect(bothApply()).toEqual([false, false]);
    await user.keyboard("a");
    await user.keyboard("{Shift>}R{/Shift}");
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("dialog", { name: "Request changes" })).not.toBeInTheDocument();
  } finally {
    answered.reject(new Error("the connection dropped"));
    view.unmount();
    createArtifactReview.mockRestore();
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

test("0 to 3 set the priority and Shift+P pins while the outline's Focus branch has the focus", async () => {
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
  const root: TreeNode = {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id: issue.key,
    question: false,
    replaced: false,
    text: issue.title,
    transcluded: false,
    type: "issue",
    waiting: false,
  };
  const view = renderHeader(
    "/issues/CORE-1",
    headerClient(),
    <ContentsList
      focusBranch={false}
      lineNames={lineNamesOf(issue.key)}
      onFocusBranch={() => {}}
      onGo={() => {}}
      producing={producingMessages(root)}
      root={root}
    />
  );

  try {
    await screen.findByRole("heading", { level: 1, name: issue.title });
    const focusBranch = screen.getByRole("switch", { name: CONTROL_LABELS.focus_branch });
    act(() => focusBranch.focus());
    const priorities = [0, 1, 2, 3];
    for (const priority of priorities) {
      await user.keyboard(String(priority));
      await waitFor(() =>
        expect(patchIssue, `${priority} on Focus branch set no priority`).toHaveBeenCalledTimes(
          priority + 1
        )
      );
    }
    expect(patchIssue.mock.calls.map(([, input]) => input.priority)).toEqual(priorities);
    await user.keyboard("{Shift>}P{/Shift}");
    await waitFor(() =>
      expect(putIssueState, "Shift+P on Focus branch sent no pin").toHaveBeenCalledWith(
        "CORE-1",
        { pinned: true },
        keyedAttempt
      )
    );
    expect(focusBranch).toHaveFocus();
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
    expect(pin).toHaveAccessibleName("Pinning issue…");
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
): Promise<{ readonly dialog: HTMLElement; readonly stateActions: HTMLElement }> {
  const stateActions = await screen.findByTestId("issue-state-actions");
  const requestChanges = await within(stateActions).findByRole("button", {
    name: "Request changes",
  });
  act(() => requestChanges.focus());
  await user.keyboard("{Enter}");
  const dialog = await screen.findByRole("dialog", { name: "Request changes" });
  const reason = within(dialog).getByRole("textbox", { name: "Reason" });
  await waitFor(() => expect(reason).toHaveFocus());
  await user.keyboard(CHANGE_REASON);
  return { dialog, stateActions };
}

function headerReviewActions(stateActions: HTMLElement): HTMLElement[] {
  const patterns = Object.values(ACTION_WORDS);
  return within(stateActions)
    .queryAllByRole("button", { hidden: true })
    .filter(
      (button) =>
        patterns.some((pattern) => pattern.test(button.textContent ?? "")) &&
        button.closest('[role="dialog"]') === null
    );
}

function documentChip(stateActions: HTMLElement): HTMLElement {
  const chip = stateActions.querySelector<HTMLElement>('[data-approval-artifact="artifact-1"]');
  if (chip === null) throw new Error("the header draws no approval chip for the document");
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

test("a change request sent by Enter on the dialog's submit leaves the focus on the document's chip", async () => {
  const user = userEvent.setup();
  const { createArtifactReview, restore } = answerChangeRequest();
  const view = renderHeader();

  try {
    const { dialog, stateActions } = await openRequestChanges(user);
    expect(headerReviewActions(stateActions).length).toBe(2);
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
    expect(headerReviewActions(stateActions)).toEqual([]);
    await waitFor(() => expect(documentChip(stateActions)).toHaveFocus());
  } finally {
    view.unmount();
    restore();
  }
});

test("a change request sent by Ctrl+Enter in the dialog's text box leaves the focus on the document's chip", async () => {
  const user = userEvent.setup();
  const { createArtifactReview, restore } = answerChangeRequest();
  const view = renderHeader();

  try {
    const { dialog, stateActions } = await openRequestChanges(user);
    expect(headerReviewActions(stateActions).length).toBe(2);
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
    expect(headerReviewActions(stateActions)).toEqual([]);
    await waitFor(() => expect(documentChip(stateActions)).toHaveFocus());
  } finally {
    view.unmount();
    restore();
  }
});

test("a change request closed by Escape while its write is out leaves the focus on the document's chip once the answer removes Request changes", async () => {
  const user = userEvent.setup();
  const landing = Promise.withResolvers<void>();
  const { createArtifactReview, restore } = answerChangeRequest(landing.promise);
  const view = renderHeader();

  try {
    const { dialog, stateActions } = await openRequestChanges(user);
    expect(headerReviewActions(stateActions).length).toBe(2);
    const requestChanges = headerReviewActions(stateActions).find((action) =>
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
    await waitFor(() => expect(headerReviewActions(stateActions)).toEqual([]));
    await waitFor(() => expect(documentChip(stateActions)).toHaveFocus());
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
  } finally {
    landing.resolve();
    view.unmount();
    restore();
  }
});

test.each(["Cancel", "Escape"])(
  "the Request changes dialog shut by %s after its request was answered elsewhere leaves the focus on the document's chip",
  async (shutBy) => {
    const user = userEvent.setup();
    const restore = stubHeader(awaitingApprovalIssue());
    const queryClient = headerClient();
    const view = renderHeader("/issues/CORE-1", queryClient);

    try {
      const { dialog, stateActions } = await openRequestChanges(user);
      expect(headerReviewActions(stateActions).length).toBe(2);
      act(() => {
        queryClient.setQueryData<IssueDetails>(
          ["issue", "CORE-1"],
          answeredApprovalIssue("approved")
        );
        queryClient.setQueryData(["asks", "CORE-1", "open"], []);
      });
      await waitFor(() => expect(headerReviewActions(stateActions)).toEqual([]));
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
      await waitFor(() => expect(documentChip(stateActions)).toHaveFocus());
    } finally {
      view.unmount();
      restore();
    }
  }
);

test.each(["waits on the reader", "is answered"])(
  "Status keeps the focus and says that it cannot be used as the issue turns closed while the document's request %s, and the chip takes nothing",
  async (request) => {
    const open =
      request === "is answered" ? answeredApprovalIssue("approved") : awaitingApprovalIssue();
    const restore = stubHeader(open);
    const queryClient = headerClient();
    const view = renderHeader("/issues/CORE-1", queryClient);

    try {
      const stateActions = await screen.findByTestId("issue-state-actions");
      const status = within(stateActions).getByRole("combobox", STATUS);
      const chip = documentChip(stateActions);
      expect(headerReviewActions(stateActions).length).toBe(request === "is answered" ? 0 : 2);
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
    ]);
    const [, agents, copy] = items;
    for (const [keys, reached] of [
      ["{ArrowDown}", agents],
      ["{End}", copy],
      ["{ArrowDown}", first],
      ["{ArrowUp}", copy],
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

test("a Status picked while the first is saved goes out after it, and the header ends on the second", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issue);
  const first = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(async () => {
      api.getIssue = async () => ({ ...issue, status: "testing" });
      return { ...issue, status: "testing" };
    });
  const view = renderHeader();
  const sent = () => patchIssue.mock.calls.map(([, input]) => input);

  try {
    const status = await screen.findByRole("combobox", STATUS);
    await pickIn(user, () => status, "In progress");
    await waitFor(() => expect(sent()).toEqual([{ status: "in_progress" }]));
    await pickIn(user, () => status, "Testing");
    await afterFrameAndTasks();
    expect(sent(), "the second pick went out while the first was saved").toHaveLength(1);
    expect(status).toHaveTextContent(/^Testing$/);
    expect(status).toHaveFocus();
    expect(screen.getByText("Saving…")).toBeInTheDocument();

    first.resolve({ ...issue, status: "in_progress" });
    await waitFor(() => expect(sent()).toEqual([{ status: "in_progress" }, { status: "testing" }]));
    await waitFor(() => expect(screen.queryByText("Saving…")).toBeNull());
    expect(status).toHaveTextContent(/^Testing$/);
    expect(status).toHaveFocus();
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

test.each([
  {
    act: "close_issue",
    from: issue,
    picked: "In progress",
    says: ANSWER_LINES.saving_close,
    writes: "done",
  },
  {
    act: "reopen_into_backlog",
    from: { ...issue, closed_at: "2026-09-12T10:00:00Z", status: "done" },
    picked: undefined,
    says: ANSWER_LINES.saving_reopen,
    writes: "backlog",
  },
] as const)(
  "$act stays held and says $says until its own write ends, also when another status is picked meanwhile",
  async ({ act: name, from, picked, says, writes }) => {
    const user = userEvent.setup();
    const restore = stubHeader(from);
    const own = Promise.withResolvers<IssueDetails>();
    const next = Promise.withResolvers<IssueDetails>();
    const patchIssue = answerIssuePatches()
      .mockImplementationOnce(() => own.promise)
      .mockImplementation(() => next.promise);
    const view = renderHeader();
    const sent = () => patchIssue.mock.calls.map(([, input]) => input);

    try {
      const pressed = await screen.findByRole("button", { name: CONTROL_LABELS[name] });
      await user.click(pressed);
      await waitFor(() => expect(sent()).toEqual([{ status: writes }]));
      if (picked !== undefined) {
        const status = screen.getByRole("combobox", STATUS);
        await pickIn(user, () => status, picked);
        await waitFor(() => expect(status).toHaveTextContent(new RegExp(`^${picked}$`, "u")));
      }
      expect(pressed).toHaveTextContent(says);
      expect(pressed).toHaveAttribute("aria-disabled", "true");
      await user.click(pressed);
      await afterFrameAndTasks();
      expect(sent()).toEqual([{ status: writes }]);

      await act(async () => own.reject(new ApiError(409, { code: "CONFLICT", error: "Refused" })));
      await waitFor(() => expect(pressed).toHaveTextContent(CONTROL_LABELS[name]));
      expect(pressed).not.toHaveAttribute("aria-disabled");
      await afterFrameAndTasks();
      expect(sent()).toEqual(
        picked === undefined
          ? [{ status: writes }]
          : [{ status: writes }, { status: "in_progress" }]
      );
    } finally {
      next.resolve(from);
      view.unmount();
      patchIssue.mockRestore();
      restore();
    }
  }
);

test("Close issue says Closing… while its dry run is out, keeps the focus, and a second Enter sends nothing", async () => {
  const user = userEvent.setup();
  const restore = stubHeader(issueWithOpenChild);
  const check = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerStatusChanges().mockImplementation(() => check.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issueWithOpenChild,
    status: "done",
  });
  const view = renderHeader();

  try {
    const close = await screen.findByRole("button", { name: CONTROL_LABELS.close_issue });
    close.focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(statusChanges).toHaveBeenCalledTimes(1));
    expect(close).toHaveTextContent(/^Closing…$/);
    expect(close).toHaveAttribute("aria-disabled", "true");
    expect(close).toHaveFocus();
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(statusChanges).toHaveBeenCalledTimes(1);
    expect(patchIssue).not.toHaveBeenCalled();

    await act(async () => {
      check.resolve(fixtureAnswer("dry-run"));
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect(patchIssue.mock.calls.map(([, input]) => input)).toEqual([{ status: "done" }]);
    expect(statusChanges).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    restore();
  }
});

test("a status pick while a close's dry run is out shows at once, leaves Close issue held, and both are written in order", async () => {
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
    const close = screen.getByRole("button", { name: CONTROL_LABELS.close_issue });
    await user.click(close);
    await waitFor(() => expect(statusChanges).toHaveBeenCalledTimes(1));
    await pickIn(user, () => status, "Needs review");
    expect(status).toHaveTextContent(/^Needs review$/);
    expect(close).toHaveTextContent(ANSWER_LINES.saving_close);
    await user.click(close);
    await afterFrameAndTasks();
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
    expect(
      await screen.findByRole("button", { name: CONTROL_LABELS.close_issue })
    ).not.toHaveAttribute("aria-disabled");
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
      children: [
        {
          active_at: "2026-09-09T00:00:00Z",
          blockers: [],
          external_links: null,
          key: "CORE-2",
          status: "done",
          subtree_done: 1,
          subtree_total: 1,
          title: "Child",
        },
      ],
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
      const assignee = within(line).getByRole("button", { name: pickNamed("Assignee of CORE-1") });
      const progress = within(line).getByTestId("issue-progress-children");
      const count = within(line).getByTestId("issue-whose-turn");
      expect(
        priority.compareDocumentPosition(link) & Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
      expect(link.compareDocumentPosition(count) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      expect(
        count.compareDocumentPosition(assignee) & Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
      expect(
        assignee.compareDocumentPosition(progress) & Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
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

const TWENTY_LABELS = [
  "dispatch",
  "layout",
  "redesign",
  "header",
  "details",
  "keyboard",
  "phone",
  "typeface",
  "accessibility",
  "approval",
  "outline",
  "presets",
  "contents",
  "composer",
  "decisions",
  "verification",
  "plan",
  "children",
  "routing",
  "web",
] as const;

const LINE = {
  across: 600,
  character: 7,
  chipGap: 6,
  chipPadding: 16,
  itemGap: 12,
  padding: 14,
  row: 30,
} as const;

function labelsLaidOut(room: number, narrowWhenDrawn = 0): Map<Element, DOMRect> {
  const laid = new Map<Element, DOMRect>();
  const line = document.querySelector('[data-testid="issue-state-actions"]');
  const box = document.querySelector<HTMLElement>('[data-testid="issue-header-labels"]');
  if (line === null || box === null) return laid;
  const count = document.querySelector<HTMLElement>('[data-testid="issue-labels-left"]');
  const { across, character, chipGap, chipPadding, itemGap, padding, row } = LINE;
  const words = (element: Element) => (element.textContent ?? "").length * character;
  const least = (element: HTMLElement) => {
    const capped = /^min\(([\d.]+)px, 100%\)$/u.exec(element.style.minWidth);
    return capped === null
      ? Number.parseFloat(element.style.minWidth) || 0
      : Math.min(Number(capped[1]), across);
  };
  const boxLeast = least(box);
  const moved = boxLeast > room;
  const left = moved ? 0 : across - room;
  const top = (moved ? row : 0) + 2;
  const space = moved ? across : room;
  const countWidth = count === null ? 0 : Math.max(words(count), least(count));
  const beside = count !== null && boxLeast + itemGap + countWidth <= space;
  const narrowing = box.classList.contains("invisible") ? 0 : narrowWhenDrawn;
  const width = Math.max(0, (beside ? space - itemGap - countWidth : space) - narrowing);
  laid.set(line, new DOMRect(-padding, 0, across + 2 * padding, 3 * row));
  laid.set(box, new DOMRect(left, top, width, 20));
  if (count !== null) {
    laid.set(
      count,
      beside
        ? new DOMRect(left + width + itemGap, top - 2, countWidth, 24)
        : new DOMRect(0, top - 2 + row, countWidth, 24)
    );
  }
  let x = 0;
  let y = 0;
  for (const chip of box.querySelectorAll("[data-header-label]")) {
    const chipWidth = words(chip) + chipPadding;
    if (x + chipWidth > width && (y === 0 || x > 0)) {
      x = 0;
      y += 20 + chipGap;
    }
    laid.set(chip, new DOMRect(left + x, top + y, chipWidth, 20));
    x += chipWidth + chipGap;
  }
  return laid;
}

function layOutLabels(room: { width: number; narrowWhenDrawn?: number }): {
  readonly chipReads: () => number;
  readonly restore: () => void;
} {
  let chipReads = 0;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.matches("[data-header-label]")) chipReads += 1;
    return labelsLaidOut(room.width, room.narrowWhenDrawn).get(this) ?? new DOMRect();
  });
  const computed = window.getComputedStyle;
  const styles = spyOn(window, "getComputedStyle").mockImplementation((element, pseudo) => {
    if (element.matches('[data-testid="issue-header-labels"]')) {
      return { columnGap: `${LINE.chipGap}px` } as CSSStyleDeclaration;
    }
    if (element.matches('[data-testid="issue-state-actions"]')) {
      return {
        borderLeftWidth: "0px",
        borderRightWidth: "0px",
        columnGap: `${LINE.itemGap}px`,
        paddingLeft: `${LINE.padding}px`,
        paddingRight: `${LINE.padding}px`,
      } as CSSStyleDeclaration;
    }
    return computed(element, pseudo);
  });
  return {
    chipReads: () => chipReads,
    restore: () => {
      boxes.mockRestore();
      styles.mockRestore();
    },
  };
}

interface DrawnLabels {
  readonly count: string | null;
  readonly hidden: readonly string[];
  readonly shown: readonly string[];
}

function labelsDrawn(room: number, narrowWhenDrawn = 0): DrawnLabels {
  const laid = labelsLaidOut(room, narrowWhenDrawn);
  const box = screen.getByTestId("issue-header-labels");
  const outer = laid.get(box) ?? new DOMRect();
  const chips = [...box.querySelectorAll("[data-header-label]")];
  return {
    count: screen.queryByTestId("issue-labels-left")?.textContent ?? null,
    hidden: chips
      .filter((chip) => {
        const drawn = laid.get(chip);
        return drawn === undefined || drawn.top !== outer.top || drawn.right > outer.right;
      })
      .map((chip) => chip.textContent ?? ""),
    shown: chips.map((chip) => chip.textContent ?? ""),
  };
}

test("with 20 labels the line draws no chip it hides and the count names every chip left out", async () => {
  const sizes = installResizeObserver();
  const room = { width: 480 };
  const layout = layOutLabels(room);
  const restore = stubHeader({ ...issue, labels: [...TWENTY_LABELS] });
  const view = renderHeader();
  try {
    const box = await screen.findByTestId("issue-header-labels");
    sizes.resize(box);
    expect(labelsDrawn(room.width), "in 480 px of room").toEqual({
      count: "+15 labels",
      hidden: [],
      shown: TWENTY_LABELS.slice(0, 5),
    });
    expect(screen.getByTestId("issue-labels-left").style.minWidth).toBe("70px");

    await act(nextFrame);
    room.width = 200;
    sizes.resize(box);
    sizes.resize(box);
    expect(labelsDrawn(room.width), "in 200 px of room").toEqual({
      count: "+19 labels",
      hidden: [],
      shown: TWENTY_LABELS.slice(0, 1),
    });

    await act(nextFrame);
    room.width = 60;
    sizes.resize(box);
    sizes.resize(box);
    expect(labelsDrawn(room.width), "in 60 px of room").toEqual({
      count: "+13 labels",
      hidden: [],
      shown: TWENTY_LABELS.slice(0, 7),
    });
    expect(box.style.minWidth, "the labels did not go on to the count's row").toBe(
      "min(72px, 100%)"
    );
  } finally {
    view.unmount();
    restore();
    layout.restore();
    sizes.restore();
  }
});

function installLabelResizeObserver(reportFreshInFrame = false) {
  const original = globalThis.ResizeObserver;
  const live = new Set<ObserverStub>();

  class ObserverStub implements ResizeObserver {
    readonly targets = new Map<Element, boolean>();

    constructor(readonly callback: ResizeObserverCallback) {
      live.add(this);
    }

    observe(target: Element): void {
      if (!this.targets.has(target)) this.targets.set(target, true);
    }

    unobserve(target: Element): void {
      this.targets.delete(target);
    }

    disconnect(): void {
      live.delete(this);
    }
  }

  function depth(target: Element): number {
    let level = 0;
    for (let parent = target.parentElement; parent !== null; parent = parent.parentElement) {
      level += 1;
    }
    return level;
  }

  function entryFor(target: Element): ResizeObserverEntry {
    const contentRect = target.getBoundingClientRect();
    const size = [{ inlineSize: contentRect.width, blockSize: contentRect.height }];
    return {
      target,
      borderBoxSize: size,
      contentBoxSize: size,
      devicePixelContentBoxSize: [],
      contentRect,
    };
  }

  globalThis.ResizeObserver = ObserverStub;
  return {
    newlyObserved(target: Element) {
      return [...live].some((observer) => observer.targets.get(target) === true);
    },
    resize(target: Element) {
      const root = document.documentElement;
      const first = new Set([target]);
      if (reportFreshInFrame && [...live].some((observer) => observer.targets.get(root) === true)) {
        first.add(root);
      }
      act(() => {
        let targets = first;
        while (targets.size > 0) {
          const entries = [...targets].map(entryFor);
          for (const observer of [...live]) {
            const observed = entries.filter((entry) => observer.targets.has(entry.target));
            if (observed.length === 0) continue;
            for (const entry of observed) observer.targets.set(entry.target, false);
            observer.callback(observed, observer);
          }
          if (!reportFreshInFrame) break;
          const shallowest = Math.min(...entries.map((entry) => depth(entry.target)));
          targets = new Set<Element>();
          for (const observer of live) {
            for (const [element, fresh] of observer.targets) {
              if (fresh && depth(element) > shallowest) targets.add(element);
            }
          }
        }
      });
    },
    restore() {
      globalThis.ResizeObserver = original;
    },
  };
}

function labelMeasureDetails(): unknown[] {
  return performance
    .getEntriesByName(LABELS_MEASURE, "measure")
    .map((entry) => (entry as PerformanceMeasure).detail);
}

const WIDE_FIRST_LABELS = ["w".repeat(75), "needs-design-review", "api"];

function fullLabelReadings(): number {
  return labelMeasureDetails().filter((detail) => detail !== "check").length;
}

interface LabelGridLine extends DrawnLabels {
  readonly place: "none" | "below" | "beside";
  readonly boxRow: number;
  readonly boxInvisible: boolean;
  readonly countInvisible: boolean;
}

function labelGridLine(room: number, box: HTMLElement, narrowWhenDrawn: number): LabelGridLine {
  const drawn = labelsDrawn(room, narrowWhenDrawn);
  const laid = labelsLaidOut(room, narrowWhenDrawn);
  const count = screen.queryByTestId("issue-labels-left");
  const outer = laid.get(box) ?? new DOMRect();
  const counter = count === null ? undefined : laid.get(count);
  const place = counter === undefined ? "none" : counter.top > outer.bottom ? "below" : "beside";
  return {
    ...drawn,
    place,
    boxRow: outer.top > LINE.row ? 1 : 0,
    boxInvisible: box.classList.contains("invisible"),
    countInvisible: count?.classList.contains("invisible") === true,
  };
}

async function frameInTime(): Promise<void> {
  await act(nextFrame);
  if (timeLeft() === 0) {
    const { source } = deadlineFor(performance.now(), "frameInTime");
    throw new Error(
      `a frame ended with no time left before its deadline, ${source}: refused, so the row ` +
        "ends here, at this line, inside its guard"
    );
  }
}

type LabelGridDrive = "stub" | "depth";

interface LabelLine {
  readonly draw: (labels: readonly string[]) => HTMLElement;
  readonly clear: () => void;
  readonly unmount: () => void;
}

function labelLine(): LabelLine {
  const view = render(<div data-testid="issue-state-actions" />);
  return {
    draw: (labels) => {
      view.rerender(
        <div data-testid="issue-state-actions">
          <HeaderLabels labels={labels} onOpenAll={() => undefined} />
        </div>
      );
      return view.getByTestId("issue-header-labels");
    },
    clear: () => view.rerender(<div data-testid="issue-state-actions" />),
    unmount: () => view.unmount(),
  };
}

function headerLabelLine(): LabelLine {
  const view = render(<div />);
  let restoreReads: (() => void) | undefined;
  return {
    draw: (labels) => {
      const nextIssue = { ...issue, labels: [...labels] };
      restoreReads = stubHeader(nextIssue);
      const client = headerClient();
      client.setQueryData(["whoami"], { kind: "user", login: "alice" });
      client.setQueryData(["issue", "CORE-1"], nextIssue);
      view.rerender(headerTree("/issues/CORE-1", client));
      return view.getByTestId("issue-header-labels");
    },
    clear: () => {
      view.rerender(<div />);
      restoreReads?.();
    },
    unmount: () => view.unmount(),
  };
}

async function driveLabelGrid(
  host: LabelLine,
  drive: LabelGridDrive,
  labels: readonly string[],
  before: number,
  after: number,
  ownMove: boolean,
  narrowWhenDrawn = 0
) {
  performance.clearMeasures(LABELS_MEASURE);
  const sizes = installLabelResizeObserver(drive === "depth");
  const room = { width: before, narrowWhenDrawn: before === after ? narrowWhenDrawn : 0 };
  const layout = layOutLabels(room);
  try {
    const box = host.draw(labels);
    const line = () => labelGridLine(room.width, box, room.narrowWhenDrawn);
    const frame = async () => {
      await frameInTime();
      sizes.resize(box);
      if (drive === "stub") sizes.resize(box);
    };
    sizes.resize(box);
    const read = line();
    const afterReading = fullLabelReadings();
    if (ownMove) sizes.resize(box);

    room.width = after;
    room.narrowWhenDrawn = narrowWhenDrawn;
    const atNewWidth = line();
    const breaksRule = atNewWidth.hidden.length > 0 || atNewWidth.place !== read.place;
    if (before !== after) sizes.resize(box);
    const changed = line();
    await frame();
    const between = line();
    await frame();
    const settled = line();
    const settledAt = fullLabelReadings();
    await frame();
    await frame();
    return {
      read,
      changed,
      between,
      settled,
      breaksRule,
      afterReading,
      settledAt,
      final: fullLabelReadings(),
    };
  } finally {
    host.clear();
    layout.restore();
    sizes.restore();
    performance.clearMeasures(LABELS_MEASURE);
  }
}

function labelGridBrief(line: LabelGridLine): string {
  const cut = line.hidden.length > 0 ? ` (${line.hidden.length} cut)` : "";
  const visibility = `${line.boxInvisible ? ", box hidden" : ""}${line.countInvisible ? ", count hidden" : ""}`;
  return `${line.shown.length} shown${cut}, count ${line.count ?? "none"} ${line.place}, box row ${line.boxRow}${visibility}`;
}

async function labelGrid(
  host: LabelLine,
  drive: LabelGridDrive,
  sets: Record<string, readonly string[]>,
  narrowWhenDrawn: number
) {
  const rooms = [30, 45, 60, 75, 90, 115, 150, 200, 260, 330, 430, 480, 600];
  const countWords = (left: number) =>
    left === 0 ? null : `+${left} label${left === 1 ? "" : "s"}`;
  const emptyBelow = (line: LabelGridLine) => line.shown.length === 0 && line.place === "below";
  const fit = ({ shown, count, place, boxRow }: LabelGridLine) =>
    JSON.stringify([shown, count, place, boxRow]);
  const failures: string[] = [];
  const kinds = new Map<string, number>();
  const ownMoves = drive === "stub" ? [true, false] : [true];
  let states = 0;
  for (const [name, labels] of Object.entries(sets)) {
    const freshFits = new Map<number, LabelGridLine>();
    for (const room of rooms) {
      freshFits.set(
        room,
        (await driveLabelGrid(host, drive, labels, room, room, true, narrowWhenDrawn)).settled
      );
    }
    for (const before of rooms) {
      for (const [after, fresh] of freshFits) {
        if (before === after) continue;
        for (const ownMove of ownMoves) {
          states += 1;
          const { read, changed, between, settled, breaksRule, afterReading, settledAt, final } =
            await driveLabelGrid(host, drive, labels, before, after, ownMove, narrowWhenDrawn);
          const fail = (kind: string) => {
            kinds.set(kind, (kinds.get(kind) ?? 0) + 1);
            const variant = ownMove ? "" : " (no own-move notification)";
            failures.push(
              `${drive} | ${kind} | ${name} ${before}->${after}${variant}, ${narrowWhenDrawn} px drawn-only narrowing | read ${labelGridBrief(read)}; changed ${labelGridBrief(changed)}; between ${labelGridBrief(between)}; settled ${labelGridBrief(settled)}; fresh ${labelGridBrief(fresh)}; readings ${afterReading}/${settledAt}/${final}`
            );
          };
          for (const [line, phase] of [
            [changed, "before paint"],
            [between, "in the next frame"],
            [settled, "once settled"],
          ] as const) {
            if (!line.boxInvisible && line.hidden.length > 0) {
              fail(phase === "once settled" ? "settled cut" : `cut ${phase}`);
            }
            if (!line.countInvisible) {
              const visible = line.boxInvisible ? 0 : line.shown.length - line.hidden.length;
              if (line.count !== countWords(labels.length - visible)) fail(`count wrong ${phase}`);
            }
            if (line.boxInvisible !== line.countInvisible) fail(`partly hidden ${phase}`);
          }
          if (breaksRule && !changed.boxInvisible) fail("visible while a reading is owed");
          if (settled.boxInvisible) fail("still hidden once settled");
          const trimmedEmptyBelow = narrowWhenDrawn > 0 && settledAt === afterReading + 1;
          if (emptyBelow(settled) && !trimmedEmptyBelow) {
            fail(
              changed.shown.length < read.shown.length
                ? "empty box, count below"
                : "empty box, count below, no chip taken out"
            );
          }
          if (breaksRule && fit(settled) !== fit(fresh)) fail("differs from a fresh reading");
          if (breaksRule && settledAt === afterReading) fail("missing reading after a broken fit");
          if (final - afterReading > 1) fail("more than one reading after the fit's own");
          if (final !== settledAt) fail("a reading after the line settled");
        }
      }
    }
  }
  return { states, failures, kinds };
}

interface LabelGridPart {
  readonly name: string;
  readonly sets: Record<string, readonly string[]>;
  readonly narrowWhenDrawn: number;
}

const LABEL_GRID_SETS = { one: ["api"], three: ["api", "web", "docs"], twenty: TWENTY_LABELS };

const LABEL_GRID_PARTS: readonly LabelGridPart[] = [
  { name: "one, three and twenty labels", sets: LABEL_GRID_SETS, narrowWhenDrawn: 0 },
  { name: "a wide first label", sets: { wide: WIDE_FIRST_LABELS }, narrowWhenDrawn: 0 },
  {
    name: "every set, with 40 px of drawn-only narrowing",
    sets: { ...LABEL_GRID_SETS, wide: WIDE_FIRST_LABELS },
    narrowWhenDrawn: 40,
  },
];

async function expectWideMovedBox(host: LabelLine) {
  for (const width of [30, 45, 60]) {
    const { read, settled, afterReading, final } = await driveLabelGrid(
      host,
      "depth",
      WIDE_FIRST_LABELS,
      width,
      width,
      true
    );
    const expected: LabelGridLine = {
      boxRow: 1,
      boxInvisible: false,
      count: "+2 labels",
      countInvisible: false,
      hidden: [],
      place: "below",
      shown: [WIDE_FIRST_LABELS[0]],
    };
    expect(read, `the count should be under the moved box at ${width} px`).toEqual(expected);
    expect(final, `the count below the moved box at ${width} px should take only one reading`).toBe(
      1
    );
    expect(afterReading, `the first fit at ${width} px takes one reading`).toBe(1);
    expect(settled, `the moved box should stay drawn at ${width} px`).toEqual(expected);
  }
}

async function expectLabelsFitAfterInFrameChange() {
  performance.clearMeasures(LABELS_MEASURE);
  const sizes = installLabelResizeObserver();
  const room = { width: 150, narrowWhenDrawn: 0 };
  const layout = layOutLabels(room);
  const shortLabels = ["api", "web", "docs"];
  const restore = stubHeader({ ...issue, labels: shortLabels });
  const queryClient = headerClient();
  const view = renderHeader("/issues/CORE-1", queryClient);
  try {
    const box = await screen.findByTestId("issue-header-labels");
    const setRoom = (width: number) => {
      room.width = width;
      sizes.resize(box);
    };
    const labelsHidden = () =>
      box.classList.contains("invisible") &&
      screen.queryByTestId("issue-labels-left")?.classList.contains("invisible") === true;
    const readFrame = (boxChanged = false) => {
      const before = box.getBoundingClientRect().width;
      sizes.resize(document.documentElement);
      const reobserved = sizes.newlyObserved(box);
      if (boxChanged || reobserved || box.getBoundingClientRect().width !== before) {
        sizes.resize(box);
      }
      return reobserved;
    };
    const nextReadingFrame = async (boxChanged = false) => {
      await frameInTime();
      return readFrame(boxChanged);
    };
    const expectAfterTwoFrames = async (readings: number, fit: DrawnLabels) => {
      await nextReadingFrame();
      await nextReadingFrame();
      expect(fullLabelReadings(), `another reading followed at ${room.width} px`).toBe(readings);
      expect(labelsDrawn(room.width), `the fit changed at ${room.width} px`).toEqual(fit);
    };

    const allThree = { count: null, hidden: [], shown: shortLabels };
    readFrame();
    expect(labelsDrawn(room.width), "all three chips fit without a count at 150 px").toEqual(
      allThree
    );
    expect(fullLabelReadings(), "the first fit takes one reading").toBe(1);

    setRoom(30);
    const hiddenAt30 = labelsHidden();
    await nextReadingFrame();
    expect(
      { ...labelsDrawn(room.width), readings: fullLabelReadings() },
      "narrowing to 30 px should take one more reading and move the chips to the count's line"
    ).toEqual({ ...allThree, readings: 2 });
    expect(hiddenAt30, "the box and count should be hidden before the reading at 30 px").toBe(true);
    const expectMovedBox = () => {
      expect(box.style.minWidth, "the box needs the width of the first chip").toBe(
        "min(37px, 100%)"
      );
      expect(box.getBoundingClientRect().top, "the box should be on the count's line").toBe(
        LINE.row + 2
      );
    };
    expectMovedBox();
    await expectAfterTwoFrames(2, allThree);
    expectMovedBox();

    const readAllThreeAgain = async (readings: number) => {
      setRoom(150);
      await nextReadingFrame();
      expect(labelsDrawn(room.width), "all three chips fit again without a count").toEqual(
        allThree
      );
      expect(fullLabelReadings(), "widening outside the reading's frame takes one reading").toBe(
        readings
      );
    };
    await readAllThreeAgain(3);

    setRoom(115);
    expect(labelsHidden(), "the box and count should be hidden before the reading at 115 px").toBe(
      true
    );
    await nextReadingFrame();
    const oneChip = { count: "+2 labels", hidden: [], shown: ["api"] };
    expect(labelsDrawn(room.width), "one whole chip fits beside the count at 115 px").toEqual(
      oneChip
    );
    expect(
      screen.getByTestId("issue-labels-left").style.minWidth,
      "the count keeps the width it had for three labels"
    ).toBe("63px");
    expect(fullLabelReadings(), "narrowing to 115 px did not take one more reading").toBe(4);
    await expectAfterTwoFrames(4, oneChip);

    await readAllThreeAgain(5);

    setRoom(70);
    expect(labelsHidden(), "the box and count should be hidden before the reading at 70 px").toBe(
      true
    );
    await nextReadingFrame();
    expect(labelsDrawn(room.width), "one whole chip fits above the count at 70 px").toEqual(
      oneChip
    );
    expect(
      screen.getByTestId("issue-labels-left").getBoundingClientRect().top,
      "the count should be on the row below the box"
    ).toBeGreaterThan(box.getBoundingClientRect().bottom);
    expect(fullLabelReadings(), "narrowing to 70 px did not take one more reading").toBe(6);
    await expectAfterTwoFrames(6, oneChip);

    setRoom(100);
    await nextReadingFrame();
    expect(labelsDrawn(room.width), "the count leaves no room for a chip at 100 px").toEqual({
      count: "+3 labels",
      hidden: [],
      shown: [],
    });
    expect(
      screen.getByTestId("issue-labels-left").getBoundingClientRect().top,
      "the count starts beside the box"
    ).toBeLessThan(box.getBoundingClientRect().bottom);
    expect(fullLabelReadings(), "the fit at 100 px takes one reading").toBe(7);

    setRoom(70);
    expect(
      labelsHidden(),
      "moving the count should hide the box and count before the reading"
    ).toBe(true);
    await nextReadingFrame();
    expect(labelsDrawn(room.width), "a chip fits when the count moves below the box").toEqual(
      oneChip
    );
    expect(
      screen.getByTestId("issue-labels-left").getBoundingClientRect().top,
      "the count should stay below the box after the reading"
    ).toBeGreaterThan(box.getBoundingClientRect().bottom);
    expect(fullLabelReadings(), "moving the count without removing a chip takes one reading").toBe(
      8
    );
    await expectAfterTwoFrames(8, oneChip);

    room.width = 480;
    act(() => {
      queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], {
        ...issue,
        labels: [...TWENTY_LABELS],
      });
    });
    expect(await nextReadingFrame(), "the box should report again even at the same width").toBe(
      true
    );
    expect(labelsDrawn(room.width), "five whole chips fit beside the count at 480 px").toEqual({
      count: "+15 labels",
      hidden: [],
      shown: TWENTY_LABELS.slice(0, 5),
    });
    expect(fullLabelReadings(), "changing the labels takes one reading").toBe(9);

    setRoom(430);
    expect(labelsHidden(), "the box and count should be hidden before the reading at 430 px").toBe(
      true
    );
    await nextReadingFrame();
    const fourChips = { count: "+16 labels", hidden: [], shown: TWENTY_LABELS.slice(0, 4) };
    expect(labelsDrawn(room.width), "four whole chips fit beside the count at 430 px").toEqual(
      fourChips
    );
    expect(fullLabelReadings(), "narrowing to 430 px did not take one more reading").toBe(10);
    await expectAfterTwoFrames(10, fourChips);

    setRoom(400);
    await nextReadingFrame();
    expect(labelsDrawn(room.width), "four whole chips still fit at 400 px").toEqual(fourChips);
    expect(fullLabelReadings(), "narrowing outside a reading's frame takes one reading").toBe(11);

    setRoom(480);
    await nextReadingFrame();
    await nextReadingFrame();
    expect(
      fullLabelReadings(),
      "widening in the reading's frame should not take another reading"
    ).toBe(11);
    expect(labelsDrawn(room.width), "widening in the reading's frame should keep the fit").toEqual(
      fourChips
    );

    performance.clearMeasures(LABELS_MEASURE);
    room.width = 150;
    room.narrowWhenDrawn = 45;
    act(() => {
      queryClient.setQueryData<IssueDetails>(["issue", "CORE-1"], {
        ...issue,
        labels: shortLabels,
      });
    });
    await nextReadingFrame();
    expect(fullLabelReadings(), "the first fit takes one reading").toBe(1);
    expect(labelsHidden(), "the first break hides the box for another reading").toBe(true);
    await nextReadingFrame();
    expect(fullLabelReadings(), "the first break takes one more reading").toBe(2);
    const afterRereading = labelsDrawn(room.width, room.narrowWhenDrawn);

    await nextReadingFrame(true);
    await nextReadingFrame();
    expect(fullLabelReadings(), "a break after the second reading must not start another").toBe(2);
    expect(box.classList.contains("invisible"), "the labels' box is drawn").toBe(false);
    const settled = { count: "+3 labels", hidden: [], shown: [] };
    expect(afterRereading, "the trim and count are right before paint").toEqual(settled);
    expect(labelsDrawn(room.width, room.narrowWhenDrawn)).toEqual(settled);
  } finally {
    view.unmount();
    restore();
    layout.restore();
    sizes.restore();
    performance.clearMeasures(LABELS_MEASURE);
  }
  const host = labelLine();
  try {
    await expectWideMovedBox(host);
  } finally {
    host.unmount();
  }
}

test(
  "a box that narrows in the frame of a reading draws no chip it hides, and its count names every chip left out",
  expectLabelsFitAfterInFrameChange
);

for (const drive of ["stub", "depth"] as const) {
  for (const part of LABEL_GRID_PARTS) {
    test(`the label grid's ${drive} drive, ${part.name}: no state draws a chip it hides, and each count names every chip left out`, async () => {
      const host = labelLine();
      try {
        const { states, failures, kinds } = await labelGrid(
          host,
          drive,
          part.sets,
          part.narrowWhenDrawn
        );
        console.log(
          `GRID ${drive}, ${part.name}: ${states} states, ${failures.length} failures: ${JSON.stringify(Object.fromEntries(kinds))}`
        );
        expect(
          failures.length,
          `${failures.length} grid failures\n${failures.slice(0, 20).join("\n")}`
        ).toBe(0);
      } finally {
        host.unmount();
      }
    });
  }
}

test("the header draws its one label whole, and narrowed to 30 px hides it for a second reading that moves the box to the next row", async () => {
  const host = headerLabelLine();
  const drawnWhole = (boxRow: number): LabelGridLine => ({
    boxInvisible: false,
    boxRow,
    count: null,
    countInvisible: false,
    hidden: [],
    place: "none",
    shown: ["api"],
  });
  try {
    expect(
      await driveLabelGrid(host, "depth", ["api"], 150, 150, true),
      "the header draws its one label whole at 150 px, after one reading"
    ).toEqual({
      read: drawnWhole(0),
      changed: drawnWhole(0),
      between: drawnWhole(0),
      settled: drawnWhole(0),
      breaksRule: false,
      afterReading: 1,
      settledAt: 1,
      final: 1,
    });
    expect(
      await driveLabelGrid(host, "depth", ["api"], 150, 30, true),
      "narrowed to 30 px, the header hides its one label for a second reading, which moves the box to the next row"
    ).toEqual({
      read: drawnWhole(0),
      changed: {
        boxInvisible: true,
        boxRow: 0,
        count: "+1 label",
        countInvisible: true,
        hidden: ["api"],
        place: "below",
        shown: ["api"],
      },
      between: drawnWhole(1),
      settled: drawnWhole(1),
      breaksRule: true,
      afterReading: 1,
      settledAt: 2,
      final: 2,
    });
  } finally {
    host.unmount();
  }
});
