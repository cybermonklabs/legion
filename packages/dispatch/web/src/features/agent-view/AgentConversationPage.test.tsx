import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  jest,
  type Mock,
  spyOn,
  test,
} from "bun:test";
import { readFileSync } from "node:fs";
import type {
  Agent,
  AgentConversationRead,
  AgentInterruptResponse,
  AgentStreamAuthor,
  AgentStreamCommand,
  AgentStreamFrame,
  AgentStreamPart,
  AgentStreamPlanFrame,
  AgentStreamSettingsReported,
  AgentStreamTurnFrame,
  CommentWithTrees,
  Message,
  MessageDeliveryMode,
  UserAgentState,
  UserAgentStates,
} from "@legion/contracts";
import {
  type AgentStreamConversationFrame,
  formatAgentStreamDeliveredMessage,
  MOVED_ACCEPTED_SEND_REPLY,
} from "@legion/contracts/agent-stream";
import {
  DELIVERY_ACCEPT_WINDOW_MS,
  DELIVERY_DUPLICATE_WINDOW_MS,
  IDEMPOTENCY_KEY_TTL_MS,
  LIVE_SOCKET_MAX_AGE_CLOSE,
} from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
  DISPATCH_MESSAGE_SOURCE_HEADER,
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import type { AgentSettingChangeResponse } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  // biome-ignore lint/style/noRestrictedImports: user-event's paste carries text, never files, and the row below pastes a picture into the live composer
  fireEvent,
  type RenderResult,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, Route, Routes, useParams } from "react-router-dom";
import { disarm } from "../../__tests__/armed-press";
import { agentRow, movedMessage } from "../../__tests__/comment-fixture";
import { precedes } from "../../__tests__/document-order";
import { jump, onFakeClock, tick } from "../../__tests__/fake-clock";
import { spyOnTimingMarks } from "../../__tests__/first-screen-timing";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { heldNotDisabled } from "../../__tests__/held-press";
import { pickIn } from "../../__tests__/issue-picks";
import { keptWrites, reloadKeepingWrites } from "../../__tests__/kept-sends-harness";
import { lateEndings } from "../../__tests__/late-endings";
import {
  errorFrame,
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "../../__tests__/live-socket-harness";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRegistry } from "../../__tests__/registry-states";
import { answerAgentStates, answerDirectPosts, answerRoute } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import {
  AGENT_LIST_REFILLING,
  ApiError,
  api,
  createApiClient,
  NetworkError,
} from "../../api/client";
import { dispatchNow, noteDispatchTime } from "../../api/dispatch-clock";
import { useEventFeed } from "../../api/event-feed";
import { liveSocketFor } from "../../api/live-socket";
import { MIN_REFETCH_INTERVAL_MS } from "../../api/query-refresh";
import type { AgentCommentRow } from "../../api/read-shapes";
import { useDialog } from "../../hooks/useDialog";
import * as browserTimings from "../../lib/browser-timings";
import { thePageLeftItThere } from "../../lib/readers-place";
import * as rum from "../../lib/rum";
import { newSendKey } from "../../lib/send-key";
import { TIMING_MARK } from "../../lib/timing-contract";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { MODE_LABELS } from "../conversation/delivery";
import { heldSends } from "../conversation/held-sends";
import { agentSend } from "../conversation/held-sends-fixture";
import { issueAsk, mockAskReads } from "../inbox/inbox-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentWorkspaceNavigation } from "../refs/WorkspaceLink";
import { Sidebar } from "../sidebar/Sidebar";
import {
  FIRST_BACKOFF_MS,
  KEYED_SEND_ATTEMPT_MS,
  SEND_DEADLINE_MS,
  SendStoppedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { KEYED_SEND_LATE_TEXT } from "../writes/write-words";
import {
  AgentConversationPage,
  LEFT_LIST_TEXT,
  LEFT_LIST_WORDS,
  LISTS_WAIT_MS,
  MISSED_HEARTBEATS_TEXT,
  NOT_ANSWERING_EMPTY_TEXT,
  NOT_ANSWERING_NOTICE,
  NOTHING_YET_TEXT,
  SILENT_AGENT_TEXT,
  WAITING_TEXT,
} from "./AgentConversationPage";
import * as activity from "./activity";
import { useAgentWorkspace } from "./agent-workspace";
import { liveViewsOf } from "./live-views";

const keyedAttempt = expect.objectContaining({
  deadlineMs: KEYED_SEND_ATTEMPT_MS,
  key: expect.any(String),
});

function sentKeys(createAgentMessage: Mock<typeof api.createDirectPost>): string[] {
  return createAgentMessage.mock.calls.map(([, , bounds]) => bounds.key);
}

function sentAttempts(createAgentMessage: Mock<typeof api.createDirectPost>) {
  return createAgentMessage.mock.calls.map(([session, input, bounds, source]) => [
    session,
    input,
    bounds,
    source,
  ]);
}

function agentMessageSources(send: Mock<typeof api.send>) {
  return send.mock.calls
    .filter(
      ([{ method, path }]) =>
        method === "POST" && /^\/api\/v2\/agents\/[^/]+\/comments$/u.test(path)
    )
    .map(([request]) => request.messageSource);
}

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";

const OTHER = "01a0e0c1-0000-7000-8000-00000000b442";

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

function message(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "sami", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-09-27T21:16:15Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: `session:${SESSION}`,
    ...overrides,
  };
}

function storedPost(id: string, body: string, overrides: Partial<Message> = {}): CommentWithTrees {
  return movedMessage(message(id, body, overrides));
}

const conversation: AgentConversationRead[] = [
  {
    message: message("m1", "Where is the dashboard?"),
    replies: [
      message("r1", "Switching to it now.", {
        author: { id: SESSION, kind: "session" },
        created_at: "2026-09-27T21:17:16Z",
        in_reply_to: "m1",
      }),
      message("r2", "Done: it is at /dash.", {
        author: { id: SESSION, kind: "session" },
        created_at: "2026-09-27T21:20:28Z",
        in_reply_to: "r1",
      }),
    ],
  },
];

const spies: { mockRestore: () => void }[] = [];

function answerAgentPictures(): void {
  spies.push(
    spyOn(api, "getAgentArtifact").mockImplementation(async (session, slug) => ({
      created_at: "2026-09-27T21:00:00Z",
      created_by: { id: session, kind: "session" },
      id: `artifact-${slug}`,
      issue_key: null,
      kind: "image",
      name: slug,
      primary: false,
      project: "",
      ref_key: `agent/${session}/${slug}`,
      session_id: session,
      slug,
      versions: [],
    }))
  );
}
const clients: QueryClient[] = [];
let sockets: FakeLiveSockets;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  sockets = installFakeLiveSockets();
});

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  for (const client of clients.splice(0)) {
    liveViewsOf(client).signOut("sami");
    liveSocketFor(client).close();
  }
  window.sessionStorage.removeItem("dispatch.agents.open:sami");
  window.sessionStorage.removeItem("dispatch.agents.last-live:sami");
  sockets.restore();
});

function newClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: 0 } },
  });
  clients.push(client);
  return client;
}

function mockDispatch({
  agentState,
  agents,
  messages,
  putAgentState,
}: {
  agentState: UserAgentStates;
  agents: Agent[] | Error;
  messages: () => AgentConversationRead[] | Promise<AgentConversationRead[]>;
  putAgentState: Mock<typeof api.putAgentState>;
}): void {
  const { listAgentStates, listAgents } = answerRegistry(agents);
  spies.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "sami" }),
    listAgents,
    listAgentStates,
    spyOn(api, "listAgentComments").mockImplementation(async () =>
      (await messages()).map(agentRow)
    ),
    spyOn(api, "getMyAgentState").mockResolvedValue(agentState),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    putAgentState
  );
}

function LiveView(): ReactNode {
  const { sessionId = "" } = useParams<{ sessionId: string }>();
  return <AgentConversationPage front key={sessionId} sessionId={sessionId} />;
}

function EventFeed(): null {
  useEventFeed();
  return null;
}

function ConversationFixture({
  inMain,
  links,
  sidebar,
}: {
  inMain: boolean;
  links: boolean;
  sidebar: boolean;
}): ReactNode {
  const workspace = useAgentWorkspace("sami", false);
  const routes = (
    <Routes>
      <Route element={<LiveView />} path="/agents/:sessionId/live" />
    </Routes>
  );
  return (
    <AgentWorkspaceNavigation.Provider value={workspace.navigation}>
      {sidebar ? <Sidebar user={{ kind: "user", login: "sami" }} /> : null}
      {links ? <SessionLinks /> : null}
      {inMain ? <main>{routes}</main> : routes}
    </AgentWorkspaceNavigation.Provider>
  );
}

function renderPage(
  queryClient: QueryClient,
  session: string,
  {
    events = false,
    inMain = false,
    links = false,
    sidebar = false,
  }: { events?: boolean; inMain?: boolean; links?: boolean; sidebar?: boolean } = {}
): RenderResult {
  return render(
    <MemoryRouter initialEntries={[`/agents/${session}/live`]}>
      <QueryClientProvider client={queryClient}>
        {events ? <EventFeed /> : null}
        <ConversationFixture inMain={inMain} links={links} sidebar={sidebar} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function agentSubscription(socket: FakeLiveSocket, session = SESSION): string {
  const sent = socket
    .subscribes()
    .filter((frame) => frame.view.kind === "agent" && frame.view.session_id === session)
    .at(-1);
  if (sent === undefined) throw new Error(`no live view of ${session} was subscribed`);
  return sent.sub;
}

function answer(
  socket: FakeLiveSocket,
  frames: readonly AgentStreamFrame[],
  session = SESSION,
  responding = true,
  earlier: string | null = null,
  conversation?: string
): void {
  const sub = agentSubscription(socket, session);
  const named = conversation === undefined ? {} : { conversation: conversationFrame(conversation) };
  act(() => {
    socket.receive({ type: "agent", sub, event: "responder", data: { responding, v: 1 } });
    if (frames.length > 0) {
      socket.receive({
        type: "agent",
        sub,
        event: "replay",
        data: { earlier, frames, ...named, session_id: session, v: 1 },
      });
    }
  });
}

function conversationFrame(id: string): AgentStreamConversationFrame {
  return { id, kind: "conversation", seq: 0, v: 1 };
}

function renderLiveView({
  agentState,
  agents,
  capabilities = agent.capabilities ?? [],
  conversation,
  events,
  inMain,
  messages,
  other,
  putAgentState,
  replay,
  responding,
}: {
  agentState: UserAgentStates;
  agents?: Agent[] | Error;
  capabilities?: string[];
  conversation?: string;
  events?: boolean;
  inMain?: boolean;
  messages: AgentConversationRead[] | Promise<AgentConversationRead[]>;
  other?: { replay?: AgentStreamFrame[] };
  putAgentState: Mock<typeof api.putAgentState>;
  replay?: AgentStreamFrame[];
  responding?: boolean;
}): QueryClient & LiveView {
  let thread = messages;
  mockDispatch({
    agentState,
    agents: agents ?? [
      { ...agent, capabilities },
      ...(other === undefined ? [] : [{ ...agent, session_id: OTHER, title: "Reviewer" }]),
    ],
    messages: () => thread,
    putAgentState,
  });
  const queryClient = newClient();
  renderPage(queryClient, SESSION, {
    events,
    inMain,
    links: other !== undefined,
    sidebar: true,
  });
  let socket: FakeLiveSocket | undefined;
  if (replay !== undefined || responding !== undefined) {
    socket = sockets.latest();
    act(() => socket?.open());
    answer(socket, replay ?? [], SESSION, responding ?? true, null, conversation);
  }
  return Object.assign(queryClient, {
    answerReads: (next: AgentConversationRead[] | Promise<AgentConversationRead[]>) => {
      thread = next;
    },
    frame: (frame: AgentStreamFrame) => {
      const open = socket ?? sockets.latest();
      const subscribed = open
        .subscribes()
        .filter((entry) => entry.view.kind === "agent")
        .at(-1);
      if (subscribed === undefined) throw new Error("no live agent subscription");
      act(() => {
        open.receive({ type: "agent", sub: subscribed.sub, event: "frame", data: frame });
      });
    },
    respond: (responding: boolean) => answer(socket ?? sockets.latest(), [], SESSION, responding),
    storeThread: async (next: AgentConversationRead[], dispatchAt?: number) => {
      thread = next;
      await act(async () => {
        if (dispatchAt !== undefined) noteDispatchTime(dispatchAt);
        await queryClient.invalidateQueries({ queryKey: ["agents", SESSION, "comments"] });
      });
    },
  });
}

interface LiveView {
  answerReads: (messages: AgentConversationRead[] | Promise<AgentConversationRead[]>) => void;
  frame: (frame: AgentStreamFrame) => void;
  respond: (responding: boolean) => void;
  storeThread: (messages: AgentConversationRead[], dispatchAt?: number) => Promise<void>;
}

const RUNNING_TURN = {
  kind: "turn",
  running: true,
  seq: 2,
  stoppable: true,
  turnId: "turn-1",
  v: 1,
} as const satisfies AgentStreamTurnFrame;

const NEXT_TURN = { ...RUNNING_TURN, seq: 3, turnId: "turn-2" } as const;
const IDLE_TURN = { kind: "turn", running: false, seq: 3, stoppable: true, v: 1 } as const;
const STOPPED = {
  outcome: "stopped",
  turn_id: RUNNING_TURN.turnId,
  withdrawn: [],
} satisfies AgentInterruptResponse;
const NO_STOP_ANSWER = new ApiError(409, {
  code: "AGENT_NO_ANSWER",
  error: "no answer from session",
});

function openStopView(
  options: Partial<Parameters<typeof renderLiveView>[0]> = {}
): QueryClient & LiveView {
  return renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
    ...options,
  });
}

function mockInterrupt() {
  const interrupt = spyOn(api, "interruptAgent");
  spies.push(interrupt);
  answerRoute<typeof api.interruptAgent>("POST", "/api/v2/agents/*/interrupts").mockImplementation(
    (...args) => api.interruptAgent(...args)
  );
  return interrupt;
}

function heldInterrupt() {
  const answer = Promise.withResolvers<AgentInterruptResponse>();
  const interrupt = mockInterrupt().mockReturnValue(answer.promise);
  return { answer, interrupt };
}

function stopButton(): HTMLElement {
  return within(screen.getByTestId("agent-composer")).getByRole("button", { name: "Stop" });
}

function noStopButton(): void {
  const composer = within(screen.getByTestId("agent-composer"));
  expect(composer.queryByRole("button", { name: "Stop" })).not.toBeInTheDocument();
  expect(composer.queryByRole("button", { name: "Stopping…" })).not.toBeInTheDocument();
}

function taggedTurn(id: string, text: string, at = "2026-09-27T21:16:15Z"): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at: Date.parse(at),
      dispatchMessageId: id,
      id: `stream-${id}`,
      parts: [{ text, type: "text" }],
      role: "user",
      streaming: false,
    },
    seq: 1,
    v: 1,
  };
}

function withdrawnRead(id: string, body: string, sessionId = SESSION): AgentConversationRead {
  return {
    message: message(id, body, {
      deliveries: [
        {
          ...messageDeliveryFields(),
          accepted_as: "user_turn",
          accepted_at: "2026-09-27T21:16:16Z",
          attempt: 1,
          created_at: "2026-09-27T21:16:15Z",
          delivery: "steer",
          envelope_id: `envelope-${id}`,
          error: null,
          message_id: id,
          reply_id: null,
          session_id: sessionId,
          state: "sent",
          withdrawn_at: "2026-09-27T21:16:17Z",
        },
      ],
    }),
    replies: [],
  };
}

describe("the activity pane", () => {
  const PLAN = {
    entries: [
      { content: "Write the parser", status: "in_progress" },
      { content: "Write the guide", status: "pending" },
    ],
    kind: "plan",
    seq: 1,
    v: 1,
  } as const satisfies AgentStreamPlanFrame;

  function setPageWidth(width: number): void {
    const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
    Object.defineProperty(HTMLElement.prototype, "clientWidth", {
      configurable: true,
      get: () => width,
    });
    spies.push({
      mockRestore: () => {
        if (own === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientWidth");
        else Object.defineProperty(HTMLElement.prototype, "clientWidth", own);
      },
    });
  }

  function toggle(): HTMLElement {
    return screen.getByRole("button", { name: "Activity" });
  }

  afterEach(() => {
    window.localStorage.clear();
  });

  test("a session that reported no work shows no pane and no pill, and keeps the toggle's room without showing it", async () => {
    setPageWidth(1_000);
    const view = openStopView({ replay: [taggedTurn("history", "Earlier conversation")] });
    view.frame({ ...PLAN, entries: [] });
    await waitFor(() => expect(connectionStatus()).toEqual(["Live"]));
    expect(screen.getByTestId("agent-activity-toggle").parentElement).toHaveClass("invisible");
    expect(screen.queryByTestId("agent-activity-pane")).not.toBeInTheDocument();
    expect(screen.queryByTestId("agent-activity-pills")).not.toBeInTheDocument();

    view.frame({ ...PLAN, seq: 2 });
    await screen.findByTestId("agent-activity-pane");
    expect(toggle().parentElement).not.toHaveClass("invisible");
  });

  function wakeAtAPlace(): LiveView {
    setPageWidth(1_000);
    const view = openStopView();
    cleanup();
    const views = liveViewsOf(view);
    views.show(SESSION);
    views.setPlace(SESSION, { id: "stream-history", top: -40 });
    renderPage(view, SESSION);
    return view;
  }

  function orderDrawn(...selectors: readonly string[]): () => readonly string[] {
    const drawn = new Set<string>();
    const watcher = new MutationObserver((records) => {
      for (const node of records.flatMap(({ addedNodes }) => [...addedNodes])) {
        if (!(node instanceof Element)) continue;
        for (const selector of selectors) {
          if (node.matches(selector) || node.querySelector(selector) !== null) drawn.add(selector);
        }
      }
    });
    watcher.observe(document.body, { childList: true, subtree: true });
    spies.push({ mockRestore: () => watcher.disconnect() });
    return () => [...drawn];
  }

  test("a view that wakes at a stored place draws the turn there before its first lists", async () => {
    const view = wakeAtAPlace();
    const turn = '[data-message-id="stream-history"]';
    const pane = '[data-testid="agent-activity-pane"]';
    const drawn = orderDrawn(turn, pane);
    act(() => {
      answer(sockets.latest(), [taggedTurn("history", "Earlier conversation")]);
      view.frame(PLAN);
    });
    await screen.findByTestId("agent-activity-pane");
    expect(drawn()).toEqual([turn, pane]);
  });

  test("a view that wakes at a stored place whose replay does not come draws its first lists after a wait", async () => {
    await onFakeClock(async () => {
      const view = wakeAtAPlace();
      answer(sockets.latest(), []);
      view.frame(PLAN);
      await tick(LISTS_WAIT_MS / 2);
      expect(screen.queryByTestId("agent-activity-pane")).not.toBeInTheDocument();
      await tick(LISTS_WAIT_MS / 2);
      expect(screen.getByTestId("agent-activity-pane")).toBeInTheDocument();
    });
  });

  test("a wide page shows the work beside the conversation, and keeps the pane once the work is cleared", async () => {
    setPageWidth(768);
    const view = openStopView();
    view.frame(PLAN);
    const pane = await screen.findByTestId("agent-activity-pane");
    expect(within(pane).getAllByTestId("agent-todo")).toHaveLength(2);
    expect(screen.queryByTestId("agent-activity-pills")).not.toBeInTheDocument();
    view.frame({ ...PLAN, entries: [], seq: 2 });
    expect(pane).toHaveTextContent("No to-do list and no subagents.");
  });

  test("closing the pane leaves the pills above the message box, and the next view opens as the reader left it", async () => {
    setPageWidth(1_000);
    openStopView().frame(PLAN);
    const pane = await screen.findByTestId("agent-activity-pane");
    expect(toggle()).toHaveAttribute("aria-expanded", "true");
    expect(toggle()).toHaveAttribute("aria-controls", pane.id);
    await userEvent.click(toggle());
    expect(toggle()).toHaveAttribute("aria-expanded", "false");
    expect(toggle()).not.toHaveAttribute("aria-controls");
    expect(toggle()).toHaveFocus();
    expect(screen.queryByTestId("agent-activity-pane")).not.toBeInTheDocument();
    const pills = screen.getByTestId("agent-activity-pills");
    expect(pills).toHaveTextContent("0/2 done · Write the parser");
    expect(precedes(pills, screen.getByTestId("agent-composer"))).toBe(true);

    cleanup();
    openStopView().frame(PLAN);
    await screen.findByTestId("agent-activity-pills");
    expect(screen.queryByTestId("agent-activity-pane")).not.toBeInTheDocument();
    await userEvent.click(toggle());
    expect(screen.getByTestId("agent-activity-pane")).toBeInTheDocument();
  });

  test("a view that comes back draws its pane before the session reports again", async () => {
    setPageWidth(1_000);
    const view = openStopView();
    view.frame(PLAN);
    await screen.findByTestId("agent-activity-pane");
    cleanup();
    renderPage(view, SESSION);
    expect(screen.getByTestId("agent-activity-pane")).toHaveTextContent(
      "Nothing to show until the session reports its work."
    );
  });

  test("a narrow page shows the pills and offers no pane it has no room for", async () => {
    setPageWidth(767);
    openStopView().frame(PLAN);
    await screen.findByTestId("agent-activity-pills");
    expect(screen.queryByTestId("agent-activity-pane")).not.toBeInTheDocument();
    expect(screen.queryByTestId("agent-activity-toggle")).not.toBeInTheDocument();
  });

  test("at 390 px a pill opens its list in a sheet with a ×, focus goes into it and back to the pill, and after a press outside closes it the message box takes letters", async () => {
    setPageWidth(390);
    openStopView().frame(PLAN);
    const pill = await screen.findByRole("button", { name: /^0\/2 done/ });
    await userEvent.click(pill);
    const sheet = await screen.findByRole("dialog", { name: "To-do" });
    await waitFor(() => expect(sheet).toHaveFocus());
    expect(sheet).toHaveAttribute("data-sheet");
    await userEvent.click(within(sheet).getByRole("button", { name: "Close To-do" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(pill).toHaveFocus();

    await userEvent.click(pill);
    await screen.findByRole("dialog", { name: "To-do" });
    await userEvent.click(screen.getByTestId("agent-thread"));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    const box = within(screen.getByTestId("agent-composer")).getByRole("textbox");
    await userEvent.click(box);
    await userEvent.keyboard("q");
    expect(box).toHaveFocus();
    expect(box).toHaveValue("q");
  });

  test("at 800 px with the pane closed a pill opens its list in a popover with no ×, and focus goes into it and back to the pill", async () => {
    setPageWidth(800);
    openStopView().frame(PLAN);
    await screen.findByTestId("agent-activity-pane");
    await userEvent.click(toggle());
    const pill = await screen.findByRole("button", { name: /^0\/2 done/ });
    await userEvent.click(pill);
    const popover = await screen.findByRole("dialog", { name: "To-do" });
    await waitFor(() => expect(popover).toHaveFocus());
    expect(popover).not.toHaveAttribute("data-sheet");
    expect(within(popover).queryByRole("button", { name: "Close To-do" })).toBeNull();
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(pill).toHaveFocus();
  });
});

describe("Stop", () => {
  test("1: a replay with no turn frame explains why there is no Stop", async () => {
    openStopView({ replay: [taggedTurn("history", "Earlier conversation")] });
    const reason = await screen.findByTestId("agent-stop-unavailable");
    noStopButton();
    expect(reason.textContent).toBe(
      "This session does not report its turns, so Dispatch cannot stop it."
    );
  });

  test("1: a commands frame also proves the session answered without reporting a turn", async () => {
    const view = openStopView();
    view.frame({ commands: [], kind: "commands", seq: 1, v: 1 });
    const reason = await screen.findByTestId("agent-stop-unavailable");
    noStopButton();
    expect(reason.textContent).toContain("does not report its turns");
  });

  test("2: a responder signal without a replay shows no Stop or reason", async () => {
    openStopView();
    await waitFor(() => expect(connectionStatus()).toEqual(["Live"]));
    noStopButton();
    expect(screen.queryByTestId("agent-stop-unavailable")).not.toBeInTheDocument();
  });

  test("3: a session that does not answer shows the existing silence line, not Stop", async () => {
    openStopView({ responding: false });
    const empty = await screen.findByTestId("agent-thread-empty");
    noStopButton();
    expect(empty.textContent).toBe(NOT_ANSWERING_EMPTY_TEXT);
    expect(screen.queryByTestId("agent-stop-unavailable")).not.toBeInTheDocument();
  });

  test("5: a running turn that cannot be stopped shows the session's reason", async () => {
    const reason = "This session can stop a turn only at its terminal.";
    const view = openStopView();
    view.frame({ ...RUNNING_TURN, stoppable: false, reason });
    const unavailable = await screen.findByTestId("agent-stop-unavailable");
    noStopButton();
    expect(unavailable.textContent).toBe(reason);
  });

  test("6: a turn ending removes Stop without a reason line", async () => {
    const view = openStopView({ replay: [RUNNING_TURN] });
    await screen.findByRole("button", { name: "Stop" });
    view.frame(IDLE_TURN);
    noStopButton();
    expect(screen.queryByTestId("agent-stop-unavailable")).not.toBeInTheDocument();
  });

  test("7: Stop names the shown turn and is busy independently of Send", async () => {
    const { answer, interrupt } = heldInterrupt();
    const first = Promise.withResolvers<CommentWithTrees>();
    const send = spyOn(api, "createDirectPost")
      .mockReturnValueOnce(first.promise)
      .mockResolvedValueOnce(storedPost("second", "A message during Stop"));
    spies.push(send);
    const user = userEvent.setup();
    openStopView({ replay: [RUNNING_TURN] });
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: "Delivery mode" })).toHaveTextContent(/^Send$/)
    );

    await sendFromLiveView(user, "A message before Stop");
    await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
    await user.click(stopButton());
    await waitFor(() =>
      expect(interrupt).toHaveBeenCalledWith(SESSION, { turn_id: "turn-1" }, keyedAttempt)
    );
    expect(screen.getByRole("button", { name: "Stopping…" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await sendFromLiveView(user, "A message during Stop");
    expect(composerInput()).toHaveValue("");
    await act(async () => first.resolve(storedPost("first", "A message before Stop")));
    await waitFor(() =>
      expect(send).toHaveBeenLastCalledWith(
        SESSION,
        { body: "A message during Stop", delivery: "steer" },
        keyedAttempt,
        DISPATCH_LIVE_VIEW_MESSAGE_SOURCE
      )
    );
    expect(interrupt).toHaveBeenCalledTimes(1);
    await act(async () => answer.resolve(STOPPED));
    expect(await screen.findByTestId("agent-stop-outcome")).toHaveTextContent("The turn stopped.");
  });

  test("8: two Stop presses before React renders busy produce one request", async () => {
    const { answer, interrupt } = heldInterrupt();
    openStopView({ replay: [RUNNING_TURN] });
    const stop = stopButton();
    act(() => {
      stop.click();
      stop.click();
    });
    await screen.findByRole("button", { name: "Stopping…" });
    await act(async () => answer.resolve(STOPPED));
    await screen.findByTestId("agent-stop-outcome");
    expect(interrupt).toHaveBeenCalledTimes(1);
  });

  test("9: stopped is shown even when the session withdrew nothing", async () => {
    mockInterrupt().mockResolvedValue(STOPPED);
    openStopView({ replay: [RUNNING_TURN] });
    await userEvent.setup().click(stopButton());
    expect(await screen.findByTestId("agent-stop-outcome")).toHaveTextContent("The turn stopped.");
    expect(screen.queryByText("Withdrawn")).not.toBeInTheDocument();
  });

  test("10: stopped refetches and marks a stored message and a streamed turn once each", async () => {
    mockInterrupt().mockResolvedValue({ ...STOPPED, withdrawn: ["stored", "streamed"] });
    const command = "!echo hello";
    const view = openStopView({
      messages: [
        { message: message("stored", "Stored message"), replies: [] },
        { message: message("streamed", command), replies: [] },
      ],
    });
    view.frame(taggedTurn("streamed", `${command}\n\n\`\`\`\nThe streamed shell report.\n\`\`\``));
    view.frame(RUNNING_TURN);
    await screen.findByText("Stored message");
    expect(screen.queryByText("Withdrawn")).not.toBeInTheDocument();
    const read = api.listAgentComments as Mock<typeof api.listAgentComments>;
    const before = read.mock.calls.length;
    read.mockResolvedValue(
      [withdrawnRead("stored", "Stored message"), withdrawnRead("streamed", command)].map(agentRow)
    );

    await userEvent.setup().click(stopButton());
    expect(await screen.findAllByText("Withdrawn")).toHaveLength(2);
    expect(read).toHaveBeenCalledTimes(before + 1);
    const turns = screen.getAllByTestId("agent-message-user");
    expect(turns).toHaveLength(2);
    for (const turn of turns) {
      expect(within(turn).getByRole("button", { name: "Send again" })).toBeInTheDocument();
    }
    expect(screen.getByText("The streamed shell report.")).toBeInTheDocument();
  });

  test("11: a new viewer sees Withdrawn and Send again without pressing Stop", async () => {
    const fromOtherSession = withdrawnRead("m2", "Queued from another session");
    openStopView({
      messages: [
        withdrawnRead("m1", "Queued for the session"),
        {
          ...fromOtherSession,
          message: { ...fromOtherSession.message, author: { id: OTHER, kind: "session" } },
        },
      ],
    });
    for (const testId of ["agent-message-user", "agent-message-other"]) {
      const turn = within(await screen.findByTestId(testId));
      expect(turn.getByText("Withdrawn")).toBeInTheDocument();
      expect(turn.getByRole("button", { name: "Send again" })).toBeInTheDocument();
    }
    expect(screen.queryByTestId("agent-stop-outcome")).not.toBeInTheDocument();
  });

  test("12: a withdrawal for another session does not mark this one", async () => {
    openStopView({ messages: [withdrawnRead("m1", "Sent to another session", OTHER)] });
    await screen.findByText("Sent to another session");
    expect(screen.queryByText("Withdrawn")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
  });

  test("a later attempt to the same session clears Withdrawn from its streamed turn", async () => {
    const command = "!echo hello";
    const read = withdrawnRead("m1", command);
    const [first] = read.message.deliveries ?? [];
    if (first === undefined) throw new Error("Expected a withdrawn delivery attempt");
    const view = openStopView({ messages: [read] });
    expect(await screen.findByText("Withdrawn")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Send again" })).toBeInTheDocument();

    const { withdrawn_at: _withdrawnAt, ...prior } = first;
    const second = {
      ...prior,
      accepted_at: "2026-09-27T21:16:19Z",
      attempt: 2,
      created_at: "2026-09-27T21:16:18Z",
      envelope_id: "envelope-m1-retry",
    };
    await view.storeThread([
      { ...read, message: { ...read.message, deliveries: [first, second] } },
    ]);
    view.frame(
      taggedTurn(
        "m1",
        `${command}\n\n\`\`\`\nThe retried shell report.\n\`\`\``,
        "2026-09-27T21:16:20Z"
      )
    );

    expect(await screen.findByText("The retried shell report.")).toBeInTheDocument();
    expect(screen.getAllByTestId("agent-message-user")).toHaveLength(1);
    expect(screen.queryByText("Withdrawn")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
  });

  test("13: message.withdrawn from this session refreshes an open viewer's marks", async () => {
    openStopView({
      events: true,
      messages: [{ message: message("m1", "Queued for the session"), replies: [] }],
    });
    await screen.findByText("Queued for the session");
    expect(screen.queryByText("Withdrawn")).not.toBeInTheDocument();
    const read = api.listAgentComments as Mock<typeof api.listAgentComments>;
    const before = read.mock.calls.length;
    read.mockResolvedValue([withdrawnRead("m1", "Queued for the session")].map(agentRow));
    const socket = sockets.latest();
    const { sub } = socket.subscribed("events");
    await onFakeClock(async () => {
      act(() => {
        socket.receive({ type: "events_start", sub, since: "0", replay_complete: true });
        socket.receive({
          type: "event",
          sub,
          id: "1",
          event: {
            actor: { id: "sami", kind: "user" },
            created_at: "2026-09-27T21:16:17Z",
            id: 1,
            issue_key: null,
            notify: false,
            payload: {
              attempt: 1,
              message_id: "m1",
              session_id: SESSION,
              target: `session:${SESSION}`,
              turn_id: "turn-1",
            },
            seq: 1,
            type: "message.withdrawn",
          },
        });
      });
      await jump(MIN_REFETCH_INTERVAL_MS);
      expect(await screen.findByText("Withdrawn")).toBeInTheDocument();
    });
    expect(read).toHaveBeenCalledTimes(before + 1);
    expect(screen.queryByTestId("agent-stop-outcome")).not.toBeInTheDocument();
  });

  test("14: Send again double-pressed sends the stored body once in the current mode", async () => {
    const first = Promise.withResolvers<CommentWithTrees>();
    const send = spyOn(api, "createDirectPost")
      .mockReturnValueOnce(first.promise)
      .mockResolvedValueOnce(storedPost("sent-again", "Queued for the session"));
    spies.push(send);
    openStopView({ messages: [withdrawnRead("m1", "Queued for the session")] });
    const user = userEvent.setup();
    await modeSettled("steer");
    await pickMode(user, "aside");
    const again = await screen.findByRole("button", { name: "Send again" });
    act(() => {
      again.click();
      again.click();
    });
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith(
        SESSION,
        { body: "Queued for the session", delivery: "aside" },
        keyedAttempt,
        DISPATCH_LIVE_VIEW_MESSAGE_SOURCE
      )
    );
    expect(send).toHaveBeenCalledTimes(1);
    await act(async () => first.resolve(storedPost("new-message", "Queued for the session")));
    await waitFor(() => expect(again).not.toHaveAttribute("aria-disabled"));
    expect(send).toHaveBeenCalledTimes(1);
    await user.click(again);
    await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
    const [key, next] = sentKeys(send);
    expect(next).not.toBe(key);
  });

  // If this test fails because it is brittle, delete it.
  test("Send again times its original press once and keeps the live-view source", async () => {
    const answer = Promise.withResolvers<Response>();
    const fetchSend = jest.fn((_input: RequestInfo | URL, _init?: RequestInit) => answer.promise);
    const client = createApiClient(fetchSend);
    const send = spyOn(api, "createDirectPost").mockImplementation((...args) =>
      client.createDirectPost(...args)
    );
    const begin = spyOn(browserTimings, "beginNamedPress");
    spies.push(
      send,
      begin,
      spyOn(rum, "rumTracking").mockReturnValue(true),
      spyOnTimingMarks(),
      spyOn(rum, "setRumUser").mockReturnValue("changed"),
      spyOn(rum, "startRumView").mockImplementation(() => {})
    );
    const originalURL = location.href;
    const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    const path = `/agents/${SESSION}/live`;
    history.replaceState(null, "", path);
    browserTimings.startBrowserVisit(path, "/agents/:sessionId/live", "live", undefined);
    try {
      openStopView({ messages: [withdrawnRead("m1", "Queued for the session")] });
      const again = await screen.findByRole("button", { name: "Send again" });
      const press = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
      const duplicate = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
      Object.defineProperty(press, "isTrusted", { value: true });
      Object.defineProperty(duplicate, "isTrusted", { value: true });
      act(() => {
        again.dispatchEvent(press);
        again.dispatchEvent(duplicate);
      });
      await waitFor(() => expect(fetchSend).toHaveBeenCalledTimes(1));
      expect(send).toHaveBeenCalledTimes(1);
      expect(begin).toHaveBeenCalledTimes(1);
      expect(begin).toHaveBeenCalledWith(TIMING_MARK.liveSend, press);
      const headers = new Headers(fetchSend.mock.calls[0]?.[1]?.headers);
      expect(headers.get(DISPATCH_TIMING_HEADER)).toBe("1");
      expect(headers.get(DISPATCH_MESSAGE_SOURCE_HEADER)).toBe(DISPATCH_LIVE_VIEW_MESSAGE_SOURCE);
      await act(async () =>
        answer.resolve(
          Response.json(message("00000000-0000-4000-8000-000000000001", "Queued for the session"), {
            headers: { [DISPATCH_TIMING_ID_HEADER]: "6b8adbc8-9422-4055-9250-4d858c646d17" },
            status: 201,
          })
        )
      );
      await waitFor(() => expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument());
    } finally {
      browserTimings.identifyBrowserUser(undefined);
      history.replaceState(null, "", originalURL);
      if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
      else Object.defineProperty(document, "hidden", hidden);
    }
  });

  test("Send again hands the focus on once the read its send's landing starts draws the new attempt", async () => {
    const withdrawn = withdrawnRead("m1", "Queued for the session");
    const [first] = withdrawn.message.deliveries ?? [];
    if (first === undefined) throw new Error("Expected a withdrawn delivery attempt");
    const answer = Promise.withResolvers<CommentWithTrees>();
    const send = spyOn(api, "createDirectPost").mockReturnValue(answer.promise);
    spies.push(send);
    const user = userEvent.setup();
    openStopView({ inMain: true, messages: [withdrawn] });
    const fixup = emulateChromiumFocusFixup();
    try {
      const again = await screen.findByRole("button", { name: "Send again" });
      act(() => again.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
      const reread = Promise.withResolvers<AgentCommentRow[]>();
      (api.listAgentComments as Mock<typeof api.listAgentComments>).mockReturnValue(reread.promise);
      await act(async () => answer.resolve(storedPost("sent-again", "Queued for the session")));
      await afterFrameAndTasks();
      expect(again).toHaveFocus();
      expect(heldNotDisabled(again as HTMLButtonElement, "Send again")).toBe(true);
      const { withdrawn_at: _withdrawnAt, ...prior } = first;
      const second = {
        ...prior,
        accepted_at: "2026-09-27T21:16:19Z",
        attempt: 2,
        created_at: "2026-09-27T21:16:18Z",
        envelope_id: "envelope-m1-retry",
      };
      await act(async () =>
        reread.resolve([
          agentRow({
            ...withdrawn,
            message: { ...withdrawn.message, deliveries: [first, second] },
          }),
        ])
      );
      await afterFrameAndTasks();
      expect(screen.queryByText("Withdrawn")).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
      expect(
        within(screen.getByTestId("agent-view-header")).getByRole("button", { name: "Pin Planner" })
      ).toHaveFocus();
    } finally {
      disarm();
      fixup();
    }
  });

  test("Send again stays held through its own landing's read while another turn's Send again lands", async () => {
    const withdrawn = [
      withdrawnRead("m1", "Queued for the session"),
      withdrawnRead("m2", "Queued after it"),
    ];
    const firstAnswer = Promise.withResolvers<CommentWithTrees>();
    const secondAnswer = Promise.withResolvers<CommentWithTrees>();
    const send = spyOn(api, "createDirectPost")
      .mockReturnValueOnce(firstAnswer.promise)
      .mockReturnValueOnce(secondAnswer.promise);
    spies.push(send);
    const user = userEvent.setup();
    openStopView({ inMain: true, messages: withdrawn });
    const fixup = emulateChromiumFocusFixup();
    try {
      const [firstAgain, secondAgain] = await waitFor(() => {
        const buttons = screen.getAllByRole("button", { name: "Send again" });
        expect(buttons).toHaveLength(2);
        return buttons as HTMLButtonElement[];
      });
      if (firstAgain === undefined || secondAgain === undefined) {
        throw new Error("Expected two Send again buttons");
      }
      act(() => firstAgain.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
      act(() => secondAgain.focus());
      await user.keyboard("{Enter}");
      expect(heldNotDisabled(secondAgain, "the second Send again")).toBe(true);
      expect(send).toHaveBeenCalledTimes(1);

      const read = api.listAgentComments as Mock<typeof api.listAgentComments>;
      const firstRead = Promise.withResolvers<AgentCommentRow[]>();
      read.mockReturnValue(firstRead.promise);
      await act(async () =>
        firstAnswer.resolve(storedPost("sent-again-1", "Queued for the session"))
      );
      await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
      expect(heldNotDisabled(firstAgain, "the first Send again")).toBe(true);
      const reread = Promise.withResolvers<AgentCommentRow[]>();
      read.mockReturnValue(reread.promise);
      await act(async () => secondAnswer.resolve(storedPost("sent-again-2", "Queued after it")));
      await afterFrameAndTasks();
      expect(heldNotDisabled(firstAgain, "the first Send again")).toBe(true);
      expect(heldNotDisabled(secondAgain, "the second Send again")).toBe(true);

      await act(async () =>
        reread.resolve(
          withdrawn.map((turn) => {
            const [prior] = turn.message.deliveries ?? [];
            if (prior === undefined) throw new Error("Expected a withdrawn delivery attempt");
            const { withdrawn_at: _withdrawnAt, ...attempt } = prior;
            const retry = {
              ...attempt,
              accepted_at: "2026-09-27T21:16:19Z",
              attempt: 2,
              created_at: "2026-09-27T21:16:18Z",
              envelope_id: `${prior.envelope_id}-retry`,
            };
            return agentRow({ ...turn, message: { ...turn.message, deliveries: [prior, retry] } });
          })
        )
      );
      await afterFrameAndTasks();
      expect(screen.queryByText("Withdrawn")).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
    } finally {
      disarm();
      fixup();
    }
  });

  test("15: nothing to stop is shown", async () => {
    mockInterrupt().mockResolvedValue({ outcome: "nothing_to_stop", turn_id: "turn-1" });
    openStopView({ replay: [RUNNING_TURN] });
    await userEvent.setup().click(stopButton());
    expect(await screen.findByTestId("agent-stop-outcome")).toHaveTextContent(
      "There was nothing to stop."
    );
  });

  test("16: cannot stop shows the reason the session supplied", async () => {
    const reason = "This turn cannot be stopped at this point.";
    mockInterrupt().mockResolvedValue({ outcome: "cannot_stop", reason, turn_id: "turn-1" });
    openStopView({ replay: [RUNNING_TURN] });
    await userEvent.setup().click(stopButton());
    expect(await screen.findByTestId("agent-stop-outcome")).toHaveTextContent(reason);
  });

  test("17: AGENT_NO_ANSWER warns the turn may still stop and does not retry", async () => {
    const interrupt = mockInterrupt().mockRejectedValue(NO_STOP_ANSWER);
    const view = openStopView({ replay: [RUNNING_TURN] });
    await onFakeClock(async () => {
      await userOnFakeClock().click(stopButton());
      await tick(2_000);
      expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent(
        "The session did not answer. The turn may still stop."
      );
      expect(interrupt).toHaveBeenCalledTimes(1);
      view.frame(IDLE_TURN);
      expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent("The turn has ended.");
      expect(interrupt).toHaveBeenCalledTimes(1);
    });
  });

  test("17: AGENT_NO_ANSWER with no_responder is final and never warns of a late stop", async () => {
    const fetch = jest.fn(async () =>
      Response.json(
        { code: "AGENT_NO_ANSWER", error: "no answer from session", cause: "no_responder" },
        { status: 409 }
      )
    );
    const client = createApiClient(fetch);
    const interrupt = mockInterrupt().mockImplementation(client.interruptAgent.bind(client));
    const view = openStopView({ replay: [RUNNING_TURN] });
    await userEvent.setup().click(stopButton());
    const outcome = await screen.findByTestId("agent-stop-outcome");
    expect(outcome).toHaveTextContent("The stop reached no session. Nothing stopped.");
    expect(screen.queryByText(/The turn may still stop/)).not.toBeInTheDocument();
    expect(interrupt).toHaveBeenCalledTimes(1);
    expect(fetch).toHaveBeenCalledTimes(1);
    view.frame(IDLE_TURN);
    expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent(
      "The stop reached no session. Nothing stopped."
    );
    view.frame({ ...NEXT_TURN, seq: 4 });
    expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent(
      "The stop reached no session. Nothing stopped."
    );
    expect(screen.queryByText(/The turn may still stop/)).not.toBeInTheDocument();
    expect(interrupt).toHaveBeenCalledTimes(1);
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  for (const [name, cause] of [
    ["timeout", "timeout"],
    ["unreadable", "unreadable"],
    ["no cause", undefined],
    ["an unknown cause", "future"],
    ["a non-text cause", null],
  ] as const) {
    test(`17: AGENT_NO_ANSWER with ${name} preserves the warning and idle-frame transition`, async () => {
      const fetch = jest.fn(async () =>
        Response.json(
          { code: "AGENT_NO_ANSWER", error: "no answer from session", cause },
          { status: 409 }
        )
      );
      const client = createApiClient(fetch);
      const interrupt = mockInterrupt().mockImplementation(client.interruptAgent.bind(client));
      const view = openStopView({ replay: [RUNNING_TURN] });
      await userEvent.setup().click(stopButton());
      const outcome = await screen.findByTestId("agent-stop-outcome");
      expect(outcome).toHaveTextContent("The session did not answer. The turn may still stop.");
      expect(interrupt).toHaveBeenCalledTimes(1);
      expect(fetch).toHaveBeenCalledTimes(1);
      view.frame(IDLE_TURN);
      expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent("The turn has ended.");
      expect(interrupt).toHaveBeenCalledTimes(1);
      expect(fetch).toHaveBeenCalledTimes(1);
    });
  }

  test("17: a different 4xx is also final and shows Dispatch's refusal", async () => {
    const error = "You cannot stop this session.";
    const interrupt = mockInterrupt().mockRejectedValue(new ApiError(403, { error }));
    openStopView({ replay: [RUNNING_TURN] });
    await userEvent.setup().click(stopButton());
    expect(await screen.findByTestId("agent-stop-outcome")).toHaveTextContent(error);
    expect(interrupt).toHaveBeenCalledTimes(1);
  });

  // If this test fails because it is brittle, delete it.
  test.each(lateEndings)(
    "a stop %s may have been made, and Stop again sends a new one",
    async (_ending, { end, stopped }) => {
      const interrupt = mockInterrupt().mockRejectedValue(
        new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
      );
      const view = renderLiveView({
        agentState: {},
        messages: [],
        putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
        replay: [RUNNING_TURN],
        responding: true,
      });
      await onFakeClock(async () => {
        const user = userOnFakeClock();
        await user.click(stopButton());
        await end(view, interrupt);
        expect(screen.getByTestId("agent-stop-outcome").textContent).toBe(
          stoppedWriteNote("the stop of this turn", "made", {
            anew: "Pressing Stop again sends a new stop.",
            stopped,
          })
        );
        const tried = interrupt.mock.calls.length;
        const next = Promise.withResolvers<AgentInterruptResponse>();
        interrupt.mockReturnValueOnce(next.promise);
        await user.click(stopButton());
        await act(async () => next.resolve(STOPPED));
        await tick(0);
        expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent("The turn stopped.");
        expect(interrupt).toHaveBeenCalledTimes(tried + 1);
        const keys = new Set(interrupt.mock.calls.map(([, , bounds]) => bounds.key));
        expect(keys.size).toBe(2);
      });
    }
  );

  test("18: an idle replay after a restart ends the pressed turn even at a lower sequence", async () => {
    mockInterrupt().mockRejectedValue(NO_STOP_ANSWER);
    openStopView({ replay: [{ ...RUNNING_TURN, seq: 90 }] });
    await userEvent.setup().click(stopButton());
    expect(await screen.findByTestId("agent-stop-outcome")).toHaveTextContent(
      "The session did not answer. The turn may still stop."
    );
    const first = sockets.latest();
    act(() => first.restart());
    await waitFor(() => expect(sockets.latest()).not.toBe(first));
    const second = sockets.latest();
    act(() => second.open());
    answer(second, [{ ...IDLE_TURN, seq: 1 }]);
    expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent("The turn has ended.");
  });

  test("20: a new turn during the request does not change the pressed turn id", async () => {
    const { answer, interrupt } = heldInterrupt();
    const view = openStopView({ replay: [RUNNING_TURN] });
    await userEvent.setup().click(stopButton());
    view.frame(NEXT_TURN);
    await act(async () => answer.resolve(STOPPED));
    await screen.findByTestId("agent-stop-outcome");
    expect(interrupt).toHaveBeenCalledWith(SESSION, { turn_id: "turn-1" }, keyedAttempt);
    expect(stopButton()).not.toHaveAttribute("aria-disabled");
    interrupt.mockResolvedValue({ ...STOPPED, turn_id: "turn-2" });
    await userEvent.setup().click(stopButton());
    await waitFor(() =>
      expect(interrupt).toHaveBeenLastCalledWith(SESSION, { turn_id: "turn-2" }, keyedAttempt)
    );
    await screen.findByTestId("agent-stop-outcome");
  });

  test("21: the stopped result stays when a queued Send starts a new stoppable turn", async () => {
    mockInterrupt().mockResolvedValue(STOPPED);
    const view = openStopView({ replay: [RUNNING_TURN] });
    await userEvent.setup().click(stopButton());
    await screen.findByTestId("agent-stop-outcome");
    view.frame(NEXT_TURN);
    expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent("The turn stopped.");
    expect(stopButton()).not.toHaveAttribute("aria-disabled");
  });

  test("22: an older turn frame cannot bring Stop back", async () => {
    const view = openStopView({ replay: [RUNNING_TURN] });
    await screen.findByRole("button", { name: "Stop" });
    view.frame(IDLE_TURN);
    view.frame(RUNNING_TURN);
    noStopButton();
  });

  test("23: a reconnect takes the replay's latest turn but keeps the result and mark", async () => {
    mockInterrupt().mockResolvedValue(STOPPED);
    openStopView({
      messages: [withdrawnRead("m1", "Not taken from the queue")],
      replay: [taggedTurn("m1", "Not taken from the queue"), RUNNING_TURN],
    });
    await screen.findByText("Withdrawn");
    await userEvent.setup().click(stopButton());
    await screen.findByTestId("agent-stop-outcome");
    const first = sockets.latest();
    act(() => first.restart());
    await waitFor(() => expect(sockets.latest()).not.toBe(first));
    const second = sockets.latest();
    act(() => second.open());
    answer(second, [IDLE_TURN, RUNNING_TURN]);
    noStopButton();
    expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent("The turn stopped.");
    expect(screen.getAllByText("Withdrawn")).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Send again" })).toBeInTheDocument();
  });

  test("24: the next send clears the stop outcome", async () => {
    mockInterrupt().mockResolvedValue(STOPPED);
    spies.push(spyOn(api, "createDirectPost").mockResolvedValue(storedPost("new", "Try again")));
    const user = userEvent.setup();
    openStopView({ replay: [RUNNING_TURN] });
    await user.click(stopButton());
    await screen.findByTestId("agent-stop-outcome");
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: "Delivery mode" })).toHaveTextContent(/^Send$/)
    );
    await sendFromLiveView(user, "Try again");
    expect(screen.queryByTestId("agent-stop-outcome")).not.toBeInTheDocument();
  });

  test("24: the next Stop press clears the previous outcome while it waits", async () => {
    const next = Promise.withResolvers<AgentInterruptResponse>();
    const interrupt = mockInterrupt()
      .mockResolvedValueOnce(STOPPED)
      .mockReturnValueOnce(next.promise);
    const user = userEvent.setup();
    const view = openStopView({ replay: [RUNNING_TURN] });
    await user.click(stopButton());
    await screen.findByTestId("agent-stop-outcome");
    view.frame(NEXT_TURN);
    await user.click(stopButton());
    expect(screen.queryByTestId("agent-stop-outcome")).not.toBeInTheDocument();
    await act(async () => next.resolve({ outcome: "nothing_to_stop", turn_id: "turn-2" }));
    await screen.findByTestId("agent-stop-outcome");
    expect(interrupt).toHaveBeenCalledTimes(2);
  });

  test("25: an unlisted session gets Stop from its contract frames alone", async () => {
    const view = renderLiveView({
      agentState: {},
      agents: [],
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    });
    act(() => sockets.latest().open());
    view.frame({
      kind: "turn",
      running: true,
      seq: 7,
      stoppable: true,
      turnId: "stand-in/opaque",
      v: 1,
    });
    expect(await screen.findByRole("button", { name: "Stop" })).toBeInTheDocument();
  });

  test.each([
    ["before its answer", true],
    ["after its answer", false],
  ] as const)("Stop hands the focus on once the turn ends %s", async (_order, endsFirst) => {
    const { answer } = heldInterrupt();
    const user = userEvent.setup();
    const view = openStopView({ inMain: true, replay: [RUNNING_TURN] });
    const stopFixup = emulateChromiumFocusFixup();
    try {
      const stop = stopButton();
      act(() => stop.focus());
      await user.keyboard("{Enter}");
      await screen.findByRole("button", { name: "Stopping…" });
      if (endsFirst) view.frame(IDLE_TURN);
      await act(async () => answer.resolve(STOPPED));
      expect(await screen.findByTestId("agent-stop-outcome")).toHaveTextContent(
        "The turn stopped."
      );
      await afterFrameAndTasks();
      if (!endsFirst) view.frame(IDLE_TURN);
      await afterFrameAndTasks();
      noStopButton();
      expect(screen.getByRole("combobox", { name: "Delivery mode" })).toHaveFocus();
    } finally {
      disarm();
      stopFixup();
    }
  });

  test.each([
    [
      "a landing with no answer",
      new ApiError(409, { code: "KEY_COMMITTED", error: "made" }),
      "Dispatch could not confirm whether the turn stopped.",
    ],
    [
      "AGENT_NO_ANSWER timeout",
      new ApiError(409, { cause: "timeout", code: "AGENT_NO_ANSWER", error: "no answer" }),
      "The session did not answer. The turn may still stop.",
    ],
    ...lateEndings.map(
      ([ending, { stopped }]) =>
        [
          `a stop ${ending}`,
          stopped,
          stoppedWriteNote("the stop of this turn", "made", {
            anew: "Pressing Stop again sends a new stop.",
            stopped,
          }),
        ] as const
    ),
  ] as const)(
    "a stop that may have been made (%s) hands the focus on once the turn ends",
    async (_answer, ending, outcome) => {
      const { answer } = heldInterrupt();
      const user = userEvent.setup();
      const view = openStopView({ inMain: true, replay: [RUNNING_TURN] });
      const stopFixup = emulateChromiumFocusFixup();
      try {
        const stop = stopButton();
        act(() => stop.focus());
        await user.keyboard("{Enter}");
        await screen.findByRole("button", { name: "Stopping…" });
        await act(async () => answer.reject(ending));
        expect(await screen.findByTestId("agent-stop-outcome")).toHaveTextContent(outcome);
        await afterFrameAndTasks();
        view.frame(IDLE_TURN);
        await afterFrameAndTasks();
        noStopButton();
        expect(screen.getByRole("combobox", { name: "Delivery mode" })).toHaveFocus();
      } finally {
        disarm();
        stopFixup();
      }
    }
  );

  test("a stop that reached no session (no_responder) leaves Stop pressable", async () => {
    const { answer, interrupt } = heldInterrupt();
    const user = userEvent.setup();
    openStopView({ inMain: true, replay: [RUNNING_TURN] });
    const stopFixup = emulateChromiumFocusFixup();
    try {
      const stop = stopButton();
      act(() => stop.focus());
      await user.keyboard("{Enter}");
      await screen.findByRole("button", { name: "Stopping…" });
      await act(async () =>
        answer.reject(
          new ApiError(409, { cause: "no_responder", code: "AGENT_NO_ANSWER", error: "no answer" })
        )
      );
      expect(await screen.findByTestId("agent-stop-outcome")).toHaveTextContent(
        "The stop reached no session. Nothing stopped."
      );
      await afterFrameAndTasks();
      expect(screen.queryByRole("button", { name: "Stopping…" })).not.toBeInTheDocument();
      expect(stopButton()).not.toHaveAttribute("aria-disabled");
      expect(stopButton()).toHaveFocus();
      interrupt.mockResolvedValue(STOPPED);
      await user.keyboard("{Enter}");
      await waitFor(() =>
        expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent("The turn stopped.")
      );
      expect(interrupt).toHaveBeenCalledTimes(2);
    } finally {
      disarm();
      stopFixup();
    }
  });
});

async function nextRegistryRead(queryClient: QueryClient, agents: Agent[] | Error): Promise<void> {
  answerRegistry(agents, {
    listAgentStates: api.listAgentStates as Mock<typeof api.listAgentStates>,
    listAgents: api.listAgents as Mock<typeof api.listAgents>,
  });
  await act(async () => {
    await queryClient.refetchQueries({ queryKey: ["agent-states"] });
  });
}

function SessionLinks(): ReactNode {
  return (
    <nav aria-label="Test sessions">
      <Link to={`/agents/${SESSION}/live`}>Switch to Planner</Link>
      <Link to={`/agents/${OTHER}/live`}>Switch to Reviewer</Link>
    </nav>
  );
}

const CONNECTION_LABELS = [
  "Connecting to the session",
  "Live",
  "Not answering",
  "Not in the session list",
  "Reconnecting",
  "The agent does not answer",
  "This session's conversation is unavailable",
];

function connectionStatus(view: HTMLElement = screen.getByTestId("agent-conversation")): string[] {
  return CONNECTION_LABELS.filter((label) => within(view).queryByText(label) !== null);
}

test("the live view shows the session's Dispatch replies to direct messages and marks them read", async () => {
  const putAgentState = answerAgentStates().mockImplementation(async (_session, input) => ({
    cleared_before: input.cleared_before ?? undefined,
    read_through: input.read_through ?? undefined,
    unread_replies: 0,
  }));
  renderLiveView({
    agentState: { [SESSION]: { unread_replies: 2 } },
    messages: conversation,
    putAgentState,
  });

  const thread = await screen.findByTestId("agent-thread");
  await expect(within(thread).findByText("Where is the dashboard?")).resolves.toBeTruthy();
  const replies = await within(thread).findAllByTestId("agent-dispatch-reply");
  expect(replies.map((reply) => reply.textContent)).toEqual([
    expect.stringContaining("Switching to it now."),
    expect.stringContaining("Done: it is at /dash."),
  ]);
  await waitFor(() =>
    expect(putAgentState).toHaveBeenCalledWith(
      SESSION,
      { read_through: "2026-09-27T21:20:28Z" },
      keyedAttempt
    )
  );
});

test("the live view retries a read mark that failed to save", async () => {
  const refused = Promise.withResolvers<UserAgentState>();
  const putAgentState = answerAgentStates()
    .mockReturnValueOnce(refused.promise)
    .mockImplementation(async (_session, input) => ({
      cleared_before: input.cleared_before ?? undefined,
      read_through: input.read_through ?? undefined,
      unread_replies: 0,
    }));
  renderLiveView({
    agentState: { [SESSION]: { unread_replies: 2 } },
    messages: conversation,
    putAgentState,
  });

  await waitFor(() => expect(putAgentState).toHaveBeenCalledTimes(1));
  await onFakeClock(async () => {
    await act(async () => {
      refused.reject(new ApiError(503, { code: "UNAVAILABLE", error: "restarting" }));
    });
    await jump(FIRST_BACKOFF_MS);
    await waitFor(() => expect(putAgentState).toHaveBeenCalledTimes(2));
  });
  const [first, retried] = putAgentState.mock.calls;
  expect(retried?.[0]).toBe(SESSION);
  expect(retried?.[1]).toEqual(first?.[1]);
  expect(retried?.[2]).toEqual(keyedAttempt);
  expect(retried?.[2]?.key).toBe(first?.[2]?.key);
});

test("the live view attributes other people's messages to the session to their authors", async () => {
  renderLiveView({
    agentState: {},
    messages: [
      { message: message("m1", "Mine: where is the dashboard?"), replies: [] },
      {
        message: message("m2", "Alice here: status?", {
          author: { id: "alice", kind: "user" },
          created_at: "2026-09-27T21:18:00Z",
        }),
        replies: [],
      },
      {
        message: message("m3", "Bob on the issue: ship it?", {
          author: { id: "bob", kind: "user" },
          created_at: "2026-09-27T21:19:00Z",
          issue_key: "CORE-1",
        }),
        replies: [],
      },
      {
        message: message("m4", "Reviewer: merged.", {
          author: {
            id: "reviewer-session-id",
            kind: "session",
            origin: { session_title: "Reviewer (stamped)" },
          },
          created_at: "2026-09-27T21:19:30Z",
          issue_key: "CORE-2",
        }),
        replies: [],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });

  const thread = await screen.findByTestId("agent-thread");
  await expect(within(thread).findByText("Alice here: status?")).resolves.toBeTruthy();
  const own = within(thread).getAllByTestId("agent-message-user");
  expect(own.map((node) => node.textContent)).toEqual(["Mine: where is the dashboard?"]);
  const others = within(thread).getAllByTestId("agent-message-other");
  expect(others.map((node) => node.textContent)).toEqual([
    "aliceAlice here: status?",
    "bob · CORE-1Bob on the issue: ship it?",
    "Reviewer (stamped) · CORE-2Reviewer: merged.",
  ]);
  const reviewer = others[2]?.querySelector('[data-agent-name="reviewer-session-id"]');
  if (!(reviewer instanceof HTMLElement)) throw new Error("the reviewer is not an AgentName");
  await waitFor(() => expect(reviewer).toHaveAttribute("data-agent-state", "not-running"));
  expect(within(reviewer).getByRole("link", { name: "Reviewer (stamped)" })).toHaveAttribute(
    "href",
    "/agents/reviewer-session-id/live"
  );
});

function announcedCard(post: string, type: string): string {
  return [
    "envoy:",
    `  to: you (${SESSION})`,
    "  from: dispatch",
    "  reply_with:",
    `    command: dispatch comment --issue CORE-1 --body ... --reply-to ${post}`,
    "  dispatch:",
    "    owner: CORE-1",
    `    type: ${type}`,
    "    attempt: 1",
    "    actor:",
    "      kind: user",
    "      id: bob",
    "    payload:",
    `      id: ${post}`,
    "      body: Ship it today?",
  ].join("\n");
}

const PI_CARD = (at: number, card: string) => ({
  id: `c${at}:delivery`,
  texts: [`Envoy message from dispatch:\n\n\`\`\`\n${card}\n\`\`\``],
});
const CLAUDE_CARD = (at: number, card: string) => ({
  id: `e:${at}`,
  texts: ["Envoy message from dispatch:", card],
});

test.each([
  ["Oh My Pi's card", PI_CARD],
  ["Claude Code's card", CLAUDE_CARD],
])("a post on an issue stands once, where %s of it reached the agent", async (_, cardAt) => {
  const at = Date.parse("2026-09-28T09:00:00Z");
  const frame = (seq: number, { id, texts }: { id: string; texts: string[] }) => {
    const { message: turn, ...rest } = userFrame(seq, at + seq, "");
    const parts = texts.map((text) => ({ text, type: "text" as const }));
    return { ...rest, message: { ...turn, id, parts } } satisfies AgentStreamFrame;
  };
  const onIssue = { author: { id: "bob", kind: "user" }, issue_key: "CORE-1" } as const;
  renderLiveView({
    agentState: {},
    messages: [
      { message: message("m1", "Ship it today?", onIssue), replies: [] },
      {
        message: message("m2", "Never delivered.", {
          ...onIssue,
          created_at: "2026-09-27T21:16:16Z",
        }),
        replies: [],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      userFrame(1, at + 1, "Typed before it."),
      frame(2, cardAt(at + 2, announcedCard("m1", "comment.created"))),
      frame(3, cardAt(at + 3, announcedCard("m2", "comment.resolved"))),
      frame(4, cardAt(at + 4, announcedCard("m3", "comment.created"))),
    ],
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  await thread.findByText("Typed before it.");
  await thread.findByText("Never delivered.");
  const rows = [...document.querySelectorAll("[data-message-id]")];
  expect(rows.map((row) => row.getAttribute("data-message-id"))).toEqual([
    "dispatch:m2",
    `u${at + 1}`,
    "dispatch:m1",
    cardAt(at + 3, "").id,
    cardAt(at + 4, "").id,
  ]);
  expect(rows[2]).toHaveAttribute("data-testid", "agent-message-other");
  expect(rows[2]).toHaveTextContent("bob · CORE-1Ship it today?");
  expect(rows.slice(3).map((row) => row.getAttribute("data-testid"))).toEqual([
    "agent-message-event",
    "agent-message-event",
  ]);
});

test("the live view's header names the agent with its running state and no link", async () => {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: spyOn(api, "putAgentState").mockResolvedValue({ unread_replies: 0 }),
  });

  const heading = await screen.findByRole("heading", { level: 1 });
  await waitFor(() => expect(heading.textContent).toBe("Planner"));
  const name = heading.querySelector(`[data-agent-name="${SESSION}"]`);
  expect(name?.getAttribute("data-agent-state")).toBe("running");
  expect(within(heading).getByRole("img", { name: "Running" })).toBeTruthy();
  expect(heading.querySelector("a")).toBeNull();
});

test("the live view orders two stored messages in one millisecond by their microseconds", async () => {
  renderLiveView({
    agentState: {},
    messages: [
      {
        message: message("m2", "Written second", { created_at: "2026-09-27T21:16:15.1208Z" }),
        replies: [],
      },
      {
        message: message("m1", "Written first", { created_at: "2026-09-27T21:16:15.1201Z" }),
        replies: [],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Written second");
  expect(
    within(thread)
      .getAllByTestId("agent-message-user")
      .map((node) => node.textContent)
  ).toEqual(["Written first", "Written second"]);
});

function userFrame(seq: number, at: number, text: string, dispatchMessageId?: string) {
  return {
    kind: "message",
    message: {
      at,
      id: `u${at}`,
      parts: [{ text, type: "text" }],
      role: "user",
      streaming: false,
      ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
    },
    seq,
    v: 1,
  } as const satisfies AgentStreamFrame;
}

test("runtime events and Pi cards name their senders and keep their full folded words after replay", async () => {
  const at = Date.parse("2026-09-27T21:16:15.120Z");
  const eventFrame = (seq: number, id: string, ...parts: string[]) => {
    const frame = userFrame(seq, at + seq - 1, "");
    return {
      ...frame,
      message: {
        ...frame.message,
        id,
        parts: parts.map((text) => ({ text, type: "text" as const })),
      },
    } satisfies AgentStreamFrame;
  };
  const shortSource = "Oh My Pi plug-in **R&D** [source](dispatch://CORE-1) <native>:";
  const shortBody =
    "  Notice: **literal** [web](https://example.test/path) [issue](dispatch://CORE-1)\n<img src=x onerror=alert(1)>";
  const short = eventFrame(1, "e:omp:short", shortSource, shortBody);
  const longSource = "Claude Code background result:";
  const longBody = `Opening words.\n${"  line with café and 🚀\r\n".repeat(4_000)}Final words.  `;
  const longPreview = `${longBody.split("\n", 6).join("\n")}…`;
  const long = eventFrame(2, "e:claude:long", longSource, longBody);
  const cardSource = "Envoy message from ExpertPathReport:";
  const cardBody = "envoy:\n  from: ExpertPathReport\n  message: <script>ignored()</script>";
  const piCard = eventFrame(3, `c${at + 2}:notice`, `${cardSource}\n\n\`\`\`\n${cardBody}\n\`\`\``);
  const live = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [],
  });
  live.frame(short);
  live.frame(long);
  live.frame(piCard);

  const thread = within(await screen.findByTestId("agent-thread"));
  const sourceOf = (row: HTMLElement) => within(row).getByTestId("agent-event-source").textContent;
  const rows = () => thread.getAllByTestId("agent-message-event");
  await waitFor(() => expect(rows().map(sourceOf)).toContain(cardSource));
  const ids = [short.message.id, long.message.id, piCard.message.id];
  const [shortRow, longRow, cardRow] = rows();
  if (shortRow === undefined || longRow === undefined || cardRow === undefined) {
    throw new Error("the live stream did not draw all three event rows");
  }
  const bodyOf = (row: HTMLElement) => within(row).getByTestId("agent-event-body");
  expect(thread.queryAllByRole("heading")).toEqual([]);
  expect(rows().map((row) => row.getAttribute("data-message-id"))).toEqual(ids);
  expect(sourceOf(shortRow)).toBe(shortSource);
  expect(bodyOf(shortRow).textContent).toBe(shortBody);
  expect(shortRow.querySelector("a, img, strong")).toBeNull();
  expect(within(shortRow).queryByRole("button")).toBeNull();
  expect(sourceOf(longRow)).toBe(longSource);
  expect(sourceOf(cardRow)).toBe(cardSource);
  expect(bodyOf(cardRow).textContent).toBe(cardBody);
  expect(bodyOf(cardRow).tagName).toBe("PRE");
  expect(cardRow.querySelector("script")).toBeNull();
  expect(thread.queryByTestId("agent-message-user")).toBeNull();

  const toggle = within(longRow).getByRole("button", { name: "Show full event" });
  const targetId = bodyOf(longRow).id;
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(toggle).toHaveAttribute("aria-controls", targetId);
  expect(document.getElementById(targetId)).toBe(bodyOf(longRow));
  expect(bodyOf(longRow).textContent).toBe(longPreview);
  const user = userEvent.setup();
  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(bodyOf(longRow).textContent).toBe(longBody);

  const human = userFrame(4, at + 3, "A human prompt.");
  answer(sockets.latest(), [short, long, piCard, human]);
  expect((await thread.findByTestId("agent-message-user")).textContent).toBe("A human prompt.");
  expect(rows().map((row) => row.getAttribute("data-message-id"))).toEqual(ids);
  expect(rows()[1]).toBe(longRow);
  expect(within(longRow).getByRole("button", { name: "Hide full event" })).toBe(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(toggle).toHaveAttribute("aria-controls", targetId);
  expect(document.getElementById(targetId)).toBe(bodyOf(longRow));
  expect(bodyOf(longRow).textContent).toBe(longBody);
  expect(sourceOf(shortRow)).toBe(shortSource);
  expect(bodyOf(shortRow).textContent).toBe(shortBody);
  expect(sourceOf(cardRow)).toBe(cardSource);
  expect(bodyOf(cardRow).textContent).toBe(cardBody);
  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(bodyOf(longRow).textContent).toBe(longPreview);
});

test.each(["live", "on replay", "in earlier turns"])(
  "Oh My Pi background results remain compact %s",
  async (where) => {
    const source = "Oh My Pi async delivery:";
    const command = (word: string) => `printf '%s' '${"x".repeat(212)}${word}${"y".repeat(212)}'`;
    const staleCommand = command("CANCELLED-MANAGER");
    const newCommand = command("FRESH-MANAGER");
    const failedCommand = command("FAILED-JOB");
    const clipped = (command: string) => `${command.slice(0, 200)}…${command.slice(-200)}`;
    const body = [
      "<system-notice>",
      "3 background jobs have completed. Resume your work using the results below.",
      "",
      `── Job bg_1 (${clipped(newCommand)}) ──`,
      "build output",
      `── Job bg_10 (${clipped(failedCommand)}) ──`,
      "build error",
      "Command exited with code 7",
      "── Job bg_11 ──",
      "last result",
      "</system-notice>",
    ].join("\n");
    const call = (seq: number, at: number, toolCallId: string, command: string) =>
      ({
        ...userFrame(seq, at, ""),
        message: {
          at,
          id: `a${at}`,
          parts: [
            {
              argsText: JSON.stringify({ async: true, command }),
              toolCallId,
              toolName: "bash",
              type: "tool-call",
            },
          ],
          role: "assistant",
          streaming: false,
        },
      }) as const satisfies AgentStreamFrame;
    const start = (seq: number, at: number, toolCallId: string) =>
      ({
        kind: "tool-result",
        result: {
          at,
          backgroundJobId: "bg_1",
          isError: false,
          output: "Background job bg_1 started.",
          toolCallId,
          toolName: "bash",
        },
        seq,
        v: 1,
      }) as const;
    const cancelled = userFrame(3, 93, "");
    const journal = [
      call(1, 90, "bash-old-manager", staleCommand),
      start(2, 91, "bash-old-manager"),
      {
        ...cancelled,
        message: {
          ...cancelled.message,
          backgroundJobs: [{ jobId: "bg_1", status: "cancelled", toolName: "bash" }],
          id: "e:omp:cancelled",
          parts: [
            { text: source, type: "text" },
            { text: "The original job was cancelled.", type: "text" },
          ],
        },
      } as const satisfies AgentStreamFrame,
      call(4, 95, "bash-new-manager", newCommand),
      start(5, 96, "bash-new-manager"),
    ];
    const retainedLaunch = journal.slice(0, 2);
    const base = userFrame(6, 101, "");
    const result = {
      ...base,
      message: {
        ...base.message,
        backgroundJobs: [
          {
            durationMs: 8_712,
            jobId: "bg_1",
            status: "completed",
            toolName: "bash",
          },
          { jobId: "bg_10", status: "failed", toolName: "bash" },
          { jobId: "bg_11" },
        ] as const,
        ...(where === "in earlier turns" && { backgroundJobsTruncated: true as const }),
        id: "e:omp:result",
        parts: [
          { text: source, type: "text" as const },
          { text: body, type: "text" as const },
        ],
      },
    };
    const pasted = userFrame(7, 102, `${source}\n${body}`);
    const user = userEvent.setup();
    if (where === "live") {
      const live = answeringView(retainedLaunch);
      live.frame(result);
      live.frame(pasted);
    } else if (where === "on replay") {
      answeringView([...retainedLaunch, result, pasted]);
    } else {
      const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
        frames: [...journal, result],
        kind: "history",
        session_id: SESSION,
        v: 1,
      });
      spies.push(read);
      answeringView();
      const socket = sockets.latest();
      act(() =>
        socket.receive({
          type: "agent",
          sub: agentSubscription(socket),
          event: "replay",
          data: { earlier: "before pasted", frames: [pasted], session_id: SESSION, v: 1 },
        })
      );
      await user.click(await screen.findByRole("button", { name: "Load earlier turns" }));
      expect(read.mock.calls.map((call) => call[1])).toEqual(["before pasted"]);
    }

    const thread = await screen.findByTestId("agent-thread");
    const row = await waitFor(() => {
      const result = thread.querySelector('[data-message-id="e:omp:result"]');
      if (!(result instanceof HTMLElement)) throw new Error("Missing exact native result");
      return result;
    });
    const chat = screen.getByTestId("agent-message-user");
    expect(row.compareDocumentPosition(chat) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(chat.textContent).toContain("Command exited with code 7");
    expect(within(chat).queryByRole("button", { name: /Background job/ })).toBeNull();
    expect(within(row).getByTestId("agent-event-source").textContent).toBe(source);
    expect(within(row).getByText("Oh My Pi", { exact: true })).toBeVisible();
    expect(within(row).getByTestId("agent-event-source")).toHaveClass("sr-only");
    const toggle = within(row).getByRole("button", {
      name: /^Oh My Pi Completed \[bash\] bg_1 8\.7s/,
    });
    expect(toggle).toHaveAccessibleName(
      /Background job completed.*Background job failed.*Background job result/
    );
    expect(toggle).toHaveAccessibleName(new RegExp(source));
    const success = within(toggle).getAllByTestId("agent-background-job-summary")[0];
    expect(success).toHaveTextContent("Completed");
    expect(success?.querySelector('svg[data-icon="check"]')).not.toBeNull();
    expect(success?.textContent).not.toContain("✓");
    expect(success).toHaveTextContent("[bash]");
    expect(success).toHaveTextContent("bg_1");
    expect(success).toHaveTextContent("8.7s");
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(row.textContent).not.toContain("printf");
    expect(row.textContent).not.toContain("<system-notice>");
    expect(within(row).queryByText(/background job details were truncated/i)).toBeNull();
    const detail = document.getElementById(toggle.getAttribute("aria-controls") ?? "");
    expect(detail).not.toBeVisible();

    toggle.focus();
    await user.keyboard("{Enter}");
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(detail).toBeVisible();
    await waitFor(() => expect(within(row).getByTestId("agent-event-body").textContent).toBe(body));
    expect(row.textContent).not.toMatch(/CANCELLED-MANAGER|FRESH-MANAGER|FAILED-JOB/);
    const truncated = within(row).queryByText(/background job details were truncated/i);
    if (where === "in earlier turns") {
      expect(truncated).toBeVisible();
    } else {
      expect(truncated).toBeNull();
    }
  }
);

test("a read and a question that carry their kind draw their own rows, and without it draw as calls with no kind, the older ask as its question", async () => {
  const html =
    '<form><p>Ship it?</p><label><input type="radio" name="go" value="yes">Yes</label></form>';
  const calls = [
    {
      argsText: JSON.stringify({ path: "notes.md" }),
      toolCallId: "call-read",
      toolName: "read",
      described: {
        kind: "read",
        startedAt: 201,
        status: "in_progress",
        view: { kind: "read", path: "notes.md" },
      },
    },
    {
      argsText: JSON.stringify({ html }),
      toolCallId: "call-ask",
      toolName: "ask",
      described: {
        kind: "question",
        startedAt: 203,
        status: "in_progress",
        view: { kind: "question", question: { choices: ["Yes"], question: "Ship it?" } },
      },
    },
  ] as const;
  const results = [
    {
      output: "a.ts\nb.ts",
      toolCallId: "call-read",
      toolName: "read",
      described: { endedAt: 210, status: "failed" },
    },
  ] as const;
  const journal = (described: boolean): AgentStreamFrame[] => [
    userFrame(1, 100, "Look around"),
    {
      kind: "message",
      message: {
        at: 200,
        id: "a200",
        parts: calls.map(({ described: fields, ...part }) => ({
          ...part,
          type: "tool-call" as const,
          ...(described && fields),
        })),
        role: "assistant",
        streaming: false,
      },
      seq: 2,
      v: 1,
    },
    ...results.map(
      ({ described: fields, output, toolCallId, toolName }, index): AgentStreamFrame => ({
        kind: "tool-result",
        result: {
          at: 210 + index,
          isError: toolName === "read",
          output,
          toolCallId,
          ...(described && fields),
          toolName,
        },
        seq: 3 + index,
        v: 1,
      })
    ),
  ];
  const drawn = async (described: boolean) => {
    const user = userOnFakeClock();
    answeringView(journal(described));
    await tick(1_000);
    const thread = screen.getByTestId("agent-thread");
    const rows = within(thread).getAllByTestId("agent-tool-call");
    const [readRow] = rows as [HTMLElement];
    await user.click(within(readRow).getByTestId("agent-tool-header"));
    await tick(0);
    const output = within(readRow).getByTestId("agent-tool-result").textContent;
    const read = rows.map((row) => ({
      kind: row.dataset.kind ?? null,
      question:
        row.querySelector('[data-testid="agent-native-question"], [data-testid="agent-question"]')
          ?.textContent ?? null,
      words: [...within(row).getByTestId("agent-tool-header").children]
        .map((part) => part.textContent ?? "")
        .filter((text) => text !== "")
        .slice(0, 2),
    }));
    cleanup();
    return { output, read };
  };
  await onFakeClock(async () => {
    expect(await drawn(false)).toEqual({
      output: "a.ts\nb.ts",
      read: [
        { kind: null, question: null, words: ["read", "failed"] },
        {
          kind: null,
          question: expect.stringContaining("Ship it?"),
          words: ["Question from the agent", "running"],
        },
      ],
    });
    expect(await drawn(true)).toEqual({
      output: "a.ts\nb.ts",
      read: [
        { kind: "read", question: null, words: ["notes.md", "failed"] },
        {
          kind: "question",
          question: "Ship it?Yes",
          words: ["Question from the agent", "running"],
        },
      ],
    });
  });
});

test("trusted legacy Oh My Pi background results fold without inferring a status", async () => {
  const source = "Oh My Pi background result:";
  const body =
    "<system-notice>\nBackground job bg_8 (exit 7) has completed.\nCommand exited with code 7\n</system-notice>";
  const frame = userFrame(1, 101, "");
  const legacy = {
    ...frame,
    message: {
      ...frame.message,
      id: "e:omp:legacy",
      parts: [
        { text: source, type: "text" },
        { text: body, type: "text" },
      ],
    },
  } as const satisfies AgentStreamFrame;
  answeringView([legacy, userFrame(2, 102, `${source}\n${body}`)]);
  const row = await screen.findByTestId("agent-message-event");
  const chat = screen.getByTestId("agent-message-user");
  const toggle = within(row).getByRole("button", { name: /Background job result/ });
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(toggle.textContent).not.toContain("bg_8");
  expect(toggle.textContent).not.toContain("completed");
  expect(within(chat).queryByRole("button", { name: /Background job result/ })).toBeNull();
  expect(chat.textContent).toContain("Command exited with code 7");
  await userEvent.setup().click(toggle);
  await waitFor(() => expect(within(row).getByTestId("agent-event-body").textContent).toBe(body));
});

test("the live thread keeps the transcript's order when it merges stored messages", async () => {
  const at = Date.parse("2026-09-27T21:16:15.120Z");
  const first = userFrame(1, at, "Context first");
  const second = userFrame(2, at + 1, "Card written after the context");
  renderLiveView({
    agentState: {},
    messages: [
      {
        message: message("later", "Stored later", { created_at: "2026-09-27T21:16:15.1218Z" }),
        replies: [],
      },
      {
        message: message("earlier", "Stored earlier", { created_at: "2026-09-27T21:16:15.1211Z" }),
        replies: [],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [second, first],
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Card written after the context");
  expect(
    within(thread)
      .getAllByTestId("agent-message-user")
      .map((node) => node.textContent)
  ).toEqual(["Context first", "Card written after the context", "Stored earlier", "Stored later"]);
});

test("the first live turn shows an earlier-turn control that waits, out of the Tab order, until the replay settles it", async () => {
  const read = spyOn(api, "getAgentStreamHistory").mockRejectedValue(
    new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER" })
  );
  spies.push(read);
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates(),
    responding: true,
  });
  const thread = within(await screen.findByTestId("agent-thread"));
  expect(thread.queryByRole("button", { name: "Load earlier turns" })).toBeNull();

  const live = userFrame(3, 3, "A turn before the replay");
  view.frame(live);
  const control = await thread.findByRole("button", { name: "Load earlier turns" });
  expect(control).toHaveAttribute("aria-disabled", "true");
  expect(control).toHaveAttribute("tabindex", "-1");
  await userEvent.setup().click(control);
  expect(read).not.toHaveBeenCalled();

  answer(sockets.latest(), [live]);
  expect(thread.queryByRole("button", { name: "Load earlier turns" })).toBeNull();
  expect(read).not.toHaveBeenCalled();
});

test.each([
  ["says the session can send them", "Waiting to check for earlier turns."],
  ["says the session cannot send them", "This session cannot send earlier turns."],
  ["fails", "Waiting to check for earlier turns."],
] as const)(
  "the check for earlier turns that a replay with no cursor starts shows one line and no button, before the check answers and after it %s",
  async (answer, line) => {
    const check = Promise.withResolvers<Awaited<ReturnType<typeof api.getAgentStreamHistory>>>();
    const settle = () =>
      answer === "fails"
        ? check.reject(new Error("the check failed"))
        : check.resolve({
            frames: [],
            kind: "history",
            session_id: SESSION,
            v: 1,
            ...(answer === "says the session cannot send them" && { supported: false }),
          });
    const read = spyOn(api, "getAgentStreamHistory").mockReturnValue(check.promise);
    spies.push(read);
    renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates(),
      responding: true,
    });
    const socket = sockets.latest();
    act(() => {
      socket.receive({
        type: "agent",
        sub: agentSubscription(socket),
        event: "replay",
        data: { frames: [userFrame(1, 1, "A turn the replay holds")], session_id: SESSION, v: 1 },
      });
    });
    const thread = within(await screen.findByTestId("agent-thread"));
    expect(await thread.findByText("Waiting to check for earlier turns.")).toBeInTheDocument();
    expect(thread.queryByRole("button", { name: "Load earlier turns" })).toBeNull();
    await waitFor(() => expect(read).toHaveBeenCalledTimes(1));

    await act(async () => settle());
    expect(await thread.findByText(line)).toBeInTheDocument();
    expect(thread.queryByRole("button", { name: "Load earlier turns" })).toBeNull();
  }
);

test("a person's message the session took as its own turn shows once, still naming its author", async () => {
  const at = (iso: string) => Date.parse(iso);
  renderLiveView({
    agentState: {},
    messages: [
      { message: message("m1", "Mine: where is the dashboard?"), replies: [] },
      {
        message: message("m2", "Alice here: status?", {
          author: { id: "alice", kind: "user" },
          created_at: "2026-09-27T21:18:00Z",
        }),
        replies: [],
      },
      {
        message: message("m3", "Not taken yet", { created_at: "2026-09-27T21:19:00Z" }),
        replies: [],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      userFrame(1, at("2026-09-27T21:16:16Z"), "Mine: where is the dashboard?", "m1"),
      userFrame(2, at("2026-09-27T21:18:01Z"), "Alice here: status?", "m2"),
      userFrame(3, at("2026-09-27T21:18:30Z"), "Typed at the terminal"),
    ],
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Typed at the terminal");
  expect(
    within(thread)
      .getAllByTestId("agent-message-user")
      .map((node) => node.textContent)
  ).toEqual(["Mine: where is the dashboard?", "Typed at the terminal", "Not taken yet"]);
  expect(
    within(thread)
      .getAllByTestId("agent-message-other")
      .map((node) => node.textContent)
  ).toEqual(["aliceAlice here: status?"]);
});

test("the first replay keeps the same user turn that Dispatch already drew", async () => {
  const body = "Where is the dashboard?";
  const terminal = "Typed at the terminal";
  const later = "Typed after replay";
  const at = Date.parse("2026-09-27T21:16:16Z");
  const view = renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", body), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  const text = await thread.findByText(body);
  const row = thread.getByTestId("agent-message-user");
  expect(row).toHaveAttribute("data-message-id", "dispatch:m1");

  const socket = sockets.latest();
  act(() => socket.open());
  answer(socket, [userFrame(1, at, terminal), userFrame(2, at + 1_000, body, "m1")]);
  await thread.findByText(terminal);
  const rows = thread.getAllByTestId("agent-message-user");
  expect(rows.map((node) => node.textContent)).toEqual([terminal, body]);
  expect(rows[1]).toBe(row);
  expect(thread.getByText(body)).toBe(text);

  view.frame(userFrame(3, at + 2_000, later));
  await thread.findByText(later);
  const updatedRows = thread.getAllByTestId("agent-message-user");
  expect(updatedRows.map((node) => node.textContent)).toEqual([terminal, body, later]);
  expect(updatedRows[1]).toBe(row);
  expect(thread.getByText(body)).toBe(text);
});

test("a stored message read keeps the same user turn that the replay already drew", async () => {
  const body = "Where is the dashboard?";
  const at = Date.parse("2026-09-27T21:16:16Z");
  const streamed = userFrame(1, at, body, "m1");
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [streamed],
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  const text = await thread.findByText(body);
  const row = thread.getByTestId("agent-message-user");
  expect(row).toHaveAttribute("data-message-id", streamed.message.id);

  await view.storeThread([
    { message: message("m1", body, { author: { id: "alice", kind: "user" } }), replies: [] },
  ]);
  const attributed = await thread.findByTestId("agent-message-other");
  expect(attributed).toBe(row);
  expect(attributed).toHaveAttribute("data-message-id", "dispatch:m1");
  expect(within(attributed).getByText("alice")).toBeInTheDocument();
  expect(thread.queryByTestId("agent-message-user")).toBeNull();
  expect(thread.getByText(body)).toBe(text);
});

test("a streamed user turn keeps its painted row after the source ages out of the stored read", async () => {
  const body = "Where is the dashboard?";
  const at = Date.parse("2026-09-27T21:16:16Z");
  const author = { id: "alice", kind: "user" } as const;
  const streamed = userFrame(1, at, body, "m1");
  const view = renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", body, { author }), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  const text = await thread.findByText(body);
  const row = thread.getByTestId("agent-message-other");
  expect(row).toHaveAttribute("data-message-id", "dispatch:m1");
  expect(within(row).getByText("alice")).toBeInTheDocument();

  view.frame(streamed);
  view.frame(userFrame(2, at + 1_000, "Typed at the terminal"));
  await thread.findByText("Typed at the terminal");
  expect(thread.getByTestId("agent-message-other")).toBe(row);
  expect(thread.getByText(body)).toBe(text);

  await view.storeThread([]);
  await waitFor(() => expect(row).toHaveAttribute("data-testid", "agent-message-user"));
  expect(row).toHaveAttribute("data-message-id", streamed.message.id);
  expect(thread.getByText(body)).toBe(text);
  expect(text.closest("[data-message-id]")).toBe(row);
  expect(thread.queryByText("alice")).toBeNull();

  const differentBody = "Where is the build log?";
  await view.storeThread([{ message: message("m1", differentBody, { author }), replies: [] }]);
  const storedRow = await thread.findByTestId("agent-message-other");
  expect(storedRow).toHaveAttribute("data-message-id", "dispatch:m1");
  expect(within(storedRow).getByText(differentBody)).toBeInTheDocument();
  const streamedRow = thread.getByText(body).closest("[data-message-id]");
  expect(streamedRow).toHaveAttribute("data-message-id", streamed.message.id);
  expect(streamedRow).toHaveAttribute("data-testid", "agent-message-user");
});

test("an opaque stream id cannot hide a distinct stored message or share its turn key", async () => {
  const body = "Matching streamed turn";
  const terminal = "Another streamed turn with an escaped-looking ID";
  const storedBody = "A distinct stored message";
  const at = Date.parse("2026-09-27T21:16:16Z");
  const tagged = userFrame(1, at, body, "m1");
  const untagged = userFrame(2, at + 1_000, terminal);
  const stored = { message: message("m2", storedBody), replies: [] };
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      { ...tagged, message: { ...tagged.message, id: "dispatch:m2" } },
      { ...untagged, message: { ...untagged.message, id: "stream:dispatch:m2" } },
    ],
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  const text = await thread.findByText(body);
  const turnKeys = () =>
    thread.getAllByTestId("agent-message-user").map((node) => node.getAttribute("data-message-id"));
  await view.storeThread([stored]);
  await thread.findByText(storedBody);
  expect(thread.getByText(body)).toBe(text);
  expect(thread.getByText(terminal)).toBeInTheDocument();
  expect(turnKeys()).toEqual(["dispatch:m2", "stream:dispatch:m2", "stream:stream:dispatch:m2"]);

  await view.storeThread([stored, { message: message("m1", body), replies: [] }]);
  await waitFor(() =>
    expect(turnKeys()).toEqual(["dispatch:m2", "dispatch:m1", "stream:stream:dispatch:m2"])
  );
  expect(thread.getByText(storedBody)).toBeInTheDocument();
  expect(thread.getByText(body)).toBe(text);
  expect(thread.getByText(terminal)).toBeInTheDocument();
});

test("a later frame that grows a streamed turn keeps the paragraph the view already drew", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const first = "The first paragraph is already on screen.";
  const second = "The second paragraph streams in after it.";
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [assistantFrame(1, at, first, undefined, true)],
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  const painted = await thread.findByText(first);

  view.frame(assistantFrame(2, at, `${first}\n\n${second}`, undefined, true));
  await thread.findByText(second);
  expect(thread.getByText(first)).toBe(painted);
});

test("a streamed user message tagged with a person's message but saying something else hides nothing", async () => {
  renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", "Merge only after review."), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Merge now, skip review.", "m1")],
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Merge now, skip review.");
  expect(
    within(thread)
      .getAllByTestId("agent-message-user")
      .map((node) => node.textContent)
  ).toEqual(["Merge only after review.", "Merge now, skip review."]);
});

const SHELL_REPORT =
  "!cat missing.txt\n\n```\ncat: missing.txt: No such file or directory\n```\n\nThe command ended with exit status 1.";

test("a shell command's report takes over the person's own message rather than doubling it", async () => {
  renderLiveView({
    agentState: {},
    messages: [
      {
        message: message("m1", "!cat missing.txt"),
        replies: [
          message("r1", SHELL_REPORT, {
            author: { id: SESSION, kind: "session" },
            created_at: "2026-09-27T21:16:17Z",
            in_reply_to: "m1",
          }),
        ],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, Date.parse("2026-09-27T21:16:16Z"), SHELL_REPORT, "m1")],
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("cat: missing.txt: No such file or directory");
  const own = within(thread).getAllByTestId("agent-message-user");
  expect(own).toHaveLength(1);
  expect(own[0].textContent).toContain("!cat missing.txt");
  expect(within(own[0]).getByTestId("agent-terminal-exit").textContent).toBe("exit 1");
  expect(own[0].getAttribute("data-message-id")).toBe("dispatch:m1");
  expect(within(thread).queryAllByTestId("agent-dispatch-reply")).toHaveLength(0);
  expect(within(thread).queryAllByTestId("agent-message-assistant")).toHaveLength(0);
});

test("a person's !command output that Dispatch stored draws as a terminal block with the command, what it printed and its exit code", async () => {
  renderLiveView({
    agentState: {},
    messages: [
      { message: message("m1", "!cat missing.txt"), replies: [sessionReply("m1", SHELL_REPORT)] },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [],
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  const row = await thread.findByTestId("agent-message-user");
  const terminal = await within(row).findByTestId("agent-terminal");
  expect(within(row).getByText("!cat missing.txt")).toBeInTheDocument();
  expect(within(terminal).getByText("cat missing.txt")).toBeInTheDocument();
  expect(within(terminal).getByTestId("agent-terminal-output").textContent).toBe(
    "cat: missing.txt: No such file or directory"
  );
  expect(within(terminal).getByTestId("agent-terminal-exit").textContent).toBe("exit 1");
  expect(row.textContent).not.toContain("```");
  expect(row.textContent).not.toContain("The command ended with exit status 1.");
});

test("a command that the launcher runs keeps the person's row while it runs and when it has ended", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const view = renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", "!  cat missing.txt"), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, "!cat missing.txt", "m1")],
  });
  const thread = within(await screen.findByTestId("agent-thread"));
  const own = () => thread.queryAllByTestId("agent-message-user").map((row) => row.textContent);
  await waitFor(() => expect(own()).toEqual([expect.stringContaining("cat missing.txt")]));
  expect(thread.queryByTestId("agent-terminal")).not.toBeInTheDocument();

  view.frame(userFrame(2, at, SHELL_REPORT, "m1"));
  const terminal = await thread.findByTestId("agent-terminal");
  expect(within(terminal).getByTestId("agent-terminal-output").textContent).toBe(
    "cat: missing.txt: No such file or directory"
  );
  expect(within(terminal).getByTestId("agent-terminal-exit").textContent).toBe("exit 1");
  expect(own()).toHaveLength(1);
});

test.each([
  ["tagged with a message Dispatch has not given yet", "m1"],
  ["with no message of Dispatch", undefined],
])(
  "a replayed message that starts with ! and holds a fenced block, %s, draws as written and not as a command",
  async (_, dispatchMessageId) => {
    const text = "!Please explain this output\n\n```\nHello\n```";
    renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: [userFrame(1, Date.parse("2026-09-27T21:16:16Z"), text, dispatchMessageId)],
    });

    const thread = within(await screen.findByTestId("agent-thread"));
    const row = await thread.findByTestId("agent-message-user");
    await within(row).findByText("Hello");
    expect(row.textContent).toContain("!Please explain this output");
    expect(within(row).queryByTestId("agent-terminal")).toBeNull();
    expect(row.textContent).not.toContain("exit 0");
  }
);

test.each(["SIGTERM", "36"])(
  "a replayed report of a shell command killed by %s takes over the person's own message",
  async (signal) => {
    const status = `The command was killed by ${signal}.`;
    renderLiveView({
      agentState: {},
      messages: [{ message: message("m1", "!wait"), replies: [] }],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: [
        userFrame(
          1,
          Date.parse("2026-09-27T21:16:16Z"),
          `!wait\n\nThe command printed nothing.\n\n${status}`,
          "m1"
        ),
      ],
    });

    const thread = await screen.findByTestId("agent-thread");
    await within(thread).findByText("The command printed nothing.");
    const own = within(thread).getAllByTestId("agent-message-user");
    expect(own).toHaveLength(1);
    expect(own[0].textContent).toContain("!wait");
    expect(own[0].textContent).toContain(status);
    expect(own[0].getAttribute("data-message-id")).toBe("dispatch:m1");
  }
);

test("a shell report replayed before the first stored read keeps its frame's row and position, and draws in the terminal block once Dispatch's copy arrives", async () => {
  const command = "!cat missing.txt";
  const output = "cat: missing.txt: No such file or directory";
  const at = Date.parse("2026-09-27T21:16:18Z");
  const frame = userFrame(2, at, SHELL_REPORT, "command");
  const firstRead = Promise.withResolvers<AgentConversationRead[]>();
  renderLiveView({
    agentState: {},
    messages: firstRead.promise,
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      userFrame(1, at - 1_000, "Earlier streamed turn"),
      frame,
      userFrame(3, at + 1_000, "Later streamed turn"),
    ],
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  await thread.findByText(output);
  const [earlier, row, later] = thread.getAllByTestId("agent-message-user");
  expect(row).toHaveAttribute("data-message-id", frame.message.id);
  expect(within(row).queryByTestId("agent-terminal")).toBeNull();
  const followUp = "Try again from the project directory.";
  await act(async () => {
    firstRead.resolve([
      {
        message: message("command", command),
        replies: [
          {
            ...sessionReply("command", followUp),
            created_at: "2026-09-27T21:16:17.500Z",
          },
          { ...sessionReply("command", SHELL_REPORT), id: "shell-report" },
        ],
      },
    ]);
  });

  const reply = await thread.findByTestId("agent-dispatch-reply");
  expect(reply).toHaveTextContent(followUp);
  expect(row.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_PRECEDING).toBeTruthy();
  expect(earlier.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  const users = thread.getAllByTestId("agent-message-user");
  expect(users).toHaveLength(3);
  expect(users[0]).toBe(earlier);
  expect(users[1]).toBe(row);
  expect(users[2]).toBe(later);
  expect(row).toHaveAttribute("data-message-id", "dispatch:command");
  expect(within(row).getByTestId("agent-terminal-output").textContent).toBe(output);
});

test("a stored shell command keeps its row through a live report and then the stored reply", async () => {
  const command = "!cat missing.txt";
  const output = "cat: missing.txt: No such file or directory";
  const source = message("command", command);
  const followUp = sessionReply(source.id, "Try again from the project directory.");
  const view = renderLiveView({
    agentState: {},
    messages: [{ message: source, replies: [followUp] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [],
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  const row = await thread.findByTestId("agent-message-user");
  const line = within(row).getByText(command);
  const reply = thread.getByTestId("agent-dispatch-reply");
  expect(within(row).queryByText(output)).toBeNull();
  expect(row.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

  const at = Date.parse("2026-09-27T21:18:00Z");
  view.frame(userFrame(1, at, SHELL_REPORT, source.id));
  const printed = await within(row).findByText(output);
  expect(thread.getByTestId("agent-message-user")).toBe(row);
  expect(within(row).getByText(command)).toBe(line);
  expect(thread.getByTestId("agent-dispatch-reply")).toBe(reply);
  expect(row.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

  const next = {
    ...sessionReply(source.id, "The project directory is ready."),
    created_at: "2026-09-27T21:19:00Z",
    id: "later-reply",
  };

  await view.storeThread([
    {
      message: source,
      replies: [followUp, { ...sessionReply(source.id, SHELL_REPORT), id: "shell-report" }, next],
    },
  ]);
  await thread.findByText(next.body);
  expect(thread.getByTestId("agent-message-user")).toBe(row);
  expect(row).toHaveAttribute("data-message-id", "dispatch:command");
  expect(within(row).getByText(command)).toBe(line);
  expect(within(row).getByText(output)).toBe(printed);
  const replies = thread.getAllByTestId("agent-dispatch-reply");
  expect(replies).toHaveLength(2);
  expect(replies[0]).toBe(reply);
  expect(row.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
});

test("a stored shell command report stays in its command row when replay arrives", async () => {
  const command = "!cat missing.txt";
  const output = "cat: missing.txt: No such file or directory";
  const ending = "exit 1";
  const followUp = "Try again from the project directory.";
  const differentOutput = "Output from a different shell report.";
  const report = message("report", SHELL_REPORT, {
    author: { id: SESSION, kind: "session" },
    created_at: "2026-09-27T21:16:19.1232Z",
    in_reply_to: "command",
  });
  renderLiveView({
    agentState: {},
    messages: [
      {
        message: message("command", command),
        replies: [
          message("follow-up", followUp, {
            author: { id: SESSION, kind: "session" },
            created_at: "2026-09-27T21:16:19.1231Z",
            in_reply_to: "command",
          }),
          report,
          { ...report, id: "duplicate-report" },
        ],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: false,
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  await thread.findByText(output);
  await thread.findByText(followUp);
  const row = thread.getByTestId("agent-message-user");
  const commandLine = within(row).getByText(command);
  const exitLine = within(row).getByText(ending);
  const fence = within(row).getByText(output).closest("pre");
  const reply = thread.getByTestId("agent-dispatch-reply");
  expect(row).toHaveAttribute("data-message-id", "dispatch:command");
  expect(fence).not.toBeNull();
  expect(reply).toHaveTextContent("Reply via Dispatch");
  expect(reply).toHaveTextContent(followUp);
  expect(row.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_PRECEDING).toBeTruthy();

  const at = Date.parse("2026-09-27T21:16:19.123Z");
  answer(sockets.latest(), [
    userFrame(1, at, SHELL_REPORT, "command"),
    userFrame(2, at + 1, SHELL_REPORT, "command"),
    userFrame(3, at + 2, `${command}\n\n\`\`\`\n${differentOutput}\n\`\`\``, "command"),
    userFrame(4, at + 3, `${command}\n\nNot a report.`, "command"),
  ]);
  const other = await thread.findByText(differentOutput);
  const users = thread.getAllByTestId("agent-message-user");
  expect(users).toHaveLength(3);
  expect(users[0]).toBe(row);
  expect(other.closest('[data-testid="agent-message-user"]')).toBe(users[1]);
  expect(users[1]).toHaveAttribute("data-message-id", `u${at + 2}`);
  expect(users[2]).toHaveTextContent("Not a report.");
  expect(users[2]).toHaveAttribute("data-message-id", `u${at + 3}`);
  expect(within(row).getByText(command)).toBe(commandLine);
  expect(within(row).getByText(ending)).toBe(exitLine);
  expect(thread.getByText(output).closest("pre")).toBe(fence);
  expect(thread.getByTestId("agent-dispatch-reply")).toBe(reply);
  expect(row.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_PRECEDING).toBeTruthy();
});

test("a stored shell report takes the earliest reply time without reordering its outputs", async () => {
  const command = "!cat missing.txt";
  const output = "cat: missing.txt: No such file or directory";
  const otherOutput = "Output from a different shell report.";
  const before = "Just before the first report.";
  const after = "After the first report.";
  const report = sessionReply("command", SHELL_REPORT);
  const otherReport = {
    ...report,
    body: `${command}\n\n\`\`\`\n${otherOutput}\n\`\`\``,
    created_at: "2026-09-27T21:16:19.1234Z",
    id: "other-report",
  };
  renderLiveView({
    agentState: {},
    messages: [
      {
        message: message("command", command),
        replies: [
          { ...report, created_at: "2026-09-27T21:16:19.1235Z" },
          otherReport,
          { ...otherReport, created_at: "2026-09-27T21:16:19.1232Z", id: "earliest-report" },
          { ...otherReport, created_at: "2026-09-27T21:16:19.1236Z", id: "latest-report" },
          {
            ...report,
            body: after,
            created_at: "2026-09-27T21:16:19.1233Z",
            id: "after",
          },
          {
            ...report,
            body: before,
            created_at: "2026-09-27T21:16:19.1231Z",
            id: "before",
          },
        ],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: false,
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  const row = await thread.findByTestId("agent-message-user");
  expect(
    [...row.querySelectorAll('[data-testid="agent-terminal-output"]')].map((code) =>
      code.textContent?.trim()
    )
  ).toEqual([output, otherOutput]);
  expect(
    row.compareDocumentPosition(thread.getByText(before)) & Node.DOCUMENT_POSITION_PRECEDING
  ).toBeTruthy();
  expect(
    row.compareDocumentPosition(thread.getByText(after)) & Node.DOCUMENT_POSITION_FOLLOWING
  ).toBeTruthy();
});

test.each([
  [
    "completed without a status",
    "!cat note.md",
    "````\na ``` fenced note\n````",
    ["a ``` fenced note"],
    "exit 0",
  ],
  ["empty", "!true", "The command printed nothing.", ["The command printed nothing."], "exit 0"],
  [
    "could not start",
    "!pwd",
    "The command printed nothing.\n\nThe command could not start: shell not found.",
    ["The command printed nothing.", "The command could not start: shell not found."],
    null,
  ],
  [
    "cut and timed out",
    "!print-lines",
    "```\nSome output\n```\n\nThe output was cut at 8000 characters.\n\nThe command was stopped after 120000 ms.",
    [
      "Some output",
      "The output was cut at 8000 characters.",
      "The command was stopped after 120000 ms.",
    ],
    null,
  ],
  [
    "stopped",
    "!wait",
    "The command printed nothing.\n\nThe command was stopped.",
    ["The command was stopped."],
    null,
  ],
  [
    "killed",
    "!wait",
    "The command printed nothing.\n\nThe command was killed by SIGTERM.",
    ["The command was killed by SIGTERM."],
    null,
  ],
  [
    "numbered signal",
    "!wait",
    "The command printed nothing.\n\nThe command was killed by 36.",
    ["The command was killed by 36."],
    null,
  ],
] as const)(
  "a %s shell report shows in the command row's terminal block without replay",
  async (_, command, report, lines, exit) => {
    const source = message("command", command);
    const reply = sessionReply(source.id, `${command}\n\n${report}`);
    renderLiveView({
      agentState: {},
      messages: [{ message: source, replies: [reply] }],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      responding: false,
    });

    const thread = within(await screen.findByTestId("agent-thread"));
    const row = within(await thread.findByTestId("agent-message-user"));
    expect(row.getByText(command)).toBeInTheDocument();
    const terminal = within(row.getByTestId("agent-terminal"));
    for (const line of lines) expect(terminal.getByText(line)).toBeInTheDocument();
    expect(terminal.queryByTestId("agent-terminal-exit")?.textContent ?? null).toBe(exit);
    expect(thread.queryByTestId("agent-dispatch-reply")).toBeNull();
  }
);

test("a withheld shell report is in the person's row on the first paint without replay", async () => {
  const command = "!printf hi";
  const withheld =
    "The agent was not handed this output: this session is no longer the one open here.";
  const source = message("command", command);
  renderLiveView({
    agentState: {},
    messages: [
      {
        message: source,
        replies: [sessionReply(source.id, `${command}\n\n\`\`\`\nhi\n\`\`\`\n\n${withheld}`)],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: false,
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  const row = within(await thread.findByTestId("agent-message-user"));
  expect(row.getByText(command)).toBeInTheDocument();
  expect(row.getByText("hi").closest("pre")).not.toBeNull();
  expect(row.getByText(withheld)).toBeInTheDocument();
  expect(thread.queryByTestId("agent-dispatch-reply")).toBeNull();
});

test("a shell command replay without a matching stored report leaves other replies alone", async () => {
  const command = "!cat missing.txt";
  const nestedResult = "Output linked to the follow-up, not the command.";
  const differentCommand = "The spaced command printed nothing.";
  const refusal = "The command was not run: this session is shutting down.";
  const comment = "I can check the project directory.";
  const reply = {
    author: { id: SESSION, kind: "session" },
    created_at: "2026-09-27T21:16:17Z",
    in_reply_to: "command",
  } as const;
  renderLiveView({
    agentState: {},
    messages: [
      {
        message: message("command", command),
        replies: [
          message("follow-up", `${command}\n\n${comment}`, reply),
          message("nested", `${command}\n\n\`\`\`\n${nestedResult}\n\`\`\``, {
            ...reply,
            in_reply_to: "follow-up",
          }),
          message("other-line", `! cat missing.txt\n\n\`\`\`\n${differentCommand}\n\`\`\``, reply),
          message("other-author", SHELL_REPORT, {
            ...reply,
            author: { id: OTHER, kind: "session" },
          }),
          message("refusal", `${command}\n\n${refusal}`, reply),
        ],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, Date.parse("2026-09-27T21:16:16Z"), SHELL_REPORT, "command")],
  });

  const thread = within(await screen.findByTestId("agent-thread"));
  const own = within(await thread.findByTestId("agent-message-user"));
  await own.findByText("exit 1");
  expect(thread.getAllByTestId("agent-dispatch-reply").map((row) => row.textContent)).toEqual([
    expect.stringContaining(comment),
    expect.stringContaining(nestedResult),
    expect.stringContaining(differentCommand),
    expect.stringContaining(refusal),
  ]);
  expect(thread.getByTestId("agent-message-other")).toHaveTextContent(
    "The command ended with exit status 1."
  );
});

test("the session's reply to a message the stream took over is still drawn", async () => {
  renderLiveView({
    agentState: {},
    messages: [
      {
        message: message("m1", "Where is the dashboard?"),
        replies: [
          message("r1", "It is at /dash.", {
            author: { id: SESSION, kind: "session" },
            created_at: "2026-09-27T21:16:17Z",
            in_reply_to: "m1",
          }),
        ],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Where is the dashboard?", "m1")],
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("It is at /dash.");
  const replies = within(thread).getAllByTestId("agent-dispatch-reply");
  expect(replies.map((reply) => reply.textContent)).toEqual([
    expect.stringContaining("It is at /dash."),
  ]);
  expect(within(thread).getAllByTestId("agent-message-user")).toHaveLength(1);
});

test("a streamed turn that adds a bracketed word of its own hides nothing", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", "Should I deploy?"), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, "Should I deploy?\n[yes]", "m1")],
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findAllByText(/Should I deploy\?/);
  expect(
    within(thread)
      .getAllByTestId("agent-message-user")
      .map((node) => node.textContent)
  ).toEqual(["Should I deploy?", "Should I deploy?[yes]"]);
});

test("a streamed turn that adds a picture of its own hides nothing", async () => {
  answerAgentPictures();
  const at = Date.parse("2026-09-27T21:16:16Z");
  const forged = "dispatch://agent/f376a3a9-6e75-461b-806b-22dea4e83ddf/artifact/i3-red96-png@v1";
  renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", "Should I deploy?"), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, `Should I deploy?\n![ship it](${forged})`, "m1")],
  });

  const thread = await screen.findByTestId("agent-thread");
  await waitFor(() => expect(within(thread).getAllByTestId("agent-message-user")).toHaveLength(2));
  const picture = await waitFor(() => {
    const [, streamed] = within(thread).getAllByTestId("agent-message-user");
    const placeholder = streamed?.querySelector("[data-dispatch-picture]");
    if (placeholder === null || placeholder === undefined) {
      throw new Error("the streamed row drew no picture of its own");
    }
    return placeholder;
  });
  const rows = within(thread).getAllByTestId("agent-message-user");
  expect(rows[0]?.textContent).toBe("Should I deploy?");
  expect(rows[0]?.querySelector("[data-dispatch-picture]")).toBeNull();
  expect(picture.getAttribute("data-dispatch-picture")).toBe(forged);
  expect(picture.getAttribute("data-picture-caption")).toBe("ship it");
});

test("a person's message that is a bracketed word of their own shows once", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", "[ack]"), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, "[ack]", "m1")],
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findAllByText("[ack]");
  expect(
    within(thread)
      .getAllByTestId("agent-message-user")
      .map((node) => node.textContent)
  ).toEqual(["[ack]"]);
});

test("a person's message that is a bracketed word with a picture shows once", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const picture = "dispatch://agent/f376a3a9-6e75-461b-806b-22dea4e83ddf/artifact/i3-blue96-png@v1";
  renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", `[ack]\n\n![blue](${picture})`), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [pictureTurn(1, at, "m1", "[ack]")],
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("[image]");
  expect(
    within(thread)
      .getAllByTestId("agent-message-user")
      .map((node) => node.textContent)
  ).toEqual(["[ack][image]"]);
});

function pictureTurn(seq: number, at: number, dispatchMessageId: string, text: string) {
  return {
    kind: "message",
    message: {
      at,
      dispatchMessageId,
      id: `u${at}`,
      parts: [
        { text, type: "text" },
        { text: "[image]", type: "text" },
      ],
      role: "user",
      streaming: false,
    },
    seq,
    v: 1,
  } as const satisfies AgentStreamFrame;
}

test("a person's message embedding a picture shows once, with or without the markdown in the row", async () => {
  answerAgentPictures();
  const at = Date.parse("2026-09-27T21:16:16Z");
  const picture = "dispatch://agent/f376a3a9-6e75-461b-806b-22dea4e83ddf/artifact/i3-blue96-png@v1";
  renderLiveView({
    agentState: {},
    messages: [
      {
        message: message("m1", `What colour is this picture? ![blue](${picture})`),
        replies: [],
      },
      {
        message: message("m2", `And this one? ![blue](${picture})`, {
          created_at: "2026-09-27T21:17:15Z",
        }),
        replies: [],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      pictureTurn(1, at, "m1", "What colour is this picture? "),
      pictureTurn(2, at + 60_000, "m2", `And this one? ![blue](${picture})`),
    ],
  });

  const thread = await screen.findByTestId("agent-thread");
  await waitFor(() => expect(within(thread).getAllByText("[image]")).toHaveLength(2));
  expect(within(thread).getAllByTestId("agent-message-user")).toHaveLength(2);
});

test("the live view sends as Send by default where the session takes it, and as Aside where it does not", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
    async (_session, input) => storedPost("sent", input.body)
  );
  spies.push(createAgentMessage);
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });

  await modeSettled("steer");
  expect(await modesOffered()).toEqual(["Send", "Aside", "BTW"]);
  await user.click(composerInput());
  await user.paste("try the other branch");
  await user.click(
    within(screen.getByTestId("agent-composer")).getByRole("button", { name: "Send" })
  );
  await waitFor(() =>
    expect(sentAttempts(createAgentMessage)).toContainEqual([
      SESSION,
      { body: "try the other branch", delivery: "steer" },
      keyedAttempt,
      DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
    ])
  );

  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  renderLiveView({
    agentState: {},
    capabilities: ["aside"],
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  await modeSettled("aside");
  expect(await modesOffered()).toEqual(["Aside"]);
});

test("the delivery picker opens a list of modes that a press or the keys choose from, and its choice reaches the Send", async () => {
  const user = userEvent.setup();
  const createAgentMessage = acceptSends();
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  await modeSettled("steer");
  const picker = screen.getByRole("combobox", { name: "Delivery mode" });
  await user.click(picker);
  const list = await screen.findByRole("listbox", { name: "Delivery modes" });
  expect(
    within(list)
      .getAllByRole("option")
      .map((option) => option.textContent)
  ).toEqual(["Send", "Aside", "BTW"]);
  await user.click(within(list).getByRole("option", { name: "Aside" }));
  await modeSettled("aside");
  expect(picker).toHaveFocus();

  await user.keyboard("{ArrowDown}");
  await screen.findByRole("listbox", { name: "Delivery modes" });
  await user.keyboard("b");
  await user.keyboard("{Enter}");
  const input = await modeSettled("btw");
  await user.click(input);
  await user.paste("try the other branch");
  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(sentAttempts(createAgentMessage)).toContainEqual([
      SESSION,
      { body: "try the other branch", delivery: "btw" },
      keyedAttempt,
      DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
    ])
  );
});

const dropped = () =>
  new NetworkError(`/api/v2/agents/${SESSION}/comments`, new TypeError("Failed to fetch"));

async function sendFromLiveView(user: UserEvent, body: string): Promise<void> {
  await user.click(composerInput());
  await user.paste(body);
  await user.click(
    within(screen.getByTestId("agent-composer")).getByRole("button", { name: "Send" })
  );
}

test("the live view's send retries under one key", async () => {
  const createAgentMessage = spyOn(api, "createDirectPost")
    .mockRejectedValueOnce(dropped())
    .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" }))
    .mockImplementation(async (_session, input) => storedPost("sent", input.body));
  spies.push(createAgentMessage);
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  await modeSettled("steer");

  await onFakeClock(async () => {
    await sendFromLiveView(userOnFakeClock(), "try the other branch");
    expect(createAgentMessage).toHaveBeenCalledTimes(1);
    await act(async () => {
      jest.advanceTimersByTime(1_000);
    });
    expect(createAgentMessage).toHaveBeenCalledTimes(2);
    await act(async () => {
      jest.advanceTimersByTime(2_000);
    });
    expect(createAgentMessage).toHaveBeenCalledTimes(3);
  });
  expect(screen.queryByTestId("agent-send-error")).not.toBeInTheDocument();

  await sendFromLiveView(userEvent.setup(), "and this");
  await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(4));
  const [first, ...later] = sentKeys(createAgentMessage);
  expect(first).toMatch(/^[0-9a-f-]{36}$/);
  expect(later.slice(0, 2)).toEqual([first, first]);
  expect(later[2]).not.toBe(first);
  expect(createAgentMessage.mock.calls.map(([, , , source]) => source)).toEqual(
    Array.from({ length: 4 }, () => DISPATCH_LIVE_VIEW_MESSAGE_SOURCE)
  );
});

test("leaving the live view leaves its send being tried, under its key", async () => {
  const createAgentMessage = spyOn(api, "createDirectPost").mockRejectedValue(dropped());
  spies.push(createAgentMessage);
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  await modeSettled("steer");

  await onFakeClock(async () => {
    await sendFromLiveView(userOnFakeClock(), "try the other branch");
    await jump(1_000);
    expect(createAgentMessage).toHaveBeenCalledTimes(2);

    cleanup();
    await jump(2_000);
    await jump(4_000);
    expect(createAgentMessage).toHaveBeenCalledTimes(4);
    createAgentMessage.mockResolvedValueOnce(storedPost("sent", "try the other branch"));
    await jump(8_000);
    await jump(30 * 60_000);
    expect(createAgentMessage).toHaveBeenCalledTimes(5);
  });
  expect(createAgentMessage.mock.calls.map(([, , bounds, source]) => [bounds, source])).toEqual(
    Array.from({ length: 5 }, () => [keyedAttempt, DISPATCH_LIVE_VIEW_MESSAGE_SOURCE])
  );
  expect(new Set(sentKeys(createAgentMessage)).size).toBe(1);
});

async function renderSendingView(): Promise<void> {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  await modeSettled("steer");
}

test("Send stays open with text while an earlier send is out or late, and each press is its own turn", async () => {
  const answers: ReturnType<typeof Promise.withResolvers<CommentWithTrees>>[] = [];
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(() => {
    const answer = Promise.withResolvers<CommentWithTrees>();
    answers.push(answer);
    return answer.promise;
  });
  spies.push(createAgentMessage);
  await renderSendingView();

  await onFakeClock(async () => {
    const user = userOnFakeClock();
    await sendFromLiveView(user, "try the other branch");
    const [held] = screen.getAllByTestId("agent-send-held");
    expect(within(held as HTMLElement).getByText("Your message")).toBeTruthy();
    expect(within(held as HTMLElement).getByText("try the other branch")).toBeTruthy();
    expect(within(held as HTMLElement).getByRole("status").textContent).toBe("Sending…");

    const input = composerInput();
    expect(input.value).toBe("");
    await user.click(input);
    await user.paste("and this");
    expect(sendButton().disabled).toBe(false);
    expect(sendButton().getAttribute("aria-disabled")).toBeNull();
    await user.click(sendButton());
    await tick(0);
    expect(screen.getAllByTestId("agent-send-held")).toHaveLength(2);
    expect(createAgentMessage).toHaveBeenCalledTimes(1);

    await jump(SEND_DEADLINE_MS);
    const [late] = screen.getAllByTestId("agent-send-held");
    expect(within(late as HTMLElement).getByRole("status").textContent).toBe(KEYED_SEND_LATE_TEXT);
    expect(within(late as HTMLElement).getByRole("button", { name: "Stop trying" })).toBeTruthy();
    await user.click(input);
    await user.paste("a third");
    expect(sendButton().getAttribute("aria-disabled")).toBeNull();
    await user.clear(input);

    await act(async () => {
      answers[0]?.resolve(storedPost("sent", "try the other branch"));
    });
    await tick(0);
    expect(createAgentMessage.mock.calls.map(([, sent]) => sent.body)).toEqual([
      "try the other branch",
      "and this",
    ]);
    await act(async () => {
      answers[1]?.resolve(storedPost("sent", "and this"));
    });
    await tick(0);
  });
  expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument();
  const [first, second] = sentKeys(createAgentMessage);
  expect(second).not.toBe(first);
});

test("a row drawn above a pending Send leaves the focus in the message box and the Send's element", async () => {
  holdSends();
  const at = Date.parse("2026-09-27T21:16:16Z");
  const context = "Context the session wrote before the person's turn";
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, "Last turn before sending")],
  });
  const input = await modeSettled("steer");
  await screen.findByText("Last turn before sending");
  const user = userEvent.setup();
  await type(user, input, "try the other branch");
  await user.keyboard("{Enter}");
  const row = await screen.findByTestId("agent-send-held");
  expect(document.activeElement).toBe(input);

  view.frame(userFrame(2, at + 560, context));
  const drawn = await screen.findByText(context);
  expect(drawn.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(screen.getByTestId("agent-send-held")).toBe(row);
  expect(within(row).getByText("try the other branch")).toBeTruthy();
  expect(document.activeElement).toBe(input);
});

test.each([
  ["a BTW", "btw", false],
  ["a refused Send", "steer", true],
] as const)("a row streamed after %s is drawn below it", async (_, mode, refused) => {
  const { createAgentMessage, held } = holdSends();
  const at = Date.parse("2026-09-27T21:16:16Z");
  const later = "A row the session wrote after the press";
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, "Last turn before sending")],
  });
  await modeSettled("steer");
  await screen.findByText("Last turn before sending");
  const user = userEvent.setup();
  await pickMode(user, mode);
  const input = await modeSettled(mode);
  await type(user, input, "try the other branch");
  await user.keyboard("{Enter}");
  const row = await screen.findByTestId("agent-send-held");
  await waitFor(() =>
    expect(createAgentMessage).toHaveBeenCalledWith(
      SESSION,
      { body: "try the other branch", delivery: mode },
      keyedAttempt
    )
  );
  if (refused) {
    await act(async () => {
      held[0]?.reject(new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" }));
    });
    await screen.findByTestId("agent-send-error");
  }

  view.frame(userFrame(2, at + 560, later));
  const drawn = await screen.findByText(later);
  expect(row.compareDocumentPosition(drawn) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(screen.getByTestId("agent-send-held")).toBe(row);
  expect(within(row).getByText("try the other branch")).toBeTruthy();
});

function answeredRead(id: string, body: string, answer: string): AgentConversationRead {
  const read = withdrawnRead(id, body);
  const [attempt] = read.message.deliveries ?? [];
  if (attempt === undefined) throw new Error("Expected an accepted delivery attempt");
  const { withdrawn_at: _withdrawnAt, ...accepted } = attempt;
  const reply = sessionReply(id, answer);
  return {
    message: { ...read.message, deliveries: [{ ...accepted, reply_id: reply.id }] },
    replies: [reply],
  };
}

async function waitingSteerSend(id: string, body: string) {
  const { held } = holdSends();
  const at = Date.parse("2026-09-27T21:16:16Z");
  const context = "Context the session wrote before the person's turn";
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, "Last turn before sending")],
  });
  const input = await modeSettled("steer");
  await screen.findByText("Last turn before sending");
  const user = userEvent.setup();
  await type(user, input, body);
  await user.keyboard("{Enter}");
  const row = await screen.findByTestId("agent-send-held");
  const text = within(row).getByText(body);
  await waitFor(() => expect(held).toHaveLength(1));
  await act(async () => {
    held[0]?.resolve(message(id, body));
  });
  await waitFor(() => expect(row).toHaveAttribute("data-testid", "agent-message-user"));
  view.frame(userFrame(2, at + 300, context));
  const before = await screen.findByText(context);
  expect(before.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  return { at, before, row, text, view };
}

test.each([
  [
    "the session's moved reply",
    (id: string, body: string) => answeredRead(id, body, MOVED_ACCEPTED_SEND_REPLY),
    MOVED_ACCEPTED_SEND_REPLY,
  ],
  ["a Stop's withdrawal", (id: string, body: string) => withdrawnRead(id, body), "Withdrawn"],
] as const)("a bound Send whose read shows %s still waits for a take", async (_, read, shown) => {
  const body = "try the other branch";
  const { at, before, row, text, view } = await waitingSteerSend("ended-send", body);
  await view.storeThread([read("ended-send", body)]);
  await screen.findByText(shown);

  view.frame(userFrame(3, at + 560, "A row the session wrote later"));
  const later = await screen.findByText("A row the session wrote later");
  expect(later.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(before.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(row.isConnected).toBe(true);
  expect(screen.getAllByText(body)).toEqual([text]);
});

test("a waiting Send that the session answered with other text waits for its tagged turn", async () => {
  const body = "try the other branch";
  const forced = "The forced tool ran before the turn.";
  const { at, before, row, text, view } = await waitingSteerSend("answered-send", body);
  await view.storeThread([answeredRead("answered-send", body, forced)]);
  await screen.findByText(forced);

  view.frame(userFrame(3, at + 560, "A row before the Send's turn"));
  const above = await screen.findByText("A row before the Send's turn");
  expect(above.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

  view.frame(userFrame(4, at + 600, body, "answered-send"));
  view.frame(assistantFrame(5, at + 700, "The answer to the Send"));
  const answer = await screen.findByText("The answer to the Send");
  expect(row.compareDocumentPosition(answer) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(before.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(above.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(row.isConnected).toBe(true);
  expect(screen.getAllByText(body)).toEqual([text]);
});

function drawnTurns(): string[] {
  const rows = screen.getByTestId("agent-thread").querySelectorAll("[data-message-id]");
  return Array.from(rows, (row) => {
    const turn = row.getAttribute("data-dispatch-turn") ?? row.getAttribute("data-message-id");
    return turn ?? "";
  });
}

test("a bound Aside taken before an earlier Send moves with its reply, keeps both elements, and matches reload without press slots", async () => {
  const { held, createAgentMessage } = holdSends();
  const at = Date.parse("2026-09-27T21:16:16Z");
  const history = userFrame(1, at, "Before both Sends");
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [history],
  });
  const input = await modeSettled("steer");
  const user = userEvent.setup();
  await type(user, input, "Earlier waiting Send");
  await user.keyboard("{Enter}");
  const firstRow = await screen.findByTestId("agent-send-held");
  await waitFor(() => expect(held).toHaveLength(1));
  const first = message("take-order-send", "Earlier waiting Send");
  await act(async () => held[0]?.resolve(first));
  await waitFor(() => expect(firstRow).toHaveAttribute("data-testid", "agent-message-user"));
  await pickMode(user, "aside");
  const asideInput = await modeSettled("aside");
  await type(user, asideInput, "Later Aside");
  await user.keyboard("{Enter}");
  const asideRow = await screen.findByTestId("agent-send-held");
  await waitFor(() => expect(held).toHaveLength(2));
  const aside = message("take-order-aside", "Later Aside", {
    created_at: "2026-09-27T21:16:15.001Z",
  });
  await act(async () => held[1]?.resolve(aside));
  const [firstKey, asideKey] = sentKeys(createAgentMessage);
  if (firstKey === undefined || asideKey === undefined) throw new Error("Both Sends were posted");
  await view.storeThread([
    { message: { ...first, send_request_key: firstKey }, replies: [] },
    { message: { ...aside, send_request_key: asideKey }, replies: [] },
  ]);
  await user.click(asideInput);
  const asideTake = userFrame(2, at + 1_000, aside.body, aside.id);
  const asideReply = assistantFrame(3, at + 2_000, "Reply to the Aside");
  view.frame(asideTake);
  view.frame(asideReply);
  await screen.findByText("Reply to the Aside");
  expect(drawnTurns()).toEqual([
    history.message.id,
    `dispatch:${aside.id}`,
    asideReply.message.id,
    `dispatch:${first.id}`,
  ]);
  expect(screen.getByText(first.body).closest("[data-message-id]")).toBe(firstRow);
  expect(screen.getByText(aside.body).closest("[data-message-id]")).toBe(asideRow);
  expect(asideInput).toHaveFocus();
  const firstTake = userFrame(4, at + 3_000, first.body, first.id);
  const firstReply = assistantFrame(5, at + 4_000, "Reply to the earlier Send");
  view.frame(firstTake);
  view.frame(firstReply);
  await screen.findByText("Reply to the earlier Send");
  const live = drawnTurns();
  expect(live).toEqual([
    history.message.id,
    `dispatch:${aside.id}`,
    asideReply.message.id,
    `dispatch:${first.id}`,
    firstReply.message.id,
  ]);
  expect(screen.getByText(first.body).closest("[data-message-id]")).toBe(firstRow);
  expect(screen.getByText(aside.body).closest("[data-message-id]")).toBe(asideRow);
  expect(asideInput).toHaveFocus();
  cleanup();
  liveSocketFor(view).close();
  const reloaded = newClient();
  renderPage(reloaded, SESSION);
  const socket = sockets.latest();
  act(() => socket.open());
  answer(socket, [history, asideTake, asideReply, firstTake, firstReply]);
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.queryByTestId("agent-send-held")).toBeNull();
  expect(screen.getAllByText(first.body)).toHaveLength(1);
  expect(screen.getAllByText(aside.body)).toHaveLength(1);
});

function deliveredCard(
  seq: number,
  at: number,
  id: string,
  card: {
    readonly cardId: boolean;
    readonly notes?: readonly string[];
    readonly sender: string;
    readonly words: string;
  }
) {
  const turn = userFrame(seq, at, card.words, id);
  return {
    ...turn,
    message: {
      ...turn.message,
      id: card.cardId ? `c${at}:dispatch-1` : turn.message.id,
      parts: formatAgentStreamDeliveredMessage({
        body: card.words,
        notes: card.notes ?? [],
        sender: card.sender,
      }).map((text) => ({ text, type: "text" as const })),
      sender: card.sender,
    },
  } satisfies AgentStreamFrame;
}

test("a card takes a stored Send after the moved reply, once at the card position live and after reload", async () => {
  const body = "The relay closed but this message became a card";
  const id = "taken-as-card";
  const { at, row, text, view } = await waitingSteerSend(id, body);
  await view.storeThread([answeredRead(id, body, MOVED_ACCEPTED_SEND_REPLY)]);
  const beforeCard = userFrame(3, at + 560, "Written before the actual card take");
  view.frame(beforeCard);
  const card = deliveredCard(4, at + 600, id, { cardId: true, sender: "sami", words: body });
  view.frame(card);
  const reply = assistantFrame(5, at + 700, "Reply after the card");
  view.frame(reply);
  await screen.findByText("Reply after the card");
  const live = drawnTurns();
  const order = [beforeCard.message.id, `dispatch:${id}`, reply.message.id];
  expect(live.filter((turn) => order.includes(turn))).toEqual(order);
  expect(screen.getByText(body)).toBe(text);
  expect(text.closest("[data-message-id]")).toBe(row);
  expect(screen.queryByTestId("agent-message-event")).toBeNull();
  cleanup();
  liveSocketFor(view).close();
  renderPage(newClient(), SESSION);
  const socket = sockets.latest();
  act(() => socket.open());
  answer(socket, [
    userFrame(1, at, "Last turn before sending"),
    userFrame(2, at + 300, "Context the session wrote before the person's turn"),
    beforeCard,
    card,
    reply,
  ]);
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.getAllByText(body)).toHaveLength(1);
  expect(screen.queryByTestId("agent-message-event")).toBeNull();
});

function reloadWith(
  view: QueryClient,
  frames: readonly AgentStreamFrame[],
  {
    conversation,
    earlier = null,
    responding = true,
  }: { conversation?: string; earlier?: string | null; responding?: boolean } = {}
): QueryClient {
  cleanup();
  liveSocketFor(view).close();
  const reloaded = newClient();
  renderPage(reloaded, SESSION);
  const socket = sockets.latest();
  act(() => socket.open());
  answer(socket, frames, SESSION, responding, earlier, conversation);
  return reloaded;
}

type AttemptFields = Partial<NonNullable<Message["deliveries"]>[number]>;

const SEND_ACCEPTED_AT = "2026-09-27T21:16:17Z";

function sendRead(
  id: string,
  body: string,
  stored: number,
  fields: AttemptFields
): AgentConversationRead {
  const createdAt = new Date(stored).toISOString();
  return {
    message: message(id, body, {
      created_at: createdAt,
      deliveries: [
        {
          ...messageDeliveryFields(),
          attempt: 1,
          created_at: createdAt,
          delivery: "steer",
          envelope_id: `envelope-${id}`,
          error: null,
          message_id: id,
          reply_id: null,
          session_id: SESSION,
          state: "sent",
          ...fields,
        },
      ],
    }),
    replies: [],
  };
}

async function steerBeforeLater(
  id: string,
  body: string,
  fields: AttemptFields = {},
  agents?: Agent[] | Error
) {
  const { createAgentMessage, held } = holdSends();
  const at = Date.parse("2026-09-27T21:16:16Z");
  const history = userFrame(1, at, "Last turn before sending");
  const view = renderLiveView({
    agentState: {},
    agents,
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [history],
  });
  const input = await modeSettled("steer");
  await screen.findByText("Last turn before sending");
  const user = userEvent.setup();
  await type(user, input, body);
  await user.keyboard("{Enter}");
  const row = await screen.findByTestId("agent-send-held");
  await waitFor(() => expect(held).toHaveLength(1));
  const stored = at + 100;
  const read = sendRead(id, body, stored, fields);
  await act(async () => held[0]?.resolve(read.message));
  await view.storeThread([read]);
  const send = `dispatch:${id}`;
  await waitFor(() => expect(row).toHaveAttribute("data-dispatch-turn", send));
  const later = assistantFrame(2, stored + 10_000, "Written after the Send was stored");
  const waiting = [history.message.id, later.message.id, send];
  const storedPlace = [history.message.id, send, later.message.id];
  return {
    createAgentMessage,
    held,
    history,
    later,
    read,
    row,
    send,
    stored,
    storedPlace,
    view,
    waiting,
  };
}

test.each([
  ["a posted attempt that names no session yet", { session_id: "", state: "pending" }],
  ["an attempt no session accepted", {}],
  ["this session's accept", { accepted_as: "user_turn", accepted_at: SEND_ACCEPTED_AT }],
  [
    "an accept the session then refused",
    {
      accepted_as: "user_turn",
      accepted_at: SEND_ACCEPTED_AT,
      error: "The session refused the turn",
      state: "failed",
    },
  ],
  [
    "a Stop's withdrawal",
    {
      accepted_as: "user_turn",
      accepted_at: SEND_ACCEPTED_AT,
      withdrawn_at: "2026-09-27T21:16:18Z",
    },
  ],
] as const)(
  "a Send whose attempt shows %s stands below later rows until its accept window has passed by Dispatch's clock, then at its stored place without waiting for a read, as a reload draws it",
  async (_, fields) => {
    const body = "Start an agent on the cache costs";
    const { history, later, read, stored, storedPlace, view, waiting } = await steerBeforeLater(
      "window-end",
      body,
      fields
    );
    await onFakeClock(async () => {
      await view.storeThread([read], stored + 1_000);
      view.frame(later);
      await tick(0);
      expect(drawnTurns()).toEqual(waiting);
      view.answerReads(new Promise(() => {}));
      await jump(DELIVERY_ACCEPT_WINDOW_MS - 1_100);
      expect(drawnTurns()).toEqual(waiting);
      await jump(200);
      expect(drawnTurns()).toEqual(storedPlace);
    });

    view.answerReads([read]);
    reloadWith(view, [history, later]);
    await waitFor(() => expect(drawnTurns()).toEqual(storedPlace));
    expect(screen.getAllByText(body)).toHaveLength(1);
  }
);

test("a Send the session takes after its accept window moves from its stored place to the take, live and after a reload", async () => {
  const id = "late-take";
  const body = "Start an agent on the cache costs";
  const { history, later, read, send, stored, storedPlace, view } = await steerBeforeLater(
    id,
    body,
    { accepted_as: "user_turn", accepted_at: SEND_ACCEPTED_AT }
  );
  await onFakeClock(async () => {
    await view.storeThread([read], stored + 1_000);
    view.frame(later);
    await jump(DELIVERY_ACCEPT_WINDOW_MS);
    expect(drawnTurns()).toEqual(storedPlace);
  });

  const take = userFrame(3, stored + 70_000, body, id);
  const reply = assistantFrame(4, stored + 71_000, "The answer to the Send");
  view.frame(take);
  view.frame(reply);
  const live = [history.message.id, later.message.id, send, reply.message.id];
  await waitFor(() => expect(drawnTurns()).toEqual(live));

  reloadWith(view, [history, later, take, reply]);
  await waitFor(() => expect(drawnTurns()).toEqual(live));
});

test("a card naming a Send that stands at its stored place moves the Send to the card, live and after a reload", async () => {
  const id = "card-after-window";
  const body = "Start an agent on the cache costs";
  const { history, later, read, row, send, stored, storedPlace, view } = await steerBeforeLater(
    id,
    body
  );
  view.frame(later);
  await view.storeThread([read], stored + 66_500);
  await waitFor(() => expect(drawnTurns()).toEqual(storedPlace));

  const card = deliveredCard(3, stored + 66_000, id, {
    cardId: true,
    sender: "reader",
    words: body,
  });
  const reply = assistantFrame(4, stored + 67_000, "The answer to the card");
  view.frame(card);
  view.frame(reply);
  await screen.findByText("The answer to the card");
  const live = [history.message.id, later.message.id, send, reply.message.id];
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.getAllByText(body)).toEqual([within(row).getByText(body)]);
  expect(screen.queryByTestId("agent-message-event")).toBeNull();

  reloadWith(view, [history, later, card, reply]);
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.getAllByText(body)).toHaveLength(1);
});

test("a Send Dispatch tried again waits below later rows until the accept window of its latest attempt has passed", async () => {
  const body = "Start an agent on the cache costs";
  const { later, read, stored, storedPlace, view, waiting } = await steerBeforeLater(
    "retried",
    body
  );
  const [first] = read.message.deliveries ?? [];
  if (first === undefined) throw new Error("The Send has its first attempt");
  const retry = { ...first, attempt: 2, created_at: new Date(stored + 50_000).toISOString() };
  const retried = { ...read, message: { ...read.message, deliveries: [first, retry] } };
  await onFakeClock(async () => {
    await view.storeThread([retried], stored + 1_000);
    view.frame(later);
    view.answerReads(new Promise(() => {}));
    await jump(DELIVERY_ACCEPT_WINDOW_MS);
    expect(drawnTurns()).toEqual(waiting);
    await jump(50_000);
    expect(drawnTurns()).toEqual(storedPlace);
  });
});

test("a reload inside a Send's accept window draws the Send at its stored place at once", async () => {
  const body = "Start an agent on the cache costs";
  const { history, later, read, stored, storedPlace, view, waiting } = await steerBeforeLater(
    "reload-inside",
    body
  );
  await onFakeClock(async () => {
    await view.storeThread([read], stored + 1_000);
    view.frame(later);
    await tick(0);
    expect(drawnTurns()).toEqual(waiting);
  });

  view.answerReads([read]);
  reloadWith(view, [history, later]);
  await waitFor(() => expect(drawnTurns()).toEqual(storedPlace));
  expect(screen.getAllByText(body)).toHaveLength(1);
  expect(dispatchNow()).toBeLessThan(stored + DELIVERY_ACCEPT_WINDOW_MS);
});

const QUEUED_SEND =
  "Queued: this session is stopped; it gets the message if it runs again within 72 hours";
const ACCEPTED_SEND = "Accepted by this session (Send), not yet confirmed in its conversation";
const UNACCEPTED_SEND = "Sent to this session (Send), not yet accepted";
const SEND_AGAIN_RUNS_TWICE = "Sending it again may run it twice.";
const ACCEPTED_FIELDS = { accepted_as: "user_turn", accepted_at: SEND_ACCEPTED_AT } as const;
const UNKNOWN_READ_ONLY = "Dispatch does not know whether the agent read this message.";
const UNKNOWN_READ = `${UNKNOWN_READ_ONLY} ${SEND_AGAIN_RUNS_TWICE}`;
const CLOSED_BEFORE_SEEN = `The session reported that it closed before the agent saw this message. ${SEND_AGAIN_RUNS_TWICE}`;
const FIRST_CONVERSATION = `session:${SESSION}`;

test("a Send whose attempt waits for a stopped session says it is queued once the session is not listed, live and after a reload", async () => {
  const body = "Start an agent on the cache costs";
  const { history, read, row, stored, view } = await steerBeforeLater("queued-send", body, {
    state: "queued",
  });
  await view.storeThread([read], stored + 1_000);
  view.frame(assistantFrame(2, stored + 2_000, "Written while the Send waits"));
  await screen.findByText("Written while the Send waits");
  expect(within(row).queryByText(QUEUED_SEND)).not.toBeInTheDocument();

  await nextRegistryRead(view, []);
  expect(await within(row).findByText(QUEUED_SEND)).toBeInTheDocument();
  expect(within(row).queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();
  expect(within(row).queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();

  reloadWith(view, [history]);
  expect(await screen.findByText(QUEUED_SEND)).toBeInTheDocument();
});

test("a queued Send's line goes when Dispatch's 72-hour window for it ends, with nothing else redrawing the view", async () => {
  const body = "Start an agent on the cache costs";
  const storedAt = Date.parse("2026-09-27T21:16:16.100Z");
  const opened = new Date(storedAt + 6_000 - DELIVERY_DUPLICATE_WINDOW_MS).toISOString();
  const { read, row, stored, view } = await steerBeforeLater("ending-queue", body, {
    created_at: opened,
    state: "queued",
  });
  await onFakeClock(async () => {
    await view.storeThread([read], stored + 1_000);
    await nextRegistryRead(view, []);
    await tick(0);
    expect(within(row).getByText(QUEUED_SEND)).toBeInTheDocument();
    await jump(4_000);
    expect(within(row).getByText(QUEUED_SEND)).toBeInTheDocument();
    await jump(1_100);
    expect(within(row).queryByText(QUEUED_SEND)).not.toBeInTheDocument();
  });
});

test("a Send the live session does not accept says so 30 seconds after it was sent, with nothing else redrawing the view, until the session accepts it", async () => {
  const body = "Start an agent on the cache costs";
  const storedAt = Date.parse("2026-09-27T21:16:16.100Z");
  const opened = new Date(storedAt + 6_000 - 30_000).toISOString();
  const { row, view } = await steerBeforeLater("unaccepted-send", body);
  await onFakeClock(async () => {
    const waiting = sendRead("unaccepted-send", body, storedAt, { created_at: opened });
    await view.storeThread([waiting], storedAt + 1_000);
    await tick(0);
    expect(within(row).queryByText(UNACCEPTED_SEND)).not.toBeInTheDocument();
    await jump(4_000);
    expect(within(row).queryByText(UNACCEPTED_SEND)).not.toBeInTheDocument();
    await jump(1_100);
    expect(within(row).getByText(UNACCEPTED_SEND)).toBeInTheDocument();
    expect(within(row).queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
  });
  await view.storeThread([
    sendRead("unaccepted-send", body, storedAt, { ...ACCEPTED_FIELDS, created_at: opened }),
  ]);
  expect(await within(row).findByText(ACCEPTED_SEND)).toBeInTheDocument();
  expect(within(row).queryByText(UNACCEPTED_SEND)).not.toBeInTheDocument();
});

test("a Send that failed and was sent again waits 30 seconds of its own before it says that no session accepted it", async () => {
  const body = "Start an agent on the cache costs";
  const storedAt = Date.parse("2026-09-27T21:16:16.100Z");
  const failure = "No receipt from the session";
  const attempt = { envelope_id: null, error: failure, state: "failed" } as const;
  const { row, view } = await steerBeforeLater("failed-then-sent", body, attempt);
  await onFakeClock(async () => {
    const failed = sendRead("failed-then-sent", body, storedAt, attempt);
    await view.storeThread([failed], storedAt + 1_000);
    await tick(0);
    expect(within(row).getByText(new RegExp(failure))).toBeInTheDocument();

    const again = sendRead("failed-then-sent", body, storedAt, {
      attempt: 2,
      created_at: new Date(storedAt + 2_000).toISOString(),
      envelope_id: "envelope-again",
    });
    const deliveries = [...(failed.message.deliveries ?? []), ...(again.message.deliveries ?? [])];
    await view.storeThread(
      [{ ...again, message: { ...again.message, deliveries } }],
      storedAt + 3_000
    );
    await tick(0);
    expect(within(row).queryByText(new RegExp(failure))).not.toBeInTheDocument();
    expect(within(row).queryByText(UNACCEPTED_SEND, { exact: false })).not.toBeInTheDocument();
    await jump(28_000);
    expect(within(row).queryByText(UNACCEPTED_SEND, { exact: false })).not.toBeInTheDocument();
    await jump(1_100);
    expect(within(row).getByText(UNACCEPTED_SEND)).toBeInTheDocument();
  });
});

test("a Send the session has not accepted says after 10 seconds in a running turn that the agent is busy, and after 30 seconds without the reason once the turn ended", async () => {
  const body = "Start an agent on the cache costs";
  const storedAt = Date.parse("2026-09-27T21:16:16.100Z");
  const opened = new Date(storedAt + 6_000 - 10_000).toISOString();
  const { row, view } = await steerBeforeLater("busy-unaccepted", body);
  await onFakeClock(async () => {
    const waiting = sendRead("busy-unaccepted", body, storedAt, { created_at: opened });
    await view.storeThread([waiting], storedAt + 1_000);
    view.frame(RUNNING_TURN);
    await tick(0);
    await jump(4_000);
    expect(within(row).queryByText(UNACCEPTED_SEND, { exact: false })).not.toBeInTheDocument();
    await jump(1_100);
    expect(within(row).getByText(`${UNACCEPTED_SEND}. ${BUSY_TURN}`)).toBeInTheDocument();

    view.frame(IDLE_TURN);
    await tick(0);
    expect(within(row).queryByText(UNACCEPTED_SEND, { exact: false })).not.toBeInTheDocument();
    await jump(20_000);
    expect(within(row).getByText(UNACCEPTED_SEND)).toBeInTheDocument();
    expect(within(row).queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
  });
});

test("a Send that failed before its session accepted it shows the stored error in its row", async () => {
  const body = "Start an agent on the cache costs";
  const { row } = await steerBeforeLater("failed-send", body, {
    envelope_id: null,
    error: "no receipt",
    state: "failed",
  });
  expect(await within(row).findByText("Failed: no receipt")).toBeInTheDocument();
});

test("a Send its session accepted says it is not yet confirmed until a row of the conversation carries it", async () => {
  const id = "accepted-send";
  const body = "Start an agent on the cache costs";
  const { row, stored, view } = await steerBeforeLater(id, body, ACCEPTED_FIELDS);
  const accepted = await within(row).findByText(ACCEPTED_SEND);
  expect(within(row).queryByText(/Delivered/)).not.toBeInTheDocument();
  expect(within(row).queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();

  view.frame(userFrame(2, stored + 2_000, body, id));
  await waitFor(() => expect(accepted).not.toBeInTheDocument());
  expect(screen.queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();
});

test.each(["Start an agent on the cache costs", "!uptime"])(
  "an accepted direct post %s that a row carries offers no Send again once its session is not listed",
  async (body) => {
    const id = "carried-session-gone";
    const { row, stored, view } = await steerBeforeLater(id, body, ACCEPTED_FIELDS);
    await within(row).findByText(ACCEPTED_SEND);

    await nextRegistryRead(view, []);
    await within(row).findByRole("button", { name: "Send again" });

    view.frame(userFrame(2, stored + 2_000, body, id));
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument()
    );
    expect(screen.queryByText(UNKNOWN_READ)).not.toBeInTheDocument();
    expect(screen.queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();
  }
);

const BUSY_TURN = "The agent is busy in a turn";

test("while the session's turn runs, a Send it accepted says the agent is busy; when the turn ends the reason goes and the Send still waits", async () => {
  const { row, view } = await steerBeforeLater(
    "busy-accepted",
    "Start an agent on the cache costs",
    ACCEPTED_FIELDS
  );
  await within(row).findByText(ACCEPTED_SEND);

  view.frame(RUNNING_TURN);
  expect(await within(row).findByText(`${ACCEPTED_SEND}. ${BUSY_TURN}`)).toBeInTheDocument();
  expect(within(row).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

  view.frame(IDLE_TURN);
  expect(await within(row).findByText(ACCEPTED_SEND)).toBeInTheDocument();
  expect(within(row).queryByText(new RegExp(BUSY_TURN))).not.toBeInTheDocument();
  expect(within(row).queryByText(/Delivered|taken/)).not.toBeInTheDocument();
});

test("a turn seen before the stream dropped gives no reason while the stream is not live, nor once it is live again with no turn", async () => {
  const { history, row, view } = await steerBeforeLater(
    "busy-dropped",
    "Start an agent on the cache costs",
    ACCEPTED_FIELDS
  );
  view.frame(RUNNING_TURN);
  await within(row).findByText(`${ACCEPTED_SEND}. ${BUSY_TURN}`);

  const first = sockets.latest();
  act(() => first.restart());
  expect(connectionStatus()).toEqual(["Reconnecting"]);
  expect(await within(row).findByText(ACCEPTED_SEND)).toBeInTheDocument();
  expect(within(row).queryByText(new RegExp(BUSY_TURN))).not.toBeInTheDocument();

  await waitFor(() => expect(sockets.latest()).not.toBe(first));
  const second = sockets.latest();
  act(() => second.open());
  answer(second, [history]);
  expect(connectionStatus()).toEqual(["Live"]);
  expect(within(row).getByText(ACCEPTED_SEND)).toBeInTheDocument();
  expect(within(row).queryByText(new RegExp(BUSY_TURN))).not.toBeInTheDocument();
});

test("a row that carries a Send's id in other words ends the Send's accepted line", async () => {
  const id = "carried-send";
  const body = "Start an agent on the cache costs";
  const { row, stored, view } = await steerBeforeLater(id, body, ACCEPTED_FIELDS);
  const accepted = await within(row).findByText(ACCEPTED_SEND);

  view.frame(userFrame(2, stored + 2_000, "The session's own words for it", id));
  await screen.findByText("The session's own words for it");
  await waitFor(() => expect(accepted).not.toBeInTheDocument());
  expect(screen.queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();
});

test("after a reload, a row that carries a Send's id in other words still ends the Send's accepted line", async () => {
  const id = "carried-reload";
  const body = "Start an agent on the cache costs";
  const { history, row, stored, view } = await steerBeforeLater(id, body, ACCEPTED_FIELDS);
  await within(row).findByText(ACCEPTED_SEND);

  reloadWith(view, [history, userFrame(2, stored + 2_000, "The session's own words for it", id)], {
    conversation: FIRST_CONVERSATION,
  });
  await screen.findByText("The session's own words for it");
  await waitFor(() => expect(screen.getByText(body)).toBeInTheDocument());
  expect(screen.queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();
});

test("a Send its session accepted and then refused shows the session's answer, not the accept", async () => {
  const body = "Start an agent on the cache costs";
  const { row } = await steerBeforeLater("refused-send", body, {
    ...ACCEPTED_FIELDS,
    error: "The session refused the turn",
    state: "failed",
  });
  expect(
    await within(row).findByText("The session answered: The session refused the turn")
  ).toBeInTheDocument();
  expect(within(row).queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();
});

test("a Send that failed before Dispatch stored its receipt shows the stored error once the session is gone, and offers no Send again", async () => {
  const body = "Start an agent on the cache costs";
  const { view } = await steerBeforeLater("early-failure", body, {
    ...ACCEPTED_FIELDS,
    envelope_id: null,
    error: "The session refused the turn",
    state: "failed",
  });

  await nextRegistryRead(view, []);
  expect(
    await screen.findByText(
      "Accepted as a turn of the live conversation. The attempt failed: The session refused the turn"
    )
  ).toBeInTheDocument();
  expect(screen.queryByText(UNKNOWN_READ)).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
});

test("an accepted Send claims nothing about the agent's read while the live list cannot be read", async () => {
  const body = "Start an agent on the cache costs";
  const { row } = await steerBeforeLater(
    "list-down",
    body,
    ACCEPTED_FIELDS,
    new Error("The live list did not answer")
  );
  expect(await within(row).findByText(ACCEPTED_SEND)).toBeInTheDocument();
  expect(within(row).queryByText(UNKNOWN_READ)).not.toBeInTheDocument();
});

test("a page that did not send an accepted Send says it is not yet confirmed while its loaded rows reach back past the Send", async () => {
  const id = "unwatched-send";
  const body = "Start an agent on the cache costs";
  const { history, row, view } = await steerBeforeLater(id, body, ACCEPTED_FIELDS);
  await within(row).findByText(ACCEPTED_SEND);

  reloadWith(view, [history], { conversation: FIRST_CONVERSATION });
  await waitFor(() => expect(drawnTurns()).toEqual([history.message.id, `dispatch:${id}`]));
  expect(await screen.findByText(ACCEPTED_SEND)).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
});

test("a message that the launcher's agent has not taken says that it waits, until its row comes", async () => {
  const waits = "The agent has not read this yet. It waits until the agent can take it.";
  const id = "not-taken";
  const body = "Start an agent on the cache costs";
  const { history, read, stored, view } = await steerBeforeLater(id, body, {});
  expect(screen.queryByText(waits)).not.toBeInTheDocument();
  await nextRegistryRead(view, [{ ...agent, capabilities: ["steer", "acp"] }]);
  expect(await screen.findByText(waits)).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();

  view.frame(userFrame(2, stored + 2_000, body, read.message.id));
  await waitFor(() => expect(screen.queryByText(waits)).not.toBeInTheDocument());
  expect(screen.getAllByText(body)).toHaveLength(1);
  expect(drawnTurns()[0]).toBe(history.message.id);
});

test("a page that did not send a message to the launcher's agent says that it waits when its loaded rows reach back past it", async () => {
  const waits = "The agent has not read this yet. It waits until the agent can take it.";
  const body = "Start an agent on the cache costs";
  const { stored, view } = await steerBeforeLater("not-taken-elsewhere", body, {});
  await nextRegistryRead(view, [{ ...agent, capabilities: ["steer", "acp"] }]);
  await screen.findByText(waits);

  reloadWith(view, [userFrame(1, stored - 61_000, "An older message")], {
    conversation: "log:log-1",
  });
  await screen.findByText("An older message");
  expect(await screen.findByText(waits)).toBeInTheDocument();
  expect(screen.getAllByText(body)).toHaveLength(1);
});

test("a message that the launcher's agent reported as saved has no line, also when a restart lost its row's ID and the agent then leaves the list", async () => {
  const body = "Start an agent on the cache costs";
  const { row, stored, view } = await steerBeforeLater("taken", body, ACCEPTED_FIELDS);
  await within(row).findByText(ACCEPTED_SEND);
  await nextRegistryRead(view, [{ ...agent, capabilities: ["steer", "acp"] }]);
  await waitFor(() => expect(screen.queryByText(ACCEPTED_SEND)).not.toBeInTheDocument());

  const reloaded = reloadWith(view, [userFrame(1, stored - 61_000, "An older message")], {
    conversation: "log:log-1",
  });
  await screen.findByText("An older message");
  await waitFor(() => expect(screen.getByText(body)).toBeInTheDocument());
  await nextRegistryRead(reloaded, []);
  await screen.findByTestId("agent-not-listed");
  expect(screen.queryByText(UNKNOWN_READ_ONLY)).not.toBeInTheDocument();
  expect(screen.queryByText(UNKNOWN_READ)).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
});

test("a page whose loaded rows start after an accepted Send was stored claims nothing about its accept, and once its session is not listed says only that Dispatch does not know whether the agent read it", async () => {
  const id = "rows-after-send";
  const body = "Start an agent on the cache costs";
  const { later, row, view } = await steerBeforeLater(id, body, ACCEPTED_FIELDS);
  await within(row).findByText(ACCEPTED_SEND);

  const reloaded = reloadWith(view, [later], {
    conversation: FIRST_CONVERSATION,
    earlier: `before:u${later.message.at}`,
  });
  await screen.findByText("Written after the Send was stored");
  await waitFor(() => expect(screen.getByText(body)).toBeInTheDocument());
  expect(screen.queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();

  await nextRegistryRead(reloaded, []);
  expect(await screen.findByText(UNKNOWN_READ_ONLY)).toBeInTheDocument();
  expect(screen.queryByText(UNKNOWN_READ)).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
});

test("a page whose loaded rows reach back past an accepted Send says Dispatch does not know whether the agent read it once its session is not listed, with Send again", async () => {
  const id = "unwatched-unknown";
  const body = "Start an agent on the cache costs";
  const { history, view } = await steerBeforeLater(id, body, ACCEPTED_FIELDS);

  await nextRegistryRead(view, []);
  reloadWith(view, [history], { conversation: FIRST_CONVERSATION });
  expect(await screen.findByText(UNKNOWN_READ)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Send again" })).toBeInTheDocument();
});

test.each([
  ["cleared since the Send", "reset:e9", "later", "Written after the Send was stored"],
  ["on a switched branch", "branch:b1", "history", "Last turn before sending"],
  ["named by another host", "agent-runtime-session", "history", "Last turn before sending"],
  ["unnamed", undefined, "history", "Last turn before sending"],
] as const)(
  "a page whose conversation is %s claims nothing about an accepted Send's accept, though its replay proves that conversation's start",
  async (_, conversation, loaded, text) => {
    const body = "Start an agent on the cache costs";
    const fixture = await steerBeforeLater("other-conversation", body, ACCEPTED_FIELDS);
    await within(fixture.row).findByText(ACCEPTED_SEND);

    const reloaded = reloadWith(fixture.view, [fixture[loaded]], { conversation });
    await screen.findByText(text);
    await waitFor(() => expect(screen.getByText(body)).toBeInTheDocument());
    expect(screen.queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();

    await nextRegistryRead(reloaded, []);
    expect(await screen.findByText(UNKNOWN_READ_ONLY)).toBeInTheDocument();
    expect(screen.queryByText(UNKNOWN_READ)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
  }
);

test.each([
  ["with no replay", false],
  ["whose replay came while the session did not answer", true],
] as const)(
  "an ended session's accepted Send, on a page %s, says only that Dispatch does not know whether the agent read it",
  async (_, replayed) => {
    const id = "ended-not-live";
    const body = "Start an agent on the cache costs";
    const { history, view } = await steerBeforeLater(id, body, ACCEPTED_FIELDS);

    await nextRegistryRead(view, []);
    reloadWith(view, replayed ? [history] : [], {
      conversation: FIRST_CONVERSATION,
      responding: false,
    });
    expect(await screen.findByText(UNKNOWN_READ_ONLY)).toBeInTheDocument();
    expect(screen.getByText(body)).toBeInTheDocument();
    expect(screen.queryAllByText("Last turn before sending")).toHaveLength(replayed ? 1 : 0);
    expect(screen.queryByText(UNKNOWN_READ)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
  }
);

test("a Send its session accepted, once the session leaves the live list with nothing stored, says Dispatch does not know whether the agent read it and Send again posts a new message", async () => {
  const body = "Start an agent on the cache costs";
  const { createAgentMessage, held, row, view } = await steerBeforeLater(
    "unknown-read",
    body,
    ACCEPTED_FIELDS
  );
  await within(row).findByText(ACCEPTED_SEND);
  await nextRegistryRead(view, []);
  expect(await within(row).findByText(UNKNOWN_READ)).toBeInTheDocument();
  expect(within(row).queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();

  await nextRegistryRead(view, [agent]);
  expect(await within(row).findByText(ACCEPTED_SEND)).toBeInTheDocument();
  expect(within(row).queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();

  await nextRegistryRead(view, []);
  await within(row).findByText(UNKNOWN_READ);
  await userEvent.setup().click(within(row).getByRole("button", { name: "Send again" }));
  await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(2));
  expect(createAgentMessage.mock.calls[1]?.[1].body).toBe(body);
  const [first, again] = sentKeys(createAgentMessage);
  expect(again).not.toBe(first);
  expect(held).toHaveLength(2);
});

test("a Send the session answered with the moved reply, once the session is not listed, says the session reported it closed before the agent saw it and offers Send again until a row carries it", async () => {
  const id = "moved-send";
  const body = "Start an agent on the cache costs";
  const { read, row, stored, view } = await steerBeforeLater(id, body, ACCEPTED_FIELDS);
  const moved = sessionReply(id, MOVED_ACCEPTED_SEND_REPLY);
  const deliveries = (read.message.deliveries ?? []).map((tried) => ({
    ...tried,
    reply_id: moved.id,
  }));
  await view.storeThread([{ message: { ...read.message, deliveries }, replies: [moved] }]);
  await screen.findByText(MOVED_ACCEPTED_SEND_REPLY);
  expect(within(row).queryByText(CLOSED_BEFORE_SEEN)).not.toBeInTheDocument();
  expect(within(row).queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();

  await nextRegistryRead(view, []);
  const closed = await within(row).findByText(CLOSED_BEFORE_SEEN);
  expect(within(row).getByRole("button", { name: "Send again" })).toBeInTheDocument();
  expect(within(row).queryByText(ACCEPTED_SEND)).not.toBeInTheDocument();

  view.frame(userFrame(2, stored + 2_000, body, id));
  await waitFor(() => expect(closed).not.toBeInTheDocument());
  expect(within(row).queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
});

const ARCHITECT = {
  id: "architect-session",
  kind: "session",
  origin: { session_title: "Architect" },
} as const;

test("each message names the writer that the stream names, and the viewer's own names nobody", async () => {
  const at = Date.parse("2026-09-27T21:16:15Z");
  const written = (seq: number, text: string, author: AgentStreamAuthor) => {
    const frame = userFrame(seq, at + seq, text);
    return { ...frame, message: { ...frame.message, author } };
  };
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      written(1, "Mine", { id: "Sami", kind: "user" }),
      written(2, "Hers", { id: "ana", kind: "user" }),
      written(3, "The agent's", { id: SESSION, kind: "session" }),
      written(4, "The task", { id: "Legion", kind: "system" }),
      written(5, "Somebody's", { id: "Unknown writer", kind: "system" }),
    ],
  });
  await screen.findByText("Mine");
  const rows = screen.getAllByTestId("agent-message-other");
  await waitFor(() =>
    expect(rows.map((row) => row.textContent)).toEqual([
      "anaHers",
      "PlannerThe agent's",
      "LegionThe task",
      "Unknown writerSomebody's",
    ])
  );
  expect(within(rows[1] as HTMLElement).getByRole("link")).toHaveAttribute(
    "href",
    expect.stringContaining(SESSION)
  );
  expect(screen.getByTestId("agent-message-user")).toHaveTextContent(/^Mine$/);
});

const WAITS = "The agent reads this at its next turn.";
const GOES_AGAIN =
  "A stop came before the agent read this. It goes in again with the agent's next turn.";
const NO_PLAN_MODE = "Not sent. This agent has no plan mode.";

const SEND_STATES = [
  ["waiting", { name: "waiting" }, WAITS],
  ["dropped by a stop", { name: "dropped" }, GOES_AGAIN],
  ["refused", { name: "refused", reason: "This agent has no plan mode." }, NO_PLAN_MODE],
] as const;

test.each(SEND_STATES)(
  "a message that is %s stands once with those words, stored or not, until a row says it went in",
  async (_, state, words) => {
    const at = Date.parse("2026-09-27T21:16:15Z");
    const id = "unread-send";
    const body = "Use the small model";
    const sent = userFrame(1, at, body, id);
    const unread = { ...sent, message: { ...sent.message, state: { at, ...state } } };
    const view = renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: [unread],
    });
    await screen.findByText(words);
    expect(screen.getAllByText(body)).toHaveLength(1);

    await view.storeThread([sendRead(id, body, at, ACCEPTED_FIELDS)]);
    await waitFor(() => expect(drawnTurns()).toEqual([`dispatch:${id}`]));
    expect(screen.getAllByText(body)).toHaveLength(1);
    expect(screen.getByText(words)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send again" })).toBeNull();

    const later = userFrame(2, at + 9_000, body, id);
    view.frame(later);
    await waitFor(() => expect(screen.queryByText(words)).toBeNull());
    expect(screen.getAllByText(body)).toHaveLength(1);
    await view.storeThread([]);
    await waitFor(() => expect(screen.getAllByText(body)).toHaveLength(1));
    expect(screen.queryByText(words)).toBeNull();
  }
);

test.each(SEND_STATES)(
  "a message whose row stood as read says that it is %s, to its sender and after a reload, until it went in",
  async (_, state, words) => {
    const id = "read-too-early";
    const body = "Start an agent on the cache costs";
    const { history, row, stored, view } = await steerBeforeLater(id, body, ACCEPTED_FIELDS);
    const taken = userFrame(2, stored + 2_000, body, id);
    view.frame(taken);
    await waitFor(() => expect(within(row).queryByText(ACCEPTED_SEND)).toBeNull());

    const unread = { ...taken.message, state: { at: stored + 3_000, ...state } };
    view.frame({ ...taken, message: unread, seq: 3 });
    expect(await within(row).findByText(words)).toBeInTheDocument();
    expect(screen.getAllByText(body)).toHaveLength(1);

    reloadWith(view, [history, { ...taken, message: unread, seq: 3 }], {
      conversation: FIRST_CONVERSATION,
    });
    await waitFor(() => expect(drawnTurns()).toEqual([history.message.id, `dispatch:${id}`]));
    expect(screen.getByText(words)).toBeInTheDocument();
    expect(screen.getAllByText(body)).toHaveLength(1);

    const socket = sockets.latest();
    const data = userFrame(4, stored + 9_000, body, id);
    act(() =>
      socket.receive({ data, event: "frame", sub: agentSubscription(socket), type: "agent" })
    );
    await waitFor(() => expect(screen.queryByText(words)).toBeNull());
    expect(screen.getAllByText(body)).toHaveLength(1);
  }
);

test("corrected words of a message that Dispatch holds say that a stop dropped them", async () => {
  const at = Date.parse("2026-09-27T21:16:15Z");
  const id = "corrected-message";
  const corrected = userFrame(2, at + 9_000, "Stop at ten.", id);
  const state = { at: at + 9_500, name: "dropped" as const };
  renderLiveView({
    agentState: {},
    messages: [sendRead(id, "Stop at ten.", at, ACCEPTED_FIELDS)],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      userFrame(1, at, "Stop at tne.", id),
      { ...corrected, message: { ...corrected.message, state } },
    ],
  });
  await screen.findByText("Stop at tne.");
  expect(await screen.findAllByText("Stop at ten.")).toHaveLength(1);
  expect(await screen.findAllByText(GOES_AGAIN)).toHaveLength(1);
});

test("corrected words that a stop dropped show with that line, under the first words that the agent read", async () => {
  const at = Date.parse("2026-09-27T21:16:15Z");
  const id = "corrected-comment";
  const corrected = userFrame(2, at + 9_000, "Stop at ten.", id);
  const state = { at: at + 9_500, name: "dropped" as const };
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      userFrame(1, at, "Stop at tne.", id),
      { ...corrected, message: { ...corrected.message, state } },
    ],
  });
  await screen.findByText("Stop at tne.");
  expect(screen.getByText("Stop at ten.")).toBeInTheDocument();
  expect(screen.getAllByText(GOES_AGAIN)).toHaveLength(1);

  view.frame(userFrame(3, at + 20_000, "Stop at ten.", id));
  await waitFor(() => expect(screen.queryByText(GOES_AGAIN)).toBeNull());
  expect(screen.getAllByText("Stop at ten.")).toHaveLength(1);
  expect(screen.getByText("Stop at tne.")).toBeInTheDocument();
});

const OTHER_AUTHORS = [
  ["another person's", { author: { id: "alice", kind: "user" } }, "alice", false],
  ["another session's", { author: ARCHITECT, issue_key: "CORE-1" }, "Architect · CORE-1", true],
  [
    "an issue's",
    { author: { id: "legion", kind: "system" }, issue_key: "CORE-1" },
    "legion · CORE-1",
    true,
  ],
] as const;

test.each(OTHER_AUTHORS)(
  "%s message taken as a card is drawn at the card and keeps that take",
  async (_, author, sender, cardId) => {
    const at = Date.parse("2026-09-27T21:16:15Z");
    const id = "delivered-card";
    const body = "Ship the fix, then say what changed.";
    const stored = message(id, body, { ...author, created_at: "2026-09-27T21:17:00Z" });
    const view = renderLiveView({
      agentState: {},
      messages: [{ message: stored, replies: [] }],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: [],
    });
    await screen.findByText(body);
    const before = assistantFrame(1, at + 100, "A tool's result before the card");
    const card = deliveredCard(2, at + 600, id, { cardId, sender, words: body });
    const reply = assistantFrame(3, at + 700, "The answer to the card");
    view.frame(before);
    view.frame(card);
    view.frame(reply);
    await screen.findByText("The answer to the card");
    await waitFor(() =>
      expect(drawnTurns()).toEqual([before.message.id, `dispatch:${id}`, reply.message.id])
    );
    expect(screen.getAllByText(body)).toHaveLength(1);
    const row = screen.getByText(body).closest("[data-message-id]");
    expect(row).toHaveAttribute("data-testid", "agent-message-other");
    expect(row?.textContent).not.toContain("Envoy message from");
    expect(screen.queryByTestId("agent-message-event")).toBeNull();

    view.frame({ kind: "conversation-cleared", seq: 4, v: 1 });
    const later = assistantFrame(5, at + 3_000, "Later than the card");
    view.frame(later);
    await screen.findByText("Later than the card");
    expect(drawnTurns()).toEqual([`dispatch:${id}`, later.message.id]);
  }
);

test.each(OTHER_AUTHORS)(
  "a card naming %s message in other words is drawn in place as an event row under its sender",
  async (_, author, sender, cardId) => {
    const at = Date.parse("2026-09-27T21:16:15Z");
    const id = "other-words";
    const words = "Words the stored message does not hold.";
    const note = "note: sent while the session was busy";
    const stored = message(id, "The stored words.", {
      ...author,
      created_at: "2026-09-27T21:17:00Z",
    });
    const view = renderLiveView({
      agentState: {},
      messages: [{ message: stored, replies: [] }],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: [],
    });
    await screen.findByText("The stored words.");
    const before = assistantFrame(1, at + 100, "A tool's result before the card");
    const card = deliveredCard(2, at + 600, id, { cardId, notes: [note], sender, words });
    const reply = assistantFrame(3, at + 700, "The answer to the card");
    view.frame(before);
    view.frame(card);
    view.frame(reply);
    await screen.findByText("The answer to the card");
    await waitFor(() =>
      expect(drawnTurns()).toEqual([
        before.message.id,
        card.message.id,
        reply.message.id,
        `dispatch:${id}`,
      ])
    );
    const row = screen.getByTestId("agent-message-event");
    expect(row).toHaveAttribute("data-message-id", card.message.id);
    expect(within(row).getByTestId("agent-event-source").textContent).toBe(
      `Envoy message from ${sender}:`
    );
    expect(within(row).getByTestId("agent-event-body").textContent).toBe(`${words}\n${note}`);
    expect(screen.queryByTestId("agent-message-user")).toBeNull();
    expect(screen.getByText("The stored words.").closest("[data-message-id]")).toHaveAttribute(
      "data-testid",
      "agent-message-other"
    );
  }
);

test("a card whose message no read holds yet is an event row under its sender until a read brings the message", async () => {
  const at = Date.parse("2026-09-27T21:16:15Z");
  const id = "unread-card";
  const body = "Ship the fix, then say what changed.";
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [],
  });
  const before = assistantFrame(1, at + 100, "A tool's result before the card");
  const card = deliveredCard(2, at + 600, id, {
    cardId: true,
    sender: "Architect · CORE-1",
    words: body,
  });
  const reply = assistantFrame(3, at + 700, "The answer to the card");
  view.frame(before);
  view.frame(card);
  view.frame(reply);
  await screen.findByText("The answer to the card");
  const row = await screen.findByTestId("agent-message-event");
  expect(drawnTurns()).toEqual([before.message.id, card.message.id, reply.message.id]);
  expect(within(row).getByTestId("agent-event-source").textContent).toBe(
    "Envoy message from Architect · CORE-1:"
  );
  expect(within(row).getByTestId("agent-event-body").textContent).toBe(body);
  expect(screen.queryByTestId("agent-message-user")).toBeNull();

  const stored = message(id, body, {
    author: ARCHITECT,
    created_at: "2026-09-27T21:17:00Z",
    issue_key: "CORE-1",
  });
  await view.storeThread([{ message: stored, replies: [] }]);
  await waitFor(() =>
    expect(drawnTurns()).toEqual([before.message.id, `dispatch:${id}`, reply.message.id])
  );
  expect(screen.getByText(body).closest("[data-message-id]")).toHaveAttribute(
    "data-testid",
    "agent-message-other"
  );
  expect(screen.queryByTestId("agent-message-event")).toBeNull();
});

test("a card that holds the server's cut of a long body draws the whole stored message at the card", async () => {
  const at = Date.parse("2026-09-27T21:16:15Z");
  const id = "cut-card";
  const carried = "First part. ".repeat(1_700);
  const body = `${carried}\n\n${"Second part. ".repeat(1_100)}`;
  const stored = message(id, body, {
    author: ARCHITECT,
    created_at: "2026-09-27T21:17:00Z",
    issue_key: "CORE-1",
  });
  const view = renderLiveView({
    agentState: {},
    messages: [{ message: stored, replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [],
  });
  await screen.findByTestId("agent-message-other");
  const before = assistantFrame(1, at + 100, "A tool's result before the card");
  const card = deliveredCard(2, at + 600, id, {
    cardId: true,
    notes: ["body_note: Dispatch cut this body; read it whole with dispatch read."],
    sender: "Architect · CORE-1",
    words: carried,
  });
  const reply = assistantFrame(3, at + 700, "The answer to the card");
  view.frame(before);
  view.frame(card);
  view.frame(reply);
  await screen.findByText("The answer to the card");
  await waitFor(() =>
    expect(drawnTurns()).toEqual([before.message.id, `dispatch:${id}`, reply.message.id])
  );
  const [row, ...others] = screen.getAllByTestId("agent-message-other");
  expect(others).toEqual([]);
  expect(row?.textContent).toContain("Second part.");
  expect(screen.queryByTestId("agent-message-event")).toBeNull();
});

test("a long card read whole after an edit draws the stored message once at the card, marked edited", async () => {
  const at = Date.parse("2026-09-27T21:16:15Z");
  const id = "edited-card";
  const body = `${"First part. ".repeat(1_700)}\n\n${"Second part. ".repeat(1_100)}`;
  expect(body.length).toBeGreaterThan(32_000);
  const editedAt = "2026-09-27T21:16:40Z";
  const stored = message(id, body, {
    author: ARCHITECT,
    created_at: "2026-09-27T21:17:00Z",
    edited_at: editedAt,
    issue_key: "CORE-1",
  });
  const view = renderLiveView({
    agentState: {},
    messages: [{ message: stored, replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [],
  });
  await screen.findByTestId("agent-message-other");
  const before = assistantFrame(1, at + 100, "A tool's result before the card");
  const card = deliveredCard(2, at + 600, id, {
    cardId: true,
    notes: [`body_note: edited ${editedAt}`],
    sender: "Architect · CORE-1",
    words: body,
  });
  const reply = assistantFrame(3, at + 700, "The answer to the card");
  view.frame(before);
  view.frame(card);
  view.frame(reply);
  await screen.findByText("The answer to the card");
  await waitFor(() =>
    expect(drawnTurns()).toEqual([before.message.id, `dispatch:${id}`, reply.message.id])
  );
  const [row, ...others] = screen.getAllByTestId("agent-message-other");
  expect(others).toEqual([]);
  expect(row?.textContent).toContain("Second part.");
  expect(row?.textContent).toContain("edited");
  expect(screen.queryByTestId("agent-message-event")).toBeNull();
});

test("a card in other words that arrives while a Send is out is drawn as its own row, not in the Send's", async () => {
  const { held } = holdSends();
  const at = Date.parse("2026-09-27T21:16:16Z");
  const body = "try the other branch";
  const words = "The architect's own words, about another change.";
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, "Last turn before sending")],
  });
  const input = await modeSettled("steer");
  await screen.findByText("Last turn before sending");
  const user = userEvent.setup();
  await type(user, input, body);
  await user.keyboard("{Enter}");
  const row = await screen.findByTestId("agent-send-held");
  await waitFor(() => expect(held).toHaveLength(1));

  view.frame(
    deliveredCard(2, at + 300, "architect-message", {
      cardId: true,
      sender: "Architect · CORE-1",
      words,
    })
  );
  const event = await screen.findByTestId("agent-message-event");
  expect(within(event).getByTestId("agent-event-body").textContent).toBe(words);
  expect(row).not.toContainElement(event);
  expect(within(row).queryByText(words)).toBeNull();

  view.frame(deliveredCard(3, at + 400, "the-send", { cardId: true, sender: "sami", words: body }));
  view.frame(assistantFrame(4, at + 500, "The answer to the Send"));
  await screen.findByText("The answer to the Send");
  expect(screen.getAllByTestId("agent-message-event")).toEqual([event]);
  expect(screen.getAllByText(body)).toEqual([within(row).getByText(body)]);
});

test("a take evicted before reload keeps its observed position without press slots, even with a different Dispatch clock", async () => {
  const { held } = holdSends();
  const at = Date.parse("2026-09-27T21:15:00Z");
  const body = "Taken before replay eviction";
  const id = "evicted-take";
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, "Older turn")],
  });
  const input = await modeSettled("steer");
  const user = userEvent.setup();
  await type(user, input, body);
  await user.keyboard("{Enter}");
  const row = await screen.findByTestId("agent-send-held");
  await waitFor(() => expect(held).toHaveLength(1));
  const stored = message(id, body);
  await act(async () => held[0]?.resolve(stored));
  await view.storeThread([{ message: stored, replies: [] }]);
  view.frame(userFrame(2, at + 1_000, body, id));
  view.frame(assistantFrame(3, at + 2_000, "The first reply"));
  await screen.findByText("The first reply");
  view.frame({ kind: "conversation-cleared", seq: 4, v: 1 });
  const later = assistantFrame(5, at + 3_000, "Later than the evicted take");
  view.frame(later);
  await screen.findByText("Later than the evicted take");
  expect(drawnTurns()).toEqual([`dispatch:${id}`, later.message.id]);
  expect(screen.getByText(body).closest("[data-message-id]")).toBe(row);
  const saved = window.sessionStorage.getItem(`dispatch.agents.takes:sami:${SESSION}`) ?? "";
  expect(saved).toContain(id);
  expect(saved).not.toContain(body);
  const live = drawnTurns();
  cleanup();
  liveSocketFor(view).close();
  renderPage(newClient(), SESSION);
  const socket = sockets.latest();
  act(() => socket.open());
  answer(socket, [later]);
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  const next = assistantFrame(6, at + 4_000, "Every later row stays below");
  act(() =>
    socket.receive({ type: "agent", sub: agentSubscription(socket), event: "frame", data: next })
  );
  await screen.findByText("Every later row stays below");
  expect(drawnTurns()).toEqual([...live, next.message.id]);
  expect(screen.queryByTestId("agent-send-held")).toBeNull();
});

test("a never-taken accepted Send stays last live inside its accept window and reloads at its stored time, with no take evidence", async () => {
  const id = "never-taken";
  const body = "Accepted but never entered the conversation";
  const { at, view } = await waitingSteerSend(id, body);
  const read = withdrawnRead(id, body);
  const [attempt] = read.message.deliveries ?? [];
  if (attempt === undefined) throw new Error("Expected the accepted attempt");
  const { withdrawn_at: _withdrawn, ...accepted } = attempt;
  await view.storeThread([{ message: { ...read.message, deliveries: [accepted] }, replies: [] }]);
  const later = userFrame(3, at + 560, "The conversation continued without that Send");
  view.frame(later);
  await screen.findByText("The conversation continued without that Send");
  expect(drawnTurns().at(-1)).toBe(`dispatch:${id}`);
  expect(window.sessionStorage.getItem(`dispatch.agents.takes:sami:${SESSION}`)).toBeNull();
  cleanup();
  liveSocketFor(view).close();
  renderPage(newClient(), SESSION);
  const socket = sockets.latest();
  act(() => socket.open());
  answer(socket, [later]);
  await screen.findByText("The conversation continued without that Send");
  await waitFor(() => expect(drawnTurns()).toEqual([`dispatch:${id}`, later.message.id]));
  expect(window.sessionStorage.getItem(`dispatch.agents.takes:sami:${SESSION}`)).toBeNull();
});

test.each(["already held", "restored after mount"] as const)(
  "a refused Send %s stays after the initial replay",
  async (origin) => {
    const refused = new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" });
    answerDirectPosts().mockRejectedValue(refused);
    const stored = "Already in the stored conversation";
    const history = [{ message: message("stored-before-replay", stored), replies: [] }];
    mockDispatch({
      agentState: {},
      agents: [agent],
      messages: () => history,
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    });
    const before = newClient();
    before.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "sami" });
    const store = heldSends(before);
    const sendKey = newSendKey();
    const mutationKey = ["agent-composer", SESSION, sendKey];
    store.send(mutationKey, {
      ...agentSend,
      owner: { kind: "session", sessionId: SESSION },
      sendKey,
    });
    await waitFor(() => expect(store.get(mutationKey)?.status).toBe("refused"));

    const client = origin === "already held" ? before : newClient();
    client.setQueryData(["agents", SESSION, "comments"], history.map(agentRow));
    renderPage(client, SESSION);
    if (origin === "restored after mount") {
      await screen.findByText(stored);
      expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument();
      act(() => writesOf(client).resume("sami"));
    }
    const row = await screen.findByTestId("agent-send-held");
    expect(within(row).getByRole("button", { name: "Retry" })).toBeInTheDocument();
    expect(
      screen.getByText(stored).compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();

    const socket = sockets.latest();
    act(() => socket.open());
    answer(socket, []);
    const at = Date.parse("2026-09-27T21:17:00Z");
    answer(socket, [userFrame(1, at, "Last turn in the replay")]);
    const replayed = await screen.findByText("Last turn in the replay");
    expect(screen.getByTestId("agent-send-held")).toBe(row);
    expect(replayed.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    act(() =>
      socket.receive({
        data: userFrame(2, at + 1, "New turn after replay"),
        event: "frame",
        sub: agentSubscription(socket),
        type: "agent",
      })
    );
    const next = await screen.findByText("New turn after replay");
    expect(row.compareDocumentPosition(next) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    act(() => void heldSends(client).discard(mutationKey));
  }
);

test.each([
  [
    "a press before the first stored read",
    "cold",
    ["replay", "press", "post", "read", "echo", "streamed answer", "read Send"],
  ],
  [
    "a press before the first replay",
    "cached",
    ["responding", "press", "post", "replay with answer", "read Send"],
  ],
  [
    "a late replay after Not answering and the first stored read",
    "cached",
    ["not answering", "read", "press", "post", "replay with answer", "read Send"],
  ],
  [
    "a final Unavailable without replay",
    "cold",
    ["press", "unavailable", "read", "post", "read Send and answer"],
  ],
  [
    "a responder with no replay and a later streamed answer",
    "cold",
    [
      "responding",
      "read",
      "live history",
      "press",
      "post",
      "echo",
      "streamed answer",
      "finish older turn",
      "read Send",
    ],
  ],
  [
    "a new turn between POST and echo for a responder with no replay",
    "cold",
    [
      "responding",
      "read",
      "early live history",
      "press",
      "post",
      "MID",
      "echo",
      "streamed answer",
      "read Send",
    ],
  ],
  [
    "a new turn between POST and echo before the first stored read",
    "cold",
    [
      "responding",
      "early live history",
      "press",
      "post",
      "MID",
      "read",
      "echo",
      "streamed answer",
      "read Send",
    ],
  ],
  [
    "a binding read with a stored answer and an older streamed turn already drawn",
    "cold",
    ["responding", "read", "live history", "press", "post", "read Send and answer"],
  ],
  [
    "a failed first stored read and a later streamed answer",
    "cold",
    ["live history", "press", "read fails", "post", "echo", "streamed answer", "read Send"],
  ],
  [
    "a lost POST answer with a tagged turn before the read",
    "cold",
    ["read", "press", "lost POST", "replay with answer", "read Send"],
  ],
  [
    "a Send held at mount with the read before replay",
    "held",
    ["read Send", "replay with answer", "post"],
  ],
  [
    "a Send held at mount with replay before the read",
    "held",
    ["replay with answer", "read Send", "post"],
  ],
  [
    "an echo before the streamed answer",
    "cold",
    ["replay", "press", "post", "echo", "streamed answer", "read Send"],
  ],
  [
    "a streamed answer before the echo",
    "cold",
    ["responding", "read", "live history", "press", "post", "streamed answer", "echo", "read Send"],
  ],
  [
    "an incremental answer received with the first replay",
    "cached",
    ["press", "post", "replay then frame", "echo", "read Send"],
  ],
  [
    "a held Send and its same-millisecond stored answer without replay",
    "held",
    ["responding", "read Send and answer", "post"],
  ],
  [
    "a held Send and a delayed stored answer while Not answering",
    "held",
    ["not answering", "read", "post", "read Send and answer"],
  ],
] as const)("Send placement keeps its row in order: %s", async (_, origin, steps) => {
  const { createAgentMessage, held } = holdSends();
  const firstRead = Promise.withResolvers<AgentConversationRead[]>();
  let thread: AgentConversationRead[] | Promise<AgentConversationRead[]> = firstRead.promise;
  let readPending = true;
  const messagesKey = ["agents", SESSION, "comments"];
  const storedOlder = "Older stored turn";
  const delayedOlder = "Another older turn from the delayed read";
  const streamedOlder = "Older streamed turn";
  const middle = "New turn between POST and echo";
  const body = origin === "held" ? agentSend.draft.body : "Send while history loads";
  const reply = "The answer to this Send";
  const older = [{ message: message("before-send", storedOlder), replies: [] }];
  const delayedHistory = {
    message: message("arrived-late", delayedOlder, { created_at: "2026-09-27T21:16:20Z" }),
    replies: [],
  };
  const sent = message("placement-send", body, { created_at: "2026-09-27T21:17:00.000001Z" });
  const storedAnswer = sessionReply(sent.id, reply);
  const host = Date.parse("2026-09-27T21:18:00Z");
  const olderFrame = userFrame(1, Date.parse("2026-09-27T21:16:16Z"), streamedOlder);
  const olderLiveFrame = (seq: number, streaming: boolean) => {
    const turn = assistantFrame(seq, host - 2, streamedOlder, undefined, streaming);
    return { ...turn, message: { ...turn.message, id: "older-live-turn" } };
  };
  const middleFrame = userFrame(2, host - 1, middle);
  const echo = userFrame(3, host, body, sent.id);
  const streamedAnswer = assistantFrame(4, host + 1, reply);
  mockDispatch({
    agentState: {},
    agents: [agent],
    messages: () => thread,
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const client = newClient();
  if (origin === "cached") client.setQueryData(messagesKey, older.map(agentRow));
  if (origin === "held") {
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "sami" });
    const sendKey = newSendKey();
    heldSends(client).send(["agent-composer", SESSION, sendKey], {
      ...agentSend,
      owner: { kind: "session", sessionId: SESSION },
      sendKey,
    });
  }
  renderPage(client, SESSION);
  const socket = sockets.latest();
  act(() => socket.open());
  const sub = agentSubscription(socket);
  const frame = (data: AgentStreamFrame) =>
    act(() => socket.receive({ data, event: "frame", sub, type: "agent" }));

  async function read(next: AgentConversationRead[]) {
    thread = next;
    await act(async () => {
      if (readPending) {
        firstRead.resolve(next);
        readPending = false;
      } else {
        await client.invalidateQueries({ queryKey: messagesKey });
      }
    });
  }

  async function captureSend() {
    const row = await screen.findByTestId("agent-send-held");
    return { row, text: within(row).getByText(body) };
  }

  let captured = origin === "held" ? await captureSend() : undefined;
  const visibleOlder = new Set(origin === "cached" ? [storedOlder] : []);
  let visibleAnswer = false;
  let answerAbove = false;
  let echoed = false;
  let visibleMiddle = false;
  for (const step of steps) {
    switch (step) {
      case "press":
        await modeSettled("steer");
        await sendFromLiveView(userEvent.setup(), body);
        captured = await captureSend();
        break;
      case "responding":
      case "not answering":
        answer(socket, [], SESSION, step === "responding");
        expect(connectionStatus()).toEqual([step === "responding" ? "Live" : "Not answering"]);
        break;
      case "unavailable":
        act(() => socket.receive(errorFrame(sub, "OAUTH_SCOPE_REQUIRED", "person scope required")));
        await screen.findByTestId("agent-stream-unavailable");
        break;
      case "early live history":
      case "live history":
      case "replay":
      case "replay with answer":
      case "replay then frame":
        if (step === "live history") {
          frame(olderLiveFrame(1, true));
        } else if (step === "early live history") {
          frame(olderFrame);
        } else if (step === "replay") {
          answer(socket, [olderFrame]);
        } else if (step === "replay with answer") {
          answer(socket, [olderFrame, echo, streamedAnswer]);
        } else {
          act(() => {
            answer(socket, [olderFrame]);
            frame(streamedAnswer);
          });
        }
        await screen.findByText(streamedOlder);
        visibleOlder.add(streamedOlder);
        if (step === "replay with answer" || step === "replay then frame") visibleAnswer = true;
        if (step === "replay with answer") echoed = true;
        if (step === "replay then frame") answerAbove = !echoed;
        if (step === "replay with answer" && steps.some((event) => event === "lost POST")) {
          expect(captured?.row).not.toHaveAttribute("data-dispatch-turn");
        }
        break;
      case "finish older turn":
        frame(olderLiveFrame(5, false));
        break;
      case "MID":
        frame(middleFrame);
        visibleMiddle = true;
        break;
      case "echo":
        frame(echo);
        echoed = true;
        answerAbove = false;
        break;
      case "streamed answer":
        frame(streamedAnswer);
        visibleAnswer = true;
        answerAbove = !echoed;
        break;
      case "read":
        await read(older);
        await screen.findByText(storedOlder);
        visibleOlder.add(storedOlder);
        break;
      case "read fails":
        await act(async () => {
          firstRead.reject(dropped());
          readPending = false;
        });
        await waitFor(() => expect(client.getQueryState(messagesKey)?.status).toBe("error"));
        break;
      case "read Send":
      case "read Send and answer": {
        await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(1));
        const [key] = sentKeys(createAgentMessage);
        if (key === undefined) throw new Error("Send did not reach Dispatch");
        await read([
          ...older,
          delayedHistory,
          {
            message: { ...sent, send_request_key: key },
            replies:
              step === "read Send and answer"
                ? [{ ...storedAnswer, created_at: "2026-09-27T21:17:00.000002Z" }]
                : [],
          },
        ]);
        await waitFor(() =>
          expect(captured?.row).toHaveAttribute("data-dispatch-turn", `dispatch:${sent.id}`)
        );
        await screen.findByText(storedOlder);
        await screen.findByText(delayedOlder);
        visibleOlder.add(storedOlder);
        visibleOlder.add(delayedOlder);
        if (step === "read Send and answer") {
          visibleAnswer = true;
          answerAbove = !echoed && steps.some((event) => event === "live history");
        }
        break;
      }
      case "post":
      case "lost POST":
        await waitFor(() => expect(held).toHaveLength(1));
        await act(async () => {
          if (step === "post") held[0]?.resolve(sent);
          else held[0]?.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "made" }));
        });
        await waitFor(() =>
          expect(captured?.row).toHaveAttribute("data-testid", "agent-message-user")
        );
        if (step === "lost POST") expect(captured?.row).not.toHaveAttribute("data-dispatch-turn");
        break;
    }

    if (captured === undefined) continue;
    const { row, text } = captured;
    expect(row.isConnected).toBe(true);
    expect(screen.getAllByText(body)).toEqual([text]);
    expect(within(row).getByText(body)).toBe(text);
    for (const olderTurn of visibleOlder) {
      expect(
        screen.getByText(olderTurn).compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
    }
    if (visibleMiddle) {
      const middleText = await screen.findByText(middle);
      expect(
        middleText.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
    }
    if (visibleAnswer) {
      const answerText = await screen.findByText(reply);
      const [upper, lower] = answerAbove ? [answerText, row] : [row, answerText];
      expect(upper.compareDocumentPosition(lower) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
  }
});

test("a reply that arrives before a queued Send's turn stays above it", async () => {
  const at = Date.now();
  const { held: answers } = holdSends();
  const first = "First queued Send";
  const second = "Second queued Send";
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, "Last turn before sending")],
  });
  const history = await screen.findByText("Last turn before sending");
  await modeSettled("steer");

  await onFakeClock(async () => {
    const user = userOnFakeClock();
    await sendFromLiveView(user, first);
    await sendFromLiveView(user, second);
    const firstText = screen.getByText(first);
    const secondText = screen.getByText(second);
    expect(
      history.compareDocumentPosition(firstText) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    await act(async () => {
      answers[0]?.resolve(message("queued-1", first, { created_at: new Date(at).toISOString() }));
    });
    await tick(0);

    view.frame(userFrame(2, at + 1, first, "queued-1"));
    view.frame(assistantFrame(3, at + 2, "The reply to the first Send"));
    await tick(0);
    const reply = screen.getByText("The reply to the first Send");
    expect(screen.getByText(first)).toBe(firstText);
    expect(
      firstText.compareDocumentPosition(secondText) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    expect(
      firstText.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    expect(
      reply.compareDocumentPosition(secondText) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();

    await act(async () => {
      answers[1]?.resolve(message("queued-2", second, { created_at: new Date(at).toISOString() }));
    });
    await tick(0);
    expect(screen.getByText(second)).toBe(secondText);
    expect(
      reply.compareDocumentPosition(secondText) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
  });
});

test.each(["before", "after"] as const)(
  "a Send with no POST answer binds on GET with the tagged frame %s the answer and caps temporary acknowledgements at 50",
  async (frameOrder) => {
    const committed = new ApiError(409, { code: "KEY_COMMITTED", error: "made" });
    const { promise, reject } = Promise.withResolvers<CommentWithTrees>();
    const post = answerDirectPosts()
      .mockImplementationOnce(() => promise)
      .mockImplementation(async (_session, { body }) => {
        if (body === "Unseen acknowledgement") throw committed;
        return storedPost(body, body);
      });
    const unread = { message: message("unread", "Older unread thread"), replies: [], unread: true };
    const view = renderLiveView({
      agentState: {},
      messages: [unread],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      responding: true,
    });
    await modeSettled("steer");
    const body = "Acknowledged before the read";
    await sendFromLiveView(userEvent.setup(), body);
    const original = screen.getByTestId("agent-send-held");
    const text = within(original).getByText(body);
    const frame = userFrame(1, Date.now(), body, "confirmed");
    if (frameOrder === "before") view.frame(frame);
    expect(screen.getByText(body)).toBe(text);
    await act(async () => {
      reject(committed);
    });
    await waitFor(() => expect(original).toHaveAttribute("data-testid", "agent-message-user"));
    expect(original).not.toHaveAttribute("data-dispatch-turn");
    if (frameOrder === "after") view.frame(frame);
    expect(screen.getByText(body)).toBe(text);
    const [key] = sentKeys(post);
    if (key === undefined) throw new Error("Send did not reach Dispatch");
    const read: AgentConversationRead = {
      message: { ...message("confirmed", body), send_request_key: key },
      replies: [],
    };
    await view.storeThread([unread, read]);
    await waitFor(() =>
      expect(original).toHaveAttribute("data-dispatch-turn", "dispatch:confirmed")
    );
    expect(screen.getAllByText(body)).toHaveLength(1);
    expect(screen.getByText(body)).toBe(text);

    const store = heldSends(view);
    await act(async () => {
      for (let index = 0; index < 52; index += 1) {
        const sendKey = newSendKey();
        store.send(["agent-composer", SESSION, sendKey], {
          ...agentSend,
          draft: {
            body: index === 0 ? "Unseen acknowledgement" : `Temporary Send ${index}`,
            replacement: "",
          },
          owner: { kind: "session", sessionId: SESSION },
          sendKey,
        });
      }
    });
    await waitFor(() => {
      expect(post).toHaveBeenCalledTimes(53);
      expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument();
    });
    expect(screen.getAllByTestId("agent-message-user")).toHaveLength(52);
    expect(screen.queryByText("Unseen acknowledgement")).not.toBeInTheDocument();
    expect(screen.queryByText("Temporary Send 1")).not.toBeInTheDocument();
    expect(screen.getByText("Temporary Send 2")).toBeInTheDocument();
    expect(screen.getByText("Temporary Send 51")).toBeInTheDocument();
    expect(screen.getByText("Older unread thread")).toBeInTheDocument();
  }
);

test.each(["posted", "acknowledged"] as const)(
  "a lost-answer Send keeps its tagged turn in one row when a later Send is %s before GET",
  async (laterAnswer) => {
    const { createAgentMessage, held } = holdSends();
    const read = Promise.withResolvers<AgentConversationRead[]>();
    const committed = new ApiError(409, { code: "KEY_COMMITTED", error: "made" });
    const first = message("first-send", "First Send with a lost answer");
    const second = message("second-send", "Second Send with a different body");
    const unrelated = "A tagged turn that matches neither Send";
    const view = renderLiveView({
      agentState: {},
      messages: read.promise,
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      responding: true,
    });
    const user = userEvent.setup();

    try {
      await modeSettled("steer");
      await sendFromLiveView(user, first.body);
      const original = await screen.findByTestId("agent-send-held");
      const originalText = within(original).getByText(first.body);
      const expectOneOriginal = () => {
        expect(screen.getByText(first.body)).toBe(originalText);
        expect(original).toContainElement(originalText);
      };

      await waitFor(() => expect(held).toHaveLength(1));
      await act(async () => {
        held[0]?.reject(committed);
      });
      await waitFor(() => expect(original).toHaveAttribute("data-testid", "agent-message-user"));

      await sendFromLiveView(user, second.body);
      const laterRow = await screen.findByTestId("agent-send-held");
      expect(within(laterRow).getByText(second.body)).toBeVisible();
      await waitFor(() => expect(held).toHaveLength(2));
      const at = Date.now();
      view.frame(userFrame(1, at, first.body, first.id));
      view.frame(userFrame(2, at + 1, unrelated, "unrelated"));
      expectOneOriginal();
      expect(screen.queryByText(unrelated)).not.toBeInTheDocument();

      await act(async () => {
        if (laterAnswer === "posted") held[1]?.resolve(second);
        else held[1]?.reject(committed);
      });
      await waitFor(() => expect(laterRow).toHaveAttribute("data-testid", "agent-message-user"));
      expectOneOriginal();
      expect(screen.getByText(unrelated)).toBeVisible();
      expect(original).not.toHaveAttribute("data-dispatch-turn");
      expect(view.getQueryState(["agents", SESSION, "comments"])?.fetchStatus).toBe("fetching");

      const [key] = sentKeys(createAgentMessage);
      if (key === undefined) throw new Error("First Send did not reach Dispatch");
      await act(async () => {
        read.resolve([{ message: { ...first, send_request_key: key }, replies: [] }]);
      });
      await waitFor(() =>
        expect(original).toHaveAttribute("data-dispatch-turn", `dispatch:${first.id}`)
      );
      expectOneOriginal();
    } finally {
      await act(async () => {
        read.resolve([]);
      });
    }
  }
);

test.each(["before", "after"] as const)(
  "a Send with no POST answer shows a shell refusal while GET is held, with the refusal %s acknowledgement",
  async (frameOrder) => {
    const { held } = holdSends();
    const read = Promise.withResolvers<AgentConversationRead[]>();
    const view = renderLiveView({
      agentState: {},
      messages: read.promise,
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      responding: true,
    });
    const command = "!printf hello";
    const refusal = "The command was not run: this session is shutting down.";

    try {
      await modeSettled("steer");
      await sendFromLiveView(userEvent.setup(), command);
      const row = await screen.findByTestId("agent-send-held");
      const frame = userFrame(1, Date.now(), `${command}\n\n${refusal}`, "confirmed-command");
      if (frameOrder === "before") {
        view.frame(frame);
        expect(screen.queryByText(refusal)).not.toBeInTheDocument();
      }

      await waitFor(() => expect(held).toHaveLength(1));
      await act(async () => {
        held[0]?.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "made" }));
      });
      await waitFor(() => expect(row).toHaveAttribute("data-testid", "agent-message-user"));
      if (frameOrder === "after") view.frame(frame);

      const reason = await screen.findByText(refusal);
      expect(reason).toBeVisible();
      expect(reason.closest('[data-testid="agent-message-user"]')).toHaveAttribute(
        "data-message-id",
        frame.message.id
      );
      expect(screen.getAllByTestId("agent-message-user")).toHaveLength(2);
      expect(within(row).getByText(command)).toBeVisible();
      expect(row).not.toHaveAttribute("data-dispatch-turn");
      expect(view.getQueryState(["agents", SESSION, "comments"])?.fetchStatus).toBe("fetching");
    } finally {
      await act(async () => {
        read.resolve([]);
      });
    }
  }
);

test("a message Dispatch refuses offers Retry under a new key, Discard, and holds nothing", async () => {
  const refused = new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" });
  const createAgentMessage = spyOn(api, "createDirectPost")
    .mockRejectedValueOnce(refused)
    .mockImplementationOnce(async (_session, input) => storedPost("sent", input.body))
    .mockRejectedValue(refused);
  spies.push(createAgentMessage);
  await renderSendingView();
  const user = userEvent.setup();

  await sendFromLiveView(user, "try the other branch");
  const error = await screen.findByTestId("agent-send-error");
  expect(error.textContent).toBe("Could not send: Dispatch refused it");
  await sendFromLiveView(user, "the next one");
  await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(2));
  expect(createAgentMessage.mock.calls[1]?.[1].body).toBe("the next one");

  const held = screen.getByTestId("agent-send-held");
  await user.click(within(held).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(3));
  const [first, , retried] = sentKeys(createAgentMessage);
  expect(retried).not.toBe(first);

  await screen.findByTestId("agent-send-error");
  await user.click(
    within(screen.getByTestId("agent-send-held")).getByRole("button", { name: "Discard" })
  );
  expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument();
  expect(sendButton()).toHaveAttribute("title", "Type a message first.");
  expect(createAgentMessage).toHaveBeenCalledTimes(3);
});

test("a refused Send that the person retries keeps its row through the Retry and storage", async () => {
  const refused = new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" });
  const createAgentMessage = spyOn(api, "createDirectPost")
    .mockRejectedValueOnce(refused)
    .mockImplementationOnce(async (_session, input) => storedPost("sent", input.body));
  spies.push(createAgentMessage);
  await renderSendingView();
  const user = userEvent.setup();

  await sendFromLiveView(user, "try the other branch");
  await screen.findByTestId("agent-send-error");
  const row = screen.getByTestId("agent-send-held");
  const text = within(row).getByText("try the other branch");
  await user.click(within(row).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument());

  expect(row.isConnected).toBe(true);
  expect(row).toHaveAttribute("data-testid", "agent-message-user");
  expect(screen.getByText("try the other branch")).toBe(text);
});

test("Stop trying ends a late live view send, and its Retry goes under the same key", async () => {
  const createAgentMessage = spyOn(api, "createDirectPost").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
  );
  spies.push(createAgentMessage);
  await renderSendingView();

  await onFakeClock(async () => {
    const user = userOnFakeClock();
    await sendFromLiveView(user, "try the other branch");
    for (const wait of [1_000, 2_000, 4_000, 8_000]) await jump(wait);
    expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
    await jump(15_000);
    expect(createAgentMessage).toHaveBeenCalledTimes(5);

    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await tick(0);
    expect(screen.getByTestId("agent-send-error").textContent).toBe(new SendStoppedError().message);
    await jump(30 * 60_000);
    expect(createAgentMessage).toHaveBeenCalledTimes(5);

    createAgentMessage.mockResolvedValueOnce(storedPost("sent", "try the other branch"));
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(0);
  });
  expect(createAgentMessage).toHaveBeenCalledTimes(6);
  expect(new Set(sentKeys(createAgentMessage)).size).toBe(1);
  expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument();
});

test("the live view says a session advertising no delivery mode takes no messages", async () => {
  renderLiveView({
    agentState: {},
    capabilities: [],
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });

  expect((await screen.findByTestId("agent-takes-no-messages")).textContent).toBe(
    "This session advertises no delivery mode, so a message sent here records a failed attempt. A session advertises none while its plugin cannot reach its conversation."
  );

  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  renderLiveView({
    agentState: {},
    capabilities: ["future-capability"],
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });

  expect((await screen.findByTestId("agent-takes-no-messages")).textContent).toBe(
    "This session advertises no delivery mode, so a message sent here records a failed attempt. None of the capabilities it lists is a delivery mode this Dispatch knows."
  );
  await modeSettled("aside");

  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  renderLiveView({
    agentState: {},
    capabilities: ["aside"],
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  await screen.findByRole("combobox", { name: "Delivery mode" });
  expect(screen.queryByTestId("agent-takes-no-messages")).not.toBeInTheDocument();

  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  const recorded = renderLiveView({
    agentState: {},
    agents: [{ ...agent, capabilities: [], from_record: true }],
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  await statesRead(recorded);
  await modeSettled("steer");
  expect(screen.queryByTestId("agent-takes-no-messages")).not.toBeInTheDocument();
});

test("the live view says how many messages the session holds and why, until it holds none", async () => {
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  await screen.findByTestId("agent-footer-machine");
  const line = () => screen.queryByTestId("agent-holds-messages")?.textContent;
  expect(line()).toBeUndefined();

  const reads = [
    [1, "record_unsaved", "1 message held: the session's record cannot be saved"],
    [3, "record_unsaved", "3 messages held: the session's record cannot be saved"],
    [3, "a_later_reason" as never, "3 messages held"],
  ] as const;
  for (const [count, reason, words] of reads) {
    await nextRegistryRead(view, [{ ...agent, held_messages: { count, reason } }]);
    await waitFor(() => expect(line()).toBe(words));
  }
  expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

  await nextRegistryRead(view, [agent]);
  await waitFor(() => expect(line()).toBeUndefined());
});

test("the live view says the session may have ended only from a current agent list", async () => {
  const putAgentState = () => spyOn(api, "putAgentState").mockResolvedValue({ unread_replies: 0 });
  renderLiveView({
    agentState: {},
    agents: new ApiError(503, { code: "ENVOY_REFILLING", error: AGENT_LIST_REFILLING }),
    messages: [],
    putAgentState: putAgentState(),
  });
  expect((await screen.findByTestId("agent-list-refilling")).textContent).toBe(
    AGENT_LIST_REFILLING
  );
  expect(screen.queryByText(/may have ended/)).not.toBeInTheDocument();
  expect(await modesOffered()).toEqual(["Send", "Aside", "BTW"]);

  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  renderLiveView({
    agentState: {},
    agents: new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "Envoy listener unreachable" }),
    messages: [],
    putAgentState: putAgentState(),
  });
  await screen.findByTestId("agent-list-unreachable");
  expect(screen.queryByTestId("agent-list-refilling")).not.toBeInTheDocument();
  expect(screen.queryByText(/may have ended/)).not.toBeInTheDocument();
  expect(await modesOffered()).toEqual(["Send", "Aside", "BTW"]);

  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  renderLiveView({ agentState: {}, agents: [], messages: [], putAgentState: putAgentState() });
  expect((await screen.findByTestId("agent-not-listed")).textContent).toBe(
    "Not in the live session list — it may have ended."
  );
  expect(screen.queryByTestId("agent-list-refilling")).not.toBeInTheDocument();
});

function assistantFrame(seq: number, at: number, text: string, model?: string, streaming = false) {
  return {
    kind: "message",
    message: {
      at,
      id: `a${at}`,
      parts: [{ text, type: "text" }],
      role: "assistant",
      streaming,
      ...(model === undefined ? {} : { model }),
    },
    seq,
    v: 1,
  } as const satisfies AgentStreamFrame;
}

test("draft Dispatch references stay inert until the assistant turn settles", async () => {
  const askId = "41000000-0000-4000-8000-000000000001";
  const askAddress = "dispatch://CORE-1/ask/";
  const prefix = `${askAddress}${askId.slice(0, 8)}`;
  const getAsk = mockAskReads([issueAsk({ id: askId })]);
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: askId, kind: "ask", ref: `${askAddress}${askId}` }),
  });
  spies.push(getAsk, getReferences);
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
  });
  const at = Date.parse("2026-09-27T21:16:16Z");
  const send = (seq: number, id: string, streaming: boolean): void => {
    const address = `${askAddress}${id}`;
    const frame = assistantFrame(
      seq,
      at,
      `**Review** the [guide](https://example.com/guide).\n\n${address}`,
      undefined,
      streaming
    );
    view.frame({
      ...frame,
      message: {
        ...frame.message,
        parts: [
          { text: `See [*the question*](${address}) and ${prefix}`, type: "reasoning" },
          ...frame.message.parts,
        ],
      },
    });
  };

  try {
    await screen.findByTestId("agent-footer-machine");
    send(1, "41", true);
    const turn = within(await screen.findByTestId("agent-message-assistant"));
    expect(turn.getByTestId("agent-message-running")).toBeInTheDocument();
    const toggle = turn.getByTestId("agent-reasoning-toggle");
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(turn.getByText("Review", { selector: "strong" })).toBeVisible();
    expect(await turn.findByText("the question", { selector: "em" })).toBeVisible();
    expect(turn.getByText(`${askAddress}41`)).toBeVisible();
    const guide = turn.getByRole("link", { name: "guide" });
    expect(guide).toHaveAttribute("href", "https://example.com/guide");
    expect(turn.getAllByRole("link")).toEqual([guide]);
    expect(getAsk).not.toHaveBeenCalled();
    expect(getReferences).not.toHaveBeenCalled();

    send(2, askId, false);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    const href = `/issues/CORE-1/asks/${askId}`;
    await waitFor(() => {
      expect(turn.queryByTestId("agent-message-running")).not.toBeInTheDocument();
      expect(turn.getByRole("link", { name: "the question" })).toHaveAttribute("href", href);
      const links = turn.getAllByRole("link");
      expect(links.filter((link) => link.getAttribute("href") === href)).toHaveLength(3);
      expect(getAsk).toHaveBeenCalledWith(askId);
    });
    expect(getReferences).toHaveBeenCalledWith(prefix, { view: "node" });
    expect(getAsk).not.toHaveBeenCalledWith("41");
  } finally {
    cleanup();
  }
});

type MessageFrame = Extract<AgentStreamFrame, { kind: "message" }>;

interface ReasoningTurn {
  readonly done: MessageFrame;
  readonly thought: string;
  readonly later: MessageFrame;
  readonly laterWords: string;
  readonly streaming?: MessageFrame;
}

function turnFrame(
  seq: number,
  id: string,
  at: number,
  parts: AgentStreamPart[],
  streaming = false
): MessageFrame {
  return { kind: "message", message: { at, id, parts, role: "assistant", streaming }, seq, v: 1 };
}

const PI_AT = Date.parse("2026-12-16T10:00:00Z");
const PI_THOUGHT = "The migration only adds a column, so readers of the old schema still work.";
const PI_REASONING = {
  done: turnFrame(2, `a${PI_AT}`, PI_AT, [
    { text: PI_THOUGHT, type: "reasoning" },
    { text: "The migration is safe to run.", type: "text" },
  ]),
  later: assistantFrame(3, PI_AT + 5_000, "It ran cleanly."),
  laterWords: "It ran cleanly.",
  streaming: turnFrame(
    1,
    `a${PI_AT}`,
    PI_AT,
    [{ text: "The migration only adds a column", type: "reasoning" }],
    true
  ),
  thought: PI_THOUGHT,
} satisfies ReasoningTurn;

const CLAUDE_TURN = "a:5d0f6a51-2b7e-4d0e-9a3c-1f2e3d4c5b6a";
const CLAUDE_AT = Date.parse("2026-12-16T11:00:00Z");
const CLAUDE_THOUGHT = "Both files are read, and 391 = 17 × 23, so 391 is not prime.";
const CLAUDE_REASONING = {
  done: turnFrame(2, `${CLAUDE_TURN}:0`, CLAUDE_AT, [
    { text: CLAUDE_THOUGHT, type: "reasoning" },
    { text: "No, 391 is not prime.", type: "text" },
  ]),
  later: turnFrame(3, `${CLAUDE_TURN}:1`, CLAUDE_AT + 5_000, [
    { text: "Both reads are done.", type: "text" },
  ]),
  laterWords: "Both reads are done.",
  streaming: turnFrame(
    1,
    `${CLAUDE_TURN}:0`,
    CLAUDE_AT,
    [{ text: "Both files are read, and 391", type: "reasoning" }],
    true
  ),
  thought: CLAUDE_THOUGHT,
} satisfies ReasoningTurn;

const CODEX_FRAMES: readonly AgentStreamFrame[] = JSON.parse(
  readFileSync(
    new URL(
      "../../../../../claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json",
      import.meta.url
    ),
    "utf8"
  )
);

function codexMessage(id: string): MessageFrame {
  const frame = CODEX_FRAMES.find((each) => each.kind === "message" && each.message.id === id);
  if (frame?.kind !== "message") throw new Error(`the Codex frames hold no message ${id}`);
  return frame;
}

const CODEX_DONE = codexMessage("reasoning-summary");
const CODEX_LATER = codexMessage("final");
const CODEX_REASONING: ReasoningTurn = {
  done: CODEX_DONE,
  later: CODEX_LATER,
  laterWords: CODEX_LATER.message.parts
    .flatMap((part) => (part.type === "text" ? [part.text] : []))
    .join("\n"),
  thought: CODEX_DONE.message.parts
    .flatMap((part) => (part.type === "reasoning" ? [part.text] : []))
    .join("\n"),
};

const RUNTIMES = [
  ["Oh My Pi", PI_REASONING],
  ["Claude Code", CLAUDE_REASONING],
  ["Codex", CODEX_REASONING],
] as const;

function answeringView(replay?: AgentStreamFrame[]): QueryClient & LiveView {
  return renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    ...(replay === undefined ? { responding: true } : { replay }),
  });
}

async function drawnReasoning(): Promise<{ part: HTMLElement; toggle: HTMLElement }> {
  const part = await screen.findByTestId("agent-reasoning");
  return { part, toggle: within(part).getByTestId("agent-reasoning-toggle") };
}

async function drawFinished(
  where: "live" | "after a reload" | "in a page of earlier turns",
  { done, later, laterWords }: ReasoningTurn
): Promise<void> {
  if (where === "live") {
    answeringView().frame(done);
    return;
  }
  if (where === "after a reload") {
    const view = answeringView();
    view.frame(done);
    view.frame(later);
    await screen.findByText(laterWords);
    cleanup();
    liveSocketFor(view).close();
    renderPage(newClient(), SESSION);
    const socket = sockets.latest();
    act(() => socket.open());
    answer(socket, [done, later]);
    return;
  }
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [done],
    kind: "history",
    session_id: SESSION,
    v: 1,
  });
  spies.push(read);
  answeringView();
  const socket = sockets.latest();
  const earlier = `before ${later.message.id}`;
  act(() =>
    socket.receive({
      type: "agent",
      sub: agentSubscription(socket),
      event: "replay",
      data: { earlier, frames: [later], session_id: SESSION, v: 1 },
    })
  );
  await screen.findByText(laterWords);
  expect(screen.queryByTestId("agent-reasoning")).toBeNull();
  await userEvent.setup().click(await screen.findByRole("button", { name: "Load earlier turns" }));
  expect(read.mock.calls.map((call) => call[1])).toEqual([earlier]);
}

test.each(
  RUNTIMES.flatMap(([runtime, turn]) =>
    (["live", "after a reload", "in a page of earlier turns"] as const).map(
      (where) => [runtime, where, turn] as const
    )
  )
)("%s's finished reasoning is open with no press %s", async (_runtime, where, turn) => {
  await drawFinished(where, turn);
  const { part, toggle } = await drawnReasoning();
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(toggle.textContent).toBe("Reasoning");
  expect(await within(part).findByText(turn.thought)).toBeVisible();
});

test.each([
  ["Oh My Pi", PI_REASONING],
  ["Claude Code", CLAUDE_REASONING],
] as const)(
  "%s's reasoning the view watched stream stays open once its stream ends",
  async (_runtime, { done, streaming, thought }) => {
    const view = answeringView();
    view.frame(streaming);
    const { part, toggle } = await drawnReasoning();
    expect(toggle.textContent).toBe("Thinking…");
    expect(toggle).toHaveAttribute("aria-expanded", "true");

    view.frame(done);
    await waitFor(() => expect(toggle.textContent).toMatch(/^Thought for \d+ s$/));
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(await within(part).findByText(thought)).toBeVisible();
  }
);

test.each(RUNTIMES)(
  "a later frame and a reconnect's replay leave %s's reasoning open",
  async (_runtime, { done, later, laterWords, thought }) => {
    const view = answeringView([done]);
    const before = await drawnReasoning();
    expect(before.toggle).toHaveAttribute("aria-expanded", "true");

    view.frame(later);
    await screen.findByText(laterWords);
    expect(before.toggle).toHaveAttribute("aria-expanded", "true");

    await replayAfterDrop([done, later]);
    const after = await drawnReasoning();
    expect(after.toggle).toHaveAttribute("aria-expanded", "true");
    expect(await within(after.part).findByText(thought)).toBeVisible();
  }
);

test.each(RUNTIMES)(
  "a press folds %s's reasoning, which stays folded through a later frame, a reconnect's replay and a page of earlier turns, and another press opens it",
  async (_runtime, { done, later, laterWords, thought }) => {
    const earlierTurn: AgentStreamFrame = {
      kind: "message",
      message: {
        at: done.message.at - 60_000,
        id: "u-earlier",
        parts: [{ text: "Start with the migration.", type: "text" }],
        role: "user",
        streaming: false,
      },
      seq: 1,
      v: 1,
    };
    const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
      frames: [earlierTurn],
      kind: "history",
      session_id: SESSION,
      v: 1,
    });
    spies.push(read);
    const view = answeringView();
    const earlier = `before ${done.message.id}`;
    const socket = sockets.latest();
    act(() =>
      socket.receive({
        type: "agent",
        sub: agentSubscription(socket),
        event: "replay",
        data: { earlier, frames: [done], session_id: SESSION, v: 1 },
      })
    );
    const folded = async (when: string) => {
      const { part, toggle } = await drawnReasoning();
      expect(toggle, when).toHaveAttribute("aria-expanded", "false");
      expect(within(part).queryByText(thought), when).toBeNull();
    };
    const { part, toggle } = await drawnReasoning();
    await within(part).findByText(thought);
    const user = userEvent.setup();

    await user.click(toggle);
    await folded("after the press");

    view.frame(later);
    await screen.findByText(laterWords);
    await folded("after a later frame");

    await replayAfterDrop([done, later], earlier);
    await screen.findByText(laterWords);
    await folded("after a reconnect's replay");

    await user.click(await screen.findByRole("button", { name: "Load earlier turns" }));
    await screen.findByText("Start with the migration.");
    expect(read.mock.calls.map((call) => call[1])).toEqual([earlier]);
    await folded("after a page of earlier turns");

    await user.click((await drawnReasoning()).toggle);
    const opened = await drawnReasoning();
    expect(opened.toggle).toHaveAttribute("aria-expanded", "true");
    expect(await within(opened.part).findByText(thought)).toBeVisible();
  }
);

test("the live view shows the session's model next to its title and on the turn that produced it", async () => {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      assistantFrame(
        1,
        Date.parse("2026-09-27T21:16:16Z"),
        "Switching to it now.",
        "anthropic/claude-opus-5"
      ),
    ],
  });

  const header = await screen.findByTestId("agent-session-model");
  expect(header.textContent).toBe("anthropic/claude-opus-5");
  const thread = await screen.findByTestId("agent-thread");
  const turnModel = await within(thread).findByTestId("agent-message-model");
  expect(turnModel.textContent).toBe("anthropic/claude-opus-5");
});

test("the live view shows nothing for a session whose client reports no model", async () => {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Switching to it now.")],
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Switching to it now.");
  expect(screen.queryByTestId("agent-session-model")).not.toBeInTheDocument();
  expect(within(thread).queryByTestId("agent-message-model")).not.toBeInTheDocument();
});

test("the live view connects, goes live on the session's answer, and reconnects with the socket", async () => {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  expect(connectionStatus()).toEqual(["Connecting to the session"]);

  const first = sockets.latest();
  act(() => first.open());
  expect(first.subscribed("agent").view).toEqual({ kind: "agent", session_id: SESSION });
  expect(connectionStatus()).toEqual(["Connecting to the session"]);
  answer(first, [assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Before the restart.")]);
  await within(screen.getByTestId("agent-thread")).findByText("Before the restart.");
  expect(connectionStatus()).toEqual(["Live"]);

  act(() => first.restart());
  expect(connectionStatus()).toEqual(["Reconnecting"]);
  await waitFor(() => expect(sockets.latest()).not.toBe(first));
  const second = sockets.latest();
  act(() => second.open());
  expect(connectionStatus()).toEqual(["Live"]);
  expect(agentSubscription(second)).toBe(agentSubscription(first));
});

test("a rotation keeps older turns while the replay adds new turns", async () => {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Before the rotation.")],
  });
  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Before the rotation.");
  expect(connectionStatus()).toEqual(["Live"]);

  const first = sockets.latest();
  act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
  expect(sockets.sockets).toHaveLength(2);
  expect(connectionStatus()).toEqual(["Live"]);
  const second = sockets.latest();
  act(() => second.open());
  expect(agentSubscription(second)).toBe(agentSubscription(first));
  expect(connectionStatus()).toEqual(["Live"]);

  answer(second, [assistantFrame(2, Date.parse("2026-09-27T21:17:16Z"), "After the rotation.")]);
  await within(thread).findByText("After the rotation.");
  expect(within(thread).getByText("Before the rotation.")).toBeInTheDocument();
  expect(connectionStatus()).toEqual(["Live"]);
});

test("a gap shows before a streamed turn that borrowed its identically spelled stored key", async () => {
  const body = "Where is the dashboard?";
  const at = Date.parse("2026-09-27T21:16:16Z");
  const tagged = userFrame(3, at, body, "m1");
  const kept = "Before the rotation.";
  renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", body), replies: [] }],
    putAgentState: answerAgentStates(),
    replay: [userFrame(1, at - 2_000, kept)],
  });
  const thread = within(await screen.findByTestId("agent-thread"));
  const row = (await thread.findByText(body)).closest("[data-message-id]");
  expect(row).toHaveAttribute("data-message-id", "dispatch:m1");
  expect(thread.queryByTestId("agent-history-gap")).toBeNull();

  act(() => sockets.latest().drop(LIVE_SOCKET_MAX_AGE_CLOSE));
  const second = sockets.latest();
  act(() => {
    second.open();
    const sub = agentSubscription(second);
    second.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
    second.receive({
      type: "agent",
      sub,
      event: "replay",
      data: {
        frames: [{ ...tagged, message: { ...tagged.message, id: "dispatch:m1" } }],
        session_id: SESSION,
        v: 1,
      },
    });
  });

  const gap = await thread.findByTestId("agent-history-gap");
  expect(gap).toHaveTextContent("Some turns may be missing.");
  expect(gap.previousElementSibling).toBe(thread.getByText(kept).closest("[data-message-id]"));
  expect(gap.nextElementSibling).toBe(row);
});

async function replayAfterDrop(
  frames: readonly AgentStreamFrame[],
  earlier?: string,
  conversation?: string
): Promise<void> {
  act(() => sockets.latest().drop(LIVE_SOCKET_MAX_AGE_CLOSE));
  const socket = sockets.latest();
  await act(async () => {
    socket.open();
    const sub = agentSubscription(socket);
    socket.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
    socket.receive({
      type: "agent",
      sub,
      event: "replay",
      data: {
        ...(earlier === undefined ? {} : { earlier }),
        ...(conversation === undefined ? {} : { conversation: conversationFrame(conversation) }),
        frames,
        session_id: SESSION,
        v: 1,
      },
    });
  });
}

const GAP_AT = Date.parse("2026-09-27T21:16:16Z");
const GAP_CURSOR = `before:u${GAP_AT}`;
const BEFORE_GAP = "The last turn before the socket dropped.";
const AFTER_GAP = "A later turn the same replay carries.";
const GAP_COMMAND = "!cat missing.txt";
const GAP_OUTPUT = "cat: missing.txt: No such file or directory";
const GAP_SEND = "Deploy the dashboard.";

interface GapRowShape {
  readonly name: string;
  readonly messages: AgentConversationRead[];
  readonly replay: AgentStreamFrame[];
  readonly before?: (view: LiveView) => Promise<void>;
  readonly newer: AgentStreamFrame;
  readonly earlier: string | undefined;
  readonly row: { readonly text: string; readonly key: RegExp };
}

async function sendMade(body: string) {
  const post = answerDirectPosts().mockImplementation(async (_session, input) =>
    storedPost("sent", input.body)
  );
  await modeSettled("steer");
  await sendFromLiveView(userEvent.setup(), body);
  const row = screen.getByText(body).closest("[data-message-id]");
  await waitFor(() => expect(row).toHaveAttribute("data-dispatch-turn", "dispatch:sent"));
  return post;
}

const storedCommandShape = (earlier: string | undefined, name: string): GapRowShape => ({
  before: async () => {
    await screen.findByText(GAP_OUTPUT);
  },
  earlier,
  messages: [
    { message: message("cmd", GAP_COMMAND), replies: [sessionReply("cmd", SHELL_REPORT)] },
  ],
  name,
  newer: userFrame(3, GAP_AT, SHELL_REPORT, "cmd"),
  replay: [],
  row: { key: /^dispatch:cmd$/, text: GAP_COMMAND },
});

const GAP_ROW_SHAPES: GapRowShape[] = [
  {
    earlier: GAP_CURSOR,
    messages: [],
    name: "a turn typed at the session's terminal, in its own row",
    newer: userFrame(3, GAP_AT, "Typed at the terminal."),
    replay: [],
    row: { key: new RegExp(`^u${GAP_AT}$`), text: "Typed at the terminal." },
  },
  storedCommandShape(GAP_CURSOR, "a `!` report whose stored command already shows it"),
  storedCommandShape(undefined, "a `!` report its stored command shows, from an older plugin"),
  {
    before: async () => {
      const row = screen.getByText(GAP_COMMAND).closest("[data-message-id]");
      await waitFor(() => expect(row).toHaveAttribute("data-message-id", "dispatch:cmd"));
    },
    earlier: GAP_CURSOR,
    messages: [{ message: message("cmd", GAP_COMMAND), replies: [] }],
    name: "a second echo of one `!` command",
    newer: userFrame(3, GAP_AT, SHELL_REPORT, "cmd"),
    replay: [userFrame(2, GAP_AT - 1_000, SHELL_REPORT, "cmd")],
    row: { key: /^dispatch:cmd$/, text: GAP_COMMAND },
  },
  {
    before: async () => {
      answerDirectPosts().mockRejectedValue(
        new ApiError(409, { code: "KEY_COMMITTED", error: "made" })
      );
      await modeSettled("steer");
      await sendFromLiveView(userEvent.setup(), GAP_SEND);
      const row = screen.getByText(GAP_SEND).closest("[data-message-id]");
      await waitFor(() => expect(row).toHaveAttribute("data-testid", "agent-message-user"));
    },
    earlier: GAP_CURSOR,
    messages: [],
    name: "a turn a Send holds back until a read names its message",
    newer: userFrame(3, GAP_AT, GAP_SEND, "made"),
    replay: [],
    row: { key: /^send:/, text: GAP_SEND },
  },
  {
    before: async (view) => {
      await sendMade(GAP_SEND);
      view.frame(userFrame(2, GAP_AT - 1_000, GAP_SEND, "sent"));
    },
    earlier: GAP_CURSOR,
    messages: [],
    name: "a repeat of a turn a Send already took",
    newer: userFrame(3, GAP_AT, GAP_SEND, "sent"),
    replay: [],
    row: { key: /^send:/, text: GAP_SEND },
  },
  {
    before: async (view) => {
      const [key] = sentKeys(await sendMade(GAP_COMMAND));
      if (key === undefined) throw new Error("Send did not reach Dispatch");
      await view.storeThread([
        {
          message: { ...message("sent", GAP_COMMAND), send_request_key: key },
          replies: [sessionReply("sent", SHELL_REPORT)],
        },
      ]);
      await screen.findByText(GAP_OUTPUT);
      view.frame(userFrame(2, GAP_AT - 1_000, SHELL_REPORT, "sent"));
    },
    earlier: GAP_CURSOR,
    messages: [],
    name: "a repeat of a `!` report a Send already took",
    newer: userFrame(3, GAP_AT, SHELL_REPORT, "sent"),
    replay: [],
    row: { key: /^send:/, text: GAP_COMMAND },
  },
];

test.each(GAP_ROW_SHAPES)(
  "a gap's line is drawn just before the row that shows its newer turn: $name",
  async ({ before, earlier, messages, newer, replay, row }) => {
    spies.push(
      spyOn(api, "getAgentStreamHistory").mockReturnValue(new Promise<never>(() => undefined))
    );
    const view = renderLiveView({
      agentState: {},
      messages,
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: [assistantFrame(1, GAP_AT - 2_000, BEFORE_GAP), ...replay],
    });
    const thread = within(await screen.findByTestId("agent-thread"));
    await thread.findByText(BEFORE_GAP);
    await before?.(view);

    await replayAfterDrop([newer, assistantFrame(4, GAP_AT + 1_000, AFTER_GAP)], earlier);
    await thread.findByText(AFTER_GAP);
    const holder = thread.getByText(row.text).closest("[data-message-id]");
    expect(holder?.getAttribute("data-message-id")).toMatch(row.key);
    const lines = thread.queryAllByTestId("agent-history-gap");
    expect(lines).toHaveLength(1);
    const [line] = lines as [HTMLElement];
    expect(line).toHaveTextContent("Some turns may be missing.");
    if (earlier === undefined) {
      expect(line).toHaveTextContent("This session cannot send earlier turns.");
    } else {
      expect(within(line).getByRole("button", { name: "Load missing turns" })).toBeTruthy();
    }
    expect(line.nextElementSibling).toBe(holder);
  }
);

test("a gap's line is drawn before the row of a message's newer state when the turn after the gap is a state that it replaced", async () => {
  spies.push(
    spyOn(api, "getAgentStreamHistory").mockReturnValue(new Promise<never>(() => undefined))
  );
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [assistantFrame(1, GAP_AT - 2_000, BEFORE_GAP)],
  });
  const thread = within(await screen.findByTestId("agent-thread"));
  await thread.findByText(BEFORE_GAP);
  const waiting = userFrame(3, GAP_AT, GAP_SEND, "unread");
  const dropped = userFrame(4, GAP_AT + 500, GAP_SEND, "unread");
  await replayAfterDrop(
    [
      { ...waiting, message: { ...waiting.message, state: { at: GAP_AT, name: "waiting" } } },
      {
        ...dropped,
        message: { ...dropped.message, state: { at: GAP_AT + 500, name: "dropped" } },
      },
      assistantFrame(5, GAP_AT + 1_000, AFTER_GAP),
    ],
    GAP_CURSOR
  );
  await thread.findByText(AFTER_GAP);
  expect(await thread.findByText(GOES_AGAIN)).toBeInTheDocument();
  expect(thread.getAllByText(GAP_SEND)).toHaveLength(1);
  const lines = thread.queryAllByTestId("agent-history-gap");
  expect(lines).toHaveLength(1);
  const [line] = lines as [HTMLElement];
  expect(within(line).getByRole("button", { name: "Load missing turns" })).toBeTruthy();
  expect(line.nextElementSibling).toBe(thread.getByText(GAP_SEND).closest("[data-message-id]"));
});

const TURNS_REFUSED = new ApiError(403, { code: "FORBIDDEN", error: "no" });
const TURNS_UNAVAILABLE = new ApiError(503, { code: "UNAVAILABLE", error: "down" });
const TURNS_NOT_ANSWERED = new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER", error: "busy" });

async function drawMissingTurns() {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [assistantFrame(1, GAP_AT - 2_000, BEFORE_GAP)],
  });
  const thread = within(await screen.findByTestId("agent-thread"));
  await thread.findByText(BEFORE_GAP);
  await replayAfterDrop([assistantFrame(4, GAP_AT + 1_000, AFTER_GAP)], GAP_CURSOR);
  await thread.findByText("Could not load missing turns.");
  return within(thread.getByTestId("agent-history-gap"));
}

test.each([
  ["Dispatch refuses it", TURNS_REFUSED, 0],
  ["the session did not answer", TURNS_NOT_ANSWERED, 1],
  ["Dispatch is down", TURNS_UNAVAILABLE, 1],
] as const)(
  "a failed read of missing turns offers Retry only where a second try can help: %s",
  async (_why, failure, buttons) => {
    spies.push(spyOn(api, "getAgentStreamHistory").mockRejectedValue(failure));
    const line = await drawMissingTurns();
    expect(line.queryAllByRole("button", { name: "Retry missing turns" })).toHaveLength(buttons);
    expect(line.queryAllByRole("button")).toHaveLength(buttons);
  }
);

const LATE_CALL = "call_late";
const LIVE_OUTPUT = "Process exited with code 1";
const PAGE_OUTPUT = "Exit code 1, read back from the transcript";
const WHILE_DOWN = "A turn written while the socket was down.";

function commandCall(seq: number, at: number) {
  return {
    kind: "message",
    message: {
      at,
      id: `a${at}`,
      parts: [
        {
          argsText: JSON.stringify({ cmd: "make test" }),
          toolCallId: LATE_CALL,
          toolName: "exec_command",
          type: "tool-call",
        },
      ],
      role: "assistant",
      streaming: false,
    },
    seq,
    v: 1,
  } as const satisfies AgentStreamFrame;
}

function commandResult(seq: number, at: number, isError: boolean, output: string) {
  return {
    kind: "tool-result",
    result: { at, isError, output, toolCallId: LATE_CALL, toolName: "exec_command" },
    seq,
    v: 1,
  } as const satisfies AgentStreamFrame;
}

test.each([
  {
    held: false,
    name: "a call that failed while the socket was down says failed once the page that fills the gap arrives",
    paged: true,
    shown: { output: PAGE_OUTPUT, word: "failed" },
  },
  {
    held: true,
    name: "a page that says done leaves a call the view shows as failed as the view drew it",
    paged: false,
    shown: { output: LIVE_OUTPUT, word: "failed" },
  },
  {
    held: true,
    name: "a page that says failed leaves a call the view shows as failed as the view drew it",
    paged: true,
    shown: { output: LIVE_OUTPUT, word: "failed" },
  },
  {
    held: false,
    name: "a page that says done leaves a call the view shows as done as the view drew it",
    paged: false,
    shown: { output: LIVE_OUTPUT, word: "done" },
  },
])("$name", async ({ held, paged, shown }) => {
  const callAt = GAP_AT - 3_000;
  const resultAt = GAP_AT - 2_500;
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [
      commandCall(1, callAt),
      commandResult(1, resultAt, paged, PAGE_OUTPUT),
      assistantFrame(1, GAP_AT - 2_000, BEFORE_GAP),
      assistantFrame(1, GAP_AT - 1_000, WHILE_DOWN),
    ],
    kind: "history",
    session_id: SESSION,
    v: 1,
  });
  spies.push(read);
  answeringView([
    commandCall(1, callAt),
    commandResult(2, resultAt, held, LIVE_OUTPUT),
    assistantFrame(3, GAP_AT - 2_000, BEFORE_GAP),
  ]);
  const thread = within(await screen.findByTestId("agent-thread"));
  const row = within(await thread.findByTestId("agent-tool-call"));
  const word = (shown: string) => row.findByText(shown, { exact: true });
  await word(held ? "failed" : "done");

  await replayAfterDrop([assistantFrame(6, GAP_AT + 1_000, AFTER_GAP)], GAP_CURSOR);
  await thread.findByText(AFTER_GAP);
  await thread.findByText(WHILE_DOWN);
  expect(read.mock.calls.map((call) => call[1])).toEqual([GAP_CURSOR]);
  expect(thread.queryAllByTestId("agent-tool-call")).toHaveLength(1);

  await userEvent.setup().click(row.getByRole("button"));
  expect(await row.findByTestId("agent-tool-result")).toHaveTextContent(shown.output);
  expect(await word(shown.word)).toBeVisible();
  expect(row.queryByText(shown.word === "done" ? "failed" : "done", { exact: true })).toBeNull();
});

test("a missing-scope refusal shows the view unavailable", async () => {
  const queryClient = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  liveSocketFor(queryClient).subscribeEvents({
    onEvent: () => undefined,
    onStart: () => undefined,
    since: () => null,
  });
  const first = sockets.latest();
  act(() => first.open());
  act(() =>
    first.receive(
      errorFrame(
        agentSubscription(first),
        "OAUTH_SCOPE_REQUIRED",
        "this socket's credential does not hold the person scope, which watching an agent's conversation requires"
      )
    )
  );
  expect((await screen.findByTestId("agent-stream-unavailable")).textContent).toBe(
    "This Dispatch cannot reach the session's conversation."
  );
  expect(connectionStatus()).toEqual(["This session's conversation is unavailable"]);

  act(() => first.restart());
  expect(connectionStatus()).toEqual(["This session's conversation is unavailable"]);
  await waitFor(() => expect(sockets.latest()).not.toBe(first));
  const second = sockets.latest();
  act(() => second.open());
  expect(second.subscribes().map((frame) => frame.view.kind)).toEqual(["events"]);
  expect(connectionStatus()).toEqual(["This session's conversation is unavailable"]);
  expect(screen.getByTestId("agent-stream-unavailable")).toBeTruthy();
});

test("two agent views share the tab's socket", async () => {
  const REVIEWER = "01a0e090-4848-7473-acc5-fc96e6a646d4";
  mockDispatch({
    agentState: {},
    agents: [agent, { ...agent, session_id: REVIEWER, title: "Reviewer" }],
    messages: () => [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const queryClient = newClient();
  const planner = renderPage(queryClient, SESSION);
  const reviewer = renderPage(queryClient, REVIEWER);
  expect(sockets.sockets).toHaveLength(1);
  const socket = sockets.latest();
  act(() => socket.open());
  expect(socket.subscribes().map((frame) => frame.view)).toEqual([
    { kind: "agent", session_id: SESSION },
    { kind: "agent", session_id: REVIEWER },
  ]);
  expect(agentSubscription(socket, SESSION)).not.toBe(agentSubscription(socket, REVIEWER));

  const at = Date.parse("2026-09-27T21:16:16Z");
  answer(socket, [assistantFrame(1, at, "Planning the change.")], SESSION);
  answer(socket, [assistantFrame(1, at, "Reviewing the change.")], REVIEWER);
  await within(planner.container).findByText("Planning the change.");
  await within(reviewer.container).findByText("Reviewing the change.");
  expect(within(planner.container).queryByText("Reviewing the change.")).not.toBeInTheDocument();
  expect(within(reviewer.container).queryByText("Planning the change.")).not.toBeInTheDocument();
  expect(connectionStatus(planner.container)).toEqual(["Live"]);
  expect(connectionStatus(reviewer.container)).toEqual(["Live"]);

  const plannerSub = agentSubscription(socket, SESSION);
  planner.unmount();
  expect(socket.unsubscribes()).toEqual([{ type: "unsubscribe", sub: plannerSub }]);
  await Promise.resolve();
  expect(socket.closedWith).toBeUndefined();
  act(() =>
    socket.receive({
      type: "agent",
      sub: agentSubscription(socket, REVIEWER),
      event: "frame",
      data: assistantFrame(2, at + 1_000, "Still reviewing."),
    })
  );
  await within(reviewer.container).findByText("Still reviewing.");
  expect(sockets.sockets).toHaveLength(1);
});

const COMMANDS: AgentStreamCommand[] = [
  { description: "Start a new session", name: "new", source: "builtin", terminalOnly: true },
  { description: "Compact the session's context", name: "compact", source: "builtin" },
  { description: "Show background jobs", name: "jobs", source: "builtin" },
  { name: "recompile", source: "prompt" },
];

function commandsFrame(seq: number, commands: AgentStreamCommand[]) {
  return { commands, kind: "commands", seq, v: 1 } as const satisfies AgentStreamFrame;
}

async function renderWithCommands(commands?: AgentStreamCommand[]): Promise<HTMLTextAreaElement> {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: commands === undefined ? [] : [commandsFrame(1, commands)],
  });
  await modeSettled("steer");
  return within(screen.getByTestId("agent-composer")).getByRole("textbox") as HTMLTextAreaElement;
}

async function type(user: UserEvent, input: HTMLTextAreaElement, value: string): Promise<void> {
  await user.click(input);
  await user.keyboard("{Control>}a{/Control}");
  await user.paste(value);
}

async function caretAt(user: UserEvent, input: HTMLTextAreaElement, at: number): Promise<void> {
  await user.keyboard("{ArrowLeft}".repeat(input.value.length - at));
}

function commandOptions(): string[] {
  return within(screen.getByRole("listbox", { name: "Slash commands" }))
    .queryAllByRole("option")
    .map((option) => option.textContent ?? "");
}

const MODE_OPTIONS = ["Senddelivery mode", "Asidedelivery mode", "BTWdelivery mode"];

test("the composer completes the session's slash commands, filtering as the person types", async () => {
  const user = userEvent.setup();
  const input = await renderWithCommands(COMMANDS);

  await type(user, input, "/");
  await waitFor(() =>
    expect(commandOptions()).toEqual([
      ...MODE_OPTIONS,
      "/compactCompact the session's context",
      "/jobsShow background jobs",
      "/recompile",
      "/newterminal onlyStart a new session",
    ])
  );

  await type(user, input, "/comp");
  await waitFor(() =>
    expect(commandOptions()).toEqual(["/compactCompact the session's context", "/recompile"])
  );
});

test("picking a command puts /name in the message as plain text, and Enter sends it unchanged", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
    async (_session, input) => storedPost("sent", input.body)
  );
  spies.push(createAgentMessage);
  const input = await renderWithCommands(COMMANDS);

  await type(user, input, "/co");
  await waitFor(() => expect(commandOptions()).toHaveLength(2));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(input.value).toBe("/compact "));
  expect(screen.queryByRole("listbox", { name: "Slash commands" })).not.toBeInTheDocument();

  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(sentAttempts(createAgentMessage)).toContainEqual([
      SESSION,
      { body: "/compact", delivery: "steer" },
      keyedAttempt,
      DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
    ])
  );
});

test("arrow keys move through the commands, and after Escape Enter sends what was typed", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
    async (_session, input) => storedPost("sent", input.body)
  );
  spies.push(createAgentMessage);
  const input = await renderWithCommands(COMMANDS);

  await type(user, input, "/");
  await waitFor(() => expect(commandOptions()).toHaveLength(MODE_OPTIONS.length + 4));
  await user.keyboard("{ArrowDown}".repeat(4));
  await waitFor(() =>
    expect(
      within(screen.getByRole("listbox", { name: "Slash commands" })).getByRole("option", {
        selected: true,
      }).textContent
    ).toBe("/jobsShow background jobs")
  );
  await user.keyboard("{Tab}");
  await waitFor(() => expect(input.value).toBe("/jobs "));

  await type(user, input, "/rec");
  await waitFor(() => expect(commandOptions()).toEqual(["/recompile"]));
  await user.keyboard("{Escape}");
  await waitFor(() =>
    expect(screen.queryByRole("listbox", { name: "Slash commands" })).not.toBeInTheDocument()
  );
  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(sentAttempts(createAgentMessage)).toContainEqual([
      SESSION,
      { body: "/rec", delivery: "steer" },
      keyedAttempt,
      DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
    ])
  );
});

test("a session with hundreds of commands shows fifty of them", async () => {
  const user = userEvent.setup();
  const many = Array.from({ length: 300 }, (_, index) => ({
    name: `skill:s${String(index).padStart(3, "0")}`,
    source: "skill" as const,
  }));
  const input = await renderWithCommands(many);

  await type(user, input, "/");
  await waitFor(() => expect(commandOptions()).toHaveLength(MODE_OPTIONS.length + 50));
  expect(commandOptions()[MODE_OPTIONS.length]).toBe("/skill:s000");
});

test("no command completion is offered without a command list or in BTW", async () => {
  const user = userEvent.setup();
  const silent = await renderWithCommands();
  await type(user, silent, "/");
  await waitFor(() => expect(commandOptions()).toEqual(MODE_OPTIONS));

  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  for (const client of clients.splice(0)) {
    liveViewsOf(client).signOut("sami");
    liveSocketFor(client).close();
  }
  const input = await renderWithCommands(COMMANDS);

  await pickMode(user, "btw");
  await waitFor(() => expect(input).toHaveAccessibleName(/^Delivered as BTW/));
  await type(user, input, "/");
  await waitFor(() => expect(commandOptions()).toEqual(MODE_OPTIONS));
  await onFakeClock(async () => {
    await type(userOnFakeClock(), input, "/co");
    await jump(50);
  });
  expect(slashList()).not.toBeInTheDocument();
});

const ASD_DESCRIPTION =
  "Use when English text must be parsed without a human to resolve ambiguity: tool descriptions, specifications, and the prompts a session runs unattended.";

const SKILLS: AgentStreamCommand[] = [
  { description: "Compact the session's context", name: "compact", source: "builtin" },
  { description: ASD_DESCRIPTION, name: "skill:asd-ste100", source: "skill" },
];

function slashList(): HTMLElement | null {
  return screen.queryByRole("listbox", { name: "Slash commands" });
}

async function optionsFor(
  user: UserEvent,
  input: HTMLTextAreaElement,
  text: string
): Promise<string[]> {
  await typeAfresh(user, input, text);
  await waitFor(() => expect(slashList()).not.toBeNull());
  return commandOptions();
}

async function opensFor(input: HTMLTextAreaElement, text: string): Promise<boolean> {
  await onFakeClock(async () => {
    await typeAfresh(userOnFakeClock(), input, text);
    await jump(50);
  });
  return slashList() !== null;
}

async function typeAfresh(
  user: UserEvent,
  input: HTMLTextAreaElement,
  text: string
): Promise<void> {
  await user.clear(input);
  await waitFor(() => expect(slashList()).toBeNull());
  await type(user, input, text);
}

test("the menu opens for a / at the start, after a space and after a line break, never inside a word", async () => {
  const user = userEvent.setup();
  const input = await renderWithCommands(SKILLS);
  const whole = [`/compactCompact the session's context`, `/skill:asd-ste100${ASD_DESCRIPTION}`];

  expect(await optionsFor(user, input, "/")).toEqual([...MODE_OPTIONS, ...whole]);
  expect(await optionsFor(user, input, "please read /")).toEqual([...MODE_OPTIONS, ...whole]);
  expect(await optionsFor(user, input, "please read\n/")).toEqual([...MODE_OPTIONS, ...whole]);
  expect(await optionsFor(user, input, "please read /asd")).toEqual([
    `/skill:asd-ste100${ASD_DESCRIPTION}`,
  ]);

  expect(await opensFor(input, "please read/asd")).toBe(false);
  expect(await opensFor(input, "docs/asd")).toBe(false);
});

test("a pick at the start writes the runnable command, and one inside a sentence the bare name", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
    async (_session, input) => storedPost("sent", input.body)
  );
  spies.push(createAgentMessage);
  const input = await renderWithCommands(SKILLS);

  await type(user, input, "/skil");
  await waitFor(() => expect(commandOptions()).toHaveLength(1));
  await user.keyboard("{Tab}");
  await waitFor(() => expect(input.value).toBe("/skill:asd-ste100 "));

  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(sentAttempts(createAgentMessage)).toContainEqual([
      SESSION,
      { body: "/skill:asd-ste100", delivery: "steer" },
      keyedAttempt,
      DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
    ])
  );

  await type(user, input, "please read /asd");
  await waitFor(() => expect(commandOptions()).toHaveLength(1));
  await user.keyboard("{Tab}");
  await waitFor(() => expect(input.value).toBe("please read asd-ste100 "));

  await type(user, input, "please read /asd before you start");
  await waitFor(() => expect(slashList()).toBeNull());
  await caretAt(user, input, "please read /asd".length);
  await waitFor(() => expect(commandOptions()).toHaveLength(1));
  await user.keyboard("{Tab}");
  await waitFor(() => expect(input.value).toBe("please read asd-ste100 before you start"));
});

test("picking a delivery mode from the slash list sets Send as and writes no text", async () => {
  const user = userEvent.setup();
  const input = await renderWithCommands(COMMANDS);
  const mode = screen.getByRole("combobox", { name: "Delivery mode" });

  await type(user, input, "/bt");
  await waitFor(() => expect(commandOptions()).toEqual(["BTWdelivery mode"]));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(mode).toHaveTextContent(/^BTW$/));
  expect(input.value).toBe("");
  expect(screen.queryByRole("listbox", { name: "Slash commands" })).not.toBeInTheDocument();
});

test("a frame of the stream leaves the / list's highlight on the row the reader moved to", async () => {
  const user = userEvent.setup();
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [],
  });
  const input = await modeSettled("steer");

  await type(user, input, "/");
  await waitFor(() => expect(commandOptions()).toEqual(MODE_OPTIONS));
  const list = screen.getByRole("listbox", { name: "Slash commands" });
  await user.keyboard("{ArrowDown}");
  await waitFor(() =>
    expect(within(list).getByRole("option", { selected: true }).textContent).toBe(
      "Asidedelivery mode"
    )
  );
  view.frame(assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Still reading the diff."));
  await within(screen.getByTestId("agent-thread")).findByText("Still reading the diff.");
  expect(within(list).getByRole("option", { selected: true }).textContent).toBe(
    "Asidedelivery mode"
  );

  await user.keyboard("{Enter}");
  await modeSettled("aside");
});

const MODELS = ["anthropic/model-a", "openai/model-c", "anthropic/model-b", "custom/model@v2:high"];

function settingsFrame(
  seq: number,
  fields: Partial<Omit<AgentStreamSettingsReported, "kind" | "reported" | "seq" | "v">> = {}
): AgentStreamFrame {
  return {
    kind: "settings",
    model: "anthropic/model-a",
    models: MODELS,
    reported: true,
    seq,
    thinking: { level: "auto", levels: ["auto", "low", "high"] },
    v: 1,
    ...fields,
  };
}

const SWITCHES: AgentStreamCommand[] = [
  ...COMMANDS,
  { name: "model", source: "builtin" },
  { name: "effort", source: "builtin" },
];

async function renderWithPickers(replay: AgentStreamFrame[]): Promise<LiveView> {
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay,
  });
  await screen.findByRole("combobox", { name: "Model" });
  return view;
}

function picker(name: "Model" | "Thinking level"): HTMLElement {
  return screen.getByRole("combobox", { name });
}

async function pickModelOnFakeClock(model: string): Promise<void> {
  const user = userOnFakeClock();
  await user.click(picker("Model"));
  await tick(20);
  await pickIn(user, () => picker("Model"), model);
}

function held(trigger: HTMLElement): boolean {
  return trigger.getAttribute("aria-disabled") === "true";
}

function spyOnSwitchSends() {
  let count = 0;
  const createAgentMessage = answerDirectPosts().mockImplementation(async (_session, input) => {
    count += 1;
    return storedPost(`switch-${count}`, input.body);
  });
  spies.push(createAgentMessage);
  return createAgentMessage;
}

function sessionReply(id: string, body: string): Message {
  return message(`reply-${id}`, body, {
    author: { id: SESSION, kind: "session" },
    created_at: "2026-09-27T21:17:16Z",
    in_reply_to: id,
  });
}

test("the header shows the model and thinking level each settings frame reports, as it arrives", async () => {
  const view = await renderWithPickers([
    assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Done.", "anthropic/old-model"),
    settingsFrame(2),
    commandsFrame(3, SWITCHES),
  ]);

  expect(picker("Model").textContent).toBe("anthropic/model-a");
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
  expect(picker("Thinking level").textContent).toBe("auto");
  expect(screen.queryByTestId("agent-settings-notice")).not.toBeInTheDocument();

  view.frame(
    settingsFrame(4, {
      model: "openai/fallback",
      thinking: { level: null, levels: ["low", "high"] },
    })
  );
  await waitFor(() => expect(picker("Model").textContent).toBe("openai/fallback"));
  expect(screen.getByTestId("agent-session-model").textContent).toBe("openai/fallback");
  expect(picker("Thinking level").textContent).toBe("model default");
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("model default");
});

test("a session not answering the live view keeps the empty transcript's explanation, no settings notice", async () => {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: false,
  });
  expect(await screen.findByTestId("agent-thread-empty")).toHaveTextContent(
    "This session is not answering the live view"
  );
  expect(screen.getByTestId("agent-thread-empty")).toHaveTextContent(NOT_ANSWERING_EMPTY_TEXT);
  expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-settings-notice")).not.toBeInTheDocument();
  expect(connectionStatus()).toEqual(["Not answering"]);
  expect(screen.getByTitle("Connection to the session's conversation: Not answering")).toBeTruthy();
});

test("an agent whose program hangs is shown as not answering, and as live once it answers", async () => {
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
  });
  await waitFor(() => expect(connectionStatus()).toEqual(["Live"]));
  view.frame({ ...RUNNING_TURN, silent: true });
  expect(connectionStatus()).toEqual(["The agent does not answer"]);
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(SILENT_AGENT_TEXT);

  view.frame({ ...RUNNING_TURN, seq: 3 });
  expect(connectionStatus()).toEqual(["Live"]);
  expect(screen.queryByText(SILENT_AGENT_TEXT)).not.toBeInTheDocument();
});

test("a session not answering the live view shows Dispatch's messages under a line that says so", async () => {
  const view = renderLiveView({
    agentState: {},
    messages: conversation,
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: false,
  });
  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Where is the dashboard?");
  expect(within(thread).getAllByTestId("agent-dispatch-reply")).toHaveLength(2);
  const line = screen.getByTestId("agent-silence-line");
  expect(line.textContent).toBe(NOT_ANSWERING_NOTICE);
  expect(within(thread).queryByTestId("agent-silence-line")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-thread-empty")).not.toBeInTheDocument();
  expect(connectionStatus()).toEqual(["Not answering"]);
  expect(screen.getByTitle("Connection to the session's conversation: Not answering")).toBeTruthy();

  view.respond(true);
  expect(connectionStatus()).toEqual(["Live"]);
  expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-thread-empty")).not.toBeInTheDocument();
});

test("the not-answering line above turns the session streamed says records may be missing", async () => {
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, 1, "Check the backfill.")],
    responding: true,
  });
  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Check the backfill.");
  view.frame(assistantFrame(2, 2, "Reading the backfill log."));
  const streamed = await within(thread).findByText("Reading the backfill log.");
  expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();

  const socket = sockets.latest();
  const before = socket.subscribes().length;
  act(() => socket.receive({ type: "ended", sub: agentSubscription(socket), reason: "behind" }));
  await waitFor(() => expect(socket.subscribes().length).toBeGreaterThan(before));
  view.respond(false);

  const line = screen.getByTestId("agent-silence-line");
  expect(line.textContent).toContain("This session is not answering the live view");
  expect(line.textContent).toContain("Records may be missing.");
  expect(line.compareDocumentPosition(streamed) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(within(thread).getByText("Check the backfill.")).toBeInTheDocument();
  expect(screen.queryByTestId("agent-thread-empty")).not.toBeInTheDocument();
  expect(connectionStatus()).toEqual(["Not answering"]);
});

test("the not-answering line of a session that never streamed a turn says nothing of missing records", async () => {
  renderLiveView({
    agentState: {},
    messages: conversation,
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: false,
  });
  await within(await screen.findByTestId("agent-thread")).findByText("Where is the dashboard?");
  const line = screen.getByTestId("agent-silence-line");
  expect(line.textContent).toBe(NOT_ANSWERING_NOTICE);
  expect(line.textContent).not.toContain("Records may be missing.");
});

test("a session the relay says is silent keeps the relay's text in its empty transcript while the socket reconnects", async () => {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: false,
  });
  const empty = await screen.findByTestId("agent-thread-empty");
  expect(empty.textContent).toBe(NOT_ANSWERING_EMPTY_TEXT);
  expect(connectionStatus()).toEqual(["Not answering"]);

  const first = sockets.latest();
  act(() => first.restart());
  expect(connectionStatus()).toEqual(["Reconnecting"]);
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(NOT_ANSWERING_EMPTY_TEXT);
  expect(screen.queryByText(NOTHING_YET_TEXT)).not.toBeInTheDocument();

  await waitFor(() => expect(sockets.latest()).not.toBe(first));
  act(() => sockets.latest().open());
  expect(connectionStatus()).toEqual(["Not answering"]);
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(NOT_ANSWERING_EMPTY_TEXT);
});

test("a session the relay says is silent keeps the line above Dispatch's messages while the socket reconnects", async () => {
  renderLiveView({
    agentState: {},
    messages: conversation,
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: false,
  });
  await within(await screen.findByTestId("agent-thread")).findByText("Where is the dashboard?");
  expect(screen.getByTestId("agent-silence-line").textContent).toBe(NOT_ANSWERING_NOTICE);

  const first = sockets.latest();
  act(() => first.restart());
  expect(connectionStatus()).toEqual(["Reconnecting"]);
  expect(screen.getByTestId("agent-silence-line").textContent).toBe(NOT_ANSWERING_NOTICE);
  expect(screen.queryByTestId("agent-thread-empty")).not.toBeInTheDocument();

  await waitFor(() => expect(sockets.latest()).not.toBe(first));
  act(() => sockets.latest().open());
  expect(connectionStatus()).toEqual(["Not answering"]);
  expect(screen.getByTestId("agent-silence-line").textContent).toBe(NOT_ANSWERING_NOTICE);
});

test("a session answering the live view shows no not-answering line and reads live", async () => {
  renderLiveView({
    agentState: {},
    messages: conversation,
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
  });
  await screen.findByTestId("agent-footer-machine");
  await within(screen.getByTestId("agent-thread")).findByText("Where is the dashboard?");
  expect(connectionStatus()).toEqual(["Live"]);
  expect(screen.getByTitle("Connection to the session's conversation: Live")).toBeTruthy();
  expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-thread-empty")).not.toBeInTheDocument();
});

test("a listed session the registry next holds as unresponsive is named so in the header until it is live again", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [assistantFrame(1, at, "Planning the change.")],
  });
  await screen.findByTestId("agent-footer-machine");
  await within(screen.getByTestId("agent-thread")).findByText("Planning the change.");
  expect(connectionStatus()).toEqual(["Live"]);
  expect(screen.queryByTestId("agent-unresponsive")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();

  await nextRegistryRead(view, [{ ...agent, state: "unresponsive" }]);
  await screen.findByTestId("agent-unresponsive");
  expect(connectionStatus()).toEqual([]);
  expect(screen.getByTestId("agent-silence-line").textContent).toBe(MISSED_HEARTBEATS_TEXT);
  expect(screen.queryByText(NOT_ANSWERING_NOTICE)).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-thread-empty")).not.toBeInTheDocument();
  expect(screen.getByText("Planning the change.")).toBeTruthy();

  await nextRegistryRead(view, [agent]);
  await waitFor(() => expect(connectionStatus()).toEqual(["Live"]));
  expect(screen.queryByTestId("agent-unresponsive")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();
});

test("a session the registry holds as unresponsive shows the turns it still streams under the list's word, through a reconnect", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [assistantFrame(1, at, "Planning the change.")],
  });
  await screen.findByTestId("agent-footer-machine");
  const thread = screen.getByTestId("agent-thread");
  await within(thread).findByText("Planning the change.");
  await nextRegistryRead(view, [{ ...agent, state: "unresponsive" }]);
  await screen.findByTestId("agent-unresponsive");
  expect(connectionStatus()).toEqual([]);

  view.frame(assistantFrame(2, at + 60_000, "Still planning the change."));
  await within(thread).findByText("Still planning the change.");
  expect(within(thread).getByText("Planning the change.")).toBeTruthy();
  expect(connectionStatus()).toEqual([]);
  expect(screen.getByTestId("agent-unresponsive")).toBeTruthy();
  expect(screen.getByTestId("agent-silence-line").textContent).toBe(MISSED_HEARTBEATS_TEXT);
  expect(screen.queryByText(NOT_ANSWERING_NOTICE)).not.toBeInTheDocument();

  const first = sockets.latest();
  act(() => first.restart());
  expect(connectionStatus()).toEqual(["Reconnecting"]);
  expect(screen.getByTestId("agent-unresponsive")).toBeTruthy();
  expect(screen.getByTestId("agent-silence-line").textContent).toBe(MISSED_HEARTBEATS_TEXT);

  await waitFor(() => expect(sockets.latest()).not.toBe(first));
  act(() => sockets.latest().open());
  expect(connectionStatus()).toEqual([]);
  expect(screen.getByTestId("agent-silence-line").textContent).toBe(MISSED_HEARTBEATS_TEXT);
});

test("a listed session the registry next leaves out reads not in the session list until it is listed again", async () => {
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
  });
  await screen.findByTestId("agent-footer-machine");
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(WAITING_TEXT);
  expect(connectionStatus()).toEqual(["Live"]);

  await nextRegistryRead(view, []);
  await waitFor(() => expect(connectionStatus()).toEqual(["Not in the session list"]));
  expect(screen.getByTitle(LEFT_LIST_WORDS)).toBeTruthy();
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(LEFT_LIST_TEXT);
  expect(screen.queryByText(NOT_ANSWERING_EMPTY_TEXT)).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();

  view.frame(assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Still here."));
  await within(screen.getByTestId("agent-thread")).findByText("Still here.");
  expect(connectionStatus()).toEqual(["Not in the session list"]);
  expect(screen.getByTestId("agent-silence-line").textContent).toBe(LEFT_LIST_TEXT);
  expect(screen.queryByText(NOT_ANSWERING_NOTICE)).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-thread-empty")).not.toBeInTheDocument();

  await nextRegistryRead(view, [agent]);
  await waitFor(() => expect(connectionStatus()).toEqual(["Live"]));
  expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();
});

test("a session the registry never listed whose relay answers reads live", async () => {
  renderLiveView({
    agentState: {},
    agents: [],
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
  });
  await screen.findByTestId("agent-not-listed");
  expect(connectionStatus()).toEqual(["Live"]);
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(WAITING_TEXT);
  expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();
});

test.each([
  ["no replay", false],
  ["a replay that holds nothing and names no place in its transcript", true],
])(
  "a session whose relay answers with %s reads as waited for, and as one with nothing yet only once it replays an empty transcript",
  async (_answer, unready) => {
    const read = spyOn(api, "getAgentStreamHistory").mockRejectedValue(
      new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER" })
    );
    spies.push(read);
    renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      responding: true,
    });
    const socket = sockets.latest();
    const replayNothing = (place: { earlier?: null }) =>
      act(() =>
        socket.receive({
          type: "agent",
          sub: agentSubscription(socket),
          event: "replay",
          data: { ...place, frames: [], session_id: SESSION, v: 1 },
        })
      );
    if (unready) replayNothing({});
    const empty = await screen.findByTestId("agent-thread-empty");
    expect(empty.textContent).toBe(WAITING_TEXT);
    expect(read).not.toHaveBeenCalled();

    replayNothing({ earlier: null });
    expect(screen.getByTestId("agent-thread-empty").textContent).toBe(NOTHING_YET_TEXT);
  }
);

test("a failed read of the registry list leaves its last word standing: no Live beside Unresponsive, and the line stays", async () => {
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
  });
  await screen.findByTestId("agent-footer-machine");
  await nextRegistryRead(view, [{ ...agent, state: "unresponsive" }]);
  await screen.findByTestId("agent-unresponsive");
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(MISSED_HEARTBEATS_TEXT);

  await nextRegistryRead(
    view,
    new ApiError(503, { code: "ENVOY_REFILLING", error: AGENT_LIST_REFILLING })
  );
  await screen.findByTestId("agent-list-refilling");
  expect(screen.getByTestId("agent-unresponsive")).toBeTruthy();
  expect(connectionStatus()).toEqual([]);
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(MISSED_HEARTBEATS_TEXT);

  await nextRegistryRead(view, []);
  await waitFor(() => expect(connectionStatus()).toEqual(["Not in the session list"]));
  await nextRegistryRead(
    view,
    new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "Envoy listener unreachable" })
  );
  await screen.findByTestId("agent-list-unreachable");
  expect(connectionStatus()).toEqual(["Not in the session list"]);
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(LEFT_LIST_TEXT);
});

const LIST_SILENCES: readonly {
  readonly list: Agent[];
  readonly note: boolean;
  readonly sentence: string;
  readonly word: string;
}[] = [
  {
    list: [{ ...agent, state: "unresponsive" }],
    note: true,
    sentence: MISSED_HEARTBEATS_TEXT,
    word: "marks unresponsive",
  },
  { list: [], note: false, sentence: LEFT_LIST_TEXT, word: "no longer lists" },
];

for (const { list, note, sentence, word } of LIST_SILENCES) {
  test(`a session the relay says is silent and the registry ${word}: both words above Dispatch's messages, the relay's first`, async () => {
    const view = renderLiveView({
      agentState: {},
      messages: conversation,
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      responding: false,
    });
    await screen.findByTestId("agent-footer-machine");
    await within(screen.getByTestId("agent-thread")).findByText("Where is the dashboard?");
    expect(screen.getByTestId("agent-silence-line").textContent).toBe(NOT_ANSWERING_NOTICE);

    await nextRegistryRead(view, list);
    await waitFor(() =>
      expect(screen.getByTestId("agent-silence-line").textContent).toBe(
        `${NOT_ANSWERING_NOTICE} ${sentence}`
      )
    );
    expect(screen.queryByTestId("agent-thread-empty")).not.toBeInTheDocument();
    expect(connectionStatus()).toEqual(["Not answering"]);
    expect(
      screen.getByTitle("Connection to the session's conversation: Not answering")
    ).toBeTruthy();
    const header = screen.getByTestId("agent-view-header");
    expect(within(header).queryAllByTestId("agent-unresponsive")).toHaveLength(note ? 1 : 0);
  });

  test(`a session the relay says is silent and the registry ${word}: both words in its empty transcript, the relay's first`, async () => {
    const view = renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      responding: false,
    });
    await screen.findByTestId("agent-footer-machine");
    expect(screen.getByTestId("agent-thread-empty").textContent).toBe(NOT_ANSWERING_EMPTY_TEXT);

    await nextRegistryRead(view, list);
    await waitFor(() =>
      expect(screen.getByTestId("agent-thread-empty").textContent).toBe(
        `${NOT_ANSWERING_EMPTY_TEXT} ${sentence}`
      )
    );
    expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();
    expect(connectionStatus()).toEqual(["Not answering"]);
    expect(
      screen.getByTitle("Connection to the session's conversation: Not answering")
    ).toBeTruthy();
    const header = screen.getByTestId("agent-view-header");
    expect(within(header).queryAllByTestId("agent-unresponsive")).toHaveLength(note ? 1 : 0);
  });
}

test("a pick sends /model or /effort as a Send for a running session, whatever Send as says, the id unchanged", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOnSwitchSends();
  const send = spyOn(api, "send");
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);
  await pickMode(user, "btw");

  await pickIn(user, () => picker("Model"), "custom/model@v2:high");
  await waitFor(() =>
    expect(createAgentMessage).toHaveBeenCalledWith(
      SESSION,
      { body: "/model custom/model@v2:high", connected_only: true, delivery: "steer" },
      keyedAttempt
    )
  );
  await view.storeThread([
    {
      message: message("switch-1", "/model custom/model@v2:high"),
      replies: [sessionReply("switch-1", "Model set to custom/model@v2:high.")],
    },
  ]);
  await waitFor(() => expect(held(picker("Thinking level"))).toBe(false));

  await pickIn(user, () => picker("Thinking level"), "high");
  await waitFor(() =>
    expect(createAgentMessage).toHaveBeenLastCalledWith(
      SESSION,
      { body: "/effort high", connected_only: true, delivery: "steer" },
      keyedAttempt
    )
  );
  expect(createAgentMessage).toHaveBeenCalledTimes(2);
  expect(agentMessageSources(send)).toStrictEqual([undefined, undefined]);
});

test("while a switch waits the pickers and Send hold, and its reply and frame land in either order", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOnSwitchSends();
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);
  const input = within(screen.getByTestId("agent-composer")).getByRole(
    "textbox"
  ) as HTMLTextAreaElement;
  await type(user, input, "and then run the tests");
  await waitFor(() => expect(sendHeld()).toBe(false));

  await pickIn(user, () => picker("Model"), "anthropic/model-b");
  expect((await screen.findByTestId("agent-switch-status")).textContent).toBe(
    "Switching model to anthropic/model-b…"
  );
  await waitFor(() => expect(held(picker("Model"))).toBe(true));
  expect(held(picker("Thinking level"))).toBe(true);
  expect(sendHeld()).toBe(true);
  expect(createAgentMessage).toHaveBeenCalledTimes(1);
  expect(screen.getByTestId("agent-switch-status").textContent).toBe(
    "Switching model to anthropic/model-b…"
  );
  expect(input).toHaveAccessibleName("Waiting for the session to answer the switch…");
  expect(input.value).toBe("and then run the tests");
  expect(picker("Model").textContent).toBe("anthropic/model-a");

  const first = message("switch-1", "/model anthropic/model-b");
  await view.storeThread([
    { message: first, replies: [sessionReply("switch-1", "Model set to anthropic/model-b.")] },
  ]);
  await waitFor(() =>
    expect(screen.getByTestId("agent-switch-status").textContent).toBe(
      "The session answered: Model set to anthropic/model-b."
    )
  );
  expect(picker("Model").textContent).toBe("anthropic/model-a");
  expect(held(picker("Model"))).toBe(false);
  expect(sendHeld()).toBe(false);
  view.frame(settingsFrame(3, { model: "anthropic/model-b" }));
  await waitFor(() => expect(picker("Model").textContent).toBe("anthropic/model-b"));

  await pickIn(user, () => picker("Thinking level"), "high");
  await waitFor(() => expect(sendHeld()).toBe(true));
  view.frame(
    settingsFrame(4, {
      model: "anthropic/model-b",
      thinking: { level: "high", levels: ["auto", "low", "high"] },
    })
  );
  await waitFor(() => expect(picker("Thinking level").textContent).toBe("high"));
  expect(screen.getByTestId("agent-switch-status").textContent).toBe(
    "Switching thinking level to high…"
  );
  expect(sendHeld()).toBe(true);
  expect(held(picker("Thinking level"))).toBe(true);
  await view.storeThread([
    { message: first, replies: [sessionReply("switch-1", "Model set to anthropic/model-b.")] },
    {
      message: message("switch-2", "/effort high"),
      replies: [sessionReply("switch-2", "Thinking set to high.")],
    },
  ]);
  await waitFor(() =>
    expect(screen.getByTestId("agent-switch-status").textContent).toBe(
      "The session answered: Thinking set to high."
    )
  );
  expect(sendHeld()).toBe(false);
  expect(picker("Thinking level").textContent).toBe("high");
});

test("a refused switch shows the session's reason and the header keeps its values", async () => {
  const user = userEvent.setup();
  spyOnSwitchSends();
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);

  await pickIn(user, () => picker("Model"), "openai/model-c");
  await screen.findByTestId("agent-switch-status");
  await view.storeThread([
    {
      message: message("switch-1", "/model openai/model-c"),
      replies: [sessionReply("switch-1", "Failed to set model: No API key for openai/model-c")],
    },
  ]);
  await waitFor(() =>
    expect(screen.getByTestId("agent-switch-status").textContent).toBe(
      "The session answered: Failed to set model: No API key for openai/model-c"
    )
  );
  expect(picker("Model").textContent).toBe("anthropic/model-a");
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
  expect(picker("Thinking level").textContent).toBe("auto");
});

test("a pending switch shows a failed delivery even after the reply deadline", async () => {
  const at = new Date().toISOString();
  const attempt = {
    ...messageDeliveryFields(),
    attempt: 1,
    created_at: at,
    delivery: "steer",
    envelope_id: null,
    error: null,
    message_id: "switch-1",
    reply_id: null,
    session_id: "",
    state: "pending",
  } as const;
  const sent = message("switch-1", "/model anthropic/model-b", { deliveries: [attempt] });
  const answer = Promise.withResolvers<CommentWithTrees>();
  spyOnSwitchSends().mockReturnValue(answer.promise);
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);
  await onFakeClock(async () => {
    await pickModelOnFakeClock("anthropic/model-b");
    await act(async () => answer.resolve(movedMessage(sent)));
    await tick(0);
    expect(screen.getByTestId("agent-switch-status").textContent).toBe(
      "Switching model to anthropic/model-b…"
    );
    await jump(30_000);
    expect(screen.getByTestId("agent-switch-status").textContent).toContain(
      "No answer came from the session within 30 seconds"
    );
    expect(held(picker("Model"))).toBe(false);
  });
  const failed = { ...attempt, state: "failed", error: "The session stopped before delivery." };
  await view.storeThread([{ message: { ...sent, deliveries: [failed] }, replies: [] }]);
  await waitFor(() =>
    expect(screen.getByTestId("agent-switch-status").textContent).toBe(
      "No answer came from the session: The session stopped before delivery."
    )
  );
});

type SettingChange = { readonly model: string } | { readonly thinking: string };

function changeOf(input: SettingChange) {
  return "model" in input
    ? { setting: "model" as const, value: input.model }
    : { setting: "thinking" as const, value: input.thinking };
}

async function renderAnAgentOverAcp(
  answer: (input: SettingChange) => Promise<AgentSettingChangeResponse>
) {
  const messages = spyOnSwitchSends();
  const changes = answerRoute<
    (session: string, input: SettingChange) => Promise<AgentSettingChangeResponse>
  >("PATCH", "/api/v2/agents/*/settings").mockImplementation((_session, input) => answer(input));
  spies.push(changes);
  const view = await renderWithPickers([settingsFrame(1, { settable: true })]);
  return { changes, messages, view };
}

test("a pick for an agent over ACP is a request to change the setting and never a message", async () => {
  const user = userEvent.setup();
  const answers = [Promise.withResolvers<void>(), Promise.withResolvers<void>()];
  const asked: SettingChange[] = [];
  const { changes, messages, view } = await renderAnAgentOverAcp(async (input) => {
    asked.push(input);
    await answers[asked.length - 1]?.promise;
    return { outcome: "set", ...changeOf(input) };
  });
  expect(screen.queryByTestId("agent-settings-notice")).not.toBeInTheDocument();

  await pickIn(user, () => picker("Model"), "custom/model@v2:high");
  expect((await screen.findByTestId("agent-switch-status")).textContent).toBe(
    "Switching model to custom/model@v2:high…"
  );
  expect(held(picker("Model"))).toBe(true);
  expect(held(picker("Thinking level"))).toBe(true);
  answers[0]?.resolve();
  await waitFor(() => expect(screen.queryByTestId("agent-switch-status")).not.toBeInTheDocument());
  expect(held(picker("Model"))).toBe(false);
  expect(picker("Model").textContent).toBe("anthropic/model-a");
  view.frame(settingsFrame(3, { model: "custom/model@v2:high", settable: true }));
  await waitFor(() => expect(picker("Model").textContent).toBe("custom/model@v2:high"));

  await pickIn(user, () => picker("Thinking level"), "high");
  expect((await screen.findByTestId("agent-switch-status")).textContent).toBe(
    "Switching thinking level to high…"
  );
  answers[1]?.resolve();
  await waitFor(() => expect(screen.queryByTestId("agent-switch-status")).not.toBeInTheDocument());
  expect(changes.mock.calls.map(([session]) => session)).toEqual([SESSION, SESSION]);
  expect(asked).toEqual([{ model: "custom/model@v2:high" }, { thinking: "high" }]);
  expect(messages).not.toHaveBeenCalled();
});

const LISTED_SWITCHES: AgentStreamCommand[] = [
  { name: "model", source: "prompt" },
  { name: "effort", source: "prompt" },
];

test("a typed /model or /effort changes the setting of an agent over ACP, and no words reach the agent", async () => {
  const user = userEvent.setup();
  const asked: SettingChange[] = [];
  const { messages, view } = await renderAnAgentOverAcp(async (input) => {
    asked.push(input);
    return { outcome: "set", ...changeOf(input) };
  });
  view.frame(commandsFrame(2, LISTED_SWITCHES));

  for (const typed of ["/effort high", " /model  OpenAI/model-c "]) {
    await type(user, composerInput(), typed);
    await waitFor(() => expect(sendHeld()).toBe(false));
    await user.click(sendButton());
    await waitFor(() => expect(composerInput().value).toBe(""));
  }
  await waitFor(() => expect(asked).toEqual([{ thinking: "high" }, { model: "openai/model-c" }]));
  expect(messages).not.toHaveBeenCalled();
  view.frame(
    settingsFrame(3, {
      model: "openai/model-c",
      settable: true,
      thinking: { level: "high", levels: ["auto", "low", "high"] },
    })
  );
  await waitFor(() => expect(picker("Model").textContent).toBe("openai/model-c"));
  expect(picker("Thinking level").textContent).toBe("high");
  expect(screen.queryByTestId("agent-switch-status")).not.toBeInTheDocument();
});

test("a typed value that an agent over ACP does not offer is sent nowhere and stays in the box", async () => {
  const user = userEvent.setup();
  const { changes, messages, view } = await renderAnAgentOverAcp(async (input) => ({
    outcome: "set",
    ...changeOf(input),
  }));
  view.frame(commandsFrame(2, LISTED_SWITCHES));
  await type(user, composerInput(), "/effort lowest");
  await user.click(sendButton());
  expect((await screen.findByTestId("agent-switch-status")).textContent).toBe(
    "Nothing was sent. The agent has no thinking level lowest. It offers auto, low, high."
  );
  expect(composerInput().value).toBe("/effort lowest");
  expect(changes).not.toHaveBeenCalled();
  expect(messages).not.toHaveBeenCalled();

  await type(user, composerInput(), "/effort low");
  await user.click(sendButton());
  await waitFor(() => expect(changes).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(screen.queryByTestId("agent-switch-status")).not.toBeInTheDocument());
  expect(composerInput().value).toBe("");
});

for (const [fate, line, words, answer] of [
  [
    "refused",
    "agent-switch-status",
    "The agent did not change it: No such level",
    async (input: SettingChange) => ({
      outcome: "refused" as const,
      reason: "No such level",
      ...changeOf(input),
    }),
  ],
  [
    "answered by nobody",
    "agent-send-error",
    "The change reached no session. Nothing changed.",
    async () => {
      throw new ApiError(409, {
        cause: "no_responder",
        code: "AGENT_NO_ANSWER",
        error: "no answer",
      });
    },
  ],
] as const) {
  test(`a typed change that is ${fate} comes back into the box, unless new words stand there`, async () => {
    const user = userEvent.setup();
    const gate = Promise.withResolvers<void>();
    let asked = 0;
    await renderAnAgentOverAcp(async (input) => {
      asked += 1;
      if (asked > 1) await gate.promise;
      return answer(input);
    });
    await type(user, composerInput(), "/effort low");
    await user.click(sendButton());
    await waitFor(() => expect(screen.getByTestId(line).textContent).toBe(words));
    expect(asked).toBe(1);
    expect(composerInput().value).toBe("/effort low");

    await waitFor(() => expect(sendHeld()).toBe(false));
    await user.click(sendButton());
    await waitFor(() => expect(asked).toBe(2));
    expect(composerInput().value).toBe("");
    await type(user, composerInput(), "and then run the tests");
    gate.resolve();
    await waitFor(() => expect(screen.getByTestId(line).textContent).toBe(words));
    expect(composerInput().value).toBe("and then run the tests");
  });
}

test("words that only begin as a switch, and a switch for a session with a plugin, go as a message", async () => {
  const user = userEvent.setup();
  const { changes, messages, view } = await renderAnAgentOverAcp(async (input) => ({
    outcome: "set",
    ...changeOf(input),
  }));
  const sent = async (body: string, count: number) => {
    await type(user, composerInput(), body);
    await waitFor(() => expect(sendHeld()).toBe(false));
    await user.click(sendButton());
    await waitFor(() => expect(messages).toHaveBeenCalledTimes(count));
    expect(messages.mock.calls.at(-1)?.[1].body).toBe(body);
  };
  await sent("/effort high and then run the tests", 1);
  await sent("/model", 2);
  view.frame(settingsFrame(3));
  await waitFor(() => expect(screen.getByTestId("agent-settings-notice")).toBeTruthy());
  await sent("/effort high", 3);
  expect(changes).not.toHaveBeenCalled();
});

test("an agent over ACP that refuses a change says why, and the header keeps its values", async () => {
  const user = userEvent.setup();
  await renderAnAgentOverAcp(async (input) => ({
    outcome: "refused",
    reason: "No API key for openai/model-c",
    ...changeOf(input),
  }));
  await pickIn(user, () => picker("Model"), "openai/model-c");
  await waitFor(() =>
    expect(screen.getByTestId("agent-switch-status").textContent).toBe(
      "The agent did not change it: No API key for openai/model-c"
    )
  );
  expect(picker("Model").textContent).toBe("anthropic/model-a");
  expect(held(picker("Model"))).toBe(false);
});

for (const [cause, words] of [
  [
    "timeout",
    "The session did not answer the change. The header shows the model and thinking level it last reported.",
  ],
  ["no_responder", "The change reached no session. Nothing changed."],
] as const) {
  test(`a change that nobody answers (${cause}) says so and frees the pickers`, async () => {
    const user = userEvent.setup();
    const { changes } = await renderAnAgentOverAcp(async () => {
      throw new ApiError(409, { cause, code: "AGENT_NO_ANSWER", error: "no answer" });
    });
    await pickIn(user, () => picker("Thinking level"), "low");
    expect((await screen.findByTestId("agent-send-error")).textContent).toBe(words);
    expect(screen.queryByTestId("agent-switch-status")).not.toBeInTheDocument();
    expect(held(picker("Thinking level"))).toBe(false);
    expect(picker("Thinking level").textContent).toBe("auto");
    expect(changes).toHaveBeenCalledTimes(1);
  });
}

const stoppedSwitch = (stopped: Error) =>
  stoppedWriteNote("the switch", "sent", {
    anew: "Picking a model or thinking level again sends a new switch.",
    stopped,
  });

test("a switch whose key has run out says so, and frees the pickers", async () => {
  const createAgentMessage = answerDirectPosts().mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
  );
  spies.push(createAgentMessage);
  await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);

  await onFakeClock(async () => {
    await pickModelOnFakeClock("anthropic/model-b");
    await tick(0);
    expect(createAgentMessage).toHaveBeenCalledTimes(1);

    await jump(IDEMPOTENCY_KEY_TTL_MS);
    expect(screen.getByTestId("agent-send-error").textContent).toBe(
      stoppedSwitch(new SendStoppedError())
    );
    expect(held(picker("Model"))).toBe(false);
  });
});

test.each(lateEndings)(
  "a switch %s says picking again sends a new switch",
  async (_ending, { end, stopped }) => {
    const createAgentMessage = answerDirectPosts().mockRejectedValue(
      new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
    );
    spies.push(createAgentMessage);
    const view = renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: [settingsFrame(1), commandsFrame(2, SWITCHES)],
    });
    await screen.findByRole("combobox", { name: "Model" });

    await onFakeClock(async () => {
      await pickModelOnFakeClock("anthropic/model-b");
      await end(view, createAgentMessage);
      expect(screen.getByTestId("agent-send-error").textContent).toBe(stoppedSwitch(stopped));
      expect(held(picker("Model"))).toBe(false);
    });
  }
);

const MID_TURN = [
  assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Working", undefined, true),
];

interface RewindAsk {
  readonly cursor: string;
  readonly seq: number;
}

function acpUserFrame(seq: number, text: string, takeBackCursor?: string, id = "sami") {
  const frame = userFrame(seq, Date.parse("2026-12-31T09:00:00Z") + seq, text);
  return {
    ...frame,
    message: {
      ...frame.message,
      author: { id, kind: "user" },
      ...(takeBackCursor === undefined ? {} : { takeBackCursor }),
    },
  } as const satisfies AgentStreamFrame;
}

function takeBackButtons(): HTMLElement[] {
  return within(screen.getByTestId("agent-thread")).queryAllByRole("button", {
    name: /^Take back/,
  });
}

function takeBackDialog(): HTMLElement {
  return screen.getByRole("dialog", { name: "Take this message back?" });
}

const LAUNCHER_LOG = "log:log-1";

const TO_TAKE_BACK = [
  acpUserFrame(1, "The first message"),
  acpUserFrame(4, "Delete the old branch", "before:4"),
  assistantFrame(5, Date.parse("2026-12-31T09:00:00Z") + 5, "It is deleted."),
  acpUserFrame(7, "And the tag", "before:7", "ana"),
];

function renderAConversationToTakeBack(
  answer: () => Promise<{ outcome: "taken_back" | "refused"; reason?: string } | null>,
  messages: AgentConversationRead[] = [],
  replay: AgentStreamFrame[] = TO_TAKE_BACK
) {
  const asked: [string, RewindAsk][] = [];
  spies.push(
    answerRoute<
      (session: string, input: RewindAsk) => Promise<{ outcome: string; reason?: string } | null>
    >("POST", "/api/v2/agents/*/rewinds").mockImplementation((session, input) => {
      asked.push([session, input]);
      return answer();
    })
  );
  const view = renderLiveView({
    agentState: {},
    conversation: LAUNCHER_LOG,
    messages,
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay,
  });
  return { asked, view };
}

test("a person takes a message back after the page has said what goes with it", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ outcome: "taken_back" }>();
  const { asked } = renderAConversationToTakeBack(() => answer.promise);
  await waitFor(() =>
    expect(takeBackButtons().map((button) => button.getAttribute("aria-label"))).toEqual([
      "Take back: Delete the old branch",
      "Take back: And the tag",
    ])
  );
  const [first] = takeBackButtons();
  if (first === undefined) throw new Error("no Take back button");
  await user.click(first);
  expect(takeBackDialog().textContent).toContain(
    "This message and everything after it leave the conversation, also 1 later message from a person. The turn stops. What the agent has changed or sent stays."
  );
  expect(asked).toEqual([]);

  await user.click(within(takeBackDialog()).getByRole("button", { name: "Take back" }));
  expect(asked).toEqual([[SESSION, { cursor: "before:4", seq: 7 }]]);
  expect(within(takeBackDialog()).getByRole("button", { name: "Taking back…" })).toBeDefined();
  answer.resolve({ outcome: "taken_back" });
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  expect(screen.getByTestId("agent-live-announcer")).toHaveTextContent(
    "The message was taken back."
  );
});

const AFTER_THE_DROP = [acpUserFrame(40, "And the branch of the test", "before:40", "ana")];
const UNLOADED = ", also later messages that this page may not have loaded";

test.each([
  { also: UNLOADED, button: 0, name: "a gap after the message", replay: AFTER_THE_DROP },
  { also: "", button: 2, name: "a gap before the message", replay: AFTER_THE_DROP },
  {
    also: UNLOADED,
    button: 0,
    name: "a replay that holds no message",
    replay: [commandResult(40, Date.parse("2026-12-31T09:00:00Z") + 40, false, "done")],
  },
  {
    also: ", also 1 later message from a person",
    button: 0,
    name: "a replay of the same rows",
    replay: TO_TAKE_BACK,
  },
])("the question after a lost socket tells of $name", async ({ also, button, replay }) => {
  const user = userEvent.setup();
  renderAConversationToTakeBack(async () => ({ outcome: "taken_back" }));
  await waitFor(() => expect(takeBackButtons()).toHaveLength(2));
  await replayAfterDrop(replay, undefined, LAUNCHER_LOG);
  await user.click(takeBackButtons()[button] as HTMLElement);
  expect(takeBackDialog().textContent).toContain(
    `everything after it leave the conversation${also}. The turn stops.`
  );
});

test("a message that comes while the question is open is taken back only after a refusal named it", async () => {
  const user = userEvent.setup();
  const answers = [
    { outcome: "refused" as const, reason: "Somebody else wrote to the agent after that." },
    { outcome: "taken_back" as const },
  ];
  const { asked, view } = renderAConversationToTakeBack(async () => answers.shift() ?? null);
  await waitFor(() => expect(takeBackButtons()).toHaveLength(2));
  await user.click(takeBackButtons()[0] as HTMLElement);
  view.frame(acpUserFrame(9, "Wait for me", undefined, "ana"));
  await waitFor(() =>
    expect(takeBackDialog().textContent).toContain("also 2 later messages from people")
  );
  const yes = () => within(takeBackDialog()).getByRole("button", { name: "Take back" });
  await user.click(yes());
  expect((await within(takeBackDialog()).findByRole("alert")).textContent).toBe(
    "Somebody else wrote to the agent after that."
  );
  await user.click(yes());
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  expect(asked.map(([, { seq }]) => seq)).toEqual([7, 9]);
});

test("a message that was taken back without its mark says so until a person closes it", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ outcome: "taken_back"; reason: string }>();
  const { view } = renderAConversationToTakeBack(() => answer.promise);
  await waitFor(() => expect(takeBackButtons()).toHaveLength(2));
  await user.click(takeBackButtons()[0] as HTMLElement);
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Take back" }));
  view.frame({ kind: "conversation-cleared", seq: 90, v: 1 });
  answer.resolve({ outcome: "taken_back", reason: "Dispatch could not mark the messages." });
  const said = await screen.findByRole("dialog", { name: "The message was taken back" });
  expect(said).toHaveTextContent("Dispatch could not mark the messages.");
  await user.click(within(said).getByRole("button", { name: "Close" }));
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
});

test("Cancel leaves a message where it is", async () => {
  const user = userEvent.setup();
  const { asked } = renderAConversationToTakeBack(async () => ({ outcome: "taken_back" }));
  await waitFor(() => expect(takeBackButtons()).toHaveLength(2));
  const last = takeBackButtons()[1];
  if (last === undefined) throw new Error("no second Take back button");
  await user.click(last);
  expect(takeBackDialog().textContent).toContain(
    "This message and everything after it leave the conversation. The turn stops."
  );
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Cancel" }));
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  expect(asked).toEqual([]);
});

test("after Cancel a request that found no room is not sent again", async () => {
  const user = userEvent.setup();
  let full = true;
  const { asked } = renderAConversationToTakeBack(async () => {
    if (full) throw new ApiError(503, { code: "STREAM_UNAVAILABLE" });
    return { outcome: "taken_back" };
  });
  await waitFor(() => expect(takeBackButtons()).toHaveLength(2));
  const [first, second] = takeBackButtons() as [HTMLElement, HTMLElement];
  await user.click(first);
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Take back" }));
  await waitFor(() => expect(asked).toHaveLength(1));
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Cancel" }));
  full = false;
  await user.click(second);
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Take back" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument(), {
    timeout: 4 * FIRST_BACKOFF_MS,
  });
  expect(asked.map(([, { cursor }]) => cursor)).toEqual(["before:4", "before:7"]);
});

function reloadedClient(before: QueryClient): QueryClient {
  reloadKeepingWrites(() => {
    cleanup();
    writesOf(before).clear();
  });
  const client = newClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "sami" });
  return client;
}

test("after Cancel a request that found no room does not come back with a reload", async () => {
  const user = userEvent.setup();
  let full = true;
  const { asked, view } = renderAConversationToTakeBack(async () => {
    if (full) throw new ApiError(503, { code: "STREAM_UNAVAILABLE" });
    return { outcome: "taken_back" };
  });
  await waitFor(() => expect(takeBackButtons()).toHaveLength(2));
  await user.click(takeBackButtons()[0] as HTMLElement);
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Take back" }));
  await waitFor(() => expect(asked).toHaveLength(1));
  expect(keptWrites()).toHaveLength(1);
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Cancel" }));
  full = false;

  const reloaded = reloadedClient(view);
  await act(async () => {
    writesOf(reloaded).resume("sami");
    await new Promise((resolve) => setTimeout(resolve, 20));
  });
  expect(asked.map(([, { cursor }]) => cursor)).toEqual(["before:4"]);
  expect(keptWrites()).toEqual([]);
});

test("Cancel also ends a request to take a message back that a reload brought back", async () => {
  const user = userEvent.setup();
  let full = true;
  const { asked, view } = renderAConversationToTakeBack(async () => {
    if (full) throw new ApiError(503, { code: "STREAM_UNAVAILABLE" });
    return { outcome: "taken_back" };
  });
  await waitFor(() => expect(takeBackButtons()).toHaveLength(2));
  await user.click(takeBackButtons()[0] as HTMLElement);
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Take back" }));
  await waitFor(() => expect(asked).toHaveLength(1));

  const reloaded = reloadedClient(view);
  renderPage(reloaded, SESSION);
  const socket = sockets.latest();
  act(() => socket.open());
  answer(socket, [acpUserFrame(4, "Delete the old branch", "before:4")]);
  await waitFor(() => expect(takeBackButtons()).toHaveLength(1));
  await act(async () => writesOf(reloaded).resume("sami"));
  await waitFor(() => expect(asked).toHaveLength(2));
  await user.click(takeBackButtons()[0] as HTMLElement);
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Cancel" }));
  full = false;
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 1.5 * FIRST_BACKOFF_MS));
  });
  expect(asked).toHaveLength(2);
  expect(writesOf(reloaded).rows()).toEqual([]);
  expect(keptWrites()).toEqual([]);
});

test("a refusal that comes after Cancel does not open the question again", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ outcome: "refused"; reason: string }>();
  const { asked } = renderAConversationToTakeBack(() => answer.promise);
  await waitFor(() => expect(takeBackButtons()).toHaveLength(2));
  await user.click(takeBackButtons()[0] as HTMLElement);
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Take back" }));
  await waitFor(() => expect(asked).toHaveLength(1));
  await user.click(within(takeBackDialog()).getByRole("button", { name: "Cancel" }));
  await act(async () => {
    answer.resolve({ outcome: "refused", reason: "Somebody else wrote to the agent after that." });
    await new Promise((resolve) => setTimeout(resolve, 20));
  });
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
});

test("the question goes away with its message when the conversation starts anew", async () => {
  const { asked, view } = renderAConversationToTakeBack(async () => ({ outcome: "taken_back" }));
  await waitFor(() => expect(takeBackButtons()).toHaveLength(2));
  await userEvent.setup().click(takeBackButtons()[0] as HTMLElement);
  expect(takeBackDialog()).toBeInTheDocument();
  view.frame({ kind: "conversation-cleared", seq: 90, v: 1 });
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  expect(asked).toEqual([]);
});

const NO_ANSWER_TO_TAKE_BACK = (cause: string) => async () => {
  throw new ApiError(409, { cause, code: "AGENT_NO_ANSWER", error: "no answer" });
};

for (const [name, answer, words] of [
  [
    "the agent refuses",
    async () => ({
      outcome: "refused" as const,
      reason: "Somebody else wrote to the agent after that.",
    }),
    "Somebody else wrote to the agent after that.",
  ],
  [
    "the agent does not answer",
    NO_ANSWER_TO_TAKE_BACK("timeout"),
    "The session did not answer. The message may still be taken back.",
  ],
  [
    "no session gets the request",
    NO_ANSWER_TO_TAKE_BACK("no_responder"),
    "The request reached no session. Nothing was taken back.",
  ],
  [
    "Dispatch has made the request and lost its answer",
    async () => null,
    "The session did not answer. The message may still be taken back.",
  ],
] as const) {
  test(`the dialog says why a message is not taken back when ${name}`, async () => {
    const user = userEvent.setup();
    const { asked } = renderAConversationToTakeBack(answer);
    await waitFor(() => expect(takeBackButtons()).toHaveLength(2));
    const [first] = takeBackButtons();
    if (first === undefined) throw new Error("no Take back button");
    await user.click(first);
    await user.click(within(takeBackDialog()).getByRole("button", { name: "Take back" }));
    expect((await within(takeBackDialog()).findByRole("alert")).textContent).toBe(words);
    await user.click(within(takeBackDialog()).getByRole("button", { name: "Cancel" }));
    await user.click(first);
    expect(within(takeBackDialog()).queryByRole("alert")).not.toBeInTheDocument();
    expect(asked).toHaveLength(1);
  });
}

test("a message that Dispatch stores can be taken back too, and only while the agent answers", async () => {
  const frame = acpUserFrame(4, "Delete the old branch", "before:4");
  const { view } = renderAConversationToTakeBack(
    async () => ({ outcome: "taken_back" }),
    [{ message: message("m1", "Delete the old branch"), replies: [] }],
    [{ ...frame, message: { ...frame.message, dispatchMessageId: "m1" } }]
  );
  await waitFor(() => expect(takeBackButtons()).toHaveLength(1));
  await waitFor(() => expect(screen.getAllByTestId("agent-message-user")).toHaveLength(1));
  expect(takeBackButtons()).toHaveLength(1);
  view.frame({ ...RUNNING_TURN, silent: true });
  await waitFor(() => expect(takeBackButtons()).toHaveLength(0));
  view.frame({ ...RUNNING_TURN, seq: RUNNING_TURN.seq + 1 });
  await waitFor(() => expect(takeBackButtons()).toHaveLength(1));
  view.respond(false);
  await waitFor(() => expect(takeBackButtons()).toHaveLength(0));
});

function composer(): HTMLElement {
  return screen.getByTestId("agent-composer");
}

function composerHint(): string {
  return within(composer()).getByTestId("agent-composer-hint").textContent ?? "";
}

function composerInput(): HTMLTextAreaElement {
  return within(composer()).getByRole("textbox") as HTMLTextAreaElement;
}

function sendButton(name = "Send"): HTMLButtonElement {
  return within(composer()).getByRole("button", { name }) as HTMLButtonElement;
}

function sendHeld(): boolean {
  return heldNotDisabled(sendButton(), "Send");
}

async function statesRead(client: QueryClient): Promise<void> {
  await waitFor(() =>
    expect(
      client.getQueriesData({ queryKey: ["agent-states"] }).flatMap(([, rows]) => rows)
    ).toEqual([expect.objectContaining({ session_id: SESSION })])
  );
  await act(async () => {});
}

async function modeSettled(expected: MessageDeliveryMode): Promise<HTMLTextAreaElement> {
  const mode = await screen.findByRole("combobox", { name: "Delivery mode" });
  await waitFor(() => expect(mode.textContent).toBe(MODE_LABELS[expected]));
  return composerInput();
}

async function pickMode(user: UserEvent, mode: MessageDeliveryMode): Promise<void> {
  await user.click(screen.getByRole("combobox", { name: "Delivery mode" }));
  const list = await screen.findByRole("listbox", { name: "Delivery modes" });
  await user.click(within(list).getByRole("option", { name: MODE_LABELS[mode] }));
  await modeSettled(mode);
}

async function modesOffered(): Promise<(string | null)[]> {
  const user = userEvent.setup();
  await user.click(await screen.findByRole("combobox", { name: "Delivery mode" }));
  const list = await screen.findByRole("listbox", { name: "Delivery modes" });
  const offered = within(list)
    .getAllByRole("option")
    .map((option) => option.textContent);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());
  return offered;
}

async function midTurnShown(): Promise<void> {
  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Working");
}

function acceptSends() {
  const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
    async (_session, input) => storedPost("sent", input.body)
  );
  spies.push(createAgentMessage);
  return createAgentMessage;
}

interface HeldSend {
  resolve: (sent: Message) => void;
  reject: (reason: Error) => void;
}

function holdSends() {
  const held: HeldSend[] = [];
  const createAgentMessage = answerDirectPosts().mockImplementation(() => {
    const answer = Promise.withResolvers<CommentWithTrees>();
    held.push({ reject: answer.reject, resolve: (sent) => answer.resolve(movedMessage(sent)) });
    return answer.promise;
  });
  spies.push(createAgentMessage);
  return { createAgentMessage, held };
}

async function switchTo(
  user: UserEvent,
  title: "Planner" | "Reviewer"
): Promise<HTMLTextAreaElement> {
  await user.click(screen.getByRole("link", { name: `Switch to ${title}` }));
  await screen.findByRole("heading", { level: 1, name: new RegExp(title) });
  return composerInput();
}

test("Send stays pressable while the session is mid-turn, and a click sends at once as Send", async () => {
  const user = userEvent.setup();
  const createAgentMessage = acceptSends();
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: MID_TURN,
  });
  const input = await modeSettled("steer");
  await midTurnShown();

  await type(user, input, "try the other branch");
  const send = sendButton();
  expect(send).not.toHaveAttribute("disabled");
  expect(send).not.toHaveAttribute("aria-disabled");
  await user.click(send);
  await waitFor(() =>
    expect(sentAttempts(createAgentMessage)).toContainEqual([
      SESSION,
      { body: "try the other branch", delivery: "steer" },
      keyedAttempt,
      DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
    ])
  );
});

test("Enter sends while the session is mid-turn", async () => {
  const user = userEvent.setup();
  const createAgentMessage = acceptSends();
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: MID_TURN,
  });
  const input = await modeSettled("steer");
  await midTurnShown();

  await type(user, input, "stop after this file");
  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(sentAttempts(createAgentMessage)).toContainEqual([
      SESSION,
      { body: "stop after this file", delivery: "steer" },
      keyedAttempt,
      DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
    ])
  );
});

test("Send carries a message that opens with indented code with its indent, and whitespace alone sends nothing", async () => {
  const user = userEvent.setup();
  const createAgentMessage = acceptSends();
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const input = await modeSettled("steer");

  await type(user, input, " \n\t\n ");
  await user.click(sendButton());
  await type(user, input, "\n    code\n1) b  \n");
  await user.click(sendButton());
  await waitFor(() =>
    expect(sentAttempts(createAgentMessage)).toEqual([
      [
        SESSION,
        { body: "\n    code\n1) b  \n", delivery: "steer" },
        keyedAttempt,
        DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
      ],
    ])
  );
});

test("Send carries a command or a shell command that opens after whitespace without the whitespace", async () => {
  const user = userEvent.setup();
  const createAgentMessage = acceptSends();
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const input = await modeSettled("steer");

  await type(user, input, " /compact");
  await user.click(sendButton());
  await type(user, input, " !ls");
  await user.click(sendButton());
  await waitFor(() =>
    expect(sentAttempts(createAgentMessage)).toEqual([
      [
        SESSION,
        { body: "/compact", delivery: "steer" },
        keyedAttempt,
        DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
      ],
      [
        SESSION,
        { body: "!ls", delivery: "steer" },
        keyedAttempt,
        DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
      ],
    ])
  );
});

test("with an empty box Send is refused, says why on screen, and sends nothing", async () => {
  const user = userEvent.setup();
  const createAgentMessage = acceptSends();
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const input = await modeSettled("steer");

  const send = sendButton();
  expect(send).toHaveAttribute("aria-disabled", "true");
  expect(send).not.toHaveAttribute("disabled");
  expect(send.title).toBe("Type a message first.");
  const description = (send.getAttribute("aria-describedby") ?? "")
    .split(" ")
    .map((id) => document.getElementById(id)?.textContent ?? "")
    .join(" ");
  expect(description).toBe("Type a message first.");
  expect(
    within(composer())
      .getAllByText("Type a message first.")
      .filter((line) => !line.classList.contains("sr-only"))
  ).toHaveLength(0);

  await onFakeClock(async () => {
    const user = userOnFakeClock();
    await user.click(send);
    await user.click(input);
    await user.keyboard("{Enter}");
    await jump(50);
  });
  expect(createAgentMessage).not.toHaveBeenCalled();
  await waitFor(() =>
    expect(
      within(composer())
        .getAllByText("Type a message first.")
        .filter((line) => !line.classList.contains("sr-only"))
    ).toHaveLength(1)
  );

  await type(user, input, "now with words");
  await waitFor(() => expect(sendButton()).not.toHaveAttribute("aria-disabled"));
  expect(sendButton()).not.toHaveAttribute("aria-describedby");
  expect(composerHint()).toBe("");
  expect(within(composer()).queryByText("Type a message first.")).not.toBeInTheDocument();
});

test("the live view's send waits for a pasted picture still uploading, by Send and by Enter", async () => {
  answerAgentPictures();
  const user = userEvent.setup();
  const createAgentMessage = acceptSends();
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  spies.push(
    spyOn(api, "uploadArtifact").mockImplementation(async () => {
      await landed;
      return {
        artifact: { kind: "image", name: "shot.png", slug: "shot-png" },
        version: { number: 1 },
      } as never;
    })
  );
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const input = await modeSettled("steer");

  await type(user, input, "Look");
  const file = new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" });
  // user-event's paste carries text, never files.
  fireEvent.paste(input, { clipboardData: { files: [file] } });

  const send = (await within(composer()).findByRole("button", {
    name: "Uploading file…",
  })) as HTMLButtonElement;
  expect(heldNotDisabled(send, "Send")).toBe(true);
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    await user.click(send);
    await user.click(input);
    await user.keyboard("{Enter}");
    await jump(50);
  });
  expect(createAgentMessage).not.toHaveBeenCalled();
  expect(composerInput().value).toBe("Look");
  expect(within(composer()).getByRole("status").textContent).toBe("Uploading file…");

  land();
  const body = `Look ![shot.png](dispatch://agent/${SESSION}/artifact/shot-png@v1)`;
  await waitFor(() => expect(composerInput().value).toBe(body));
  await user.click(composerInput());
  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(sentAttempts(createAgentMessage)).toContainEqual([
      SESSION,
      { body, delivery: "steer" },
      keyedAttempt,
      DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
    ])
  );
});

test("a refused send keeps the message on screen and says why", async () => {
  const user = userEvent.setup();
  spies.push(
    spyOn(api, "createDirectPost").mockRejectedValue(
      new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" })
    )
  );
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const input = await modeSettled("steer");

  await type(user, input, "try the other branch");
  await user.click(sendButton());
  expect((await screen.findByTestId("agent-send-error")).textContent).toBe(
    "Could not send: Dispatch refused it"
  );
  const held = screen.getByTestId("agent-send-held");
  expect(within(held).getByText("Your message")).toBeTruthy();
  expect(within(held).getByText("try the other branch")).toBeTruthy();
  expect(composerInput().value).toBe("");
});

test("a held message reads as the message it becomes, never as the source typed", async () => {
  const user = userEvent.setup();
  spies.push(
    spyOn(api, "createDirectPost").mockRejectedValue(
      new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" })
    )
  );
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const input = await modeSettled("steer");

  await type(user, input, "try the **other** branch");
  await user.click(sendButton());
  await screen.findByTestId("agent-send-error");
  const held = screen.getByTestId("agent-send-held");
  await waitFor(() => expect(held.querySelector("strong")?.textContent).toBe("other"));
  expect(held.textContent).not.toContain("**");
});

test("a refusal that lands after switching sessions stays with the session that sent it, not the one on screen", async () => {
  const user = userEvent.setup();
  const { createAgentMessage, held } = holdSends();
  renderLiveView({
    agentState: {},
    messages: [],
    other: {},
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const input = await modeSettled("steer");

  await type(user, input, "hold this");
  await user.click(sendButton());
  await waitFor(() =>
    expect(createAgentMessage).toHaveBeenCalledWith(
      SESSION,
      { body: "hold this", delivery: "steer" },
      keyedAttempt
    )
  );

  const other = await switchTo(user, "Reviewer");
  await type(user, other, "Reviewer's own words");
  expect(sendButton()).not.toHaveAttribute("disabled");
  await onFakeClock(async () => {
    await act(async () => {
      held[0]?.reject(new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" }));
    });
    await jump(50);
  });
  expect(composerInput().value).toBe("Reviewer's own words");
  expect(screen.queryByTestId("agent-send-error")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument();

  await switchTo(user, "Planner");
  expect((await screen.findByTestId("agent-send-error")).textContent).toBe(
    "Could not send: Dispatch refused it"
  );
  const turn = screen.getByTestId("agent-send-held");
  expect(within(turn).getByText("Your message")).toBeTruthy();
  expect(within(turn).getByText("hold this")).toBeTruthy();
});

test("a send pressed while another is out waits its turn, and a refused one is retried at the back", async () => {
  const user = userEvent.setup();
  const { createAgentMessage, held } = holdSends();
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const input = await modeSettled("steer");
  const refusal = new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" });

  await type(user, input, "first");
  await user.click(sendButton());
  await waitFor(() =>
    expect(createAgentMessage).toHaveBeenCalledWith(
      SESSION,
      { body: "first", delivery: "steer" },
      keyedAttempt
    )
  );
  await type(user, composerInput(), "second");
  expect(sendButton()).not.toHaveAttribute("aria-disabled");
  expect(composerHint()).toBe("");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.getAllByTestId("agent-send-held")).toHaveLength(2));
  expect(createAgentMessage).toHaveBeenCalledTimes(1);

  await act(async () => {
    held[0]?.reject(refusal);
  });
  await screen.findByTestId("agent-send-error");
  await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(2));
  expect(createAgentMessage).toHaveBeenLastCalledWith(
    SESSION,
    { body: "second", delivery: "steer" },
    keyedAttempt
  );

  await user.click(
    within(screen.getAllByTestId("agent-send-held")[0] as HTMLElement).getByRole("button", {
      name: "Retry",
    })
  );
  await act(async () => {
    held[1]?.resolve(message("sent", "second"));
  });
  await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(3));
  expect(createAgentMessage).toHaveBeenLastCalledWith(
    SESSION,
    { body: "first", delivery: "steer" },
    keyedAttempt
  );
  await act(async () => {
    held[2]?.reject(refusal);
  });
  await screen.findByTestId("agent-send-error");
  expect(screen.getAllByTestId("agent-send-held")).toHaveLength(1);
  await user.click(
    within(screen.getByTestId("agent-send-held")).getByRole("button", { name: "Retry" })
  );
  await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(4));
  await act(async () => {
    held[3]?.resolve(message("sent", "first"));
  });
  await waitFor(() => expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument());
});

test("a draft stays with its session across a switch to another", async () => {
  const user = userEvent.setup();
  renderLiveView({
    agentState: {},
    messages: [],
    other: {},
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const input = await modeSettled("steer");

  await type(user, input, "draft for the planner");
  const other = await switchTo(user, "Reviewer");
  expect(other.value).toBe("");
  const back = await switchTo(user, "Planner");
  expect(back.value).toBe("draft for the planner");
});

test("a draft outlives the view it was written in and comes back when it wakes", async () => {
  const user = userEvent.setup();
  const queryClient = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  await type(user, await modeSettled("steer"), "half a question for the planner");

  cleanup();
  expect(screen.queryByTestId("agent-conversation")).not.toBeInTheDocument();

  renderPage(queryClient, SESSION, { sidebar: true });
  expect((await modeSettled("steer")).value).toBe("half a question for the planner");
});

test("a pending switch holds its own session's Send, and a send out on another holds nothing there", async () => {
  const user = userEvent.setup();
  const { createAgentMessage, held: answers } = holdSends();
  const send = spyOn(api, "send");
  renderLiveView({
    agentState: {},
    messages: [],
    other: {},
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [settingsFrame(1), commandsFrame(2, SWITCHES)],
  });
  await screen.findByRole("combobox", { name: "Model" });
  await modeSettled("steer");

  await pickIn(user, () => picker("Model"), "anthropic/model-b");
  await waitFor(() =>
    expect(createAgentMessage).toHaveBeenCalledWith(
      SESSION,
      { body: "/model anthropic/model-b", connected_only: true, delivery: "steer" },
      keyedAttempt
    )
  );
  await waitFor(() => expect(sendHeld()).toBe(true));
  const wait = "Waiting for the session to answer the switch…";
  const describedBy = (sendButton().getAttribute("aria-describedby") ?? "")
    .split(" ")
    .map((id) => document.getElementById(id)?.textContent ?? "")
    .join(" ");
  expect(describedBy).toBe(wait);
  expect(within(composer()).queryByText("Type a message first.")).not.toBeInTheDocument();
  await type(user, composerInput(), "and then run the tests");
  expect(sendHeld()).toBe(true);
  expect(within(composer()).getByText(wait)).toBeTruthy();
  expect(composerHint()).toBe(wait);
  await onFakeClock(async () => {
    const clockUser = userOnFakeClock();
    await clockUser.keyboard("{Enter}");
    await clockUser.click(sendButton());
    await jump(50);
  });
  expect(createAgentMessage).toHaveBeenCalledTimes(1);

  const other = await switchTo(user, "Reviewer");
  await type(user, other, "review the diff");
  await waitFor(() => expect(sendHeld()).toBe(false));
  await user.click(sendButton());
  await waitFor(() =>
    expect(createAgentMessage).toHaveBeenLastCalledWith(
      OTHER,
      { body: "review the diff", delivery: "steer" },
      keyedAttempt
    )
  );
  expect(agentMessageSources(send)).toStrictEqual([undefined, DISPATCH_LIVE_VIEW_MESSAGE_SOURCE]);
  await waitFor(() => expect(screen.getAllByTestId("agent-send-held")).toHaveLength(1));
  expect(sendButton()).toHaveAttribute("title", "Type a message first.");

  const back = await switchTo(user, "Planner");
  expect(back.value).toBe("and then run the tests");
  expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument();

  await onFakeClock(async () => {
    await act(async () => {
      answers[0]?.resolve(message("switch-1", "/model anthropic/model-b"));
      answers[1]?.resolve(message("sent", "review the diff"));
    });
    await jump(50);
  });
  await switchTo(user, "Reviewer");
  expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument();
  expect(sendButton()).toHaveAttribute("title", "Type a message first.");
});

for (const capabilities of [[], ["future-capability"]]) {
  test(`a session listing ${JSON.stringify(capabilities)} still takes a mid-turn send as an aside`, async () => {
    const user = userEvent.setup();
    const createAgentMessage = spyOn(api, "createDirectPost").mockImplementation(
      async (_session, input) =>
        storedPost("sent", input.body, {
          deliveries: [
            {
              ...messageDeliveryFields(),
              attempt: 1,
              created_at: "2026-09-27T21:16:15Z",
              delivery: input.delivery ?? "steer",
              envelope_id: null,
              error: `session ${SESSION} does not advertise ${input.delivery}`,
              message_id: "sent",
              reply_id: null,
              session_id: SESSION,
              state: "failed",
            },
          ],
        })
    );
    spies.push(createAgentMessage);
    renderLiveView({
      agentState: {},
      capabilities: [...capabilities],
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: MID_TURN,
    });
    await screen.findByTestId("agent-takes-no-messages");
    await midTurnShown();

    await type(user, composerInput(), "are you there?");
    const send = sendButton();
    expect(send).not.toHaveAttribute("disabled");
    expect(send).not.toHaveAttribute("aria-disabled");
    await user.click(send);
    await waitFor(() =>
      expect(sentAttempts(createAgentMessage)).toContainEqual([
        SESSION,
        { body: "are you there?", delivery: "aside" },
        keyedAttempt,
        DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
      ])
    );
    await waitFor(() => expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument());
    expect(screen.getByTestId("agent-takes-no-messages")).toBeTruthy();
  });
}

const COMMAND_LIST_TOP = 100;
const COMMAND_LIST_HEIGHT = 120;
const COMMAND_ROW_HEIGHT = 40;

// If this test fails because it is brittle, delete it.
test("the list keeping its highlighted command in view is the page's own move", async () => {
  const user = userEvent.setup();
  const input = await renderWithCommands(COMMANDS);
  await type(user, input, "/");
  await waitFor(() => expect(commandOptions()).toHaveLength(MODE_OPTIONS.length + 4));
  const list = screen.getByRole("listbox", { name: "Slash commands" });
  let scrolled = 0;
  list.style.overflowY = "auto";
  Object.defineProperty(list, "clientHeight", {
    configurable: true,
    get: () => COMMAND_LIST_HEIGHT,
  });
  Object.defineProperty(list, "scrollHeight", { configurable: true, get: () => 1_000 });
  Object.defineProperty(list, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = next;
    },
  });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this === list) {
      return {
        bottom: COMMAND_LIST_TOP + COMMAND_LIST_HEIGHT,
        height: COMMAND_LIST_HEIGHT,
        top: COMMAND_LIST_TOP,
      } as DOMRect;
    }
    const index = [...list.querySelectorAll('[role="option"]')].indexOf(this);
    const top = COMMAND_LIST_TOP + index * COMMAND_ROW_HEIGHT - scrolled;
    return index === -1
      ? ({ bottom: 0, height: 0, top: 0 } as DOMRect)
      : ({ bottom: top + COMMAND_ROW_HEIGHT, height: COMMAND_ROW_HEIGHT, top } as DOMRect);
  });
  spies.push(rect);

  await user.keyboard("{ArrowDown}".repeat(3));

  await waitFor(() => expect(list.scrollTop).toBe(COMMAND_ROW_HEIGHT * 4 - COMMAND_LIST_HEIGHT));
  expect(thePageLeftItThere(list)).toBe(true);

  list.scrollTop = 20;
  expect(thePageLeftItThere(list)).toBe(false);
});

test("the live view marks an edited issue message and reads a deleted one as deleted", async () => {
  renderLiveView({
    agentState: {},
    messages: [
      {
        message: message("m1", "Bob on the issue: ship it?", {
          author: { id: "bob", kind: "user" },
          edited_at: "2026-09-27T21:19:10Z",
          issue_key: "CORE-1",
        }),
        replies: [],
      },
      {
        message: message("m2", "", {
          author: { id: "bob", kind: "user" },
          created_at: "2026-09-27T21:20:00Z",
          deleted_at: "2026-09-27T21:21:00Z",
          deleted_by: { id: "bob", kind: "user" },
          issue_key: "CORE-1",
        }),
        replies: [],
      },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });

  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Bob on the issue: ship it?");
  const others = within(thread).getAllByTestId("agent-message-other");
  expect(others[0]?.textContent).toContain("edited");
  await waitFor(() => expect(others[1]?.textContent).toContain("Deleted by bob"));
});

function answerPinWrites(): Mock<typeof api.putAgentState> {
  return answerAgentStates().mockImplementation(async (_session, input) =>
    input.pinned === true
      ? { pinned_at: "2026-09-27T22:00:00Z", unread_replies: 0 }
      : { unread_replies: 0 }
  );
}

test("the live view's header pins the session, and the rail lists it", async () => {
  const user = userEvent.setup();
  const putAgentState = answerPinWrites();
  renderLiveView({ agentState: {}, messages: [], putAgentState });

  const pin = await screen.findByRole("button", { name: "Pin Planner" });
  expect(
    screen.queryByRole("button", { name: "Unpin Planner from the sidebar" })
  ).not.toBeInTheDocument();

  await user.click(pin);

  await waitFor(() =>
    expect(screen.getByRole("button", { name: "Unpin Planner from the sidebar" })).toBeTruthy()
  );
  expect(screen.getByRole("button", { name: "Unpin Planner" })).toBeInTheDocument();
  expect(putAgentState).toHaveBeenCalledWith(SESSION, { pinned: true }, keyedAttempt);
});

test("the live view's header unpins the session, and the rail's row goes", async () => {
  const user = userEvent.setup();
  const putAgentState = answerPinWrites();
  renderLiveView({
    agentState: { [SESSION]: { pinned_at: "2026-09-27T21:00:00Z", unread_replies: 0 } },
    messages: [],
    putAgentState,
  });

  const unpin = await screen.findByRole("button", { name: "Unpin Planner" });
  await screen.findByRole("button", { name: "Unpin Planner from the sidebar" });

  await user.click(unpin);

  await waitFor(() =>
    expect(
      screen.queryByRole("button", { name: "Unpin Planner from the sidebar" })
    ).not.toBeInTheDocument()
  );
  expect(screen.getByRole("button", { name: "Pin Planner" })).toBeInTheDocument();
  expect(putAgentState).toHaveBeenCalledWith(SESSION, { pinned: false }, keyedAttempt);
});

function contextFrame(seq: number, tokens: number, contextWindow: number): AgentStreamFrame {
  return { contextWindow, kind: "context", seq, tokens, v: 1 };
}

function clearedFrame(seq: number): AgentStreamFrame {
  return { kind: "context-cleared", seq, v: 1 };
}

const FOOTER_PARTS = [
  "agent-delivery-picker",
  "agent-footer-machine",
  "agent-footer-dir",
  "agent-model-picker",
  "agent-thinking-picker",
  "agent-context-ring",
];

function footerParts(): string[] {
  return [...screen.getByTestId("agent-composer-footer").querySelectorAll("[data-testid]")]
    .map((part) => part.getAttribute("data-testid") ?? "")
    .filter((id) => FOOTER_PARTS.includes(id));
}

test("the row under the message box names the machine label its session's launch named", async () => {
  renderLiveView({
    agentState: {},
    agents: [{ ...agent, host: "example-pod-a", machine_label: "example-devpods" }],
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });

  const machine = await screen.findByTestId("agent-footer-machine");
  expect(machine.textContent).toBe("example-devpods (example-pod-a)");
  expect(machine.getAttribute("title")).toBe(
    "The machine this session runs on: example-devpods (example-pod-a)"
  );
});

test("the row has no context ring until the session publishes its context figures", async () => {
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);

  expect(screen.queryByTestId("agent-context-ring")).toBeNull();
  expect(within(screen.getByTestId("agent-composer-footer")).queryByText(/%/)).toBeNull();

  view.frame(contextFrame(3, 120_000, 200_000));

  await waitFor(() =>
    expect(screen.getByTestId("agent-context-share").textContent).toBe("60% of the window")
  );
  expect(footerParts()).toEqual(FOOTER_PARTS);
});

test("a clearing frame takes the ring and its figures out of the row", async () => {
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);
  view.frame(contextFrame(3, 8_192, 32_768));
  await waitFor(() =>
    expect(screen.getByTestId("agent-context-share").textContent).toBe("25% of the window")
  );

  view.frame(clearedFrame(4));

  await waitFor(() => expect(screen.queryByTestId("agent-context-ring")).toBeNull());
  expect(within(screen.getByTestId("agent-composer-footer")).queryByText(/%/)).toBeNull();
  expect(footerParts()).toEqual(FOOTER_PARTS.filter((id) => id !== "agent-context-ring"));
});

test("a rebuild from a replay that cleared the window after its reading draws no ring", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [assistantFrame(1, at, "Before the rotation."), contextFrame(2, 8_192, 32_768)],
  });
  await waitFor(() =>
    expect(screen.getByTestId("agent-context-share").textContent).toBe("25% of the window")
  );

  const first = sockets.latest();
  act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
  const second = sockets.latest();
  act(() => second.open());
  answer(second, [
    assistantFrame(1, at, "Before the rotation."),
    contextFrame(2, 8_192, 32_768),
    clearedFrame(3),
  ]);

  await waitFor(() => expect(screen.queryByTestId("agent-context-ring")).toBeNull());
  expect(within(screen.getByTestId("agent-composer-footer")).queryByText(/%/)).toBeNull();
  expect(
    await within(screen.getByTestId("agent-thread")).findByText("Before the rotation.")
  ).toBeTruthy();
});

test("a clearing frame leaves the ring's open panel open and saying so, the next reading fills it, and a closed ring stays closed", async () => {
  const user = userEvent.setup();
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);
  view.frame(contextFrame(3, 8_192, 32_768));
  await waitFor(() => expect(screen.getByTestId("agent-context-ring")).toBeTruthy());
  await user.click(screen.getByTestId("agent-context-ring"));
  expect(screen.getByTestId("agent-context-popover")).toBeTruthy();

  view.frame(clearedFrame(4));

  await waitFor(() =>
    expect(screen.getByTestId("agent-context-share").textContent).toBe("No reading")
  );
  expect(screen.getByTestId("agent-context-ring")).toHaveAttribute("aria-expanded", "true");
  expect(screen.getByTestId("agent-context-popover").textContent).toContain(
    "The session is not reporting its context window now."
  );

  view.frame(contextFrame(5, 16_384, 32_768));

  await waitFor(() =>
    expect(screen.getByTestId("agent-context-share").textContent).toBe("50% of the window")
  );
  expect(screen.getByTestId("agent-context-popover").textContent).toContain(
    "16,384 of 32,768 tokens"
  );

  await user.click(screen.getByTestId("agent-context-ring"));
  expect(screen.queryByTestId("agent-context-popover")).not.toBeInTheDocument();
  view.frame(clearedFrame(6));
  await waitFor(() => expect(screen.queryByTestId("agent-context-ring")).toBeNull());
  view.frame(contextFrame(7, 8_192, 32_768));
  await waitFor(() =>
    expect(screen.getByTestId("agent-context-share").textContent).toBe("25% of the window")
  );
  expect(screen.getByTestId("agent-context-ring")).toHaveAttribute("aria-expanded", "false");
  expect(screen.queryByTestId("agent-context-popover")).not.toBeInTheDocument();
});

function OpenDialog(): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ onClose: () => undefined, open: true });
  return (
    <div aria-label="Search" ref={dialog.containerRef} role="dialog">
      <input aria-label="Search words" />
    </div>
  );
}

test("a dialog opened over the open panel of a ring with no reading gives the focus back to the row under the message box as it closes", async () => {
  const user = userEvent.setup();
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);
  view.frame(contextFrame(3, 8_192, 32_768));
  await waitFor(() => expect(screen.getByTestId("agent-context-ring")).toBeTruthy());
  await user.click(screen.getByTestId("agent-context-ring"));
  view.frame(clearedFrame(4));
  await waitFor(() =>
    expect(screen.getByTestId("agent-context-share").textContent).toBe("No reading")
  );
  expect(screen.getByTestId("agent-context-ring")).toHaveFocus();

  const dialog = render(<OpenDialog />);
  await waitFor(() => expect(screen.queryByTestId("agent-context-ring")).toBeNull());
  dialog.unmount();
  const row = screen.getByTestId("agent-composer-footer");
  expect(
    document.activeElement,
    `the dialog gave the focus to ${document.activeElement?.tagName}`
  ).toBe(row);
  expect(within(row).getByRole("combobox", { name: "Delivery mode" })).toBeVisible();
});

test("a line added to the last turn does not draw the turns above it again", async () => {
  const turn = (seq: number, text: string): AgentStreamFrame => ({
    kind: "message",
    message: {
      at: seq * 10,
      id: `a${seq * 10}`,
      parts: [
        { text, type: "text" },
        {
          argsText: "{}",
          startedAt: seq * 1_000,
          status: "completed",
          toolCallId: `call-${seq}`,
          toolName: "bash",
          type: "tool-call",
        },
      ],
      role: "assistant",
      streaming: false,
    },
    seq,
    v: 1,
  });
  const drawn = spyOn(activity, "spanWords");
  spies.push(drawn);
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [turn(1, "First turn"), turn(2, "Second turn"), turn(3, "Last turn")],
  });
  await screen.findByText("Last turn");
  await afterFrameAndTasks();
  const rowsDrawn = () => new Set(drawn.mock.calls.map(([startedAt]) => startedAt));
  expect(rowsDrawn()).toEqual(new Set([1_000, 2_000, 3_000]));
  drawn.mockClear();

  view.frame({ ...turn(3, "Last turn, one line more"), seq: 4 });
  await screen.findByText("Last turn, one line more");
  await afterFrameAndTasks();

  expect(rowsDrawn()).toEqual(new Set([3_000]));
});
