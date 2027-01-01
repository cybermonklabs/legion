import { expect, spyOn, test } from "bun:test";
import type { Agent } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { api } from "../api/client";
import { AgentsPage } from "../features/agents/AgentsPage";
import { KeymapProvider } from "../features/shell/KeymapProvider";
import { layOutLine } from "./chips-line";
import { answerRegistry } from "./registry-states";

function Address() {
  return <output data-testid="address">{useLocation().search}</output>;
}

function renderPage(path: string, page: ReactNode): HTMLElement {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <main>{page}</main>
          <Address />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return screen.getByRole("main");
}

async function pickFromPanel(
  user: UserEvent,
  root: HTMLElement,
  name: string | RegExp,
  list: string,
  option: string | RegExp
): Promise<void> {
  const filter = within(root).getByRole("button", { name: /^Filter$/u });
  await user.click(filter);
  const trigger = screen.getByRole("button", { name });
  await user.click(trigger);
  const options = screen.getByRole("listbox", { name: list });
  await user.click(within(options).getByRole("option", { name: option }));
  await user.click(trigger);
  expect(options).not.toBeInTheDocument();
  await user.click(filter);
  expect(filter).toHaveAttribute("aria-expanded", "false");
}

function expectRoster(root: HTMLElement, page: string, expected: readonly string[]): void {
  const drawn = new Set(
    [...root.querySelectorAll("[data-control]")].map((control) =>
      control.getAttribute("data-control")
    )
  );
  for (const wanted of expected) {
    expect(drawn.has(wanted), `${page} draws no ${wanted}`).toBe(true);
  }
  const unexpected = [...drawn].filter((name) => name === null || !expected.includes(name));
  expect(
    unexpected,
    `${page} draws ${unexpected.sort().join(", ")}, which the design does not give it`
  ).toEqual([]);
}

function fixedAgent(role: "planner" | "reviewer", title: string, at: number): Agent {
  return {
    capabilities: ["aside", "btw"],
    dir: `/srv/${role}`,
    host: "box-1",
    last_activity: new Date(at).toISOString(),
    last_seen: at,
    machine_id: "box-1",
    open_asks: role === "planner" ? 1 : 0,
    roles: [role],
    session_id: `${role}-session`,
    state: "running",
    title,
  };
}

test("Agents draws exactly its shared controls after a machine pick", async () => {
  const at = Date.now();
  const planner = fixedAgent("planner", "Planner", at);
  const reviewer = fixedAgent("reviewer", "Reviewer", at);
  const registry = answerRegistry([planner, reviewer]);
  const who = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const asks = spyOn(api, "getSessionAskCounts").mockResolvedValue({
    sessions: [
      {
        issue_keys: ["CORE-1"],
        session_id: planner.session_id,
        waiting_on_agent: 0,
        waiting_on_you: 1,
      },
    ],
  });
  const state = spyOn(api, "getMyAgentState").mockResolvedValue({});
  const pods = spyOn(api, "listAgentPods").mockResolvedValue([]);
  const restoreLayout = layOutLine({ width: 600 }, { "Machine: box-1": 110 }, { width: 1200 });
  try {
    const root = renderPage("/agents", <AgentsPage />);
    for (const title of ["Planner", "Reviewer"]) {
      expect(
        await within(root).findByRole("checkbox", { name: `Select ${title} for broadcast` })
      ).toBeVisible();
    }
    await pickFromPanel(
      userEvent.setup(),
      root,
      "Filter by machine",
      "Machine options",
      /^box-1\b/u
    );
    expect(screen.getByTestId("address")).toHaveTextContent("?machine=box-1");
    expectRoster(root, "Agents page", [
      "chip",
      "control-row",
      "display-menu",
      "panel-trigger",
      "search-box",
    ]);
  } finally {
    cleanup();
    restoreLayout();
    pods.mockRestore();
    state.mockRestore();
    asks.mockRestore();
    who.mockRestore();
    registry.listAgentStates.mockRestore();
    registry.listAgents.mockRestore();
  }
});
