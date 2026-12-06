import { expect, spyOn, test } from "bun:test";
import type { IssueCollaboratorAgent } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { pickNamed } from "../../__tests__/list-picks";
import { issueCollaborators, plannerAgent } from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import type { Agent } from "../../api/types";
import { agentsQuery } from "../refs/agent-registry";
import { type AgentChoiceWords, AgentRecipientList, type ChosenAgent } from "./AgentRecipientList";

test("opening reads the registry again and keeps an unlisted pick under its last title", async () => {
  const planner = plannerAgent();
  const builder = plannerAgent({ session_id: "builder-session", title: "Builder" });
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([planner]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const user = userEvent.setup();

  function Host() {
    const [selected, setSelected] = useState([planner.session_id]);
    return (
      <AgentRecipientList label="Agents to notify" onChange={setSelected} selected={selected} />
    );
  }

  const view = render(
    <QueryClientProvider client={queryClient}>
      <Host />
    </QueryClientProvider>
  );
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Agents to notify") });
    await user.click(trigger);
    await screen.findByRole("option", { name: "Planner", selected: true });
    // The default form, the compose dialog's, draws no single choice's mark (`data-agent-choice`).
    expect(document.querySelector("[data-agent-choice]")).toBeNull();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox")).toBeNull();

    listAgents.mockResolvedValue([builder]);
    await user.click(trigger);
    const list = within(screen.getByRole("listbox", { name: "Agents to notify options" }));
    const live = await list.findByRole("option", { name: "Builder", selected: false });
    const unlisted = list.getByRole("option", { name: "Planner", selected: true });
    expect(list.getAllByRole("option")).toEqual([live, unlisted]);
    await user.type(screen.getByRole("combobox", { name: "Search agents" }), "Planner");
    expect(list.getAllByRole("option")).toEqual([unlisted]);
    await user.click(unlisted);
    expect(list.queryByRole("option")).toBeNull();
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

// --- The single choice New thread turns on (dispatch://INFRA-6935, spec R4) -----------------------

const WORDS: AgentChoiceWords = {
  choose: "Choose an agent",
  failed: "Could not load the agents. The list tries again every 15 seconds.",
  label: "Agent",
  loading: "Loading agents…",
  none: "No agent is connected.",
  noMatch: (words) => `No agent's name holds ${words}.`,
  search: "Filter agents",
  states: { "not-running": "Not running", running: "Running", unresponsive: "Unresponsive" },
};

/** The issue's route holder, its claim holder (who holds a role), a session that wrote in it, and
 *  three agents of other issues, listed newest first, which is no order of their names. */
const ROUTE = plannerAgent({ last_seen: 1_000, roles: [], session_id: "route", title: "Route" });
const CLAIM = plannerAgent({
  last_seen: 6_000,
  roles: ["legion-acme-acme-1-architect"],
  session_id: "claim",
  title: "Claim",
});
const AUTHOR = plannerAgent({ last_seen: 2_000, roles: [], session_id: "author", title: "Zed" });
const ALPHA = plannerAgent({
  last_seen: 3_000,
  roles: ["role-a"],
  session_id: "a",
  title: "Alpha",
});
const BRAVO = plannerAgent({ last_seen: 5_000, roles: [], session_id: "b", title: "Bravo" });
const CHARLIE = plannerAgent({ last_seen: 4_000, roles: [], session_id: "c", title: "charlie" });
const REGISTRY: readonly Agent[] = [CLAIM, BRAVO, CHARLIE, ALPHA, AUTHOR, ROUTE];

/** The issue's agents as its collaborators record them: the session that wrote in it, and its
 *  reviewer role, which no live session holds. */
const COLLABORATORS: readonly IssueCollaboratorAgent[] = [
  {
    kind: "session",
    last_at: "2026-11-26T11:30:00Z",
    legion: null,
    reasons: ["posted"],
    session_id: AUTHOR.session_id,
    title: AUTHOR.title,
  },
  {
    kind: "session",
    last_at: null,
    legion: {
      replaced_at: null,
      replaced_by: null,
      role: "reviewer",
      role_token: "legion-acme-acme-1-reviewer",
      started_at: "2026-11-26T11:00:00Z",
    },
    reasons: ["claimed"],
    session_id: "old-reviewer",
    title: "Old reviewer",
  },
];

/** The order spec R4 asks: the issue's own agents, then every other agent by name, each once. */
const ORDER = [
  "session:route",
  "role:legion-acme-acme-1-architect",
  "session:author",
  "role:legion-acme-acme-1-reviewer",
  "role:role-a",
  "session:b",
  "session:c",
];

/** The single choice over `REGISTRY` on ACME-1, with a box after it, as New thread draws it. */
function drawChoice(
  registry: readonly Agent[] = REGISTRY,
  failed = false,
  own: readonly IssueCollaboratorAgent[] = COLLABORATORS
) {
  const listAgents = spyOn(api, "listAgents");
  if (failed) listAgents.mockRejectedValue(new Error("registry unavailable"));
  else listAgents.mockResolvedValue([...registry]);
  const collaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue(
    issueCollaborators({ agents: [...own], issue_key: "ACME-1" })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const picks: ChosenAgent[] = [];

  function Host() {
    const [chosen, setChosen] = useState<ChosenAgent>();
    return (
      <>
        <AgentRecipientList
          choice={{
            chosen,
            opened: true,
            issue: {
              claim: {
                actor: { id: CLAIM.session_id, kind: "session" },
                at: "2026-11-26T10:00:00Z",
              },
              key: "ACME-1",
              route_holder: ROUTE.session_id,
            },
            onChoose: (next) => {
              picks.push(next);
              setChosen(next);
            },
            words: WORDS,
          }}
        />
        <textarea aria-label="Message" />
      </>
    );
  }

  const view = render(
    <QueryClientProvider client={queryClient}>
      <Host />
    </QueryClientProvider>
  );
  return {
    listAgents,
    picks,
    queryClient,
    done(): void {
      view.unmount();
      listAgents.mockRestore();
      collaborators.mockRestore();
    },
  };
}

const filter = () => screen.getByRole<HTMLInputElement>("combobox", { name: WORDS.search });
const trigger = () => screen.getByRole("button", { name: new RegExp(`^${WORDS.label} `) });
const options = () => {
  const list = screen.queryByRole("listbox", { name: `${WORDS.label} options` });
  return list === null ? [] : within(list).queryAllByRole("option");
};
/** Each option's address, which its id ends with (`MultiSelect`'s `optionId`). */
const targetOf = (option: Element) =>
  decodeURIComponent(option.id.slice(option.id.lastIndexOf("-option-") + "-option-".length));
const targets = () => options().map(targetOf);
const selected = () =>
  options()
    .filter((one) => one.getAttribute("aria-selected") === "true")
    .map(targetOf);

test("the single choice is a trigger reading its words under its label, whose list stands open with the caret in its filter, the shared search box, over one option per agent: the issue's own agents first, then every other agent by name", async () => {
  const drawn = drawChoice();
  try {
    await waitFor(() => expect(targets()).toEqual(ORDER));
    expect(trigger()).toHaveAccessibleName("Agent Choose an agent");
    // Its words start at its left, its chevron (the last mark) at its right end.
    const words = within(trigger()).getByText(WORDS.choose);
    expect(words).toHaveClass("text-start", "grow");
    expect(words.nextElementSibling?.tagName.toLowerCase()).toBe("svg");
    expect(trigger()).toHaveAttribute("aria-expanded", "true");
    expect(filter()).toHaveAttribute("data-control", "search-box");
    expect(filter()).toHaveAttribute("type", "search");
    expect(filter()).toHaveFocus();
    // The single choice's own mark, once, round its trigger: the default form draws none.
    expect(document.querySelectorAll("[data-agent-choice]")).toHaveLength(1);
    expect(trigger().closest("[data-agent-choice]")).not.toBeNull();
    // A role's holder is one option, by its role: the `@` picker's session option of it is not a
    // second one.
    expect(targets()).not.toContain("session:claim");
    expect(options().every((one) => one.getAttribute("aria-selected") === "false")).toBe(true);
    expect(options()[3]).toHaveAccessibleName("Old reviewer, Not running");
    expect(options()[0]).toHaveAccessibleName("Route, Running");
  } finally {
    drawn.done();
  }
});

test("the registry read again with new last_seen times moves no row, and keeps the marked row marked", async () => {
  const drawn = drawChoice();
  const user = userEvent.setup();
  try {
    await waitFor(() => expect(targets()).toEqual(ORDER));
    await user.keyboard("{ArrowDown}{ArrowDown}");
    const marked = filter().getAttribute("aria-activedescendant");
    expect(marked).not.toBeNull();
    drawn.listAgents.mockResolvedValue(
      REGISTRY.map((agent, index) => ({ ...agent, last_seen: 100_000 - index * 7_000 }))
    );
    await act(async () => {
      await drawn.queryClient.refetchQueries({ queryKey: agentsQuery().queryKey });
    });
    expect(drawn.listAgents).toHaveBeenCalledTimes(2);
    expect(targets()).toEqual(ORDER);
    expect(filter().getAttribute("aria-activedescendant")).toBe(marked);
  } finally {
    drawn.done();
  }
});

test("from the filter ArrowDown walks the options and Enter chooses; a press on an option chooses it; a choice shuts the list and names the agent on the trigger; the chosen option alone is selected and carries its mark", async () => {
  const drawn = drawChoice();
  const user = userEvent.setup();
  try {
    await waitFor(() => expect(targets()).toEqual(ORDER));
    await user.keyboard("{ArrowDown}{ArrowDown}{Enter}");
    expect(drawn.picks).toEqual([{ name: "Zed", target: "session:author" }]);
    expect(options(), "the choice left the list open").toEqual([]);
    expect(trigger()).toHaveAccessibleName("Agent Zed");
    await user.click(trigger());
    expect(selected()).toEqual(["session:author"]);
    expect(options()[2]?.textContent).toContain("✓");
    await user.click(options()[5] as HTMLElement);
    expect(drawn.picks.at(-1)).toEqual({ name: "Bravo", target: "session:b" });
    expect(trigger()).toHaveAccessibleName("Agent Bravo");
    await user.click(trigger());
    expect(selected()).toEqual(["session:b"]);
    expect(options()[2]?.textContent).not.toContain("✓");
  } finally {
    drawn.done();
  }
});

test("a single choice keeps its latest live label after removal despite an older collaborator title, without changing the pick", async () => {
  const drawn = drawChoice();
  const user = userEvent.setup();
  try {
    await waitFor(() => expect(targets()).toEqual(ORDER));
    await user.click(screen.getByRole("option", { name: "Zed, Running" }));
    drawn.listAgents.mockResolvedValue(
      REGISTRY.map((agent) =>
        agent === AUTHOR ? { ...agent, title: "Renamed writer" } : agent
      )
    );
    await act(async () => {
      await drawn.queryClient.refetchQueries({ queryKey: agentsQuery().queryKey });
    });
    expect(trigger()).toHaveAccessibleName("Agent Renamed writer");
    drawn.listAgents.mockResolvedValue(REGISTRY.filter((agent) => agent !== AUTHOR));
    await act(async () => {
      await drawn.queryClient.refetchQueries({ queryKey: agentsQuery().queryKey });
    });
    expect(trigger()).toHaveAccessibleName("Agent Renamed writer");
    expect(drawn.picks).toEqual([{ name: "Zed", target: "session:author" }]);
    await user.click(trigger());
    expect(
      screen.getByRole("option", { name: "Renamed writer, Not running", selected: true })
    ).toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "Route, Running" }));
    expect(trigger()).toHaveAccessibleName("Agent Route");
    expect(drawn.picks).toEqual([
      { name: "Zed", target: "session:author" },
      { name: "Route", target: "session:route" },
    ]);
    expect(drawn.listAgents).toHaveBeenCalledTimes(3);
  } finally {
    drawn.done();
  }
});

test("one Tab from the filter reaches what follows the single choice", async () => {
  const drawn = drawChoice();
  const user = userEvent.setup();
  try {
    await waitFor(() => expect(targets()).toEqual(ORDER));
    expect(filter()).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("textbox", { name: "Message" })).toHaveFocus();
  } finally {
    drawn.done();
  }
});

