import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ComponentProps, createElement } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../api/client";
import { liveSocketFor } from "../api/live-socket";
import { asksWaitingCountQuery, whoAmIQuery } from "../api/queries";
import type {
  CredentialPendingRow,
  IssueSummary,
  MyRepliesResponse,
  Priorities,
  Project,
} from "../api/types";
import { useAgentWorkspace } from "../features/agent-view/agent-workspace";
import { credentialPendingQuery, useCredentialRequestsView } from "../features/credentials/pending";
import { AgentWorkspaceNavigation } from "../features/refs/WorkspaceLink";
import { Sidebar } from "../features/sidebar/Sidebar";
import { errorFrame, serveListViews } from "./live-socket-harness";

/** The rail as the shell draws it: under the agents' workspace, and beside the credential
 *  requests' view, which the shell holds on every signed-in page. */
function WorkspaceSidebar(props: ComponentProps<typeof Sidebar>) {
  const workspace = useAgentWorkspace(props.user.login, false);
  useCredentialRequestsView();
  return createElement(
    AgentWorkspaceNavigation.Provider,
    { value: workspace.navigation },
    createElement(Sidebar, props)
  );
}

/** The summary call the rail reads (`?summary=true`): the two fault counts, and `empty` where
 *  the deployment has written no priority at all. Neither answer carries a priority row. */
function summary(parked: number, unplaced: number, written = true): Priorities {
  return {
    ...(written
      ? {}
      : {
          empty:
            "No priority is live now, so the list is empty. Write one, then say which work advances it.",
        }),
    priorities: [],
    priority_work_parked: { by_priority: {}, count: parked, issues: [] },
    work_under_no_priority: { by_project: {}, count: unplaced, issues: [] },
  };
}

/** The spies a test of this file makes through `renderSidebar` that its own `finally` does not
 *  put back: a spy on `api` outlives its test, so the rail's own read is let go here. */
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

/** `pending` is the broker's list of credential requests waiting on the viewer, which the
 *  credential requests' view answers; without it this Dispatch has no broker (the view answers
 *  `null`), and `"unreadable"` is a list whose first read failed (Dispatch's read of the broker
 *  failed). `priorities` is what the rail's summary call answers; by default this deployment has
 *  written none. `waiting` is what the count of the asks waiting on the reader answers: two by
 *  default, or a refusal. */
