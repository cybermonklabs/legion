import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { answerRegistry } from "../../__tests__/registry-states";
import { api } from "../../__tests__/shared-api";
import { liveSocketFor } from "../../api/live-socket";
import type { Agent } from "../../api/types";
import { AgentName, useAgentText } from "./AgentName";
import {
  FullListReader,
  LISTED_ID,
  listed,
  mark,
  newClient,
  renderWith,
} from "./agent-name-fixture";
import { AgentRegistryViews } from "./agent-registry";

test("a session named only through useAgentText gets its current title from a states read that names it", async () => {
  const textOnly = "0f0f0f0f0f0f0f0f";
  const { listAgentStates: agents, views } = answerRegistry([
    listed(LISTED_ID, "Planner"),
    listed(textOnly, "Renamed since"),
  ]);
  function Sentence(): ReactNode {
    return <p data-testid="sentence">{useAgentText(textOnly).sessionText(textOnly, "Stamped")}</p>;
  }
  const { view } = renderWith(
    <>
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
