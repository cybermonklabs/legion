import { expect, spyOn, test } from "bun:test";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { errorFrame } from "../../__tests__/live-socket-harness";
import { serveRegistry } from "../../__tests__/registry-states";
import { AGENT_LIST_REFILLING, api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import type { Agent, SessionAskCount, TmuxPlace, UserAgentStates } from "../../api/types";
import { MachinePage } from "./MachinePage";

const HOST = "sand-devbox";
const SOCKET_A = "/tmp/a-socket";
const SOCKET_B = "/tmp/b-socket";
const THREE_PANES = "b05b,80x24,0,0[80x12,0,0,0,80x11,0,13{40x11,0,13,1,39x11,41,13,2}]";

const PLACE: TmuxPlace = {
  layout: THREE_PANES,
  pane_id: "%0",
  pane_index: 0,
  server_pid: "4242",
  session_name: "legion",
  socket: SOCKET_A,
  window_id: "@1",
  window_index: 0,
  window_name: "agents",
  zoomed: false,
};

function session(sessionId: string, place: TmuxPlace | undefined, extra?: Partial<Agent>): Agent {
  return {
    capabilities: [],
    dir: "/w",
    host: HOST,
    last_activity: null,
    last_seen: Date.now() - 30_000,
    machine_id: HOST,
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    // The server always writes a session's state (model.Agent), so the document requires it.
    state: "live",
    title: `Agent ${sessionId.slice(0, 4)}`,
    tmux_place: place,
    ...extra,
  };
}

function id(letter: string): string {
  return letter.repeat(16);
}

/** The machine page over `agents`, with `agentState` the viewer's per-agent state and `sessions`
 *  what the by-session count read answers. The Inbox is not answered: a read of it reaches the
 *  network, which fails the row. */
function renderMachine(
  agents: readonly Agent[],
  host = HOST,
  agentState: UserAgentStates = {},
  sessions: readonly SessionAskCount[] = []
) {
  const views = serveRegistry([...agents]);
  const listAgents = spyOn(api, "listAgents");
  // The page's `Needs you` comes from each session's asks waiting on the viewer and its unread
  // replies to them.
  const getSessionAskCounts = spyOn(api, "getSessionAskCounts").mockResolvedValue({
    sessions: [...sessions],
  });
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const getMyAgentState = spyOn(api, "getMyAgentState").mockResolvedValue(agentState);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[`/machines/${encodeURIComponent(host)}`]}>
      <QueryClientProvider client={client}>
        <MachinePage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    close: () => {
      view.unmount();
      liveSocketFor(client).close();
      client.clear();
      views.restore();
      for (const spy of [listAgents, getSessionAskCounts, whoAmI, getMyAgentState]) {
        spy.mockRestore();
      }
    },
    getSessionAskCounts,
    listAgents,
    views,
  };
}

/** The tmux window the page draws (`data-window`), or undefined while it draws none. */
function drawnWindow(): string | null | undefined {
  return screen.queryByTestId("window-drawing")?.getAttribute("data-window");
}

