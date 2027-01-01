import { expect, spyOn, test } from "bun:test";
import type { LegionRole, LegionStepRole } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { statesOf } from "../../__tests__/registry-states";
import { ApiError, api } from "../../api/client";
import { issueCollaboratorsQuery } from "../../api/queries";
import type { Agent, IssueCollaboratorAgent, IssueCollaborators } from "../../api/types";
import { CollaboratorsTab, collaboratorSections } from "./CollaboratorsTab";

function legionAgent(
  sessionId: string,
  role: LegionStepRole,
  startedAt: string,
  replacedBy: string | null = null
): IssueCollaboratorAgent {
  return {
    kind: "session",
    last_at: null,
    legion: {
      replaced_at: replacedBy === null ? null : "2026-10-26T05:00:00Z",
      replaced_by: replacedBy,
      role,
      role_token: `legion-p-core-1-${role}`,
      started_at: startedAt,
    },
    reasons: [],
    session_id: sessionId,
    title: `Legion ${role} · ${sessionId}`,
  };
}

function otherAgent(sessionId: string, lastAt: string | null): IssueCollaboratorAgent {
  return {
    kind: "session",
    last_at: lastAt,
    reasons: ["posted"],
    session_id: sessionId,
    title: sessionId,
  };
}

function live(sessionId: string): Agent {
  return {
    capabilities: ["steer"],
    dir: "/w",
    host: "host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title: sessionId,
  };
}

function renderTab(
  collaborators: IssueCollaborators,
  agents: readonly Agent[] = [],
  { inMain = false }: { inMain?: boolean } = {}
) {
  const read = spyOn(api, "getIssueCollaborators").mockResolvedValue(collaborators);
  const states = spyOn(api, "listAgentStates").mockImplementation(statesOf([...agents]));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tab = <CollaboratorsTab issueKey="CORE-1" />;
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>{inMain ? <main>{tab}</main> : tab}</QueryClientProvider>
    </MemoryRouter>
  );
  return {
    client,
    read,
    view,
    restore: () => {
      view.unmount();
      read.mockRestore();
      states.mockRestore();
    },
  };
}

function sessionsIn(container: HTMLElement): string[] {
  return [...container.querySelectorAll("[data-collaborator] [data-agent-name]")].map(
    (node) => node.getAttribute("data-agent-name") ?? ""
  );
}

test("the Collaborators tab splits Legion agents into role sections and keeps the server's order", async () => {
  const tab = renderTab(
    {
      agents: [
        legionAgent("planner", "planner", "2026-10-26T00:00:00Z"),
        legionAgent("tester", "tester", "2026-10-26T03:00:00Z"),
        legionAgent("new-reviewer", "reviewer", "2026-10-26T05:00:00Z"),
        legionAgent("old-reviewer", "reviewer", "2026-10-26T01:00:00Z", "new-reviewer"),
        otherAgent("newer", "2026-10-26T02:00:00Z"),
        otherAgent("older", "2026-10-26T01:00:00Z"),
        otherAgent("quiet", null),
      ],
      issue_key: "CORE-1",
      legion_registry: "ok",
      people: [
        { kind: "user", last_at: "2026-10-26T02:00:00Z", login: "bob", reasons: ["posted"] },
        { kind: "user", last_at: null, login: "alice", reasons: ["assignee", "claimed"] },
      ],
    },
    [live("tester")]
  );

  try {
    const legion = await screen.findByRole("region", { name: "Legion agents" });
    expect(
      within(legion)
        .getAllByRole("heading", { level: 3 })
        .map((heading) => heading.textContent)
    ).toEqual(["planner", "tester", "reviewer"]);
    expect(sessionsIn(legion)).toEqual(["planner", "tester", "new-reviewer", "old-reviewer"]);
    const replaced = legion.querySelector('[data-replaced-by="new-reviewer"]');
    expect(replaced?.textContent).toBe("replaced by Legion reviewer · new-reviewer");
    expect(replaced?.querySelector("a")?.getAttribute("href")).toBe("/agents/new-reviewer/live");
    expect(
      within(legion)
        .getByRole("link", { name: "Legion reviewer · old-reviewer" })
        .getAttribute("href")
    ).toBe("/agents/old-reviewer/live");
    await waitFor(() =>
      expect(
        legion.querySelector('[data-agent-name="tester"]')?.getAttribute("data-agent-state")
      ).toBe("running")
    );
    expect(
      legion
        .querySelector('[data-collaborator] [data-agent-name="old-reviewer"]')
        ?.getAttribute("data-agent-state")
    ).toBe("not-running");

    const others = screen.getByRole("region", { name: "Other agents" });
    expect(sessionsIn(others)).toEqual(["newer", "older", "quiet"]);

    const people = screen.getByRole("region", { name: "People" });
    expect(
      within(people)
        .getAllByRole("listitem")
        .map((row) => row.textContent)
    ).toEqual([expect.stringContaining("bobposted"), "aliceassignee, claimed"]);
    expect(within(people).queryByRole("link")).toBeNull();
    expect(screen.queryByText("No one has worked this issue yet.")).toBeNull();
  } finally {
    tab.restore();
  }
});

