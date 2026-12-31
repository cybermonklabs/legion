import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  type Mock,
  spyOn,
  test,
} from "bun:test";
import type { AgentInterruptResponse, AgentStreamFrame } from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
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
import { answerAgentStates, answerRoute } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { agentMessagesQuery, userAgentStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Agent, MessageRead, UserAgentStates } from "../../api/types";
import { AgentWorkspaceNavigation, WorkspaceLink } from "../refs/WorkspaceLink";
import { KeymapProvider } from "../shell/KeymapProvider";
import { focusPageMain } from "../shell/roving";
import { ShortcutHelp } from "../shell/ShortcutHelp";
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

function assistantFrame(id: string, text = "Switching to it now."): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at: Date.parse("2026-09-27T21:16:16Z"),
      id,
      parts: [{ text, type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq: 1,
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

function mockDispatch(
  agentState: UserAgentStates = {},
  listMessages: typeof api.listAgentMessages = async (session) => threads[session] ?? []
): Mock<typeof api.putAgentState> {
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
    spyOn(api, "listAgentMessages").mockImplementation(listMessages),
    spyOn(api, "getMyAgentState").mockResolvedValue(agentState),
    putAgentState
  );
  return putAgentState;
}

let shellDraws = 0;

let browserBack = () => {};
let browserForward = () => {};

function Shell({ login }: { login: string }): ReactNode {
  shellDraws += 1;
  const workspace = useAgentWorkspace(login, false);
  const navigate = useNavigate();
  browserBack = () => navigate(-1);
  browserForward = () => navigate(1);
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
      <main tabIndex={-1}>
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
      </main>
    </AgentWorkspaceNavigation.Provider>
  );
}