test("a machine draws one part per tmux server, each with its windows and one drawn", async () => {
  const machine = renderMachine([
    session(id("a"), PLACE),
    session(id("b"), { ...PLACE, pane_id: "%1", pane_index: 1 }),
    session(id("c"), {
      ...PLACE,
      layout: "b262,80x24,0,0,5",
      pane_id: "%5",
      window_id: "@2",
      window_index: 1,
      window_name: "builds",
    }),
    session(id("d"), {
      ...PLACE,
      layout: "b262,80x24,0,0,1",
      pane_id: "%1",
      server_pid: "99",
      session_name: "daemon",
      socket: SOCKET_B,
      window_id: "@7",
      window_index: 0,
      window_name: "shim",
    }),
  ]);
  try {
    const servers = await screen.findAllByTestId("machine-server");

    expect(servers.map((server) => server.getAttribute("data-socket"))).toEqual([
      SOCKET_A,
      SOCKET_B,
    ]);
    const [first] = servers;
    // One socket, one server: the heading names the socket and needs no process id.
    expect(within(first).getByRole("heading").textContent).toBe(SOCKET_A);
    expect(
      within(first)
        .getAllByTestId("window-pick")
        .map((pick) => [pick.getAttribute("data-window"), pick.textContent])
    ).toEqual([
      ["@1", "legion:0 agents"],
      ["@2", "legion:1 builds"],
    ]);
    // No `?window=` in the address: the server's first window is drawn.
    expect(within(first).getByTestId("window-drawing").getAttribute("data-window")).toBe("@1");
    expect(
      within(first)
        .getAllByTestId("window-pane")
        .map((box) => box.getAttribute("data-pane"))
    ).toEqual(["%0", "%1", "%2"]);
    expect(within(servers[1]).getByTestId("window-drawing").getAttribute("data-window")).toBe("@7");
  } finally {
    machine.close();
  }
});

test("picking a window puts it in the address and draws it", async () => {
  const user = userEvent.setup();
  const machine = renderMachine([
    session(id("a"), PLACE),
    session(id("c"), {
      ...PLACE,
      layout: "b262,80x24,0,0,5",
      pane_id: "%5",
      window_id: "@2",
      window_index: 1,
      window_name: "builds",
    }),
  ]);
  try {
    const picks = await screen.findAllByTestId("window-pick");

    // The address names the server as well as the window: the socket, the server's pid and the
    // window id, form-encoded.
    expect(picks.map((pick) => pick.getAttribute("href"))).toEqual([
      "/machines/sand-devbox?window=%2Ftmp%2Fa-socket%3A4242%3A%401",
      "/machines/sand-devbox?window=%2Ftmp%2Fa-socket%3A4242%3A%402",
    ]);
    expect(picks.map((pick) => pick.getAttribute("data-picked"))).toEqual(["true", "false"]);

    await user.click(picks[1]);

    await waitFor(() =>
      expect(screen.getByTestId("window-drawing").getAttribute("data-window")).toBe("@2")
    );
    expect(
      screen.getAllByTestId("window-pick").map((pick) => pick.getAttribute("data-picked"))
    ).toEqual(["false", "true"]);
  } finally {
    machine.close();
  }
});

test("a window id two servers both hold picks one window, on the server whose strip it was picked in", async () => {
  const user = userEvent.setup();
  // Each server holds a `@0` and a `@1`, which is what tmux gives: it numbers windows per
  // server, so the ids of a person's own server and of a Legion daemon's beside it repeat.
  const machine = renderMachine([
    session(id("a"), {
      ...PLACE,
      layout: "b262,80x24,0,0,0",
      pane_id: "%0",
      window_id: "@0",
      window_index: 0,
      window_name: "shell",
    }),
    session(id("b"), {
      ...PLACE,
      layout: "b262,80x24,0,0,1",
      pane_id: "%1",
      window_id: "@1",
      window_index: 1,
      window_name: "agents",
    }),
    session(id("c"), {
      ...PLACE,
      layout: "b262,80x24,0,0,9",
      pane_id: "%9",
      server_pid: "9001",
      session_name: "daemon",
      socket: SOCKET_B,
      window_id: "@0",
      window_index: 0,
      window_name: "daemon",
    }),
    session(id("d"), {
      ...PLACE,
      layout: "b262,80x24,0,0,8",
      pane_id: "%8",
      server_pid: "9001",
      session_name: "daemon",
      socket: SOCKET_B,
      window_id: "@1",
      window_index: 1,
      window_name: "builds",
    }),
  ]);
  try {
    const servers = await screen.findAllByTestId("machine-server");
    const [person, daemon] = servers;
    expect(servers.map((server) => server.getAttribute("data-socket"))).toEqual([
      SOCKET_A,
      SOCKET_B,
    ]);
    // With nothing in the address, each server draws its own first window.
    expect(within(person).getByTestId("window-drawing").getAttribute("data-window")).toBe("@0");
    expect(within(daemon).getByTestId("window-drawing").getAttribute("data-window")).toBe("@0");

    await user.click(within(person).getAllByTestId("window-pick")[1]);

    // The person's server draws its own `@1`: the pane that window holds, and no other.
    await waitFor(() =>
      expect(within(person).getByTestId("window-drawing").getAttribute("data-window")).toBe("@1")
    );
    expect(
      within(person)
        .getAllByTestId("window-pane")
        .map((box) => box.getAttribute("data-pane"))
    ).toEqual(["%1"]);
    // The daemon's server is where it was: its own `@1` was not picked, and its first window
    // is still drawn and still the highlighted one.
    expect(within(daemon).getByTestId("window-drawing").getAttribute("data-window")).toBe("@0");
    expect(
      within(daemon)
        .getAllByTestId("window-pick")
        .map((pick) => pick.getAttribute("data-picked"))
    ).toEqual(["true", "false"]);
  } finally {
    machine.close();
  }
});

