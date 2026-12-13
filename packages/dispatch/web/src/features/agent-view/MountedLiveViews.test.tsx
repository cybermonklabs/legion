import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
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
// The host loads the view's own module lazily, and the first row to mount it would otherwise
// wait out that whole module graph inside a `findBy` timeout. Loading it with this file costs
// the rows nothing and leaves the host's own `lazy` where the shell needs it.
import "./AgentConversationPage";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { FOCUS_PENDING, useWorkspaceFocusFallback } from "./workspace-focus";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/**
 * The shell's host of the live views (INFRA-812, D5 to D8): what the person finds on the page as
 * they walk into a live view, out of it and into others, and what each view is still doing while
 * they are elsewhere.
 *
 * The registry's own rules - the words, the thirty-second linger, what an entry keeps - are
 * `live-views.test.ts`'s. These rows are about the page: that an address alone opens a view,
 * that leaving one does not take it away, that a third one does, and that a view the person is
 * not looking at neither names the tab nor tells Dispatch they have read anything.
 */

const PLANNER = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const REVIEWER = "01a0e090-4848-7473-acc5-fc96e6a646d4";
const TESTER = "01a0e090-4848-7473-acc5-fc96e6a646d5";
const OPEN_ORDER_KEY = "dispatch.agents.open:sami";
const PANE_SHARE_KEY = "dispatch.agents.pane-share:sami";
const LAST_LIVE_KEY = "dispatch.agents.last-live:sami";
const OTHER_LOGIN = "another-reader";
const OTHER_PANE_SHARE_KEY = `dispatch.agents.pane-share:${OTHER_LOGIN}`;

/** The id of the one streamed turn whose render the failing test refuses (below). */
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

/** One of the viewer's messages to `session` and the session's reply to it, written at `at`. */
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

/** A turn the session streamed, by the key the transcript carries it under. */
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

/** The one turn of the session's that runs a tool, in the rows below. */
const TOOL_TURN = "a-turn-that-runs-a-tool";

/** `TOOL_TURN` running one tool, which the view draws as a folded call: a disclosure button. */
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

/** `TOOL_TURN` rewritten as prose alone, a later snapshot of the session's that replaces it. */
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
/** The sessions Dispatch lists, and each one's stored conversation: both change under the page,
 *  as a session renaming itself or answering a message changes them. */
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

/** Dispatch's reads, signed in as sami, and the one write these rows make: the read mark. */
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

/** The same layout as app.tsx: the route keeps the address and the host owns its live children,
 *  and the column collapses and expands as the shell's own state does. */
function Shell({ login, panelAtSide }: { login: string; panelAtSide: boolean }): ReactNode {
  const workspace = useAgentWorkspace(login, false);
  const [collapsed, setCollapsed] = useState(false);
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
        collapsed={collapsed}
        compact={false}
        onCollapsedChange={setCollapsed}
        onSheetClose={() => {}}
        onWidthChange={() => {}}
        railCovered={panelAtSide}
        sheetOpen={false}
        width={240}
        workspace={workspace}
      />
    </AgentWorkspaceNavigation.Provider>
  );
}

/** `panelAtSide` stands for the command bar's side panel at the window's right edge, as
 *  app.tsx's does. */
