import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";
import { Link, MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom";

import { disarm } from "../../__tests__/armed-press";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import {
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "../../__tests__/live-socket-harness";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRegistry } from "../../__tests__/registry-states";
import {
  installResizeObserver,
  type ResizeControl,
  type WatchedScroll,
  watchScrolls,
} from "../../__tests__/scroll-box";
import { answerAgentStates } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { userAgentStateQuery } from "../../api/queries";
import type { Agent, MessageRead, UserAgentStates } from "../../api/types";
import { armHandOff } from "../../components/focus-place";
import { AgentWorkspaceNavigation, WorkspaceLink } from "../refs/WorkspaceLink";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useAgentWorkspace } from "./agent-workspace";
import * as conversation from "./conversation";
import { liveViewsOf } from "./live-views";
import { LiveViewRoute, MountedLiveViews } from "./MountedLiveViews";
import "./AgentConversationPage";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { FOCUS_PENDING, useWorkspaceFocusFallback } from "./workspace-focus";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const PLANNER = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const REVIEWER = "01a0e090-4848-7473-acc5-fc96e6a646d4";
const TESTER = "01a0e090-4848-7473-acc5-fc96e6a646d5";
const OPEN_ORDER_KEY = "dispatch.agents.open:sami";
const PANE_SHARE_KEY = "dispatch.agents.pane-share:sami";
const LAST_LIVE_KEY = "dispatch.agents.last-live:sami";
const OTHER_LOGIN = "another-reader";
const OTHER_PANE_SHARE_KEY = `dispatch.agents.pane-share:${OTHER_LOGIN}`;

const BAD_TURN = "a-turn-this-build-cannot-read";

function agentOf(sessionId: string, title: string): Agent {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/legion",
    host: "planner-host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "planner-host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "running",
    title,
  };
}

function exchange(session: string, at: string): MessageRead {
  return {
    message: {
      ...messageCorrectionFields(),
      author: { id: "sami", kind: "user" },
      body: "Where is the dashboard?",
      broadcast_id: null,
      created_at: "2026-09-27T21:16:15Z",
      deliveries: [],
      id: `m-${session}`,
      in_reply_to: null,
      issue_key: null,
      reply_block: null,
      target: `session:${session}`,
    },
    replies: [
      {
        ...messageCorrectionFields(),
        author: { id: session, kind: "session" },
        body: "Done: it is at /dash.",
        broadcast_id: null,
        created_at: at,
        deliveries: [],
        id: `r-${session}-${at}`,
        in_reply_to: `m-${session}`,
        issue_key: null,
        reply_block: null,
        target: `session:${session}`,
      },
    ],
  };
}

function assistantFrame(id: string): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at: Date.parse("2026-09-27T21:16:16Z"),
      id,
      parts: [{ text: "Switching to it now.", type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq: 1,
    v: 1,
  };
}

const TOOL_TURN = "a-turn-that-runs-a-tool";

function toolCallFrame(seq: number): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at: Date.parse("2026-09-27T21:16:16Z"),
      id: TOOL_TURN,
      parts: [{ argsText: "{}", toolCallId: "call-1", toolName: "read", type: "tool-call" }],
      role: "assistant",
      streaming: false,
    },
    seq,
    v: 1,
  };
}

function proseFrame(seq: number): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at: Date.parse("2026-09-27T21:16:16Z"),
      id: TOOL_TURN,
      parts: [{ text: "Read the notes.", type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq,
    v: 1,
  };
}

const spies: { mockRestore: () => void }[] = [];
const clients: QueryClient[] = [];
let sockets: FakeLiveSockets;
let resize: ResizeControl;
let areaWidth: number;
let registry: Agent[] = [];
let threads: Record<string, MessageRead[]> = {};

beforeEach(() => {
  sockets = installFakeLiveSockets();
  areaWidth = 807;
  resize = installResizeObserver();
  const rect = Element.prototype.getBoundingClientRect;
  spies.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      if (this.getAttribute("data-testid") === "agent-pane-area") {
        return new DOMRect(0, 0, areaWidth, 900);
      }
      const thread = this.closest<HTMLElement>('[data-testid="agent-thread"]');
      if (thread !== null && (this === thread || this === thread.firstElementChild)) {
        return this === thread
          ? new DOMRect(0, 0, 100, thread.clientHeight)
          : new DOMRect(0, -thread.scrollTop, 100, thread.scrollHeight);
      }
      return rect.call(this);
    })
  );
  registry = [
    agentOf(PLANNER, "Planner"),
    agentOf(REVIEWER, "Reviewer"),
    agentOf(TESTER, "Tester"),
  ];
  threads = {};
});

