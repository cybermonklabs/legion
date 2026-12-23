import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useParams } from "react-router-dom";

import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import type { Agent } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentConversationPage } from "./AgentConversationPage";
import * as conversation from "./conversation";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";

const agent: Agent = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/planner",
  held_reason: null,
  host: "planner-host",
  last_activity: null,
  last_seen: Date.now(),
  machine_id: "planner-host",
  open_asks: 0,
  roles: [],
  session_id: SESSION,
  state: "live",
  title: "Planner",
};
const spies = [
  spyOn(api, "listAgents"),
  spyOn(api, "listAgentMessages"),
  spyOn(api, "getMyAgentState"),
  spyOn(conversation, "toThreadMessages"),
];
let sockets: FakeLiveSockets;
let queryClient: QueryClient | undefined;

beforeEach(() => {
  sockets = installFakeLiveSockets();
});

afterEach(() => {
  cleanup();
  for (const spy of spies) spy.mockRestore();
  if (queryClient !== undefined) liveSocketFor(queryClient).close();
  queryClient = undefined;
  sockets.restore();
});

function LiveView() {
  const { sessionId = "" } = useParams<{ sessionId: string }>();
  return <AgentConversationPage front sessionId={sessionId} />;
}

function renderPage() {
  queryClient = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: 0 } },
  });
  return render(
    <MemoryRouter initialEntries={[`/agents/${SESSION}/live`]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route element={<LiveView />} path="/agents/:sessionId/live" />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("a conversation the runtime cannot convert costs the thread, not the page around it", async () => {
  spyOn(api, "listAgents").mockResolvedValue([agent]);
  spyOn(api, "listAgentMessages").mockResolvedValue([]);
  spyOn(api, "getMyAgentState").mockResolvedValue({});
  spyOn(conversation, "toThreadMessages").mockImplementation(() => {
    throw new Error("Unsupported user message part type: reasoning");
  });

  renderPage();

  await waitFor(() => {
    expect(screen.getByText(/Something went wrong in this conversation/)).toBeTruthy();
  });
  expect(screen.getByTestId("agent-conversation")).toBeTruthy();
  expect(screen.getByRole("link", { name: /Agents/ })).toBeTruthy();
  expect(screen.getByRole("combobox", { name: "Delivery mode" })).toBeTruthy();
  expect(screen.getByTestId("agent-composer-footer")).toBeTruthy();
});
