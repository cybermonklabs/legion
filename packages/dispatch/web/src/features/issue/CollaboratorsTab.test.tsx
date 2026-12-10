import { expect, spyOn, test } from "bun:test";
import type { LegionRole, LegionStepRole } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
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
    legion: null,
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

/** The tab on `collaborators`, with `agents` the registry's live sessions; `inMain` draws it in
 *  the shell's main content, as the app shell draws it. */
function renderTab(
  collaborators: IssueCollaborators,
  agents: readonly Agent[] = [],
  { inMain = false }: { inMain?: boolean } = {}
) {
  const read = spyOn(api, "getIssueCollaborators").mockResolvedValue(collaborators);
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([...agents]);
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
      listAgents.mockRestore();
    },
  };
}

/** Each row's own agent, in order: the name `Row` marks `data-collaborator`, never the one a
 *  "replaced by" line names inside the same row. */
function sessionsIn(container: HTMLElement): string[] {
  return [...container.querySelectorAll("[data-collaborator] [data-agent-name]")].map(
    (node) => node.getAttribute("data-agent-name") ?? ""
  );
}

// What the page makes of one answer in the order the server sends it (the contract's: the
// registry's agents by role in workflow order and then newest first, the rest newest first):
// Legion's agents split into a section per role, a replaced one naming its successor; then every
// other agent; then people with their reasons.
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
    // Each agent is the live link, with the registry's state: the tester runs, the rest do not.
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

// A collaborator's row is an `<li>` that carries no row marker: it is a row of its list by its
// element alone (`row-marker.ts`'s `ROW_SELECTOR`). A refetch that takes the row holding the focus
// away - a session the server no longer lists for the issue - is a loss the reader did not cause,
// so with the tab in the page's main content, as the shell draws it, the focus goes into no other
// row of the list and nothing scrolls: the reader's next key opens no conversation they did not
// pick.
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

// The grouping itself, without a DOM: each section holds the server's list in the order it sent
// it, and a role nobody worked has no section at all.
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

// A role the deployment defines is a Legion role too: its agents get a section of their own, after
// the six in the order of the default steps, each such role by name, which is the order the server lists them in.
// None is left among the other agents.
test("collaboratorSections puts a deployment role's agents in a Legion section after the six", async () => {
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

// A row whose Legion record names a name the daemon reserves, the sub-owner's or one an issue pod
// uses for itself, is held by no role of an issue (`isIssueRole`, the daemon's `claim.IsRole`): it
// is listed among the other agents rather than given a Legion section, while a role the deployment
// defines keeps its own section.
test("collaboratorSections lists a row of a name the daemon reserves among the other agents", async () => {
  const collaborators: IssueCollaborators = {
    agents: [
      legionAgent("checker", "checker", "2026-10-26T03:00:00Z"),
      legionAgent("sub-owner", "sub-owner", "2026-10-26T02:00:00Z"),
      legionAgent("launcher", "launcher", "2026-10-26T01:00:00Z"),
    ],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  };
  const sections = collaboratorSections(collaborators);
  expect(
    sections.legion.map(({ agents, role }) => [role, agents.map((agent) => agent.session_id)])
  ).toEqual([["checker", ["checker"]]]);
  expect(sections.others.map((agent) => agent.session_id)).toEqual(["sub-owner", "launcher"]);

  const tab = renderTab(collaborators);
  try {
    const others = await screen.findByRole("region", { name: "Other agents" });
    expect(sessionsIn(others)).toEqual(["sub-owner", "launcher"]);
    const legion = screen.getByRole("region", { name: "Legion agents" });
    expect(within(legion).queryByRole("region", { name: "sub-owner" })).toBeNull();
    expect(sessionsIn(within(legion).getByRole("region", { name: "checker" }))).toEqual([
      "checker",
    ]);
  } finally {
    tab.restore();
  }
});

// What the page does with a registry this build does not understand: a role it has no section
// for, and a start time no reader here parses. Both come from the Legion daemon through the
// listener, so neither is this app's to guarantee, and neither may lose a row.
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

  // The unknown role is listed rather than dropped, and the session whose start this build
  // cannot read keeps the place the server gave it.
  expect(sections.others.map((agent) => agent.session_id)).toEqual(["future-role"]);
  expect(
    sections.legion.map(({ agents, role }) => [role, agents.map((a) => a.session_id)])
  ).toEqual([["tester", ["early", "unreadable"]]]);
});
