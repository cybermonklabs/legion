import { afterEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { type Commits, recordCommits } from "../../__tests__/commits";
import { statesOf } from "../../__tests__/registry-states";
import { answerAgentStates } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Agent, MyRepliesResponse, UserAgentStates } from "../../api/types";
import { useAgentWorkspace } from "../agent-view/agent-workspace";
import { liveViewsOf } from "../agent-view/live-views";
import { AgentWorkspaceNavigation } from "../refs/WorkspaceLink";
import { Sidebar } from "./Sidebar";

const PLANNER = "planner-session";
const REVIEWER = "reviewer-session";
const TESTER = "tester-session";

function agent(sessionId: string, title: string): Agent {
  return {
    capabilities: ["aside"],
    dir: "/workspaces/legion",
    host: "build-host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "build-host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "running",
    title,
  };
}

const spies: { mockRestore: () => void }[] = [];
const clients: QueryClient[] = [];

afterEach(() => {
  cleanup();
  for (const client of clients.splice(0)) liveViewsOf(client).signOut("alice");
  window.sessionStorage.removeItem("dispatch.agents.open:alice");
  window.sessionStorage.removeItem("dispatch.agents.last-live:alice");
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function Probe(): ReactNode {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <div>
      <span data-testid="address">{location.pathname}</span>
      <button onClick={() => navigate(-1)} type="button">
        Back
      </button>
    </div>
  );
}

function Rail(): ReactNode {
  const workspace = useAgentWorkspace("alice", false);
  return (
    <AgentWorkspaceNavigation.Provider value={workspace.navigation}>
      <Sidebar user={{ event_head: "0", kind: "user", login: "alice" }} />
      <Probe />
    </AgentWorkspaceNavigation.Provider>
  );
}

function renderRail({
  agentState = {},
  commits,
  entries = ["/"],
  listed = [agent(PLANNER, "Planner"), agent(REVIEWER, "Reviewer"), agent(TESTER, "Tester")],
}: {
  agentState?: UserAgentStates;
  commits?: Commits<null>;
  entries?: string[];
  listed?: Agent[];
} = {}): { putAgentState: Mock<typeof api.putAgentState>; queryClient: QueryClient } {
  spies.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getCredentialPending").mockResolvedValue(null),
    spyOn(api, "listPriorities").mockResolvedValue({
      empty: "No priority is live now, so the list is empty.",
      priorities: [],
      priority_work_parked: { by_priority: {}, count: 0, issues: [] },
      work_under_no_priority: { by_project: {}, count: 0, issues: [] },
    }),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf(listed)),
    spyOn(api, "getMyAgentState").mockResolvedValue(agentState)
  );
  const putAgentState = answerAgentStates().mockImplementation(async (session, input) => {
    const { pinned_at: held, ...rest } = agentState[session] ?? {};
    return input.pinned === true ? { ...rest, pinned_at: "2026-09-14T12:00:00Z" } : rest;
  });
  spies.push(putAgentState);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  clients.push(queryClient);
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  render(
    <MemoryRouter initialEntries={entries} initialIndex={entries.length - 1}>
      <QueryClientProvider client={queryClient}>
        {commits === undefined ? (
          <Rail />
        ) : (
          <commits.Recorded host={null}>
            <Rail />
          </commits.Recorded>
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { putAgentState, queryClient };
}

function pinnedRows(): HTMLElement[] {
  const list = document.getElementById("rail-pinned-agents");
  if (list === null) throw new Error("the rail has no pinned-agents list");
  return [...list.querySelectorAll("li")];
}

function rowTexts(): (string | null)[] {
  return pinnedRows().map((row) => row.textContent);
}

function drawnInbox(): string {
  const link = document.querySelector('nav[aria-label="Navigation"] a[href="/"]');
  if (link === null) return "(no link)";
  const words = [...link.children].map((child) => child.textContent).join(" ");
  return link.hasAttribute("data-inbox-count-pending") ? `${words} marked` : words;
}

const pins: UserAgentStates = {
  [TESTER]: { pinned_at: "2026-09-14T00:00:03Z", unread_replies: 0 },
  [PLANNER]: { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 2 },
  [REVIEWER]: { pinned_at: "2026-09-14T00:00:02Z", unread_replies: 0 },
};

test("the rail lists the pinned agents, oldest pin first, with their state and unread count", async () => {
  const unpinned = agent("other-session", "Nobody pinned me");
  renderRail({
    agentState: { ...pins, "other-session": { unread_replies: 5 } },
    listed: [
      agent(PLANNER, "Planner"),
      agent(REVIEWER, "Reviewer"),
      agent(TESTER, "Tester"),
      unpinned,
    ],
  });

  await screen.findByRole("link", { name: "Planner" });
  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  expect(rowTexts()).toEqual(["Planner2", "Reviewer", "Tester"]);
  expect(screen.queryByRole("link", { name: "Nobody pinned me" })).toBeNull();
  const rows = pinnedRows();
  expect(
    within(rows[0] as HTMLElement)
      .getByRole("img")
      .getAttribute("aria-label")
  ).toBe("Running");
});

test("a pinned session Dispatch no longer lists reads as not running", async () => {
  renderRail({
    agentState: { [PLANNER]: { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 0 } },
    listed: [agent(REVIEWER, "Reviewer")],
  });

  await waitFor(() => expect(rowTexts()).toHaveLength(1));
  const rows = pinnedRows();
  await waitFor(() =>
    expect(
      within(rows[0] as HTMLElement)
        .getByRole("img")
        .getAttribute("aria-label")
    ).toBe("Not running")
  );
});

test("pinned rows do not display the state of their open or sleeping views", async () => {
  const { queryClient } = renderRail({ agentState: pins });

  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  const views = liveViewsOf(queryClient);
  act(() => {
    views.show(PLANNER);
    views.show(REVIEWER);
  });
  expect(rowTexts()).toEqual(["Planner2", "Reviewer", "Tester"]);
});

test("the rail says where the pin is when nothing is pinned", async () => {
  renderRail();

  expect(
    await screen.findByText(
      "Pin an agent on the Agents page, or in its live view, to keep it here."
    )
  ).toBeTruthy();
  expect(document.getElementById("rail-pinned-agents")?.tagName).toBe("P");
});

test("the Agents heading folds its rows and still opens the Agents page", async () => {
  const user = userEvent.setup();
  renderRail({ agentState: pins });

  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  expect(screen.getByRole("link", { name: "Agents New replies 2" }).getAttribute("href")).toBe(
    "/agents"
  );
  const fold = screen.getByRole("button", { name: "Hide pinned agents" });
  expect(fold.getAttribute("aria-expanded")).toBe("true");
  expect(fold.getAttribute("aria-controls")).toBe("rail-pinned-agents");

  await user.click(fold);
  expect(document.getElementById("rail-pinned-agents")).toBeNull();
  expect(screen.getByRole("link", { name: "Agents New replies 2" }).getAttribute("href")).toBe(
    "/agents"
  );

  await user.click(screen.getByRole("button", { name: "Show pinned agents" }));
  expect(rowTexts()).toHaveLength(3);
});

test("a rail row unpins its agent", async () => {
  const user = userEvent.setup();
  const { putAgentState } = renderRail({ agentState: pins });

  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  await user.click(await screen.findByRole("button", { name: "Unpin Reviewer from the sidebar" }));

  await waitFor(() => expect(rowTexts()).toEqual(["Planner2", "Tester"]));
  expect(putAgentState.mock.calls.map(([session, input]) => [session, input])).toEqual([
    [REVIEWER, { pinned: false }],
  ]);
});

test("a move between pinned agents from the rail replaces the address, and one from another page pushes", async () => {
  const user = userEvent.setup();
  renderRail({ agentState: pins, entries: ["/", `/agents/${PLANNER}/live`] });

  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  await user.click(await screen.findByRole("link", { name: "Reviewer" }));
  expect(screen.getByTestId("address").textContent).toBe(`/agents/${REVIEWER}/live`);

  await user.click(screen.getByRole("button", { name: "Back" }));
  expect(screen.getByTestId("address").textContent).toBe("/");

  await user.click(screen.getByRole("link", { name: "Tester" }));
  expect(screen.getByTestId("address").textContent).toBe(`/agents/${TESTER}/live`);
  await user.click(screen.getByRole("button", { name: "Back" }));
  expect(screen.getByTestId("address").textContent).toBe("/");
});

test("the rail's Inbox link is marked while a read of its number is out, and loses the mark in the commit that draws the number", async () => {
  const unread = Promise.withResolvers<MyRepliesResponse>();
  spies.push(
    spyOn(api, "getAsksWaitingCount").mockResolvedValue({ count: 1 }),
    spyOn(api, "listMyReplies").mockReturnValue(unread.promise)
  );
  const commits = recordCommits<null>(drawnInbox);
  const { queryClient } = renderRail({ commits });

  await waitFor(() => expect(queryClient.isFetching()).toBe(1));
  expect(drawnInbox()).toBe("Inbox marked");

  const fromAnswer = commits.markAt(document, "answer");
  document.dispatchEvent(new Event("answer"));
  await act(async () => {
    unread.resolve({ as_of: "2026-09-14T12:00:00Z", limit: 1, offset: 0, rows: [], total: 2 });
    await unread.promise;
  });
  const drawn = fromAnswer()
    .map((commit) => commit.drawn)
    .filter((state) => state !== "Inbox marked");
  expect(drawn.length).toBeGreaterThan(0);
  expect(drawn).toEqual(drawn.map(() => "Inbox 3"));
});