function renderShell(at: string, prepare?: (client: QueryClient) => void, Client = QueryClient) {
  const queryClient = new Client({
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

function setWindowWidth(width: number): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  act(() => window_.happyDOM.setViewport({ width }));
  return () => act(() => window_.happyDOM.setViewport({ width: was }));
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

test("a mounted workspace hands Stop focus to Delivery mode when a timed-out turn ends", async () => {
  mockDispatch();
  const answer = Promise.withResolvers<AgentInterruptResponse>();
  answerRoute<typeof api.interruptAgent>("POST", "/api/v1/agents/*/interrupts").mockReturnValue(
    answer.promise
  );
  const user = userEvent.setup();
  renderShell(`/agents/${PLANNER}/live`);
  await within(viewOf(PLANNER)).findByTestId("agent-conversation");
  const socket = openSocket();
  replay(socket, PLANNER, [
    { kind: "turn", running: true, seq: 2, stoppable: true, turnId: "turn-1", v: 1 },
  ]);
  const view = within(viewOf(PLANNER));
  const stop = await view.findByRole("button", { name: "Stop" });
  const mode = view.getByRole("combobox", { name: "Delivery mode" });
  try {
    act(() => stop.focus());
    await user.keyboard("{Enter}");
    await view.findByRole("button", { name: "Stopping…" });
    await act(async () =>
      answer.reject(
        new ApiError(409, { cause: "timeout", code: "AGENT_NO_ANSWER", error: "no answer" })
      )
    );
    expect(await view.findByTestId("agent-stop-outcome")).toHaveTextContent(
      "The session did not answer. The turn may still stop."
    );
    await afterFrameAndTasks();
    expect(stop).toHaveFocus();
    act(() =>
      socket.receive({
        type: "agent",
        sub: subscriptionOf(socket, PLANNER),
        event: "frame",
        data: { kind: "turn", running: false, seq: 3, stoppable: true, v: 1 },
      })
    );
    await afterFrameAndTasks();
    expect(stop.isConnected).toBe(false);
    expect(mode.isConnected).toBe(true);
    expect(view.getByRole("combobox", { name: "Delivery mode" })).toBe(mode);
    expect(mode).toHaveFocus();
  } finally {
    disarm();
  }
});

test("a mounted Stop landing leaves focus where the reader moved after its timeout", async () => {
  mockDispatch();
  const answer = Promise.withResolvers<AgentInterruptResponse>();
  answerRoute<typeof api.interruptAgent>("POST", "/api/v1/agents/*/interrupts").mockReturnValue(
    answer.promise
  );
  const user = userEvent.setup();
  renderShell(`/agents/${PLANNER}/live`);
  await within(viewOf(PLANNER)).findByTestId("agent-conversation");
  const socket = openSocket();
  replay(socket, PLANNER, [
    { kind: "turn", running: true, seq: 2, stoppable: true, turnId: "turn-1", v: 1 },
  ]);
  const view = within(viewOf(PLANNER));
  const stop = await view.findByRole("button", { name: "Stop" });
  try {
    act(() => stop.focus());
    await user.keyboard("{Enter}");
    await view.findByRole("button", { name: "Stopping…" });
    await act(async () =>
      answer.reject(
        new ApiError(409, { cause: "timeout", code: "AGENT_NO_ANSWER", error: "no answer" })
      )
    );
    await view.findByTestId("agent-stop-outcome");
    const reader = view.getByRole("textbox");
    act(() => reader.focus());
    act(() =>
      socket.receive({
        type: "agent",
        sub: subscriptionOf(socket, PLANNER),
        event: "frame",
        data: { kind: "turn", running: false, seq: 3, stoppable: true, v: 1 },
      })
    );
    await afterFrameAndTasks();
    expect(stop.isConnected).toBe(false);
    expect(reader).toHaveFocus();
  } finally {
    disarm();
  }
});

test("a focus moved into the only pane draws the shell that holds the workspace no further", async () => {
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`);
  await within(viewOf(PLANNER)).findByTestId("agent-conversation");
  await act(async () => {
    await frameAndTasks();
  });
  const before = shellDraws;
  act(() => viewOf(PLANNER).focus());
  await act(async () => {
    await frameAndTasks();
  });
  expect(viewOf(PLANNER)).toHaveFocus();
  expect(shellDraws).toBe(before);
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

test("a live view left by Back closes the open panel of its context ring, which stays closed when the reader is back", async () => {
  const user = userEvent.setup();
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  const socket = openSocket();
  replay(socket, PLANNER, [
    { contextWindow: 200_000, kind: "context", seq: 1, tokens: 68_000, v: 1 },
  ]);
  await user.click(await screen.findByTestId("agent-context-ring"));
  expect(screen.getByRole("dialog", { name: "Context window" })).toBeInTheDocument();

  act(() => browserBack());
  await screen.findByRole("heading", { name: "Agents" });
  expect(viewOf(PLANNER)).toHaveAttribute("data-front", "false");
  expect(screen.queryByRole("dialog", { name: "Context window" })).toBeNull();

  act(() => browserForward());
  await waitFor(() => expect(viewOf(PLANNER)).toHaveAttribute("data-front", "true"));
  expect(screen.queryByRole("dialog", { name: "Context window" })).toBeNull();
});

test("a live view left by Back closes its open list of delivery modes, which stays closed when the reader is back", async () => {
  const user = userEvent.setup();
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`);
  await user.click(await screen.findByRole("combobox", { name: "Delivery mode" }));
  expect(await screen.findByRole("listbox", { name: "Delivery modes" })).toBeInTheDocument();

  act(() => browserBack());
  await screen.findByRole("heading", { name: "Agents" });
  expect(viewOf(PLANNER)).toHaveAttribute("data-front", "false");
  expect(screen.queryByRole("listbox", { name: "Delivery modes" })).toBeNull();

  act(() => browserForward());
  await waitFor(() => expect(viewOf(PLANNER)).toHaveAttribute("data-front", "true"));
  expect(screen.queryByRole("listbox", { name: "Delivery modes" })).toBeNull();
});

function measurePages(width: (page: HTMLElement) => number): void {
  const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return width(this);
    },
  });
  spies.push({
    mockRestore: () => {
      if (own === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientWidth");
      else Object.defineProperty(HTMLElement.prototype, "clientWidth", own);
    },
  });
}

function paneOf(sessionId: string): HTMLElement | null {
  return viewOf(sessionId).querySelector('[data-testid="agent-activity-pane"]');
}

const ONE_TODO: AgentStreamFrame = {
  entries: [{ content: "Write the parser", status: "in_progress" }],
  kind: "plan",
  seq: 1,
  v: 1,
};

function report(socket: FakeLiveSocket, session: string, frame: AgentStreamFrame): void {
  const sub = subscriptionOf(socket, session);
  act(() => socket.receive({ type: "agent", sub, event: "frame", data: frame }));
}

