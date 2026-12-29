import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useParams } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import type { Agent } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentConversationPage } from "./AgentConversationPage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";

const agent: Agent = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/planner",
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

let sockets: FakeLiveSockets;
let queryClient: QueryClient | undefined;
const spies: { mockRestore(): void }[] = [];

beforeEach(() => {
  sockets = installFakeLiveSockets();
  spies.push(
    spyOn(api, "listAgents").mockResolvedValue([agent]),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({})
  );
});

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  if (queryClient !== undefined) liveSocketFor(queryClient).close();
  queryClient = undefined;
  sockets.restore();
});

function LiveView() {
  const { sessionId = "" } = useParams<{ sessionId: string }>();
  return <AgentConversationPage front sessionId={sessionId} />;
}

function renderPage(): void {
  queryClient = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: 0 } },
  });
  render(
    <MemoryRouter initialEntries={[`/agents/${SESSION}/live`]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route element={<LiveView />} path="/agents/:sessionId/live" />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function replay(frames: readonly unknown[], earlier: string | null): void {
  const socket = sockets.latest();
  act(() => socket.open());
  const sub = socket
    .subscribes()
    .filter((frame) => frame.view.kind === "agent" && frame.view.session_id === SESSION)
    .at(-1)?.sub;
  if (sub === undefined) throw new Error("the page subscribed no live view of the session");
  act(() => {
    socket.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
    socket.receive({
      type: "agent",
      sub,
      event: "replay",
      data: { earlier, frames: frames as AgentStreamFrame[], session_id: SESSION, v: 1 },
    });
  });
}

function historyReads() {
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [],
    kind: "history",
    session_id: SESSION,
    v: 1,
  });
  spies.push(read);
  return read;
}

const listed = { bytes: 68, cursor: '~0:["tie",1,"digest"].signature', mimeType: "image/png" };

const published: unknown[] = [
  {
    kind: "message",
    message: {
      at: 10,
      id: "u10",
      images: [listed],
      imagesOmitted: 1,
      parts: [
        { text: "Here is the screen.", type: "text" },
        { text: "[image]", type: "text" },
        { text: "[image]", type: "text" },
      ],
      role: "user",
      streaming: false,
    },
    seq: 2,
    v: 1,
  },
  {
    kind: "message",
    message: {
      at: 20,
      id: "a20",
      parts: [
        {
          argsText: '{"path":"shot.png"}',
          toolCallId: "call-1",
          toolName: "read",
          type: "tool-call",
        },
      ],
      role: "assistant",
      streaming: false,
    },
    seq: 3,
    v: 1,
  },
  {
    kind: "tool-result",
    result: {
      at: 21,
      images: [{ ...listed, cursor: '~0:["tie-2",1,"digest-2"].signature' }],
      isError: false,
      output: "Read image file [image/png]\n[image]",
      toolCallId: "call-1",
      toolName: "read",
    },
    seq: 4,
    v: 1,
  },
];

test("the page keeps each [image] text of a message and a tool result that list pictures, and reads nothing for them", async () => {
  const user = userEvent.setup();
  const read = historyReads();
  renderPage();
  replay(published, null);

  const message = await screen.findByTestId("agent-message-user");
  expect(message).toHaveTextContent("Here is the screen.");
  expect(within(message).getAllByText("[image]")).toHaveLength(2);
  const row = screen.getByTestId("agent-tool-call");
  await user.click(within(row).getByRole("button"));
  expect(within(row).getByTestId("agent-tool-result").textContent?.trim()).toBe(
    "Read image file [image/png]\n[image]"
  );
  await afterFrameAndTasks();
  await afterFrameAndTasks();
  expect(read).not.toHaveBeenCalled();
});

test("the same page reads the history when a replay names an earlier page and the person asks for it", async () => {
  const user = userEvent.setup();
  const read = historyReads();
  renderPage();
  replay(published, "before u10");

  await user.click(await screen.findByRole("button", { name: "Load earlier turns" }));
  expect(read.mock.calls.map((call) => call[1])).toEqual(["before u10"]);
});
