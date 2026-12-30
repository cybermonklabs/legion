import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { answerRegistry } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import type { Agent } from "../../api/types";
import * as resilience from "../shell/DeploymentResilience";
import { AgentsPage } from "./AgentsPage";

const code = Promise.withResolvers<never>();

function agent(name: string): Agent {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: `/work/${name.toLowerCase()}`,
    host: "build-host",
    last_activity: new Date().toISOString(),
    last_seen: Date.now(),
    machine_id: "build-host",
    open_asks: 0,
    roles: [],
    session_id: `${name.toLowerCase()}-session`,
    state: "live",
    title: name,
  };
}

const spies = [
  spyOn(resilience, "importWhenOnline").mockImplementation(() => code.promise),
  quietConsoleError(),
  ...Object.values(answerRegistry([agent("Planner"), agent("Reviewer")])),
  spyOn(api, "getSessionAskCounts").mockResolvedValue({ sessions: [] }),
  spyOn(api, "getMyAgentState").mockResolvedValue({}),
  spyOn(api, "listAgentMessages").mockResolvedValue([]),
  spyOn(api, "listAgentPods").mockResolvedValue([]),
  spyOn(api, "listIssues").mockResolvedValue([]),
  spyOn(api, "listProjects").mockResolvedValue([]),
];

afterEach(() => {
  cleanup();
  for (const spy of spies) spy.mockRestore();
});

test("the page asks for the conversation code before a row opens, and an open row whose code does not load says so in its own place, and its message, the rows and a selection stay", async () => {
  const user = userEvent.setup();
  render(
    <MemoryRouter initialEntries={["/agents"]}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <AgentsPage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const list = await screen.findByRole("region", { name: "Agents" });
  const row = within(list)
    .getByRole("heading", { name: "Planner" })
    .closest<HTMLElement>("article");
  if (row === null) throw new Error("no row for Planner");
  expect(resilience.importWhenOnline).toHaveBeenCalledTimes(1);
  const reviewer = within(list).getByRole("checkbox", { name: "Select Reviewer for broadcast" });
  await user.click(reviewer);
  await user.click(within(row).getByRole("button", { name: "Planner" }));
  const field = await within(row).findByRole("textbox", { name: "Comment" });
  await user.click(field);
  await user.paste("Read the spec first");
  expect(within(row).queryByRole("alert")).toBeNull();

  await act(async () => {
    code.reject(new TypeError("Failed to fetch dynamically imported module"));
    await code.promise.catch(() => undefined);
  });

  const alert = await within(row).findByRole("alert");
  expect(alert).toHaveTextContent("Something went wrong in this conversation.");
  expect(within(alert).getByRole("button", { name: "Reload Dispatch" })).toBeVisible();
  expect(within(row).getByRole("textbox", { name: "Comment" })).toBe(field);
  expect(field).toHaveValue("Read the spec first");
  expect(reviewer).toBeChecked();
});