test("a view in the background takes a change of the activity pane only as it comes back, when it can hold the reader's line", async () => {
  const user = userEvent.setup();
  mockDispatch();
  measurePages(() => 1_000);
  spies.push({ mockRestore: () => window.localStorage.clear() });
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  const socket = openSocket();
  report(socket, PLANNER, ONE_TODO);
  await waitFor(() => expect(paneOf(PLANNER) === null).toBe(false));

  await user.click(screen.getByRole("link", { name: "Open Reviewer" }));
  await waitFor(() => expect(watched(socket)).toEqual([PLANNER, REVIEWER]));
  report(socket, REVIEWER, ONE_TODO);
  await waitFor(() => expect(paneOf(REVIEWER) === null).toBe(false));
  await user.click(within(viewOf(REVIEWER)).getByRole("button", { name: "Activity" }));
  expect(paneOf(REVIEWER) === null).toBe(true);
  expect(paneOf(PLANNER) === null).toBe(false);

  await user.click(screen.getByRole("link", { name: "Open Planner" }));
  await waitFor(() => expect(viewOf(PLANNER).getAttribute("data-front")).toBe("true"));
  expect(paneOf(PLANNER) === null).toBe(true);
});

test("a view that fell asleep before it could draw its first list comes back without the pane, which opens with the next report", async () => {
  const user = userEvent.setup();
  mockDispatch();
  measurePages(() => 1_000);
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  const socket = openSocket();
  await user.click(screen.getByRole("link", { name: "Open Reviewer" }));
  await waitFor(() => expect(watched(socket)).toEqual([PLANNER, REVIEWER]));
  report(socket, PLANNER, ONE_TODO);
  await user.click(screen.getByRole("link", { name: "Open Tester" }));
  await waitFor(() => expect(mountedSessions()).toEqual([REVIEWER, TESTER]));

  await user.click(screen.getByRole("link", { name: "Open Planner" }));
  await waitFor(() => expect(viewOf(PLANNER).getAttribute("data-front")).toBe("true"));
  expect(paneOf(PLANNER) === null).toBe(true);
  report(socket, PLANNER, ONE_TODO);
  await waitFor(() => expect(paneOf(PLANNER) === null).toBe(false));
});

test("a pane drawn for a list that came and went in the background is still there after the view was asleep", async () => {
  const user = userEvent.setup();
  mockDispatch();
  measurePages(() => 1_000);
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  const socket = openSocket();
  await user.click(screen.getByRole("link", { name: "Open Reviewer" }));
  await waitFor(() => expect(watched(socket)).toEqual([PLANNER, REVIEWER]));
  report(socket, PLANNER, ONE_TODO);
  report(socket, PLANNER, { ...ONE_TODO, entries: [], seq: 2 });
  await user.click(screen.getByRole("link", { name: "Open Planner" }));
  await waitFor(() => expect(paneOf(PLANNER) === null).toBe(false));

  await user.click(screen.getByRole("link", { name: "Open Reviewer" }));
  await user.click(screen.getByRole("link", { name: "Open Tester" }));
  await waitFor(() => expect(mountedSessions()).toEqual([REVIEWER, TESTER]));
  await user.click(screen.getByRole("link", { name: "Open Planner" }));
  await waitFor(() => expect(viewOf(PLANNER).getAttribute("data-front")).toBe("true"));
  expect(paneOf(PLANNER) === null).toBe(false);
});

