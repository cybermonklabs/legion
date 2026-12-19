import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { expect, spyOn, test } from "bun:test";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { pickNamed } from "../../__tests__/list-picks";
import { answerRegistry } from "../../__tests__/registry-states";
import { plannerAgent } from "../../__tests__/search-fixture";
import { api } from "../../__tests__/shared-api";
import { DispatchQueryClient } from "../../api/query-client";
import { AgentRecipientList } from "./AgentRecipientList";

test("view frames update a reopened list and keep an unlisted pick under its last title", async () => {
  const planner = plannerAgent();
  const builder = plannerAgent({ session_id: "builder-session", title: "Builder" });
  const registry = answerRegistry([planner]);
  const listAgents = registry.listAgents;
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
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
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox")).toBeNull();

    await registry.views.agents.send([builder]);
    await user.click(trigger);
    const list = within(screen.getByRole("listbox", { name: "Agents to notify options" }));
    const live = await list.findByRole("option", { name: "Builder", selected: false });
    const unlisted = list.getByRole("option", { name: "Planner", selected: true });
    expect(list.getAllByRole("option")).toEqual([live, unlisted]);
    await user.type(screen.getByRole("combobox", { name: "Search agents" }), "Planner");
    expect(list.getAllByRole("option")).toEqual([unlisted]);
    await user.click(unlisted);
    expect(list.queryByRole("option")).toBeNull();
    expect(registry.listAgents).not.toHaveBeenCalled();
    expect(registry.listAgentStates).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

// A view of every session that withheld a session (`complete` false) says nothing of who is not
// connected: empty, it says no agent the reader can see is, and only a view that withheld none
// says that no agent is connected.
test("an empty list whose view withheld a session does not say that no agent is connected", async () => {
  const registry = answerRegistry([]);
  registry.views.agents.complete(false);
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const user = userEvent.setup();
  const view = render(
    <QueryClientProvider client={queryClient}>
      <AgentRecipientList label="Agents to notify" onChange={() => {}} selected={[]} />
    </QueryClientProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: pickNamed("Agents to notify") }));
    expect(await screen.findByText("No agent you can see is connected.")).toBeDefined();
    expect(screen.queryByText("No agent is connected.")).toBeNull();

    registry.views.agents.complete(true);
    await registry.views.agents.send();
    expect(await screen.findByText("No agent is connected.")).toBeDefined();
    expect(registry.listAgents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    registry.listAgents.mockRestore();
    registry.listAgentStates.mockRestore();
  }
});

// A view Dispatch refused reads the route in its place, and the list is in error: those rows are
// not current, so an empty list claims nothing about who is connected, and the error line beside
// it says why.
test("a refused agents view whose route lists no session says no agent is listed, not who is connected", async () => {
  const registry = answerRegistry([]);
  registry.views.agents.hold();
  registry.listAgents.mockResolvedValue([]);
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const user = userEvent.setup();
  const view = render(
    <QueryClientProvider client={queryClient}>
      <AgentRecipientList label="Agents to notify" onChange={() => {}} selected={[]} />
    </QueryClientProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: pickNamed("Agents to notify") }));
    await waitFor(() => expect(registry.views.agents.subscribes()).toHaveLength(1));
    const [{ sub }] = registry.views.agents.subscribes();
    await act(async () =>
      registry.views.sockets.latest().receive({
        type: "error",
        sub,
        code: "INVALID_FRAME",
        message: "view kind agents is unknown",
      })
    );
    expect(await screen.findByText("No agent listed.")).toBeDefined();
    expect(screen.getByText("Could not load agents.")).toBeDefined();
    expect(screen.queryByText("No agent is connected.")).toBeNull();
    expect(screen.queryByText("No agent you can see is connected.")).toBeNull();
    expect(registry.listAgents).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    registry.listAgents.mockRestore();
    registry.listAgentStates.mockRestore();
  }
});
