import { beforeAll, expect, jest, test } from "bun:test";
import type { InboxRow, Issue, IssueDetails, IssuePriority, IssueSummary } from "@legion/contracts";
import { PRIORITY_SCHEDULING } from "@legion/contracts/dispatch-tools-constants";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the bare mouse, pointer and touch presses a draggable parent must not see, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import {
  type Commits,
  drawnPick,
  type HeldNotifications,
  holdNotifications,
  recordCommits,
} from "../../__tests__/commits";
import { realClock } from "../../__tests__/fake-clock";
import { heldNotDisabled } from "../../__tests__/held-press";
import { bodies } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { listOf, openList, pick, pickNamed, rows, textBoxes } from "../../__tests__/list-picks";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { NetworkError } from "../../api/client";
import { issuePriority } from "../../features/issue/issue-priority";
import { useIssuePriority } from "../../features/issue/useIssuePriority";
import { warmMarkdownRenderer } from "../../features/refs/markdown-engine";
import { stoppedWriteNote } from "../../features/writes/keyed-write";
import { badgeLow } from "../../theme/classes";
import { textMutedOnSurface } from "../../theme/shell-classes";
import {
  PriorityBadge,
  PriorityControl,
  PriorityEditor,
  PriorityTag,
  type PriorityUrgentMark,
} from "./priority";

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
  needs: [],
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
  referenced_by_count: null,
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
  needs: [],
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

function useCachedIssue(): IssueDetails | undefined {
  return useQuery<IssueDetails>({
    queryKey: detailKey,
    queryFn: () => Promise.reject(new Error("the test seeds this query")),
    staleTime: Number.POSITIVE_INFINITY,
  }).data;
}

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
  priority = issuePriority(seed).own,
}: {
  page?: boolean;
  variant?: "header";
  seed?: IssueDetails;
  priority?: IssuePriority | null;
} = {}) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(detailKey, { ...seed, priority });
  queryClient.setQueryData(listKey, [summary, otherSummary]);
  queryClient.setQueryData(inboxKey, [inboxRow]);
  const user = userEvent.setup();
  const commits = recordCommits<IssuePriority | null>(() => drawnPick(trigger()));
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

const PRIORITY = "Priority level of CORE-1";

function trigger(): HTMLButtonElement {
  return screen.getByRole("button", { name: pickNamed(PRIORITY) }) as HTMLButtonElement;
}

