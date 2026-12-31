import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ComponentProps, createElement } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../api/client";
import { issueQuery, myInboxCountQuery, projectsQuery, whoAmIQuery } from "../api/queries";
import type {
  CredentialPendingRow,
  IssueSummary,
  MyRepliesResponse,
  PrioritiesV2,
  Project,
} from "../api/types";
import { useAgentWorkspace } from "../features/agent-view/agent-workspace";
import { AgentWorkspaceNavigation } from "../features/refs/WorkspaceLink";
import { Sidebar } from "../features/sidebar/Sidebar";
import { noAnswer, refusal } from "./kept-page";
import { prioritiesAnswer } from "./priorities-answer";

function WorkspaceSidebar(props: ComponentProps<typeof Sidebar>) {
  const workspace = useAgentWorkspace(props.user.login, false);
  return createElement(
    AgentWorkspaceNavigation.Provider,
    { value: workspace.navigation },
    createElement(Sidebar, props)
  );
}

function summary(parked: number, unplaced: number, written = true): PrioritiesV2 {
  return prioritiesAnswer([], {
    ...(written
      ? {}
      : {
          empty:
            "No priority is live now, so the list is empty. Write one, then say which work advances it.",
        }),
    priority_work_parked: { count: parked },
    work_under_no_priority: { count: unplaced },
  });
}

const railSpies: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const spy of railSpies.splice(0)) spy.mockRestore();
});

function issue(overrides: Partial<IssueSummary> = {}): IssueSummary {
  return {
    advances: [],
    advances_revision: 0,
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    key: "CORE-1",
    labels: [],
    last_seq: 0,
    open_asks: 1,
    progress: { tasks: null, children: null },
    parent: null,
    blocked_by: [],
    needs: [],
    primary_artifact_id: "artifact-1",
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    status: "todo",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    rank: "U",
    title: "Pinned work",
    updated_at: "2026-09-10T00:00:00Z",
    closed_at: null,
    created_by: null,
    created_at: "2026-09-10T00:00:00Z",
    ...overrides,
  };
}

function project(overrides: Partial<Project> = {}): Project {
  return {
    created_at: "2026-09-10T00:00:00Z",
    key: "CORE",
    name: "Core",
    open_asks: 3,
    gated_steps: [],
    proven_sessions: false,
    ...overrides,
  };
}

const OFF_INBOX = "/settings";

function renderSidebar(
  pathname = OFF_INBOX,
  pending?: CredentialPendingRow[] | "unreadable",
  priorities: PrioritiesV2 = summary(0, 0, false),
  unreadThreads: number | null = 0,
  waiting: number | Error = 2
) {
  const listPriorities = spyOn(api, "listPriorities").mockResolvedValue(priorities);
  railSpies.push(listPriorities);
  const readMyInbox = api.getMyInbox;
  const getMyInbox = spyOn(api, "getMyInbox");
  railSpies.push(getMyInbox);
  if (waiting instanceof Error) {
    getMyInbox.mockRejectedValue(waiting);
  } else {
    getMyInbox.mockImplementation(async (query) => {
      const { answer, asOf } = await readMyInbox(query);
      const needsYou = waiting + answer.counts.threads_unread;
      const counts = { ...answer.counts, asks_waiting: waiting, needs_you: needsYou };
      return { answer: { ...answer, counts }, asOf };
    });
  }
  const getCredentialPending = spyOn(api, "getCredentialPending");
  if (pending === "unreadable") {
    getCredentialPending.mockRejectedValue(new Error("the broker is unreachable"));
  } else {
    getCredentialPending.mockResolvedValue(pending === undefined ? null : { pending });
  }
  if (unreadThreads !== null) {
    railSpies.push(
      spyOn(api, "listMyReplies").mockResolvedValue({
        as_of: "2026-10-12T00:00:00Z",
        limit: 1,
        offset: 0,
        rows: [],
        total: unreadThreads,
      })
    );
  }
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(undefined as never);
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([issue()]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([
    project(),
    project({ key: "OPS", name: "Operations", open_asks: 0 }),
  ]);
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: [pathname] },
      createElement(
        QueryClientProvider,
        { client: queryClient },
        createElement(WorkspaceSidebar, { user: { kind: "user", login: "alice" } })
      )
    )
  );
  return {
    getCredentialPending,
    getIssue,
    getMyInbox,
    listIssues,
    listPriorities,
    listProjects,
    queryClient,
    view,
  };
}