afterEach(() => {
  cleanup();
  resize.restore();
  window.sessionStorage.removeItem(OPEN_ORDER_KEY);
  window.sessionStorage.removeItem(PANE_SHARE_KEY);
  window.sessionStorage.removeItem(LAST_LIVE_KEY);
  window.sessionStorage.removeItem(`dispatch.agents.open:${OTHER_LOGIN}`);
  window.sessionStorage.removeItem(`dispatch.agents.last-live:${OTHER_LOGIN}`);
  window.sessionStorage.removeItem(OTHER_PANE_SHARE_KEY);
  for (const spy of spies.splice(0)) spy.mockRestore();
  for (const client of clients.splice(0)) liveSocketFor(client).close();
  sockets.restore();
  window.__dispatchLiveViews = undefined;
});

function mockDispatch(agentState: UserAgentStates = {}): Mock<typeof api.putAgentState> {
  const putAgentState = answerAgentStates().mockImplementation(async (_session, input) => ({
    cleared_before: input.cleared_before ?? undefined,
    read_through: input.read_through ?? undefined,
    unread_replies: 0,
  }));
  const { listAgentStates, listAgents } = answerRegistry(() => registry);
  spies.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "sami" }),
    listAgents,
    listAgentStates,
    spyOn(api, "listAgentMessages").mockImplementation(async (session) => threads[session] ?? []),
    spyOn(api, "getMyAgentState").mockResolvedValue(agentState),
    putAgentState
  );
  return putAgentState;
}

function Shell({ login }: { login: string }): ReactNode {
  const workspace = useAgentWorkspace(login, false);
  const navigate = useNavigate();
  const { pathname, search } = useLocation();
  return (
    <AgentWorkspaceNavigation.Provider value={workspace.navigation}>
      <nav aria-label="Test navigation">
        <Link to="/agents">Leave for Agents</Link>
        <WorkspaceLink to={`/agents/${PLANNER}/live`}>Open Planner</WorkspaceLink>
        <WorkspaceLink to={`/agents/${REVIEWER}/live`}>Open Reviewer</WorkspaceLink>
        <WorkspaceLink to={`/agents/${TESTER}/live`}>Open Tester</WorkspaceLink>
        <button onClick={() => navigate(-1)} type="button">
          Back
        </button>
      </nav>
      <output data-testid="address">
        {pathname}
        {search}
      </output>
      <Routes>
        <Route element={<h1>Agents</h1>} path="/agents" />
        <Route element={<LiveViewRoute />} path="/agents/:sessionId/live" />
        <Route element={<LiveViewRoute />} path="/agents/workspace" />
      </Routes>
      <MountedLiveViews
        collapsed={false}
        compact={false}
        onCollapsedChange={() => {}}
        onSheetClose={() => {}}
        onWidthChange={() => {}}
        sheetOpen={false}
        width={240}
        workspace={workspace}
      />
    </AgentWorkspaceNavigation.Provider>
  );
}