test("two tmux servers on one socket are told apart by their process ids", async () => {
  const machine = renderMachine([
    session(id("a"), { ...PLACE, layout: "b262,80x24,0,0,0" }),
    session(id("b"), {
      ...PLACE,
      layout: "b262,80x24,0,0,3",
      pane_id: "%3",
      server_pid: "7777",
      window_id: "@9",
    }),
  ]);
  try {
    const servers = await screen.findAllByTestId("machine-server");

    expect(servers.map((server) => within(server).getByRole("heading").textContent)).toEqual([
      `${SOCKET_A} · pid 4242`,
      `${SOCKET_A} · pid 7777`,
    ]);
  } finally {
    machine.close();
  }
});

test("a machine whose sessions are in no pane says so and opens the Agents page for it", async () => {
  const machine = renderMachine([session(id("a"), undefined), session(id("b"), undefined)]);
  try {
    expect((await screen.findByTestId("machine-none-in-tmux")).textContent).toBe(
      "No session on this machine is in tmux, so there is no layout to draw."
    );
    expect(screen.getByRole("link", { name: "Agents on this machine" }).getAttribute("href")).toBe(
      "/agents?machine=sand-devbox"
    );
    expect(screen.queryByTestId("machine-server")).toBeNull();
    expect(screen.queryByTestId("machine-drawing-age")).toBeNull();
  } finally {
    machine.close();
  }
});

// The Agents page's `?machine=` is written whole at any length, so a host longer than
// `SEARCH_QUERY_MAX` still has its link, and the link names the whole host.
test("a machine whose name is past the address's cap names itself and links to the Agents page for all of it", async () => {
  const host = "h".repeat(SEARCH_QUERY_MAX + 1);
  const machine = renderMachine([session(id("a"), undefined, { host, machine_id: host })], host);
  try {
    expect((await screen.findByRole("heading", { level: 1 })).textContent).toBe(host);
    expect(
      screen.queryByRole("link", { name: "Agents on this machine" })?.getAttribute("href")
    ).toBe(`/agents?machine=${host}`);
  } finally {
    machine.close();
  }
});

test("a machine no session names says that, rather than drawing nothing", async () => {
  const machine = renderMachine([session(id("a"), PLACE)], "other-box");
  try {
    expect((await screen.findByTestId("machine-unknown")).textContent).toBe(
      "No live session reports this machine, so there is nothing to draw."
    );
    expect(screen.queryByTestId("machine-server")).toBeNull();
  } finally {
    machine.close();
  }
});

