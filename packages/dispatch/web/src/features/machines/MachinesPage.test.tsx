import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { errorFrame } from "../../__tests__/live-socket-harness";
import { answerRegistry, serveRegistry } from "../../__tests__/registry-states";
import { AGENT_LIST_REFILLING, ApiError } from "../../api/client";
import type { Agent, TmuxPlace } from "../../api/types";
import { MachinesPage } from "./MachinesPage";

const PLACE: TmuxPlace = {
  layout: "b262,80x24,0,0,5",
  pane_id: "%5",
  pane_index: 0,
  server_pid: "4242",
  session_name: "legion",
  socket: "/tmp/tmux-1000/default",
  window_id: "@1",
  window_index: 0,
  window_name: "agents",
  zoomed: false,
};

function session(sessionId: string, host: string, place?: TmuxPlace): Agent {
  return {
    capabilities: [],
    dir: "/w",
    host,
    last_activity: null,
    last_seen: Date.now() - 30_000,
    machine_id: host,
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    // The server always writes a session's state (model.Agent), so the document requires it.
    state: "live",
    title: `Agent ${sessionId}`,
    tmux_place: place,
  };
}

function renderMachines() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter initialEntries={["/machines"]}>
      <QueryClientProvider client={client}>
        <MachinesPage />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("every machine the agent list names is a row with its counts and a link to its page", async () => {
  const registry = answerRegistry([
    // The seen view carries these pane maps, not a full-list HTTP read.
    session("a".repeat(16), "sand-devbox", PLACE),
    session("b".repeat(16), "sand-devbox", { ...PLACE, pane_id: "%6", pane_index: 1 }),
    session("c".repeat(16), "sand-devbox"),
    session("d".repeat(16), "legion-infra-daemon"),
  ]);
  const agents = registry.listAgents;
  const view = renderMachines();
  try {
    const rows = await screen.findAllByTestId("machine-row");

    expect(rows.map((row) => row.getAttribute("data-machine"))).toEqual([
      "legion-infra-daemon",
      "sand-devbox",
    ]);
    const [daemon, devbox] = rows;
    expect([daemon.getAttribute("data-sessions"), daemon.getAttribute("data-in-tmux")]).toEqual([
      "1",
      "0",
    ]);
    expect(within(daemon).getByText("1 session · 0 in a pane")).toBeDefined();
    expect([devbox.getAttribute("data-sessions"), devbox.getAttribute("data-in-tmux")]).toEqual([
      "3",
      "2",
    ]);
    expect(within(devbox).getByText("3 sessions · 2 in a pane")).toBeDefined();
    expect(within(devbox).getByRole("link").getAttribute("href")).toBe("/machines/sand-devbox");
    expect(
      registry.views.agents
        .subscribes()
        .some(({ view }) => view.kind === "agents" && "all" in view && view.seen === true)
    ).toBe(true);
    expect(agents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a machine name that needs encoding is encoded in its link", async () => {
  const registry = answerRegistry([
    session("a".repeat(16), "example-host-devbox.example-tailnet.ts.net"),
    session("b".repeat(16), "box one/two"),
  ]);
  const agents = registry.listAgents;
  const view = renderMachines();
  try {
    const rows = await screen.findAllByTestId("machine-row");

    expect(rows.map((row) => within(row).getByRole("link").getAttribute("href"))).toEqual([
      "/machines/box%20one%2Ftwo",
      "/machines/example-host-devbox.example-tailnet.ts.net",
    ]);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a list with no agent in it says that nobody is connected", async () => {
  const agents = answerRegistry([]).listAgents;
  const view = renderMachines();
  try {
    expect(
      await screen.findByText("No agent is connected, so no machine is listed.")
    ).toBeDefined();
    expect(screen.queryByTestId("machine-list")).toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

// A process of an older build refuses the view of every session after it answered, and the page
// reads the route in its place (`GET /api/v1/agents`). While that read is out, the page keeps the
// machines the view drew under the refusal (`AgentListRefreshLine`), and draws no loading state in
// their place. The route's machines replace them once the read lands, in a read that fails until
// the view's next frame, which the next socket's resume brings: the line stays over them, as the
// Agents page and a machine's page draw it over the rows they keep, so no count drawn from them
// reads as current, and the line goes with that frame.
test("a refused agents view keeps its machines while the route read is out, and draws the route's under the refresh's failure until the view's next frame", async () => {
  const registry = answerRegistry([session("a".repeat(16), "sand-devbox", PLACE)]);
  const route = Promise.withResolvers<Agent[]>();
  registry.listAgents.mockReturnValue(route.promise);
  const machines = () =>
    screen
      .queryAllByTestId("machine-row")
      .map((row) => [row.getAttribute("data-machine"), row.getAttribute("data-in-tmux")]);
  const view = renderMachines();
  try {
    expect(await screen.findByText("1 session · 1 in a pane")).toBeDefined();
    expect(screen.queryByRole("alert"), "the line over a current list").toBeNull();
    const drawn = screen.getByTestId("machines-page");

    const socket = registry.views.sockets.latest();
    await act(async () => {
      socket.receive(
        errorFrame(socket.subscribed("agents").sub, "INVALID_FRAME", "view kind agents is unknown")
      );
    });
    await waitFor(() => expect(registry.listAgents).toHaveBeenCalledTimes(1));
    // The route read is out: the view's machine stays, in the page it was drawn in.
    expect(screen.queryByRole("status", { name: "Loading machines" })).toBeNull();
    expect(screen.getByTestId("machines-page")).toBe(drawn);
    expect(machines()).toEqual([["sand-devbox", "1"]]);
    expect(screen.getByRole("alert").textContent).toBe(
      "Could not refresh agents: view kind agents is unknown"
    );

    await act(async () =>
      route.resolve([
        session("a".repeat(16), "sand-devbox"),
        session("b".repeat(16), "legion-infra-daemon"),
      ])
    );
    // The route's rows: two machines, neither session in a pane.
    await waitFor(() =>
      expect(machines()).toEqual([
        ["legion-infra-daemon", "0"],
        ["sand-devbox", "0"],
      ])
    );
    expect(screen.getByTestId("machines-page")).toBe(drawn);
    expect(screen.getByRole("alert").textContent).toBe(
      "Could not refresh agents: view kind agents is unknown"
    );
    expect(screen.queryByTestId("agent-list-refilling")).toBeNull();
    expect(screen.queryByText(/^Could not load agents/)).toBeNull();
    expect(registry.listAgents).toHaveBeenCalledTimes(1);

    socket.restart();
    await waitFor(() =>
      expect(screen.queryByRole("alert"), "the line after the view's next frame").toBeNull()
    );
    expect(
      screen
        .getAllByTestId("machine-row")
        .map((row) => [row.getAttribute("data-machine"), row.getAttribute("data-in-tmux")])
    ).toEqual([["sand-devbox", "1"]]);
  } finally {
    view.unmount();
    registry.listAgents.mockRestore();
  }
});

// A refused first load whose route read fails has no rows to keep: the page says it could not
// load the agents, as it says of any first read that failed, and draws no refresh line.
test("a refused first load whose route read fails says the agents could not load, with no refresh line", async () => {
  const registry = answerRegistry([]);
  registry.views.agents.hold();
  registry.listAgents.mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "the agent list is down" })
  );
  const view = renderMachines();
  try {
    await waitFor(() => expect(registry.views.agents.subscribes()).toHaveLength(1));
    const socket = registry.views.sockets.latest();
    await act(async () => {
      socket.receive(
        errorFrame(socket.subscribed("agents").sub, "INVALID_FRAME", "view kind agents is unknown")
      );
    });
    expect(await screen.findByText("Could not load agents: the agent list is down")).toBeDefined();
    expect(screen.queryByText(/^Could not refresh agents/)).toBeNull();
    expect(screen.queryByTestId("machines-page")).toBeNull();
    expect(registry.listAgents).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    registry.listAgents.mockRestore();
  }
});

// A listener that is refilling its list brings no list, and that is no failure to report: with no
// rows the page draws its header and the refilling notice in the list's place, as the Agents page
// does, and claims nobody is connected only once a list answers.
test("a refilling list with no rows draws the refilling notice, not a failure, until a list answers", async () => {
  const registry = answerRegistry([]);
  registry.views.agents.listener("refilling");
  const view = renderMachines();
  try {
    await waitFor(() => expect(screen.queryByLabelText("Loading machines")).toBeNull());
    expect(screen.getByTestId("agent-list-refilling").textContent).toBe(AGENT_LIST_REFILLING);
    expect(screen.queryByText(/^Could not load agents/)).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByRole("heading", { name: "Machines" })).toBeDefined();
    expect(screen.queryByText("No agent is connected, so no machine is listed.")).toBeNull();

    registry.views.agents.listener("answered");
    await registry.views.agents.send();
    expect(
      await screen.findByText("No agent is connected, so no machine is listed.")
    ).toBeDefined();
    expect(screen.queryByTestId("agent-list-refilling")).toBeNull();
    expect(registry.listAgents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    registry.listAgents.mockRestore();
  }
});

test("a pane move in a seen map delta updates a machine's pane count", async () => {
  const row = session("a".repeat(16), "devbox", PLACE);
  const views = serveRegistry([row]);
  const view = renderMachines();
  try {
    expect(await screen.findByText("1 session · 1 in a pane")).toBeDefined();
    const { tmux_place: _place, ...outside } = row;
    await views.agents.send([outside]);
    await waitFor(() => expect(screen.getByText("1 session · 0 in a pane")).toBeDefined());
  } finally {
    view.unmount();
  }
});