function renderShell(at: string, prepare?: (client: QueryClient) => void) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: 0 } },
  });
  clients.push(queryClient);
  prepare?.(queryClient);
  const tree = (login: string) => (
    <MemoryRouter initialEntries={["/agents", at]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <Shell login={login} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const { rerender } = render(tree("sami"));
  return { queryClient, rerenderForLogin: (login: string) => rerender(tree(login)) };
}

function mountedSessions(): string[] {
  return screen
    .queryAllByTestId("agent-live-view")
    .map((view) => view.getAttribute("data-session-id") ?? "");
}

function viewOf(sessionId: string): HTMLElement {
  const view = screen
    .queryAllByTestId("agent-live-view")
    .find((candidate) => candidate.getAttribute("data-session-id") === sessionId);
  if (view === undefined) throw new Error(`no live view of ${sessionId} is on the page`);
  return view;
}

function openSocket(): FakeLiveSocket {
  const socket = sockets.latest();
  act(() => socket.open());
  return socket;
}

function watched(socket: FakeLiveSocket): string[] {
  return socket
    .subscribes()
    .flatMap((frame) => (frame.view.kind === "agent" ? [frame.view.session_id] : []));
}

function dropped(socket: FakeLiveSocket): string[] {
  const sessions = new Map<string, string>();
  for (const frame of socket.subscribes()) {
    if (frame.view.kind === "agent") sessions.set(frame.sub, frame.view.session_id);
  }
  return socket.unsubscribes().flatMap((frame) => {
    const session = sessions.get(frame.sub);
    return session === undefined ? [] : [session];
  });
}

function subscriptionOf(socket: FakeLiveSocket, session: string): string {
  const sent = socket
    .subscribes()
    .filter((frame) => frame.view.kind === "agent" && frame.view.session_id === session)
    .at(-1);
  if (sent === undefined) throw new Error(`no live view of ${session} was subscribed`);
  return sent.sub;
}

function replay(socket: FakeLiveSocket, session: string, frames: readonly AgentStreamFrame[]) {
  const sub = subscriptionOf(socket, session);
  act(() => {
    socket.receive({
      type: "agent",
      sub,
      event: "replay",
      data: { earlier: null, frames, session_id: session, v: 1 },
    });
  });
}

function stream(socket: FakeLiveSocket, session: string, frame: AgentStreamFrame) {
  socket.receive({
    type: "agent",
    sub: subscriptionOf(socket, session),
    event: "frame",
    data: frame,
  });
}

function setWindowWidth(width: number): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  act(() => window_.happyDOM.setViewport({ width }));
  return () => act(() => window_.happyDOM.setViewport({ width: was }));
}

function layOutTranscript(thread: HTMLElement): (top: number) => void {
  let at = 0;
  Object.defineProperties(thread, {
    clientHeight: { configurable: true, get: () => 500 },
    scrollHeight: { configurable: true, get: () => 2000 },
    scrollTop: {
      configurable: true,
      get: () => at,
      set: (value: number) => {
        at = Math.min(Math.max(value, 0), 1500);
      },
    },
  });
  return (top) => {
    act(() => {
      thread.scrollTop = top;
      thread.dispatchEvent(new Event("scroll"));
    });
  };
}

async function focusSideControl(): Promise<HTMLElement> {
  mockDispatch();
  window.sessionStorage.setItem(OPEN_ORDER_KEY, JSON.stringify([PLANNER, REVIEWER]));
  renderShell(`/agents/${PLANNER}/live`);
  const side = await within(viewOf(PLANNER)).findByRole("button", {
    name: "Open next agent to the side",
  });
  expect(side).toBeEnabled();
  act(() => side.focus());
  expect(side).toHaveFocus();
  return side;
}

function readMarks(
  putAgentState: Mock<typeof api.putAgentState>
): [string, string | null | undefined][] {
  return putAgentState.mock.calls.map(([session, input]) => [session, input.read_through]);
}