function renderShell(
  at: string,
  {
    panelAtSide = false,
    prepare,
  }: { panelAtSide?: boolean; prepare?: (client: QueryClient) => void } = {}
) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: 0 } },
  });
  clients.push(queryClient);
  prepare?.(queryClient);
  const tree = (login: string) => (
    <MemoryRouter initialEntries={["/agents", at]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <Shell login={login} panelAtSide={panelAtSide} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const { rerender } = render(tree("sami"));
  return { queryClient, rerenderForLogin: (login: string) => rerender(tree(login)) };
}

/** The sessions whose views are on the page, in the order the host renders them. */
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

/** The tab's live socket, opened as the browser opens it. */
function openSocket(): FakeLiveSocket {
  const socket = sockets.latest();
  act(() => socket.open());
  return socket;
}

/** The sessions the page asked to watch, in order. */
function watched(socket: FakeLiveSocket): string[] {
  return socket
    .subscribes()
    .flatMap((frame) => (frame.view.kind === "agent" ? [frame.view.session_id] : []));
}

/** The sessions the page stopped watching, in order. */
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

/** The subscription the page sent last for `session`'s view. */
function subscriptionOf(socket: FakeLiveSocket, session: string): string {
  const sent = socket
    .subscribes()
    .filter((frame) => frame.view.kind === "agent" && frame.view.session_id === session)
    .at(-1);
  if (sent === undefined) throw new Error(`no live view of ${session} was subscribed`);
  return sent.sub;
}

/** The session's own answer to its watcher: its replay, which the view draws its transcript
 *  from. */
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

/** One frame the session streams to the view that watches it, as a live update: the caller's
 *  `act` draws it. */
function stream(socket: FakeLiveSocket, session: string, frame: AgentStreamFrame) {
  socket.receive({
    type: "agent",
    sub: subscriptionOf(socket, session),
    event: "frame",
    data: frame,
  });
}

/** Sets the window's width, as a window the reader resizes or a device they turn does, and
 *  answers what puts it back. */
function setWindowWidth(width: number): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  act(() => window_.happyDOM.setViewport({ width }));
  return () => act(() => window_.happyDOM.setViewport({ width: was }));
}

/** Lays the view's transcript `thread` out as a browser would, which happy-dom does not: 2,000 px
 *  of turns in a 500 px box, whose `scrollTop` stops at both ends of the scroll. The rect stub
 *  above reads the same dimensions, so scroll extents and bounding boxes agree. Answers the
 *  reader's scroll of it to `top`, with the scroll event that scroll fires. */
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

/** Planner's view alone, with Reviewer open in the column beside it, and the focus put on
 *  Planner's Open next agent to the side by the page's own call, not by a press: no press or key
 *  of the reader's is armed. */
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

/** Every read mark the page sent, as the session it was for and how far it read. */
function readMarks(
  putAgentState: Mock<typeof api.putAgentState>
): [string, string | null | undefined][] {
  return putAgentState.mock.calls.map(([session, input]) => [session, input.read_through]);
}

// A live view is reachable from every AgentName in the app, from the Inbox, from an issue page
// and from a pasted address (D8), so the address alone opens it. The route's own element renders
// nothing: without the host, every one of those links would land on an empty page.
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

// The view the person leaves lingers: it keeps its subscription and the conversation it has
// drawn, which is what makes coming back to it immediate, and the page they are on is the only
// one they see or a screen reader reads.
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

// At most two views are mounted (D6): the one in front and the one lingering. A third opens over
// the first, which then holds nothing at all - no conversation on the page and no session on the
// wire - which is what keeps eight pinned agents from costing eight subscriptions.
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

// Seeing a session's replies is reading them, and nobody is seeing the view they left. A
// lingering view that marked its session's replies read would clear a badge the person never
// looked at, for as long as the view lingers.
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

  // Both sessions reply again. The lingering view reads its session as ever and has the reply on
  // the page it holds, but the person is not looking at it.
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

// The tab's name is the page the person is looking at. A session that renames itself while its
// view lingers - which is what a session does as it takes up new work - must not take the name
// of the tab from the view in front of it.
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

  // The header names the session; the empty composer's hint names it too, so read the header.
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

// Each view renders inside a boundary of its own, keyed on its session: a session whose frames
// this build cannot render costs the reader that session's view, and neither the view behind it
// - which holds a draft and a reading place - nor the shell around them.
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