// A list whose view withheld a session (`complete` false) says nothing of a session it does not
// hold: one of them may be on this machine, or in a pane. The page then speaks of the sessions the
// reader can see alone, and of the machine's sessions again once the view withholds none.
test("a list that withheld a session says only what the sessions the reader can see say of the machine", async () => {
  const machine = renderMachine([session(id("a"), undefined)]);
  const said = (testId: string) => screen.queryByTestId(testId)?.textContent;
  try {
    await screen.findByTestId("machine-none-in-tmux");
    machine.views.agents.complete(false);
    await machine.views.agents.send();
    await waitFor(() =>
      expect(said("machine-none-in-tmux")).toBe(
        "No session you can see on this machine is in tmux, so there is no layout to draw."
      )
    );

    await machine.views.agents.send([]);
    await waitFor(() =>
      expect(said("machine-unknown")).toBe(
        "No live session you can see reports this machine, so there is nothing to draw."
      )
    );

    machine.views.agents.complete(true);
    await machine.views.agents.send();
    await waitFor(() =>
      expect(said("machine-unknown")).toBe(
        "No live session reports this machine, so there is nothing to draw."
      )
    );
    expect(machine.listAgents).not.toHaveBeenCalled();
  } finally {
    machine.close();
  }
});

// Only a list whose latest answer succeeded says what the machine lacks. A refresh that failed, or
// a listener that is refilling its list, brings no list: the page keeps the rows it had and says
// why it has no answer now, but no absence those rows say, of the sessions the reader can see
// either, until a list answers again.
test("a refresh that failed or a refilling list says no absence from the rows it kept, and the next answer says it again", async () => {
  const elsewhere = session(id("b"), undefined, { host: "other-box", machine_id: "other-box" });
  const machine = renderMachine([session(id("a"), undefined)]);
  const said = (testId: string) => screen.queryByTestId(testId)?.textContent;
  try {
    await screen.findByTestId("machine-none-in-tmux");

    machine.views.agents.listener("unreachable");
    await machine.views.agents.send();
    expect((await screen.findByRole("alert")).textContent).toBe(
      "Could not refresh agents: Envoy listener unreachable"
    );
    expect(said("machine-none-in-tmux")).toBeUndefined();
    expect(said("machine-unknown")).toBeUndefined();

    machine.views.agents.listener("answered");
    await machine.views.agents.send();
    await waitFor(() =>
      expect(said("machine-none-in-tmux")).toBe(
        "No session on this machine is in tmux, so there is no layout to draw."
      )
    );
    expect(screen.queryByRole("alert")).toBeNull();

    machine.views.agents.complete(false);
    await machine.views.agents.send([elsewhere]);
    await waitFor(() =>
      expect(said("machine-unknown")).toBe(
        "No live session you can see reports this machine, so there is nothing to draw."
      )
    );

    machine.views.agents.listener("refilling");
    await machine.views.agents.send();
    expect((await screen.findByTestId("agent-list-refilling")).textContent).toBe(
      AGENT_LIST_REFILLING
    );
    expect(said("machine-unknown")).toBeUndefined();
    expect(said("machine-none-in-tmux")).toBeUndefined();
    expect(screen.queryByRole("alert")).toBeNull();

    machine.views.agents.listener("answered");
    machine.views.agents.complete(true);
    await machine.views.agents.send();
    await waitFor(() =>
      expect(said("machine-unknown")).toBe(
        "No live session reports this machine, so there is nothing to draw."
      )
    );
    expect(screen.queryByTestId("agent-list-refilling")).toBeNull();
    expect(machine.listAgents).not.toHaveBeenCalled();
  } finally {
    machine.close();
  }
});

// An empty list from an earlier answer says nothing about now either: while the listener refills
// its list, the page says only that, as status rather than as a failure.
test("an empty list that goes to refilling says only that it is refilling, and the next answer says the machine's absence again", async () => {
  const machine = renderMachine([]);
  try {
    expect((await screen.findByTestId("machine-unknown")).textContent).toBe(
      "No live session reports this machine, so there is nothing to draw."
    );

    machine.views.agents.listener("refilling");
    await machine.views.agents.send();
    const refilling = await screen.findByTestId("agent-list-refilling");
    expect(refilling.textContent).toBe(AGENT_LIST_REFILLING);
    expect(refilling.getAttribute("role")).toBe("status");
    expect(screen.queryByTestId("machine-unknown")).toBeNull();
    expect(screen.queryByText(/^Could not/)).toBeNull();

    machine.views.agents.listener("answered");
    await machine.views.agents.send();
    expect((await screen.findByTestId("machine-unknown")).textContent).toBe(
      "No live session reports this machine, so there is nothing to draw."
    );
    expect(screen.queryByTestId("agent-list-refilling")).toBeNull();
    expect(machine.listAgents).not.toHaveBeenCalled();
  } finally {
    machine.close();
  }
});