function renderSidebar(
  pathname = "/",
  pending?: CredentialPendingRow[] | "unreadable",
  priorities: Priorities = summary(0, 0, false),
  unreadThreads: number | null = 0,
  waiting: number | Error = 2
) {
  const listPriorities = spyOn(api, "listPriorities").mockResolvedValue(priorities);
  railSpies.push(listPriorities);
  // The asks waiting on alice, whose turn they are: the count read answers that number alone,
  // and the rail reads no Inbox row (a read of `/api/v1/inbox` reaches the network, which fails
  // the row).
  const getAsksWaitingCount = spyOn(api, "getAsksWaitingCount");
  railSpies.push(getAsksWaitingCount);
  if (waiting instanceof Error) {
    getAsksWaitingCount.mockRejectedValue(waiting);
  } else {
    getAsksWaitingCount.mockResolvedValue({ count: waiting });
  }
  const views = serveListViews();
  if (pending === "unreadable") {
    views.credentials.brokerUnavailable(true);
  } else {
    views.credentials.serve(pending ?? null);
  }
  // The rail's one Inbox number adds the threads the reader has not read to the work waiting on
  // them, and draws no number at all until every read it adds up has answered, so that read is
  // answered here for every test; a test about that read mocks it itself and passes `null`.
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
  railSpies.push({
    mockRestore: () => {
      liveSocketFor(queryClient).close();
      views.restore();
    },
  });
  // Needs you counts the reader's own questions, so the badge waits on `/auth/whoami`; the
  // sidebar is handed the same person below.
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
        createElement(WorkspaceSidebar, { user: { event_head: "0", kind: "user", login: "alice" } })
      )
    )
  );
  return {
    getAsksWaitingCount,
    getIssue,
    listIssues,
    listPriorities,
    listProjects,
    queryClient,
    view,
    views,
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
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

test("sidebar counts a pending credential request in the Inbox count, beside the asks waiting on you", async () => {
  const sidebar = renderSidebar("/", [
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
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

// INFRA-3921: an expired credential request stays listed until somebody dismisses it, but nobody
// can decide it any more, so the rail's count leaves it out: only the pending request is counted
// beside the asks.
test("sidebar leaves an expired credential request out of the Inbox count", async () => {
  const sidebar = renderSidebar("/", [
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
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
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
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

// The Inbox lists the threads beside the asks now, so the rail has one row and one number for
// both: the work waiting on the reader plus the threads they have not read.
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
    const sidebar = renderSidebar("/", undefined, undefined, null);

    try {
      await waitFor(() =>
        expect(listMyReplies).toHaveBeenCalledWith({ kind: ["reply", "agent"], limit: 1 })
      );
      await waitFor(() =>
        expect(screen.getByRole("link", { name: /^Inbox/ }).textContent).toBe(name)
      );
      expect(screen.queryByRole("link", { name: /^Replies/ })).not.toBeInTheDocument();
    } finally {
      sidebar.view.unmount();
      sidebar.getIssue.mockRestore();
      sidebar.listIssues.mockRestore();
      sidebar.listProjects.mockRestore();
      whoAmI.mockRestore();
      listMyReplies.mockRestore();
    }
  });
}

// F2 item 3: the rail's number summed three reads and counted each as empty while it was out or
// after it failed, so it showed a partial sum as the reader's. It is drawn only once every read
// it adds up has answered.
test("the rail draws no Inbox number while a read it adds up is out, and the sum once it lands", async () => {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const counted = Promise.withResolvers<MyRepliesResponse>();
  const listMyReplies = spyOn(api, "listMyReplies").mockReturnValue(counted.promise);
  const sidebar = renderSidebar("/", undefined, undefined, null);

  try {
    // Two asks wait on alice, so the old sum would have read `Inbox 2` here.
    const inbox = await screen.findByRole("link", { name: "Inbox" });
    expect(inbox.textContent).toBe("Inbox");
    counted.resolve({ as_of: "2026-10-12T00:00:00Z", limit: 1, offset: 0, rows: [], total: 3 });
    await waitFor(() =>
      expect(screen.getByRole("link", { name: /^Inbox/ }).textContent).toBe("Inbox5")
    );
  } finally {
    sidebar.view.unmount();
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
  const sidebar = renderSidebar("/", "unreadable");

  try {
    const inbox = await screen.findByRole("link", { name: "Inbox" });
    expect(inbox.textContent).toBe("Inbox");
  } finally {
    sidebar.view.unmount();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
    whoAmI.mockRestore();
  }
});

/** A credential request waiting on alice for the secret `identifier`, which she may still decide. */
function pendingRequest(recordId: string, identifier: string): CredentialPendingRow {
  return {
    dispatch_scopes: null,
    identifiers: [identifier],
    kind: "agent_secret",
    reason: "",
    record_id: recordId,
    requested_at: "2026-09-10T00:00:00Z",
    session: { enrollment: null, request: null },
    state: "pending",
  };
}

// A process of an older build refuses the credential requests' view after it listed a request,
// and the route read in its place lands in a read that fails until the view's next frame, which
// the next socket's resume brings: nothing keeps those rows current, and the rail has no mark to
// say so, so it draws no Inbox number from them. No read is out once the route's rows have landed,
// so the link carries no pending mark either. The view's next frame draws the sum again.
test("the rail draws no Inbox number while the credential list is not current, and the sum again after the view's next frame", async () => {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue({
    pending: [
      pendingRequest("record-route-1", "ROUTE_KEY"),
      pendingRequest("record-route-2", "OTHER_KEY"),
    ],
  });
  const sidebar = renderSidebar("/", [pendingRequest("record-1", "DEMO_API_KEY")]);

  try {
    // Two asks wait on alice, beside the one request the view lists.
    expect(await screen.findByRole("link", { name: "Inbox 3" })).toBeTruthy();

    const socket = sidebar.views.sockets.latest();
    await act(async () => {
      socket.receive(
        errorFrame(socket.subscribed("credential_requests").sub, "INVALID_FRAME", "unknown view")
      );
    });
    // The read settles as the refusal, holding the route's two rows, and the link is drawn again
    // from it: no longer the sum of the view's list, and with no read out.
    await waitFor(() => {
      const read = sidebar.queryClient.getQueryState(credentialPendingQuery().queryKey);
      expect([read?.status, read?.fetchStatus]).toEqual(["error", "idle"]);
      const inbox = screen.getByRole("link", { name: /^Inbox/ });
      expect(inbox).not.toHaveAttribute("data-inbox-count-pending");
      expect(inbox.textContent).not.toBe("Inbox3");
    });
    expect(getCredentialPending).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("link", { name: /^Inbox/ }).textContent).toBe("Inbox");

    socket.restart();
    await waitFor(() =>
      expect(screen.getByRole("link", { name: /^Inbox/ }).textContent).toBe("Inbox3")
    );
  } finally {
    sidebar.view.unmount();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
    whoAmI.mockRestore();
    getCredentialPending.mockRestore();
  }
});

// The navigation waits on its own two lists alone (the pinned issues and the projects): the hide
// control is there while they are out.
test("sidebar keeps its hide control available while navigation loads", async () => {
  const user = userEvent.setup();
  // Dispatch answers nothing of the credential requests' view.
  const views = serveListViews();
  views.credentials.hold();
  const listIssues = spyOn(api, "listIssues").mockImplementation(
    () => new Promise<never>(() => {})
  );
  const listProjects = spyOn(api, "listProjects").mockImplementation(
    () => new Promise<never>(() => {})
  );
  let hideCount = 0;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/"] },
      createElement(
        QueryClientProvider,
        { client },
        createElement(WorkspaceSidebar, {
          onHide: () => {
            hideCount += 1;
          },
          user: { event_head: "0", kind: "user", login: "alice" },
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
    liveSocketFor(client).close();
    views.restore();
    listIssues.mockRestore();
    listProjects.mockRestore();
  }
});

// The rail's Priorities entry (INFRA-2947, R8): the way to the page from every other page, with
// the number of faults now beside it, which is the two fault counts added.
test("the rail's Priorities entry opens the page and counts both faults as one number", async () => {
  const sidebar = renderSidebar("/", undefined, summary(5, 7));

  try {
    const entry = await screen.findByRole("link", { name: /^Priorities/ });
    expect(entry).toHaveAttribute("href", "/priorities");
    await waitFor(() => expect(entry).toHaveTextContent("12"));
  } finally {
    sidebar.view.unmount();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

// Where no priority has been written there is nothing for work to be off, so the entry carries
// no number rather than a zero the reader would read as a state of the board.
test("the rail's Priorities entry carries no number where no priority exists", async () => {
  const sidebar = renderSidebar();

  try {
    const entry = await screen.findByRole("link", { name: /^Priorities/ });
    await waitFor(() => expect(sidebar.listPriorities).toHaveBeenCalledWith({ summary: true }));
    expect(entry.textContent).toBe("PrioritiesPriorities and the work under them");
  } finally {
    sidebar.view.unmount();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

// The rail shows on every page, and reads no Inbox for its number. The asks part is the count
// read's alone, added to the credential requests and the unread threads; the Inbox read itself is
// spied through, so a call reaches the network and fails too. Nor does the rail hold the Inbox's
// view.
test("the rail's Inbox number is the count read's, and the rail reads no Inbox", async () => {
  const getInbox = spyOn(api, "getInbox");
  const sidebar = renderSidebar("/", undefined, undefined, 1, 4);

  try {
    await waitFor(() =>
      expect(screen.getByRole("link", { name: /^Inbox/ }).textContent).toBe("Inbox5")
    );
    expect(sidebar.getAsksWaitingCount).toHaveBeenCalledTimes(1);
    expect(getInbox).not.toHaveBeenCalled();
    expect(sidebar.views.inbox.subscribes()).toEqual([]);
  } finally {
    sidebar.view.unmount();
    getInbox.mockRestore();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});

// A server built before the count read answers it `404 no route`: the rail still draws every
// link, with no Inbox number, since no gate of the navigation waits on a count read.
test("a count read that fails hides no navigation, and the rail draws the Inbox with no number", async () => {
  const sidebar = renderSidebar(
    "/",
    undefined,
    undefined,
    0,
    new ApiError(404, { code: "NOT_FOUND", error: "no route" })
  );

  try {
    await screen.findByRole("link", { name: /CORE.*Core/ });
    await waitFor(() => expect(sidebar.getAsksWaitingCount).toHaveBeenCalled());
    // The count's read has failed, so what the rail draws now is its answer to that failure.
    await waitFor(() =>
      expect(sidebar.queryClient.getQueryState(asksWaitingCountQuery().queryKey)?.status).toBe(
        "error"
      )
    );
    expect(screen.getByRole("link", { name: "Inbox" }).textContent).toBe("Inbox");
    expect(screen.getByRole("link", { name: "Settings" })).toBeTruthy();
    expect(screen.queryByText("Could not load navigation.")).not.toBeInTheDocument();
  } finally {
    sidebar.view.unmount();
    sidebar.getIssue.mockRestore();
    sidebar.listIssues.mockRestore();
    sidebar.listProjects.mockRestore();
  }
});