test("the Collaborators tab says when Legion's record could not be read, and when nobody worked the issue", async () => {
  const unavailable = renderTab({
    agents: [otherAgent("writer", "2026-10-26T01:00:00Z")],
    issue_key: "CORE-1",
    legion_registry: "unavailable",
    people: [],
  });
  try {
    await screen.findByText("Legion's record of this issue's agents could not be read.");
    expect(screen.queryByRole("region", { name: "Legion agents" })).toBeNull();
    expect(sessionsIn(screen.getByRole("region", { name: "Other agents" }))).toEqual(["writer"]);
  } finally {
    unavailable.restore();
  }

  const empty = renderTab({ agents: [], issue_key: "CORE-1", legion_registry: "ok", people: [] });
  try {
    await screen.findByText("No one has worked this issue yet.");
    expect(
      screen.queryByText("Legion's record of this issue's agents could not be read.")
    ).toBeNull();
    expect(empty.read).toHaveBeenCalledWith("CORE-1");
  } finally {
    empty.restore();
  }
});

test("a collaborator's row a refetch takes away from under the focus hands it to no other row", async () => {
  const agents = [
    otherAgent("newer", "2026-10-26T02:00:00Z"),
    otherAgent("older", "2026-10-26T01:00:00Z"),
    otherAgent("quiet", null),
  ];
  const collaborators: IssueCollaborators = {
    agents,
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  };
  const scrolls = spyOn(Element.prototype, "scrollIntoView");
  const tab = renderTab(collaborators, [], { inMain: true });
  try {
    const others = await screen.findByRole("region", { name: "Other agents" });
    const name = within(others).getByRole("link", { name: "older" });
    act(() => name.focus());

    tab.read.mockResolvedValue({
      ...collaborators,
      agents: agents.filter((agent) => agent.session_id !== "older"),
    });
    await act(async () => {
      await tab.client.refetchQueries();
    });
    await waitFor(() => expect(name).not.toBeInTheDocument());
    await afterFrameAndTasks();

    expect(sessionsIn(others)).toEqual(["newer", "quiet"]);
    const focused = document.activeElement;
    for (const row of within(others).getAllByRole("listitem")) {
      expect(row.contains(focused)).toBe(false);
    }
    expect(scrolls).not.toHaveBeenCalled();
  } finally {
    tab.restore();
    scrolls.mockRestore();
  }
});

test("a first read of the collaborators that fails says so, and Retry draws the list", async () => {
  const tab = renderTab({
    agents: [otherAgent("writer", "2026-10-26T01:00:00Z")],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  });
  try {
    await screen.findByRole("region", { name: "Other agents" });
    tab.read.mockRejectedValueOnce(new Error("the collaborators' read failed"));
    await act(async () => {
      await tab.client.resetQueries({ queryKey: issueCollaboratorsQuery("CORE-1").queryKey });
    });
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Couldn't load who worked this issue."
    );
    expect(screen.queryByRole("region", { name: "Other agents" })).toBeNull();

    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(sessionsIn(await screen.findByRole("region", { name: "Other agents" }))).toEqual([
      "writer",
    ]);
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    tab.restore();
  }
});

