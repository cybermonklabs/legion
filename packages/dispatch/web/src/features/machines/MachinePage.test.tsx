import { expect, spyOn, test } from "bun:test";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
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
    held_reason: null,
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
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([...agents]);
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
      for (const spy of [listAgents, getSessionAskCounts, whoAmI, getMyAgentState]) {
        spy.mockRestore();
      }
    },
    getSessionAskCounts,
    listAgents,
  };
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

    // The address names the server as well as the window: the host, the socket, the server's
    // pid and the window id, form-encoded.
    expect(picks.map((pick) => pick.getAttribute("href"))).toEqual([
      "/machines/sand-devbox?window=sand-devbox%3A%252Ftmp%252Fa-socket%3A4242%3A%401",
      "/machines/sand-devbox?window=sand-devbox%3A%252Ftmp%252Fa-socket%3A4242%3A%402",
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

function inPod(host: string): Partial<Agent> {
  return { host, machine_id: host, machine_label: "example-devpods" };
}

// Each pod runs its own tmux on the same default socket and, in a process namespace of its own,
// under the same pid, so only the pod tells the two servers apart.
test("a machine label's page draws every pod's server apart, though their sockets and pids are the same", async () => {
  const onePane = { ...PLACE, layout: "b262,80x24,0,0,0" };
  const machine = renderMachine(
    [
      session(id("b"), onePane, inPod("example-pod-b")),
      session(id("a"), onePane, inPod("example-pod-a")),
    ],
    "example-devpods"
  );
  try {
    const servers = await screen.findAllByTestId("machine-server");

    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("example-devpods");
    expect(screen.getByText("2 sessions · 2 in a pane")).toBeDefined();
    expect(servers.map((server) => within(server).getByRole("heading").textContent)).toEqual([
      `example-pod-a · ${SOCKET_A}`,
      `example-pod-b · ${SOCKET_A}`,
    ]);
    expect(
      servers.map((server) => within(server).getByTestId("window-pane").getAttribute("data-agent"))
    ).toEqual([id("a"), id("b")]);
    expect(
      servers.map((server) => within(server).getByTestId("window-pick").getAttribute("href"))
    ).toEqual([
      "/machines/example-devpods?window=example-pod-a%3A%252Ftmp%252Fa-socket%3A4242%3A%401",
      "/machines/example-devpods?window=example-pod-b%3A%252Ftmp%252Fa-socket%3A4242%3A%401",
    ]);
    expect(screen.getByRole("link", { name: "Agents on this machine" }).getAttribute("href")).toBe(
      "/agents?machine=example-devpods"
    );
  } finally {
    machine.close();
  }
});

test("a pod's own name is no machine for the sessions its label names", async () => {
  const machine = renderMachine([session(id("a"), PLACE, inPod("example-pod-a"))], "example-pod-a");
  try {
    expect((await screen.findByTestId("machine-unknown")).textContent).toBe(
      "No live session reports this machine, so there is nothing to draw."
    );
  } finally {
    machine.close();
  }
});

test("a machine whose sessions are in no pane lists each by its title, with its state and its link", async () => {
  const machine = renderMachine([
    session(id("b"), undefined, { title: "Review the gateway rate limits" }),
    session(id("a"), undefined, { title: "Build the Grafana dashboard" }),
  ]);
  try {
    const rows = await screen.findAllByTestId("machine-outside-session");

    expect(screen.getByRole("heading", { level: 2, name: "Not in tmux" })).toBeDefined();
    expect(rows.map((row) => row.getAttribute("data-agent"))).toEqual([id("a"), id("b")]);
    const link = within(rows[0]).getByRole("link", { name: "Build the Grafana dashboard" });
    expect(link.getAttribute("href")).toContain(id("a"));
    expect(
      within(rows[1]).getByRole("link", { name: "Review the gateway rate limits" })
    ).toBeDefined();
    expect(
      rows.map((row) => within(row).getByTestId("machine-outside-session-state").textContent)
    ).toEqual(["Idle", "Idle"]);
    expect(screen.getByRole("link", { name: "Agents on this machine" }).getAttribute("href")).toBe(
      "/agents?machine=sand-devbox"
    );
    expect(screen.queryByTestId("machine-server")).toBeNull();
    expect(screen.queryByTestId("machine-drawing-age")).toBeNull();
  } finally {
    machine.close();
  }
});

test("a machine label's page lists every pod's session that is in no pane, and draws the ones that are", async () => {
  const machine = renderMachine(
    [
      session(id("b"), undefined, { ...inPod("example-pod-b"), title: "Second pod" }),
      session(id("a"), undefined, { ...inPod("example-pod-a"), title: "First pod" }),
      session(id("c"), { ...PLACE, layout: "b262,80x24,0,0,0" }, inPod("example-pod-c")),
      session(id("d"), undefined, { host: "example-pod-d", machine_id: "example-pod-d" }),
    ],
    "example-devpods"
  );
  try {
    const rows = await screen.findAllByTestId("machine-outside-session");

    expect(screen.getByText("3 sessions · 1 in a pane")).toBeDefined();
    expect(rows.map((row) => row.getAttribute("data-agent"))).toEqual([id("a"), id("b")]);
    expect(
      screen.getAllByTestId("window-pane").map((pane) => pane.getAttribute("data-agent"))
    ).toEqual([id("c")]);
  } finally {
    machine.close();
  }
});

test("a session in no pane that needs the viewer is listed first and reads Needs you", async () => {
  const machine = renderMachine(
    [
      session(id("a"), undefined, { title: "Quiet one" }),
      session(id("b"), undefined, { title: "Asking one" }),
    ],
    HOST,
    {},
    [{ issue_keys: ["CORE-1"], session_id: id("b"), waiting_on_agent: 0, waiting_on_you: 1 }]
  );
  try {
    await waitFor(() =>
      expect(
        screen
          .getAllByTestId("machine-outside-session")
          .map((row) => row.getAttribute("data-agent"))
      ).toEqual([id("b"), id("a")])
    );
    const [first] = screen.getAllByTestId("machine-outside-session-state");
    expect(first.getAttribute("data-state")).toBe("needs-you");
    expect(first.textContent).toBe("Needs you");
  } finally {
    machine.close();
  }
});

// An unread reply alone puts a session in Needs you, and the list follows the group, as the
// Agents page does, so the row comes before an idle one whose title sorts first.
test("a session in no pane with only an unread reply for the viewer is listed first", async () => {
  const machine = renderMachine(
    [
      session(id("a"), undefined, { title: "Alpha idle" }),
      session(id("b"), undefined, { title: "Beta replied" }),
    ],
    HOST,
    { [id("b")]: { unread_replies: 1 } }
  );
  try {
    await waitFor(() =>
      expect(
        screen
          .getAllByTestId("machine-outside-session")
          .map((row) => row.getAttribute("data-agent"))
      ).toEqual([id("b"), id("a")])
    );
    expect(
      screen
        .getAllByTestId("machine-outside-session-state")
        .map((state) => state.getAttribute("data-state"))
    ).toEqual(["needs-you", "idle"]);
  } finally {
    machine.close();
  }
});

test("an unresponsive session in no pane says so in words", async () => {
  const machine = renderMachine([
    session(id("a"), undefined, { last_seen: Date.now() - 20 * 60_000, state: "unresponsive" }),
  ]);
  try {
    const row = await screen.findByTestId("machine-outside-session");

    expect(within(row).getByTestId("agent-unresponsive").textContent).toStartWith("Unresponsive");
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