test("the width a view has in the background does not take its activity pane away as it comes back", async () => {
  const user = userEvent.setup();
  mockDispatch();
  measurePages((page) => (page.closest('[data-front="false"]') === null ? 1_000 : 500));
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  report(openSocket(), PLANNER, ONE_TODO);
  await waitFor(() => expect(paneOf(PLANNER) === null).toBe(false));

  await user.click(screen.getByRole("link", { name: "Leave for Agents" }));
  await waitFor(() => expect(viewOf(PLANNER).getAttribute("data-front")).toBe("false"));
  act(() => resize.resize());
  await user.click(screen.getByRole("link", { name: "Open Planner" }));
  await waitFor(() => expect(viewOf(PLANNER).getAttribute("data-front")).toBe("true"));
  expect(paneOf(PLANNER) === null).toBe(false);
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

const SCOUT_CURSOR = "child.AAAAAAAAAAAAAAAAAAAAAA";

function childList(): AgentStreamFrame {
  return {
    kind: "subagents",
    seq: 1,
    subagents: [
      {
        agent: "task",
        id: "Scout",
        state: "running",
        title: "Map the relay",
        transcriptCursor: SCOUT_CURSOR,
      },
    ],
    v: 1,
  };
}

function wideColumns(): void {
  const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get: () => 1_000,
  });
  spies.push({
    mockRestore: () => {
      if (own === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientWidth");
      else Object.defineProperty(HTMLElement.prototype, "clientWidth", own);
    },
  });
}

let failing = false;

function answerChild(): void {
  spies.push(
    spyOn(api, "getAgentStreamHistory").mockImplementation(async (session) => {
      if (failing) throw new ApiError(503, { code: "STREAM_UNAVAILABLE" });
      return {
        frames: [
          {
            kind: "message",
            message: {
              at: 1_000,
              id: "a-child",
              parts: [{ text: "The relay passes pages through.", type: "text" }],
              role: "assistant",
              streaming: false,
            },
            seq: 1,
            v: 1,
          },
        ],
        kind: "history",
        session_id: session,
        v: 1,
      };
    })
  );
}

function tell(socket: FakeLiveSocket, session: string, text?: string): void {
  const sub = subscriptionOf(socket, session);
  act(() => {
    socket.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
    socket.receive({
      type: "agent",
      sub,
      event: "replay",
      data: {
        earlier: null,
        frames: [assistantFrame(`p-${session}`, text)],
        session_id: session,
        v: 1,
      },
    });
    socket.receive({ type: "agent", sub, event: "frame", data: childList() });
  });
}

const childOf = (session: string) =>
  within(viewOf(session)).queryByRole("region", { name: /Transcript of/u });

async function openChild(session: string): Promise<HTMLElement> {
  const pane = await within(viewOf(session)).findByRole("complementary", { name: "Activity" });
  await userEvent.click(within(pane).getByRole("button", { name: /Map the relay/u }));
  return within(viewOf(session)).findByRole("region", { name: /Transcript of/u });
}

async function settleAll(): Promise<void> {
  for (let turn = 0; turn < 3; turn += 1) await act(async () => {});
}

async function oneView(): Promise<HTMLElement> {
  wideColumns();
  mockDispatch();
  answerChild();
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  tell(openSocket(), PLANNER);
  return openChild(PLANNER);
}

describe("a subagent's transcript in the workspace", () => {
  afterEach(() => {
    failing = false;
  });

  test("a refused history read hides the session's native transcript across its views", async () => {
    const parentText = "Planner's native turn";
    const childText = "Scout's native turn";
    const otherText = "Reviewer's independent turn";
    areaWidth = 2_000;
    wideColumns();
    threads[PLANNER] = [exchange(PLANNER, "2026-09-27T21:20:28Z")];
    mockDispatch();
    let failure: ApiError | undefined;
    const history = spyOn(api, "getAgentStreamHistory").mockImplementation(async (session) => {
      if (failure !== undefined) throw failure;
      return {
        earlier: `${SCOUT_CURSOR}.older`,
        frames: [assistantFrame("child", childText)],
        kind: "history",
        session_id: session,
        v: 1,
      };
    });
    spies.push(history);
    renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`, undefined, DispatchQueryClient);
    await waitFor(() => expect(screen.getAllByTestId("agent-conversation")).toHaveLength(2));
    const socket = openSocket();
    const left = within(viewOf(PLANNER));
    const right = within(viewOf(REVIEWER));
    tell(socket, PLANNER, parentText);
    replay(socket, REVIEWER, [assistantFrame("reviewer", otherText)]);
    await left.findByText(parentText);
    await left.findByText("Done: it is at /dash.");
    await right.findByText(otherText);
    const draft = "These are the reader's unsent words";
    const composer = left.getByRole("textbox");
    await userEvent.type(composer, draft);
    const child = within(await openChild(PLANNER));
    await child.findByText(childText);
    act(() => socket.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    const reconnect = openSocket();

    failure = new ApiError(403, { code: "OAUTH_SCOPE_REQUIRED" });
    await userEvent.click(child.getByRole("button", { name: "Load earlier turns" }));
    await child.findByText("Could not read this subagent's transcript.");
    expect(child.queryByText(childText)).toBeNull();
    expect(child.queryByText("Map the relay")).toBeNull();
    expect(left.queryByText(parentText)).toBeNull();
    expect(right.getByText(otherText)).toBeVisible();
    expect(left.getByText("Done: it is at /dash.")).toBeInTheDocument();
    expect(composer).toHaveValue(draft);

    const lateText = "A replay that started before the refusal";
    replay(reconnect, PLANNER, [assistantFrame("late", lateText)]);
    await settleAll();
    expect(left.queryByText(lateText)).toBeNull();

    failure = new ApiError(503, { code: "STREAM_UNAVAILABLE" });
    const reads = history.mock.calls.length;
    await userEvent.click(child.getByRole("button", { name: "Try again" }));
    await settleAll();
    expect(history.mock.calls).toHaveLength(reads + 1);
    expect(child.queryByText(childText)).toBeNull();
    expect(left.queryByText(parentText)).toBeNull();

    failure = undefined;
    await userEvent.click(child.getByRole("button", { name: "Try again" }));
    await child.findByText(childText);
    await left.findByText(parentText);
    expect(left.queryByText(lateText)).toBeNull();

    await userEvent.click(child.getByRole("button", { name: /^Back to/u }));
    expect(await left.findByText("Done: it is at /dash.")).toBeVisible();
    expect(left.getByRole("textbox")).toHaveValue(draft);
  });

  test("a refused stored exchange removes its native echo and keeps independent turns", async () => {
    const otherText = "The agent's local turn";
    const exchangeRow = exchange(PLANNER, "2026-09-27T21:20:28Z");
    threads[PLANNER] = [exchangeRow];
    let refused = false;
    mockDispatch({}, async (session) => {
      if (refused) throw new ApiError(403, { code: "FORBIDDEN" });
      return threads[session] ?? [];
    });
    const { queryClient } = renderShell(`/agents/${PLANNER}/live`, undefined, DispatchQueryClient);
    await screen.findByTestId("agent-conversation");
    const socket = openSocket();
    replay(socket, PLANNER, [
      {
        kind: "message",
        message: {
          at: Date.parse(exchangeRow.message.created_at),
          dispatchMessageId: exchangeRow.message.id,
          id: "echo",
          parts: [{ text: exchangeRow.message.body, type: "text" }],
          role: "user",
          streaming: false,
        },
        seq: 1,
        v: 1,
      },
      assistantFrame("local", otherText),
    ]);
    await screen.findByText(exchangeRow.message.body);
    await screen.findByText("Done: it is at /dash.");
    await screen.findByText(otherText);

    refused = true;
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: agentMessagesQuery(PLANNER).queryKey });
    });
    await screen.findByText("Could not load your messages with this session.");
    expect(screen.queryByText(exchangeRow.message.body)).toBeNull();
    expect(screen.queryByText("Done: it is at /dash.")).toBeNull();
    expect(screen.getByText(otherText)).toBeVisible();
  });

  test("Escape goes back after a click on the session's name in the header", async () => {
    const child = await oneView();
    await within(child).findByText("The relay passes pages through.");
    await userEvent.click(within(viewOf(PLANNER)).getByRole("heading", { level: 1 }));
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(childOf(PLANNER)).toBeNull());
  });

  test("Escape goes back after a link in the page's navigation and the browser's Back put focus on the page's main region", async () => {
    const child = await oneView();
    await within(child).findByText("The relay passes pages through.");
    await userEvent.click(screen.getByRole("link", { name: "Leave for Agents" }));
    await userEvent.click(screen.getByRole("button", { name: "Back" }));
    await settleAll();
    expect(childOf(PLANNER)).not.toBeNull();
    act(() => focusPageMain(screen.getByRole("main")));
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(childOf(PLANNER)).toBeNull());
  });

  test("Escape with a dialog open over the view closes the dialog and leaves the subagent open, after a press on the dialog's text", async () => {
    const child = await oneView();
    await userEvent.click(await within(child).findByText("The relay passes pages through."));
    let closed = false;
    render(
      <KeymapProvider>
        <MemoryRouter>
          <ShortcutHelp
            onClose={() => {
              closed = true;
            }}
            snapshot={[]}
          />
        </MemoryRouter>
      </KeymapProvider>
    );
    const dialog = screen.getByRole("dialog", { name: "Keyboard shortcuts" });
    await userEvent.click(within(dialog).getByText("Keyboard shortcuts"));
    act(() => {
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    });
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(closed).toBe(true));
    expect(childOf(PLANNER)).not.toBeNull();
  });

  test("Escape with a dialog of the design package open over the view closes the dialog and leaves the subagent open, after a press on the dialog's text", async () => {
    const child = await oneView();
    await userEvent.click(await within(child).findByText("The relay passes pages through."));
    let closed = false;
    function Rename(): ReactNode {
      const [open, setOpen] = useState(true);
      return (
        <Dialog
          onOpenChange={(next) => {
            if (!next) closed = true;
            setOpen(next);
          }}
          open={open}
        >
          <DialogPopup aria-label="Rename">
            <p>Rename the session</p>
          </DialogPopup>
        </Dialog>
      );
    }
    render(<Rename />);
    const dialog = screen.getByRole("dialog", { name: "Rename" });
    await userEvent.click(within(dialog).getByText("Rename the session"));
    act(() => {
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    });
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(closed).toBe(true));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Rename" })).toBeNull());
    expect(childOf(PLANNER)).not.toBeNull();
  });

  test("Escape goes back after Try again was pressed and answered", async () => {
    failing = true;
    const child = await oneView();
    await within(child).findByText("Could not read this subagent's transcript.");
    failing = false;
    await userEvent.click(within(child).getByRole("button", { name: "Try again" }));
    await within(child).findByText("The relay passes pages through.");
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(childOf(PLANNER)).toBeNull());
  });

  test("a reply that arrives while a subagent is open stays unread, and is marked read on the way back", async () => {
    threads[PLANNER] = [exchange(PLANNER, "2026-09-27T21:20:28Z")];
    wideColumns();
    const putAgentState = mockDispatch({ [PLANNER]: { unread_replies: 1 } });
    answerChild();
    const { queryClient } = renderShell(`/agents/${PLANNER}/live`);
    await screen.findByTestId("agent-conversation");
    await waitFor(() =>
      expect(readMarks(putAgentState)).toEqual([[PLANNER, "2026-09-27T21:20:28Z"]])
    );
    tell(openSocket(), PLANNER);
    const child = await openChild(PLANNER);
    await within(child).findByText("The relay passes pages through.");

    threads[PLANNER] = [exchange(PLANNER, "2026-09-27T21:31:00Z")];
    await act(async () => {
      queryClient.setQueryData<UserAgentStates>(userAgentStateQuery().queryKey, {
        [PLANNER]: { unread_replies: 1 },
      });
      await queryClient.invalidateQueries({ queryKey: ["agents"] });
    });
    await settleAll();
    expect(readMarks(putAgentState)).not.toContainEqual([PLANNER, "2026-09-27T21:31:00Z"]);

    await userEvent.click(within(child).getByRole("button", { name: /^Back to/u }));
    await waitFor(() =>
      expect(readMarks(putAgentState)).toContainEqual([PLANNER, "2026-09-27T21:31:00Z"])
    );
  });

  test("with a subagent open in each of two views, both stay open across a visit to another page and the browser's Back, and the way back in the one opened last leaves the other open", async () => {
    areaWidth = 2_000;
    wideColumns();
    mockDispatch();
    answerChild();
    renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
    await waitFor(() => expect(mountedSessions()).toEqual([PLANNER, REVIEWER]));
    await waitFor(() => expect(screen.getAllByTestId("agent-conversation")).toHaveLength(2));
    const socket = openSocket();
    tell(socket, PLANNER);
    tell(socket, REVIEWER);
    await openChild(PLANNER);
    const right = await openChild(REVIEWER);
    await userEvent.click(screen.getByRole("link", { name: "Leave for Agents" }));
    await userEvent.click(screen.getByRole("button", { name: "Back" }));
    await settleAll();
    expect(childOf(PLANNER)).not.toBeNull();
    expect(childOf(REVIEWER)).not.toBeNull();
    await userEvent.click(within(right).getByRole("button", { name: /^Back to/u }));
    await waitFor(() => expect(childOf(REVIEWER)).toBeNull());
    await settleAll();
    expect(childOf(PLANNER)).not.toBeNull();
  });

  test("with a subagent open in each of two views, Escape on the page's main region goes back only in the view pressed last", async () => {
    areaWidth = 2_000;
    wideColumns();
    mockDispatch();
    answerChild();
    renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
    await waitFor(() => expect(screen.getAllByTestId("agent-conversation")).toHaveLength(2));
    const socket = openSocket();
    tell(socket, PLANNER);
    tell(socket, REVIEWER);
    await openChild(PLANNER);
    const right = await openChild(REVIEWER);
    await userEvent.click(within(right).getByText("The relay passes pages through."));
    await userEvent.click(screen.getByRole("link", { name: "Leave for Agents" }));
    await userEvent.click(screen.getByRole("button", { name: "Back" }));
    await settleAll();
    act(() => focusPageMain(screen.getByRole("main")));
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(childOf(REVIEWER)).toBeNull());
    expect(childOf(PLANNER)).not.toBeNull();
  });
});
