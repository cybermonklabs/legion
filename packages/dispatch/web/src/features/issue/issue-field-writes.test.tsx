import { expect, jest, mock, spyOn, test } from "bun:test";
import {
  focusManager,
  type InfiniteData,
  QueryClientProvider,
  useQuery,
} from "@tanstack/react-query";
import {
  act,
  type RenderResult,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";

import { testBoardMoveView } from "../../__tests__/board-move-view";
import { type Commits, drawnPick, recordCommits } from "../../__tests__/commits";
import { jump, realClock, tick } from "../../__tests__/fake-clock";
import {
  bodies,
  details,
  issue,
  pickIn,
  pickRepo,
  repoSuggestions,
  shownBy,
  signedInHolding,
} from "../../__tests__/issue-picks";
import { reloadKeepingWrites } from "../../__tests__/kept-sends-harness";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { panelOf, pickNamed, rows } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { type BoardPages, boardPageQuery } from "../../api/board-reads";
import { ApiError, api, issuePatchRequest } from "../../api/client";
import { mergeIssue } from "../../api/issue-cache";
import { inboxQuery, issueQuery, projectIssuesQuery } from "../../api/queries";
import type { DispatchQueryClient } from "../../api/query-client";
import type {
  InboxRow,
  Issue,
  IssueDetails,
  IssuePriority,
  IssueSummary,
  IssueSummaryPage,
  Project,
  UpdateIssueInput,
} from "../../api/types";
import { armHeldControl, pressLive, pressOfWrite } from "../../components/focus-place";
import { PriorityControl } from "../../components/list/priority";
import { useBoardMoves } from "../project/board-moves";
import {
  MAX_BACKOFF_MS,
  SEND_DEADLINE_MS,
  SendStoppedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { replayLedgerIdle } from "../writes/replay-ledger";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { plainWrite, type Writes, writesOf } from "../writes/write-store";
import { AssigneeControl } from "./AssigneeControl";
import { cachedLook } from "./issue-field-looks";
import { pickLabel } from "./issue-field-writes";
import { issuePriority } from "./issue-priority";
import { RepoControl } from "./RepoControl";
import { useIssueDueDate } from "./useIssueDueDate";
import { useIssueFieldWrite } from "./useIssueFieldWrite";

pressEachControlAtItsOwnPlace();

function claimedPick(key: string | undefined) {
  return expect.objectContaining({ claimed: true, key, status: "refused" });
}

const summary: IssueSummary = {
  advances: [],
  advances_revision: 0,
  assignee: issue.assignee,
  blocked_by: [],
  needs: [],
  claim: null,
  closed_at: issue.closed_at,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  created_at: issue.created_at,
  created_by: issue.created_by,
  due_date: null,
  key: issue.key,
  labels: [],
  last_seq: 1,
  open_asks: 0,
  parent: null,
  primary_artifact_id: "artifact-1",
  priority: issue.priority,
  priority_from: null,
  resolved_priority: null,
  progress: { tasks: null, children: null },
  rank: "U",
  repo: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: issue.status,
  title: issue.title,
  updated_at: issue.updated_at,
};
const inboxRow: InboxRow = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "session-1", kind: "session" },
  block_id: null,
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue: { assignee: issue.assignee, key: issue.key, title: issue.title },
  issue_key: issue.key,
  kind: "question",
  last_reply: null,
  multiple: false,
  opened_event_id: 1,
  options: [],
  priority: issue.priority,
  priority_from: null,
  resolved_priority: null,
  question: "Which layout?",
  snoozed_until: null,
  state: "open",
  thread: {
    answers: [],
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  },
  urgency: "med",
  waiting_on_person: issue.assignee ?? undefined,
};

const detailKey = issueQuery(issue.key).queryKey;
const listKey = ["issues", "project", issue.project] as const;
const inboxKey = inboxQuery().queryKey;

type Stored = Pick<Issue, "assignee" | "priority" | "updated_at">;

interface Reads {
  readonly detail: () => Promise<IssueDetails>;
  readonly inbox: () => Promise<InboxRow[]>;
  readonly list: () => Promise<IssueSummary[]>;
  readonly hold: () => () => void;
  readonly store: (
    priority: IssuePriority | null,
    change?: Partial<Pick<Stored, "assignee" | "updated_at">>
  ) => void;
}

function dispatchReads(): Reads {
  let stored: Stored = {
    assignee: issue.assignee,
    priority: issuePriority({ priority: issue.priority }).own,
    updated_at: issue.updated_at,
  };
  let gate: Promise<void> | undefined;
  const read =
    <T,>(compose: (now: Stored) => T) =>
    async (): Promise<T> => {
      const answer = compose(stored);
      await gate;
      return answer;
    };
  return {
    detail: read((now): IssueDetails => ({ ...details, ...now })),
    inbox: read((now): InboxRow[] => [
      {
        ...inboxRow,
        issue: { assignee: now.assignee, key: issue.key, title: issue.title },
        priority: now.priority,
        waiting_on_person: now.assignee ?? undefined,
      },
    ]),
    list: read((now): IssueSummary[] => [{ ...summary, ...now }]),
    hold: () => {
      const held = Promise.withResolvers<void>();
      gate = held.promise;
      return () => held.resolve();
    },
    store: (priority, change) => {
      stored = { ...stored, ...change, priority };
    },
  };
}

function signedIn(): DispatchQueryClient {
  return signedInHolding([detailKey, details], [listKey, [summary]], [inboxKey, [inboxRow]]);
}

function CachedPriority({ reads }: { reads: Reads }): ReactNode {
  const cached = useQuery({
    ...issueQuery(issue.key),
    queryFn: reads.detail,
    staleTime: Number.POSITIVE_INFINITY,
  });
  if (cached.data === undefined) return null;
  return <PriorityControl issueKey={cached.data.key} priority={issuePriority(cached.data)} />;
}

function CachedInboxPriority({ reads }: { reads: Reads }): ReactNode {
  const inbox = useQuery({
    queryKey: inboxKey,
    queryFn: reads.inbox,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const row = inbox.data?.[0];
  if (row === undefined || row.issue_key === null) return null;
  return <PriorityControl issueKey={row.issue_key} priority={issuePriority(row)} />;
}

function Surfaces({ reads }: { reads: Reads }): ReactNode {
  const forever = { staleTime: Number.POSITIVE_INFINITY };
  const detail = useQuery({ ...issueQuery(issue.key), ...forever, queryFn: reads.detail });
  const list = useQuery({ ...forever, queryFn: reads.list, queryKey: listKey });
  const inbox = useQuery({ ...forever, queryFn: reads.inbox, queryKey: inboxKey });
  return (
    <ul>
      <li data-testid="issue-priority">P{detail.data?.priority}</li>
      <li data-testid="list-priority">P{list.data?.[0]?.priority}</li>
      <li data-testid="inbox-priority">P{inbox.data?.[0]?.priority}</li>
    </ul>
  );
}

function renderIn(client: DispatchQueryClient, children: ReactNode): RenderResult {
  return render(<QueryClientProvider client={client}>{children}</QueryClientProvider>);
}

function cachedPriorities(client: DispatchQueryClient) {
  return {
    detail: client.getQueryData<IssueDetails>(detailKey)?.priority,
    inbox: client.getQueryData<InboxRow[]>(inboxKey)?.[0]?.priority,
    list: client.getQueryData<IssueSummary[]>(listKey)?.[0]?.priority,
  };
}

function shownPriorities() {
  return {
    detail: screen.getByTestId("issue-priority").textContent,
    inbox: screen.getByTestId("inbox-priority").textContent,
    list: screen.getByTestId("list-priority").textContent,
  };
}

function priorityTriggers(): HTMLElement[] {
  return screen.getAllByRole("button", { name: pickNamed("Priority of CORE-1") });
}

async function pickPriority(user: UserEvent, priority: string, index = 0): Promise<void> {
  const trigger = priorityTriggers()[index] as HTMLElement;
  await pickIn(user, () => trigger, priority);
}

function shownPriority(index = 0): string {
  return shownBy(priorityTriggers()[index] as HTMLElement);
}

const stores = (_key: string, input: UpdateIssueInput): Promise<Issue> =>
  Promise.resolve({ ...issue, ...input } as Issue);

test("each pick joins the issue's line in the write store when it is made", async () => {
  const patchIssue = answerIssuePatches().mockImplementation(
    () => Promise.withResolvers<Issue>().promise
  );
  const client = signedIn();
  const view = renderIn(client, <CachedPriority reads={dispatchReads()} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0");
    await pickPriority(user, "P3");
    expect(
      writesOf(client)
        .rows()
        .map((row) => [row.label, row.target, row.status])
    ).toEqual([
      ["CORE-1 set to P0", "issue:CORE-1", "sending"],
      ["CORE-1 set to P3", "issue:CORE-1", "queued"],
    ]);
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a pick behind a waiting pick of the same field takes it out: one request carries the newest, and no error shows", async () => {
  const first = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementation(stores);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0");
    await pickPriority(user, "P3");
    await pickPriority(user, "P2");
    expect(
      writesOf(client)
        .rows()
        .map((row) => [row.label, row.status])
    ).toEqual([
      ["CORE-1 set to P0", "sending"],
      ["CORE-1 set to P2", "queued"],
    ]);
    expect(shownPriority()).toBe("P2");
    expect(cachedPriorities(client)).toEqual({ detail: 2, inbox: 2, list: 2 });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    reads.store(2);
    await act(async () => {
      first.resolve({ ...issue, priority: 0 });
      await first.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 2 }]);
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 2 }, keyedAttempt);
    expect(shownPriority()).toBe("P2");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("two pickers of one field share one line: a pick in either takes out the other's waiting pick", async () => {
  const first = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementation(stores);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(
    client,
    <>
      <section aria-label="Inbox row">
        <CachedPriority reads={reads} />
      </section>
      <section aria-label="Reading pane">
        <CachedPriority reads={reads} />
      </section>
    </>
  );
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0", 0);
    await pickPriority(user, "P3", 1);
    await pickPriority(user, "P2", 0);
    expect(
      writesOf(client)
        .rows()
        .map((write) => write.label)
    ).toEqual(["CORE-1 set to P0", "CORE-1 set to P2"]);

    reads.store(2);
    await act(async () => {
      first.resolve({ ...issue, priority: 0 });
      await first.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 2 }]);
    expect(priorityTriggers().map(shownBy)).toEqual(["P2", "P2"]);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a pick takes out no waiting write of the issue but a pick of its own field", async () => {
  const first = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementation(stores);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(client, <CachedPriority reads={reads} />);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const board = renderHook(
    () => useBoardMoves(issue.project, testBoardMoveView(client, issue.project)),
    { wrapper }
  );
  const assignee = renderHook(() => useIssueFieldWrite(issue.key, "assignee", issue.assignee), {
    wrapper,
  });
  const plain = (label: string, input: UpdateIssueInput) =>
    act(() => {
      void writesOf(client)
        .run({
          detail: null,
          kind: plainWrite,
          label,
          presentation: "indicator",
          request: issuePatchRequest(issue.key, input),
          target: `issue:${issue.key}`,
        })
        .catch(() => undefined);
    });
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0");
    await pickPriority(user, "P3");
    plain("CORE-1 set to done", { status: "done" });
    plain("Labels of CORE-1", { labels: ["ui"] });
    act(() => {
      void board.result.current.moveCardToLane(issue.key, "todo", 2, 0).catch(() => undefined);
    });
    await act(async () => {
      assignee.result.current.submit("bob");
      await Promise.resolve();
    });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(6));
    await pickPriority(user, "P1");
    expect(
      writesOf(client)
        .rows()
        .map((row) => [row.label, row.status])
    ).toEqual([
      ["CORE-1 set to P0", "sending"],
      ["CORE-1 set to done", "queued"],
      ["Labels of CORE-1", "queued"],
      ["CORE-1 moved on the board", "queued"],
      ["CORE-1 assigned to bob", "queued"],
      ["CORE-1 set to P1", "queued"],
    ]);

    await act(async () => {
      first.resolve({ ...issue, priority: 0 });
      await first.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([
      { priority: 0 },
      { status: "done" },
      { labels: ["ui"] },
      expect.objectContaining({ priority: 2 }),
      { assignee: "bob" },
      { priority: 1 },
    ]);
    expect(shownPriority()).toBe("P1");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    assignee.unmount();
    board.unmount();
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused pick shows Dispatch's reason with Retry and puts back the assignee Dispatch last confirmed, after an earlier pick landed", async () => {
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
    { login: "carol" },
  ]);
  const patchIssue = answerIssuePatches()
    .mockResolvedValueOnce({ ...issue, assignee: "bob", last_seq: 2 })
    .mockRejectedValueOnce(
      new ApiError(400, {
        code: "ASSIGNEE_NOT_ALLOWED",
        error: '"carol" has not signed in to Dispatch',
      })
    )
    .mockResolvedValueOnce({ ...issue, assignee: "carol", last_seq: 3 });
  const client = signedIn();
  const detailRead = mock(() =>
    Promise.reject<IssueDetails>(new Error("the test seeds this query"))
  );
  function CachedAssignee(): ReactNode {
    const cached = useQuery<IssueDetails>({
      queryFn: detailRead,
      queryKey: detailKey,
      staleTime: Number.POSITIVE_INFINITY,
    });
    if (cached.data === undefined) return null;
    return <AssigneeControl assignee={cached.data.assignee} issueKey={cached.data.key} />;
  }
  const view = renderIn(client, <CachedAssignee />);
  const user = userEvent.setup();
  const trigger = () => screen.getByRole("button", { name: pickNamed("Assignee of CORE-1") });
  try {
    await user.hover(trigger());
    await user.click(trigger());
    await waitFor(() => expect(rows(panelOf(trigger())).length).toBe(4));
    await pickIn(user, trigger, "bob");
    await waitFor(() => expect(client.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(2));
    await waitFor(() => expect(detailRead).toHaveBeenCalledTimes(1));
    await pickIn(user, trigger, "carol");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent('"carol" has not signed in to Dispatch');
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeTruthy();
    await waitFor(() => expect(detailRead).toHaveBeenCalledTimes(2));
    expect(shownBy(trigger())).toBe("bob");
    expect(client.getQueryData<IssueSummary[]>(listKey)?.[0]?.assignee).toBe("bob");
    const [row] = client.getQueryData<InboxRow[]>(inboxKey) ?? [];
    expect([row?.issue?.assignee, row?.waiting_on_person]).toEqual(["bob", "bob"]);

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(3));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { assignee: "carol" }, keyedAttempt);
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(shownBy(trigger())).toBe("carol");
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    listUsers.mockRestore();
  }
});

test("an older pick refused while a newer one is live keeps the newer one on screen and reports the refusal with no Retry until the newer one lands", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0");
    await pickPriority(user, "P2");
    await act(async () => {
      first.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" }));
      await first.promise.catch(() => undefined);
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 2 }]));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("CORE-1 is closed");
    expect(within(alert).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(shownPriority()).toBe("P2");
    expect(cachedPriorities(client)).toEqual({ detail: 2, inbox: 2, list: 2 });

    reads.store(2);
    await act(async () => {
      second.resolve({ ...issue, priority: 2 });
      await second.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 2 }]);
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(shownPriority()).toBe("P2");
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("an older pick refused while a newer one is live reports the refusal with no Retry until the person picks again", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise)
    .mockImplementation(stores);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0");
    await pickPriority(user, "P2");
    await act(async () => {
      first.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" }));
      await first.promise.catch(() => undefined);
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 2 }]));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("CORE-1 is closed");
    expect(within(alert).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    await pickPriority(user, "P3");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(shownPriority()).toBe("P3");
    expect(cachedPriorities(client)).toEqual({ detail: 3, inbox: 3, list: 3 });

    reads.store(3);
    await act(async () => {
      second.resolve({ ...issue, priority: 2 });
      await second.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 2 }, { priority: 3 }]);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(shownPriority()).toBe("P3");
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("an older pick refused while a newer one is live reports the refusal with no Retry until the person picks again in another picker of the field", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise)
    .mockImplementation(stores);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(
    client,
    <>
      <section aria-label="Issue page">
        <CachedPriority reads={reads} />
      </section>
      <section aria-label="Inbox drawer">
        <CachedPriority reads={reads} />
      </section>
    </>
  );
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0", 0);
    await pickPriority(user, "P2", 0);
    await act(async () => {
      first.reject(closed());
      await first.promise.catch(() => undefined);
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 2 }]));
    const alert = await within(screen.getByRole("region", { name: "Issue page" })).findByRole(
      "alert"
    );
    expect(alert).toHaveTextContent("CORE-1 is closed");
    expect(within(alert).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    await pickPriority(user, "P3", 1);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(priorityTriggers().map(shownBy)).toEqual(["P3", "P3"]);
    expect(cachedPriorities(client)).toEqual({ detail: 3, inbox: 3, list: 3 });

    reads.store(3);
    await act(async () => {
      second.resolve({ ...issue, priority: 2 });
      await second.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 2 }, { priority: 3 }]);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

function saveStatus(client: DispatchQueryClient): void {
  act(() => {
    void writesOf(client)
      .run({
        detail: null,
        kind: plainWrite,
        label: "CORE-1 set to done",
        presentation: "indicator",
        request: issuePatchRequest(issue.key, { status: "done" }),
        target: `issue:${issue.key}`,
      })
      .catch(() => undefined);
  });
}

const closed = () => new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" });

