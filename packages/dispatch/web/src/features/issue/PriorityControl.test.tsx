import { beforeAll, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider, type QueryKey, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the bare mouse, pointer and touch presses a draggable parent must not see, which user-event has no form for
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import {
  type Commits,
  drawnPick,
  type HeldNotifications,
  holdNotifications,
  recordCommits,
} from "../../__tests__/commits";
import { realClock } from "../../__tests__/fake-clock";
import { bodies } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { NetworkError } from "../../api/client";
import { projectDonePageQuery, projectOpenCountQuery } from "../../api/queries";
import type {
  InboxRow,
  Issue,
  IssueDetails,
  IssuePriority,
  IssueSummary,
  IssueSummaryPage,
} from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { issuePriority } from "./issue-priority";
import { PriorityControl, PriorityEditor } from "./PriorityControl";
import { useIssuePriority } from "./useIssuePriority";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue: Issue = {
  advances: [],
  advances_revision: 0,
  closed_at: null,
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 1,
  number: 1,
  parent: null,
  blocked_by: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  plan_artifact_id: "",
  decisions_artifact_id: "",
  primary_artifact_id: "artifact-1",
  verification_artifact_id: "",
  priority: 1,
  resolved_priority: 1,
  priority_from: null,
  project: "CORE",
  rank: "U",
  route: null,
  repo: null,
  resolved_repo: null,
  status: "todo",
  title: "Review the spec",
  updated_at: "2026-09-09T00:00:00Z",
};
const details: IssueDetails = {
  route_status: null,
  route_holder: null,
  route_status_reason: null,
  holder_state: null,
  last_seen: null,
  takeable_at: null,
  ...issue,
  artifacts: [],
  children: [],
  design_gates: [],
  open_asks: [],
  progress: { tasks: null, children: null },
  referenced_by_count: 0,
};
const summary: IssueSummary = {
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
  labels: [],
  last_seq: 1,
  open_asks: 0,
  progress: { tasks: null, children: null },
  parent: null,
  blocked_by: [],
  primary_artifact_id: "artifact-1",
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  priority: issue.priority,
  resolved_priority: issue.resolved_priority,
  priority_from: null,
  rank: "U",
  status: issue.status,
  title: issue.title,
  updated_at: issue.updated_at,
  closed_at: issue.closed_at,
  created_by: issue.created_by,
  created_at: issue.created_at,
};
const otherSummary: IssueSummary = { ...summary, key: "CORE-2", priority: 3, resolved_priority: 3 };
const inboxRow: InboxRow = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "session-1", kind: "session" },
  block_id: null,
  last_reply: null,
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: issue.key,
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
  priority: issue.priority,
  resolved_priority: issue.resolved_priority,
  priority_from: null,
  snoozed_until: null,
  question: "Which layout?",
  state: "open",
  urgency: "med",
};

const detailKey = ["issue", issue.key] as const;
const listKey = ["issues", "project", issue.project] as const;
const inboxKey = ["inbox"] as const;

/** The issue as the case seeds it in the cache, which no read replaces. */
function useCachedIssue(): IssueDetails | undefined {
  return useQuery<IssueDetails>({
    queryKey: detailKey,
    queryFn: () => Promise.reject(new Error("the test seeds this query")),
    staleTime: Number.POSITIVE_INFINITY,
  }).data;
}

/** Renders the control the way every surface does: with the priority it reads from the cache,
 *  each commit of it recorded with that priority. */
function CachedControl({ commits }: { commits: Commits<IssuePriority | null> }): ReactNode {
  const cached = useCachedIssue();
  if (cached === undefined) {
    return null;
  }
  const host = issuePriority(cached);
  return (
    <commits.Recorded host={host.own}>
      <PriorityControl issueKey={cached.key} priority={host} />
    </commits.Recorded>
  );
}

/** The priority as the issue page draws it: the page reads the issue and makes the write in one
 *  component, and the header's editor draws the write (`IssuePage`, `IssueHeader`), each commit
 *  of it recorded with the priority the page read. */
function PageControl({
  commits,
  variant,
}: {
  commits: Commits<IssuePriority | null>;
  variant?: "header";
}): ReactNode {
  const host = issuePriority(useCachedIssue() ?? { priority: null });
  const write = useIssuePriority(issue.key, host);
  return (
    <commits.Recorded host={host.own}>
      <PriorityEditor issueKey={issue.key} variant={variant} write={write} />
    </commits.Recorded>
  );
}

