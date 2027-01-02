import { afterEach, beforeAll, beforeEach, expect, spyOn } from "bun:test";
import type { Agent, AgentConversationRead, Message } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes, useParams } from "react-router-dom";
import { agentRow } from "../../__tests__/comment-fixture";
import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRegistry, type RegistrySpies } from "../../__tests__/registry-states";
import { answerAgentStates } from "../../__tests__/send-answers";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { AgentConversationPage } from "../agent-view/AgentConversationPage";
import { useAgentWorkspace } from "../agent-view/agent-workspace";
import { liveViewsOf } from "../agent-view/live-views";
import { AgentRowDetails } from "../agents/AgentRowDetails";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentWorkspaceNavigation } from "../refs/WorkspaceLink";
import { plannerAgentRow } from "../threads/replies-fixture";
import { AskAssignWritesProvider } from "./AssignToMe";
import { ThreadRowCard } from "./ThreadRowCard";
import { AskSnoozeWritesProvider } from "./useAskSnooze";

const REASON = /advertises no delivery mode/;

const SESSIONS = {
  "no mode": { capabilities: [], state: "live" },
  normal: { capabilities: ["aside", "btw", "steer"], state: "live" },
  stopped: { capabilities: [], from_record: true, state: "stopped" },
} as const satisfies Record<string, Pick<Agent, "capabilities" | "from_record" | "state">>;

type Kind = keyof typeof SESSIONS;
type Surface = "Inbox conversation" | "Agents row" | "live view";

const SURFACES: readonly Surface[] = ["Inbox conversation", "Agents row", "live view"];
const ROWS = SURFACES.flatMap((surface) =>
  (Object.keys(SESSIONS) as Kind[]).map((kind) => ({
    count: kind === "no mode" ? 1 : 0,
    described: kind === "no mode" && surface !== "live view",
    kind,
    surface,
  }))
);

function session(kind: Kind): Agent {
  return {
    ...SESSIONS[kind],
    capabilities: [...SESSIONS[kind].capabilities],
    dir: "/work",
    host: "box",
    last_activity: "2026-10-12T00:00:00Z",
    last_seen: Date.now(),
    machine_id: "box",
    open_asks: 0,
    roles: [],
    session_id: "planner",
    title: "Planner",
  };
}

const opening: Message = {
  author: { id: "alice", kind: "user" },
  body: "Have a look",
  broadcast_id: null,
  created_at: "2026-10-12T00:00:00Z",
  deliveries: [],
  ...messageCorrectionFields(),
  id: "message-1",
  in_reply_to: null,
  issue_key: null,
  reply_block: null,
  target: "session:planner",
};
const conversation: AgentConversationRead[] = [{ message: opening, replies: [] }];

const restores: { mockRestore: () => void }[] = [];
const clients: QueryClient[] = [];
let sockets: FakeLiveSockets;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  sockets = installFakeLiveSockets();
});

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
  for (const client of clients.splice(0)) {
    liveViewsOf(client).signOut("alice");
    liveSocketFor(client).close();
  }
  sockets.restore();
  window.localStorage.clear();
  window.sessionStorage.clear();
});

function answerDispatch(agent: Agent): RegistrySpies {
  const registry = answerRegistry([agent]);
  restores.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    registry.listAgents,
    registry.listAgentStates,
    spyOn(api, "listAgentComments").mockResolvedValue(conversation.map(agentRow)),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    answerAgentStates().mockResolvedValue({ unread_replies: 0 })
  );
  return registry;
}

function newClient(): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  clients.push(client);
  return client;
}

function LiveView(): ReactNode {
  const { sessionId = "" } = useParams<{ sessionId: string }>();
  const workspace = useAgentWorkspace("alice", false);
  return (
    <AgentWorkspaceNavigation.Provider value={workspace.navigation}>
      <AgentConversationPage front key={sessionId} sessionId={sessionId} />
    </AgentWorkspaceNavigation.Provider>
  );
}

function draw(surface: Surface, agent: Agent): ReactNode {
  switch (surface) {
    case "Inbox conversation":
      return (
        <AskSnoozeWritesProvider>
          <AskAssignWritesProvider>
            <ThreadRowCard thread={plannerAgentRow({ unread_reply_ids: [] })} />
          </AskAssignWritesProvider>
        </AskSnoozeWritesProvider>
      );
    case "Agents row":
      return (
        <AgentRowDetails
          agent={agent}
          expanded
          hidden={false}
          id="planner-row"
          liveAgents={[agent]}
          replyTo={null}
          setReplyTo={() => {}}
        />
      );
    case "live view":
      return (
        <Routes>
          <Route element={<LiveView />} path="/agents/:sessionId/live" />
        </Routes>
      );
  }
}

async function drawn(surface: Surface, kind: Kind): Promise<HTMLElement> {
  const agent = session(kind);
  const registry = answerDispatch(agent);
  render(
    <MemoryRouter initialEntries={[surface === "live view" ? "/agents/planner/live" : "/"]}>
      <QueryClientProvider client={newClient()}>{draw(surface, agent)}</QueryClientProvider>
    </MemoryRouter>
  );
  await waitFor(() => expect(registry.listAgentStates).toHaveBeenCalled());
  const box = await screen.findByRole("textbox", {
    name: surface === "live view" ? /./ : "Comment",
  });
  await act(() => Bun.sleep(50));
  return box;
}

test.each(ROWS)(
  "$surface of a $kind session states why a send fails $count time(s)",
  async ({ count, described, kind, surface }) => {
    const box = await drawn(surface, kind);
    expect(screen.queryAllByText(REASON)).toHaveLength(count);
    if (described) expect(box).toHaveAccessibleDescription(REASON);
  }
);