test("an older pick's refusal reported with no Retry stays while a save of another field of the issue lands, until the newer pick lands", async () => {
  const first = Promise.withResolvers<Issue>();
  const status = Promise.withResolvers<Issue>();
  const newer = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => status.promise)
    .mockImplementationOnce(() => newer.promise);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0");
    saveStatus(client);
    await pickPriority(user, "P2");
    await act(async () => {
      first.reject(closed());
      await first.promise.catch(() => undefined);
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { status: "done" }]));
    const alert = await screen.findByRole("alert");
    expect(within(alert).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    await act(async () => {
      status.resolve({ ...issue, status: "done" });
      await status.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(3));
    expect(screen.getByRole("alert")).toHaveTextContent("CORE-1 is closed");
    expect(
      within(screen.getByRole("alert")).queryByRole("button", { name: "Retry" })
    ).not.toBeInTheDocument();
    expect(shownPriority()).toBe("P2");

    reads.store(2);
    await act(async () => {
      newer.resolve({ ...issue, priority: 2, status: "done" });
      await newer.promise;
    });
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(shownPriority()).toBe("P2");
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("an older pick's refusal reported with no Retry ends once a save of the field retried before that refusal lands", async () => {
  const table = Promise.withResolvers<Issue>();
  const first = Promise.withResolvers<Issue>();
  const again = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => table.promise)
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => again.promise);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(
    client,
    <>
      <CachedPriority reads={reads} />
      <PendingWritesIndicator />
    </>
  );
  const user = userEvent.setup();
  try {
    act(() => {
      void writesOf(client)
        .run({
          detail: null,
          kind: plainWrite,
          label: "CORE-1 set to P3 from the issues table",
          presentation: "indicator",
          request: issuePatchRequest(issue.key, { priority: 3 }),
          target: `issue:${issue.key}`,
        })
        .catch(() => undefined);
    });
    await pickPriority(user, "P0");
    await act(async () => {
      table.reject(closed());
      await table.promise.catch(() => undefined);
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 3 }, { priority: 0 }]));
    const pending = within(screen.getByTestId("pending-writes"));
    await user.click(pending.getByRole("button", { name: "Retry" }));
    await act(async () => {
      first.reject(closed());
      await first.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(bodies(patchIssue)).toEqual([{ priority: 3 }, { priority: 0 }, { priority: 3 }])
    );
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("CORE-1 is closed");
    expect(within(alert).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(shownPriority()).toBe("P3");

    reads.store(3);
    await act(async () => {
      again.resolve({ ...issue, priority: 3 });
      await again.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(shownPriority()).toBe("P3");
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

function renderTwoPickers(client: DispatchQueryClient, reads: Reads): RenderResult {
  return renderIn(
    client,
    <>
      <section aria-label="Issue page">
        <CachedPriority reads={reads} />
      </section>
      <section aria-label="Inbox drawer">
        <CachedPriority reads={reads} />
        <PendingWritesIndicator />
      </section>
    </>
  );
}

const onPage = () => within(screen.getByRole("region", { name: "Issue page" }));
const inDrawer = () => within(screen.getByRole("region", { name: "Inbox drawer" }));

test("an older pick's refusal reported with no Retry offers Retry once the newer pick, made in another picker, is refused", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise)
    .mockImplementation(stores);
  const client = signedIn();
  const view = renderTwoPickers(client, dispatchReads());
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0", 0);
    await pickPriority(user, "P2", 1);
    await act(async () => {
      first.reject(closed());
      await first.promise.catch(() => undefined);
    });
    const reported = await onPage().findByRole("alert");
    expect(within(reported).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    await act(async () => {
      second.reject(closed());
      await second.promise.catch(() => undefined);
    });
    expect(await inDrawer().findByRole("button", { name: "Retry" })).toBeInTheDocument();
    await waitFor(() =>
      expect(
        within(onPage().getByRole("alert")).getByRole("button", { name: "Retry" })
      ).toBeTruthy()
    );
    expect(cachedPriorities(client)).toEqual({ detail: 1, inbox: 1, list: 1 });

    await user.click(within(onPage().getByRole("alert")).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 2 }, { priority: 0 }]);
    expect(onPage().queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("an older pick's refusal reported with no Retry offers Retry once the newer pick, made in another picker, is discarded", async () => {
  const first = Promise.withResolvers<Issue>();
  const status = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => status.promise);
  const client = signedIn();
  const view = renderTwoPickers(client, dispatchReads());
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0", 0);
    saveStatus(client);
    await pickPriority(user, "P2", 1);
    await act(async () => {
      first.reject(closed());
      await first.promise.catch(() => undefined);
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { status: "done" }]));
    const reported = await onPage().findByRole("alert");
    expect(within(reported).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    const pending = inDrawer().getByTestId("pending-writes");
    expect(pending).toHaveTextContent("CORE-1 set to P2 — Waiting to send");
    await user.click(within(pending).getByRole("button", { name: "Discard" }));
    await waitFor(() =>
      expect(
        within(onPage().getByRole("alert")).getByRole("button", { name: "Retry" })
      ).toBeTruthy()
    );
    expect(inDrawer().queryByRole("alert")).not.toBeInTheDocument();
    expect(cachedPriorities(client)).toEqual({ detail: 1, inbox: 1, list: 1 });
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { status: "done" }]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

async function picksKeptAcrossAReload(picks: readonly string[], pressedAgo: number) {
  const client = signedIn();
  const view = renderIn(client, <CachedPriority reads={dispatchReads()} />);
  const user = userEvent.setup();
  for (const pick of picks) {
    await pickPriority(user, `P${pick}`);
  }
  reloadKeepingWrites(view.unmount, pressedAgo);
  return signedInHolding();
}

async function pickAndReload(picks: readonly string[], pressedAgo: number) {
  const after = await picksKeptAcrossAReload(picks, pressedAgo);
  writesOf(after).resume("alice");
  await act(() => replayLedgerIdle());
  return after;
}

function holdReplayLedger() {
  const kept = Object.getOwnPropertyDescriptor(globalThis, "indexedDB");
  const factory = globalThis.indexedDB;
  const answer = Promise.withResolvers<void>();
  let asked = 0;
  let held = 0;
  const holding: IDBFactory = {
    cmp: (first, second) => factory.cmp(first, second),
    databases: () => factory.databases(),
    deleteDatabase: (name) => factory.deleteDatabase(name),
    open: (name, version) => {
      const opening = factory.open(name, version);
      if (name !== "dispatch-write-replays") return opening;
      asked += 1;
      let opened: IDBOpenDBRequest["onsuccess"] = null;
      Object.defineProperty(opening, "onsuccess", {
        configurable: true,
        get: () => (event: Event) => {
          held += 1;
          void answer.promise.then(() => {
            held -= 1;
            opened?.call(opening, event);
          });
        },
        set: (handler: IDBOpenDBRequest["onsuccess"]) => {
          opened = handler;
        },
      });
      return opening;
    },
  };
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: holding });
  return {
    answer: () => answer.resolve(),
    asked: () => asked,
    held: () => held,
    restore: () => {
      answer.resolve();
      if (kept !== undefined) Object.defineProperty(globalThis, "indexedDB", kept);
    },
  };
}

test("picks kept across a reload are sent again within five minutes, in the order they were made, and show from the first answer after it", async () => {
  const resent = Promise.withResolvers<void>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => Promise.withResolvers<Issue>().promise)
    .mockImplementation(async (key, input) => {
      await resent.promise;
      return stores(key, input);
    });
  try {
    const after = await pickAndReload(["0", "3"], 0);
    const reads = dispatchReads();
    await act(() => after.fetchQuery({ ...issueQuery(issue.key), queryFn: reads.detail }));
    expect(after.getQueryData<IssueDetails>(detailKey)?.priority).toBe(3);

    await act(async () => resent.resolve());
    await waitFor(() => expect(writesOf(after).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 0 }, { priority: 3 }]);
    const keys = patchIssue.mock.calls.map((call) => call[2].key);
    expect(keys[1]).toBe(keys[0] as string);
    expect(keys[2]).not.toBe(keys[0] as string);
  } finally {
    patchIssue.mockRestore();
  }
});

test("picks kept across a reload show the priority Dispatch confirmed while the replay ledger has not answered, and the newest pick once it answers", async () => {
  const patchIssue = answerIssuePatches().mockImplementation(
    () => Promise.withResolvers<Issue>().promise
  );
  try {
    const after = await picksKeptAcrossAReload(["0", "3"], 0);
    const ledger = holdReplayLedger();
    try {
      writesOf(after).resume("alice");
      const reads = dispatchReads();
      await act(() => after.fetchQuery({ ...issueQuery(issue.key), queryFn: reads.detail }));
      expect(ledger.asked(), "the reload asked the replay ledger").toBeGreaterThan(0);
      await waitFor(() =>
        expect(ledger.held(), "the replay ledger's open succeeded and is held").toBeGreaterThan(0)
      );
      expect(writesOf(after).rows(), "no pick resumed before the ledger answers").toEqual([]);
      expect(cachedPriorities(after).detail, "Dispatch's confirmed priority, P1").toBe(1);
      expect(ledger.held(), "P1 was read while the ledger's answer was held").toBeGreaterThan(0);

      ledger.answer();
      await act(() => replayLedgerIdle());
      expect(ledger.held(), "every held answer was let through").toBe(0);
      expect(cachedPriorities(after).detail, "the newest kept pick, P3").toBe(3);
      expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 0 }]);
    } finally {
      ledger.restore();
    }
  } finally {
    patchIssue.mockRestore();
  }
});

test("picks kept across a reload for more than five minutes are not sent again, and show with Retry and Discard", async () => {
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => Promise.withResolvers<Issue>().promise)
    .mockImplementation(stores);
  let indicator: RenderResult | undefined;
  try {
    const after = await pickAndReload(["0", "3"], KEPT_SEND_RESUME_MS + 1_000);
    indicator = renderIn(after, <PendingWritesIndicator />);
    const shown = await screen.findByTestId("pending-writes");
    expect(shown).toHaveTextContent("CORE-1 set to P0");
    expect(shown).toHaveTextContent("CORE-1 set to P3");
    expect(within(shown).getAllByRole("button", { name: "Retry" })).toHaveLength(2);
    expect(within(shown).getAllByRole("button", { name: "Discard" })).toHaveLength(2);
    expect(
      writesOf(after)
        .rows()
        .map((row) => [row.label, row.status])
    ).toEqual([
      ["CORE-1 set to P0", "refused"],
      ["CORE-1 set to P3", "refused"],
    ]);
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }]);
  } finally {
    indicator?.unmount();
    patchIssue.mockRestore();
  }
});

function readAll(client: DispatchQueryClient, reads: Reads) {
  return act(() =>
    Promise.all([
      client.fetchQuery({ ...issueQuery(issue.key), queryFn: reads.detail }),
      client.fetchQuery({ queryFn: reads.list, queryKey: listKey }),
      client.fetchQuery({ queryFn: reads.inbox, queryKey: inboxKey }),
    ])
  );
}

test("picks kept across a reload and refused put back the priority of Dispatch's newest answer since it, on every surface, before the issue is read again", async () => {
  const refuse = Promise.withResolvers<void>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => Promise.withResolvers<Issue>().promise)
    .mockImplementation(async () => {
      await refuse.promise;
      throw closed();
    });
  let surfaces: RenderResult | undefined;
  try {
    const after = await pickAndReload(["0", "3"], 0);
    const reads = dispatchReads();
    surfaces = renderIn(after, <Surfaces reads={reads} />);
    await waitFor(() =>
      expect(shownPriorities()).toEqual({ detail: "P3", inbox: "P3", list: "P3" })
    );
    reads.store(2);
    await readAll(after, reads);
    expect(shownPriorities()).toEqual({ detail: "P3", inbox: "P3", list: "P3" });
    const answerReads = reads.hold();

    await act(async () => refuse.resolve());
    await waitFor(() =>
      expect(
        writesOf(after)
          .rows()
          .map((row) => row.status)
      ).toEqual(["refused", "refused"])
    );
    expect(cachedPriorities(after)).toEqual({ detail: 2, inbox: 2, list: 2 });
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
    await act(async () => answerReads());
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
  } finally {
    surfaces?.unmount();
    patchIssue.mockRestore();
  }
});

function pendingRow(label: string) {
  const row = within(screen.getByTestId("pending-writes"))
    .getByText(label, { exact: false })
    .closest("li");
  if (row === null) throw new Error(`the Pending changes list names no ${label}`);
  return within(row);
}

test("a pick a reload kept refused, which the page never showed, puts nothing back when it is discarded: the page keeps Dispatch's newest answer", async () => {
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => Promise.withResolvers<Issue>().promise)
    .mockImplementation(stores);
  let view: RenderResult | undefined;
  try {
    const after = await pickAndReload(["3"], KEPT_SEND_RESUME_MS + 1_000);
    const reads = dispatchReads();
    view = renderIn(
      after,
      <>
        <Surfaces reads={reads} />
        <CachedPriority reads={reads} />
        <PendingWritesIndicator />
      </>
    );
    const user = userEvent.setup();
    const line = () =>
      writesOf(after)
        .rows()
        .map((row) => [row.label, row.status]);
    await waitFor(() =>
      expect(shownPriorities()).toEqual({ detail: "P1", inbox: "P1", list: "P1" })
    );
    expect(line()).toEqual([["CORE-1 set to P3", "refused"]]);
    reads.store(2);
    await pickPriority(user, "P2");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 3 }, { priority: 2 }]));
    await waitFor(() => expect(line()).toEqual([["CORE-1 set to P3", "refused"]]));
    await waitFor(() => expect(after.isFetching()).toBe(0));
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
    reads.store(0);
    await readAll(after, reads);
    expect(shownPriorities()).toEqual({ detail: "P0", inbox: "P0", list: "P0" });
    const answerReads = reads.hold();

    await user.click(pendingRow("CORE-1 set to P3").getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(writesOf(after).rows()).toEqual([]));
    expect(cachedPriorities(after)).toEqual({ detail: 0, inbox: 0, list: 0 });
    expect(shownPriorities()).toEqual({ detail: "P0", inbox: "P0", list: "P0" });
    expect(after.isFetching()).toBe(0);
    answerReads();
  } finally {
    view?.unmount();
    patchIssue.mockRestore();
  }
});

test("a pick a reload kept, retried and refused again, puts nothing back a second time when it is then discarded", async () => {
  const again = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => Promise.withResolvers<Issue>().promise)
    .mockImplementationOnce(() => again.promise);
  let view: RenderResult | undefined;
  try {
    const after = await pickAndReload(["3"], KEPT_SEND_RESUME_MS + 1_000);
    const reads = dispatchReads();
    view = renderIn(
      after,
      <>
        <Surfaces reads={reads} />
        <PendingWritesIndicator />
      </>
    );
    const user = userEvent.setup();
    await waitFor(() =>
      expect(shownPriorities()).toEqual({ detail: "P1", inbox: "P1", list: "P1" })
    );
    await user.click(pendingRow("CORE-1 set to P3").getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 3 }, { priority: 3 }]));
    expect(shownPriorities()).toEqual({ detail: "P3", inbox: "P3", list: "P3" });
    await act(async () => {
      again.reject(closed());
      await again.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(
        writesOf(after)
          .rows()
          .map((row) => row.status)
      ).toEqual(["refused"])
    );
    await waitFor(() => expect(after.isFetching()).toBe(0));
    expect(shownPriorities()).toEqual({ detail: "P1", inbox: "P1", list: "P1" });
    reads.store(0);
    await readAll(after, reads);
    expect(shownPriorities()).toEqual({ detail: "P0", inbox: "P0", list: "P0" });
    const answerReads = reads.hold();

    await user.click(pendingRow("CORE-1 set to P3").getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(writesOf(after).rows()).toEqual([]));
    expect(cachedPriorities(after)).toEqual({ detail: 0, inbox: 0, list: 0 });
    expect(shownPriorities()).toEqual({ detail: "P0", inbox: "P0", list: "P0" });
    expect(after.isFetching()).toBe(0);
    answerReads();
  } finally {
    view?.unmount();
    patchIssue.mockRestore();
  }
});

