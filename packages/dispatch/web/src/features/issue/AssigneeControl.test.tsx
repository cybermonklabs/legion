import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { InboxRow, Issue, IssueDetails, IssueSummary } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the focus that arms the lazy read of who has signed in, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import {
  type Commits,
  drawnPick,
  type HeldNotifications,
  holdNotifications,
  recordCommits,
} from "../../__tests__/commits";
import { realClock } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { listOf, openList, pick, pickNamed, rows, textBoxes } from "../../__tests__/list-picks";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { projectDefaultAssigneesQuery } from "../../api/queries";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { AssigneeControl } from "./AssigneeControl";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue: Issue = {
  advances: [],
  advances_revision: 0,
  assignee: "alice",
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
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
  plan_artifact_id: "",
  decisions_artifact_id: "",
  primary_artifact_id: "artifact-1",
  verification_artifact_id: "",
  priority: null,
  priority_from: null,
  resolved_priority: null,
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
  assignee: issue.assignee,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  key: issue.key,
  labels: [],
  last_seq: 1,
  open_asks: 0,
  progress: { tasks: null, children: null },
  parent: null,
  blocked_by: [],
  needs: [],
  primary_artifact_id: "artifact-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  rank: "U",
  status: issue.status,
  title: issue.title,
  updated_at: issue.updated_at,
  closed_at: issue.closed_at,
  created_by: issue.created_by,
  created_at: issue.created_at,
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
  last_reply: null,
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue: { assignee: issue.assignee, key: issue.key, title: issue.title },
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
  priority: null,
  priority_from: null,
  resolved_priority: null,
  snoozed_until: null,
  question: "Which layout?",
  state: "open",
  urgency: "med",
};

const detailKey = ["issue", issue.key] as const;
const listKey = ["issues", "project", issue.project] as const;
const inboxKey = ["inbox"] as const;

function CachedControl({ commits }: { commits: Commits<string | null> }): ReactNode {
  const cached = useQuery<IssueDetails>({
    queryKey: detailKey,
    queryFn: () => Promise.reject(new Error("the test seeds this query")),
    staleTime: Number.POSITIVE_INFINITY,
  });
  if (cached.data === undefined) {
    return null;
  }
  return (
    <commits.Recorded host={cached.data.assignee}>
      <AssigneeControl assignee={cached.data.assignee} issueKey={cached.data.key} />
    </commits.Recorded>
  );
}

function renderControl() {
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(detailKey, details);
  queryClient.setQueryData(listKey, [summary]);
  queryClient.setQueryData(inboxKey, [inboxRow]);
  const user = userEvent.setup();
  const commits = recordCommits<string | null>(() => drawnPick(trigger()));
  const view = render(
    <QueryClientProvider client={queryClient}>
      <CachedControl commits={commits} />
    </QueryClientProvider>
  );
  return {
    commits,
    user,
    listUsers,
    queryClient,
    unmount: () => {
      view.unmount();
      listUsers.mockRestore();
    },
  };
}

const ASSIGNEE = "Assignee of CORE-1";

function trigger(): HTMLButtonElement {
  return screen.getByRole("button", { name: pickNamed(ASSIGNEE) }) as HTMLButtonElement;
}

test("the header's Assignee names every word drawn in its button, and draws the person's avatar beside it", () => {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <AssigneeControl assignee="alice" issueKey="CORE-1" variant="header" />
    </QueryClientProvider>
  );
  try {
    const button = screen.getByRole("button", { name: `${ASSIGNEE} alice` });
    expect(
      `${ASSIGNEE} alice`,
      "the Assignee button draws words that its name does not hold"
    ).toContain((button.textContent ?? "").trim());
    const avatar = document.querySelector("[data-person-avatar]");
    expect(avatar, "the header's Assignee draws no avatar").not.toBeNull();
    expect(button.contains(avatar), "the avatar's letters stand inside the button").toBe(false);
  } finally {
    view.unmount();
  }
});

