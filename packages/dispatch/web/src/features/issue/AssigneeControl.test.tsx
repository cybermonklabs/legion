import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { onlineManager, QueryClientProvider, useQuery } from "@tanstack/react-query";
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
import { onFakeClock, onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { listOf, openList, pick, pickNamed, rows, textBoxes } from "../../__tests__/list-picks";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { api } from "../../__tests__/shared-api";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, createApiClient, NetworkError, type ReadAdmission } from "../../api/client";
import { issueCoverageQuery, projectDefaultAssigneesQuery, usersQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import {
  openInteractiveScope,
  READ_SCOPE_QUIET_MS,
  readInBackground,
  watchReadGestures,
} from "../../api/read-purpose";
import type { InboxRow, Issue, IssueDetails, IssueSummary } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { AssigneeControl } from "./AssigneeControl";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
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

/** The control with the assignee its host reads from the cache, each commit of it recorded with
 *  that assignee. */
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
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(detailKey, details);
  queryClient.setQueryData(listKey, [summary]);
  queryClient.setQueryData(inboxKey, [inboxRow]);
  const user = userEvent.setup();
  // What the trigger's name says after its label - the person it holds, as a `<select>` says its
  // value - and the text of its badge.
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

/** The control's label: what its trigger's name starts with, before the badge's words, and its
 *  listbox's name with ` options` after it. */
const ASSIGNEE = "Assignee of CORE-1";

function trigger(): HTMLButtonElement {
  return screen.getByRole("button", { name: pickNamed(ASSIGNEE) }) as HTMLButtonElement;
}

test("AssigneeControl reads who has signed in only once the reader reaches for it, then lists Unassigned first", async () => {
  const { listUsers, unmount, user } = renderControl();
  try {
    // Mounted with the badge showing, nothing has been requested: a fresh issue load costs no
    // read of who has signed in.
    expect(screen.getByText("alice", { selector: "span" })).toBeTruthy();
    expect(trigger()).toHaveAccessibleName(`${ASSIGNEE} alice`);
    expect(listUsers).not.toHaveBeenCalled();

    // A focus with no press before it: user-event has no form for a bare focus.
    fireEvent.focus(trigger());
    await waitFor(() => expect(listUsers).toHaveBeenCalledTimes(1));
    const list = await openList(user, ASSIGNEE);
    await waitFor(() => expect(rows(list)).toEqual(["Unassigned", "✓alice", "bob"]));
    expect(listUsers).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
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

// A pick shows from its press on, in every commit. The pick reaches the issue's cache in a
// microtask of the press, and the control's host only when TanStack Query tells the cache's
// observers, in a browser a timer later, which the row holds back. The list closes on the pick,
// and its trigger draws the person the control holds, so a commit before that timer that drew the
// assignee the pick replaces is a frame of it on screen (INFRA-3904).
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
    // The cache draws the pick, and its host has not been told.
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

// A question without an explicit recipient on an unassigned issue reaches the project's default,
// so the unassign's optimistic write must leave that row waiting on that person: a
// row that named nobody would drop out of the default person's own (`assignee=me`) list until
// the PATCH settled. Where the client holds no defaults read, the row keeps the person it waited
// on rather than naming nobody.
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

      // The save is still in flight: what the rows hold is the optimistic write alone.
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
    // A disabled control drops focus and leaves the tab order for the length of the save.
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

// INFRA-3135, R3: "Every list of options a reader picks from holds a text box that narrows the
// options." The issue header's Assignee is such a list: its options are the people who have
// signed in, which grow with the team. Opened, it holds a text box of its own, a word typed into
// it leaves only the people who match, and a pick reassigns the issue and puts the focus back on
// the control. Opened again it stands on the person it holds, and Enter there writes nothing.
test("the issue header's Assignee list holds a text box that narrows its people, and a pick reassigns the issue", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...issue, assignee: "bob" });
  const { unmount, user } = renderControl();
  try {
    const before = new Set(textBoxes());
    await user.click(screen.getByRole("button", { name: pickNamed("Assignee of CORE-1") }));
    // The people are read once the reader reaches for the control.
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

// INFRA-3135, round 12: a list whose read failed says so. Until the people answer, the list holds
// Unassigned and the person the issue names; when the read fails it still holds them, and says
// the rest could not be loaded, as the ask card's hand-on list does.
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

// A save the reader stopped may have been made: the control says so in the field's own words
// (`useIssueFieldWrite`), and that its Retry asks again under the save's key, rather than the
// stopped write's own words, which are a composer's, of a message.
test("an assignee the reader stopped says Retry asks again under its key, not a message's words", async () => {
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const { queryClient, unmount, user } = renderControl();
  try {
    const list = await openList(user, ASSIGNEE);
    await waitFor(() => expect(rows(list)).toEqual(["Unassigned", "✓alice", "bob"]));
    jest.useFakeTimers();
    await userOnFakeClock().click(within(list).getByRole("option", { name: /^bob\b/ }));
    await stopTheLateWrite(queryClient);
    // The alert's paragraph, without its Retry button's name.
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the assignee of CORE-1", "saved", {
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

// The people list is read once a reader points at the control. A pointer entering is no press, so
// no scope of a person's is open then: the read still goes as the person's, whether it is new or
// a background read already waiting for a start that the budget never hands out.
for (const entry of ["cold pointer entry", "joining a queued users read"] as const) {
  test(`read ownership: AssigneeControl lists people through an interactive read on ${entry} while admission stays shut`, async () => {
    await onFakeClock(async () => {
      const sent: { path: string; read: string | null }[] = [];
      const people = Promise.withResolvers<Response>();
      let claims = 0;
      const admission: ReadAdmission = {
        admit: ({ signal }) => {
          claims += 1;
          const { promise, reject } = Promise.withResolvers<never>();
          signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
          return promise;
        },
      };
      const client = new DispatchQueryClient({
        api: createApiClient(
          async (input, init) => {
            const read = new Headers(init?.headers).get("Dispatch-Web-Read");
            sent.push({ path: String(input), read });
            return people.promise;
          },
          undefined,
          undefined,
          "initial",
          admission
        ),
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      });
      const view = render(
        <QueryClientProvider client={client}>
          <AssigneeControl assignee="alice" issueKey={issue.key} />
        </QueryClientProvider>
      );
      const user = userOnFakeClock();
      try {
        // An earlier press's scope, closed by its quiet wait.
        openInteractiveScope(client);
        await tick(READ_SCOPE_QUIET_MS * 2);
        expect(client.getQueryState(usersQuery().queryKey)?.fetchStatus).toBe("idle");
        const asked = claims + (entry === "joining a queued users read" ? 2 : 1);
        act(() => {
          readInBackground(client, () => {
            void client.prefetchQuery(issueCoverageQuery("CORE-2"));
            if (entry === "joining a queued users read") void client.prefetchQuery(usersQuery());
          });
        });
        await onRealTurns(() => claims === asked, "the background reads waiting for a start");
        expect(sent).toEqual([]);

        await user.hover(trigger());
        await tick(0);
        expect(sent, "pointer entry sent no users read as the person's").toEqual([
          { path: "/api/v1/users", read: "interactive" },
        ]);
        await user.click(trigger());
        await act(async () => {
          people.resolve(Response.json({ users: [{ login: "alice" }, { login: "bob" }] }));
        });
        await tick(100, 25);
        expect(screen.getByRole("option", { name: "bob" })).toBeInTheDocument();

        // The list is kept for the session: it opens again from the cache with no further read,
        // and the read nobody asked for stays the page's own.
        await user.keyboard("{Escape}");
        await tick(READ_SCOPE_QUIET_MS * 2);
        await user.click(trigger());
        expect(screen.getByRole("option", { name: "bob" })).toBeInTheDocument();
        expect(sent).toEqual([{ path: "/api/v1/users", read: "interactive" }]);
        expect(client.getQueryState(issueCoverageQuery("CORE-2").queryKey)?.fetchStatus).toBe(
          "fetching"
        );
      } finally {
        await act(async () => {
          people.resolve(Response.json({ users: [] }));
          view.unmount();
          client.clear();
        });
      }
    });
  });
}

// Offline, the same reach enables the people read, and the network pauses that read's first
// fetch before its function runs or names a purpose. It is still the read the person reached for
// once the network returns, after the reach's quiet wait has passed twice over: it goes out at
// once as the person's, not as a background read waiting for a start that the budget never hands
// out, while the page's own read still waits.
test("read ownership: AssigneeControl lists people through an interactive read on offline cold pointer entry once the network returns while admission stays shut", async () => {
  await onFakeClock(async () => {
    const sent: { path: string; read: string | null }[] = [];
    const people = Promise.withResolvers<Response>();
    let claims = 0;
    const admission: ReadAdmission = {
      admit: ({ signal }) => {
        claims += 1;
        const { promise, reject } = Promise.withResolvers<never>();
        signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
        return promise;
      },
    };
    const client = new DispatchQueryClient({
      api: createApiClient(
        async (input, init) => {
          const read = new Headers(init?.headers).get("Dispatch-Web-Read");
          sent.push({ path: String(input), read });
          return people.promise;
        },
        undefined,
        undefined,
        "initial",
        admission
      ),
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    // The page watches presses from before its provider mounts, as `main.tsx` does.
    const stopWatching = watchReadGestures(client, window);
    const view = render(
      <QueryClientProvider client={client}>
        <AssigneeControl assignee="alice" issueKey={issue.key} />
      </QueryClientProvider>
    );
    const user = userOnFakeClock();
    try {
      // An earlier press's scope, closed by its quiet wait.
      openInteractiveScope(client);
      await tick(READ_SCOPE_QUIET_MS * 2);
      const target = client.getQueryCache().find({ exact: true, queryKey: usersQuery().queryKey });
      if (target === undefined) throw new Error("the control's people query is missing");
      expect(target.state.data).toBeUndefined();
      expect(target.state.fetchStatus).toBe("idle");
      expect(target.promise).toBeUndefined();
      expect(sent).toEqual([]);
      // The page's own read asks for its start while the network is still up.
      const asked = claims + 1;
      act(() => {
        readInBackground(client, () => {
          void client.prefetchQuery(issueCoverageQuery("CORE-2"));
        });
      });
      await onRealTurns(() => claims === asked, "the background read waiting for a start");
      expect(sent).toEqual([]);

      act(() => {
        window.dispatchEvent(new Event("offline"));
        onlineManager.setOnline(false);
      });
      await user.hover(trigger());
      await tick(0);
      // The reach enabled the query's own observer, whose first fetch names no purpose and waits
      // for the network before its function runs.
      const out = target.promise;
      expect(out).toBeDefined();
      expect(target.state.fetchStatus).toBe("paused");
      expect(target.state.fetchMeta).toBeNull();
      await tick(READ_SCOPE_QUIET_MS * 2 + 1);
      expect(target.promise).toBe(out);
      expect(target.state.fetchStatus).toBe("paused");
      expect(sent).toEqual([]);
      expect(claims).toBe(asked);
      expect(client.getQueryState(issueCoverageQuery("CORE-2").queryKey)?.fetchStatus).toBe(
        "fetching"
      );

      act(() => {
        window.dispatchEvent(new Event("online"));
        onlineManager.setOnline(true);
      });
      await tick(0);
      expect(
        sent,
        "the offline reach's people read did not send as the person's once the network returned"
      ).toEqual([{ path: "/api/v1/users", read: "interactive" }]);
      expect(target.promise).toBe(out);
      await user.click(trigger());
      await act(async () => {
        people.resolve(Response.json({ users: [{ login: "alice" }, { login: "bob" }] }));
      });
      await tick(100, 25);
      expect(screen.getByRole("option", { name: "bob" })).toBeInTheDocument();

      // The list is kept for the session: it opens again from the cache with no further read,
      // and the read nobody asked for stays the page's own.
      await user.keyboard("{Escape}");
      await tick(READ_SCOPE_QUIET_MS * 2);
      await user.click(trigger());
      expect(screen.getByRole("option", { name: "bob" })).toBeInTheDocument();
      expect(sent).toEqual([{ path: "/api/v1/users", read: "interactive" }]);
      expect(client.getQueryState(issueCoverageQuery("CORE-2").queryKey)?.fetchStatus).toBe(
        "fetching"
      );
    } finally {
      await act(async () => {
        stopWatching();
        people.resolve(Response.json({ users: [] }));
        view.unmount();
        client.clear();
        onlineManager.setOnline(true);
      });
    }
  });
});