test("a refusal reported with no Retry ends once a kept pick the reader retried after it lands", async () => {
  const older = Promise.withResolvers<Issue>();
  const newer = Promise.withResolvers<Issue>();
  const retried = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => Promise.withResolvers<Issue>().promise)
    .mockImplementationOnce(() => older.promise)
    .mockImplementationOnce(() => newer.promise)
    .mockImplementationOnce(() => retried.promise);
  let view: RenderResult | undefined;
  try {
    const after = await pickAndReload(["3"], KEPT_SEND_RESUME_MS + 1_000);
    const reads = dispatchReads();
    view = renderIn(
      after,
      <>
        <CachedPriority reads={reads} />
        <PendingWritesIndicator />
      </>
    );
    const user = userEvent.setup();
    await waitFor(() => expect(priorityTriggers()).toHaveLength(1));
    await pickPriority(user, "P0");
    await pickPriority(user, "P2");
    await act(async () => {
      older.reject(closed());
      await older.promise.catch(() => undefined);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(3));
    const reported = await screen.findByRole("alert");
    expect(within(reported).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    await user.click(pendingRow("CORE-1 set to P3").getByRole("button", { name: "Retry" }));
    expect(writesOf(after).rows()).toEqual([
      expect.objectContaining({ label: "CORE-1 set to P3", status: "queued" }),
      claimedPick(patchIssue.mock.calls[1]?.[2].key),
      expect.objectContaining({ label: "CORE-1 set to P2", status: "sending" }),
    ]);
    expect(
      within(screen.getByTestId("pending-writes")).queryByText("CORE-1 set to P0", { exact: false })
    ).not.toBeInTheDocument();
    expect(shownPriority()).toBe("P3");
    await act(async () => {
      newer.reject(closed());
      await newer.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(bodies(patchIssue)).toEqual([
        { priority: 3 },
        { priority: 0 },
        { priority: 2 },
        { priority: 3 },
      ])
    );
    expect(
      within(screen.getByRole("alert")).queryByRole("button", { name: "Retry" })
    ).not.toBeInTheDocument();
    expect(shownPriority()).toBe("P3");

    reads.store(3);
    await act(async () => {
      retried.resolve({ ...issue, priority: 3 });
      await retried.promise;
    });
    await waitFor(() => expect(writesOf(after).rows()).toEqual([]));
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(shownPriority()).toBe("P3");
  } finally {
    view?.unmount();
    patchIssue.mockRestore();
  }
});

test("a pick refused after a lapse and the same person's sign-in puts back the priority of Dispatch's newest answer since the sign-in, on every surface, before the issue is read again", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementationOnce(() => save.promise);
  const client = signedIn();
  const writes = writesOf(client);
  act(() => writes.signedIn("alice"));
  const picker = renderHook(
    () =>
      useIssueFieldWrite(issue.key, "priority", issuePriority({ priority: issue.priority }).own),
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  let surfaces: RenderResult | undefined;
  try {
    await act(async () => {
      picker.result.current.submit(0);
      await Promise.resolve();
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }]));
    act(() => {
      writes.signedIn(undefined);
      client.removeQueries({ predicate: (query) => query.queryKey[0] !== "whoami" });
    });
    act(() => writes.signedIn("alice"));
    const reads = dispatchReads();
    surfaces = renderIn(client, <Surfaces reads={reads} />);
    await waitFor(() =>
      expect(shownPriorities()).toEqual({ detail: "P0", inbox: "P0", list: "P0" })
    );
    reads.store(2);
    await readAll(client, reads);
    expect(shownPriorities()).toEqual({ detail: "P0", inbox: "P0", list: "P0" });
    const answerReads = reads.hold();

    await act(async () => {
      save.reject(closed());
      await save.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writes.rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    expect(picker.result.current.retry).toBeDefined();
    expect(cachedPriorities(client)).toEqual({ detail: 2, inbox: 2, list: 2 });
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
    await act(async () => answerReads());
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
  } finally {
    surfaces?.unmount();
    picker.unmount();
    patchIssue.mockRestore();
  }
});

async function dropPick(drop: (writes: Writes) => void) {
  const patchIssue = answerIssuePatches().mockImplementation(
    () => Promise.withResolvers<Issue>().promise
  );
  const client = signedInHolding();
  const writes = writesOf(client);
  act(() => writes.signedIn("alice"));
  const reads = dispatchReads();
  const view = renderIn(
    client,
    <>
      <Surfaces reads={reads} />
      <CachedPriority reads={reads} />
    </>
  );
  const user = userEvent.setup();
  try {
    await waitFor(() =>
      expect(shownPriorities()).toEqual({ detail: "P1", inbox: "P1", list: "P1" })
    );
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }]));
    expect(shownPriorities()).toEqual({ detail: "P0", inbox: "P0", list: "P0" });
    const answerReads = reads.hold();
    await act(async () => drop(writes));
    const left = {
      cached: cachedPriorities(client),
      held: writes.rows().length,
      shown: shownPriorities(),
    };
    answerReads();
    return left;
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
}

const putBackAtOnce = {
  cached: { detail: 1, inbox: 1, list: 1 },
  held: 0,
  shown: { detail: "P1", inbox: "P1", list: "P1" },
};

test("a pick dropped as another person signs in on the page puts back the priority Dispatch last confirmed at once, before any read answers", async () => {
  expect(await dropPick((writes) => writes.signedIn("bob"))).toEqual(putBackAtOnce);
});

test("a pick dropped as its person's sign-out in another tab lands puts back the priority Dispatch last confirmed at once, before any read answers", async () => {
  const lapse = (writes: Writes) => {
    writes.holdFor("alice");
    writes.signedIn(undefined);
  };
  expect(await dropPick(lapse)).toEqual(putBackAtOnce);
});

test("an answer that lands while a pick is unsaved keeps the pick on the issue, a project list and an Inbox row, with the picker gone", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const client = signedIn();
  const reads = dispatchReads();
  const surfaces = renderIn(client, <Surfaces reads={reads} />);
  const picker = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P2");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 2 }]));
    picker.unmount();

    await act(() =>
      Promise.all(
        [detailKey, listKey, inboxKey].map((queryKey) => client.refetchQueries({ queryKey }))
      )
    );
    act(() => mergeIssue(client, { ...issue, priority: 1, title: "Review the spec again" }));
    expect(cachedPriorities(client)).toEqual({ detail: 2, inbox: 2, list: 2 });
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
    expect(client.getQueryData<IssueDetails>(detailKey)?.title).toBe("Review the spec again");

    reads.store(2);
    await act(async () => {
      save.resolve({ ...issue, priority: 2, title: "Review the spec again" });
      await save.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
  } finally {
    surfaces.unmount();
    picker.unmount();
    patchIssue.mockRestore();
  }
});

test("a read that answers after the pick landed with the value from before it does not show that value", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const client = signedIn();
  const reads = dispatchReads();
  const surfaces = renderIn(client, <Surfaces reads={reads} />);
  const picker = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P2");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 2 }]));
    const answerEarlyReads = reads.hold();
    const early = Promise.all(
      [detailKey, listKey, inboxKey].map((queryKey) => client.refetchQueries({ queryKey }))
    );
    reads.store(2);
    await act(async () => {
      save.resolve({ ...issue, priority: 2 });
      await save.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));

    const answerLateReads = reads.hold();
    await act(async () => {
      answerEarlyReads();
      await early;
    });
    expect(cachedPriorities(client)).toEqual({ detail: 2, inbox: 2, list: 2 });
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });

    await act(async () => {
      answerLateReads();
      await client.refetchQueries({ queryKey: listKey });
    });
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
  } finally {
    surfaces.unmount();
    picker.unmount();
    patchIssue.mockRestore();
  }
});

test("a read held at a landing that is then cancelled leaves the list at the landed value, and its next read answers for itself", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  const answerReads = reads.hold();
  try {
    await pickPriority(user, "P2");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 2 }]));
    void client.prefetchQuery({ queryFn: reads.list, queryKey: listKey });
    reads.store(2);
    await act(async () => {
      save.resolve({ ...issue, priority: 2 });
      await save.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));

    await act(() => client.cancelQueries({ queryKey: listKey }));
    expect(client.getQueryState(listKey)?.fetchStatus).toBe("idle");
    expect(cachedPriorities(client).list).toBe(2);

    reads.store(3);
    answerReads();
    await act(() => client.fetchQuery({ queryFn: reads.list, queryKey: listKey }));
    expect(cachedPriorities(client).list).toBe(3);
  } finally {
    answerReads();
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a read sent before a pick landed that answers after it is older than the landing: a refusal after it puts back the landed value", async () => {
  const save = Promise.withResolvers<Issue>();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => save.promise)
    .mockImplementationOnce(() => refusal.promise);
  const client = signedIn();
  const reads = dispatchReads();
  const surfaces = renderIn(client, <Surfaces reads={reads} />);
  const picker = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P2");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 2 }]));
    await pickPriority(user, "P0");
    const answerEarlyReads = reads.hold();
    const early = Promise.all(
      [detailKey, listKey, inboxKey].map((queryKey) => client.refetchQueries({ queryKey }))
    );
    reads.store(2);
    await act(async () => {
      save.resolve({ ...issue, priority: 2 });
      await save.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 2 }, { priority: 0 }]));
    await act(async () => {
      answerEarlyReads();
      await early;
    });
    expect(shownPriorities()).toEqual({ detail: "P0", inbox: "P0", list: "P0" });
    const answerReads = reads.hold();

    await act(async () => {
      refusal.reject(closed());
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    expect(cachedPriorities(client)).toEqual({ detail: 2, inbox: 2, list: 2 });
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
    await act(async () => answerReads());
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
  } finally {
    surfaces.unmount();
    picker.unmount();
    patchIssue.mockRestore();
  }
});

test("a read sent before a pick landed that answers after a later pick's refusal does not show the value from before the landing", async () => {
  const save = Promise.withResolvers<Issue>();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => save.promise)
    .mockImplementationOnce(() => refusal.promise);
  const client = signedIn();
  const reads = dispatchReads();
  const surfaces = renderIn(client, <Surfaces reads={reads} />);
  const picker = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  const landedAt = "2026-09-09T00:01:00Z";
  const seen: string[] = [];
  const see = (step: string) => {
    const { detail, inbox, list } = shownPriorities();
    seen.push(`${step}: detail ${detail} list ${list} inbox ${inbox}`);
  };
  try {
    await pickPriority(user, "P2");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 2 }]));
    await pickPriority(user, "P0");
    const answerEarlyReads = reads.hold();
    const early = Promise.all(
      [detailKey, listKey, inboxKey].map((queryKey) => client.refetchQueries({ queryKey }))
    );
    const answerLaterReads = reads.hold();
    reads.store(2, { updated_at: landedAt });
    await act(async () => {
      save.resolve({ ...issue, priority: 2, updated_at: landedAt });
      await save.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 2 }, { priority: 0 }]));
    see("P2 lands while P0 is live");

    await act(async () => {
      refusal.reject(closed());
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before the reads answer");
    await act(async () => {
      answerEarlyReads();
      await early;
    });
    see("the reads sent before the landing answer P1");
    await act(async () => answerLaterReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the reads the refusal started answer");

    expect(seen).toEqual([
      "P2 lands while P0 is live: detail P0 list P0 inbox P0",
      "P0 refused, before the reads answer: detail P2 list P2 inbox P2",
      "the reads sent before the landing answer P1: detail P2 list P2 inbox P2",
      "the reads the refusal started answer: detail P2 list P2 inbox P2",
    ]);
  } finally {
    surfaces.unmount();
    picker.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused priority pick with no newer live pick puts back the confirmed priority and shows Dispatch's reason with Retry", async () => {
  const patchIssue = answerIssuePatches().mockRejectedValueOnce(
    new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" })
  );
  const client = signedIn();
  const reads = dispatchReads();
  const detailRead = mock(reads.detail);
  const view = renderIn(client, <CachedPriority reads={{ ...reads, detail: detailRead }} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("CORE-1 is closed");
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(cachedPriorities(client)).toEqual({ detail: 1, inbox: 1, list: 1 });
    expect(shownPriority()).toBe("P1");
    await waitFor(() => expect(detailRead).toHaveBeenCalledTimes(1));
    expect(shownPriority()).toBe("P1");
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused pick whose older pick was refused before it puts back the priority shown at the first pick, not the older pick, with Dispatch's reason and Retry, and reads the issue again", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  const client = signedIn();
  client.setQueryData(detailKey, { ...details, priority: 3 });
  client.setQueryData(listKey, [{ ...summary, priority: 3 }]);
  client.setQueryData(inboxKey, [{ ...inboxRow, priority: 3 }]);
  const reads = dispatchReads();
  reads.store(3);
  const detailRead = mock(reads.detail);
  const view = renderIn(client, <CachedPriority reads={{ ...reads, detail: detailRead }} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P1");
    await pickPriority(user, "P2");
    expect(
      writesOf(client)
        .rows()
        .map((row) => [row.label, row.status])
    ).toEqual([
      ["CORE-1 set to P1", "sending"],
      ["CORE-1 set to P2", "queued"],
    ]);

    await act(async () => {
      first.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" }));
      await first.promise.catch(() => undefined);
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 1 }, { priority: 2 }]));
    const reported = await screen.findByRole("alert");
    expect(reported).toHaveTextContent("CORE-1 is closed");
    expect(within(reported).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(shownPriority()).toBe("P2");
    expect(cachedPriorities(client)).toEqual({ detail: 2, inbox: 2, list: 2 });
    const readsBefore = detailRead.mock.calls.length;
    const answerReads = reads.hold();

    await act(async () => {
      second.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" }));
      await second.promise.catch(() => undefined);
    });
    const alert = await screen.findByRole("alert");
    await waitFor(() =>
      expect(within(alert).getByRole("button", { name: "Retry" })).toBeInTheDocument()
    );
    expect(alert).toHaveTextContent("CORE-1 is closed");
    expect(shownPriority()).toBe("P3");
    expect(cachedPriorities(client)).toEqual({ detail: 3, inbox: 3, list: 3 });
    await waitFor(() => expect(detailRead.mock.calls.length).toBeGreaterThan(readsBefore));
    await act(async () => answerReads());
    expect(shownPriority()).toBe("P3");
    expect(bodies(patchIssue)).toEqual([{ priority: 1 }, { priority: 2 }]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused pick puts back the priority of Dispatch's newest answer, another person's P0 read while it was out, until the app's one read of the issue after it answers with another", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementationOnce(() => save.promise);
  const client = signedIn();
  client.setQueryData(detailKey, { ...details, priority: 3 });
  client.setQueryData(listKey, [{ ...summary, priority: 3 }]);
  client.setQueryData(inboxKey, [{ ...inboxRow, priority: 3 }]);
  const reads = dispatchReads();
  reads.store(3);
  const detailRead = mock(reads.detail);
  const view = renderIn(client, <CachedPriority reads={{ ...reads, detail: detailRead }} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P1");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 1 }]));
    reads.store(0);
    await act(() => client.refetchQueries({ queryKey: detailKey }));
    expect(shownPriority()).toBe("P1");
    expect(cachedPriorities(client)).toEqual({ detail: 1, inbox: 1, list: 1 });
    reads.store(2);
    const answerReads = reads.hold();
    const readsBefore = detailRead.mock.calls.length;

    await act(async () => {
      save.reject(closed());
      await save.promise.catch(() => undefined);
    });
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("CORE-1 is closed");
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeInTheDocument();
    expect(shownPriority()).toBe("P0");
    expect(cachedPriorities(client)).toEqual({ detail: 0, inbox: 0, list: 0 });
    await waitFor(() => expect(detailRead.mock.calls.length).toBe(readsBefore + 1));
    expect(shownPriority()).toBe("P0");

    await act(async () => answerReads());
    await waitFor(() => expect(shownPriority()).toBe("P2"));
    expect(client.getQueryData<IssueDetails>(detailKey)?.priority).toBe(2);
    expect(detailRead.mock.calls.length).toBe(readsBefore + 1);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

for (const [older, newer] of [
  ["detail", "list"],
  ["list", "detail"],
] as const) {
  test(`a refused pick puts back the priority of the newer of two reads of the issue: the ${newer}'s, read again after the ${older}'s`, async () => {
    const save = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockImplementationOnce(() => save.promise);
    const client = signedInHolding();
    const reads = dispatchReads();
    reads.store(3);
    const keys = { detail: detailKey, list: listKey } as const;
    const view = renderIn(
      client,
      <>
        <Surfaces reads={reads} />
        <CachedPriority reads={reads} />
      </>
    );
    const user = userEvent.setup();
    try {
      await waitFor(() =>
        expect(shownPriorities()).toEqual({ detail: "P3", inbox: "P3", list: "P3" })
      );
      await act(() => client.refetchQueries({ queryKey: keys[older] }));
      reads.store(1);
      await act(() => client.refetchQueries({ queryKey: keys[newer] }));
      await waitFor(() => expect(shownPriorities()[newer]).toBe("P1"));
      expect(shownPriorities()[older], `the ${older} read before Dispatch stored P1`).toBe("P3");

      await pickPriority(user, "P0");
      await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }]));
      const answerReads = reads.hold();
      await act(async () => {
        save.reject(closed());
        await save.promise.catch(() => undefined);
      });
      await waitFor(() =>
        expect(writesOf(client).rows()).toEqual([
          claimedPick(patchIssue.mock.calls.at(-1)?.[2].key),
        ])
      );
      expect(shownPriorities(), "P0 refused, before the re-read answers").toEqual({
        detail: "P1",
        inbox: "P1",
        list: "P1",
      });
      await act(async () => answerReads());
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(shownPriorities(), "the re-read answers").toEqual({
        detail: "P1",
        inbox: "P1",
        list: "P1",
      });
    } finally {
      view.unmount();
      patchIssue.mockRestore();
    }
  });
}

test("a read sent while no pick is live is as new as its request: a refusal after its answer puts back its value, not an older landing's", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  const client = signedIn();
  client.setQueryData(detailKey, { ...details, priority: 3 });
  client.setQueryData(listKey, [{ ...summary, priority: 3 }]);
  client.setQueryData(inboxKey, [{ ...inboxRow, priority: 3 }]);
  const reads = dispatchReads();
  reads.store(3);
  const surfaces = renderIn(client, <Surfaces reads={reads} />);
  const picker = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) => {
    const { detail, inbox, list } = shownPriorities();
    seen.push(`${step}: detail ${detail} list ${list} inbox ${inbox}`);
  };
  try {
    await pickPriority(user, "P1");
    reads.store(1);
    await act(async () => {
      first.resolve({ ...issue, priority: 1 });
      await first.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("P1 lands and is read again");
    reads.store(0);
    const answerRead = reads.hold();
    const read = client.refetchQueries({ queryKey: detailKey });
    await pickPriority(user, "P2");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 1 }, { priority: 2 }]));
    see("P2 picked while that read is out");
    await act(async () => {
      answerRead();
      await read;
    });
    see("the read answers P0");
    const answerReads = reads.hold();

    await act(async () => {
      second.reject(closed());
      await second.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P2 refused, before the re-read answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the re-read answers");

    expect(seen).toEqual([
      "P1 lands and is read again: detail P1 list P1 inbox P1",
      "P2 picked while that read is out: detail P2 list P2 inbox P2",
      "the read answers P0: detail P2 list P2 inbox P2",
      "P2 refused, before the re-read answers: detail P0 list P0 inbox P0",
      "the re-read answers: detail P0 list P0 inbox P0",
    ]);
  } finally {
    surfaces.unmount();
    picker.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused pick puts back the priority the reads a retried save's landing started answered, not the older answer of that save", async () => {
  const retried = Promise.withResolvers<Issue>();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockRejectedValueOnce(closed())
    .mockImplementationOnce(() => retried.promise)
    .mockImplementationOnce(() => save.promise);
  const client = signedInHolding();
  const reads = dispatchReads();
  reads.store(1);
  const view = renderIn(
    client,
    <>
      <Surfaces reads={reads} />
      <CachedPriority reads={reads} />
    </>
  );
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) => {
    const { detail, inbox, list } = shownPriorities();
    seen.push(`${step}: detail ${detail} list ${list} inbox ${inbox}`);
  };
  try {
    await waitFor(() =>
      expect(shownPriorities()).toEqual({ detail: "P1", inbox: "P1", list: "P1" })
    );
    saveStatus(client);
    await waitFor(() =>
      expect(
        writesOf(client)
          .rows()
          .map((row) => row.status)
      ).toEqual(["refused"])
    );
    const [refused] = writesOf(client).rows();
    act(() => writesOf(client).retry(refused?.id ?? 0));
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    reads.store(2);
    await act(async () => {
      retried.resolve({ ...issue, priority: 1, status: "done" });
      await retried.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the status save retried and answered at P1, the reads after its landing at P2");
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(3));
    see("P0 picked");
    const answerReads = reads.hold();

    await act(async () => {
      save.reject(closed());
      await save.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before the re-read answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the re-read answers");

    expect(seen).toEqual([
      "the status save retried and answered at P1, the reads after its landing at P2: detail P2 list P2 inbox P2",
      "P0 picked: detail P0 list P0 inbox P0",
      "P0 refused, before the re-read answers: detail P2 list P2 inbox P2",
      "the re-read answers: detail P2 list P2 inbox P2",
    ]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a pick refused after a read older than the cached issue answered puts back the priority that read answered, not the refused pick", async () => {
  const assign = Promise.withResolvers<Issue>();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => assign.promise)
    .mockImplementationOnce(() => refusal.promise);
  const client = signedIn();
  const reads = dispatchReads();
  const surfaces = renderIn(client, <Surfaces reads={reads} />);
  const picker = renderIn(client, <CachedPriority reads={reads} />);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const assignee = renderHook(() => useIssueFieldWrite(issue.key, "assignee", issue.assignee), {
    wrapper,
  });
  const user = userEvent.setup();
  const landedAt = "2026-09-09T00:01:00Z";
  const seen: string[] = [];
  const see = (step: string) => {
    const { detail, inbox, list } = shownPriorities();
    seen.push(`${step}: detail ${detail} list ${list} inbox ${inbox}`);
  };
  try {
    await act(async () => {
      assignee.result.current.submit("bob");
      await Promise.resolve();
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ assignee: "bob" }]));
    await pickPriority(user, "P0");
    see("P0 picked behind the assignee save");
    reads.store(2, { updated_at: "2026-09-09T00:00:30Z" });
    const answerEarlyRead = reads.hold();
    const early = client.refetchQueries({ queryKey: detailKey });
    const answerLaterReads = reads.hold();
    reads.store(2, { assignee: "bob", updated_at: landedAt });
    await act(async () => {
      assign.resolve({ ...issue, assignee: "bob", priority: 2, updated_at: landedAt });
      await assign.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ assignee: "bob" }, { priority: 0 }]));
    await act(async () => {
      answerEarlyRead();
      await early;
    });
    expect(client.getQueryData<IssueDetails>(detailKey)).toMatchObject({
      assignee: "bob",
      priority: 0,
      updated_at: landedAt,
    });
    see("the read sent before the landing answers P2");

    await act(async () => {
      refusal.reject(closed());
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before a newer read answers");
    await act(async () => answerLaterReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the newer reads answer");

    expect(seen).toEqual([
      "P0 picked behind the assignee save: detail P0 list P0 inbox P0",
      "the read sent before the landing answers P2: detail P0 list P0 inbox P0",
      "P0 refused, before a newer read answers: detail P2 list P2 inbox P2",
      "the newer reads answer: detail P2 list P2 inbox P2",
    ]);
  } finally {
    assignee.unmount();
    surfaces.unmount();
    picker.unmount();
    patchIssue.mockRestore();
  }
});

function saveTitle(client: DispatchQueryClient, title: string): void {
  act(() => {
    void writesOf(client)
      .run({
        detail: null,
        inline: true,
        kind: plainWrite,
        label: `CORE-1 renamed to ${title}`,
        presentation: "indicator",
        request: issuePatchRequest(issue.key, { title }),
        target: `issue:${issue.key}`,
      })
      .then((next) => {
        if (next === null) void client.invalidateQueries({ queryKey: detailKey });
        else mergeIssue(client, next);
        void client.invalidateQueries({ queryKey: ["issues"] });
      })
      .catch(() => undefined);
  });
}

test("a refused pick puts back the priority a save of the issue's title answered, not the older reads' one", async () => {
  const title = Promise.withResolvers<Issue>();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => title.promise)
    .mockImplementationOnce(() => save.promise);
  const client = signedInHolding();
  writesOf(client);
  const reads = dispatchReads();
  const view = renderIn(
    client,
    <>
      <Surfaces reads={reads} />
      <CachedPriority reads={reads} />
    </>
  );
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) => {
    const { detail, inbox, list } = shownPriorities();
    seen.push(`${step}: detail ${detail} list ${list} inbox ${inbox}`);
  };
  try {
    await waitFor(() =>
      expect(shownPriorities()).toEqual({ detail: "P1", inbox: "P1", list: "P1" })
    );
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the issue, the list and the Inbox read at P1");
    reads.store(2);
    const answerReads = reads.hold();
    saveTitle(client, "Review the spec again");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ title: "Review the spec again" }]));
    await act(async () => {
      title.resolve({ ...issue, priority: 2, title: "Review the spec again" });
      await title.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    see("the title saved, its answer at P2 merged into the issue");
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("P0 picked");

    await act(async () => {
      save.reject(closed());
      await save.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before any read sent after the title save answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the reads answer");

    expect(seen).toEqual([
      "the issue, the list and the Inbox read at P1: detail P1 list P1 inbox P1",
      "the title saved, its answer at P2 merged into the issue: detail P2 list P1 inbox P1",
      "P0 picked: detail P0 list P0 inbox P0",
      "P0 refused, before any read sent after the title save answers: detail P2 list P2 inbox P2",
      "the reads answer: detail P2 list P2 inbox P2",
    ]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused priority pick puts back the priority an assignee pick that landed before it answered, not the older reads' one", async () => {
  const assign = Promise.withResolvers<Issue>();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => assign.promise)
    .mockImplementationOnce(() => refusal.promise);
  const client = signedInHolding();
  const reads = dispatchReads();
  const surfaces = renderIn(client, <Surfaces reads={reads} />);
  const picker = renderIn(client, <CachedPriority reads={reads} />);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const assignee = renderHook(() => useIssueFieldWrite(issue.key, "assignee", issue.assignee), {
    wrapper,
  });
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) => {
    const { detail, inbox, list } = shownPriorities();
    seen.push(`${step}: detail ${detail} list ${list} inbox ${inbox}`);
  };
  try {
    await waitFor(() =>
      expect(shownPriorities()).toEqual({ detail: "P1", inbox: "P1", list: "P1" })
    );
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the issue, the list and the Inbox read at P1");
    await act(async () => {
      assignee.result.current.submit("bob");
      await Promise.resolve();
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ assignee: "bob" }]));
    await pickPriority(user, "P0");
    see("P0 picked behind the assignee save");
    reads.store(2, { assignee: "bob" });
    const answerReads = reads.hold();
    await act(async () => {
      assign.resolve({ ...issue, assignee: "bob", priority: 2 });
      await assign.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ assignee: "bob" }, { priority: 0 }]));
    see("the assignee save lands at P2, and P0 goes out");

    await act(async () => {
      refusal.reject(closed());
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before any read sent after the landing answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the reads answer");

    expect(seen).toEqual([
      "the issue, the list and the Inbox read at P1: detail P1 list P1 inbox P1",
      "P0 picked behind the assignee save: detail P0 list P0 inbox P0",
      "the assignee save lands at P2, and P0 goes out: detail P0 list P0 inbox P0",
      "P0 refused, before any read sent after the landing answers: detail P2 list P2 inbox P2",
      "the reads answer: detail P2 list P2 inbox P2",
    ]);
  } finally {
    assignee.unmount();
    surfaces.unmount();
    picker.unmount();
    patchIssue.mockRestore();
  }
});