// The servers the kept rows hold stay drawn through a refresh that failed and a list that is
// refilling, under the line that says why the list has no answer now; that line goes once a list
// answers.
test("a drawn machine keeps its drawing through a refresh that failed or a refilling list", async () => {
  const machine = renderMachine([session(id("a"), PLACE)]);
  try {
    await screen.findByTestId("window-drawing");

    machine.views.agents.listener("refilling");
    await machine.views.agents.send();
    await screen.findByTestId("agent-list-refilling");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(drawnWindow()).toBe("@1");

    machine.views.agents.listener("unreachable");
    await machine.views.agents.send();
    expect((await screen.findByRole("alert")).textContent).toBe(
      "Could not refresh agents: Envoy listener unreachable"
    );
    expect(screen.queryByTestId("agent-list-refilling")).toBeNull();
    expect(drawnWindow()).toBe("@1");

    machine.views.agents.listener("answered");
    await machine.views.agents.send();
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(screen.queryByTestId("agent-list-refilling")).toBeNull();
    expect(drawnWindow()).toBe("@1");
    expect(machine.listAgents).not.toHaveBeenCalled();
  } finally {
    machine.close();
  }
});

// A process of an older build refuses the view of every session after it answered, and the page
// reads the route in its place (`GET /api/v1/agents`). While that read is out, the machine keeps
// the drawing the view's rows gave it under the refusal, and draws no loading state in its place;
// the route's rows are drawn into the same page once the read lands, under the same line.
test("a refused agents view keeps the machine drawn while the route read is out", async () => {
  const machine = renderMachine([session(id("a"), PLACE)]);
  const route = Promise.withResolvers<Agent[]>();
  machine.listAgents.mockReturnValue(route.promise);
  try {
    const server = await screen.findByTestId("machine-server");
    expect(drawnWindow()).toBe("@1");
    expect(screen.queryByRole("alert"), "the line over a current list").toBeNull();

    const socket = machine.views.sockets.latest();
    await act(async () => {
      socket.receive(
        errorFrame(socket.subscribed("agents").sub, "INVALID_FRAME", "view kind agents is unknown")
      );
    });
    await waitFor(() => expect(machine.listAgents).toHaveBeenCalledTimes(1));
    // The route read is out: the server the view's rows hold stays, in the page it was drawn in.
    expect(screen.queryByRole("status", { name: "Loading machine" })).toBeNull();
    expect(screen.getByTestId("machine-server")).toBe(server);
    expect(drawnWindow()).toBe("@1");
    expect(screen.getByRole("alert").textContent).toBe(
      "Could not refresh agents: view kind agents is unknown"
    );

    // The route lists the session in another window, which the page draws once the read lands.
    await act(async () =>
      route.resolve([
        session(id("a"), {
          ...PLACE,
          layout: "b262,80x24,0,0,5",
          pane_id: "%5",
          window_id: "@2",
          window_index: 1,
          window_name: "builds",
        }),
      ])
    );
    await waitFor(() => expect(drawnWindow()).toBe("@2"));
    expect(screen.getByTestId("machine-server")).toBe(server);
    expect(screen.getByRole("alert").textContent).toBe(
      "Could not refresh agents: view kind agents is unknown"
    );
    expect(machine.listAgents).toHaveBeenCalledTimes(1);
  } finally {
    machine.close();
  }
});