test("a later read of the collaborators that fails leaves the list and says so, and a refused one takes it", async () => {
  const failed = "Couldn't load who worked this issue.";
  const stale = "Could not refresh who worked this issue. Showing what was last loaded.";
  const held: IssueCollaborators = {
    agents: [otherAgent("writer", "2026-10-26T01:00:00Z")],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  };
  const tab = renderTab(held);
  const collaborators = issueCollaboratorsQuery("CORE-1").queryKey;
  const readAgain = () =>
    act(async () => {
      await tab.client.refetchQueries({ queryKey: collaborators });
    });
  try {
    const others = await screen.findByRole("region", { name: "Other agents" });
    tab.read.mockRejectedValue(new Error("the list changed during each of 3 readings"));
    await readAgain();
    expect(await screen.findByRole("alert")).toHaveTextContent(stale);
    expect(others).toBeInTheDocument();
    expect(sessionsIn(others)).toEqual(["writer"]);

    tab.read.mockResolvedValue(held);
    await readAgain();
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(others).toBeInTheDocument();

    tab.read.mockRejectedValue(
      new ApiError(403, { code: "FORBIDDEN", error: "You cannot see project CORE." })
    );
    await readAgain();
    expect(await screen.findByRole("alert")).toHaveTextContent(failed);
    expect(others).not.toBeInTheDocument();
  } finally {
    tab.restore();
  }
});

test("collaboratorSections groups the server's list into the three sections the tab draws", () => {
  const sections = collaboratorSections({
    agents: [
      legionAgent("new-planner", "planner", "2026-10-26T02:00:00Z"),
      legionAgent("old-planner", "planner", "2026-10-26T00:00:00Z", "new-planner"),
      legionAgent("tester", "tester", "2026-10-26T03:00:00Z"),
      otherAgent("loud", "2026-10-26T04:00:00Z"),
      otherAgent("quiet", null),
    ],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [{ kind: "user", last_at: null, login: "alice", reasons: ["assignee"] }],
  });

  expect(
    sections.legion.map(({ agents, role }) => [role, agents.map((agent) => agent.session_id)])
  ).toEqual([
    ["planner", ["new-planner", "old-planner"]],
    ["tester", ["tester"]],
  ]);
  expect(sections.others.map((agent) => agent.session_id)).toEqual(["loud", "quiet"]);
  expect(sections.people.map((person) => person.login)).toEqual(["alice"]);
});

test("collaboratorSections puts a plan role's agents in a Legion section after the six", async () => {
  const collaborators: IssueCollaborators = {
    agents: [
      legionAgent("checker", "checker", "2026-10-26T03:00:00Z"),
      legionAgent("merger", "merger", "2026-10-26T02:00:00Z"),
      legionAgent("archivist", "archivist", "2026-10-26T01:00:00Z"),
    ],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  };
  const sections = collaboratorSections(collaborators);
  expect(
    sections.legion.map(({ agents, role }) => [role, agents.map((agent) => agent.session_id)])
  ).toEqual([
    ["merger", ["merger"]],
    ["archivist", ["archivist"]],
    ["checker", ["checker"]],
  ]);
  expect(sections.others).toEqual([]);

  const tab = renderTab(collaborators);
  try {
    const legion = await screen.findByRole("region", { name: "Legion agents" });
    expect(sessionsIn(within(legion).getByRole("region", { name: "checker" }))).toEqual([
      "checker",
    ]);
    expect(screen.queryByRole("region", { name: "Other agents" })).toBeNull();
  } finally {
    tab.restore();
  }
});

test("collaboratorSections keeps an agent whose role or timestamps it cannot read", () => {
  const skewed = {
    ...legionAgent("future-role", "tester", "2026-10-26T00:00:00Z"),
    legion: {
      replaced_at: null,
      replaced_by: null,
      role: "Archivist" as LegionRole,
      role_token: "legion-archivist",
      started_at: "2026-10-26T00:00:00Z",
    },
  };
  const sections = collaboratorSections({
    agents: [
      skewed,
      legionAgent("early", "tester", "2026-10-26T01:00:00Z"),
      { ...legionAgent("unreadable", "tester", "yesterday"), last_at: null },
    ],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  });

  expect(sections.others.map((agent) => agent.session_id)).toEqual(["future-role"]);
  expect(
    sections.legion.map(({ agents, role }) => [role, agents.map((a) => a.session_id)])
  ).toEqual([["tester", ["early", "unreadable"]]]);
});
