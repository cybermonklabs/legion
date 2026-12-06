import { expect, jest, spyOn, test } from "bun:test";
import { environmentManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { Fragment, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { stateRow, statesOf } from "../../__tests__/agent-states";
import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import { queryRetry } from "../../api/query-client";
import type { Actor, Agent, AgentStateRow } from "../../api/types";
import { liveDotBg, offlineDotBorder, unknownDotBorder } from "../../theme/shell-classes";
import { AgentName, AskResolutionLine, askResolutionParts, useAgentText } from "./AgentName";
import {
  AGENT_REGISTRY_POLL_MS,
  type AgentRegistry,
  AgentRegistryPoller,
  agentRegistryPollMs,
  agentStatesQuery,
  useAgentRegistry,
  useAgentRows,
} from "./agent-registry";

/** One live session, as `GET /api/v1/agents` lists it. */
function listed(sessionId: string, title: string, lastSeen = Date.now() - 3 * 60_000): Agent {
  return {
    session_id: sessionId,
    state: "live",
    title,
    dir: "/w",
    host: "host",
    machine_id: "host",
    roles: [],
    capabilities: [],
    last_seen: lastSeen,
    open_asks: 0,
    last_activity: null,
  };
}

function newClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

/** The state of the page's one states read (a page of fewer than 101 names reads one chunk). */
function statesState(client: QueryClient) {
  return client.getQueryCache().find({ exact: false, queryKey: ["agent-states"] })?.state;
}

function renderWith(node: ReactNode, client = newClient()) {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>{node}</QueryClientProvider>
    </MemoryRouter>
  );
  return { client, view };
}

function agentNode(container: HTMLElement, sessionId: string): HTMLElement {
  const node = container.querySelector<HTMLElement>(`[data-agent-name="${sessionId}"]`);
  if (node === null) {
    throw new Error(`no AgentName for ${sessionId}`);
  }
  return node;
}

const LISTED_ID = "abcdef1234567890";

test("a session is named by its live title, else its stored title, else its short id", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <>
      <AgentName
        actor={{ id: LISTED_ID, kind: "session", origin: { session_title: "old title" } }}
      />
      <AgentName
        actor={{ id: "fedcba9876543210", kind: "session", origin: { session_title: "Stamped" } }}
      />
      <AgentName actor={{ id: "0123456789abcdef", kind: "session" }} />
      <AgentName sessionId="9999999999999999" storedTitle="Stored" />
      <AgentName sessionId="8888888888888888" storedTitle={undefined} />
    </>
  );
  try {
    await waitFor(() =>
      expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("running")
    );
    expect(agentNode(view.container, LISTED_ID).textContent).toBe("Planner");
    expect(agentNode(view.container, "fedcba9876543210").textContent).toBe("Stamped");
    expect(agentNode(view.container, "0123456789abcdef").textContent).toBe("session:01234567…");
    expect(agentNode(view.container, "9999999999999999").textContent).toBe("Stored");
    expect(agentNode(view.container, "8888888888888888").textContent).toBe("session:88888888…");
    // Many names on a page, one read of the registry.
    expect(agents).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a bare session id is named by its live title over the stored one", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(<AgentName sessionId={LISTED_ID} storedTitle="Stored" />);
  try {
    expect(await screen.findByRole("link", { name: "Planner" })).toBeDefined();
    expect(screen.queryByText("Stored")).toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

/** What a screen reader reads of `node`, in order: its text, an element with an `aria-label` as
 *  that name, and nothing marked `aria-hidden`. */
function spokenText(node: Node): string {
  if (node.nodeType === node.TEXT_NODE) return node.textContent ?? "";
  if (node.nodeType !== node.ELEMENT_NODE) return "";
  const element = node as Element;
  if (element.getAttribute("aria-hidden") === "true") return "";
  const label = element.getAttribute("aria-label");
  if (label !== null) return ` ${label} `;
  return Array.from(element.childNodes, spokenText).join("").replace(/\s+/g, " ").trim();
}

test("the owner and service attribution follow the name, outside its link, read once", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <>
      <AgentName actor={{ id: LISTED_ID, kind: "session", owner: "alice" }} />
      <AgentName
        actor={{
          id: "worker-session",
          kind: "session",
          origin: { session_title: "Implementer" },
          service: "system:serviceaccount:legion:legion-worker",
        }}
      />
    </>
  );
  try {
    // The link is named by the visible name; the attribution after it is text, so a screen
    // reader hears the byline as it reads, never the attribution twice.
    const owned = await screen.findByRole("link", { name: "Planner" });
    expect(owned.getAttribute("aria-label")).toBeNull();
    await waitFor(() =>
      expect(spokenText(agentNode(view.container, LISTED_ID))).toBe("Running Planner (for alice)")
    );
    expect(agentNode(view.container, LISTED_ID).textContent).toBe("Planner (for alice)");
    const service = screen.getByRole("link", { name: "Implementer" });
    expect(service.getAttribute("aria-label")).toBeNull();
    expect(spokenText(agentNode(view.container, "worker-session"))).toBe(
      "Not running Implementer (as legion/legion-worker)"
    );
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a name in the short form carries the full session id as its tooltip", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <>
      <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
      <AgentName actor={{ id: "0123456789abcdef", kind: "session" }} />
      <AgentName sessionId="01234567ffffffff" storedTitle={undefined} />
      <AgentName kind="static" sessionId="fedcba9876543210" storedTitle="Stored" />
    </>
  );
  try {
    await screen.findByRole("link", { name: "Planner" });
    expect(agentNode(view.container, LISTED_ID).getAttribute("title")).toBeNull();
    expect(agentNode(view.container, "fedcba9876543210").getAttribute("title")).toBeNull();
    // Two sessions minted in the same minute read alike; their tooltips tell them apart.
    for (const id of ["0123456789abcdef", "01234567ffffffff"]) {
      expect(agentNode(view.container, id).textContent).toBe("session:01234567…");
      expect(agentNode(view.container, id).getAttribute("title")).toBe(id);
    }
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a user or system actor is its id as plain text, with no link, state, or registry read", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const { client, view } = renderWith(
    <p>
      <AgentName actor={{ id: "alice", kind: "user" }} />
      {" / "}
      <AgentName actor={{ id: "architecture-importer", kind: "system" }} />
    </p>
  );
  try {
    await act(async () => {});
    expect(view.container.textContent).toBe("alice / architecture-importer");
    expect(view.container.querySelector("[data-agent-name]")).toBeNull();
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.queryByRole("img")).toBeNull();
    expect(agents).not.toHaveBeenCalled();
    expect(client.getQueryCache().findAll({ queryKey: ["agent-states"] })).toEqual([]);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("the control variant keeps the host control around a user or system actor's id", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const control = (name: ReactNode) => (
    <button aria-expanded={false} type="button">
      {name}
    </button>
  );
  const { view } = renderWith(
    <>
      <AgentName actor={{ id: "alice", kind: "user" }} control={control} kind="control" />
      <AgentName
        actor={{ id: "architecture-importer", kind: "system" }}
        className="host-class"
        control={control}
        kind="control"
      />
    </>
  );
  try {
    await act(async () => {});
    expect(screen.getByRole("button", { name: "alice" })).toBeDefined();
    const system = screen.getByRole("button", { name: "architecture-importer" });
    expect(system.parentElement?.className).toBe("host-class");
    expect(screen.queryByRole("link")).toBeNull();
    expect(view.container.querySelector("[data-agent-name]")).toBeNull();
    expect(agents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

function mark(container: HTMLElement, sessionId: string): HTMLElement {
  return within(agentNode(container, sessionId)).getByRole("img");
}

test("before any registry read lands, the state is unknown, never not running", async () => {
  const agents = spyOn(api, "listAgentStates").mockReturnValue(
    new Promise<AgentStateRow[]>(() => {})
  );
  const { view } = renderWith(
    <AgentName actor={{ id: LISTED_ID, kind: "session", origin: { session_title: "Stamped" } }} />
  );
  try {
    await act(async () => {});
    expect(agents).toHaveBeenCalledTimes(1);
    const node = agentNode(view.container, LISTED_ID);
    expect(node.getAttribute("data-agent-state")).toBe("unknown");
    expect(
      within(node).getByRole("img", { name: "Running state unknown" }).getAttribute("title")
    ).toBe("Running state unknown");
    expect(node.textContent).toBe("Stamped");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a registry read that fails before any success leaves the state unknown", async () => {
  const agents = spyOn(api, "listAgentStates").mockRejectedValue(new Error("down"));
  const { client, view } = renderWith(
    <AgentName actor={{ id: LISTED_ID, kind: "session", origin: { session_title: "Stamped" } }} />
  );
  try {
    await waitFor(() => expect(statesState(client)?.status).toBe("error"));
    expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("unknown");
    expect(mark(view.container, LISTED_ID).getAttribute("aria-label")).toBe(
      "Running state unknown"
    );
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

// A page draws an agent's name in many places. With the states read of that name failed, the
// first name costs one run of the dashboard's tries, and the names of it that mount after it read
// the failure that is there rather than ask again: the shell's poller asks it again on its own
// interval.
test("names that mount on a failed registry read cost one run of tries, not one each", async () => {
  const agents = spyOn(api, "listAgentStates").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "listener down" })
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  // The tries of one read: the request and the two retries `queryRetry` allows a 503.
  const oneRun = 3;
  const name = (key: string) => <AgentName actor={{ id: "s-1", kind: "session" }} key={key} />;
  const { view } = renderWith(name("first"), client);
  try {
    await waitFor(() => expect(statesState(client)?.status).toBe("error"));
    expect(agents).toHaveBeenCalledTimes(oneRun);

    // A name that asks starts the read as it mounts, inside the render's own `act`, so the read
    // stands idle after names that ask nothing.
    view.rerender(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          {["first", "second", "third"].map(name)}
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(statesState(client)?.fetchStatus).toBe("idle");
    expect(agents).toHaveBeenCalledTimes(oneRun);
    for (const node of view.container.querySelectorAll("[data-agent-name]")) {
      expect(node.getAttribute("data-agent-state")).toBe("unknown");
    }
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a listed session is running, an unlisted one not running, and a failed refresh unknown", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { client, view } = renderWith(
    <>
      <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
      <AgentName actor={{ id: "gone-session-0000", kind: "session" }} />
    </>
  );
  try {
    await waitFor(() =>
      expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("running")
    );
    const running = mark(view.container, LISTED_ID);
    expect(running.getAttribute("aria-label")).toBe("Running");
    // The states read gives a live session no seen time (`state-mark` rows below).
    expect(running.getAttribute("title")).toBe("Running");
    expect(running.className).toContain(liveDotBg);
    expect(running.className).not.toContain("border");

    const stopped = mark(view.container, "gone-session-0000");
    expect(agentNode(view.container, "gone-session-0000").getAttribute("data-agent-state")).toBe(
      "not-running"
    );
    expect(stopped.getAttribute("aria-label")).toBe("Not running");
    expect(stopped.className).toContain(offlineDotBorder);
    expect(stopped.className).toContain("border-solid");
    expect(stopped.className).not.toContain("bg-");

    // The next read fails: what the registry said before no longer holds, so neither session
    // reads as running or not running, and the cached title still names the agent.
    agents.mockRejectedValue(new Error("down"));
    await act(async () => {
      await client.refetchQueries({ queryKey: ["agent-states"] });
    });
    for (const id of [LISTED_ID, "gone-session-0000"]) {
      expect(agentNode(view.container, id).getAttribute("data-agent-state")).toBe("unknown");
      const unknown = mark(view.container, id);
      expect(unknown.getAttribute("aria-label")).toBe("Running state unknown");
      expect(unknown.className).toContain(unknownDotBorder);
      expect(unknown.className).toContain("border-dashed");
    }
    expect(agentNode(view.container, LISTED_ID).textContent).toBe("Planner");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("the name links to the session's live conversation, its id encoded", async () => {
  const id = "team/a b#1?";
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(id, "Odd one")])
  );
  const { view } = renderWith(
    <>
      <AgentName actor={{ id, kind: "session" }} />
      <p>
        Claimed by <AgentName actor={{ id, kind: "session" }} inline />
      </p>
    </>
  );
  try {
    const [standalone, inline] = await screen.findAllByRole("link", { name: "Odd one" });
    expect(standalone?.getAttribute("href")).toBe("/agents/team%2Fa%20b%231%3F/live");
    expect(standalone?.classList.contains("dispatch-inline-link")).toBe(false);
    expect(inline?.getAttribute("href")).toBe("/agents/team%2Fa%20b%231%3F/live");
    expect(inline?.classList.contains("dispatch-inline-link")).toBe(true);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("the control variant keeps the host control and puts the live link beside it", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <AgentName
      actor={{ id: LISTED_ID, kind: "session", owner: "alice" }}
      control={(name) => (
        <button aria-expanded={false} type="button">
          {name}
        </button>
      )}
      kind="control"
    />
  );
  try {
    const live = await screen.findByRole("link", {
      name: "Open live conversation with Planner (for alice)",
    });
    const host = screen.getByRole("button", { name: "Planner" });
    expect(host.contains(live)).toBe(false);
    expect(live.parentElement).toBe(host.parentElement);
    expect(live.getAttribute("href")).toBe(`/agents/${LISTED_ID}/live`);
    expect(live.classList.contains("dispatch-inline-link")).toBe(false);
    expect(live.textContent?.trim()).not.toBe("");
    expect(screen.getAllByRole("link")).toHaveLength(1);
    expect(agentNode(view.container, LISTED_ID).textContent).toContain("Planner (for alice)");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("the static variant shows the name and state with no link", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <AgentName actor={{ id: LISTED_ID, kind: "session" }} kind="static" />
  );
  try {
    await waitFor(() =>
      expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("running")
    );
    expect(agentNode(view.container, LISTED_ID).textContent).toBe("Planner");
    expect(screen.getByRole("img", { name: "Running" })).toBeDefined();
    expect(screen.queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a resolution names its actor through the component", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <p>
      <AskResolutionLine
        resolution={{
          actor: { id: LISTED_ID, kind: "session" },
          at: "2026-10-01T00:00:00Z",
          kind: "retracted",
          reason: "done",
        }}
      />
    </p>
  );
  try {
    const link = await screen.findByRole("link", { name: "Planner" });
    expect(link.classList.contains("dispatch-inline-link")).toBe(true);
    expect(view.container.textContent).toBe("Retracted by Planner");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a withdrawal names the closer once, the Legion daemon by its whole id", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const withdrawn = (actor: Actor) =>
    ({
      actor,
      at: "2026-10-25T00:00:00Z",
      kind: "withdrawn",
      reason: "Withdrawn by the close of CORE-1.",
    }) as const;
  const { view } = renderWith(
    <>
      <p data-testid="user">
        <AskResolutionLine resolution={withdrawn({ id: "alice", kind: "user" })} />
      </p>
      <p data-testid="daemon">
        <AskResolutionLine resolution={withdrawn({ id: "legion-daemon:CORE", kind: "session" })} />
      </p>
    </>
  );
  try {
    expect(screen.getByTestId("user").textContent).toBe("Withdrawn when alice closed the issue");
    await waitFor(() =>
      expect(agentNode(view.container, "legion-daemon:CORE").getAttribute("data-agent-state")).toBe(
        "not-running"
      )
    );
    expect(screen.getByTestId("daemon").textContent).toBe(
      "Withdrawn when legion-daemon:CORE closed the issue"
    );
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a resolution's description parts name who resolved it and leave the reason out", () => {
  // The reason is the resolver's own stored text: a builder adds it as a part the one reader
  // draws (`askResolvedParts`), never as words of the sentence.
  const actor: Actor = { id: LISTED_ID, kind: "session" };
  const at = "2026-10-25T00:00:00Z";
  expect(
    askResolutionParts({
      actor,
      at,
      kind: "withdrawn",
      reason: "Withdrawn by the close of CORE-1.",
    })
  ).toEqual(["Withdrawn when ", { actor }, " closed the issue"]);
  expect(askResolutionParts({ actor, at, kind: "retracted", reason: "Duplicate." })).toEqual([
    "Retracted by ",
    { actor },
    "",
  ]);
  expect(askResolutionParts({ actor, at, kind: "resolved", reason: "Done." })).toEqual([
    "Resolved by ",
    { actor },
    "",
  ]);
});

test("the text API names agents by the titles the client holds and fetches nothing", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const client = newClient();
  const emojiId = "fedcba0987654321";
  const flagId = "3456789abcdef012";
  const skinToneId = "456789abcdef0123";
  // What an earlier states read of the page answered for these sessions.
  client.setQueryData(
    agentStatesQuery([LISTED_ID, emojiId, flagId, skinToneId].map((id) => `session:${id}`))
      .queryKey,
    [
      listed(LISTED_ID, "Planner Bot"),
      listed(emojiId, "🚀 rocket planner"),
      listed(flagId, "🇫🇷 Paris ops"),
      listed(skinToneId, "👍🏽 Go team"),
    ].map(stateRow)
  );
  const owned: Actor = { id: LISTED_ID, kind: "session", owner: "alice" };
  function Texts(): ReactNode {
    const text = useAgentText();
    return (
      <ul>
        <li>{text.label(owned)}</li>
        <li>{text.initials(owned)}</li>
        <li>{text.initials({ id: emojiId, kind: "session" })}</li>
        <li>{text.initials({ id: flagId, kind: "session" })}</li>
        <li>{text.initials({ id: skinToneId, kind: "session" })}</li>
        <li>{text.sessionText("0123456789abcdef", undefined)}</li>
        <li>{text.sessionText(LISTED_ID, "Stored")}</li>
      </ul>
    );
  }
  const { view } = renderWith(<Texts />, client);
  try {
    await act(async () => {});
    expect(screen.getAllByRole("listitem").map((item) => item.textContent)).toEqual([
      "Planner Bot (for alice)",
      "PB",
      "🚀R",
      "🇫🇷P",
      "👍🏽G",
      "session:01234567…",
      "Planner Bot",
    ]);
    expect(agents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

// A session a page names only in text - a title, a dialog's sentence - is named in the page's
// states read with the names the page draws, so its text says its current title, as the full
// list's cache said it before.
test("a session named only through useAgentText gets its current title from a states read that names it", async () => {
  const textOnly = "0f0f0f0f0f0f0f0f";
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner"), listed(textOnly, "Renamed since")])
  );
  function Sentence(): ReactNode {
    return <p data-testid="sentence">{useAgentText().sessionText(textOnly, "Stamped")}</p>;
  }
  const { view } = renderWith(
    <>
      <AgentRegistryPoller />
      <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
      <Sentence />
    </>
  );
  try {
    expect(screen.getByTestId("sentence").textContent).toBe("Stamped");
    await waitFor(() => expect(screen.getByTestId("sentence").textContent).toBe("Renamed since"));
    expect(agents.mock.calls.some(([sessions]) => sessions.includes(textOnly))).toBe(true);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

/** A reader of every session, while mounted: the Agents page, a picker that is open. */
function FullListReader(): ReactNode {
  useAgentRows();
  return null;
}

// The state mark from either read (R6): a running session drawn from the states read shows no
// seen time, since its row carries none; drawn while a reader of every session reads the full
// list, it shows its seen time as before; an unresponsive one shows its seen time from either.
test("the state mark: running shows no seen time from a states read and its seen time from the full list; unresponsive shows it from either", async () => {
  const stalledId = "5a5a5a5a5a5a5a5a";
  const rows: Agent[] = [
    listed(LISTED_ID, "Planner"),
    { ...listed(stalledId, "Stalled", Date.now() - 20 * 60_000), state: "unresponsive" },
  ];
  const states = spyOn(api, "listAgentStates").mockImplementation(statesOf(rows));
  const full = spyOn(api, "listAgents").mockResolvedValue(rows);
  const names = (
    <>
      <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
      <AgentName actor={{ id: stalledId, kind: "session" }} />
    </>
  );
  const client = newClient();
  const { view } = renderWith(names, client);
  try {
    await waitFor(() =>
      expect(mark(view.container, LISTED_ID).getAttribute("title")).toBe("Running")
    );
    expect(mark(view.container, stalledId).getAttribute("title")).toStartWith(
      "Unresponsive · seen 20 minutes ago"
    );
    expect(full).not.toHaveBeenCalled();

    view.rerender(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          {names}
          <FullListReader />
        </QueryClientProvider>
      </MemoryRouter>
    );
    await waitFor(() =>
      expect(mark(view.container, LISTED_ID).getAttribute("title")).toBe(
        "Running · seen 3 minutes ago"
      )
    );
    expect(mark(view.container, stalledId).getAttribute("title")).toStartWith(
      "Unresponsive · seen 20 minutes ago"
    );
  } finally {
    view.unmount();
    states.mockRestore();
    full.mockRestore();
  }
});

// However many names mount, and whenever they mount (including long after the last read, past
// the query's 10 s staleTime), the shell's one poller is the only thing that refreshes a read the
// page already sends: one request of its chunk per 15 s per tab, and, while a reader of every
// session is open, one of the full list in its place.
test("names mounted at staggered times plus a full-list reader fetch each read at most once per 15 s", async () => {
  // The test preload imports TanStack before it registers happy-dom, so TanStack takes the run
  // for a server and schedules no refetch interval at all; this test is about that interval.
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  jest.useFakeTimers();
  const start = Date.now();
  jest.setSystemTime(start);
  const statesAt: number[] = [];
  const fullAt: number[] = [];
  const rows = [listed(LISTED_ID, "Planner"), listed("s-2", "Reviewer")];
  const answer = statesOf(rows);
  const states = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
    statesAt.push(Date.now() - start);
    return answer(sessions, roles);
  });
  const full = spyOn(api, "listAgents").mockImplementation(async () => {
    fullAt.push(Date.now() - start);
    return rows;
  });
  const client = newClient();
  // Mount offsets (ms) of the page's names, which a page draws in one commit, the same sessions
  // drawn again in other places later, and a reader of every session.
  const mounts: Array<{ at: number; node: ReactNode }> = [
    {
      at: 0,
      node: (
        <Fragment key="a">
          <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
          <AgentName actor={{ id: "s-2", kind: "session" }} />
        </Fragment>
      ),
    },
    { at: 7_000, node: <AgentName actor={{ id: LISTED_ID, kind: "session" }} key="c" /> },
    { at: 12_000, node: <AgentName actor={{ id: "s-2", kind: "session" }} key="d" /> },
    { at: 26_000, node: <AgentName key="e" kind="static" sessionId={LISTED_ID} storedTitle="" /> },
    { at: 38_000, node: <AgentName key="f" sessionId="s-2" storedTitle={undefined} /> },
    { at: 41_000, node: <FullListReader key="g" /> },
  ];
  const tree = (count: number) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryPoller />
        {mounts.slice(0, count).map((mount) => mount.node)}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(0));
  try {
    let elapsed = 0;
    // The clock moves in steps (`tick`), so each poll's answer lands moments after it is asked,
    // as a browser's would, and the poller's next poll is counted from it.
    for (const [index, mount] of mounts.entries()) {
      await tick(mount.at - elapsed);
      elapsed = mount.at;
      view.rerender(tree(index + 1));
      await act(async () => {});
    }
    await tick(75_000 - elapsed);

    // The poller kept refreshing the page's chunk until the reader of every session came, and no
    // two requests of either read were closer than one poll apart, however many names mounted in
    // between; no chunk was read once the full list was.
    expect(statesAt.length).toBeGreaterThanOrEqual(3);
    expect(fullAt.length).toBeGreaterThanOrEqual(3);
    for (const reads of [statesAt, fullAt]) {
      for (let index = 1; index < reads.length; index += 1) {
        expect((reads[index] ?? 0) - (reads[index - 1] ?? 0)).toBeGreaterThanOrEqual(
          AGENT_REGISTRY_POLL_MS
        );
      }
    }
    expect(statesAt.every((at) => at < 41_000)).toBe(true);

    // With nothing showing an agent, the poller stops.
    view.rerender(tree(0));
    const before = statesAt.length + fullAt.length;
    await act(async () => {
      jest.advanceTimersByTime(60_000);
    });
    expect(statesAt.length + fullAt.length).toBe(before);
  } finally {
    view.unmount();
    jest.useRealTimers();
    environmentManager.setIsServer(() => wasServer);
    states.mockRestore();
    full.mockRestore();
  }
});

// The production cadence is 15 s, and the browser suite's seam (`__dispatchAgentRegistryPollMs`,
// set before the page loads) is what moves it: unset, or set to nothing a timer can hold, the
// poller keeps 15 s; set, it polls at that cadence, never closer.
test("the poller keeps its 15 s cadence unless the browser suite set one of its own", async () => {
  expect(AGENT_REGISTRY_POLL_MS).toBe(15_000);
  window.__dispatchAgentRegistryPollMs = undefined;
  expect(agentRegistryPollMs()).toBe(15_000);
  for (const unusable of [0, -1, Number.NaN, Number.POSITIVE_INFINITY]) {
    window.__dispatchAgentRegistryPollMs = unusable;
    expect(agentRegistryPollMs()).toBe(15_000);
  }

  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  jest.useFakeTimers();
  const start = Date.now();
  jest.setSystemTime(start);
  window.__dispatchAgentRegistryPollMs = 1_000;
  const fetchedAt: number[] = [];
  const agents = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
    fetchedAt.push(Date.now() - start);
    return statesOf([listed(LISTED_ID, "Planner")])(sessions, roles);
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={newClient()}>
        <AgentRegistryPoller />
        <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await act(async () => {});
    for (let second = 0; second < 10; second += 1) {
      await act(async () => {
        jest.advanceTimersByTime(1_000);
      });
    }
    // A first load and a poll each second after it, none closer than the cadence set.
    expect(fetchedAt.length).toBeGreaterThanOrEqual(10);
    for (let index = 1; index < fetchedAt.length; index += 1) {
      expect((fetchedAt[index] ?? 0) - (fetchedAt[index - 1] ?? 0)).toBeGreaterThanOrEqual(1_000);
    }
  } finally {
    view.unmount();
    window.__dispatchAgentRegistryPollMs = undefined;
    jest.useRealTimers();
    environmentManager.setIsServer(() => wasServer);
    agents.mockRestore();
  }
});

/** The 503 Dispatch answers an agents read with while the Envoy listener refills its agent
 *  list. */
const REFILLING = new ApiError(503, {
  code: "ENVOY_REFILLING",
  error: "The agent list is refilling. Try again in a moment.",
});

/** The 503 Dispatch answers an agents read with while the Envoy listener does not answer. */
const UNREACHABLE = new ApiError(503, { error: "Envoy listener unreachable" });

/** Plain label for one client's agent registry state. */
function registryLabel(registry: AgentRegistry): string {
  if (registry.refilling) return "refilling";
  if (registry.isError) return "unreachable";
  if (registry.known) return "listed";
  return "no answer yet";
}

/** What one client's registry says of the read its session's state comes from, for a reader of
 *  the cases below. */
function RegistryReading({ name }: { name: string }): ReactNode {
  const registry = useAgentRegistry({ sessions: [LISTED_ID] });
  return <p data-testid={name}>{registryLabel(registry)}</p>;
}

/** One `RegistryReading` per name, all on `client`. */
function readings(client: QueryClient, names: readonly string[]): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        {names.map((name) => (
          <RegistryReading key={name} name={name} />
        ))}
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// INFRA-3135, round 29 (the architect's ruling of 2026-11-26 04:2xZ): the reason a failed agents
// read gave is kept in its own client, never in one value the module holds for every client. The
// query clears its own error while a later read is out, so a page that redraws in that window
// reads the kept reason - and two pages of the app, each with its own client, must never read
// each other's. Here the second client's read failed as unreachable and the first's as refilling
// after it: with one value for both, the second would call its own failure a refilling list.
test("the reason a failed agent list gave is its own client's", async () => {
  const listAgentStates = spyOn(api, "listAgentStates");
  const first = newClient();
  const second = newClient();
  try {
    listAgentStates.mockRejectedValue(UNREACHABLE);
    render(
      <MemoryRouter>
        <QueryClientProvider client={first}>
          <RegistryReading name="first" />
        </QueryClientProvider>
        <QueryClientProvider client={second}>
          <RegistryReading name="second" />
        </QueryClientProvider>
      </MemoryRouter>
    );
    await waitFor(() => expect(screen.getByTestId("second").textContent).toBe("unreachable"));
    // The first client's own list then fails as a refilling one.
    listAgentStates.mockRejectedValue(REFILLING);
    await act(async () => {
      await first.refetchQueries({ queryKey: ["agent-states"] });
    });
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("refilling"));
    // The second client reads again, and while that read is out its query holds no error of its
    // own: what it says is its own list's failure, which was never a refilling one.
    listAgentStates.mockReturnValue(new Promise(() => undefined));
    act(() => {
      void second.refetchQueries({ queryKey: ["agent-states"] });
    });
    await waitFor(() => expect(screen.getByTestId("second").textContent).toBe("unreachable"));
  } finally {
    listAgentStates.mockRestore();
    first.clear();
    second.clear();
  }
});

// INFRA-3135, the tester's browser row at 6bc4f99c (`e2e/table-controls.e2e.ts`: the List "still
// says the list is refilling while a poll is out five minutes on"), by the architect's rule that
// the reason stands, whatever time passes, until a read naming the session succeeds. A read that
// has only ever failed clears its own error while each later read is out; a reason kept where the
// query client collects it on its own clock - an entry no view observes goes five minutes after
// it was made - left a view that drew in that window, five minutes on, naming the listener
// unreachable. The test preload makes TanStack take the run for a server, whose cache collects
// nothing, so this case runs as a browser does, on the fake clock.
test("a list that has only failed as refilling still says so while a read is out five minutes on", async () => {
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  jest.useFakeTimers();
  const listAgentStates = spyOn(api, "listAgentStates").mockRejectedValue(REFILLING);
  const client = newClient();
  const view = render(readings(client, ["first"]));
  try {
    await tick(1);
    expect(screen.getByTestId("first").textContent).toBe("refilling");
    // A later read goes out and is not answered: the list's query holds no error of its own now.
    listAgentStates.mockReturnValue(new Promise<AgentStateRow[]>(() => undefined));
    act(() => {
      void client.refetchQueries({ queryKey: ["agent-states"] });
    });
    await tick(1);
    expect(statesState(client)?.status).toBe("pending");
    expect(statesState(client)?.error).toBeNull();
    expect(screen.getByTestId("first").textContent).toBe("refilling");
    // Five minutes and more pass with that read still out. The first view draws again and a
    // second mounts beside it: each names the list refilling, not the listener unreachable.
    await jump(5 * 60_000 + 1_000);
    view.rerender(readings(client, ["first", "second"]));
    await tick(1);
    expect(statesState(client)?.fetchStatus).toBe("fetching");
    expect(screen.getByTestId("first").textContent).toBe("refilling");
    expect(screen.getByTestId("second").textContent).toBe("refilling");
  } finally {
    view.unmount();
    client.clear();
    realClock();
    environmentManager.setIsServer(() => wasServer);
    listAgentStates.mockRestore();
  }
});

// A read that succeeds ends the reason the failures before it gave: a later failure for another
// reason is said as that reason, by a view that draws while it stands and by one that mounts while
// a read after it is out.
test("once a read of the list succeeds, a later failure names its own reason, not refilling", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockRejectedValue(REFILLING);
  const client = newClient();
  const view = render(readings(client, ["first"]));
  try {
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("refilling"));
    listAgentStates.mockImplementation(statesOf([listed(LISTED_ID, "Planner")]));
    await act(async () => {
      await client.refetchQueries({ queryKey: ["agent-states"] });
    });
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("listed"));
    listAgentStates.mockRejectedValue(UNREACHABLE);
    await act(async () => {
      await client.refetchQueries({ queryKey: ["agent-states"] });
    });
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("unreachable"));
    // A read after that failure goes out and is not answered, and a second view mounts meanwhile.
    listAgentStates.mockReturnValue(new Promise<AgentStateRow[]>(() => undefined));
    act(() => {
      void client.refetchQueries({ queryKey: ["agent-states"] });
    });
    view.rerender(readings(client, ["first", "second"]));
    await waitFor(() => expect(screen.getByTestId("second").textContent).toBe("unreachable"));
    expect(statesState(client)?.fetchStatus).toBe("fetching");
    expect(screen.getByTestId("first").textContent).toBe("unreachable");
  } finally {
    view.unmount();
    client.clear();
    listAgentStates.mockRestore();
  }
});

// The reason kept is the latest failure of the read a view's states come from, whichever views
// were mounted when it came. While a reader of every session is open, the shell's poller reads the
// full list and every state comes from it; a registry view that mounts while a later read of it is
// out names the failure that read followed, never the one the last registry view saw.
test("a registry view that mounts while a read is out names the latest failure, which no registry view saw", async () => {
  const listAgents = spyOn(api, "listAgents").mockRejectedValue(UNREACHABLE);
  const client = newClient();
  const page = (views: readonly string[]) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryPoller />
        <FullListReader />
        {views.map((name) => (
          <RegistryReading key={name} name={name} />
        ))}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page(["first"]));
  try {
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("unreachable"));
    // The registry view goes, the poller and the session list stay, and the list fails again, as
    // refilling this time, with no registry view to see it.
    view.rerender(page([]));
    listAgents.mockRejectedValue(REFILLING);
    await act(async () => {
      await client.refetchQueries({ exact: true, queryKey: ["agents"] });
    });
    expect(client.getQueryState(["agents"])?.error).toBe(REFILLING);
    // A later read goes out and is not answered, and a registry view mounts meanwhile.
    listAgents.mockReturnValue(new Promise<Agent[]>(() => undefined));
    act(() => {
      void client.refetchQueries({ exact: true, queryKey: ["agents"] });
    });
    view.rerender(page(["second"]));
    await waitFor(() => expect(client.getQueryState(["agents"])?.fetchStatus).toBe("fetching"));
    expect(client.getQueryState(["agents"])?.error).toBeNull();
    expect(screen.getByTestId("second").textContent).toBe("refilling");
  } finally {
    view.unmount();
    client.clear();
    listAgents.mockRestore();
  }
});
