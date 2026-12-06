import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { answerRegistry, serveRegistry } from "../../__tests__/registry-states";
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