function openPriorityList(): HTMLElement | null {
  return screen.queryByRole("listbox", { name: `${PRIORITY} options` });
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
      expect(
        trigger(),
        `${variant} own priority says what a level changes`
      ).toHaveAccessibleDescription(PRIORITY_SCHEDULING.trim());
    } finally {
      own.unmount();
    }
    const none = renderControl({
      ...options,
      seed: { ...details, priority: null, resolved_priority: null },
    });
    try {
      const unsetWords = variant === "header" ? "Priority level" : "No priority level";
      expect(
        screen.getByText(unsetWords, { selector: "span" }),
        `${variant} unset priority`
      ).toBeVisible();
      expect(trigger(), `${variant} unset choice`).toHaveAccessibleName(
        `${PRIORITY} ${unsetWords}`
      );
      expect(screen.queryByRole("link"), `${variant} unset priority has no source`).toBeNull();
      expect(trigger(), `${variant} unset priority has no description`).not.toHaveAttribute(
        "aria-describedby"
      );
      const list = await openList(none.user, PRIORITY);
      expect(rows(list), `${variant} marks Unset`).toEqual(["✓Unset", "P0", "P1", "P2", "P3"]);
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
      expect(trigger(), `${variant} inherited priority description`).toHaveAccessibleDescription(
        `P0, from ACME-1. ${PRIORITY_SCHEDULING.trim()}`
      );
      await pick(inherited.user, PRIORITY, "P1");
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

test("PriorityControl shows the issue's priority and offers Unset and P0-P3", async () => {
  const { unmount, user } = renderControl();
  try {
    expect(screen.getByText("P1", { selector: "span" })).toBeTruthy();
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} P1`);
    const list = await openList(user, PRIORITY);
    expect(rows(list)).toEqual(["Unset", "P0", "✓P1", "P2", "P3"]);
  } finally {
    unmount();
  }
});

test("the priority list holds a text box that narrows its options to the typed P, and the key 1 writes P1", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, priority: 1 });
  const { unmount, user } = renderControl({ priority: 3 });
  try {
    const before = new Set(textBoxes());
    await user.click(trigger());
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, "the priority list holds no text box of its own").toHaveLength(1);
    const list = listOf(own[0] as HTMLElement);
    expect(rows(list)).toEqual(["Unset", "P0", "P1", "P2", "✓P3"]);
    await user.type(own[0] as HTMLElement, "P");
    expect(rows(list), `"P" leaves Unset in the priority list`).toEqual(["P0", "P1", "P2", "✓P3"]);
    await user.keyboard("1");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 1 }, keyedAttempt)
    );
    expect(bodies(patchIssue)).toEqual([{ priority: 1 }]);
    expect(openPriorityList()).toBeNull();
    expect(trigger()).toHaveFocus();
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} P1`);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("PriorityControl saves the picked priority, shows it before the server answers, and keeps focus", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { queryClient, unmount, user } = renderControl();
  try {
    act(() => trigger().focus());
    await pick(user, PRIORITY, "P2");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} P2`);
    expect(screen.getByText("P2", { selector: "span" })).toBeTruthy();
    expect(trigger().disabled).toBe(false);
    expect(trigger()).not.toHaveAttribute("aria-disabled");
    expect(trigger()).toHaveFocus();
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
    expect(trigger()).toHaveFocus();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("PriorityControl draws the pick in every commit from the pick on, while its host still passes the priority it replaces", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { commits, queryClient, unmount, user } = renderControl();
  let notifications: HeldNotifications | undefined;
  try {
    const list = await openList(user, PRIORITY);
    const p2 = within(list).getByRole("option", { name: "P2" });
    const fromPick = commits.markAt(p2, "click");
    notifications = holdNotifications();
    await user.click(p2);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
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
    expect(fromPick().map(({ drawn }) => drawn)).toEqual(fromPick().map(() => "P2 P2"));
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
  }
});

test("the issue page's priority editor draws each of two picks made before its host is told, from each press on", async () => {
  const first = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockResolvedValue({ ...issue, priority: 3, last_seq: 3 });
  const { commits, queryClient, unmount, user } = renderControl({ page: true });
  let notifications: HeldNotifications | undefined;
  try {
    const p2 = within(await openList(user, PRIORITY)).getByRole("option", { name: "P2" });
    const fromFirst = commits.markAt(p2, "click");
    notifications = holdNotifications();
    await user.click(p2);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
    const p3 = within(await openList(user, PRIORITY)).getByRole("option", { name: "P3" });
    const fromSecond = commits.markAt(p3, "click");
    await user.click(p3);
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
    expect(betweenPresses.map(({ drawn }) => drawn)).toEqual(betweenPresses.map(() => "P2 P2"));
    expect(fromSecond().map(({ drawn }) => drawn)).toEqual(fromSecond().map(() => "P3 P3"));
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
    await pick(user, PRIORITY, "Unset");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: null }, keyedAttempt)
    );
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} No priority level`);
    expect(screen.getByText("No priority level", { selector: "span" })).toBeTruthy();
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
    await pick(user, PRIORITY, "P0");
    await waitFor(() => expect(trigger()).toHaveAccessibleName(`${PRIORITY} P0`));

    act(() => {
      save.reject(new Error("offline"));
    });
    await screen.findByRole("alert");
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} P1`);
    expect(trigger().disabled).toBe(false);
    expect(queryClient.getQueryData<IssueSummary[]>(listKey)).toEqual([summary, otherSummary]);
    expect(queryClient.getQueryData<InboxRow[]>(inboxKey)).toEqual([inboxRow]);

    patchIssue.mockResolvedValue({ ...issue, priority: 0 });
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 0 }, keyedAttempt);
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} P0`);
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
    await pick(user, PRIORITY, "P0");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 0 }, keyedAttempt)
    );
    await pick(user, PRIORITY, "P3");
    await pick(user, PRIORITY, "P2");
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} P2`);
    expect(screen.getByText("P2", { selector: "span" })).toBeTruthy();
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await act(async () => {
      first.resolve({ ...issue, priority: 0 });
      await first.promise;
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 2 }, keyedAttempt);
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} P2`);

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
    await pick(user, PRIORITY, "P0");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 0 }, keyedAttempt)
    );
    await pick(user, PRIORITY, "P2");
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} P2`);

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
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} P0`);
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