test("a live address opens that session's view, in front of everything else", async () => {
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`);

  await screen.findByTestId("agent-conversation");
  const view = viewOf(PLANNER);
  expect(view.getAttribute("data-front")).toBe("true");
  expect(view.getAttribute("aria-hidden")).toBeNull();
  await waitFor(() => expect(document.title).toContain("Planner"));
  expect(watched(openSocket())).toEqual([PLANNER]);
});

test("leaving a live view hides it but keeps it watching, and coming back costs no new watch", async () => {
  const user = userEvent.setup();
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  const socket = openSocket();

  await user.click(screen.getByRole("link", { name: "Leave for Agents" }));
  await screen.findByRole("heading", { name: "Agents" });

  const lingering = viewOf(PLANNER);
  expect(lingering.getAttribute("data-front")).toBe("false");
  expect(lingering.getAttribute("aria-hidden")).toBe("true");
  expect(within(lingering).getByTestId("agent-conversation")).toBeTruthy();
  expect(dropped(socket)).toEqual([]);

  await user.click(screen.getByRole("link", { name: "Open Planner" }));
  await waitFor(() => expect(viewOf(PLANNER).getAttribute("data-front")).toBe("true"));
  expect(watched(socket)).toEqual([PLANNER]);
});

test("opening a third live view puts the first to sleep, where it renders nothing", async () => {
  const user = userEvent.setup();
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  const socket = openSocket();

  await user.click(screen.getByRole("link", { name: "Open Reviewer" }));
  await waitFor(() => expect(mountedSessions()).toEqual([PLANNER, REVIEWER]));

  await user.click(screen.getByRole("link", { name: "Open Tester" }));
  await waitFor(() => expect(mountedSessions()).toEqual([REVIEWER, TESTER]));
  expect(screen.queryAllByTestId("agent-conversation")).toHaveLength(2);
  await waitFor(() => expect(dropped(socket)).toEqual([PLANNER]));
  expect(watched(socket)).toEqual([PLANNER, REVIEWER, TESTER]);
});

test("only the view in front marks the session's replies read", async () => {
  const user = userEvent.setup();
  threads[PLANNER] = [exchange(PLANNER, "2026-09-27T21:20:28Z")];
  threads[REVIEWER] = [exchange(REVIEWER, "2026-09-27T21:20:28Z")];
  const putAgentState = mockDispatch({
    [PLANNER]: { unread_replies: 1 },
    [REVIEWER]: { unread_replies: 1 },
  });
  const { queryClient } = renderShell(`/agents/${PLANNER}/live`);
  await waitFor(() =>
    expect(readMarks(putAgentState)).toEqual([[PLANNER, "2026-09-27T21:20:28Z"]])
  );

  await user.click(screen.getByRole("link", { name: "Open Reviewer" }));
  await waitFor(() =>
    expect(readMarks(putAgentState)).toContainEqual([REVIEWER, "2026-09-27T21:20:28Z"])
  );

  threads[PLANNER] = [exchange(PLANNER, "2026-09-27T21:31:00Z")];
  threads[REVIEWER] = [exchange(REVIEWER, "2026-09-27T21:31:00Z")];
  await act(async () => {
    queryClient.setQueryData<UserAgentStates>(userAgentStateQuery().queryKey, {
      [PLANNER]: { unread_replies: 1 },
      [REVIEWER]: { unread_replies: 1 },
    });
    await queryClient.invalidateQueries({ queryKey: ["agents"] });
  });

  await waitFor(() =>
    expect(readMarks(putAgentState)).toContainEqual([REVIEWER, "2026-09-27T21:31:00Z"])
  );
  expect(readMarks(putAgentState)).not.toContainEqual([PLANNER, "2026-09-27T21:31:00Z"]);
});

test("a lingering view leaves the tab's name to the view in front", async () => {
  const user = userEvent.setup();
  mockDispatch();
  const { queryClient } = renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  await waitFor(() => expect(document.title).toContain("Planner"));

  await user.click(screen.getByRole("link", { name: "Open Reviewer" }));
  await waitFor(() => expect(document.title).toContain("Reviewer"));

  registry = registry.map((agent) =>
    agent.session_id === PLANNER ? { ...agent, title: "Planner on INFRA-9" } : agent
  );
  await act(async () => {
    await queryClient.invalidateQueries({ queryKey: ["agent-states"] });
  });

  await waitFor(() =>
    expect(
      within(within(viewOf(PLANNER)).getByTestId("agent-view-header")).getByText(
        /Planner on INFRA-9/
      )
    ).toBeTruthy()
  );
  expect(document.title).toContain("Reviewer");
  expect(document.title).not.toContain("INFRA-9");
});

test("a view that throws takes itself down and leaves the other view and the shell standing", async () => {
  const user = userEvent.setup();
  mockDispatch();
  const settingsView = conversation.sessionSettingsView;
  spies.push(
    spyOn(conversation, "sessionSettingsView").mockImplementation((state, responding, replays) => {
      if (state.messages.some((turn) => turn.id === BAD_TURN)) {
        throw new Error("a frame this build cannot read");
      }
      return settingsView(state, responding, replays);
    })
  );
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  const socket = openSocket();

  await user.click(screen.getByRole("link", { name: "Open Reviewer" }));
  await waitFor(() => expect(mountedSessions()).toEqual([PLANNER, REVIEWER]));
  replay(socket, REVIEWER, [assistantFrame(BAD_TURN)]);

  await waitFor(() =>
    expect(
      within(viewOf(REVIEWER)).getByText(/Something went wrong in this live view/)
    ).toBeTruthy()
  );
  expect(within(viewOf(REVIEWER)).queryByTestId("agent-conversation")).toBeNull();
  expect(within(viewOf(PLANNER)).getByTestId("agent-conversation")).toBeTruthy();
  expect(screen.getByRole("link", { name: "Open Tester" })).toBeTruthy();
});

const column = () => within(screen.getByTestId("open-agents-column"));

test("a split marks both conversations read and gives the tab title to the keyboard's pane", async () => {
  const user = userEvent.setup();
  threads[PLANNER] = [exchange(PLANNER, "2026-09-27T21:20:28Z")];
  threads[REVIEWER] = [exchange(REVIEWER, "2026-09-27T21:20:28Z")];
  const putAgentState = mockDispatch({
    [PLANNER]: { unread_replies: 1 },
    [REVIEWER]: { unread_replies: 1 },
  });
  renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
  await waitFor(() => expect(readMarks(putAgentState)).toHaveLength(2));
  expect(readMarks(putAgentState)).toContainEqual([PLANNER, "2026-09-27T21:20:28Z"]);
  expect(readMarks(putAgentState)).toContainEqual([REVIEWER, "2026-09-27T21:20:28Z"]);
  expect(document.title).toContain("Planner");

  await user.keyboard("l");
  expect(viewOf(REVIEWER)).toHaveFocus();
  expect(document.title).toContain("Reviewer");
  const composer = within(within(viewOf(REVIEWER)).getByTestId("agent-composer")).getByRole(
    "textbox"
  );
  await user.type(composer, "jkoswhl");
  expect(composer).toHaveValue("jkoswhl");
  expect(viewOf(REVIEWER)).toHaveAttribute("data-pane", "right");
  expect(viewOf(PLANNER)).toHaveAttribute("data-pane", "left");
});

test("a pane swap keeps both DOM nodes and drafts, and closing left promotes right without a history entry", async () => {
  const user = userEvent.setup();
  mockDispatch({ [PLANNER]: { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 0 } });
  renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
  const planner = viewOf(PLANNER);
  const reviewer = viewOf(REVIEWER);
  const plannerBox = await within(planner).findByRole("textbox");
  const reviewerBox = await within(reviewer).findByRole("textbox");
  await user.type(reviewerBox, "Right draft");
  await user.type(plannerBox, "Left draft");
  await user.click(within(planner).getByRole("button", { name: "Move to right pane" }));
  expect(viewOf(PLANNER)).toBe(planner);
  expect(viewOf(REVIEWER)).toBe(reviewer);
  expect(plannerBox).toHaveValue("Left draft");
  expect(reviewerBox).toHaveValue("Right draft");
  expect(planner).toHaveAttribute("data-pane", "right");
  expect(screen.getByTestId("address")).toHaveTextContent(
    `/agents/${REVIEWER}/live?beside=${PLANNER}`
  );

  await user.click(within(reviewer).getByRole("button", { name: "Close left pane" }));
  expect(viewOf(PLANNER)).toBe(planner);
  expect(planner).toHaveAttribute("data-pane", "left");
  expect(planner).toHaveFocus();
  expect(document.title).toContain("Planner");
  expect(column().queryByRole("link", { name: "Reviewer" })).not.toBeInTheDocument();
  expect(screen.getByTestId("address")).toHaveTextContent(`/agents/${PLANNER}/live`);
  await user.click(screen.getByRole("button", { name: "Back" }));
  expect(screen.getByTestId("address")).toHaveTextContent("/agents");
  expect(screen.queryByTestId("open-agents-column")).not.toBeInTheDocument();
});

test("normal live links replace the active pane, and narrowing sleeps the right view but keeps its row", async () => {
  const user = userEvent.setup();
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  const socket = openSocket();
  await user.keyboard("l");
  await user.click(screen.getByRole("link", { name: "Open Tester" }));
  await waitFor(() => expect(watched(socket)).toEqual([PLANNER, REVIEWER, TESTER]));
  expect(dropped(socket)).toEqual([REVIEWER]);
  expect(viewOf(TESTER)).toHaveAttribute("data-pane", "right");
  expect(viewOf(PLANNER)).toHaveAttribute("data-pane", "left");

  act(() => viewOf(TESTER).focus());
  expect(viewOf(TESTER)).toHaveFocus();
  const restoreWidth = setWindowWidth(window.innerWidth - 4);
  try {
    areaWidth = 803;
    resize.resize(screen.getByTestId("agent-pane-area"));
    await waitFor(() => expect(dropped(socket)).toEqual([REVIEWER, TESTER]));
    expect(mountedSessions()).toEqual([PLANNER]);
    expect(viewOf(PLANNER)).toHaveFocus();
  } finally {
    restoreWidth();
  }
  expect(column().getByRole("link", { name: "Tester" }).closest("li")).toHaveAttribute(
    "data-view-state",
    "asleep"
  );
  expect(screen.getByTestId("address")).toHaveTextContent(`/agents/${PLANNER}/live`);
  const split = screen.getByRole("button", { name: "Open next agent to the side" });
  expect(split).toBeDisabled();
  expect(split).toHaveAttribute("title", "The window is too narrow for two views.");
});

test("a live frame that takes the focused tool call away leaves the focus on the body and scrolls nothing", async () => {
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  const socket = openSocket();
  replay(socket, PLANNER, [toolCallFrame(1)]);
  const toolCall = await within(viewOf(PLANNER)).findByTestId("agent-tool-call");
  const call = within(toolCall).getByRole("button");
  act(() => call.focus());
  expect(call).toHaveFocus();
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  try {
    await act(async () => stream(socket, PLANNER, proseFrame(2)));
    expect(within(viewOf(PLANNER)).queryByTestId("agent-tool-call")).toBeNull();
    expect(call.isConnected).toBe(false);
    await afterFrameAndTasks();

    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);
  } finally {
    stopWatching();
  }
});

test("a resize with unchanged pane dimensions does not excuse a later live frame and layout change", async () => {
  mockDispatch();
  areaWidth = 804;
  renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
  await within(viewOf(PLANNER)).findByTestId("agent-conversation");
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  const socket = openSocket();
  replay(socket, PLANNER, [toolCallFrame(1)]);
  const toolCall = await within(viewOf(PLANNER)).findByTestId("agent-tool-call");
  const call = within(toolCall).getByRole("button");
  const area = screen.getByTestId("agent-pane-area");
  act(() => call.focus());
  expect(call).toHaveFocus();
  expect(area.getBoundingClientRect().width).toBe(804);
  const restoreWidth = setWindowWidth(window.innerWidth - 16);
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  try {
    resize.resize(area);
    await afterFrameAndTasks();
    expect(area.getBoundingClientRect().width).toBe(804);
    expect(call).toHaveFocus();

    await act(async () => stream(socket, PLANNER, proseFrame(2)));
    expect(within(viewOf(PLANNER)).queryByTestId("agent-tool-call")).toBeNull();
    expect(call.isConnected).toBe(false);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);

    areaWidth = 850;
    resize.resize(area);
    await afterFrameAndTasks();
    expect(area.getBoundingClientRect().width).toBe(850);
    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);
  } finally {
    stopWatching();
    restoreWidth();
  }
});

test("a resize-caused loss waits for its target after the resize settles", async () => {
  function Workspace({ removed, ready }: { removed: boolean; ready: boolean }): ReactNode {
    const root = useRef<HTMLDivElement>(null);
    const target = useRef<HTMLDivElement>(null);
    useWorkspaceFocusFallback(
      root,
      undefined,
      { area: root, areaWidth: 0, focusOnNarrowing: () => {}, shown: true },
      () => {
        return ready ? target.current : FOCUS_PENDING;
      }
    );
    return (
      <div ref={root}>
        {removed ? null : <button type="button">Resizing source</button>}
        {ready ? <div data-testid="resize-target" ref={target} tabIndex={-1} /> : null}
      </div>
    );
  }
  const { rerender } = render(<Workspace ready={false} removed={false} />);
  const source = screen.getByRole("button", { name: "Resizing source" });
  act(() => source.focus());
  expect(source).toHaveFocus();
  const restoreWidth = setWindowWidth(window.innerWidth - 16);
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  try {
    rerender(<Workspace ready={false} removed />);
    expect(source.isConnected).toBe(false);
    resize.resize();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);

    rerender(<Workspace ready removed />);
    await afterFrameAndTasks();
    expect(screen.getByTestId("resize-target")).toHaveFocus();
    expect(scrolls).toEqual([]);
  } finally {
    stopWatching();
    restoreWidth();
  }
});

test("Enter on Jump to latest, which goes as it answers, hands the focus to its pane", async () => {
  const user = userEvent.setup();
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  replay(openSocket(), PLANNER, [assistantFrame("a-turn-to-read-back-from")]);
  const view = within(viewOf(PLANNER));
  await view.findByText("Switching to it now.");
  const scrollThreadTo = layOutTranscript(view.getByTestId("agent-thread"));
  scrollThreadTo(1500);
  scrollThreadTo(200);
  const jump = await view.findByTestId("jump-to-latest");
  act(() => jump.focus());
  try {
    await user.keyboard("{Enter}");
    await waitFor(() => expect(view.queryByTestId("jump-to-latest")).toBeNull());
    await waitFor(() => expect(viewOf(PLANNER)).toHaveFocus());
  } finally {
    disarm();
  }
});

test("a narrower window that disables Open next agent to the side hands its focus to the pane", async () => {
  const side = await focusSideControl();
  const restoreWidth = setWindowWidth(window.innerWidth - 4);
  try {
    areaWidth = 803;
    resize.resize(screen.getByTestId("agent-pane-area"));
    expect(side).toBeDisabled();
    await afterFrameAndTasks();

    expect(viewOf(PLANNER)).toHaveFocus();
  } finally {
    restoreWidth();
  }
});

test("a narrower window whose pane area commits after a frame and a task still hands the focus of the Open next agent to the side it disabled to the pane", async () => {
  const side = await focusSideControl();
  const restoreWidth = setWindowWidth(window.innerWidth - 4);
  try {
    await afterFrameAndTasks();
    expect(side).toHaveFocus();
    areaWidth = 803;
    resize.resize(screen.getByTestId("agent-pane-area"));
    expect(side).toBeDisabled();
    await afterFrameAndTasks();

    expect(viewOf(PLANNER)).toHaveFocus();
  } finally {
    restoreWidth();
  }
});

test("a narrower window whose resize event comes after the commit that disabled Open next agent to the side hands its focus to the pane, and excuses no later live frame", async () => {
  const side = await focusSideControl();
  const socket = openSocket();
  const happyWindow = window as unknown as { innerWidth: number | null };
  const narrower = window.innerWidth - 4;
  happyWindow.innerWidth = narrower;
  let restoreWidth = () => {};
  try {
    areaWidth = 803;
    resize.resize(screen.getByTestId("agent-pane-area"));
    expect(side).toBeDisabled();
    await afterFrameAndTasks();
    expect(viewOf(PLANNER)).toHaveFocus();

    replay(socket, PLANNER, [toolCallFrame(1)]);
    const toolCall = await within(viewOf(PLANNER)).findByTestId("agent-tool-call");
    const call = within(toolCall).getByRole("button");
    act(() => call.focus());
    expect(call).toHaveFocus();
    happyWindow.innerWidth = null;
    restoreWidth = setWindowWidth(narrower);
    resize.resize(screen.getByTestId("agent-pane-area"));
    await afterFrameAndTasks();
    expect(call).toHaveFocus();

    await act(async () => stream(socket, PLANNER, proseFrame(2)));
    expect(within(viewOf(PLANNER)).queryByTestId("agent-tool-call")).toBeNull();
    expect(call.isConnected).toBe(false);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);
  } finally {
    happyWindow.innerWidth = null;
    restoreWidth();
  }
});

test("a pane area that narrows in a window of the same width leaves the focus on the Open next agent to the side it disabled", async () => {
  const side = await focusSideControl();
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  try {
    areaWidth = 803;
    resize.resize(screen.getByTestId("agent-pane-area"));
    expect(side).toBeDisabled();
    await afterFrameAndTasks();

    expect(document.activeElement).toBe(side);
    expect(scrolls).toEqual([]);
  } finally {
    stopWatching();
  }
});

test("a pane area that narrows in a window of the same width and takes away the focused right pane leaves the focus on the body and scrolls nothing", async () => {
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
  await within(viewOf(PLANNER)).findByTestId("agent-conversation");
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  const right = viewOf(REVIEWER);
  expect(right).toHaveAttribute("data-pane", "right");
  act(() => right.focus());
  expect(right).toHaveFocus();
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  try {
    areaWidth = 803;
    resize.resize(screen.getByTestId("agent-pane-area"));
    await waitFor(() => expect(mountedSessions()).toEqual([PLANNER]));
    expect(right.isConnected).toBe(false);
    expect(viewOf(PLANNER)).toHaveAttribute("data-pane", "left");
    await afterFrameAndTasks();

    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);
  } finally {
    stopWatching();
  }
});

test("a press armed at the workspace's root, as Shift+S arms it, hands the right pane's focus to the left pane once the pane area it narrowed commits a frame and a task later", async () => {
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
  await within(viewOf(PLANNER)).findByTestId("agent-conversation");
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  const right = viewOf(REVIEWER);
  act(() => right.focus());
  expect(right).toHaveFocus();
  const area = screen.getByTestId("agent-pane-area");
  const region = area.parentElement;
  if (region === null) throw new Error("the pane area has no workspace root around it");
  try {
    await act(async () => {
      armHandOff(right, region);
      areaWidth = 803;
      resize.resize(area);
      await frameAndTasks();
    });
    await waitFor(() => expect(mountedSessions()).toEqual([PLANNER]));
    expect(viewOf(PLANNER)).toHaveFocus();
  } finally {
    disarm();
  }
});

test("a press armed at the workspace's root, as Shift+S arms it, hands the focus of the open column's Open to the side it disabled to the left pane once the pane area it narrowed commits a frame and a task later", async () => {
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
  await within(viewOf(PLANNER)).findByTestId("agent-conversation");
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  const split = await column().findByRole("button", { name: "Open Planner to the side" });
  expect(split).toBeEnabled();
  act(() => viewOf(PLANNER).focus());
  act(() => split.focus());
  expect(split).toHaveFocus();
  const area = screen.getByTestId("agent-pane-area");
  const region = area.parentElement;
  if (region === null) throw new Error("the pane area has no workspace root around it");
  try {
    await act(async () => {
      armHandOff(split, region);
      areaWidth = 803;
      resize.resize(area);
      await frameAndTasks();
    });
    expect(split).toBeDisabled();
    await waitFor(() => expect(mountedSessions()).toEqual([PLANNER]));
    expect(viewOf(PLANNER)).toHaveFocus();
  } finally {
    disarm();
  }
});

test("reload restores the open order and pane share while keyboard reorder does not change the address", async () => {
  const user = userEvent.setup();
  mockDispatch();
  areaWidth = 1500;
  window.sessionStorage.setItem(OPEN_ORDER_KEY, JSON.stringify([REVIEWER, TESTER, PLANNER]));
  window.sessionStorage.setItem(PANE_SHARE_KEY, "0.7");
  const path = `/agents/${PLANNER}/live?beside=${REVIEWER}`;
  renderShell(path);
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  expect(
    column()
      .getAllByTestId("open-agent-row")
      .map((row) => row.dataset.openAgent)
  ).toEqual([REVIEWER, TESTER, PLANNER]);
  const divider = screen.getByRole("separator", { name: "Resize agent panes" });
  expect(divider).toHaveAttribute("aria-valuetext", "70% left pane");
  act(() => divider.focus());
  await user.keyboard("{ArrowLeft}");
  expect(Number(window.sessionStorage.getItem(PANE_SHARE_KEY))).toBeLessThan(0.7);
  await user.keyboard("j{Shift>}J{/Shift}");
  expect(
    column()
      .getAllByTestId("open-agent-row")
      .map((row) => row.dataset.openAgent)
  ).toEqual([TESTER, REVIEWER, PLANNER]);
  expect(screen.getByTestId("address")).toHaveTextContent(path);
});

test("a mounted workspace uses the new login's divider share", async () => {
  mockDispatch();
  areaWidth = 1500;
  window.sessionStorage.setItem(PANE_SHARE_KEY, "0.7");
  window.sessionStorage.setItem(OTHER_PANE_SHARE_KEY, "0.35");
  const { rerenderForLogin } = renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  const divider = screen.getByRole("separator", { name: "Resize agent panes" });
  expect(divider).toHaveAttribute("aria-valuetext", "70% left pane");

  rerenderForLogin(OTHER_LOGIN);
  expect(divider).toHaveAttribute("aria-valuetext", "35% left pane");
  rerenderForLogin("sami");
  expect(divider).toHaveAttribute("aria-valuetext", "70% left pane");
});

test("the workspace address opens the first row when this tab has no last assignment", async () => {
  mockDispatch();
  window.sessionStorage.setItem(OPEN_ORDER_KEY, JSON.stringify([REVIEWER, PLANNER]));
  renderShell("/agents/workspace");
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  expect(mountedSessions()).toEqual([REVIEWER]);
  expect(screen.getByTestId("address")).toHaveTextContent(`/agents/${REVIEWER}/live`);
});

test("the workspace address does not carry another login's last pane into this login", async () => {
  mockDispatch();
  window.sessionStorage.setItem(OPEN_ORDER_KEY, JSON.stringify([REVIEWER]));
  renderShell("/agents/workspace", (client) => {
    const views = liveViewsOf(client);
    views.restore(OTHER_LOGIN);
    views.show(PLANNER);
  });
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  expect(mountedSessions()).toEqual([REVIEWER]);
  expect(screen.getByTestId("address")).toHaveTextContent(`/agents/${REVIEWER}/live`);
  expect(JSON.parse(window.sessionStorage.getItem(OPEN_ORDER_KEY) ?? "[]")).toEqual([REVIEWER]);
});