test("AssigneeControl reassigns optimistically on every surface and merges the server's answer", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { queryClient, unmount, user } = renderControl();
  try {
    await user.hover(trigger());
    await pick(user, ASSIGNEE, "bob");
    await waitFor(() => expect(trigger()).toHaveAccessibleName(`${ASSIGNEE} bob`));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { assignee: "bob" }, keyedAttempt);
    expect(queryClient.getQueryData<IssueSummary[]>(listKey)?.[0]?.assignee).toBe("bob");
    expect(queryClient.getQueryData<InboxRow[]>(inboxKey)?.[0]?.issue?.assignee).toBe("bob");

    act(() => {
      save.resolve({ ...issue, assignee: "bob", last_seq: 2 });
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(2)
    );
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("AssigneeControl draws the pick in every commit from the pick on, while its host still passes the assignee it replaces", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { commits, queryClient, unmount, user } = renderControl();
  let notifications: HeldNotifications | undefined;
  try {
    // A focus with no press before it: user-event has no form for a bare focus.
    fireEvent.focus(trigger());
    const list = await openList(user, ASSIGNEE);
    await waitFor(() => expect(rows(list)).toHaveLength(3));
    const bob = within(list).getByRole("option", { name: "bob" });
    const fromPick = commits.markAt(bob, "click");
    notifications = holdNotifications();
    await user.click(bob);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { assignee: "bob" }, keyedAttempt)
    );
    expect(queryClient.getQueryData<IssueDetails>(detailKey)?.assignee).toBe("bob");
    expect(new Set(fromPick().map(({ host }) => host))).toEqual(new Set(["alice"]));
    notifications.tell();
    expect(fromPick().at(-1)?.host).toBe("bob");
    await act(async () => {
      save.resolve({ ...issue, assignee: "bob", last_seq: 2 });
      await save.promise;
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(2)
    );
    expect(fromPick().map(({ drawn }) => drawn)).toEqual(fromPick().map(() => "bob bob"));
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
  }
});

test("AssigneeControl sends null for Unassigned", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, assignee: null });
  const { unmount, user } = renderControl();
  try {
    // A focus with no press before it: user-event has no form for a bare focus.
    fireEvent.focus(trigger());
    await pick(user, ASSIGNEE, "Unassigned");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { assignee: null }, keyedAttempt)
    );
    await waitFor(() => expect(trigger()).toHaveAccessibleName(`${ASSIGNEE} Unassigned`));
    expect(screen.getByText("Unassigned", { selector: "span" })).toBeTruthy();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test.each([
  ["names the project's default where the defaults read holds it", true, "carol"],
  ["keeps the person it waited on where the client has no defaults read", false, "alice"],
])(
  "AssigneeControl's unassign leaves an inbox row without an explicit recipient waiting on a person: it %s",
  async (_name, defaultsRead, person) => {
    const save = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
    const { queryClient, unmount, user } = renderControl();
    const handedOn: InboxRow = {
      ...inboxRow,
      asked_of: "bob",
      asked_of_at: "2026-09-09T01:00:00Z",
      asked_of_by: "alice",
      id: "ask-2",
      waiting_on_person: "bob",
    };
    queryClient.setQueryData(inboxKey, [{ ...inboxRow, waiting_on_person: "alice" }, handedOn]);
    if (defaultsRead) {
      queryClient.setQueryData(projectDefaultAssigneesQuery().queryKey, [
        { project: "OPS", assignee: "dana" },
        { project: "CORE", assignee: "carol" },
      ]);
    }
    try {
      // A focus with no press before it: user-event has no form for a bare focus.
      fireEvent.focus(trigger());
      await pick(user, ASSIGNEE, "Unassigned");
      await waitFor(() =>
        expect(patchIssue).toHaveBeenCalledWith("CORE-1", { assignee: null }, keyedAttempt)
      );

      const rows = queryClient.getQueryData<InboxRow[]>(inboxKey) ?? [];
      expect(rows.map((row) => [row.id, row.issue?.assignee, row.waiting_on_person])).toEqual([
        ["ask-1", null, person],
        ["ask-2", null, "bob"],
      ]);

      await act(async () => {
        save.resolve({ ...issue, assignee: null });
        await save.promise;
      });
      await waitFor(() =>
        expect(queryClient.getQueryData<IssueDetails>(detailKey)?.assignee).toBeNull()
      );
    } finally {
      unmount();
      patchIssue.mockRestore();
    }
  }
);

