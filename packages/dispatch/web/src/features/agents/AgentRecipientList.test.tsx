import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { pickNamed } from "../../__tests__/list-picks";
import { plannerAgent } from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import { AgentRecipientList } from "./AgentRecipientList";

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

test("a single pick excludes the current holder and closes the list", async () => {
  const planner = plannerAgent();
  const builder = plannerAgent({ session_id: "builder-session", title: "Builder" });
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([planner, builder]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const user = userEvent.setup();

  function Host() {
    const [value, setValue] = useState<string>();
    return (
      <AgentRecipientList
        excludeSessionId={planner.session_id}
        label="Goal session"
        mode="single"
        onPick={setValue}
        value={value}
      />
    );
  }

  const view = render(
    <QueryClientProvider client={queryClient}>
      <Host />
    </QueryClientProvider>
  );
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Goal session") });
    await user.click(trigger);
    const option = await screen.findByRole("option", { name: "Builder" });
    expect(screen.getAllByRole("option")).toEqual([option]);
    await user.click(option);
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(trigger).toHaveTextContent("Builder");
    expect(document.activeElement).toBe(trigger);
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});