function releaseClaim(client: DispatchQueryClient, answer: Promise<Issue>): void {
  act(() => {
    void writesOf(client)
      .run({
        detail: null,
        inline: true,
        kind: plainWrite,
        label: `Claim on ${issue.key} released`,
        presentation: "indicator",
        method: "DELETE",
        write: (bounds) => {
          bounds.sent?.({ method: "DELETE", path: `/api/v1/issues/${issue.key}/claim` });
          return answer;
        },
      })
      .then((next) => {
        if (next !== null) mergeIssue(client, next);
        void client.invalidateQueries({ queryKey: ["issues"] });
      })
      .catch(() => undefined);
  });
}

test("a refused pick puts back the priority a pick that landed answered, not the older one a claim release off the issue's line answered after it", async () => {
  const pick = Promise.withResolvers<Issue>();
  const refusal = Promise.withResolvers<Issue>();
  const release = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => pick.promise)
    .mockImplementationOnce(() => refusal.promise);
  const client = signedInHolding();
  writesOf(client);
  const reads = dispatchReads();
  const view = renderIn(
    client,
    <>
      <Surfaces reads={reads} />
      <CachedPriority reads={reads} />
    </>
  );
  const user = userEvent.setup();
  const releasedAt = "2026-09-09T00:01:00Z";
  const pickedAt = "2026-09-09T00:02:00Z";
  const seen: string[] = [];
  const see = (step: string) => {
    const { detail, inbox, list } = shownPriorities();
    seen.push(`${step}: detail ${detail} list ${list} inbox ${inbox}`);
  };
  try {
    await waitFor(() =>
      expect(shownPriorities()).toEqual({ detail: "P1", inbox: "P1", list: "P1" })
    );
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the issue, the list and the Inbox read at P1");
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }]));
    releaseClaim(client, release.promise);
    see("P0 picked and the claim released, both out");
    reads.store(0, { updated_at: pickedAt });
    const answerReads = reads.hold();
    await act(async () => {
      pick.resolve({ ...issue, priority: 0, updated_at: pickedAt });
      await pick.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(1));
    see("P0 lands");
    await act(async () => {
      release.resolve({ ...issue, priority: 1, updated_at: releasedAt });
      await release.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    see("the release's answer, at P1 from before P0, arrives after P0's");
    await pickPriority(user, "P2");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }, { priority: 2 }]));
    see("P2 picked");

    await act(async () => {
      refusal.reject(closed());
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P2 refused, before any read sent after the release's answer answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the reads answer");

    expect(seen).toEqual([
      "the issue, the list and the Inbox read at P1: detail P1 list P1 inbox P1",
      "P0 picked and the claim released, both out: detail P0 list P0 inbox P0",
      "P0 lands: detail P0 list P0 inbox P0",
      "the release's answer, at P1 from before P0, arrives after P0's: detail P0 list P0 inbox P0",
      "P2 picked: detail P2 list P2 inbox P2",
      "P2 refused, before any read sent after the release's answer answers: detail P0 list P0 inbox P0",
      "the reads answer: detail P0 list P0 inbox P0",
    ]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused assignee pick puts back the person an Inbox row waited on in Dispatch's newest Inbox answer, though the issue's detail was read after it", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementationOnce(() => save.promise);
  const client = signedInHolding();
  let gate: Promise<void> | undefined;
  const read =
    <T,>(answer: T) =>
    async (): Promise<T> => {
      await gate;
      return answer;
    };
  const unassigned: InboxRow = {
    ...inboxRow,
    issue: { assignee: null, key: issue.key, title: issue.title },
    waiting_on_person: "dave",
  };
  const inboxRead = read([unassigned]);
  const detailRead = read<IssueDetails>({ ...details, assignee: null });
  const forever = { staleTime: Number.POSITIVE_INFINITY };
  function Inbox(): ReactNode {
    useQuery({ ...forever, queryFn: inboxRead, queryKey: inboxKey });
    return null;
  }
  function Detail(): ReactNode {
    useQuery({ ...issueQuery(issue.key), ...forever, queryFn: detailRead });
    return null;
  }
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const assignee = renderHook(() => useIssueFieldWrite(issue.key, "assignee", issue.assignee), {
    wrapper,
  });
  const inbox = renderIn(client, <Inbox />);
  let detail: RenderResult | undefined;
  const seen: string[] = [];
  const see = (step: string) => {
    const [row] = client.getQueryData<InboxRow[]>(inboxKey) ?? [];
    seen.push(`${step}: assignee ${row?.issue?.assignee} waiting on ${row?.waiting_on_person}`);
  };
  try {
    await waitFor(() => expect(client.getQueryData<InboxRow[]>(inboxKey)).toEqual([unassigned]));
    detail = renderIn(client, <Detail />);
    await waitFor(() => expect(client.getQueryData(detailKey)).toMatchObject({ assignee: null }));
    see("the Inbox read, then the issue");
    await act(async () => {
      assignee.result.current.submit("carol");
      await Promise.resolve();
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ assignee: "carol" }]));
    see("carol picked");
    const held = Promise.withResolvers<void>();
    gate = held.promise;

    await act(async () => {
      save.reject(
        new ApiError(400, {
          code: "ASSIGNEE_NOT_ALLOWED",
          error: '"carol" has not signed in to Dispatch',
        })
      );
      await save.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("carol refused, before the re-read answers");
    await act(async () => held.resolve());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the re-read answers");

    expect(seen).toEqual([
      "the Inbox read, then the issue: assignee null waiting on dave",
      "carol picked: assignee carol waiting on carol",
      "carol refused, before the re-read answers: assignee null waiting on dave",
      "the re-read answers: assignee null waiting on dave",
    ]);
  } finally {
    detail?.unmount();
    inbox.unmount();
    assignee.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused assignee pick restores the later Inbox assignment while recovery is held", async () => {
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockResolvedValueOnce({ ...issue, assignee: "alice", updated_at: OLDEST })
    .mockImplementationOnce(() => refusal.promise);
  const client = signedIn();
  const reads = dispatchReads();
  reads.store(2, { assignee: "alice", updated_at: OLDEST });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result, unmount } = renderHook(
    () => {
      const inbox = useQuery({
        queryFn: reads.inbox,
        queryKey: inboxKey,
        staleTime: Number.POSITIVE_INFINITY,
      });
      return useIssueFieldWrite(issue.key, "assignee", inbox.data?.[0]?.issue?.assignee ?? null);
    },
    { wrapper }
  );
  const inboxRowNow = () => client.getQueryData<InboxRow[]>(inboxKey)?.[0];
  let releaseRecovery: (() => void) | undefined;
  try {
    await act(async () => result.current.submit("alice"));
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ assignee: "alice" }]));
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(client.getQueryData<IssueDetails>(detailKey)?.assignee).toBe("alice");

    reads.store(2, { assignee: "bob", updated_at: NEWEST });
    await act(async () => {
      await client.fetchQuery({ queryFn: reads.inbox, queryKey: inboxKey, staleTime: 0 });
    });
    expect(inboxRowNow()).toMatchObject({ issue: { assignee: "bob" }, waiting_on_person: "bob" });

    reads.store(2, { assignee: "dave" });
    releaseRecovery = reads.hold();
    await act(async () => result.current.submit("carol"));
    await waitFor(() => expect(bodies(patchIssue).at(-1)).toEqual({ assignee: "carol" }));
    expect(inboxRowNow()).toMatchObject({ issue: { assignee: "carol" } });
    await act(async () => refusal.reject(closed()));
    await waitFor(() => expect(result.current.failed).toBe(true));
    expect(client.getQueryState(inboxKey)?.fetchStatus).toBe("fetching");
    expect(inboxRowNow()).toMatchObject({ issue: { assignee: "bob" }, waiting_on_person: "bob" });
    expect(client.getQueryData<IssueDetails>(detailKey)?.assignee).toBe("bob");

    await act(async () => releaseRecovery?.());
    await waitFor(() => expect(inboxRowNow()?.issue?.assignee).toBe("dave"));
  } finally {
    releaseRecovery?.();
    unmount();
    patchIssue.mockRestore();
  }
});

const projects: Project[] = [
  {
    created_at: "2026-10-01T00:00:00Z",
    default_repo: "acme/widgets",
    gated_steps: [],
    key: "CORE",
    name: "Core",
    open_asks: 0,
    proven_sessions: false,
  },
];

function renderRepo(repo: string | null, resolved: string | null) {
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
  const detailRead = mock(() =>
    Promise.reject<IssueDetails>(new Error("the test seeds this query"))
  );
  const client = signedIn();
  client.setQueryData(detailKey, { ...details, repo, resolved_repo: resolved });
  client.setQueryData(listKey, [{ ...summary, repo, resolved_repo: resolved }]);
  function CachedRepo(): ReactNode {
    const cached = useQuery<IssueDetails>({
      queryFn: detailRead,
      queryKey: detailKey,
      staleTime: Number.POSITIVE_INFINITY,
    });
    if (cached.data === undefined) return null;
    return (
      <RepoControl
        issueKey={cached.data.key}
        project={cached.data.project}
        repo={cached.data.repo}
        resolvedRepo={cached.data.resolved_repo}
      />
    );
  }
  const view = renderIn(client, <CachedRepo />);
  const trigger = () => screen.getByRole("button", { name: pickNamed("Repository of CORE-1") });
  const suggestions = () => repoSuggestions(panelOf(trigger()));
  return {
    client,
    detailRead,
    suggestions,
    trigger,
    unmount: () => {
      view.unmount();
      listProjects.mockRestore();
    },
  };
}