test("AssigneeControl rolls back and shows the server's refusal when the person has not signed in", async () => {
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, {
      code: "ASSIGNEE_NOT_ALLOWED",
      error: '"bob" has not signed in to Dispatch',
    })
  );
  const { queryClient, unmount, user } = renderControl();
  try {
    // A focus with no press before it: user-event has no form for a bare focus.
    fireEvent.focus(trigger());
    await pick(user, ASSIGNEE, "bob");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent('"bob" has not signed in to Dispatch');
    expect(trigger()).toHaveAccessibleName(`${ASSIGNEE} alice`);
    expect(queryClient.getQueryData<IssueSummary[]>(listKey)).toEqual([summary]);
    expect(queryClient.getQueryData<InboxRow[]>(inboxKey)).toEqual([inboxRow]);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("AssigneeControl keeps focus while a save is in flight and saves a pick made meanwhile after it", async () => {
  const first = Promise.withResolvers<Issue>();
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  const { queryClient, unmount, user } = renderControl();
  try {
    act(() => {
      trigger().focus();
    });
    await pick(user, ASSIGNEE, "bob");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { assignee: "bob" }, keyedAttempt)
    );
    expect(trigger().disabled).toBe(false);
    expect(trigger()).toHaveFocus();

    await pick(user, ASSIGNEE, "Unassigned");
    expect(trigger()).toHaveAccessibleName(`${ASSIGNEE} Unassigned`);
    expect(patchIssue).toHaveBeenCalledTimes(1);
    await act(async () => {
      first.resolve({ ...issue, assignee: "bob" });
      await first.promise;
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { assignee: null }, keyedAttempt);
    expect(trigger()).toHaveAccessibleName(`${ASSIGNEE} Unassigned`);
    await act(async () => {
      second.resolve({ ...issue, assignee: null });
      await second.promise;
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.assignee).toBeNull()
    );
    expect(trigger()).toHaveFocus();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("the issue header's Assignee list holds a text box that narrows its people, and a pick reassigns the issue", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, assignee: "bob" });
  const { unmount, user } = renderControl();
  try {
    const before = new Set(textBoxes());
    await user.click(screen.getByRole("button", { name: pickNamed("Assignee of CORE-1") }));
    await waitFor(() =>
      expect(screen.queryAllByRole("option", { name: /^bob\b/ }).length).toBeGreaterThan(0)
    );
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, "the Assignee list holds no text box of its own").toHaveLength(1);
    const list = listOf(own[0] as HTMLElement);
    expect(within(list).getByRole("option", { name: /^alice\b/ })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await user.type(own[0] as HTMLElement, "bo");
    await waitFor(() =>
      expect(
        within(list).queryAllByRole("option", { name: /^alice\b/ }),
        `"bo" leaves alice in the Assignee list`
      ).toHaveLength(0)
    );
    expect(
      within(list).queryAllByRole("option", { name: /^Unassigned\b/ }),
      `"bo" leaves Unassigned in the Assignee list`
    ).toHaveLength(0);
    await user.click(within(list).getByRole("option", { name: /^bob\b/ }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { assignee: "bob" }, keyedAttempt)
    );
    expect(screen.queryByRole("listbox", { name: "Assignee of CORE-1 options" })).toBeNull();
    expect(trigger()).toHaveFocus();
    await waitFor(() => expect(trigger()).toHaveAccessibleName(`${ASSIGNEE} bob`));

    await user.keyboard("{Enter}");
    await screen.findByRole("listbox", { name: "Assignee of CORE-1 options" });
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("listbox", { name: "Assignee of CORE-1 options" })).toBeNull();
    await act(async () => {});
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("the issue header's Assignee list says the people could not be loaded when their read fails", async () => {
  const { listUsers, unmount, user } = renderControl();
  listUsers.mockRejectedValue(new Error("users unreachable"));
  try {
    const list = await openList(user, ASSIGNEE);
    const panel = list.parentElement as HTMLElement;
    expect(await within(panel).findByText("Could not load the people list.")).toBeTruthy();
    expect(rows(list)).toEqual(["Unassigned", "✓alice"]);
  } finally {
    unmount();
  }
});

test.each(lateEndings)(
  "an assignee pick %s says it may have been saved and what Retry does",
  async (_ending, { end, stopped }) => {
    const patchIssue = answerIssuePatches().mockRejectedValue(
      new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
    );
    const { queryClient, unmount, user } = renderControl();
    try {
      const list = await openList(user, ASSIGNEE);
      await waitFor(() => expect(rows(list)).toEqual(["Unassigned", "✓alice", "bob"]));
      jest.useFakeTimers();
      await userOnFakeClock().click(within(list).getByRole("option", { name: /^bob\b/ }));
      await end(queryClient, patchIssue);
      expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
        stoppedWriteNote("the assignee of CORE-1", "saved", {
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
