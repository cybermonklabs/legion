import { expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { Fragment, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { serveListViews } from "../../__tests__/live-socket-harness";
import { answerRegistry, seedChunk, serveRegistry } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import type { Actor, Agent } from "../../api/types";
import { liveDotBg, offlineDotBorder, unknownDotBorder } from "../../theme/shell-classes";
import { AgentName, AskResolutionLine, askResolutionParts, useAgentText } from "./AgentName";
import { AgentRegistryViews, namesValues, useAgentRegistry, useAgentRows } from "./agent-registry";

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
  return client
    .getQueryCache()
    .findAll({ queryKey: ["agent-states"] })
    .find((query) => Array.isArray(query.queryKey[1]))?.state;
}

function renderWith(node: ReactNode, client = newClient()) {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryViews />
        {node}
      </QueryClientProvider>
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
  const { listAgentStates: agents } = answerRegistry([listed(LISTED_ID, "Planner")]);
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
    // Many names share one scoped view and send no route read.
    expect(serveListViews().agents.subscribes()).toHaveLength(1);
    expect(agents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a bare session id is named by its live title over the stored one", async () => {
  const { listAgentStates: agents } = answerRegistry([listed(LISTED_ID, "Planner")]);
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
  const { listAgentStates: agents } = answerRegistry([listed(LISTED_ID, "Planner")]);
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
  const { listAgentStates: agents } = answerRegistry([listed(LISTED_ID, "Planner")]);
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
  const { listAgentStates: agents } = answerRegistry([]);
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
  const { listAgentStates: agents } = answerRegistry([]);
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
  const views = serveRegistry([]);
  views.agents.hold();
  const agents = spyOn(api, "listAgentStates");
  const { view } = renderWith(
    <AgentName actor={{ id: LISTED_ID, kind: "session", origin: { session_title: "Stamped" } }} />
  );
  try {
    await act(async () => {});
    expect(views.agents.subscribes()).toHaveLength(1);
    expect(agents).not.toHaveBeenCalled();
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
  const { listAgentStates: agents } = answerRegistry(new Error("down"));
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

// Late names read the failure already held for their chunk rather than subscribe or read again.
test("names mounting on a failed registry view share its answer and send no route request", async () => {
  const { listAgentStates: agents, views } = answerRegistry(new Error("listener down"));
  const client = newClient();
  const name = (key: string) => <AgentName actor={{ id: "s-1", kind: "session" }} key={key} />;
  const { view } = renderWith(name("first"), client);
  try {
    await waitFor(() => expect(statesState(client)?.status).toBe("error"));
    expect(views.agents.subscribes()).toHaveLength(1);
    expect(agents).not.toHaveBeenCalled();

    // A name that asks starts the read as it mounts, inside the render's own `act`, so the read
    // stands idle after names that ask nothing.
    view.rerender(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <AgentRegistryViews />
          {["first", "second", "third"].map(name)}
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(statesState(client)?.fetchStatus).toBe("idle");
    expect(views.agents.subscribes()).toHaveLength(1);
    expect(agents).not.toHaveBeenCalled();
    expect(
      [...view.container.querySelectorAll("[data-agent-name]")].map((node) =>
        node.getAttribute("data-agent-state")
      )
    ).toEqual(["unknown", "unknown", "unknown"]);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a listed session is running, an unlisted one not running, and a failed refresh unknown", async () => {
  const { listAgentStates: agents, views } = answerRegistry([listed(LISTED_ID, "Planner")]);
  const { view } = renderWith(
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
    views.agents.listener("unreachable");
    await views.agents.send();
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
  const { listAgentStates: agents } = answerRegistry([listed(id, "Odd one")]);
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
  const { listAgentStates: agents } = answerRegistry([listed(LISTED_ID, "Planner")]);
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
  const { listAgentStates: agents } = answerRegistry([listed(LISTED_ID, "Planner")]);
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
  const { listAgentStates: agents } = answerRegistry([listed(LISTED_ID, "Planner")]);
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
  const { listAgentStates: agents } = answerRegistry([]);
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
  const agents = spyOn(api, "listAgentStates");
  const client = newClient();
  const emojiId = "fedcba0987654321";
  const flagId = "3456789abcdef012";
  const skinToneId = "456789abcdef0123";
  // What an earlier states read of the page answered for these sessions.
  seedChunk(client, namesValues({ sessions: [LISTED_ID, emojiId, flagId, skinToneId] }), [
    listed(LISTED_ID, "Planner Bot"),
    listed(emojiId, "🚀 rocket planner"),
    listed(flagId, "🇫🇷 Paris ops"),
    listed(skinToneId, "👍🏽 Go team"),
  ]);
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
// states read with the names the page draws, so its text says its current title.
test("a session named only through useAgentText gets its current title from a states read that names it", async () => {
  const textOnly = "0f0f0f0f0f0f0f0f";
  const { listAgentStates: agents, views } = answerRegistry([
    listed(LISTED_ID, "Planner"),
    listed(textOnly, "Renamed since"),
  ]);
  function Sentence(): ReactNode {
    return <p data-testid="sentence">{useAgentText().sessionText(textOnly, "Stamped")}</p>;
  }
  const { view } = renderWith(
    <>
      <Fragment />
      <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
      <Sentence />
    </>
  );
  try {
    expect(screen.getByTestId("sentence").textContent).toBe("Stamped");
    await waitFor(() => expect(screen.getByTestId("sentence").textContent).toBe("Renamed since"));
    expect(
      views.agents
        .subscribes()
        .some(
          ({ view }) =>
            "query" in view && new URLSearchParams(view.query).getAll("id").includes(textOnly)
        )
    ).toBe(true);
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
// list, it shows its seen time; an unresponsive one shows its seen time from either.
test("the state mark: running shows no seen time from a states read and its seen time from the full list; unresponsive shows it from either", async () => {
  const stalledId = "5a5a5a5a5a5a5a5a";
  const rows: Agent[] = [
    listed(LISTED_ID, "Planner"),
    { ...listed(stalledId, "Stalled", Date.now() - 20 * 60_000), state: "unresponsive" },
  ];
  const { listAgentStates: states, listAgents: full } = answerRegistry(rows);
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

    await act(async () =>
      view.rerender(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <AgentRegistryViews />
            {names}
            <FullListReader />
          </QueryClientProvider>
        </MemoryRouter>
      )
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
    liveSocketFor(client).close();
    client.clear();
    states.mockRestore();
    full.mockRestore();
  }
});

test("staggered names reuse an open full-list view and quiet minutes send no roster route request", async () => {
  const registry = answerRegistry([listed(LISTED_ID, "Planner")]);
  jest.useFakeTimers();
  const client = newClient();
  const tree = (count: number) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryViews />
        {Array.from({ length: count }, (_, index) => (
          <AgentName key={index} sessionId={LISTED_ID} storedTitle="" />
        ))}
        <FullListReader />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(1));
  try {
    await tick(0);
    for (let minute = 0; minute < 5; minute += 1) {
      for (let beat = 0; beat < 4; beat += 1) {
        await tick(15_000);
        await act(async () => registry.views.sockets.latest().receive({ type: "heartbeat" }));
      }
      await act(async () => view.rerender(tree(minute + 2)));
    }
    expect(registry.views.agents.subscribes().map(({ view }) => view)).toEqual([
      { kind: "agents", all: true, seen: true },
    ]);
    expect(registry.listAgents).not.toHaveBeenCalled();
    expect(registry.listAgentStates).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    liveSocketFor(client).close();
    client.clear();
    realClock();
    registry.listAgents.mockRestore();
    registry.listAgentStates.mockRestore();
  }
});

test("an incomplete view never marks an unlisted session not running", async () => {
  const views = serveRegistry([]);
  views.agents.complete(false);
  const { client, view } = renderWith(<AgentName sessionId={LISTED_ID} storedTitle="Stored" />);
  try {
    await waitFor(() => expect(views.agents.frames()).toBeGreaterThan(0));
    expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("unknown");
    expect(mark(view.container, LISTED_ID).getAttribute("aria-label")).toBe(
      "Running state unknown"
    );
    views.agents.complete(true);
    await views.agents.send();
    await waitFor(() =>
      expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe(
        "not-running"
      )
    );
  } finally {
    view.unmount();
    liveSocketFor(client).close();
    client.clear();
  }
});

function RegistryReading({ name, extra = false }: { name: string; extra?: boolean }): ReactNode {
  const registry = useAgentRegistry({ sessions: extra ? [LISTED_ID, "another"] : [LISTED_ID] });
  const label = registry.refilling
    ? "refilling"
    : registry.isError
      ? "unreachable"
      : registry.known
        ? "listed"
        : "no answer yet";
  return <p data-testid={name}>{label}</p>;
}

function readings(client: QueryClient, names: readonly string[], extra = false): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryViews />
        {names.map((name) => (
          <RegistryReading key={name} name={name} extra={extra} />
        ))}
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("the reason a failed agent list gave is its own client's", async () => {
  const views = serveRegistry(new Error("down"));
  const first = newClient();
  const second = newClient();
  const view = render(
    <>
      {readings(first, ["first"])}
      {readings(second, ["second"])}
    </>
  );
  try {
    await waitFor(() => expect(screen.getByTestId("second").textContent).toBe("unreachable"));
    const socket = views.sockets.sockets[0];
    const sub = socket.subscribed("agents").sub;
    await act(async () =>
      socket.receive({
        type: "delta",
        sub,
        seq: "2",
        changed_at: null,
        items: {},
        maps: {},
        counts: {},
        set: { listener: "refilling" },
        revs: {},
      })
    );
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("refilling"));
    expect(screen.getByTestId("second").textContent).toBe("unreachable");
    views.agents.hold();
    await act(async () =>
      view.rerender(
        <>
          {readings(first, ["first"], true)}
          {readings(second, ["second"], true)}
        </>
      )
    );
    expect(screen.getByTestId("first").textContent).toBe("refilling");
    expect(screen.getByTestId("second").textContent).toBe("unreachable");
  } finally {
    view.unmount();
    liveSocketFor(first).close();
    liveSocketFor(second).close();
    first.clear();
    second.clear();
  }
});

test("a list that has only failed as refilling still says so while a new view waits five minutes on", async () => {
  const views = serveRegistry([]);
  views.agents.listener("refilling");
  jest.useFakeTimers();
  const client = newClient();
  const view = render(readings(client, ["first"]));
  try {
    await tick(0);
    expect(screen.getByTestId("first").textContent).toBe("refilling");
    views.agents.hold();
    await act(async () => view.rerender(readings(client, ["first"], true)));
    await jump(5 * 60_000 + 1_000);
    await act(async () => view.rerender(readings(client, ["first", "second"], true)));
    expect(screen.getByTestId("first").textContent).toBe("refilling");
    expect(screen.getByTestId("second").textContent).toBe("refilling");
  } finally {
    view.unmount();
    liveSocketFor(client).close();
    client.clear();
    realClock();
  }
});

test("once the listener answers, a later failure names its own reason, not refilling", async () => {
  const views = serveRegistry([]);
  views.agents.listener("refilling");
  const client = newClient();
  const view = render(readings(client, ["first"]));
  try {
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("refilling"));
    views.agents.listener("answered");
    await views.agents.send([listed(LISTED_ID, "Planner")]);
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("listed"));
    views.agents.listener("unreachable");
    await views.agents.send();
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("unreachable"));
    views.agents.hold();
    await act(async () => view.rerender(readings(client, ["first", "second"], true)));
    expect(screen.getByTestId("first").textContent).toBe("unreachable");
    expect(screen.getByTestId("second").textContent).toBe("unreachable");
  } finally {
    view.unmount();
    liveSocketFor(client).close();
    client.clear();
  }
});

test("a registry reader mounting while a view waits names the latest failure even when nobody drew it", async () => {
  const views = serveRegistry(new Error("down"));
  const client = newClient();
  function Holder(): ReactNode {
    useAgentRegistry({ sessions: [LISTED_ID] });
    return null;
  }
  const tree = (names: readonly string[], extra = false) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryViews />
        <Holder />
        {names.map((name) => (
          <RegistryReading key={name} name={name} extra={extra} />
        ))}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(["first"]));
  try {
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("unreachable"));
    await act(async () => view.rerender(tree([])));
    views.agents.listener("refilling");
    await views.agents.send();
    views.agents.hold();
    await act(async () => view.rerender(tree(["second"], true)));
    expect(screen.getByTestId("second").textContent).toBe("refilling");
  } finally {
    view.unmount();
    liveSocketFor(client).close();
    client.clear();
  }
});