test("a refused repository pick puts back the repository Dispatch last confirmed and shows its reason with Retry", async () => {
  const patchIssue = answerIssuePatches().mockRejectedValueOnce(
    new ApiError(400, {
      code: "INVALID_ISSUE",
      error: "acme/gadgets cannot be the repository of CORE-1",
    })
  );
  const { client, detailRead, suggestions, trigger, unmount } = renderRepo(null, "acme/widgets");
  const user = userEvent.setup();
  try {
    await user.hover(trigger());
    await user.click(trigger());
    await waitFor(() => expect(suggestions()).toEqual(["acme/widgets"]));
    await pickRepo(user, trigger, "acme/gadgets");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("acme/gadgets cannot be the repository of CORE-1");
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeTruthy();
    await user.click(trigger());
    expect(within(panelOf(trigger())).getByRole("option", { name: "Inherit" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    expect(trigger()).toHaveAccessibleDescription(
      "acme/widgets, inherited or the project's default"
    );
    const [row] = client.getQueryData<IssueSummary[]>(listKey) ?? [];
    expect([row?.repo, row?.resolved_repo]).toEqual([null, "acme/widgets"]);
    await waitFor(() => expect(detailRead).toHaveBeenCalledTimes(1));
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("an Inherit pick of the repository shows the repository the issue showed before, not as its own, until the answer names the inherited one", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { suggestions, trigger, unmount } = renderRepo("acme/gadgets", "acme/gadgets");
  const user = userEvent.setup();
  try {
    expect(trigger()).toHaveAccessibleDescription("acme/gadgets");
    await user.hover(trigger());
    await user.click(trigger());
    await waitFor(() => expect(suggestions()).toEqual(["acme/widgets", "acme/gadgets"]));
    await pickRepo(user, trigger, "");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ repo: null }]));
    expect(trigger()).toHaveAccessibleDescription(
      "acme/gadgets, inherited or the project's default"
    );

    await act(async () => {
      save.resolve({ ...issue, repo: null, resolved_repo: "acme/widgets" });
      await save.promise;
    });
    await waitFor(() =>
      expect(trigger()).toHaveAccessibleDescription(
        "acme/widgets, inherited or the project's default"
      )
    );
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

function dueDateReads(day: string | null) {
  let stored = day;
  return {
    detail: mock(async (): Promise<IssueDetails> => ({ ...details, due_date: stored })),
    store: (next: string | null) => {
      stored = next;
    },
  };
}

function renderDueDate(client: DispatchQueryClient, detailRead: () => Promise<IssueDetails>) {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return renderHook(
    () => {
      const cached = useQuery({
        ...issueQuery(issue.key),
        queryFn: detailRead,
        staleTime: Number.POSITIVE_INFINITY,
      });
      return useIssueDueDate(issue.key, cached.data?.due_date ?? null);
    },
    { wrapper }
  );
}

function cachedDueDates(client: DispatchQueryClient) {
  return {
    detail: client.getQueryData<IssueDetails>(detailKey)?.due_date,
    list: client.getQueryData<IssueSummary[]>(listKey)?.[0]?.due_date,
  };
}

test("a due-date pick joins the issue's line in the write store and patches due_date alone", async () => {
  const status = Promise.withResolvers<Issue>();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => status.promise)
    .mockImplementationOnce(() => save.promise);
  const client = signedIn();
  const dispatch = dueDateReads(null);
  const dueDate = renderDueDate(client, dispatch.detail);
  try {
    act(() => {
      void writesOf(client)
        .run({
          detail: null,
          kind: plainWrite,
          label: "CORE-1 set to done",
          presentation: "indicator",
          request: issuePatchRequest(issue.key, { status: "done" }),
          target: `issue:${issue.key}`,
        })
        .catch(() => undefined);
    });
    await act(async () => {
      dueDate.result.current.submit("2026-12-10");
      await Promise.resolve();
    });
    expect(
      writesOf(client)
        .rows()
        .map((row) => [row.target, row.status])
    ).toEqual([
      ["issue:CORE-1", "sending"],
      ["issue:CORE-1", "queued"],
    ]);
    expect(dueDate.result.current.shown).toBe("2026-12-10");
    expect(cachedDueDates(client)).toEqual({ detail: "2026-12-10", list: "2026-12-10" });
    expect(bodies(patchIssue)).toEqual([{ status: "done" }]);

    await act(async () => {
      status.resolve({ ...issue, status: "done" });
      await status.promise;
    });
    await waitFor(() =>
      expect(bodies(patchIssue)).toEqual([{ status: "done" }, { due_date: "2026-12-10" }])
    );
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { due_date: "2026-12-10" }, keyedAttempt);
    dispatch.store("2026-12-10");
    await act(async () => {
      save.resolve({ ...issue, due_date: "2026-12-10", status: "done" });
      await save.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    await waitFor(() => expect(dispatch.detail).toHaveBeenCalledTimes(1));
    expect(cachedDueDates(client)).toEqual({ detail: "2026-12-10", list: "2026-12-10" });
    expect(dueDate.result.current.shown).toBe("2026-12-10");
    expect(dueDate.result.current.failed).toBe(false);
  } finally {
    dueDate.unmount();
    patchIssue.mockRestore();
  }
});

test("a due-date pick behind a waiting due-date pick takes it out: one request carries the newest", async () => {
  const first = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementation(stores);
  const client = signedIn();
  const dispatch = dueDateReads(null);
  const dueDate = renderDueDate(client, dispatch.detail);
  const pick = (day: string) =>
    act(async () => {
      dueDate.result.current.submit(day);
      await Promise.resolve();
    });
  const writes = writesOf(client);
  try {
    await pick("2026-12-03");
    await pick("2026-12-10");
    await pick("2026-12-17");
    expect(writes.rows().map((row) => [writes.requestOf(row.id)?.body, row.status])).toEqual([
      [{ due_date: "2026-12-03" }, "sending"],
      [{ due_date: "2026-12-17" }, "queued"],
    ]);
    expect(dueDate.result.current.shown).toBe("2026-12-17");
    expect(cachedDueDates(client)).toEqual({ detail: "2026-12-17", list: "2026-12-17" });

    dispatch.store("2026-12-17");
    await act(async () => {
      first.resolve({ ...issue, due_date: "2026-12-03" });
      await first.promise;
    });
    await waitFor(() => expect(writes.rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([{ due_date: "2026-12-03" }, { due_date: "2026-12-17" }]);
    await waitFor(() => expect(dispatch.detail).toHaveBeenCalled());
    expect(dueDate.result.current.shown).toBe("2026-12-17");
    expect(cachedDueDates(client)).toEqual({ detail: "2026-12-17", list: "2026-12-17" });
    expect(dueDate.result.current.failed).toBe(false);
  } finally {
    dueDate.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused due-date pick puts back the day Dispatch last confirmed", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementationOnce(() => save.promise);
  const client = signedIn();
  client.setQueryData(detailKey, { ...details, due_date: "2026-12-03" });
  client.setQueryData(listKey, [{ ...summary, due_date: "2026-12-03" }]);
  const dispatch = dueDateReads("2026-12-03");
  const dueDate = renderDueDate(client, dispatch.detail);
  try {
    await act(async () => {
      dueDate.result.current.submit("2026-12-10");
      await Promise.resolve();
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ due_date: "2026-12-10" }]));
    dispatch.store("2026-12-05");
    await act(() => client.refetchQueries({ queryKey: detailKey }));
    expect(cachedDueDates(client)).toEqual({ detail: "2026-12-10", list: "2026-12-10" });

    await act(async () => {
      save.reject(closed());
      await save.promise.catch(() => undefined);
    });
    await waitFor(() => expect(dueDate.result.current.failed).toBe(true));
    expect(cachedDueDates(client)).toEqual({ detail: "2026-12-05", list: "2026-12-05" });
    expect(dueDate.result.current.shown).toBe("2026-12-05");
    await waitFor(() => expect(dispatch.detail).toHaveBeenCalledTimes(2));
    expect(dueDate.result.current.shown).toBe("2026-12-05");
  } finally {
    dueDate.unmount();
    patchIssue.mockRestore();
  }
});

test.each([
  ["priority", 1, "until Dispatch has answered the read after it"],
  ["assignee", "bob", "no longer"],
  ["due_date", "2026-12-10", "no longer"],
  ["repo", "acme/gadgets", "no longer"],
] as const)(
  "once Dispatch has refused a pick of the %s %o, its press is live %s",
  async (field, value, live) => {
    const save = Promise.withResolvers<Issue>();
    const read = Promise.withResolvers<IssueDetails>();
    const patchIssue = answerIssuePatches().mockImplementationOnce(() => save.promise);
    const client = signedIn();
    const detailRead = mock(() => read.promise);
    const picker = renderHook(
      () => {
        useQuery({ ...issueQuery(issue.key), queryFn: detailRead, staleTime: Infinity });
        return useIssueFieldWrite(issue.key, field, null);
      },
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      }
    );
    const control = document.createElement("button");
    document.body.append(control);
    try {
      control.focus();
      armHeldControl(control);
      const press = pressOfWrite();
      await act(async () => {
        picker.result.current.submit(value);
        await Promise.resolve();
      });
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      expect(pressLive(press)).toBe(true);
      await act(async () => {
        save.reject(closed());
        await save.promise.catch(() => undefined);
      });
      await waitFor(() => expect(detailRead).toHaveBeenCalledTimes(1));
      await act(() => new Promise((resolve) => setTimeout(resolve, 50)));
      expect(pressLive(press)).toBe(live !== "no longer");
      await act(async () => read.resolve({ ...details, last_seq: 2 }));
      await waitFor(() => expect(pressLive(press)).toBe(false));
    } finally {
      control.remove();
      picker.unmount();
      patchIssue.mockRestore();
    }
  }
);

test("a due-date pick kept across a reload is sent again", async () => {
  const resent = Promise.withResolvers<void>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => Promise.withResolvers<Issue>().promise)
    .mockImplementation(async (key, input) => {
      await resent.promise;
      return stores(key, input);
    });
  try {
    const before = signedIn();
    const dueDate = renderDueDate(before, dueDateReads(null).detail);
    await act(async () => {
      dueDate.result.current.submit("2026-12-10");
      await Promise.resolve();
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ due_date: "2026-12-10" }]));
    reloadKeepingWrites(dueDate.unmount);
    const after = signedInHolding();
    writesOf(after).resume("alice");
    await act(() => replayLedgerIdle());
    await act(() => after.fetchQuery({ ...issueQuery(issue.key), queryFn: async () => details }));
    expect(after.getQueryData<IssueDetails>(detailKey)?.due_date).toBe("2026-12-10");

    await act(async () => resent.resolve());
    await waitFor(() => expect(writesOf(after).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([{ due_date: "2026-12-10" }, { due_date: "2026-12-10" }]);
    const keys = patchIssue.mock.calls.map((call) => call[2].key);
    expect(keys[1]).toBe(keys[0] as string);
  } finally {
    patchIssue.mockRestore();
  }
});

test("a due-date pick kept across a reload shows no due date, as Dispatch confirmed, while the replay ledger has not answered, and the kept pick once it answers", async () => {
  const patchIssue = answerIssuePatches().mockImplementation(
    () => Promise.withResolvers<Issue>().promise
  );
  try {
    const before = signedIn();
    const dueDate = renderDueDate(before, dueDateReads(null).detail);
    await act(async () => {
      dueDate.result.current.submit("2026-12-10");
      await Promise.resolve();
    });
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ due_date: "2026-12-10" }]));
    reloadKeepingWrites(dueDate.unmount);
    const after = signedInHolding();
    const ledger = holdReplayLedger();
    try {
      writesOf(after).resume("alice");
      const dispatch = dueDateReads(null);
      await act(() => after.fetchQuery({ ...issueQuery(issue.key), queryFn: dispatch.detail }));
      const field = renderDueDate(after, dispatch.detail);
      try {
        expect(ledger.asked(), "the reload asked the replay ledger").toBeGreaterThan(0);
        await waitFor(() =>
          expect(ledger.held(), "the replay ledger's open succeeded and is held").toBeGreaterThan(0)
        );
        expect(writesOf(after).rows(), "no pick resumed before the ledger answers").toEqual([]);
        expect(field.result.current.shown, "no due date, as Dispatch confirmed").toBeNull();
        expect(cachedDueDates(after).detail).toBeNull();
        expect(
          ledger.held(),
          "no due date was read while the ledger's answer was held"
        ).toBeGreaterThan(0);

        ledger.answer();
        await act(() => replayLedgerIdle());
        expect(ledger.held(), "every held answer was let through").toBe(0);
        await waitFor(() => expect(field.result.current.shown, "the kept pick").toBe("2026-12-10"));
        expect(cachedDueDates(after).detail).toBe("2026-12-10");
        expect(bodies(patchIssue)).toEqual([
          { due_date: "2026-12-10" },
          { due_date: "2026-12-10" },
        ]);
      } finally {
        field.unmount();
      }
    } finally {
      ledger.restore();
    }
  } finally {
    patchIssue.mockRestore();
  }
});

function predatingDueDates(answer: Issue): Issue {
  const { due_date: _dueDate, ...older } = answer;
  return older as Issue;
}

