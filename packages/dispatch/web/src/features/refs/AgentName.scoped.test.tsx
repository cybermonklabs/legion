import { expect, spyOn, test } from "bun:test";
import type { Agent } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { AgentName, useAgentText } from "./AgentName";
import {
  FullListReader,
  LISTED_ID,
  listed,
  mark,
  newClient,
  renderWith,
} from "./agent-name-fixture";
import { AgentRegistryPoller } from "./agent-registry";

test("a session named only through useAgentText gets its current title from a states read that names it", async () => {
  const textOnly = "0f0f0f0f0f0f0f0f";
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner"), listed(textOnly, "Renamed since")])
  );
  function Sentence(): ReactNode {
    return <p data-testid="sentence">{useAgentText(textOnly).sessionText(textOnly, "Stamped")}</p>;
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

test("the state mark's seen time reads the clock at each drawing: twenty minutes, then thirty once the clock moves on and the name draws again", async () => {
  const stalledId = "5a5a5a5a5a5a5a5a";
  const rows: Agent[] = [
    { ...listed(stalledId, "Stalled", Date.now() - 20 * 60_000), state: "unresponsive" },
  ];
  const states = spyOn(api, "listAgentStates").mockImplementation(statesOf(rows));
  const name = () => <AgentName actor={{ id: stalledId, kind: "session" }} />;
  const client = newClient();
  const { view } = renderWith(name(), client);
  const clock = spyOn(Date, "now");
  try {
    await waitFor(() =>
      expect(mark(view.container, stalledId).getAttribute("title")).toStartWith(
        "Unresponsive · seen 20 minutes ago"
      )
    );
    clock.mockReturnValue(Date.now() + 10 * 60_000);
    view.rerender(
      <MemoryRouter>
        <QueryClientProvider client={client}>{name()}</QueryClientProvider>
      </MemoryRouter>
    );
    expect(mark(view.container, stalledId).getAttribute("title")).toStartWith(
      "Unresponsive · seen 30 minutes ago"
    );
  } finally {
    clock.mockRestore();
    view.unmount();
    states.mockRestore();
  }
});