test("PriorityControl keeps mouse, pointer and touch presses on its trigger and in its list out of a draggable parent, and a press opens the list", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, priority: 2 });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const user = userEvent.setup();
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
    // deliver one of these events on its own.
    fireEvent.mouseDown(trigger());
    fireEvent.pointerDown(trigger());
    fireEvent.touchStart(trigger());
    expect(reached, "a bare press on the trigger reached the card").toEqual([]);
    expect(openPriorityList(), "a bare press opened the list").toBeNull();

    const list = await openList(user, PRIORITY);
    expect(reached, "the press that opened the list reached the card").toEqual([]);
    await user.click(within(list).getByRole("option", { name: "P2" }));
    expect(reached, "the press in the list reached the card").toEqual([]);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 2 }, keyedAttempt)
    );
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("the host's disabled holds the priority's trigger by aria-disabled: it keeps the focus, opens no list and writes nothing", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, priority: 2 });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const user = userEvent.setup();
  const control = (disabled: boolean) => (
    <QueryClientProvider client={queryClient}>
      <PriorityControl
        disabled={disabled}
        issueKey="CORE-1"
        priority={issuePriority({ priority: 1 })}
      />
    </QueryClientProvider>
  );
  const view = render(control(false));
  try {
    const list = await openList(user, PRIORITY);
    view.rerender(control(true));
    await user.click(within(list).getByRole("option", { name: "P2" }));
    expect(trigger()).toHaveFocus();

    expect(heldNotDisabled(trigger(), "the priority's trigger")).toBe(true);
    await user.keyboard("{Enter}");
    await user.keyboard("1");
    await user.click(trigger());
    expect(openPriorityList(), "a held trigger opened its list").toBeNull();
    expect(trigger()).toHaveFocus();
    expect(trigger()).toHaveAccessibleName(`${PRIORITY} P1`);
    await act(async () => {});
    expect(patchIssue).not.toHaveBeenCalled();

    view.rerender(control(false));
    expect(trigger()).not.toHaveAttribute("aria-disabled");
    expect(trigger()).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("listbox", { name: `${PRIORITY} options` })).toBeTruthy();
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test.each(lateEndings)(
  "a priority %s says what its Retry does, not that it failed",
  async (_ending, { end, stopped }) => {
    const patchIssue = answerIssuePatches().mockRejectedValue(
      new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
    );
    const { queryClient, unmount, user } = renderControl();
    try {
      const list = await openList(user, PRIORITY);
      jest.useFakeTimers();
      await userOnFakeClock().click(within(list).getByRole("option", { name: "P0" }));
      await end(queryClient, patchIssue);
      expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
        stoppedWriteNote("the priority level of CORE-1", "saved", {
          method: "PATCH",
          stopped,
        })
      );
    } finally {
      realClock();
      unmount();
      queryClient.clear();
      patchIssue.mockRestore();
    }
  }
);