test("an assignee, a priority and a repository pick answered by a Dispatch that predates due dates still settle from the answer", async () => {
  const assignee = Promise.withResolvers<Issue>();
  const priority = Promise.withResolvers<Issue>();
  const repo = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => assignee.promise)
    .mockImplementationOnce(() => priority.promise)
    .mockImplementationOnce(() => repo.promise);
  const client = signedIn();
  const own = { repo: "acme/gadgets", resolved_repo: "acme/gadgets" };
  client.setQueryData(detailKey, { ...details, ...own });
  client.setQueryData(listKey, [{ ...summary, ...own }]);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const pickers = renderHook(
    () => ({
      assignee: useIssueFieldWrite(issue.key, "assignee", issue.assignee),
      priority: useIssueFieldWrite(issue.key, "priority", 1),
      repo: useIssueFieldWrite(issue.key, "repo", own.repo),
    }),
    { wrapper }
  );
  const shown = (on: Partial<Issue> | undefined) => ({
    assignee: on?.assignee,
    priority: on?.priority,
    priority_from: on?.priority_from,
    repo: on?.repo,
    resolved_priority: on?.resolved_priority,
    resolved_repo: on?.resolved_repo,
  });
  try {
    await act(async () => {
      pickers.result.current.assignee.submit("Bob@Example.com");
      await Promise.resolve();
    });
    await act(async () => {
      pickers.result.current.priority.submit(null);
      await Promise.resolve();
    });
    await act(async () => {
      pickers.result.current.repo.submit(null);
      await Promise.resolve();
    });
    const assigned = { ...issue, ...own, assignee: "bob@example.com", last_seq: 2 };
    await act(async () => {
      assignee.resolve(predatingDueDates(assigned));
      await assignee.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    const inheriting = {
      ...assigned,
      last_seq: 3,
      priority: null,
      priority_from: "CORE-0",
      resolved_priority: 0,
    } satisfies Issue;
    await act(async () => {
      priority.resolve(predatingDueDates(inheriting));
      await priority.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(3));
    await act(async () => {
      repo.resolve(
        predatingDueDates({ ...inheriting, last_seq: 4, repo: null, resolved_repo: "acme/widgets" })
      );
      await repo.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([
      { assignee: "Bob@Example.com" },
      { priority: null },
      { repo: null },
    ]);
    const settled = {
      assignee: "bob@example.com",
      priority: null,
      priority_from: "CORE-0",
      repo: null,
      resolved_priority: 0,
      resolved_repo: "acme/widgets",
    };
    expect(shown(client.getQueryData<IssueSummary[]>(listKey)?.[0])).toEqual(settled);
    expect(shown(client.getQueryData<IssueDetails>(detailKey))).toEqual(settled);
    expect(pickers.result.current.assignee.failed).toBe(false);
    expect(pickers.result.current.priority.failed).toBe(false);
    expect(pickers.result.current.repo.failed).toBe(false);
  } finally {
    pickers.unmount();
    patchIssue.mockRestore();
  }
});

test("pickLabel names a due date and its clear", () => {
  const set = pickLabel({ field: "due_date", issueKey: "CORE-1", value: "2026-12-03" });
  const cleared = pickLabel({ field: "due_date", issueKey: "CORE-1", value: null });
  expect(set).toStartWith("CORE-1 ");
  expect(set).toContain("due");
  expect(set).toContain("2026-12-03");
  expect(cleared).toStartWith("CORE-1 ");
  expect(cleared).toContain("due date");
  expect(cleared).not.toContain("null");
});

test("a second pick waits in the Pending changes list as Waiting to send, and its Discard puts back the newest live pick", async () => {
  const first = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementation(stores);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(
    client,
    <>
      <CachedPriority reads={reads} />
      <PendingWritesIndicator />
    </>
  );
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0");
    await pickPriority(user, "P3");
    const pending = screen.getByTestId("pending-writes");
    expect(pending).toHaveTextContent("CORE-1 set to P3 — Waiting to send");
    await user.click(within(pending).getByRole("button", { name: "Discard" }));
    expect(shownPriority()).toBe("P0");
    expect(cachedPriorities(client)).toEqual({ detail: 0, inbox: 0, list: 0 });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    reads.store(0);
    await act(async () => {
      first.resolve({ ...issue, priority: 0 });
      await first.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(bodies(patchIssue)).toEqual([{ priority: 0 }]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a pick discarded from the Pending changes list with no other live pick puts back the confirmed priority", async () => {
  const status = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementationOnce(() => status.promise);
  const client = signedIn();
  const view = renderIn(
    client,
    <>
      <CachedPriority reads={dispatchReads()} />
      <PendingWritesIndicator />
    </>
  );
  const user = userEvent.setup();
  try {
    act(() => {
      void writesOf(client)
        .run({
          detail: null,
          kind: plainWrite,
          label: "CORE-1 set to done",
          presentation: "indicator",
          request: issuePatchRequest(issue.key, { status: "done" }),
          target: `issue:${issue.key}`,
        })
        .catch(() => undefined);
    });
    await pickPriority(user, "P0");
    const pending = screen.getByTestId("pending-writes");
    expect(pending).toHaveTextContent("CORE-1 set to P0 — Waiting to send");
    expect(cachedPriorities(client)).toEqual({ detail: 0, inbox: 0, list: 0 });
    await user.click(within(pending).getByRole("button", { name: "Discard" }));
    expect(cachedPriorities(client)).toEqual({ detail: 1, inbox: 1, list: 1 });
    expect(shownPriority()).toBe("P1");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(bodies(patchIssue)).toEqual([{ status: "done" }]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("only a pick of the priority puts a card into the board lane of its priority", async () => {
  const patchIssue = answerIssuePatches().mockImplementation(() => new Promise<Issue>(() => {}));
  const laneKey = (lane: 0 | 3) =>
    boardPageQuery(issue.project, {}, { lane, status: "todo" }).queryKey;
  const lane = (items: IssueSummary[]): BoardPages => ({
    pageParams: [0],
    pages: [{ items, limit: 50, offset: 0, total: items.length }],
  });
  const client = signedInHolding(
    [laneKey(0), lane([])],
    [laneKey(3), lane([{ ...summary, priority: 0 }])]
  );
  const p0Lane = () =>
    client.getQueryData<BoardPages>(laneKey(0))?.pages[0]?.items?.map(({ key }) => key);
  const fields = renderHook(
    () => ({
      assignee: useIssueFieldWrite(issue.key, "assignee", issue.assignee),
      priority: useIssueFieldWrite(issue.key, "priority", 3),
    }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  try {
    act(() => fields.result.current.assignee.submit("bob"));
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(1));
    expect(p0Lane()).toEqual([]);
    act(() => fields.result.current.priority.submit(0));
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(2));
    expect(p0Lane()).toEqual([issue.key]);
  } finally {
    fields.unmount();
    patchIssue.mockRestore();
  }
});

test("a pick shows on the issue tables of the Priorities view, over their answers, until it lands", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const client = signedIn();
  const advancesKey = ["issues", "advances", "priority-1"] as const;
  client.setQueryData(advancesKey, [summary]);
  const shown = () => client.getQueryData<IssueSummary[]>(advancesKey)?.[0]?.priority;
  const view = renderIn(client, <CachedPriority reads={dispatchReads()} />);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P2");
    expect(shown()).toBe(2);
    await act(() => client.fetchQuery({ queryFn: async () => [summary], queryKey: advancesKey }));
    expect(shown()).toBe(2);

    await act(async () => {
      save.resolve({ ...issue, priority: 2 });
      await save.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(shown()).toBe(2);
    await act(() =>
      client.fetchQuery({
        queryFn: async () => [{ ...summary, priority: 0 }],
        queryKey: advancesKey,
      })
    );
    expect(shown()).toBe(0);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

const pagedKey = ["issues", "advances", "priority-1", "open", "pages"] as const;
const firstPageRow: IssueSummary = { ...summary, key: "CORE-2" };

function pagesHolding(priority: IssuePriority | null): InfiniteData<IssueSummaryPage, number> {
  return {
    pageParams: [0],
    pages: [{ issues: [firstPageRow, { ...summary, priority }], limit: 200, offset: 0, total: 2 }],
  };
}

function heldPages(client: DispatchQueryClient) {
  return client.getQueryData<InfiniteData<IssueSummaryPage, number>>(pagedKey)?.pages;
}

test("a pick shows on a table's first page, over its answers, and a refusal puts back the priority it answered", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementationOnce(() => save.promise);
  const client = signedInHolding(
    [detailKey, { ...details, priority: 3 }],
    [pagedKey, pagesHolding(3)]
  );
  const reads = dispatchReads();
  reads.store(3);
  const view = renderIn(client, <CachedPriority reads={reads} />);
  const user = userEvent.setup();
  try {
    const before = heldPages(client);
    await pickPriority(user, "P1");
    const picked = heldPages(client);
    expect(picked?.[0]?.issues?.[1]?.priority).toBe(1);
    expect(picked?.[0]?.issues?.[0]).toBe(before?.[0]?.issues?.[0]);
    reads.store(0);
    await act(() =>
      client.fetchInfiniteQuery({
        queryKey: pagedKey,
        queryFn: async () => pagesHolding(0).pages[0] as IssueSummaryPage,
        initialPageParam: 0,
        getNextPageParam: (): number | undefined => undefined,
      })
    );
    expect(heldPages(client)?.[0]?.issues?.[1]?.priority).toBe(1);
    expect(shownPriority()).toBe("P1");

    const answerReads = reads.hold();
    await act(async () => {
      save.reject(closed());
      await save.promise.catch(() => undefined);
    });
    await screen.findByRole("alert");
    expect(heldPages(client)?.[0]?.issues?.[1]?.priority).toBe(0);
    expect(shownPriority()).toBe("P0");
    await act(async () => answerReads());
    expect(shownPriority()).toBe("P0");
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused pick puts back the priority a table's first page showed at the first pick, where the client keeps no answer", async () => {
  const patchIssue = answerIssuePatches().mockRejectedValueOnce(closed());
  const client = signedInHolding([pagedKey, pagesHolding(3)]);
  const view = renderIn(
    client,
    <PriorityControl issueKey={issue.key} priority={issuePriority({ ...summary, priority: 3 })} />
  );
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P1");
    await screen.findByRole("alert");
    expect(heldPages(client)?.[0]?.issues?.[1]?.priority).toBe(3);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("a board move to another priority lane made over a live pick is the priority every surface shows", async () => {
  const pick = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => pick.promise)
    .mockImplementation(stores);
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(
    client,
    <>
      <CachedPriority reads={reads} />
      <Surfaces reads={reads} />
    </>
  );
  const board = renderHook(
    () => useBoardMoves(issue.project, testBoardMoveView(client, issue.project)),
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0");
    expect(cachedPriorities(client)).toEqual({ detail: 0, inbox: 0, list: 0 });
    let moved: Promise<void> | undefined;
    act(() => {
      moved = board.result.current.moveCardToLane(issue.key, "todo", 3, 0);
    });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(2));
    expect(cachedPriorities(client)).toEqual({ detail: 3, inbox: 3, list: 3 });
    expect(shownPriorities()).toEqual({ detail: "P3", inbox: "P3", list: "P3" });

    reads.store(3);
    await act(async () => {
      pick.resolve({ ...issue, priority: 0 });
      await moved;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(shownPriorities()).toEqual({ detail: "P3", inbox: "P3", list: "P3" });
    expect(bodies(patchIssue).map((body) => (body as UpdateIssueInput).priority)).toEqual([0, 3]);
  } finally {
    board.unmount();
    view.unmount();
    patchIssue.mockRestore();
  }
});

function storedPriority(patchIssue: { mock: { calls: unknown[][] } }): IssuePriority | null {
  let stored = issuePriority({ priority: issue.priority }).own;
  for (const [key, input] of patchIssue.mock.calls) {
    const { priority } = input as UpdateIssueInput;
    if (key === issue.key && priority !== undefined) stored = issuePriority({ priority }).own;
  }
  return stored;
}

function BoardCard({ commits }: { commits?: Commits<IssuePriority | null> }): ReactNode {
  const board = useQuery({
    ...projectIssuesQuery(issue.project, []),
    staleTime: Number.POSITIVE_INFINITY,
  });
  const card = board.data?.find((row) => row.key === issue.key);
  return (
    <>
      <p data-testid="board-priority">P{card?.priority}</p>
      {commits !== undefined && card !== undefined ? (
        <commits.Recorded host={issuePriority(card).own}>
          <PriorityControl issueKey={card.key} priority={issuePriority(card)} />
        </commits.Recorded>
      ) : null}
    </>
  );
}

function renderBoard(
  client: DispatchQueryClient,
  stored: () => IssuePriority | null,
  {
    onCard = false,
    others = [],
    unread = false,
  }: { onCard?: boolean; others?: readonly IssueSummary[]; unread?: boolean } = {}
) {
  if (!unread) client.setQueryData(listKey, [summary, ...others]);
  let gate: Promise<void> | undefined;
  const read =
    <T,>(compose: () => T) =>
    async (): Promise<T> => {
      const answer = compose();
      await gate;
      return answer;
    };
  const listIssues = spyOn(api, "listIssues").mockImplementation(
    read(() => [{ ...summary, priority: stored() }, ...others])
  );
  const reads: Reads = {
    ...dispatchReads(),
    detail: read(() => ({ ...details, priority: stored() })),
  };
  const commits = recordCommits<IssuePriority | null>(() => {
    const [trigger] = priorityTriggers();
    return trigger === undefined ? "(none)" : drawnPick(trigger);
  });
  const view = renderIn(
    client,
    onCard ? (
      <BoardCard commits={commits} />
    ) : (
      <>
        <CachedPriority reads={reads} />
        <BoardCard />
      </>
    )
  );
  const board = renderHook(
    () => useBoardMoves(issue.project, testBoardMoveView(client, issue.project)),
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  return {
    commits,
    hold: () => {
      const held = Promise.withResolvers<void>();
      gate = held.promise;
      return () => held.resolve();
    },
    moves: () => board.result.current,
    shown: () => screen.getByTestId("board-priority").textContent,
    unmount: () => {
      board.unmount();
      view.unmount();
      listIssues.mockRestore();
    },
  };
}

test("two drags of a card over its live pick show the card in the newest drag's lane from that drag on", async () => {
  const pick = Promise.withResolvers<Issue>();
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => pick.promise)
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  const client = signedIn();
  const board = renderBoard(client, () => storedPriority(patchIssue));
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) => seen.push(`${step}: ${board.shown()}`);
  try {
    await pickPriority(user, "P2");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    see("pick P2 out");
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 3, 0);
    });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(2));
    see("drag 1 to P3");
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 0, 0);
    });
    see("drag 2 to P0");

    await act(async () => {
      pick.resolve({ ...issue, priority: 2 });
      await pick.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("pick lands, drag 1 out");
    await act(async () => {
      first.resolve({ ...issue, priority: 3 });
      await first.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(3));
    see("drag 1 lands, drag 2 out");
    await act(async () => {
      second.resolve({ ...issue, priority: 0 });
      await second.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("drag 2 lands");

    expect(seen).toEqual([
      "pick P2 out: P2",
      "drag 1 to P3: P3",
      "drag 2 to P0: P0",
      "pick lands, drag 1 out: P0",
      "drag 1 lands, drag 2 out: P0",
      "drag 2 lands: P0",
    ]);
    expect(bodies(patchIssue).map((body) => (body as UpdateIssueInput).priority)).toEqual([
      2, 3, 0,
    ]);
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

test("a read composed before a drag of the card landed as the last write of its priority answers with the drag's lane, not the pick before it", async () => {
  const pick = Promise.withResolvers<Issue>();
  const drag = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => pick.promise)
    .mockImplementationOnce(() => drag.promise);
  const client = signedIn();
  let stored: IssuePriority | null = 1;
  const board = renderBoard(client, () => stored);
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) =>
    seen.push(`${step}: detail P${cachedPriorities(client).detail} board ${board.shown()}`);
  try {
    await pickPriority(user, "P2");
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 0, 0);
    });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(2));
    see("pick P2 out, drag to P0");
    stored = 2;
    await act(async () => {
      pick.resolve({ ...issue, priority: 2 });
      await pick.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("pick lands, drag out");
    const answerReads = board.hold();
    const read = client.refetchQueries({ queryKey: detailKey });
    stored = 0;
    await act(async () => {
      drag.resolve({ ...issue, priority: 0 });
      await drag.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    see("drag lands");
    await act(async () => {
      answerReads();
      await read;
    });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the read composed before the drag landed answers");

    expect(seen).toEqual([
      "pick P2 out, drag to P0: detail P0 board P0",
      "pick lands, drag out: detail P0 board P0",
      "drag lands: detail P0 board P0",
      "the read composed before the drag landed answers: detail P0 board P0",
    ]);
    expect(bodies(patchIssue).map((body) => (body as UpdateIssueInput).priority)).toEqual([2, 0]);
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused drag of a card over its pick puts the pick back on every surface", async () => {
  const pick = Promise.withResolvers<Issue>();
  const drag = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => pick.promise)
    .mockImplementationOnce(() => drag.promise);
  const client = signedIn();
  let stored: IssuePriority | null = 1;
  const board = renderBoard(client, () => stored);
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P2");
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 3, 0);
    });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(2));
    expect(board.shown()).toBe("P3");
    stored = 2;
    await act(async () => {
      pick.resolve({ ...issue, priority: 2 });
      await pick.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    expect(board.shown()).toBe("P3");

    await act(async () => {
      drag.reject(
        new ApiError(400, { code: "RANK_INPUT", error: "rank neighbors are not ordered" })
      );
      await drag.promise.catch(() => undefined);
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(board.shown()).toBe("P2");
    expect(cachedPriorities(client)).toEqual({ detail: 2, inbox: 2, list: 2 });
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

test("a pick made behind a live drag of its card and refused after the drag puts back the value Dispatch last confirmed, not the drag's lane", async () => {
  const pick = Promise.withResolvers<Issue>();
  const drag = Promise.withResolvers<Issue>();
  const again = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => pick.promise)
    .mockImplementationOnce(() => drag.promise)
    .mockImplementationOnce(() => again.promise);
  const client = signedIn();
  let stored: IssuePriority | null = 1;
  const board = renderBoard(client, () => stored);
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) => {
    const { detail, inbox } = cachedPriorities(client);
    seen.push(`${step}: detail P${detail} inbox P${inbox} board ${board.shown()}`);
  };
  try {
    await pickPriority(user, "P2");
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 0, 0);
    });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(2));
    stored = 2;
    await act(async () => {
      pick.resolve({ ...issue, priority: 2 });
      await pick.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("P2 lands, drag to P0 out");
    await pickPriority(user, "P1");
    see("P1 picked behind the drag");
    const answerReads = board.hold();

    await act(async () => {
      drag.reject(closed());
      await drag.promise.catch(() => undefined);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(3));
    see("drag refused, P1 out");
    await act(async () => {
      again.reject(closed());
      await again.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P1 refused, before the reads answer");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the reads answer");

    expect(seen).toEqual([
      "P2 lands, drag to P0 out: detail P0 inbox P0 board P0",
      "P1 picked behind the drag: detail P1 inbox P1 board P1",
      "drag refused, P1 out: detail P1 inbox P1 board P1",
      "P1 refused, before the reads answer: detail P2 inbox P2 board P2",
      "the reads answer: detail P2 inbox P2 board P2",
    ]);
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

test("a pick made on a card while its drag is out and refused after the drag never puts back the drag's lane", async () => {
  const drag = Promise.withResolvers<Issue>();
  const pick = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => drag.promise)
    .mockImplementationOnce(() => pick.promise);
  const client = signedIn();
  client.removeQueries({ queryKey: detailKey });
  client.removeQueries({ queryKey: inboxKey });
  const board = renderBoard(client, () => 1, { onCard: true });
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) => seen.push(`${step}: ${board.shown()}`);
  try {
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 0, 0);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    see("drag to P0 out");
    await pickPriority(user, "P2");
    see("P2 picked on the card behind it");
    const answerReads = board.hold();

    await act(async () => {
      drag.reject(closed());
      await drag.promise.catch(() => undefined);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("drag refused, P2 out");
    await act(async () => {
      pick.reject(closed());
      await pick.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P2 refused, before the reads answer");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the reads answer");

    expect(seen).toEqual([
      "drag to P0 out: P0",
      "P2 picked on the card behind it: P2",
      "drag refused, P2 out: P2",
      "P2 refused, before the reads answer: P2",
      "the reads answer: P1",
    ]);
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

const neighbour: IssueSummary = { ...summary, key: "CORE-2", rank: "V", title: "Plan the work" };

test("a pick refused while a later drag of its card still waits behind another card's move reports no Retry and keeps the card in the drag's lane", async () => {
  const pick = Promise.withResolvers<Issue>();
  const other = Promise.withResolvers<Issue>();
  const drag = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => pick.promise)
    .mockImplementationOnce(() => other.promise)
    .mockImplementationOnce(() => drag.promise)
    .mockImplementation(stores);
  const client = signedIn();
  const board = renderBoard(client, () => 1, { others: [neighbour] });
  const user = userEvent.setup();
  try {
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    act(() => {
      void board.moves().moveCardToLane(neighbour.key, "todo", 2, 0);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 3, 0);
    });
    expect(
      writesOf(client)
        .rows()
        .map((row) => row.label)
    ).toEqual(["CORE-1 set to P0", "CORE-2 moved on the board"]);
    expect(board.shown()).toBe("P3");

    await act(async () => {
      pick.reject(closed());
      await pick.promise.catch(() => undefined);
    });
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("CORE-1 is closed");
    expect(within(alert).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(board.shown()).toBe("P3");
    expect(cachedPriorities(client)).toMatchObject({ detail: 3, inbox: 3 });

    await act(async () => {
      other.resolve({ ...issue, key: neighbour.key });
      await other.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(3));
    expect(writesOf(client).rows()).toEqual([
      claimedPick(patchIssue.mock.calls[0]?.[2].key),
      expect.objectContaining({ label: "CORE-1 moved on the board" }),
    ]);
    expect(screen.getByRole("alert")).toHaveTextContent("CORE-1 is closed");
    expect(board.shown()).toBe("P3");

    await act(async () => {
      drag.resolve({ ...issue, priority: 3 });
      await drag.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(bodies(patchIssue).map((body) => (body as UpdateIssueInput).priority)).toEqual([
      0, 2, 3,
    ]);
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

for (const first of ["the pick", "the other card's move"] as const) {
  test(`a pick made on a card while a drag of it waits behind another card's move draws the card's priority in every commit, when ${first} lands first`, async () => {
    const other = Promise.withResolvers<Issue>();
    const pick = Promise.withResolvers<Issue>();
    const drag = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches()
      .mockImplementationOnce(() => other.promise)
      .mockImplementationOnce(() => pick.promise)
      .mockImplementationOnce(() => drag.promise);
    const client = signedIn();
    const board = renderBoard(client, () => storedPriority(patchIssue), {
      onCard: true,
      others: [neighbour],
    });
    const user = userEvent.setup();
    const land = async (
      save: { readonly promise: Promise<Issue>; readonly resolve: (answer: Issue) => void },
      answer: Issue
    ) => {
      await act(async () => {
        save.resolve(answer);
        await save.promise;
      });
    };
    try {
      act(() => {
        void board.moves().moveCardToLane(neighbour.key, "todo", 2, 0);
      });
      await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
      act(() => {
        void board.moves().moveCardToLane(issue.key, "todo", 3, 0);
      });
      expect(
        writesOf(client)
          .rows()
          .map((row) => row.label)
      ).toEqual(["CORE-2 moved on the board"]);
      expect(board.shown()).toBe("P3");
      const [picker] = priorityTriggers();
      await user.click(picker as HTMLElement);
      const p2 = within(panelOf(picker as HTMLElement)).getByRole("option", { name: "P2" });
      const fromPick = board.commits.markAt(p2, "click");
      await user.click(p2);
      await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
      if (first === "the pick") {
        await land(pick, { ...issue, priority: 2 });
        await land(other, { ...issue, key: neighbour.key });
      } else {
        await land(other, { ...issue, key: neighbour.key });
        await land(pick, { ...issue, priority: 2 });
      }
      await waitFor(() => expect(bodies(patchIssue)).toHaveLength(3));
      await land(drag, { ...issue, priority: 3 });
      await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
      await waitFor(() => expect(client.isFetching()).toBe(0));

      expect(bodies(patchIssue).map((body) => (body as UpdateIssueInput).priority)).toEqual([
        2, 2, 3,
      ]);
      expect(board.shown()).toBe("P3");
      expect(fromPick().map(({ drawn }) => drawn)).toEqual(
        fromPick().map(({ host }) => `P${host} P${host}`)
      );
      expect(fromPick().at(-1)?.drawn).toBe("P3 P3");
    } finally {
      board.unmount();
      patchIssue.mockRestore();
    }
  });
}

test("two drags of a card that wait behind another card's move, made over its live pick, show the newest drag's lane from that drag on", async () => {
  const pick = Promise.withResolvers<Issue>();
  const other = Promise.withResolvers<Issue>();
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => pick.promise)
    .mockImplementationOnce(() => other.promise)
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  const client = signedIn();
  const board = renderBoard(client, () => storedPriority(patchIssue), { others: [neighbour] });
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) =>
    seen.push(`${step}: detail P${cachedPriorities(client).detail} board ${board.shown()}`);
  const line = () =>
    writesOf(client)
      .rows()
      .map((row) => row.label);
  try {
    await pickPriority(user, "P2");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    act(() => {
      void board.moves().moveCardToLane(neighbour.key, "todo", 2, 0);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("pick P2 out, another card's move out");
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 3, 0);
    });
    see("drag 1 to P3 waits");
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 0, 0);
    });
    see("drag 2 to P0 waits");
    expect(line()).toEqual(["CORE-1 set to P2", "CORE-2 moved on the board"]);

    await act(async () => {
      other.resolve({ ...issue, key: neighbour.key });
      await other.promise;
    });
    await waitFor(() => expect(line()).toEqual(["CORE-1 set to P2", "CORE-1 moved on the board"]));
    see("the other card's move lands, drag 1 joins the line");
    await act(async () => {
      pick.resolve({ ...issue, priority: 2 });
      await pick.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(3));
    see("pick lands, drag 1 out");
    await act(async () => {
      first.resolve({ ...issue, priority: 3 });
      await first.promise;
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(4));
    see("drag 1 lands, drag 2 out");
    await act(async () => {
      second.resolve({ ...issue, priority: 0 });
      await second.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("drag 2 lands");

    expect(seen).toEqual([
      "pick P2 out, another card's move out: detail P2 board P2",
      "drag 1 to P3 waits: detail P3 board P3",
      "drag 2 to P0 waits: detail P0 board P0",
      "the other card's move lands, drag 1 joins the line: detail P0 board P0",
      "pick lands, drag 1 out: detail P0 board P0",
      "drag 1 lands, drag 2 out: detail P0 board P0",
      "drag 2 lands: detail P0 board P0",
    ]);
    expect(bodies(patchIssue).map((body) => (body as UpdateIssueInput).priority)).toEqual([
      2, 2, 3, 0,
    ]);
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused pick puts back the priority of the newest read across the caches: the board's, read again after a drag of the card was saved", async () => {
  const drag = Promise.withResolvers<Issue>();
  const pick = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => drag.promise)
    .mockImplementationOnce(() => pick.promise);
  const client = signedInHolding();
  let stored: IssuePriority | null = 3;
  const board = renderBoard(client, () => stored, { unread: true });
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) =>
    seen.push(`${step}: detail P${cachedPriorities(client).detail} board ${board.shown()}`);
  try {
    await waitFor(() => expect(board.shown()).toBe("P3"));
    await waitFor(() => expect(priorityTriggers()).toHaveLength(1));
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 1, 0);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    stored = 1;
    await act(async () => {
      drag.resolve({ ...issue, priority: 1 });
      await drag.promise;
    });
    await waitFor(() => expect(api.listIssues).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the issue read at P3, the card dragged to P1 and the board read again");
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("P0 picked");
    const answerReads = board.hold();

    await act(async () => {
      pick.reject(closed());
      await pick.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before the re-read answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the re-read answers");

    expect(seen).toEqual([
      "the issue read at P3, the card dragged to P1 and the board read again: detail P3 board P1",
      "P0 picked: detail P0 board P0",
      "P0 refused, before the re-read answers: detail P1 board P1",
      "the re-read answers: detail P1 board P1",
    ]);
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

test("a drag saved while no pick is live is the priority a later refused pick puts back, before the board's read after the drag answers", async () => {
  const drag = Promise.withResolvers<Issue>();
  const pick = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => drag.promise)
    .mockImplementationOnce(() => pick.promise);
  const client = signedInHolding();
  let stored: IssuePriority | null = 3;
  const board = renderBoard(client, () => stored, { unread: true });
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) =>
    seen.push(`${step}: detail P${cachedPriorities(client).detail} board ${board.shown()}`);
  try {
    await waitFor(() => expect(board.shown()).toBe("P3"));
    await waitFor(() => expect(priorityTriggers()).toHaveLength(1));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const answerReads = board.hold();
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 1, 0);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    stored = 1;
    await act(async () => {
      drag.resolve({ ...issue, priority: 1 });
      await drag.promise;
    });
    await waitFor(() => expect(api.listIssues).toHaveBeenCalledTimes(2));
    see("the issue and the board read at P3, the card dragged to P1 and saved");
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("P0 picked");

    await act(async () => {
      pick.reject(closed());
      await pick.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before any read answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the reads answer");

    expect(seen).toEqual([
      "the issue and the board read at P3, the card dragged to P1 and saved: detail P3 board P1",
      "P0 picked: detail P0 board P0",
      "P0 refused, before any read answers: detail P1 board P1",
      "the reads answer: detail P1 board P1",
    ]);
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

test("a drag that landed with no answer while no pick is live is the priority a later refused pick puts back, before the reads after it answer", async () => {
  const pick = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockRejectedValueOnce(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }))
    .mockImplementationOnce(() => pick.promise);
  const client = signedInHolding();
  let stored: IssuePriority | null = 3;
  const board = renderBoard(client, () => stored, { unread: true });
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) =>
    seen.push(`${step}: detail P${cachedPriorities(client).detail} board ${board.shown()}`);
  try {
    await waitFor(() => expect(board.shown()).toBe("P3"));
    await waitFor(() => expect(priorityTriggers()).toHaveLength(1));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const answerReads = board.hold();
    stored = 1;
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 1, 0);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    await waitFor(() => expect(client.isMutating()).toBe(0));
    see("the issue and the board read at P3, the card dragged to P1 and stored with no answer");
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("P0 picked");

    await act(async () => {
      pick.reject(closed());
      await pick.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before any read answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the reads answer");

    expect(seen).toEqual([
      "the issue and the board read at P3, the card dragged to P1 and stored with no answer: detail P3 board P1",
      "P0 picked: detail P0 board P0",
      "P0 refused, before any read answers: detail P1 board P1",
      "the reads answer: detail P1 board P1",
    ]);
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

function InboxRead({ reads }: { reads: Reads }): ReactNode {
  useQuery({ queryFn: reads.inbox, queryKey: inboxKey, staleTime: Number.POSITIVE_INFINITY });
  return null;
}

function renderDetailAndInbox(client: DispatchQueryClient, reads: Reads) {
  client.setQueryData(listKey, [{ ...summary, priority: 3 }]);
  const view = renderIn(
    client,
    <>
      <CachedPriority reads={reads} />
      <InboxRead reads={reads} />
    </>
  );
  const board = renderHook(
    () => useBoardMoves(issue.project, testBoardMoveView(client, issue.project)),
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  return {
    moves: () => board.result.current,
    unmount: () => {
      board.unmount();
      view.unmount();
    },
  };
}

test("a refused pick puts back the priority the reads a drag's landing with no answer started answered, not the drag's older lane", async () => {
  const drag = Promise.withResolvers<Issue>();
  const pick = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => drag.promise)
    .mockImplementationOnce(() => pick.promise);
  const client = signedInHolding();
  const reads = dispatchReads();
  reads.store(3);
  const page = renderDetailAndInbox(client, reads);
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) => {
    const { detail, inbox } = cachedPriorities(client);
    seen.push(`${step}: detail P${detail} inbox P${inbox}`);
  };
  try {
    await waitFor(() => expect(priorityTriggers()).toHaveLength(1));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    act(() => {
      void page.moves().moveCardToLane(issue.key, "todo", 1, 0);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    reads.store(2);
    await act(async () => {
      drag.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }));
      await drag.promise.catch(() => undefined);
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the card dragged to P1 and stored with no answer, the reads after its landing at P2");
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("P0 picked");
    const answerReads = reads.hold();

    await act(async () => {
      pick.reject(closed());
      await pick.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before the re-read answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the re-read answers");

    expect(seen).toEqual([
      "the card dragged to P1 and stored with no answer, the reads after its landing at P2: detail P2 inbox P2",
      "P0 picked: detail P0 inbox P0",
      "P0 refused, before the re-read answers: detail P2 inbox P2",
      "the re-read answers: detail P2 inbox P2",
    ]);
  } finally {
    page.unmount();
    patchIssue.mockRestore();
  }
});

test("a refused pick puts back the priority a read of the board that waited for a drag answered, not the drag's older answer", async () => {
  const drag = Promise.withResolvers<Issue>();
  const pick = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => drag.promise)
    .mockImplementationOnce(() => pick.promise);
  const client = signedInHolding();
  let stored: IssuePriority | null = 3;
  const board = renderBoard(client, () => stored, { unread: true });
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) =>
    seen.push(`${step}: detail P${cachedPriorities(client).detail} board ${board.shown()}`);
  try {
    await waitFor(() => expect(board.shown()).toBe("P3"));
    await waitFor(() => expect(priorityTriggers()).toHaveLength(1));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    act(() => {
      void board.moves().moveCardToLane(issue.key, "todo", 1, 0);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    const answerWaiting = board.hold();
    act(() => {
      void client.invalidateQueries({ queryKey: listKey });
    });
    stored = 2;
    await act(async () => {
      drag.resolve({ ...issue, priority: 1 });
      await drag.promise;
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await waitFor(() => expect(api.listIssues).toHaveBeenCalledTimes(2));
    const answerReads = board.hold();
    await act(async () => answerWaiting());
    await waitFor(() => expect(board.shown()).toBe("P2"));
    see("the card dragged to P1, the board's read that waited for it at P2");
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("P0 picked");

    await act(async () => {
      pick.reject(closed());
      await pick.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before the re-read answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the re-read answers");

    expect(seen).toEqual([
      "the card dragged to P1, the board's read that waited for it at P2: detail P3 board P2",
      "P0 picked: detail P0 board P0",
      "P0 refused, before the re-read answers: detail P2 board P2",
      "the re-read answers: detail P2 board P2",
    ]);
  } finally {
    board.unmount();
    patchIssue.mockRestore();
  }
});

const unavailable = () => new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });

test("a refused pick puts back the priority a read's retry answered, not the older answer of a save that landed before the retry went out", async () => {
  const save = Promise.withResolvers<Issue>();
  const pick = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => save.promise)
    .mockImplementationOnce(() => pick.promise);
  const client = signedInHolding(
    [detailKey, { ...details, priority: 3 }],
    [listKey, [{ ...summary, priority: 3 }]],
    [inboxKey, [{ ...inboxRow, priority: 3 }]]
  );
  client.setQueryDefaults(detailKey, { retry: 1, retryDelay: 0 });
  const reads = dispatchReads();
  reads.store(3);
  const refusal = Promise.withResolvers<IssueDetails>();
  let detailReads = 0;
  const refusedOnce: Reads = {
    ...reads,
    detail: () => {
      detailReads += 1;
      return detailReads === 1 ? refusal.promise : reads.detail();
    },
  };
  const view = renderIn(
    client,
    <>
      <Surfaces reads={refusedOnce} />
      <CachedPriority reads={refusedOnce} />
    </>
  );
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) => {
    const { detail, inbox, list } = shownPriorities();
    seen.push(`${step}: detail ${detail} list ${list} inbox ${inbox}`);
  };
  try {
    saveStatus(client);
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    let read = Promise.resolve();
    act(() => {
      read = client.refetchQueries({ queryKey: detailKey });
    });
    await waitFor(() => expect(detailReads).toBe(1));
    focusManager.setFocused(false);
    await act(async () => {
      refusal.reject(unavailable());
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() => expect(client.getQueryState(detailKey)?.fetchStatus).toBe("paused"));
    await act(async () => {
      save.resolve({ ...issue, priority: 1, status: "done" });
      await save.promise;
    });
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    reads.store(2);
    await act(async () => {
      focusManager.setFocused(true);
      await read;
    });
    expect(detailReads).toBe(2);
    see("the status save landed at P1, then the read's retry went out and answered P2");
    await pickPriority(user, "P0");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    see("P0 picked");
    const answerReads = reads.hold();

    await act(async () => {
      pick.reject(closed());
      await pick.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P0 refused, before the re-read answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the re-read answers");

    expect(seen).toEqual([
      "the status save landed at P1, then the read's retry went out and answered P2: detail P2 list P3 inbox P3",
      "P0 picked: detail P0 list P0 inbox P0",
      "P0 refused, before the re-read answers: detail P2 list P2 inbox P2",
      "the re-read answers: detail P2 list P2 inbox P2",
    ]);
  } finally {
    focusManager.setFocused(undefined);
    view.unmount();
    patchIssue.mockRestore();
  }
});

const openKey = projectIssuesQuery(issue.project, [], true).queryKey;

function OpenIssues(): ReactNode {
  const open = useQuery({
    ...projectIssuesQuery(issue.project, [], true),
    staleTime: Number.POSITIVE_INFINITY,
  });
  return (
    <p data-testid="open-priority">P{open.data?.find((row) => row.key === issue.key)?.priority}</p>
  );
}

test("a refused pick puts back the priority a retried read of the open issues answered after it waited for a later drag, not that drag's older answer", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const pick = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise)
    .mockImplementationOnce(() => pick.promise);
  const client = signedInHolding();
  client.setQueryData(listKey, [{ ...summary, priority: 3 }]);
  client.setQueryDefaults(openKey, { retry: 1, retryDelay: 0 });
  const reads = dispatchReads();
  reads.store(3);
  const listIssues = spyOn(api, "listIssues").mockImplementation(reads.list);
  const view = renderIn(
    client,
    <>
      <CachedPriority reads={reads} />
      <OpenIssues />
    </>
  );
  const board = renderHook(
    () => useBoardMoves(issue.project, testBoardMoveView(client, issue.project)),
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  const user = userEvent.setup();
  const seen: string[] = [];
  const see = (step: string) => {
    const open = screen.getByTestId("open-priority").textContent;
    seen.push(`${step}: detail P${cachedPriorities(client).detail} open ${open}`);
  };
  try {
    await waitFor(() => expect(screen.getByTestId("open-priority")).toHaveTextContent("P3"));
    await waitFor(() => expect(priorityTriggers()).toHaveLength(1));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    act(() => {
      void board.result.current.moveCardToLane(issue.key, "todo", 1, 0);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(1));
    const refusal = Promise.withResolvers<IssueSummary[]>();
    listIssues.mockImplementationOnce(() => refusal.promise);
    act(() => {
      void client.invalidateQueries({ queryKey: openKey });
    });
    await act(async () => {
      first.resolve({ ...issue, priority: 1 });
      await first.promise;
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await waitFor(() => expect(listIssues).toHaveBeenCalledTimes(2));
    focusManager.setFocused(false);
    await act(async () => {
      refusal.reject(unavailable());
      await refusal.promise.catch(() => undefined);
    });
    await waitFor(() => expect(client.getQueryState(openKey)?.fetchStatus).toBe("paused"));
    act(() => {
      void board.result.current.moveCardToLane(issue.key, "todo", 0, 0);
    });
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(2));
    await act(async () => focusManager.setFocused(true));
    await waitFor(() => expect(client.getQueryState(openKey)?.fetchStatus).toBe("fetching"));
    expect(listIssues).toHaveBeenCalledTimes(2);
    const answerRetry = reads.hold();
    reads.store(2);
    await act(async () => {
      second.resolve({ ...issue, priority: 0 });
      await second.promise;
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await waitFor(() => expect(listIssues).toHaveBeenCalledTimes(3));
    const answerReads = reads.hold();
    await act(async () => answerRetry());
    await waitFor(() => expect(screen.getByTestId("open-priority")).toHaveTextContent("P2"));
    see(
      "the card dragged to P1, then to P0, the open issues' retry that waited for the second drag at P2"
    );
    await pickPriority(user, "P1");
    await waitFor(() => expect(bodies(patchIssue)).toHaveLength(3));
    see("P1 picked");

    await act(async () => {
      pick.reject(closed());
      await pick.promise.catch(() => undefined);
    });
    await waitFor(() =>
      expect(writesOf(client).rows()).toEqual([claimedPick(patchIssue.mock.calls.at(-1)?.[2].key)])
    );
    see("P1 refused, before the re-read answers");
    await act(async () => answerReads());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    see("the re-read answers");

    expect(seen).toEqual([
      "the card dragged to P1, then to P0, the open issues' retry that waited for the second drag at P2: detail P3 open P2",
      "P1 picked: detail P1 open P1",
      "P1 refused, before the re-read answers: detail P2 open P2",
      "the re-read answers: detail P2 open P2",
    ]);
  } finally {
    focusManager.setFocused(undefined);
    board.unmount();
    view.unmount();
    listIssues.mockRestore();
    patchIssue.mockRestore();
  }
});

test("Stop trying on a late pick with a newer pick live behind it keeps the newer pick on every surface, reports the stopped pick with no Retry, and the newer pick is stored", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const newer = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation((_key, input) =>
    input.priority === 0 ? Promise.reject(unavailable()) : newer.promise
  );
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(
    client,
    <>
      <CachedPriority reads={reads} />
      <Surfaces reads={reads} />
      <PendingWritesIndicator />
    </>
  );
  const line = () =>
    writesOf(client)
      .rows()
      .map((row) => [row.label, row.status]);
  try {
    await pickPriority(user, "P0");
    await pickPriority(user, "P2");
    await jump(SEND_DEADLINE_MS);
    expect(line()).toEqual([
      ["CORE-1 set to P0", "late"],
      ["CORE-1 set to P2", "queued"],
    ]);
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });

    await user.click(pendingRow("CORE-1 set to P0").getByRole("button", { name: "Stop trying" }));
    await jump(1_000);
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent(
      stoppedWriteNote("the priority of CORE-1", "saved", {
        anew: "The newer change shown goes to Dispatch after it.",
        stopped: new SendStoppedError(),
      })
    );
    expect(within(alert).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(shownPriority()).toBe("P2");
    expect(cachedPriorities(client)).toEqual({ detail: 2, inbox: 2, list: 2 });
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
    expect(writesOf(client).rows()).toEqual([
      claimedPick(patchIssue.mock.calls[0]?.[2].key),
      expect.objectContaining({ label: "CORE-1 set to P2", status: "sending" }),
    ]);
    expect(bodies(patchIssue).at(-1)).toEqual({ priority: 2 });

    reads.store(2);
    await act(async () => {
      newer.resolve({ ...issue, priority: 2 });
      await newer.promise;
    });
    await jump(1_000);
    expect(line()).toEqual([]);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(shownPriorities()).toEqual({ detail: "P2", inbox: "P2", list: "P2" });
    const sent = bodies(patchIssue).map((body) => (body as UpdateIssueInput).priority);
    expect(sent.filter((priority) => priority !== 0)).toEqual([2]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("a pick that is late and still being tried stays shown over the reads that answer while it is late, until Dispatch stores it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let down = true;
  const patchIssue = answerIssuePatches().mockImplementation((key, input) =>
    down ? Promise.reject(unavailable()) : stores(key, input)
  );
  const client = signedIn();
  const reads = dispatchReads();
  const view = renderIn(
    client,
    <>
      <CachedPriority reads={reads} />
      <Surfaces reads={reads} />
    </>
  );
  try {
    await pickPriority(user, "P0");
    await jump(SEND_DEADLINE_MS);
    expect(
      writesOf(client)
        .rows()
        .map((row) => [row.label, row.status])
    ).toEqual([["CORE-1 set to P0", "late"]]);
    await act(() =>
      Promise.all(
        [detailKey, listKey, inboxKey].map((queryKey) => client.refetchQueries({ queryKey }))
      )
    );
    expect(cachedPriorities(client)).toEqual({ detail: 0, inbox: 0, list: 0 });
    expect(shownPriorities()).toEqual({ detail: "P0", inbox: "P0", list: "P0" });

    down = false;
    reads.store(0);
    await tick(2 * MAX_BACKOFF_MS);
    expect(writesOf(client).rows()).toEqual([]);
    expect(bodies(patchIssue).at(-1)).toEqual({ priority: 0 });
    expect(shownPriorities()).toEqual({ detail: "P0", inbox: "P0", list: "P0" });
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    realClock();
  }
});

test("the saved look of a page holding both issue reads comes from the shape the page holds", () => {
  const older = { ...details, priority: 3, updated_at: "2026-09-09T00:00:00Z" };
  const newer = { ...details, priority: 0, updated_at: "2026-09-09T00:05:00Z" };
  const narrowKey = ["issue", issue.key] as const;
  const wholeKey = ["issue", issue.key, "full"] as const;
  const pick = { field: "priority" as const, issueKey: issue.key, value: 1 as IssuePriority };
  const both = signedInHolding([narrowKey, older], [wholeKey, newer]);
  const narrow = signedInHolding([narrowKey, older]);
  expect(cachedLook(both, pick)?.fields.priority).toBe(0);
  expect(cachedLook(narrow, pick)?.fields.priority).toBe(3);
});

const WHOLE_KEY = ["issue", issue.key, "full"] as const;
const OLDEST = "2026-09-09T00:00:00Z";
const NEWEST = "2026-09-09T00:05:00Z";

function landingAnswers() {
  return {
    inbox: [
      {
        ...inboxRow,
        issue: { assignee: issue.assignee, key: issue.key, title: issue.title },
        priority: 2 as IssuePriority,
      },
    ] as InboxRow[],
    narrow: { ...details, priority: 3 as IssuePriority, updated_at: OLDEST },
    whole: { ...details, priority: 0 as IssuePriority, updated_at: NEWEST },
  };
}

async function refusePick(
  client: DispatchQueryClient,
  refusal: { reject: (e: Error) => void },
  lastPatch: () => unknown,
  confirmed: IssuePriority = 0
) {
  const reads = dispatchReads();
  reads.store(2, { updated_at: "2026-09-09T00:10:00Z" });
  const answer = reads.hold();
  const detail = mock(reads.detail);
  const view = renderIn(client, <CachedPriority reads={{ ...reads, detail }} />);
  try {
    await pickPriority(userEvent.setup(), "P1");
    await waitFor(() => expect(lastPatch()).toEqual({ priority: 1 }));
    expect(shownPriority()).toBe("P1");
    expect(client.getQueryData<IssueDetails>(detailKey)?.priority).toBe(1);
    expect(screen.queryByRole("alert")).toBeNull();
    const calls = detail.mock.calls.length;
    await act(async () => refusal.reject(closed()));
    expect(await screen.findByRole("alert")).toBeVisible();
    await waitFor(() => expect(detail.mock.calls.length).toBe(calls + 1));
    expect(client.getQueryState(detailKey)?.fetchStatus).toBe("fetching");
    expect(shownPriority()).toBe(`P${confirmed}`);
    expect(client.getQueryData<IssueDetails>(detailKey)?.priority).toBe(confirmed);
    await act(async () => answer());
    await waitFor(() => expect(shownPriority()).toBe("P2"));
  } finally {
    answer();
    view.unmount();
  }
}

const completionOrders = [
  ["whole", "inbox", "narrow"],
  ["whole", "narrow", "inbox"],
  ["narrow", "whole", "inbox"],
  ["narrow", "inbox", "whole"],
  ["inbox", "whole", "narrow"],
  ["inbox", "narrow", "whole"],
] as const;

for (const [order, narrowAt, confirmed] of completionOrders.flatMap(
  (order) =>
    [
      [order, OLDEST, 0],
      [order, NEWEST, 3],
    ] as const
)) {
  const scenario = narrowAt === NEWEST ? "when equal timestamps arrive" : "when the reads finish";
  test(`a refused pick keeps the newest answer ${scenario} ${order.join(", ")}`, async () => {
    const refusal = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockImplementationOnce(() => refusal.promise);
    const client = signedInHolding();
    writesOf(client);
    const answers = landingAnswers();
    const gates = {
      inbox: Promise.withResolvers<void>(),
      narrow: Promise.withResolvers<void>(),
      whole: Promise.withResolvers<void>(),
    };
    const started = {
      whole: client.fetchQuery({
        queryFn: async () => {
          await gates.whole.promise;
          return answers.whole;
        },
        queryKey: WHOLE_KEY,
      }),
      inbox: client.fetchQuery({
        queryFn: async () => {
          await gates.inbox.promise;
          return answers.inbox;
        },
        queryKey: inboxKey,
      }),
      narrow: client.fetchQuery({
        queryFn: async () => {
          await gates.narrow.promise;
          return { ...answers.narrow, updated_at: narrowAt };
        },
        queryKey: detailKey,
      }),
    };
    try {
      for (const name of order) {
        await act(async () => {
          gates[name].resolve();
          await started[name];
        });
      }
      expect(client.getQueryData<IssueDetails>(WHOLE_KEY)?.priority).toBe(0);

      await refusePick(client, refusal, () => bodies(patchIssue).at(-1), confirmed);
    } finally {
      for (const gate of Object.values(gates)) gate.resolve();
      patchIssue.mockRestore();
    }
  });
}

test("a refused pick keeps the newest answer when one key answers with an older reply", async () => {
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementationOnce(() => refusal.promise);
  const client = signedInHolding([detailKey, { ...details, priority: 0 }]);
  writesOf(client);
  const answers = landingAnswers();
  await act(async () => {
    await client.fetchQuery({ queryFn: async () => answers.whole, queryKey: WHOLE_KEY });
  });
  await act(async () => {
    const reply = await client.fetchQuery({
      queryKey: WHOLE_KEY,
      queryFn: async () => answers.narrow,
      staleTime: 0,
    });
    expect(reply.priority).toBe(3);
  });
  try {
    await refusePick(client, refusal, () => bodies(patchIssue).at(-1));
  } finally {
    patchIssue.mockRestore();
  }
});

test("a P0 write stays confirmed when a later read returns an older P3 before P1 is refused", async () => {
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockResolvedValueOnce({ ...issue, priority: 0, updated_at: NEWEST })
    .mockImplementationOnce(() => refusal.promise);
  const client = signedIn();
  const reads = dispatchReads();
  reads.store(3, { updated_at: OLDEST });
  const first = renderIn(client, <CachedPriority reads={reads} />);
  try {
    await pickPriority(userEvent.setup(), "P0");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }]));
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(0));
    await waitFor(() => expect(client.getQueryState(detailKey)?.fetchStatus).toBe("idle"));
    first.unmount();
    const stale = await client.fetchQuery({
      queryKey: WHOLE_KEY,
      queryFn: async () => landingAnswers().narrow,
    });
    expect(stale.priority).toBe(3);
    await refusePick(client, refusal, () => bodies(patchIssue).at(-1));
  } finally {
    first.unmount();
    patchIssue.mockRestore();
  }
});

for (const response of [new Response(null, { status: 204 }), Response.json(null)]) {
  test(`a read after an empty success (${response.status}) supplies the priority restored on refusal`, async () => {
    const refusal = Promise.withResolvers<Response>();
    const patches: unknown[] = [];
    answerRequests(
      http.patch(`/api/v1/issues/${issue.key}`, async ({ request }) => {
        const body = (await request.json()) as UpdateIssueInput;
        patches.push(body);
        return body.priority === 0 ? response : refusal.promise;
      })
    );
    const client = signedIn();
    writesOf(client);
    const reads = dispatchReads();
    reads.store(3, { updated_at: OLDEST });
    await client.fetchQuery({ ...issueQuery(issue.key), queryFn: reads.detail, staleTime: 0 });
    const afterLanding = reads.hold();
    const view = renderIn(client, <CachedPriority reads={reads} />);
    const user = userEvent.setup();
    let afterRefusal: (() => void) | undefined;
    try {
      await pickPriority(user, "P0");
      await waitFor(() => expect(patches).toEqual([{ priority: 0 }]));
      await waitFor(() => expect(client.getQueryState(detailKey)?.fetchStatus).toBe("fetching"));
      expect(writesOf(client).rows()).toHaveLength(0);
      expect(shownPriority()).toBe("P0");

      await act(async () => afterLanding());
      await waitFor(() => expect(shownPriority()).toBe("P3"));
      reads.store(2, { updated_at: NEWEST });
      afterRefusal = reads.hold();
      await pickPriority(user, "P1");
      await waitFor(() => expect(patches).toEqual([{ priority: 0 }, { priority: 1 }]));
      expect(shownPriority()).toBe("P1");
      await act(async () => {
        refusal.resolve(
          Response.json({ code: "ISSUE_CLOSED", error: "CORE-1 is closed" }, { status: 409 })
        );
      });
      expect(await screen.findByRole("alert")).toBeVisible();
      expect(client.getQueryState(detailKey)?.fetchStatus).toBe("fetching");
      expect(shownPriority()).toBe("P3");
      expect(client.getQueryData<IssueDetails>(detailKey)?.priority).toBe(3);

      await act(async () => afterRefusal?.());
      await waitFor(() => expect(shownPriority()).toBe("P2"));
    } finally {
      afterLanding();
      afterRefusal?.();
      refusal.resolve(new Response(null, { status: 409 }));
      view.unmount();
    }
  });
}

test("a filtered list that drops a row cannot undo its committed P0 when P1 is refused", async () => {
  const commit = Promise.withResolvers<Issue>();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => commit.promise)
    .mockImplementationOnce(() => refusal.promise);
  const client = signedInHolding([detailKey, { ...details, priority: 3, updated_at: OLDEST }]);
  const filtered = ["issues", "advances", "priority-3"] as const;
  const first = renderIn(client, <CachedPriority reads={dispatchReads()} />);
  try {
    await client.fetchQuery({
      queryKey: filtered,
      queryFn: async () => [{ ...summary, priority: 3, updated_at: OLDEST }],
    });
    expect(shownPriority()).toBe("P3");
    await pickPriority(userEvent.setup(), "P0");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }]));
    first.unmount();
    await act(async () => {
      commit.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }));
      await commit.promise.catch(() => undefined);
    });
    await waitFor(() => expect(writesOf(client).rows()).toHaveLength(0));
    expect(client.getQueryData<IssueDetails>(detailKey)?.priority).toBe(0);
    await client.fetchQuery({ queryKey: filtered, queryFn: async () => [], staleTime: 0 });
    expect(client.getQueryData<IssueSummary[]>(filtered)).toEqual([]);
    client.setQueryDefaults(detailKey, { refetchOnMount: false });
    await refusePick(client, refusal, () => bodies(patchIssue).at(-1));
  } finally {
    first.unmount();
    patchIssue.mockRestore();
  }
});

for (const prior of [
  "detail read",
  "confirmed write",
  "repeated detail read",
  "filtered list read",
] as const) {
  test(`a refused Inbox pick restores the newer Inbox answer after a ${prior}`, async () => {
    const refusal = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches();
    if (prior === "confirmed write") {
      patchIssue.mockResolvedValueOnce({ ...issue, priority: 0, updated_at: NEWEST });
    }
    patchIssue.mockImplementationOnce(() => refusal.promise);
    const client = signedIn();
    const reads = dispatchReads();
    reads.store(2, { updated_at: OLDEST });
    const detail = { ...issueQuery(issue.key), staleTime: 0 };
    const filtered = ["issues", "advances", "priority-2"] as const;
    const echo = Promise.withResolvers<IssueDetails>();
    let releaseRecovery: (() => void) | undefined;
    writesOf(client);
    const view = renderIn(client, <CachedInboxPriority reads={reads} />);
    const user = userEvent.setup();
    try {
      await act(async () => {
        await client.fetchQuery({ ...detail, queryFn: reads.detail });
      });
      expect(client.getQueryData<IssueDetails>(detailKey)).toMatchObject({
        priority: 2,
        updated_at: OLDEST,
      });
      if (prior === "confirmed write") {
        reads.store(0, { updated_at: NEWEST });
        await pickPriority(user, "P0");
        await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }]));
        await waitFor(() => expect(writesOf(client).rows()).toHaveLength(0));
        await waitFor(() => expect(client.isFetching()).toBe(0));
        expect(client.getQueryData<IssueDetails>(detailKey)).toMatchObject({
          priority: 0,
          updated_at: NEWEST,
        });
        expect(shownPriority()).toBe("P0");
      }
      if (prior === "filtered list read") {
        await client.fetchQuery({
          queryKey: filtered,
          queryFn: async () => [{ ...summary, priority: 2, updated_at: NEWEST }],
        });
      }

      const repeated =
        prior === "repeated detail read"
          ? client.fetchQuery({ ...detail, queryFn: () => echo.promise })
          : undefined;
      reads.store(3, { updated_at: "2026-09-09T00:10:00Z" });
      await act(async () => {
        await client.fetchQuery({ queryKey: inboxKey, queryFn: reads.inbox, staleTime: 0 });
      });
      if (prior === "filtered list read") {
        await client.fetchQuery({ queryKey: filtered, queryFn: async () => [], staleTime: 0 });
        expect(client.getQueryData<IssueSummary[]>(filtered)).toEqual([]);
      }
      if (repeated !== undefined) {
        await act(async () => {
          echo.resolve({ ...details, priority: 2, updated_at: OLDEST });
          await repeated;
        });
      }
      expect(shownPriority()).toBe("P3");

      releaseRecovery = reads.hold();
      await pickPriority(user, "P1");
      await waitFor(() => expect(bodies(patchIssue).at(-1)).toEqual({ priority: 1 }));
      expect(shownPriority()).toBe("P1");
      expect(screen.queryByRole("alert")).toBeNull();
      await act(async () => refusal.reject(closed()));
      expect(await screen.findByRole("alert")).toBeVisible();
      await waitFor(() => expect(client.getQueryState(inboxKey)?.fetchStatus).toBe("fetching"));
      expect(shownPriority()).toBe("P3");
      expect(client.getQueryData<InboxRow[]>(inboxKey)?.[0]?.priority).toBe(3);

      await act(async () => releaseRecovery?.());
      await waitFor(() => expect(client.getQueryState(inboxKey)?.fetchStatus).toBe("idle"));
      expect(shownPriority()).toBe("P3");
    } finally {
      releaseRecovery?.();
      echo.resolve({ ...details, priority: 2, updated_at: OLDEST });
      view.unmount();
      patchIssue.mockRestore();
    }
  });
}