/** The single choice on ACME-1 with an empty registry, and the issue's agents as the server
 *  answers them where the Legion registry did not answer (`legion_registry: "unavailable"`): each
 *  session with no role recorded. The session `claim` holds its claim, titled in the claim. */
function drawUnlisted(collaborators: readonly IssueCollaboratorAgent[]) {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const read = spyOn(api, "getIssueCollaborators").mockResolvedValue({
    ...issueCollaborators({ agents: [...collaborators], issue_key: "ACME-1" }),
    legion_registry: "unavailable",
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <AgentRecipientList
        choice={{
          chosen: undefined,
          opened: true,
          issue: {
            claim: {
              actor: {
                id: "claim",
                kind: "session",
                origin: { session_title: "Legion architect · ACME-1" },
              },
              at: "2026-11-26T10:00:00Z",
            },
            key: "ACME-1",
            route_holder: null,
          },
          onChoose: () => {},
          words: WORDS,
        }}
      />
    </QueryClientProvider>
  );
  return {
    done(): void {
      view.unmount();
      listAgents.mockRestore();
      read.mockRestore();
    },
  };
}

test("with no agent in the registry the issue still offers its own agents, not running: its claim's holder, then each session that wrote in it, each by its session", async () => {
  const drawn = drawUnlisted([
    {
      kind: "session",
      last_at: "2026-11-26T10:00:00Z",
      legion: null,
      reasons: ["claimed"],
      session_id: "claim",
      title: "Legion architect · ACME-1",
    },
    {
      kind: "session",
      last_at: "2026-11-26T11:30:00Z",
      legion: null,
      reasons: ["posted"],
      session_id: "writer",
      title: "Writer",
    },
  ]);
  try {
    await waitFor(() => expect(targets()).toEqual(["session:claim", "session:writer"]));
    expect(options()[0]).toHaveAccessibleName("Legion architect · ACME-1, Not running");
    expect(options()[1]).toHaveAccessibleName("Writer, Not running");
    expect(screen.queryByText(WORDS.none)).toBeNull();
  } finally {
    drawn.done();
  }
});

test("the list says no agent is connected only where the issue offers none of its own either", async () => {
  const drawn = drawUnlisted([]);
  try {
    // The claim's holder is named by its claim alone, so it is the one row left, and the list
    // does not say that no agent is connected.
    await waitFor(() => expect(targets()).toEqual(["session:claim"]));
    expect(screen.queryByText(WORDS.none)).toBeNull();
  } finally {
    drawn.done();
  }
  const none = spyOn(api, "listAgents").mockResolvedValue([]);
  const read = spyOn(api, "getIssueCollaborators").mockResolvedValue(
    issueCollaborators({ agents: [], issue_key: "ACME-2" })
  );
  const view = render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <AgentRecipientList
        choice={{
          chosen: undefined,
          opened: true,
          issue: { claim: null, key: "ACME-2", route_holder: null },
          onChoose: () => {},
          words: WORDS,
        }}
      />
    </QueryClientProvider>
  );
  try {
    expect(await screen.findByText(WORDS.none)).toBeInTheDocument();
    expect(targets()).toEqual([]);
  } finally {
    view.unmount();
    none.mockRestore();
    read.mockRestore();
  }
});