function renderDesign(
  priority: IssuePriority | null,
  options: { chevron?: boolean; compact?: boolean; urgentMark?: PriorityUrgentMark } = {}
) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const seed = { ...details, priority, priority_from: null, resolved_priority: priority };
  queryClient.setQueryData(detailKey, seed);
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <PriorityControl
          issueKey={issue.key}
          priority={issuePriority(seed)}
          variant="design"
          {...options}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("the design variant draws a ghost control: the bars and the level, or P0's square, and the chevron", () => {
  for (const [priority, mark] of [
    [1, "bars"],
    [3, "bars"],
    [0, "square"],
  ] as const) {
    const view = renderDesign(priority);
    try {
      const control = trigger();
      expect(control.textContent).toBe(`P${priority}`);
      expect(control.querySelectorAll("rect").length).toBe(mark === "square" ? 1 : 3);
      expect(control.querySelectorAll("svg").length).toBe(2);
      expect(view.container.querySelector(`[data-priority-control="${priority}"]`)).not.toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("P0 draws the bars where its page names them, and no chevron where the control asks nothing more", () => {
  const view = renderDesign(0, { chevron: false, urgentMark: "bars" });
  try {
    const control = trigger();
    expect(control.querySelectorAll("rect").length).toBe(3);
    expect(control.querySelectorAll("svg").length).toBe(1);
  } finally {
    view.unmount();
  }
});

test("no priority in a compact head draws its bars in the muted grey under the name No priority level, with no words at any width, its chevron below 768 px", () => {
  const view = renderDesign(null, { compact: true });
  try {
    const control = trigger();
    expect(control).toHaveAccessibleName(`${PRIORITY} No priority level`);
    expect(control.textContent).toBe("");
    expect(within(control).getByRole("img", { name: "No priority level" })).toBeTruthy();
    const chevron = control.querySelectorAll("svg")[1];
    expect(chevron?.parentElement?.className).toContain("max-md:hidden");
    expect(view.container.querySelector('[data-priority-control="none"]')).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("every priority level's tag and badge are drawn in the one grey", () => {
  const drawn = { badge: new Set<string>(), tag: new Set<string>() };
  const colours = (element: Element | null) =>
    Array.from(element?.classList ?? [])
      .filter((name) => /^(bg|text)-/u.test(name) && !/^text-(xs|sm|base)$/u.test(name))
      .sort()
      .join(" ");
  for (const level of [0, 1, 2, 3] as const) {
    const priority = issuePriority({ ...details, priority: level });
    const tag = render(
      <MemoryRouter>
        <PriorityTag priority={priority} />
      </MemoryRouter>
    );
    const badge = render(<PriorityBadge priority={priority} />);
    try {
      drawn.tag.add(colours(tag.container.querySelector('[data-list-part="priority"]')));
      drawn.badge.add(colours(badge.container.querySelector('[data-list-part="priority"] > span')));
    } finally {
      tag.unmount();
      badge.unmount();
    }
  }
  const grey = [badgeLow.bg, badgeLow.text].join(" ").split(" ").sort().join(" ");
  expect({ badge: [...drawn.badge], tag: [...drawn.tag] }).toEqual({ badge: [grey], tag: [grey] });
});

test("the priority tag and reference badge use the same level-chip classes", () => {
  const priority = issuePriority({ ...details, priority: 1 });
  const tag = render(<PriorityTag priority={priority} />);
  const badge = render(<PriorityBadge priority={priority} />);
  try {
    const tagChip = tag.container.querySelector('[data-list-form="tag"]');
    const badgeChip = badge.container.querySelector('[data-list-form="badge"] > span');
    if (tagChip === null || badgeChip === null) throw new Error("Priority chip is missing");
    expect([...badgeChip.classList].sort()).toEqual([...tagChip.classList].sort());
  } finally {
    tag.unmount();
    badge.unmount();
  }
});

test("an unset priority's badge says No priority level in the muted grey on no fill, unlike a level's tag", () => {
  const none = renderControl({ seed: { ...details, priority: null, resolved_priority: null } });
  try {
    const words = screen.getByText("No priority level", { selector: "span" });
    const classes = Array.from(words.classList);
    expect(classes.some((name) => name.startsWith("bg-"))).toBe(false);
    expect(classes).toEqual(expect.arrayContaining(textMutedOnSurface.split(" ")));
  } finally {
    none.unmount();
  }
});

test("PriorityEditor opens and closes with the page's own state and gives the focus back to the page's element", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, priority: 0 });
  function Page() {
    const [open, setOpen] = useState(false);
    const [card, setCard] = useState<HTMLElement | null>(null);
    return (
      <>
        <button onClick={() => setOpen(true)} ref={setCard} type="button">
          Card
        </button>
        <PriorityControl
          issueKey={issue.key}
          onOpenChange={setOpen}
          open={open}
          priority={issuePriority({ ...issue, priority: 2, resolved_priority: 2 })}
          restoreFocusTo={() => card}
        />
      </>
    );
  }
  const { unmount } = render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <Page />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const user = userEvent.setup();
  try {
    const card = screen.getByRole("button", { name: "Card" });
    await user.click(card);
    const list = openPriorityList() as HTMLElement;
    expect(rows(list)).toEqual(["Unset", "P0", "P1", "✓P2", "P3"]);
    expect(
      within(list)
        .getAllByRole("option")
        .map((option) => option.getAttribute("aria-keyshortcuts"))
    ).toEqual([null, "0", "1", "2", "3"]);
    await user.keyboard("{Escape}");
    expect(openPriorityList()).toBeNull();
    expect(card).toHaveFocus();
    await user.click(card);
    await user.keyboard("0");
    await waitFor(() => expect(bodies(patchIssue)).toEqual([{ priority: 0 }]));
    expect(card).toHaveFocus();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("a held priority control does not open by the page, tells the page so, and an open list stays when the control becomes held", async () => {
  const asked: boolean[] = [];
  function Page({ held }: { held: boolean }) {
    const [open, setOpen] = useState(false);
    return (
      <>
        <button onClick={() => setOpen(true)} type="button">
          Open
        </button>
        <output>{open ? "open" : "closed"}</output>
        <PriorityControl
          disabled={held}
          issueKey={issue.key}
          onOpenChange={(next) => {
            asked.push(next);
            setOpen(next);
          }}
          open={open}
          priority={issuePriority({ ...issue, priority: 2, resolved_priority: 2 })}
        />
      </>
    );
  }
  const client = new QueryClient();
  const page = (held: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Page held={held} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const { rerender, unmount } = render(page(true));
  const pressOpen = () => act(() => screen.getByRole("button", { name: "Open" }).click());
  try {
    pressOpen();
    expect(openPriorityList()).toBeNull();
    expect(asked).toEqual([false]);
    expect(screen.getByRole("status")).toHaveTextContent("closed");
    rerender(page(false));
    expect(openPriorityList()).toBeNull();
    pressOpen();
    expect(openPriorityList()).not.toBeNull();
    rerender(page(true));
    expect(openPriorityList()).not.toBeNull();
    expect(asked).toEqual([false]);
  } finally {
    unmount();
  }
});