test("sidebar lists Inbox, Pinned, Projects, and Settings with a truthful Inbox count", async () => {
  const sidebar = renderSidebar();

  try {
    await screen.findByRole("link", { name: /CORE.*Core/ });
    expect(screen.getByRole("link", { name: "Inbox 2" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Pinned" })).toBeTruthy();
    expect(screen.getByRole("link", { name: /CORE-1.*Pinned work/ })).toHaveTextContent("1");
    expect(screen.getByRole("heading", { name: "Projects" })).toBeTruthy();
    expect(screen.getByRole("link", { name: /CORE.*Core/ })).toHaveTextContent("3");
    expect(screen.getByRole("link", { name: /OPS.*Operations/ })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Settings" })).toBeTruthy();
  } finally {
    sidebar.view.unmount();
    sidebar.getCredentialPending.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

test("sidebar counts a pending credential request in the Inbox count, beside the asks waiting on you", async () => {
  const sidebar = renderSidebar(OFF_INBOX, [
    {
      dispatch_scopes: null,
      identifiers: ["DEMO_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: "record-1",
      requested_at: "2026-09-10T00:00:00Z",
      session: { enrollment: null, request: null },
    },
  ]);

  try {
    expect(await screen.findByRole("link", { name: "Inbox 3" })).toBeTruthy();
  } finally {
    sidebar.view.unmount();
    sidebar.getCredentialPending.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

test("sidebar leaves an expired credential request out of the Inbox count", async () => {
  const sidebar = renderSidebar(OFF_INBOX, [
    {
      dispatch_scopes: null,
      identifiers: ["DEMO_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: "record-1",
      requested_at: "2026-09-10T00:00:00Z",
      session: { enrollment: null, request: null },
      state: "pending",
    },
    {
      dispatch_scopes: null,
      expires_at: "2026-09-10T01:00:00Z",
      identifiers: ["DEEL_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: "record-2",
      requested_at: "2026-09-09T00:00:00Z",
      session: { enrollment: null, request: null },
      state: "expired",
    },
  ]);

  try {
    expect(await screen.findByRole("link", { name: "Inbox 3" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Inbox 4" })).not.toBeInTheDocument();
  } finally {
    sidebar.view.unmount();
    sidebar.getCredentialPending.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

test("sidebar marks the current project", async () => {
  const sidebar = renderSidebar("/projects/CORE/documents");

  try {
    const core = await screen.findByRole("link", { name: /CORE.*Core/ });
    expect(core).toHaveAttribute("aria-current", "page");
  } finally {
    sidebar.view.unmount();
    sidebar.getCredentialPending.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

test("sidebar marks the current pinned issue on its Threads tab where the rule draws the tree or behind ?threads=1, reading no issue for it, and not on a child's Threads address", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  for (const [path, parent, current] of [
    ["/issues/CORE-1/threads", null, true],
    ["/issues/CORE-1/threads/4c9f3e12-1111-4222-8333-444444444444", null, true],
    ["/issues/CORE-1/threads?threads=1", "CORE-0", true],
    ["/issues/CORE-1/threads", "CORE-0", false],
  ] as const) {
    const sidebar = renderSidebar(path);
    act(() =>
      sidebar.queryClient.setQueryData(issueQuery("CORE-1").queryKey, {
        closed_at: null,
        key: "CORE-1",
        parent,
      } as never)
    );
    try {
      const pinned = await screen.findByRole("link", { name: /CORE-1.*Pinned work/ });
      if (current) expect(pinned, path).toHaveAttribute("aria-current", "page");
      else expect(pinned, path).not.toHaveAttribute("aria-current");
      expect(sidebar.getIssue).not.toHaveBeenCalled();
    } finally {
      sidebar.view.unmount();
      sidebar.getCredentialPending.mockRestore();
      sidebar.getIssue.mockRestore();
      sidebar.listIssues.mockRestore();
      sidebar.listProjects.mockRestore();
    }
  }
});

test("sidebar never requests the full issue list", async () => {
  const sidebar = renderSidebar();

  try {
    await screen.findByRole("link", { name: /CORE.*Core/ });
    expect(sidebar.listIssues).toHaveBeenCalledTimes(1);
    expect(sidebar.listIssues).toHaveBeenCalledWith({ pinned: true });
    expect(sidebar.getIssue).not.toHaveBeenCalled();
  } finally {
    sidebar.view.unmount();
    sidebar.getCredentialPending.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

for (const [unread, name] of [
  [2, "Inbox4"],
  [0, "Inbox2"],
] as const) {
  test(`sidebar adds ${unread} unread threads to the Inbox count`, async () => {
    const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "0",
      kind: "user",
      login: "alice",
    });
    const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 1,
      offset: 0,
      rows: [],
      total: unread,
    });
    const sidebar = renderSidebar(OFF_INBOX, undefined, undefined, null);

    try {
      await waitFor(() =>
        expect(listMyReplies).toHaveBeenCalledWith({ kind: ["reply", "agent"], limit: 1 })
      );
      await waitFor(() =>
        expect(screen.getByRole("link", { name: /^Inbox/ }).textContent).toBe(name)
      );
    } finally {
      sidebar.view.unmount();
      sidebar.getCredentialPending.mockRestore();
      sidebar.getIssue.mockRestore();
      sidebar.listIssues.mockRestore();
      sidebar.listProjects.mockRestore();
      whoAmI.mockRestore();
      listMyReplies.mockRestore();
    }
  });
}

test("the rail draws no Inbox number while a read it adds up is out, and the sum once it lands", async () => {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const counted = Promise.withResolvers<MyRepliesResponse>();
  const listMyReplies = spyOn(api, "listMyReplies").mockReturnValue(counted.promise);
  const sidebar = renderSidebar(OFF_INBOX, undefined, undefined, null);

  try {
    const inbox = await screen.findByRole("link", { name: "Inbox" });
    expect(inbox.textContent).toBe("Inbox");
    counted.resolve({ as_of: "2026-10-12T00:00:00Z", limit: 1, offset: 0, rows: [], total: 3 });
    await waitFor(() =>
      expect(screen.getByRole("link", { name: /^Inbox/ }).textContent).toBe("Inbox5")
    );
  } finally {
    sidebar.view.unmount();
    sidebar.getCredentialPending.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
    whoAmI.mockRestore();
    listMyReplies.mockRestore();
  }
});

test("the rail draws no Inbox number after the credential list's first read failed", async () => {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const sidebar = renderSidebar(OFF_INBOX, "unreadable");

  try {
    const inbox = await screen.findByRole("link", { name: "Inbox" });
    expect(inbox.textContent).toBe("Inbox");
  } finally {
    sidebar.view.unmount();
    sidebar.getCredentialPending.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
    whoAmI.mockRestore();
  }
});

test("sidebar keeps its hide control available while navigation loads", async () => {
  const user = userEvent.setup();
  const getCredentialPending = spyOn(api, "getCredentialPending").mockImplementation(
    () => new Promise<never>(() => {})
  );
  const listIssues = spyOn(api, "listIssues").mockImplementation(
    () => new Promise<never>(() => {})
  );
  const listProjects = spyOn(api, "listProjects").mockImplementation(
    () => new Promise<never>(() => {})
  );
  let hideCount = 0;
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/"] },
      createElement(
        QueryClientProvider,
        { client: new QueryClient({ defaultOptions: { queries: { retry: false } } }) },
        createElement(WorkspaceSidebar, {
          onHide: () => {
            hideCount += 1;
          },
          user: { kind: "user", login: "alice" },
        })
      )
    )
  );

  try {
    expect(screen.getByText("Loading navigation…")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Hide sidebar" }));
    expect(hideCount).toBe(1);
  } finally {
    view.unmount();
    getCredentialPending.mockRestore();
    listIssues.mockRestore();
    listProjects.mockRestore();
  }
});

test.each([
  ["pinned issues", "listIssues", ["issues", "pinned"]],
  ["projects", "listProjects", projectsQuery().queryKey],
] as const)(
  "the navigation stays when a later read of its %s gets no answer, and goes when Dispatch refuses it",
  async (_what, method, queryKey) => {
    const sidebar = renderSidebar();
    const readAgain = () => act(() => sidebar.queryClient.invalidateQueries({ queryKey }));

    try {
      const project = await screen.findByRole("link", { name: /CORE.*Core/ });
      const pinned = screen.getByRole("link", { name: /CORE-1.*Pinned work/ });
      act(() => project.focus());
      sidebar[method].mockRejectedValue(noAnswer());
      await readAgain();
      expect(sidebar.queryClient.getQueryState(queryKey)?.status).toBe("error");
      expect(pinned).toBeInTheDocument();
      expect(project).toHaveFocus();
      expect(screen.queryByText("Could not load navigation.")).not.toBeInTheDocument();

      sidebar[method].mockRejectedValue(refusal());
      await readAgain();
      expect(screen.getByText("Could not load navigation.")).toBeInTheDocument();
      expect(screen.queryByRole("navigation")).not.toBeInTheDocument();
    } finally {
      sidebar.view.unmount();
      sidebar.getCredentialPending.mockRestore();
      sidebar.getIssue.mockRestore();
      sidebar.listIssues.mockRestore();
      sidebar.listProjects.mockRestore();
    }
  }
);

test("the rail's Priorities entry opens the page and counts both faults as one number", async () => {
  const sidebar = renderSidebar(OFF_INBOX, undefined, summary(5, 7));

  try {
    const entry = await screen.findByRole("link", { name: /^Priorities/ });
    expect(entry).toHaveAttribute("href", "/priorities");
    await waitFor(() => expect(entry).toHaveTextContent("12"));
  } finally {
    sidebar.view.unmount();
    sidebar.getCredentialPending.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

test("the rail's Priorities entry carries no number where no priority exists", async () => {
  const sidebar = renderSidebar();

  try {
    const entry = await screen.findByRole("link", { name: /^Priorities/ });
    await waitFor(() =>
      expect(sidebar.listPriorities).toHaveBeenCalledWith({ limit: 0, project: [] })
    );
    expect(entry.textContent).toBe("PrioritiesPriorities and the work under them");
  } finally {
    sidebar.view.unmount();
    sidebar.getCredentialPending.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

test("a count read that fails hides no navigation, and the rail draws the Inbox with no number", async () => {
  const sidebar = renderSidebar(
    OFF_INBOX,
    undefined,
    undefined,
    0,
    new ApiError(404, { code: "NOT_FOUND", error: "no route" })
  );

  try {
    await screen.findByRole("link", { name: /CORE.*Core/ });
    await waitFor(() => expect(sidebar.getMyInbox).toHaveBeenCalledWith({ shape: "counts" }));
    await waitFor(() =>
      expect(sidebar.queryClient.getQueryState(myInboxCountQuery().queryKey)?.status).toBe("error")
    );
    expect(screen.getByRole("link", { name: "Inbox" }).textContent).toBe("Inbox");
    expect(screen.getByRole("link", { name: "Settings" })).toBeTruthy();
    expect(screen.queryByText("Could not load navigation.")).not.toBeInTheDocument();
  } finally {
    sidebar.view.unmount();
    sidebar.getCredentialPending.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});