test("searching a chooser's issue key preserves the full accessible name and picked session address", async () => {
  const name = "Legion architect · ACME-1196";
  const drawn = drawChoice(
    REGISTRY.map((agent) =>
      agent.session_id === ROUTE.session_id ? { ...agent, title: name } : agent
    )
  );
  const user = userEvent.setup();
  try {
    const option = await screen.findByRole("option", { name: `${name}, Running` });
    await user.type(filter(), "ACME-1196");
    expect(options()).toEqual([option]);
    await user.click(option);
    expect(drawn.picks).toEqual([{ name, target: "session:route" }]);
    expect(trigger()).toHaveAccessibleName(`Agent ${name}`);
  } finally {
    drawn.done();
  }
});

for (const failedFirst of [true, false]) {
  test(`a ${failedFirst ? "first" : "refresh"} registry failure announces the error and retains available choices`, async () => {
    const own: readonly IssueCollaboratorAgent[] = [
      ...COLLABORATORS,
      ...Array.from({ length: 12 }, (_, index) => ({
        kind: "session" as const,
        last_at: null,
        legion: null,
        reasons: ["posted" as const],
        session_id: `own-${index}`,
        title: `Legion architect · ACME-${index + 10}`,
      })),
    ];
    const drawn = drawChoice(REGISTRY, failedFirst, failedFirst ? own : COLLABORATORS);
    try {
      if (!failedFirst) {
        await waitFor(() => expect(targets()).toEqual(ORDER));
        drawn.listAgents.mockRejectedValue(new Error("registry unavailable"));
        await act(async () => {
          await drawn.queryClient.refetchQueries({ queryKey: agentsQuery().queryKey });
        });
      }
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent(WORDS.failed);
      expect(filter()).toHaveAccessibleDescription(WORDS.failed);
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
      await waitFor(() =>
        expect(options().length).toBeGreaterThanOrEqual(
          failedFirst ? own.length : COLLABORATORS.length
        )
      );
      if (!failedFirst) expect(targets()).toEqual(ORDER);
    } finally {
      drawn.done();
    }
  });
}