// While the command bar's side panel stands at the window's right edge, a collapsed column draws
// no rail (`railCovered`), so the column's toggle has no collapsed form to take the focus and
// nothing else on the page opens the column. A collapse from the keyboard hands the focus to the
// active pane, which the pane keys act on and which draws a focus ring, and not to the pane area
// around it, which draws none.
test("collapsing the column from the keyboard while the side panel covers its rail focuses the active pane", async () => {
  const user = userEvent.setup();
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`, { panelAtSide: true });
  await screen.findByTestId("agent-conversation");
  const collapse = column().getByRole("button", { name: "Collapse open agents" });
  act(() => collapse.focus());
  await user.keyboard("{Enter}");
  expect(screen.queryByTestId("open-agents-column")).not.toBeInTheDocument();
  expect(screen.queryByTestId("open-agents-rail")).not.toBeInTheDocument();
  expect(viewOf(PLANNER)).toHaveFocus();
});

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
  // The window narrows, the reader's own act, and the pane area with it below two panes' room:
  // the right pane goes, and its focus goes to the left pane.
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

// A live update is no act of the reader's. The session rewrites a turn of its own while the
// reader's focus stands on that turn's folded tool call, with no press or key of theirs: the call
// goes with the rewrite, and the focus stays where that left it, on the page's body, with nothing
// scrolled. The shell's fallback hands a focus on only for a loss the reader's press or key in the
// workspace, or a change of the window, caused (`workspace-focus.ts`).
test("a live frame that takes the focused tool call away leaves the focus on the body and scrolls nothing", async () => {
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  const socket = openSocket();
  replay(socket, PLANNER, [toolCallFrame(1)]);
  const toolCall = await within(viewOf(PLANNER)).findByTestId("agent-tool-call");
  const call = within(toolCall).getByRole("button");
  // Focused by the page's own call, not by a press: no press or key of the reader's is armed.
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

// The split column can absorb the entire window resize, leaving the pane dimensions unchanged.
// Once the focused control survives that resize, neither a later frame nor a later box resize is
// the window's act. Settlement must not depend on a change of the pane dimensions.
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

    // Another tab's sidebar preference can change this box without another viewport resize.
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
    // happy-dom lays nothing out: the area measures 0 px wide, the width the workspace committed.
    // It draws no panes, so it has no narrowing to hand on.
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
    // The area's new observation finds the width the workspace committed: the resize ends while
    // the hand-off it excused still waits for its target.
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

// The reader's own act. Back in the transcript, they press Enter on Jump to latest, which goes as
// it takes them to the live end: their key in the workspace arms its press at the shell's root
// (`ARM_ON_PRESS`), so the fallback hands the focus to the pane the control stood in.
test("Enter on Jump to latest, which goes as it answers, hands the focus to its pane", async () => {
  const user = userEvent.setup();
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live`);
  await screen.findByTestId("agent-conversation");
  replay(openSocket(), PLANNER, [assistantFrame("a-turn-to-read-back-from")]);
  const view = within(viewOf(PLANNER));
  await view.findByText("Switching to it now.");
  const scrollThreadTo = layOutTranscript(view.getByTestId("agent-thread"));
  // The reader at the live end scrolls back, and the view draws Jump to latest.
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

// A window the reader narrows is their own act too. With the focus on Open next agent to the
// side, the window narrows, and the pane area with it, below two panes' room, so the control is
// disabled: the window's width changed and the workspace laid itself out anew, so the fallback
// hands the focus to the pane the control stood in.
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

// The workspace commits the pane area it measures at the new width in a task of React's
// scheduler, which can come after a frame and a task of the resize event's: the window's act lasts
// until the workspace has committed the area, not for a frame and a task.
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

// Model the ordering where the area's measurement commits at the new viewport size before the
// resize event arrives. That commit's loss is still the window's. The late event then ends at
// the area's new observation, which finds the width already committed, so a later live frame
// cannot use that resize to move the focus.
test("a narrower window whose resize event comes after the commit that disabled Open next agent to the side hands its focus to the pane, and excuses no later live frame", async () => {
  const side = await focusSideControl();
  const socket = openSocket();
  const happyWindow = window as unknown as { innerWidth: number | null };
  const narrower = window.innerWidth - 4;
  // happy-dom's own setter: the page reads the narrower window, and no resize event fires yet.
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
    // The event, a frame late, at the width the page already read.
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

// A box that narrows alone is no proof of the reader's act: a scrollbar or a banner a live update
// draws narrows the pane area as much. The area narrows below two panes' room in a window of the
// same width, with no press or key of the reader's, and the control is disabled: the fallback
// moves nothing and scrolls nothing. happy-dom keeps naming the disabled control, as a browser
// does until its focus fixup names the body.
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

// Another tab's sidebar is no act of this tab's reader's. Shown there, it narrows this
// tab's pane area below two panes' room at the same viewport, with no press or key of the reader's
// in this tab, and the right pane that holds the focus goes: the focus stays on the page's body,
// with nothing scrolled, though the left conversation is still there to take it. This harness draws
// no shell, so no sidebar or `storage` event: the pane area narrows in a window of the same width,
// as that preference narrows it.
test("a pane area that narrows in a window of the same width and takes away the focused right pane leaves the focus on the body and scrolls nothing", async () => {
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
  await within(viewOf(PLANNER)).findByTestId("agent-conversation");
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  const right = viewOf(REVIEWER);
  expect(right).toHaveAttribute("data-pane", "right");
  // Focused by the page's own call, not by a press: no press or key of the reader's is armed.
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

// Shift+S is the reader's own key in this tab: with the focus in the workspace, the shell arms its
// press at the workspace's root (`app.tsx`), then shows the sidebar, which narrows the pane area
// below two panes' room. React commits that width in a task of its scheduler, which can come after
// a press that nothing holds has ended, a frame and a task after it (`afterComponents` in
// `components/after-components.ts`). The workspace holds the press from its measure to its next
// commit, so the focus the narrowing takes from the right pane goes to the left pane.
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
    // The commit waits for this act scope to end, after a frame and two tasks.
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

// The same key from a control of the open column, which stands beside the pane area in the
// workspace's root: the narrowing disables the column's Open to the side, and React commits that
// after a press that nothing holds has ended. The workspace holds the press for a focus anywhere
// in its root, not only in the right pane, so the focus the disabled control loses goes to the
// left pane the reader was last in, as the browser row's Shift+S hands it.
test("a press armed at the workspace's root, as Shift+S arms it, hands the focus of the open column's Open to the side it disabled to the left pane once the pane area it narrowed commits a frame and a task later", async () => {
  mockDispatch();
  renderShell(`/agents/${PLANNER}/live?beside=${REVIEWER}`);
  await within(viewOf(PLANNER)).findByTestId("agent-conversation");
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  const split = await column().findByRole("button", { name: "Open Planner to the side" });
  expect(split).toBeEnabled();
  // Focused by the page's own calls, the left pane first, as the browser row focuses them.
  act(() => viewOf(PLANNER).focus());
  act(() => split.focus());
  expect(split).toHaveFocus();
  const area = screen.getByTestId("agent-pane-area");
  const region = area.parentElement;
  if (region === null) throw new Error("the pane area has no workspace root around it");
  try {
    // The commit waits for this act scope to end, after a frame and two tasks.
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
  renderShell("/agents/workspace", {
    prepare: (client) => {
      const views = liveViewsOf(client);
      views.restore(OTHER_LOGIN);
      views.show(PLANNER);
    },
  });
  await within(viewOf(REVIEWER)).findByTestId("agent-conversation");
  expect(mountedSessions()).toEqual([REVIEWER]);
  expect(screen.getByTestId("address")).toHaveTextContent(`/agents/${REVIEWER}/live`);
  expect(JSON.parse(window.sessionStorage.getItem(OPEN_ORDER_KEY) ?? "[]")).toEqual([REVIEWER]);
});
