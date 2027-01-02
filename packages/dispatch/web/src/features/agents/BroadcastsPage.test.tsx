import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Agent } from "@legion/contracts";
import type { BroadcastSummary } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { BroadcastsPage } from "./BroadcastsPage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const planner: Agent = {
  capabilities: ["steer"],
  dir: "/workspaces/planner",
  host: "build-host",
  last_activity: null,
  last_seen: Date.now(),
  machine_id: "build-host",
  open_asks: 0,
  roles: [],
  session_id: "planner-session",
  state: "live",
  title: "Planner",
};

const sent: BroadcastSummary = {
  author: { id: "planner-session", kind: "session" },
  body: "Report status.",
  created_at: new Date().toISOString(),
  delivery: "steer",
  id: "broadcast-1",
  recipients: 2,
  replies: 1,
};

const renderPage = () =>
  render(
    <MemoryRouter>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <BroadcastsPage />
      </QueryClientProvider>
    </MemoryRouter>
  );

test("a broadcast row draws its session sender outside the row's link", async () => {
  const listBroadcasts = spyOn(api, "listBroadcasts").mockResolvedValue({ rows: [sent], total: 1 });
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([planner]));
  const view = renderPage();
  try {
    const row = await screen.findByRole("listitem");
    const rowLink = within(row).getByRole("link", { name: /1 of 2 answered/ });
    expect(rowLink.getAttribute("href")).toBe("/agents/broadcasts/broadcast-1");
    const sender = await within(row).findByRole("link", { name: "Planner" });
    expect(sender.getAttribute("href")).toBe("/agents/planner-session/live");
    expect(rowLink.contains(sender)).toBe(false);
    expect(sender.contains(rowLink)).toBe(false);
    const agent = row.querySelector('[data-agent-name="planner-session"]');
    await waitFor(() => expect(agent?.getAttribute("data-agent-state")).toBe("running"));
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    listBroadcasts.mockRestore();
  }
});

test.each([
  [1, 0],
  [61, 1],
])("the page of one broadcast of %i says so %i times", async (total, said) => {
  const listBroadcasts = spyOn(api, "listBroadcasts").mockResolvedValue({ rows: [sent], total });
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([planner]));
  const view = renderPage();
  try {
    await screen.findByRole("listitem");
    expect(screen.queryAllByText(`These are the newest 1 of ${total} broadcasts.`)).toHaveLength(
      said
    );
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    listBroadcasts.mockRestore();
  }
});