test("a drawn server says it holds only the windows that hold an agent", async () => {
  const machine = renderMachine([session(id("a"), PLACE)]);
  try {
    expect((await screen.findByTestId("machine-windows-with-agents")).textContent).toBe(
      "This server shows only the windows that hold an agent: a window with no agent reports nothing."
    );
  } finally {
    machine.close();
  }
});

test("the page states the age of its oldest report and marks a stale drawing", async () => {
  const fresh = renderMachine([session(id("a"), PLACE, { last_seen: Date.now() - 30_000 })]);
  try {
    expect((await screen.findByTestId("machine-drawing-age")).textContent).toBe(
      "Oldest report drawn: just now."
    );
    expect(screen.queryByTestId("machine-drawing-stale")).toBeNull();
  } finally {
    fresh.close();
  }

  const stale = renderMachine([
    session(id("a"), PLACE, { last_seen: Date.now() - 4 * 60_000 }),
    session(id("b"), { ...PLACE, pane_id: "%1", pane_index: 1 }),
  ]);
  try {
    expect((await screen.findByTestId("machine-drawing-age")).textContent).toBe(
      "Oldest report drawn: 4 minutes ago."
    );
    expect((await screen.findByTestId("machine-drawing-stale")).textContent).toBe(
      "This drawing is stale: its oldest report is over three minutes old."
    );
  } finally {
    stale.close();
  }
});

test("a machine name several directories share is said to be a deployment's name", async () => {
  const machine = renderMachine([
    session(id("a"), PLACE, { dir: "/one" }),
    session(id("b"), { ...PLACE, pane_id: "%1", pane_index: 1 }, { dir: "/two" }),
  ]);
  try {
    expect((await screen.findByTestId("machine-shared-name")).textContent).toBe(
      "This machine name is one a deployment chose, not one host: its sessions report more than one directory."
    );
  } finally {
    machine.close();
  }
});

test("a pane whose session the viewer has unread replies from reads Needs you", async () => {
  const machine = renderMachine([session(id("a"), PLACE)], HOST, {
    [id("a")]: { unread_replies: 1 },
  });
  try {
    const state = await screen.findByTestId("window-pane-state");

    await waitFor(() => expect(state.getAttribute("data-state")).toBe("needs-you"));
    expect(state.textContent).toBe("Needs you");
  } finally {
    machine.close();
  }
});

// The asks part of a pane's Needs you is the by-session read's `waiting_on_you`, and the page
// reads no Inbox.
test("a pane whose session has an ask waiting on the viewer reads Needs you, from the by-session read", async () => {
  const machine = renderMachine([session(id("a"), PLACE), session(id("b"), undefined)], HOST, {}, [
    { issue_keys: ["CORE-1"], session_id: id("a"), waiting_on_agent: 0, waiting_on_you: 1 },
  ]);
  try {
    const state = await screen.findByTestId("window-pane-state");

    await waitFor(() => expect(state.getAttribute("data-state")).toBe("needs-you"));
    expect(state.textContent).toBe("Needs you");
    expect(machine.getSessionAskCounts).toHaveBeenCalledTimes(1);
  } finally {
    machine.close();
  }
});

test("a tmux-place map delta updates the window and its oldest seen drawing", async () => {
  const row = session(id("a"), PLACE);
  const machine = renderMachine([row]);
  try {
    expect(await screen.findByTestId("window-pick")).toHaveTextContent("legion:0 agents");
    await machine.views.agents.send([
      {
        ...row,
        last_seen: Date.now() - 4 * 60_000,
        tmux_place: { ...PLACE, window_name: "moved" },
      },
    ]);
    await waitFor(() =>
      expect(screen.getByTestId("window-pick")).toHaveTextContent("legion:0 moved")
    );
    expect(screen.getByTestId("machine-drawing-age")).toHaveTextContent(
      "Oldest report drawn: 4 minutes ago."
    );
    expect(machine.listAgents).not.toHaveBeenCalled();
  } finally {
    machine.close();
  }
});