function renderControl({
  page = false,
  variant,
  seed = details,
}: {
  page?: boolean;
  variant?: "header";
  seed?: IssueDetails;
} = {}) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(detailKey, seed);
  queryClient.setQueryData(listKey, [summary, otherSummary]);
  queryClient.setQueryData(inboxKey, [inboxRow]);
  const user = userEvent.setup();
  const commits = recordCommits<IssuePriority | null>(() => drawnPick(select()));
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        {page ? (
          <PageControl commits={commits} variant={variant} />
        ) : (
          <CachedControl commits={commits} />
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { commits, container: view.container, queryClient, unmount: view.unmount, user };
}

function select(): HTMLSelectElement {
  return screen.getByRole("combobox", { name: "Priority of CORE-1" }) as HTMLSelectElement;
}

test.each(["badge", "header"] as const)(
  "the %s priority control draws the resolved priority and writes the issue's own",
  async (variant) => {
    const options = variant === "header" ? { page: true, variant } : {};
    const own = renderControl({
      ...options,
      seed: { ...details, priority: 2, resolved_priority: 2 },
    });
    try {
      expect(screen.getByText("P2", { selector: "span" }), `${variant} own priority`).toBeVisible();
      expect(screen.queryByRole("link"), `${variant} own priority has no source`).toBeNull();
      expect(select(), `${variant} own priority has no description`).not.toHaveAttribute(
        "aria-describedby"
      );
    } finally {
      own.unmount();
    }
    const none = renderControl({
      ...options,
      seed: { ...details, priority: null, resolved_priority: null },
    });
    try {
      expect(
        screen.getByText("Priority", { selector: "span" }),
        `${variant} unset priority`
      ).toBeVisible();
      expect(select().value, `${variant} unset choice`).toBe("");
      expect(screen.queryByRole("link"), `${variant} unset priority has no source`).toBeNull();
      expect(select(), `${variant} unset priority has no description`).not.toHaveAttribute(
        "aria-describedby"
      );
    } finally {
      none.unmount();
    }
    const inherited = renderControl({
      ...options,
      seed: {
        ...details,
        parent: "ACME-1",
        priority: null,
        resolved_priority: 0,
        priority_from: "ACME-1",
      },
    });
    const patchIssue = answerIssuePatches().mockImplementation(() => new Promise<Issue>(() => {}));
    try {
      const before = inherited.container.textContent;
      const source = screen.queryByRole("link", { name: "ACME-1" });
      // The select reads Unset, the issue's own priority, and the badge is hidden from a screen
      // reader, so the select's description says the priority the issue works at.
      expect(select(), `${variant} inherited priority description`).toHaveAccessibleDescription(
        "P0, from ACME-1"
      );
      await inherited.user.selectOptions(select(), "1");
      await waitFor(() =>
        expect(patchIssue, `${variant} priority pick PATCH`).toHaveBeenCalledWith(
          "CORE-1",
          { priority: 1 },
          keyedAttempt
        )
      );
      expect(before, `${variant} inherited priority`).toContain("P0 · from ACME-1");
      expect(source, `${variant} priority source`).toHaveAttribute("href", "/issues/ACME-1");
    } finally {
      inherited.unmount();
      patchIssue.mockRestore();
    }
  }
);

test("PriorityControl shows the issue's priority and offers Unset and P0-P3", () => {
  const { unmount } = renderControl();
  try {
    expect(screen.getByText("P1", { selector: "span" })).toBeTruthy();
    expect(select().value).toBe("1");
    expect([...select().options].map((option) => option.value)).toEqual(["", "0", "1", "2", "3"]);
  } finally {
    unmount();
  }
});

test("PriorityControl saves the picked priority, shows it before the server answers, and keeps focus", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { queryClient, unmount, user } = renderControl();
  try {
    select().focus();
    await user.selectOptions(select(), "2");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
    expect(select().value).toBe("2");
    expect(screen.getByText("P2", { selector: "span" })).toBeTruthy();
    // A disabled control drops focus and leaves the tab order for the length of the save, so
    // the picker stays enabled while the request is in flight.
    expect(select().disabled).toBe(false);
    expect(select()).toHaveFocus();
    expect(queryClient.getQueryData<IssueSummary[]>(listKey)).toEqual([
      { ...summary, priority: 2 },
      otherSummary,
    ]);
    expect(queryClient.getQueryData<InboxRow[]>(inboxKey)).toEqual([{ ...inboxRow, priority: 2 }]);

    await act(async () => {
      save.resolve({ ...issue, priority: 2 });
      await save.promise;
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.priority).toBe(2)
    );
    expect(select()).toHaveFocus();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// A pick shows from its press on, in every commit. The pick reaches the issue's cache in a
// microtask of the press, and the control's host only when TanStack Query tells the cache's
// observers, in a browser a timer later, which the row holds back. The select that showed the
// pick as it was made is put back to its `value` within the press, so a commit before that timer
// that drew the priority the pick replaces is a frame of it on screen (INFRA-3904).
test("PriorityControl draws the pick in every commit from the pick on, while its host still passes the priority it replaces", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { commits, queryClient, unmount, user } = renderControl();
  let notifications: HeldNotifications | undefined;
  try {
    const fromPick = commits.markAt(select(), "change");
    notifications = holdNotifications();
    await user.selectOptions(select(), "2");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
    // The cache draws the pick, and its host has not been told.
    expect(queryClient.getQueryData<IssueDetails>(detailKey)?.priority).toBe(2);
    expect(new Set(fromPick().map(({ host }) => host))).toEqual(new Set([1]));
    notifications.tell();
    expect(fromPick().at(-1)?.host).toBe(2);
    await act(async () => {
      save.resolve({ ...issue, priority: 2, last_seq: 2 });
      await save.promise;
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(2)
    );
    expect(fromPick().map(({ drawn }) => drawn)).toEqual(fromPick().map(() => "2 P2"));
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
  }
});

// On the issue page the page reads the issue and makes the write in one component, so each
// render of it reads the cache as it is then, though TanStack Query has not told it of the cache
// yet. A second pick made before that telling is drawn from its press, as the first was, and
// never the first pick it replaces; each pick is drawn through both saves.
test("the issue page's priority editor draws each of two picks made before its host is told, from each press on", async () => {
  const first = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockResolvedValue({ ...issue, priority: 3, last_seq: 3 });
  const { commits, queryClient, unmount, user } = renderControl({ page: true });
  let notifications: HeldNotifications | undefined;
  try {
    const fromFirst = commits.markAt(select(), "change");
    notifications = holdNotifications();
    await user.selectOptions(select(), "2");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
    const fromSecond = commits.markAt(select(), "change");
    await user.selectOptions(select(), "3");
    // The second pick waits behind the first, and the cache draws it.
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.priority).toBe(3)
    );
    notifications.tell();
    await act(async () => {
      first.resolve({ ...issue, priority: 2, last_seq: 2 });
      await first.promise;
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(3)
    );
    expect(bodies(patchIssue)).toEqual([{ priority: 2 }, { priority: 3 }]);
    const betweenPresses = fromFirst().slice(0, fromFirst().length - fromSecond().length);
    expect(betweenPresses.length).toBeGreaterThan(0);
    expect(betweenPresses.map(({ drawn }) => drawn)).toEqual(betweenPresses.map(() => "2 P2"));
    expect(fromSecond().map(({ drawn }) => drawn)).toEqual(fromSecond().map(() => "3 P3"));
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
  }
});

test("PriorityControl sends null for Unset and shows the muted tag", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    priority: null,
    resolved_priority: null,
  });
  const { unmount, user } = renderControl();
  try {
    await user.selectOptions(select(), "");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: null }, keyedAttempt)
    );
    expect(select().value).toBe("");
    expect(screen.getByText("Priority", { selector: "span" })).toBeTruthy();
    expect(screen.queryByText("P1", { selector: "span" })).not.toBeInTheDocument();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("PriorityControl rolls every surface back and offers Retry when the save fails", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { queryClient, unmount, user } = renderControl();
  try {
    await user.selectOptions(select(), "0");
    await waitFor(() => expect(select().value).toBe("0"));

    act(() => {
      save.reject(new Error("offline"));
    });
    await screen.findByRole("alert");
    expect(select().value).toBe("1");
    expect(select().disabled).toBe(false);
    expect(queryClient.getQueryData<IssueSummary[]>(listKey)).toEqual([summary, otherSummary]);
    expect(queryClient.getQueryData<InboxRow[]>(inboxKey)).toEqual([inboxRow]);

    patchIssue.mockResolvedValue({ ...issue, priority: 0 });
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 0 }, keyedAttempt);
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(select().value).toBe("0");
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// The project listing's prefix holds three shapes: a listing, a page of done issues
// (`projectDonePageQuery`) and Open's count, a number (`projectOpenCountQuery`). A pick shows on the
// issue's row of the listing and of the page, leaves a page without that row as it was, and leaves
// the count alone; a failed save puts each one back.
test("a pick shows in a page of Done as in a listing, leaves Open's count alone, and a failure puts both back", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { queryClient, unmount, user } = renderControl();
  // Plain keys: the cache holds a hand-made value of each shape, read back as `unknown`.
  const pageKey: QueryKey = projectDonePageQuery("CORE", { offset: 0, size: 50 }).queryKey;
  const otherPageKey: QueryKey = projectDonePageQuery("CORE", { offset: 50, size: 50 }).queryKey;
  const countKey: QueryKey = projectOpenCountQuery("CORE").queryKey;
  const page = { issues: [otherSummary, summary], limit: 50, offset: 0, total: 52 };
  const otherPage = { issues: [otherSummary], limit: 50, offset: 50, total: 52 };
  queryClient.setQueryData(pageKey, page);
  queryClient.setQueryData(otherPageKey, otherPage);
  queryClient.setQueryData(countKey, 47);
  try {
    await user.selectOptions(select(), "2");
    await waitFor(() => expect(select().value).toBe("2"));
    expect(queryClient.getQueryData<IssueSummary[]>(listKey)).toEqual([
      { ...summary, priority: 2 },
      otherSummary,
    ]);
    expect(queryClient.getQueryData<IssueSummaryPage>(pageKey)).toEqual({
      ...page,
      issues: [otherSummary, { ...summary, priority: 2 }],
    });
    expect(queryClient.getQueryData<IssueSummaryPage>(otherPageKey)).toBe(otherPage);
    expect(queryClient.getQueryData<number>(countKey)).toBe(47);

    act(() => {
      save.reject(new Error("offline"));
    });
    await screen.findByRole("alert");
    expect(queryClient.getQueryData<IssueSummary[]>(listKey)).toEqual([summary, otherSummary]);
    expect(queryClient.getQueryData<IssueSummaryPage>(pageKey)).toEqual(page);
    expect(queryClient.getQueryData<IssueSummaryPage>(otherPageKey)).toEqual(otherPage);
    expect(queryClient.getQueryData<number>(countKey)).toBe(47);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("PriorityControl saves a pick made during the first save once that save settles, newest first shown", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  const { queryClient, unmount, user } = renderControl();
  try {
    await user.selectOptions(select(), "0");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 0 }, keyedAttempt)
    );
    await user.selectOptions(select(), "3");
    await user.selectOptions(select(), "2");
    // One request at a time: the later picks wait for the first answer, but the badge already
    // shows the newest one and never snaps back to the value still being saved.
    expect(select().value).toBe("2");
    expect(screen.getByText("P2", { selector: "span" })).toBeTruthy();
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await act(async () => {
      first.resolve({ ...issue, priority: 0 });
      await first.promise;
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 2 }, keyedAttempt);
    expect(select().value).toBe("2");

    await act(async () => {
      second.resolve({ ...issue, priority: 2 });
      await second.promise;
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.priority).toBe(2)
    );
    expect(patchIssue).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("a queued pick that fails rolls back to the priority the server last confirmed, not the pick", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  const { queryClient, unmount, user } = renderControl();
  try {
    await user.selectOptions(select(), "0");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 0 }, keyedAttempt)
    );
    await user.selectOptions(select(), "2");
    expect(select().value).toBe("2");

    await act(async () => {
      first.resolve({ ...issue, priority: 0 });
      await first.promise;
    });
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
    act(() => {
      second.reject(new Error("offline"));
    });
    await screen.findByRole("alert");
    expect(select().value).toBe("0");
    expect(queryClient.getQueryData<IssueSummary[]>(listKey)).toEqual([
      { ...summary, priority: 0 },
      otherSummary,
    ]);
    expect(queryClient.getQueryData<InboxRow[]>(inboxKey)).toEqual([{ ...inboxRow, priority: 0 }]);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("PriorityControl keeps mouse, pointer and touch presses on the select out of a draggable parent", () => {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const reached: string[] = [];
  const view = render(
    <QueryClientProvider client={queryClient}>
      <article
        aria-label="CORE-1 Review the spec"
        onMouseDown={() => reached.push("mousedown")}
        onPointerDown={() => reached.push("pointerdown")}
        onTouchStart={() => reached.push("touchstart")}
      >
        <PriorityControl issueKey="CORE-1" priority={issuePriority({ priority: 1 })} />
      </article>
    </QueryClientProvider>
  );
  try {
    // Bare mouse, pointer and touch presses: user-event sends a whole press sequence and cannot
    // deliver one of these events on its own.
    fireEvent.mouseDown(select());
    fireEvent.pointerDown(select());
    fireEvent.touchStart(select());
    expect(reached).toEqual([]);
  } finally {
    view.unmount();
  }
});

// A pick the reader stopped may have been saved: the control says so, and that its Retry asks
// again under the save's key (`retryLast`), rather than a failure it cannot know of.
test("a priority the reader stopped says Retry asks again under its key, not that it failed", async () => {
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const { queryClient, unmount } = renderControl();
  try {
    jest.useFakeTimers();
    await userOnFakeClock().selectOptions(select(), "0");
    await stopTheLateWrite(queryClient);
    // The alert's paragraph, without its Retry button's name.
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the priority of CORE-1", "saved", {
        method: "PATCH",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    unmount();
    queryClient.clear();
    patchIssue.mockRestore();
  }
});
