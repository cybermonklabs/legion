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
import {
  AGENT_STREAM_TRANSCRIPT_SEQ,
  type AgentConversationRead,
  type AgentInterruptResponse,
  type AgentStreamCommand,
  type AgentStreamFrame,
  type AgentStreamPart,
  type AgentStreamReplayNeededFrame,
  type AgentStreamSettingsReported,
  type AgentStreamTurnFrame,
} from "@legion/contracts";
import {
  formatAgentStreamDeliveredMessage,
  MOVED_ACCEPTED_SEND_REPLY,
} from "@legion/contracts/agent-stream";
import { AGENT_STREAM_STATE_FRAMES } from "@legion/contracts/agent-stream-tools";
import {
  DELIVERY_ACCEPT_WINDOW_MS,
  IDEMPOTENCY_KEY_TTL_MS,
  LIVE_SOCKET_MAX_AGE_CLOSE,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
} from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
  DISPATCH_MESSAGE_SOURCE_HEADER,
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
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
import { jump, onFakeClock, tick } from "../../__tests__/fake-clock";
import { spyOnTimingMarks } from "../../__tests__/first-screen-timing";
import { graphNode } from "../../__tests__/graph-fixture";
import { heldNotDisabled } from "../../__tests__/held-press";
import {
  errorFrame,
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "../../__tests__/live-socket-harness";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRegistry } from "../../__tests__/registry-states";
import { answerAgentMessages, answerAgentStates, answerRoute } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import {
  AGENT_LIST_REFILLING,
  ApiError,
  api,
  createApiClient,
  NetworkError,
  REQUEST_DEADLINE_MS,
} from "../../api/client";
import { noteDispatchTime } from "../../api/dispatch-clock";
import { useEventFeed } from "../../api/event-feed";
import { liveSocketFor } from "../../api/live-socket";
import type { Agent, Message, UserAgentStates } from "../../api/types";
import * as browserTimings from "../../lib/browser-timings";
import * as rum from "../../lib/rum";
import { newSendKey } from "../../lib/send-key";
import { TIMING_MARK } from "../../lib/timing-contract";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { heldSends } from "../conversation/held-sends";
import { agentSend } from "../conversation/held-sends-fixture";
import { thePageLeftItThere } from "../doc/readers-place";
import { issueAsk, mockAskReads } from "../inbox/inbox-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentWorkspaceNavigation } from "../refs/WorkspaceLink";
import { useDialog } from "../shell/useDialog";
import { Sidebar } from "../sidebar/Sidebar";
import {
  KEYED_SEND_ATTEMPT_MS,
  SEND_DEADLINE_MS,
  SendStoppedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
import { KEYED_SEND_LATE_TEXT } from "../writes/write-words";
import {
  AgentConversationPage,
  LEFT_LIST_TEXT,
  LEFT_LIST_WORDS,
  MISSED_HEARTBEATS_TEXT,
  NOT_ANSWERING_EMPTY_TEXT,
  NOT_ANSWERING_NOTICE,
  NOTHING_YET_TEXT,
} from "./AgentConversationPage";
import { useAgentWorkspace } from "./agent-workspace";
import { liveViewsOf } from "./live-views";
import * as sendRows from "./use-send-rows";

/** What each attempt of the live view's send is held to, beside the message it carries: its own
 *  deadline, nothing that would cut it short once it is out, and the key that names the press. */
const keyedAttempt = expect.objectContaining({
  deadlineMs: KEYED_SEND_ATTEMPT_MS,
  key: expect.any(String),
});

/** The key each send carried (`Idempotency-Key`), in order. */
function sentKeys(createAgentMessage: Mock<typeof api.createAgentMessage>): string[] {
  return createAgentMessage.mock.calls.map(([, , bounds]) => bounds.key);
}

/** Each attempt's destination, input, write bounds and optional source marker. */
function sentAttempts(createAgentMessage: Mock<typeof api.createAgentMessage>) {
  return createAgentMessage.mock.calls.map(([session, input, bounds, source]) => [
    session,
    input,
    bounds,
    source,
  ]);
}

/** The agent message requests' sources before `answerAgentMessages` drops the field. */
function agentMessageSources(send: Mock<typeof api.send>) {
  return send.mock.calls
    .filter(
      ([{ method, path }]) =>
        method === "POST" && /^\/api\/v1\/agents\/[^/]+\/messages$/u.test(path)
    )
    .map(([request]) => request.messageSource);
}

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";

/** A second live session, for the rows that move the one mounted live view between two. */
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
const clients: QueryClient[] = [];
let sockets: FakeLiveSockets;

// A held send's words and a reply are Markdown (`MarkdownBody`), drawn by the lazy Markdown
// engine, and several rows read them as soon as their turn shows, some on the fake clock, where
// the engine's load cannot land. The rows run in random order, so the file loads the engine
// before its first row, whichever row that is.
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

/** A query client whose live socket the teardown closes. */
function newClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: 0 } },
  });
  clients.push(client);
  return client;
}

/** Dispatch's reads, signed in as sami, with `agents` the live sessions. */
function mockDispatch({
  agentState,
  agents,
  messages,
  putAgentState,
}: {
  agentState: UserAgentStates;
  /** The live sessions, or an Error the agent registry's reads reject with. */
  agents: Agent[] | Error;
  messages: () => AgentConversationRead[] | Promise<AgentConversationRead[]>;
  putAgentState: Mock<typeof api.putAgentState>;
}): void {
  const { listAgentStates, listAgents } = answerRegistry(agents);
  spies.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "sami" }),
    listAgents,
    listAgentStates,
    spyOn(api, "listAgentMessages").mockImplementation(async () => messages()),
    spyOn(api, "getMyAgentState").mockResolvedValue(agentState),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    putAgentState
  );
}

/** The page as the shell mounts it: the session the address names, in front, keyed by that
 *  session, so a move to another one mounts a page of its own as `MountedLiveViews` does. These
 *  rows are the page's own; the shell's host of the mounted views is tested beside it. */
function LiveView(): ReactNode {
  const { sessionId = "" } = useParams<{ sessionId: string }>();
  return <AgentConversationPage front key={sessionId} sessionId={sessionId} />;
}

function EventFeed(): null {
  useEventFeed();
  return null;
}

function ConversationFixture({ sidebar, links }: { sidebar: boolean; links: boolean }): ReactNode {
  const workspace = useAgentWorkspace("sami", false);
  return (
    <AgentWorkspaceNavigation.Provider value={workspace.navigation}>
      {sidebar ? <Sidebar user={{ event_head: "0", kind: "user", login: "sami" }} /> : null}
      {links ? <SessionLinks /> : null}
      <Routes>
        <Route element={<LiveView />} path="/agents/:sessionId/live" />
      </Routes>
    </AgentWorkspaceNavigation.Provider>
  );
}

/** Session `session`'s live view on `queryClient`, beside the navigation when `sidebar`. */
function renderPage(
  queryClient: QueryClient,
  session: string,
  sidebar = false,
  links = false,
  events = false
): RenderResult {
  return render(
    <MemoryRouter initialEntries={[`/agents/${session}/live`]}>
      <QueryClientProvider client={queryClient}>
        {events ? <EventFeed /> : null}
        <ConversationFixture links={links} sidebar={sidebar} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** The id of session `session`'s live view subscription, as the page last sent it on `socket`. */
function agentSubscription(socket: FakeLiveSocket, session = SESSION): string {
  const sent = socket
    .subscribes()
    .filter((frame) => frame.view.kind === "agent" && frame.view.session_id === session)
    .at(-1);
  if (sent === undefined) throw new Error(`no live view of ${session} was subscribed`);
  return sent.sub;
}

/** Dispatch answering a live view's subscription on `socket`, as it does each time the page sends
 *  it: whether the session answers the relay, then the session's replay when it holds any. The
 *  replay says the session streams the card of a Dispatch message, as this change's plugins do,
 *  unless `dispatchCards` is false, as a released 25.2.0 Oh My Pi plugin's does not. */
function answer(
  socket: FakeLiveSocket,
  frames: readonly AgentStreamFrame[],
  session = SESSION,
  responding = true,
  dispatchCards = true
): void {
  const sub = agentSubscription(socket, session);
  act(() => {
    socket.receive({ type: "agent", sub, event: "responder", data: { responding, v: 1 } });
    if (frames.length > 0) {
      socket.receive({
        type: "agent",
        sub,
        event: "replay",
        data: replayOf(frames, session, dispatchCards, null),
      });
    }
  });
}

/** A session's answer to a replay request (`AgentStreamReplay`). */
function replayOf(
  frames: readonly AgentStreamFrame[],
  session: string,
  dispatchCards: boolean,
  earlier: string | null | undefined
) {
  return {
    ...(dispatchCards && { dispatchCards: true }),
    ...(earlier === undefined ? {} : { earlier }),
    frames,
    session_id: session,
    v: 1,
  };
}

/**
 * The live view for SESSION, signed in as sami, beside the navigation that carries the unread
 * badge, as the app lays them out. The relayed stream says whether the session answers when
 * `responding` is given, answers with `replay`, and then stays open; with no replay the session
 * sends none, so everything shown comes from Dispatch. With `other`, the session list holds a
 * second session, OTHER ("Reviewer"), whose stream answers with its own replay, and
 * `SessionLinks` moves the one mounted live view between the two as the app's links do.
 */
function renderLiveView({
  agentState,
  agents,
  capabilities = agent.capabilities ?? [],
  dispatchCards = true,
  events,
  messages,
  other,
  putAgentState,
  replay,
  responding,
}: {
  agentState: UserAgentStates;
  /** What the agent list answers in place of SESSION alone: another list, or a failure. */
  agents?: Agent[] | Error;
  capabilities?: string[];
  /** Whether the session's replay says it streams the card of a Dispatch message (`answer`). */
  dispatchCards?: boolean;
  events?: boolean;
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
  renderPage(queryClient, SESSION, true, other !== undefined, events);
  let socket: FakeLiveSocket | undefined;
  if (replay !== undefined || responding !== undefined) {
    socket = sockets.latest();
    act(() => socket?.open());
    answer(socket, replay ?? [], SESSION, responding ?? true, dispatchCards);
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
    respond: (responding: boolean) =>
      answer(socket ?? sockets.latest(), [], SESSION, responding, dispatchCards),
    storeThread: async (next: AgentConversationRead[], dispatchAt?: number) => {
      thread = next;
      await act(async () => {
        if (dispatchAt !== undefined) noteDispatchTime(dispatchAt);
        await queryClient.invalidateQueries({ queryKey: ["agents", SESSION, "messages"] });
      });
    },
  });
}

/** What a test does to a rendered live view after it opened. */
interface LiveView {
  /** From now on Dispatch's reads of the conversation answer `messages`, which the page has not
   *  read yet, or, given a promise, answer once it settles. */
  answerReads: (messages: AgentConversationRead[] | Promise<AgentConversationRead[]>) => void;
  frame: (frame: AgentStreamFrame) => void;
  /** The relay's next answer to whether the session answers on its control subject. */
  respond: (responding: boolean) => void;
  /** Dispatch's read of the conversation answers `messages`, and with `dispatchAt` its `Date`
   *  says Dispatch's clock read that time (`api/dispatch-clock.ts`). */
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

function openStopView(options: Partial<Parameters<typeof renderLiveView>[0]> = {}): LiveView {
  return renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
    ...options,
  });
}

/** The page sends a declared request through the store. Route that request to the same client
 *  method a direct caller would use, with its path parameter, body and keyed bounds. */
function mockInterrupt() {
  const interrupt = spyOn(api, "interruptAgent");
  spies.push(interrupt);
  answerRoute<typeof api.interruptAgent>("POST", "/api/v1/agents/*/interrupts").mockImplementation(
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

  test("4: a running stoppable turn frame shows Stop beside Send", async () => {
    const view = openStopView();
    view.frame(RUNNING_TURN);
    const send = within(screen.getByTestId("agent-composer")).getByRole("button", { name: "Send" });
    const stop = await screen.findByRole("button", { name: "Stop" });
    expect(stop.parentElement).toBe(send.parentElement);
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
    const first = Promise.withResolvers<Message>();
    const send = spyOn(api, "createAgentMessage")
      .mockReturnValueOnce(first.promise)
      .mockResolvedValueOnce(message("second", "A message during Stop"));
    spies.push(send);
    const user = userEvent.setup();
    openStopView({ replay: [RUNNING_TURN] });
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: "Delivery mode" })).toHaveValue("steer")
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
    await act(async () => first.resolve(message("first", "A message before Stop")));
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
    expect(screen.queryByText("Not run")).not.toBeInTheDocument();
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
    expect(screen.queryByText("Not run")).not.toBeInTheDocument();
    const read = api.listAgentMessages as Mock<typeof api.listAgentMessages>;
    const before = read.mock.calls.length;
    read.mockResolvedValue([
      withdrawnRead("stored", "Stored message"),
      withdrawnRead("streamed", command),
    ]);

    await userEvent.setup().click(stopButton());
    expect(await screen.findAllByText("Not run")).toHaveLength(2);
    expect(read).toHaveBeenCalledTimes(before + 1);
    const turns = screen.getAllByTestId("agent-message-user");
    expect(turns).toHaveLength(2);
    for (const turn of turns) {
      expect(within(turn).getByRole("button", { name: "Send again" })).toBeInTheDocument();
    }
    expect(screen.getByText("The streamed shell report.")).toBeInTheDocument();
  });

  test("11: a new viewer sees Not run and Send again without pressing Stop", async () => {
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
      expect(turn.getByText("Not run")).toBeInTheDocument();
      expect(turn.getByRole("button", { name: "Send again" })).toBeInTheDocument();
    }
    expect(screen.queryByTestId("agent-stop-outcome")).not.toBeInTheDocument();
  });

  test("12: a withdrawal for another session does not mark this one", async () => {
    openStopView({ messages: [withdrawnRead("m1", "Sent to another session", OTHER)] });
    await screen.findByText("Sent to another session");
    expect(screen.queryByText("Not run")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
  });

  test("a later attempt to the same session clears Not run from its streamed turn", async () => {
    const command = "!echo hello";
    const read = withdrawnRead("m1", command);
    const [first] = read.message.deliveries ?? [];
    if (first === undefined) throw new Error("Expected a withdrawn delivery attempt");
    const view = openStopView({ messages: [read] });
    expect(await screen.findByText("Not run")).toBeInTheDocument();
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
    expect(screen.queryByText("Not run")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
  });

  test("13: message.withdrawn from this session refreshes an open viewer's marks", async () => {
    openStopView({
      events: true,
      messages: [{ message: message("m1", "Queued for the session"), replies: [] }],
    });
    await screen.findByText("Queued for the session");
    expect(screen.queryByText("Not run")).not.toBeInTheDocument();
    const read = api.listAgentMessages as Mock<typeof api.listAgentMessages>;
    const before = read.mock.calls.length;
    read.mockResolvedValue([withdrawnRead("m1", "Queued for the session")]);
    const socket = sockets.latest();
    const { sub } = socket.subscribed("events");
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
    expect(await screen.findByText("Not run")).toBeInTheDocument();
    expect(read).toHaveBeenCalledTimes(before + 1);
    expect(screen.queryByTestId("agent-stop-outcome")).not.toBeInTheDocument();
  });

  test("14: Send again double-pressed sends the stored body once in the current mode", async () => {
    const first = Promise.withResolvers<Message>();
    const send = spyOn(api, "createAgentMessage")
      .mockReturnValueOnce(first.promise)
      .mockResolvedValueOnce(message("sent-again", "Queued for the session"));
    spies.push(send);
    openStopView({ messages: [withdrawnRead("m1", "Queued for the session")] });
    const user = userEvent.setup();
    const mode = screen.getByRole("combobox", { name: "Delivery mode" });
    await waitFor(() => expect(mode).toHaveValue("steer"));
    await user.selectOptions(mode, "aside");
    const again = await screen.findByRole("button", { name: "Send again" });
    act(() => {
      again.click();
      again.click();
    });
    // A Send again is a live-view send, so it names the live view as its source.
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith(
        SESSION,
        { body: "Queued for the session", delivery: "aside" },
        keyedAttempt,
        DISPATCH_LIVE_VIEW_MESSAGE_SOURCE
      )
    );
    expect(send).toHaveBeenCalledTimes(1);
    await act(async () => first.resolve(message("new-message", "Queued for the session")));
    await waitFor(() => expect(again).not.toHaveAttribute("aria-disabled"));
    expect(send).toHaveBeenCalledTimes(1);
    await user.click(again);
    await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
    const [key, next] = sentKeys(send);
    expect(next).not.toBe(key);
  });

  test("Send again times its original press once and keeps the live-view source", async () => {
    const answer = Promise.withResolvers<Response>();
    const fetchSend = jest.fn((_input: RequestInfo | URL, _init?: RequestInit) => answer.promise);
    const client = createApiClient(fetchSend);
    const send = spyOn(api, "createAgentMessage").mockImplementation((...args) =>
      client.createAgentMessage(...args)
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
      // Match the trusted browser events used by the other named-press UI regressions.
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

  // A stop the reader stopped once it was late may have reached the session: it says Dispatch
  // has not confirmed it and that it may have been made, never that it failed, and that pressing
  // Stop again sends a new stop, under a key of its own.
  test("a stop the reader stopped may have been made, and Stop again sends a new one", async () => {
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
      await jump(SEND_DEADLINE_MS);
      const late = writesOf(view)
        .rows()
        .find((row) => row.label === "Stop turn");
      expect(late?.status).toBe("late");
      act(() => writesOf(view).stop(late?.id ?? 0));
      await jump(30 * 60_000);
      expect(screen.getByTestId("agent-stop-outcome").textContent).toBe(
        "Dispatch has not confirmed the stop of this turn: it may have been made. Pressing Stop again sends a new stop."
      );
      const stopped = interrupt.mock.calls.length;
      const next = Promise.withResolvers<AgentInterruptResponse>();
      interrupt.mockReturnValueOnce(next.promise);
      await user.click(stopButton());
      await act(async () => next.resolve(STOPPED));
      await tick(0);
      expect(screen.getByTestId("agent-stop-outcome")).toHaveTextContent("The turn stopped.");
      expect(interrupt).toHaveBeenCalledTimes(stopped + 1);
      const keys = new Set(interrupt.mock.calls.map(([, , bounds]) => bounds.key));
      expect(keys.size).toBe(2);
    });
  });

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

  test("19: the HTTP client retries an older Dispatch's missing route under one key", async () => {
    const requests: {
      path: string;
      method: string | undefined;
      body: RequestInit["body"];
      key: string | null;
    }[] = [];
    const waits: number[] = [];
    const olderDispatch = createApiClient(
      async (input, init) => {
        const path = input.toString();
        requests.push({
          path,
          method: init?.method,
          body: init?.body,
          key: new Headers(init?.headers).get("Idempotency-Key"),
        });
        return Response.json(
          { code: "NOT_FOUND", error: `no route for POST ${path}` },
          { status: 404 }
        );
      },
      undefined,
      async (ms) => {
        waits.push(ms);
      }
    );
    const interrupt = mockInterrupt().mockImplementation(
      olderDispatch.interruptAgent.bind(olderDispatch)
    );
    openStopView({ replay: [RUNNING_TURN] });
    await userEvent.setup().click(stopButton());
    expect(await screen.findByTestId("agent-stop-outcome")).toHaveTextContent(
      NO_ROUTE_ROLLING_RELEASE_MESSAGE
    );
    expect(interrupt).toHaveBeenCalledTimes(1);
    expect(waits).toHaveLength(3);
    expect(requests).toHaveLength(4);
    expect(requests[0]?.key).toMatch(/^[0-9a-f-]{36}$/);
    for (const request of requests) {
      expect(request).toEqual({
        body: JSON.stringify({ turn_id: "turn-1" }),
        key: requests[0]?.key,
        method: "POST",
        path: `/api/v1/agents/${SESSION}/interrupts`,
      });
    }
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
    await screen.findByText("Not run");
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
    expect(screen.getAllByText("Not run")).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Send again" })).toBeInTheDocument();
  });

  test("24: the next send clears the stop outcome", async () => {
    mockInterrupt().mockResolvedValue(STOPPED);
    spies.push(spyOn(api, "createAgentMessage").mockResolvedValue(message("new", "Try again")));
    const user = userEvent.setup();
    openStopView({ replay: [RUNNING_TURN] });
    await user.click(stopButton());
    await screen.findByTestId("agent-stop-outcome");
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: "Delivery mode" })).toHaveValue("steer")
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

/** In-app links to SESSION and OTHER: following one keeps the live view's route mounted and
 *  changes only its session. */
function SessionLinks(): ReactNode {
  return (
    <nav aria-label="Test sessions">
      <Link to={`/agents/${SESSION}/live`}>Switch to Planner</Link>
      <Link to={`/agents/${OTHER}/live`}>Switch to Reviewer</Link>
    </nav>
  );
}

/** The navigation's Agents entry, which wears the unread badge. */
function agentsLink(): HTMLElement {
  return screen.getByRole("link", { name: /^Agents/ });
}

/** Every way the live view's header presence reads: the stream's own state, `Not answering` from
 *  the relay, or `Not in the session list` from the registry. */
const CONNECTION_LABELS = [
  "Connecting to the session",
  "Live",
  "Not answering",
  "Not in the session list",
  "Reconnecting",
  "This session's conversation is unavailable",
];

/** The labels `view`'s header presence shows: exactly one in any coherent state, but none for a
 *  session the registry holds as unresponsive over a connection that stands, where the header's
 *  `agent-unresponsive` note is its word. */
function connectionStatus(view: HTMLElement = screen.getByTestId("agent-conversation")): string[] {
  return CONNECTION_LABELS.filter((label) => within(view).queryByText(label) !== null);
}

// A human's direct message and the session's replies to it are stored in Dispatch, not in the
// relayed stream: the session answers through a tool call, which the stream shows only as that
// call. The live view is where the human talks to the session, so it has to show those replies,
// and seeing them there is reading them.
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
  await waitFor(() => expect(agentsLink().textContent).toBe("Agents"));
});

// A read mark that fails short of Dispatch's verdict is tried again under its key, so one dropped
// request does not leave the badge up until the session replies once more.
test("the live view retries a read mark that failed to save", async () => {
  const putAgentState = answerAgentStates()
    .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "restarting" }))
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

  await waitFor(() => expect(agentsLink()).toHaveTextContent("New replies 2"));
  await waitFor(() => expect(agentsLink().textContent).toBe("Agents"));
});

// A session's stored conversation holds every message sent to it: the viewer's direct messages,
// other humans' direct messages, and issue messages targeted at it. Only the viewer's own read as
// "you"; every other one names who wrote it, and an issue message names its issue.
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
  // Another agent is drawn by `AgentName`: named by the title it stamped (the registry does not
  // list it), marked not running, and linked to its own live conversation.
  const reviewer = others[2]?.querySelector('[data-agent-name="reviewer-session-id"]');
  if (!(reviewer instanceof HTMLElement)) throw new Error("the reviewer is not an AgentName");
  await waitFor(() => expect(reviewer).toHaveAttribute("data-agent-state", "not-running"));
  expect(within(reviewer).getByRole("link", { name: "Reviewer (stamped)" })).toHaveAttribute(
    "href",
    "/agents/reviewer-session-id/live"
  );
});

// The header is the agent's own live conversation (exclusion E3): `AgentName` names it by its
// registry title and marks it running, with no link to the page it is on. The state mark adds no
// text, so the heading reads exactly the agent's name.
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

// Stored times carry microseconds, so two messages written within one millisecond still have an
// order, and the view keeps it whatever order the exchanges arrive in.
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

/** A user message the session streamed: the turn a person's Dispatch message became when
 *  `dispatchMessageId` names it, else one typed at the session's own terminal. */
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

test("runtime notices are one line naming their senders, Pi cards keep their words, and a notice opened to its full words stays open after replay", async () => {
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
  expect(within(shortRow).queryByTestId("agent-event-body")).toBeNull();
  expect(sourceOf(longRow)).toBe(longSource);
  expect(within(longRow).queryByTestId("agent-event-body")).toBeNull();
  expect(sourceOf(cardRow)).toBe(cardSource);
  expect(bodyOf(cardRow).textContent).toBe(cardBody);
  expect(bodyOf(cardRow).tagName).toBe("PRE");
  expect(cardRow.querySelector("script")).toBeNull();
  expect(thread.queryByTestId("agent-message-user")).toBeNull();

  const user = userEvent.setup();
  await user.click(within(shortRow).getByRole("button", { name: "Show notice" }));
  expect(bodyOf(shortRow).textContent).toBe(shortBody);
  expect(shortRow.querySelector("a, img, strong")).toBeNull();

  const toggle = within(longRow).getByRole("button", { name: "Show notice" });
  const targetId = toggle.getAttribute("aria-controls") ?? "";
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(document.getElementById(targetId)).toBe(bodyOf(longRow));
  expect(bodyOf(longRow).textContent).toBe(longBody);

  // A turn present only in the new replay proves the runtime applied the rebuilt transcript.
  const human = userFrame(4, at + 3, "A human prompt.");
  answer(sockets.latest(), [short, long, piCard, human]);
  expect((await thread.findByTestId("agent-message-user")).textContent).toBe("A human prompt.");
  expect(rows().map((row) => row.getAttribute("data-message-id"))).toEqual(ids);
  expect(rows()[1]).toBe(longRow);
  expect(within(longRow).getByRole("button", { name: "Hide notice" })).toBe(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "true");
  expect(document.getElementById(targetId)).toBe(bodyOf(longRow));
  expect(bodyOf(longRow).textContent).toBe(longBody);
  expect(sourceOf(shortRow)).toBe(shortSource);
  expect(bodyOf(shortRow).textContent).toBe(shortBody);
  expect(sourceOf(cardRow)).toBe(cardSource);
  expect(bodyOf(cardRow).textContent).toBe(cardBody);
  await user.click(toggle);
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  expect(within(longRow).queryByTestId("agent-event-body")).toBeNull();
});

test("the live thread keeps the transcript's order when it merges stored messages", async () => {
  const at = Date.parse("2026-09-27T21:16:15.120Z");
  const first = userFrame(1, at, "Context first");
  // A card stamped before the context but written after it stands a millisecond after it.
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

test("the first live turn shows a disabled earlier-turn control until the replay settles it", async () => {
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
  expect(control).toHaveProperty("disabled", true);
  expect(read).not.toHaveBeenCalled();

  answer(sockets.latest(), [live]);
  expect(thread.queryByRole("button", { name: "Load earlier turns" })).toBeNull();
  expect(read).not.toHaveBeenCalled();
});

// A person's direct message becomes the session's own user turn, so the session streams it as a
// user message tagged with its Dispatch id, and Dispatch stores it too. It shows once, where the
// session took it, and a message another person sent still names its author.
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
  // The terminal frame sorts after the stored timestamp but before the matching replay frame.
  // This order would be wrong if the replay left only the original stored copy.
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
  // The stored message's part draws its author as the sender line above its stored body.
  expect(within(attributed).getByTestId("agent-event-source")).toHaveTextContent("alice");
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

  // A different stored body can legitimately reclaim that runtime ID. The unvalidated
  // streamed turn must still show under its own logical key without a byline.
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

// Any bus client can publish on a session's frames subject, so a tag is a claim about which
// stored message a streamed one is. The stored copy gives way only to a streamed message that says
// exactly what the person sent; one tagged with its id that says anything else hides nothing.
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

/** What the session publishes once a person's `!` line has run: their line, what the command
 *  printed as a fenced block, and how it ended (`shellCommandReport`,
 *  `packages/pi-envoy/src/typed-shell.ts`). Spelt as the wire carries it. */
const SHELL_REPORT =
  "!cat missing.txt\n\n```\ncat: missing.txt: No such file or directory\n```\n\nThe command ended with exit status 1.";

// R4. A person's `!command` is run by the session, which publishes the person's line, what the
// command printed and how it ended as one user message tagged with that message's Dispatch id
// (INFRA-812's D12), and posts that same report as its Dispatch reply to the message, which
// every message to a session gets. The line is theirs, so the report takes the stored copy's
// place rather than standing under it, the pair is one turn under Dispatch's own key, and the
// stored reply saying it all over again as something the agent said is drawn nowhere.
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
  // The terminal block draws the `$` line and the exit badge from the session's report, never
  // the report's own sentence for the exit status.
  const terminal = within(own[0]).getByTestId("agent-terminal");
  expect(terminal).toHaveTextContent("$ cat missing.txt");
  expect(terminal).toHaveTextContent("exit 1");
  expect(own[0].textContent).not.toContain("The command ended with exit status 1.");
  expect(own[0].getAttribute("data-message-id")).toBe("dispatch:m1");
  // Theirs, not the session's: the reply carrying the same report is not a turn of its own.
  expect(within(thread).queryAllByTestId("agent-dispatch-reply")).toHaveLength(0);
  expect(within(thread).queryAllByTestId("agent-message-assistant")).toHaveLength(0);
});

// Before any stored read names the command, the frame alone draws the person's line and the
// report as a terminal block, the form the stored command draws in, so the row keeps its form
// as well as its element and place once the read comes.
test("a shell report replayed before the first stored read is a terminal block that keeps its frame's row and position", async () => {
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
  const printed = within(row).getByText(output);
  const terminal = within(row).getByTestId("agent-terminal");
  expect(terminal).toContainElement(printed);
  expect(terminal).not.toContainElement(within(row).getByText(command));
  const followUp = "Try again from the project directory.";
  // This reply is earlier than the frame, but later than Dispatch's copy of the command.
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
  expect(within(row).getByText(output)).toBe(printed);
  expect(within(row).getByTestId("agent-terminal")).toBe(terminal);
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

  // The frame's later clock cannot move the already-drawn command below the ordinary reply.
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
  expect(within(reply).getByTestId("agent-event-source").textContent).toBe("Reply via Dispatch");
  expect(reply).toHaveTextContent(followUp);
  expect(row.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_PRECEDING).toBeTruthy();

  // The first replay frame is earlier than the follow-up, in the same millisecond. It
  // cannot move the painted command. A different result with the same tag keeps its own row.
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
  expect([...row.querySelectorAll("pre code")].map((code) => code.textContent?.trim())).toEqual([
    output,
    otherOutput,
  ]);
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
  ],
  ["empty", "!true", "The command printed nothing.", ["The command printed nothing."]],
  [
    "could not start",
    "!pwd",
    "The command printed nothing.\n\nThe command could not start: shell not found.",
    ["The command printed nothing.", "The command could not start: shell not found."],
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
  ],
  [
    "stopped",
    "!wait",
    "The command printed nothing.\n\nThe command was stopped.",
    ["The command was stopped."],
  ],
  [
    "killed",
    "!wait",
    "The command printed nothing.\n\nThe command was killed by SIGTERM.",
    ["The command was killed by SIGTERM."],
  ],
] as const)(
  "a %s shell report shows in the command row without replay",
  async (_, command, report, lines) => {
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
    for (const line of lines) expect(row.getByText(line)).toBeInTheDocument();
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

// The session's reply to a message of the person's that is not a `!` line is its own answer and
// stands on the session's side of the conversation, whether or not the stream took that message
// over: only the report of a command the person ran is the same text twice.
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
  // The reply is Markdown (`MarkdownBody`), empty until the lazy Markdown engine loads.
  await within(thread).findByText("It is at /dash.");
  const replies = within(thread).getAllByTestId("agent-dispatch-reply");
  expect(replies.map((reply) => reply.textContent)).toEqual([
    expect.stringContaining("It is at /dash."),
  ]);
  expect(within(thread).getAllByTestId("agent-message-user")).toHaveLength(1);
});

// The placeholder lines a streamed row may carry beyond the person's words are the stream's own
// naming of what the message carried, one for each picture the body embedded. A body that
// embedded none accounts for none, so a row tagged with it and carrying extra bracketed words -
// `[yes]`, `[approved]`, any number of them, before the person's words as readily as after -
// is a row saying something the person did not write, and it must not take the stored copy with
// it: a reader would otherwise meet those words as the person's, with the person's own copy
// hidden. Measured at this head: turnSaysBody answers true for body "Should I deploy?" against
// the rows "Should I deploy?\n[yes]", "Should I deploy?\n[approved]\n[signed-off]" and
// "[yes]\nShould I deploy?" (INFRA-1026).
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

// The same hole as the bracketed word, in the one syntax that draws rather than reads: a row
// tagged with a person's message and carrying a picture the body never embedded would hide the
// stored copy and show that picture, with a caption of its own, under the person's name. Any
// client of the bus can publish the row, so a picture in it counts only where the body wrote
// that very markdown (`rowLines`, `features/agent-view/conversation.ts`); otherwise the row
// says something the person did not, and the stored copy keeps showing beside it (INFRA-1026).
test("a streamed turn that adds a picture of its own hides nothing", async () => {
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
  // The streamed row draws the picture as a picture, so the address it forged is in the
  // placeholder the renderer portals a `DispatchPicture` into (`pictureSerializer`,
  // `features/refs/markdown-serializer.ts`), not in the row's words: a picture whose bytes the
  // page cannot draw reads as the caption its author wrote (`RefLink`'s `text`, sjawhar/legion
  // #2725), so the row's text here is the forged `ship it` alone.
  const picture = await waitFor(() => {
    const [, streamed] = within(thread).getAllByTestId("agent-message-user");
    const placeholder = streamed?.querySelector("[data-dispatch-picture]");
    if (placeholder === null || placeholder === undefined) {
      throw new Error("the streamed row drew no picture of its own");
    }
    return placeholder;
  });
  const rows = within(thread).getAllByTestId("agent-message-user");
  // Dispatch's stored copy, the person's words and nothing else, and beside it the streamed row
  // that drew the forged picture as the row's own: the stored copy is what a reader can trust.
  expect(rows[0]?.textContent).toBe("Should I deploy?");
  expect(rows[0]?.querySelector("[data-dispatch-picture]")).toBeNull();
  expect(picture.getAttribute("data-dispatch-picture")).toBe(forged);
  expect(picture.getAttribute("data-picture-caption")).toBe("ship it");
});

// A person writes a bracketed word of their own - `[ack]`, `[done]`, `[LGTM]` - and the session
// streams it back as the one text part it is. The placeholder rule reads that part as the stream
// naming a block it did not render, drops it, and leaves the turn saying nothing, so Dispatch's
// stored copy no longer matches and the person's message shows twice. Driven live on a Claude
// Code 2.1.310 session: a Send of `[ack]` drew two `agent-message-user` rows (INFRA-1026).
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

// The two cases at once: a person sends the bracketed word `[ack]` with a picture attached, so
// the body is `[ack]` and the picture's markdown the composer appends to it (`withPictureLines`,
// `packages/envoy-client/src/dispatch-pictures.ts`), and the session streams the person's `[ack]`
// and the stream's own `[image]` beside it. Driven live on a Claude Code 2.1.310 session, where
// it drew two `agent-message-user` rows like the plain `[ack]` did; the body's own lines say
// which of the two `[...]` lines the person wrote, and the picture it embeds is what accounts
// for the other (INFRA-1026).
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
  // One row, at the take, standing for the stored message and drawing the session's copy as it
  // came: the person's `[ack]`, then the `[image]` the stream wrote for the picture.
  const [row] = await waitFor(() => {
    const rows = within(thread).getAllByTestId("agent-message-user");
    expect(rows).toHaveLength(1);
    expect(rows[0]).toHaveAttribute("data-message-id", "dispatch:m1");
    return rows;
  });
  expect(row?.textContent).toBe("[ack][image]");
  expect(row?.querySelector("[data-dispatch-picture]")).toBeNull();
});

/** A person's message that embeds a picture, as the session streams it back: the text the row
 *  carries, and the `[image]` part the stream names the picture in. */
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

// A person's message whose body embeds the picture, which is what the composer writes: the
// markdown is in the stored body and the picture reaches the session as a block of its own, which
// the stream names `[image]`. Measured live on a Legion pane (Claude Code 2.1.310): a Send of
// `What colour is this picture? ![blue](dispatch://agent/<id>/artifact/i3-blue96-png@v1)` drew the
// stored copy beside the streamed row, the body's markdown having nothing in the row to match.
// A row that carries the markdown as the person wrote it says the same body, which is how a
// terminal session's row records it (INFRA-1026).
test("a person's message embedding a picture shows once, with or without the markdown in the row", async () => {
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
      // The row the pane streamed: the picture's markdown is gone from the text, the `[image]`
      // part standing where it was.
      pictureTurn(1, at, "m1", "What colour is this picture? "),
      // The row a terminal session streams, which carries the body exactly as the person wrote it.
      pictureTurn(2, at + 60_000, "m2", `And this one? ![blue](${picture})`),
    ],
  });

  const thread = await screen.findByTestId("agent-thread");
  // Two messages, two rows: each at its take, standing for the stored message and drawing the
  // session's copy as it came, the picture where the copy holds its markdown and the `[image]` the
  // stream wrote for it.
  const rows = await waitFor(() => {
    const drawn = within(thread).getAllByTestId("agent-message-user");
    expect(drawn.map((row) => row.getAttribute("data-message-id"))).toEqual([
      "dispatch:m1",
      "dispatch:m2",
    ]);
    return drawn;
  });
  expect(rows.map((row) => row.querySelectorAll("[data-dispatch-picture]").length)).toEqual([0, 1]);
  expect(rows.map((row) => within(row).getAllByText("[image]").length)).toEqual([1, 1]);
});

// The session's own copy of a picture it was sent (the frame's `images`) is what a live row draws,
// so the stored message's row draws it too, beside the stored body's words, and not Dispatch's
// copy the body embeds: the row reads the same live and after a reload.
test("a stored message whose row carries the session's copy of its picture draws that copy and the body's words", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const picture = "dispatch://agent/f376a3a9-6e75-461b-806b-22dea4e83ddf/artifact/i3-blue96-png@v1";
  const turn = pictureTurn(1, at, "m1", "What colour is this picture? ");
  // The picture's bytes stay unread: the row is drawn whether or not they come.
  spies.push(
    spyOn(api, "getAgentStreamHistory").mockReturnValue(new Promise<never>(() => undefined))
  );
  renderLiveView({
    agentState: {},
    messages: [
      { message: message("m1", `What colour is this picture? ![blue](${picture})`), replies: [] },
    ],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      {
        ...turn,
        message: {
          ...turn.message,
          images: [{ bytes: 206, cursor: "image:u1:0", mimeType: "image/png" }],
        },
      },
    ],
  });

  const thread = await screen.findByTestId("agent-thread");
  const row = await waitFor(() => {
    const rows = within(thread).getAllByTestId("agent-message-user");
    expect(rows).toHaveLength(1);
    expect(rows[0]?.querySelector('[data-testid="agent-image"]')).not.toBeNull();
    return rows[0];
  });
  expect(row).toHaveAttribute("data-message-id", "dispatch:m1");
  expect(row?.textContent).toContain("What colour is this picture?");
  expect(row?.textContent).not.toContain("[image]");
  expect(row?.querySelector("[data-dispatch-picture]")).toBeNull();
});

// A delivery shows a session at most 8 pictures within a byte bound, and none too large for a
// model (`readPictures`, `packages/envoy-client/src/dispatch-picture-tools.ts`), so the session's
// copy can list fewer pictures than the body embeds, and its images name no address to tell which.
test.each([
  ["ten pictures, of which the session was shown eight", 10, 8],
  ["a small picture and one of 5 MB, of which the session was shown the small one", 2, 1],
])("a stored message with %s draws every picture its body embeds", async (_, embedded, listed) => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const pictures = Array.from(
    { length: embedded },
    (_, index) =>
      `dispatch://agent/f376a3a9-6e75-461b-806b-22dea4e83ddf/artifact/shot${index}-png@v1`
  );
  const body = `Look at these.\n\n${pictures.map((address, index) => `![shot ${index}](${address})`).join("\n")}`;
  const placeholders = Array.from(
    { length: listed },
    () => ({ text: "[image]", type: "text" }) as const
  );
  const images = Array.from({ length: listed }, (_, index) => ({
    bytes: 206,
    cursor: `image:u${at}:${index}`,
    mimeType: "image/png",
  }));
  spies.push(
    spyOn(api, "getAgentStreamHistory").mockReturnValue(new Promise<never>(() => undefined))
  );
  renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", body), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      {
        kind: "message",
        message: {
          at,
          dispatchMessageId: "m1",
          id: `u${at}`,
          images,
          parts: [{ text: "Look at these.", type: "text" }, ...placeholders],
          role: "user",
          streaming: false,
        },
        seq: 1,
        v: 1,
      },
    ],
  });

  const thread = await screen.findByTestId("agent-thread");
  const row = await waitFor(() => {
    const rows = within(thread).getAllByTestId("agent-message-user");
    expect(rows).toHaveLength(1);
    expect(
      [...(rows[0]?.querySelectorAll("[data-dispatch-picture]") ?? [])].map((picture) =>
        picture.getAttribute("data-dispatch-picture")
      )
    ).toEqual(pictures);
    return rows[0];
  });
  expect(row).toHaveAttribute("data-message-id", "dispatch:m1");
  expect(row?.textContent).toContain("Look at these.");
  expect(row?.textContent).not.toContain("[image]");
  expect(row?.querySelector('[data-testid="agent-image"]')).toBeNull();
});

// An older plugin lists none of a person's pictures and names each by an `[image]` line, which an
// older web draws as words after the row's text. The row of a picture Send draws so in the Send's
// own row, in the stored message's after a reload, and from an earlier page.
test("an older plugin's row of a picture Send draws its words, picture and [image] line alike live, after a reload and from an earlier page", async () => {
  const picture =
    "dispatch://agent/f376a3a9-6e75-461b-806b-22dea4e83ddf/artifact/conversation-picture-png@v1";
  const words = "Reply CONVERSATION-CLAUDE-PICTURE-SEND-ACK. Do not call tools.";
  const body = `${words} ![conversation-picture.png](${picture})`;
  const at = Date.parse("2026-09-27T21:16:16Z");
  const before = userFrame(1, at - 1_000, "Before the picture Send");
  // As main's Claude Code plugin publishes the Send's row: the body, then the `[image]` its image
  // block became, and no `images`.
  const row = pictureTurn(2, at, "sent", body);
  const after = assistantFrame(3, at + 1_000, "The answer to the picture Send");
  // The row once it stands for the stored message, which a stored read that names it decides.
  const drawing = () =>
    waitFor(() => {
      const thread = screen.getByTestId("agent-thread");
      const drawn = thread.querySelector("[data-dispatch-picture]")?.closest("[data-message-id]");
      expect(
        drawn?.getAttribute("data-dispatch-turn") ?? drawn?.getAttribute("data-message-id")
      ).toBe("dispatch:sent");
      return {
        pictures: [...(drawn?.querySelectorAll("[data-dispatch-picture]") ?? [])].map((shown) =>
          shown.getAttribute("data-dispatch-picture")
        ),
        text: drawn?.textContent,
      };
    });

  const { held, createAgentMessage } = holdSends();
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [before],
  });
  const user = userEvent.setup();
  await type(user, await modeSettled("steer"), body);
  await user.keyboard("{Enter}");
  const sendRow = await screen.findByTestId("agent-send-held");
  await waitFor(() => expect(held).toHaveLength(1));
  const sent = message("sent", body);
  await act(async () => held[0]?.resolve(sent));
  await waitFor(() => expect(sendRow).toHaveAttribute("data-testid", "agent-message-user"));
  const [key] = sentKeys(createAgentMessage);
  await view.storeThread([{ message: { ...sent, send_request_key: key }, replies: [] }]);
  view.frame(row);
  view.frame(after);
  await screen.findByText("The answer to the picture Send");
  const live = await drawing();
  expect(live.pictures).toEqual([picture]);
  expect(live.text).toContain(words);
  expect(live.text).toContain("[image]");

  cleanup();
  liveSocketFor(view).close();
  const reloaded = newClient();
  renderPage(reloaded, SESSION);
  act(() => sockets.latest().open());
  answer(sockets.latest(), [before, row, after]);
  expect(await drawing()).toEqual(live);

  cleanup();
  liveSocketFor(reloaded).close();
  spies.push(
    spyOn(api, "getAgentStreamHistory").mockResolvedValue({
      frames: [before, row],
      kind: "history",
      session_id: SESSION,
      v: 1,
    })
  );
  renderPage(newClient(), SESSION);
  act(() => sockets.latest().open());
  answer(sockets.latest(), []);
  await replayWithCursor([after], `before:${after.message.id}`);
  await user.click(await screen.findByRole("button", { name: "Load earlier turns" }));
  expect(await drawing()).toEqual(live);
});

// Until a stored read names the Send, its row is the tagged turn, which draws as the read then
// draws it, so the row does not change when the read comes.
test("an older plugin's row of a picture Send keeps its drawing when the stored read that names it comes", async () => {
  const picture = "dispatch://agent/f376a3a9-6e75-461b-806b-22dea4e83ddf/artifact/i3-blue96-png@v1";
  const body = `What colour is this picture? ![blue](${picture})`;
  const at = Date.parse("2026-09-27T21:16:16Z");
  const firstRead = Promise.withResolvers<AgentConversationRead[]>();
  renderLiveView({
    agentState: {},
    messages: firstRead.promise,
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [pictureTurn(1, at, "m1", body)],
  });
  const thread = await screen.findByTestId("agent-thread");
  const drawn = () => {
    const rows = within(thread).getAllByTestId("agent-message-user");
    expect(rows).toHaveLength(1);
    const [row] = rows;
    return {
      blocks: [...(row?.querySelectorAll("p") ?? [])].map((block) => block.textContent),
      pictures: [...(row?.querySelectorAll("[data-dispatch-picture]") ?? [])].map((shown) =>
        shown.getAttribute("data-dispatch-picture")
      ),
      turn: row?.getAttribute("data-message-id"),
    };
  };
  const unread = await waitFor(() => {
    const shown = drawn();
    expect(shown.pictures).toEqual([picture]);
    return shown;
  });
  expect(unread.turn).toBe(`u${at}`);

  await act(async () => firstRead.resolve([{ message: message("m1", body), replies: [] }]));
  const read = await waitFor(() => {
    const shown = drawn();
    expect(shown.turn).toBe("dispatch:m1");
    return shown;
  });
  expect({ ...read, turn: unread.turn }).toEqual(unread);
  expect(read.blocks).toEqual(["What colour is this picture? ", "[image]"]);
});

// Send is the terminal's Enter: the default wherever the session takes a steer. A session that
// advertises Aside and no Send would refuse one, so Aside is its default.
test("the live view sends as Send by default where the session takes it, and as Aside where it does not", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    async (_session, input) => message("sent", input.body)
  );
  spies.push(createAgentMessage);
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });

  const mode = (await screen.findByRole("combobox", {
    name: "Delivery mode",
  })) as HTMLSelectElement;
  await waitFor(() => expect(mode.value).toBe("steer"));
  expect(
    within(mode)
      .getAllByRole("option")
      .map((option) => option.textContent)
  ).toEqual(["Send", "Aside", "BTW"]);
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
  const asideOnly = (await screen.findByRole("combobox", {
    name: "Delivery mode",
  })) as HTMLSelectElement;
  await waitFor(() => expect(asideOnly.value).toBe("aside"));
  expect(
    within(asideOnly)
      .getAllByRole("option")
      .map((option) => option.textContent)
  ).toEqual(["Aside"]);
});

/** A fetch that failed, as the client hands it on: no answer from Dispatch at all. */
const dropped = () =>
  new NetworkError(`/api/v1/agents/${SESSION}/messages`, new TypeError("Failed to fetch"));

/** Types `body` into the live view's composer and presses its Send. */
async function sendFromLiveView(user: UserEvent, body: string): Promise<void> {
  // The box is empty at every call - a press clears it - so the paste is the whole message.
  await user.click(composerInput());
  await user.paste(body);
  await user.click(
    within(screen.getByTestId("agent-composer")).getByRole("button", { name: "Send" })
  );
}

// A message sent from the live view is one key, minted when the person presses Send: a fetch that
// fails, or a Dispatch that cannot answer yet, is tried again under it, so the session gets the
// message once. The next press is another message, with a key of its own.
test("the live view's send retries under one key", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage")
    .mockRejectedValueOnce(dropped())
    .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" }))
    .mockImplementation(async (_session, input) => message("sent", input.body));
  spies.push(createAgentMessage);
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const mode = (await screen.findByRole("combobox", {
    name: "Delivery mode",
  })) as HTMLSelectElement;
  await waitFor(() => expect(mode.value).toBe("steer"));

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

// A send belongs to its session, not to the view: the live view going away - here unmounted with
// its page - leaves its send being tried under the key it was pressed with, and every attempt is
// held to its own deadline, nothing cutting it short.
test("leaving the live view leaves its send being tried, under its key", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(dropped());
  spies.push(createAgentMessage);
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const mode = (await screen.findByRole("combobox", {
    name: "Delivery mode",
  })) as HTMLSelectElement;
  await waitFor(() => expect(mode.value).toBe("steer"));

  await onFakeClock(async () => {
    await sendFromLiveView(userOnFakeClock(), "try the other branch");
    await jump(1_000);
    expect(createAgentMessage).toHaveBeenCalledTimes(2);

    cleanup();
    await jump(2_000);
    await jump(4_000);
    expect(createAgentMessage).toHaveBeenCalledTimes(4);
    // Dispatch is back: the send lands, and nothing is tried after it.
    createAgentMessage.mockResolvedValueOnce(message("sent", "try the other branch"));
    await jump(8_000);
    await jump(30 * 60_000);
    expect(createAgentMessage).toHaveBeenCalledTimes(5);
  });
  expect(createAgentMessage.mock.calls.map(([, , bounds, source]) => [bounds, source])).toEqual(
    Array.from({ length: 5 }, () => [keyedAttempt, DISPATCH_LIVE_VIEW_MESSAGE_SOURCE])
  );
  expect(new Set(sentKeys(createAgentMessage)).size).toBe(1);
});

/** The live view for SESSION, its mode settled on Send. */
async function renderSendingView(): Promise<void> {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const mode = (await screen.findByRole("combobox", {
    name: "Delivery mode",
  })) as HTMLSelectElement;
  await waitFor(() => expect(mode.value).toBe("steer"));
}

// W25 / INFRA-442. Send is pressable whenever the box holds text: each press is its own write under
// its own key, shown as its own pending turn until Dispatch confirms it, and a later press waits
// only behind an earlier one still being tried - so they reach the session in press order, each
// once. Past a send's deadline its turn says it is still being tried, with Stop trying, and Send
// stays open.
test("Send stays open with text while an earlier send is out or late, and each press is its own turn", async () => {
  const answers: ReturnType<typeof Promise.withResolvers<Message>>[] = [];
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(() => {
    const answer = Promise.withResolvers<Message>();
    answers.push(answer);
    return answer.promise;
  });
  spies.push(createAgentMessage);
  await renderSendingView();

  await onFakeClock(async () => {
    const user = userOnFakeClock();
    await sendFromLiveView(user, "try the other branch");
    const [held] = screen.getAllByTestId("agent-send-held");
    // The pending turn names the message as the reader's own, at a glance and to a screen reader.
    expect(within(held as HTMLElement).getByText("Your message")).toBeTruthy();
    expect(within(held as HTMLElement).getByText("try the other branch")).toBeTruthy();
    expect(within(held as HTMLElement).getByRole("status").textContent).toBe("Sending…");

    // The field cleared on the press, and the next message goes out as its own press.
    const input = composerInput();
    expect(input.value).toBe("");
    await user.click(input);
    await user.paste("and this");
    expect(sendButton().disabled).toBe(false);
    expect(sendButton().getAttribute("aria-disabled")).toBeNull();
    await user.click(sendButton());
    await tick(0);
    expect(screen.getAllByTestId("agent-send-held")).toHaveLength(2);
    // In press order: the second waits while the first is being tried.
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
      answers[0]?.resolve(message("sent", "try the other branch"));
    });
    await tick(0);
    expect(createAgentMessage.mock.calls.map(([, sent]) => sent.body)).toEqual([
      "try the other branch",
      "and this",
    ]);
    await act(async () => {
      answers[1]?.resolve(message("sent", "and this"));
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

// A BTW never becomes the session's turn, and a refused Send reaches no session, so neither waits
// as the last row the way the Send above does: a row the session writes after the press is drawn
// below it, and the BTW or the refused Send keeps its element.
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
  await user.selectOptions(screen.getByRole("combobox", { name: "Delivery mode" }), mode);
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

async function waitingSteerSend(id: string, body: string, dispatchCards = true) {
  const { held } = holdSends();
  const at = Date.parse("2026-09-27T21:16:16Z");
  const context = "Context the session wrote before the person's turn";
  const view = renderLiveView({
    agentState: {},
    dispatchCards,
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

// A moved reply or a withdrawal ends the direct-turn wait of a Send, but neither is a take. Once
// its stored message is drawn, a Send with no take stays after every streamed row, live, where
// the session's replay says it streams the card of a Dispatch message: a later card can still take
// it, and a reload draws it at its stored time.
test.each([
  [
    "the session's moved reply",
    (id: string, body: string) => answeredRead(id, body, MOVED_ACCEPTED_SEND_REPLY),
    MOVED_ACCEPTED_SEND_REPLY,
  ],
  ["a Stop's withdrawal", (id: string, body: string) => withdrawnRead(id, body), "Not run"],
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

// A session whose replay does not say it streams the card of a Dispatch message, as Oh My Pi's
// released 25.2.0 plugin does not, can take the message as a card that no frame shows. Once the
// read shows that no direct turn can take the Send either, no frame will place it, so it stands
// where its stored copy does, live as after a reload, above the rows the session wrote later.
test.each([
  [
    "the session's moved reply",
    (id: string, body: string) => answeredRead(id, body, MOVED_ACCEPTED_SEND_REPLY),
    MOVED_ACCEPTED_SEND_REPLY,
  ],
  ["a Stop's withdrawal", (id: string, body: string) => withdrawnRead(id, body), "Not run"],
] as const)(
  "a bound Send whose read shows %s, to a session that does not say it streams cards, stands at its stored place",
  async (_, read, shown) => {
    const body = "try the other branch";
    const id = "ended-send";
    const { at, before, row, text, view } = await waitingSteerSend(id, body, false);
    const ended = read(id, body);
    const storedAt = new Date(at + 100).toISOString();
    await view.storeThread([{ ...ended, message: { ...ended.message, created_at: storedAt } }]);
    await screen.findByText(shown);
    const later = userFrame(3, at + 560, "A row the session wrote later");
    view.frame(later);
    const drawnLater = await screen.findByText("A row the session wrote later");
    await waitFor(() =>
      expect(row.compareDocumentPosition(before) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    );
    expect(row.compareDocumentPosition(drawnLater) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getAllByText(body)).toEqual([text]);
    const live = drawnTurns();

    reloadWith(
      view,
      [
        userFrame(1, at, "Last turn before sending"),
        userFrame(2, at + 300, "Context the session wrote before the person's turn"),
        later,
      ],
      false
    );
    await waitFor(() => expect(drawnTurns()).toEqual(live));
  }
);

// A session also replies on an attempt before the turn it takes (a `/force` command's output,
// say), so only the moved reply's own text can end the wait, and only before the Send is bound: a
// bound Send waits for an observed take. After any other reply the Send stays below each streamed
// row until its tagged turn arrives, and a row after that turn goes below it.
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

/** Canonical transcript identities, independent of the local Send keys a reload does not have. */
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
  await user.selectOptions(screen.getByRole("combobox", { name: "Delivery mode" }), "aside");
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

/** A card the session took that delivers Dispatch message `id` from `sender` at `at`, as every
 *  runtime publishes one (`formatAgentStreamDeliveredMessage`): the heading that names the sender,
 *  then `words`, its body, then each of `notes`, a part each, under Oh My Pi's card id
 *  (`c<at>:<card>`) or Claude Code's row id. */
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
  // Each of the three rows is drawn once, in this order, before the reload is held to `live`.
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

/** Dispatch's read of a person's Send `id` to SESSION whose one attempt went out and was never
 *  taken as a turn: the session's accept came more than a minute after Dispatch wrote the
 *  attempt, so Dispatch refused it as stale (`ACCEPT_STALE`) and left the attempt sent. Dispatch
 *  stored the message and opened the attempt `createdAt`. */
function staleAcceptRead(
  id: string,
  body: string,
  createdAt = "2026-09-27T21:16:15Z"
): AgentConversationRead {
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
        },
      ],
    }),
    replies: [],
  };
}

/** A person's steer `body`, pressed after the replay's one turn, `history`, with its POST out. With
 *  `busy`, the session is running a turn when the person sends. */
async function steerOut(body: string, { busy = false, dispatchCards = true } = {}) {
  const { held } = holdSends();
  const at = Date.parse("2026-09-27T21:16:16Z");
  const history = userFrame(1, at, "Last turn before sending");
  const view = renderLiveView({
    agentState: {},
    dispatchCards,
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: busy ? [history, RUNNING_TURN] : [history],
  });
  const input = await modeSettled("steer");
  await screen.findByText("Last turn before sending");
  const user = userEvent.setup();
  await type(user, input, body);
  await user.keyboard("{Enter}");
  const row = await screen.findByTestId("agent-send-held");
  await waitFor(() => expect(held).toHaveLength(1));
  return { at, held, history, row, view };
}

/** Draws the session's live view again on a new page, its replay `frames`, as a reload does. */
function reloadWith(
  view: QueryClient,
  frames: readonly AgentStreamFrame[],
  dispatchCards = true
): void {
  cleanup();
  liveSocketFor(view).close();
  renderPage(newClient(), SESSION);
  const socket = sockets.latest();
  act(() => socket.open());
  answer(socket, frames, SESSION, true, dispatchCards);
}

test("a Send whose accept Dispatch refused as stale stands at its message's card, live, after a reconnect replay and after a reload", async () => {
  const id = "stale-accept";
  const body = "Start an agent on the cache costs";
  const { at, held, history, row, view } = await steerOut(body);
  const read = staleAcceptRead(id, body);
  await act(async () => held[0]?.resolve(read.message));
  await view.storeThread([read]);
  await waitFor(() => expect(row).toHaveAttribute("data-dispatch-turn", `dispatch:${id}`));
  const before = assistantFrame(2, at + 300, "A row the session wrote before the card");
  const card = deliveredCard(3, at + 600, id, { cardId: true, sender: "sami", words: body });
  const after = assistantFrame(4, at + 700, "The answer to the card");
  view.frame(before);
  view.frame(card);
  view.frame(after);
  await screen.findByText("The answer to the card");
  const live = [history.message.id, before.message.id, `dispatch:${id}`, after.message.id];
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.getAllByText(body)).toEqual([within(row).getByText(body)]);
  expect(screen.queryByTestId("agent-message-event")).toBeNull();

  await replayAfterDrop([history, before, card, after]);
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.getAllByText(body)).toEqual([within(row).getByText(body)]);
  expect(screen.queryByTestId("agent-message-event")).toBeNull();

  reloadWith(view, [history, before, card, after]);
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.getAllByText(body)).toHaveLength(1);
  expect(screen.queryByTestId("agent-message-event")).toBeNull();
});

// Until Dispatch names a Send's message, the view knows no id to tie a card to it, and a card of
// another message can say the same words: that card is its own message's row, and the Send waits
// for the card that names its message.
test("a card of another message in a Send's words is drawn as its own row, and the Send waits for its own message's card", async () => {
  const id = "stale-accept";
  const body = "Start an agent on the cache costs";
  const { at, held, history, row, view } = await steerOut(body);
  const other = deliveredCard(2, at + 300, "another-message", {
    cardId: true,
    sender: "sami",
    words: body,
  });
  view.frame(other);
  const event = await screen.findByTestId("agent-message-event");
  expect(event).toHaveAttribute("data-message-id", other.message.id);
  expect(row).not.toContainElement(event);

  const read = staleAcceptRead(id, body);
  await act(async () => held[0]?.resolve(read.message));
  await view.storeThread([read]);
  await waitFor(() => expect(row).toHaveAttribute("data-dispatch-turn", `dispatch:${id}`));
  const later = assistantFrame(3, at + 400, "A row the session wrote after that card");
  view.frame(later);
  await screen.findByText("A row the session wrote after that card");
  expect(drawnTurns()).toEqual([
    history.message.id,
    other.message.id,
    later.message.id,
    `dispatch:${id}`,
  ]);

  const card = deliveredCard(4, at + 600, id, { cardId: true, sender: "sami", words: body });
  const after = assistantFrame(5, at + 700, "The answer to the card");
  view.frame(card);
  view.frame(after);
  await screen.findByText("The answer to the card");
  const live = [
    history.message.id,
    other.message.id,
    later.message.id,
    `dispatch:${id}`,
    after.message.id,
  ];
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.getAllByTestId("agent-message-event")).toEqual([event]);
  expect(within(row).getByText(body)).toBeInTheDocument();

  reloadWith(view, [history, other, later, card, after]);
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.getAllByTestId("agent-message-event")).toHaveLength(1);
});

/** A person's steer `body`, stored as `id` at `stored` with its one attempt to SESSION, bound once
 *  Dispatch's read answers with its clock at `stored` plus a second, inside the attempt's accept
 *  window. Then the session, stopped until then, resumes 66 s after Dispatch stored the Send: its
 *  accept is refused as stale, it takes the message as a card, and it writes `resumed` and
 *  `answered`. With `dispatchCards` false its replays do not say it streams the card of a
 *  Dispatch message, as Oh My Pi's released 25.2.0 plugin's do not, and no frame shows the card. */
async function staleSteer(options: { busy: boolean; dispatchCards: boolean }) {
  const id = "stale-accept";
  const body = "Start an agent on the cache costs";
  const { at, held, history, row, view } = await steerOut(body, options);
  const stored = at + 100;
  const read = staleAcceptRead(id, body, new Date(stored).toISOString());
  await act(async () => held[0]?.resolve(read.message));
  await view.storeThread([read], stored + 1_000);
  await waitFor(() => expect(row).toHaveAttribute("data-dispatch-turn", `dispatch:${id}`));
  const resumed = assistantFrame(2, stored + 66_000, "Resumed, the message taken as a card");
  const answered = assistantFrame(3, stored + 67_000, "The answer to the message");
  view.frame(resumed);
  view.frame(answered);
  await screen.findByText("The answer to the message");
  const send = `dispatch:${id}`;
  const rows = [history, resumed, answered] as const;
  return { body, read, row, rows, send, stored, view };
}

// A session whose replay does not say it streams the card of a Dispatch message, as Oh My Pi's
// released 25.2.0 plugin does not, never shows the card that takes a Send whose accept Dispatch
// refused as stale. Once Dispatch's clock is past the attempt's accept window no direct turn can
// take it either, so the Send stands where its stored copy does, live as after a reload.
test.each([
  ["idle", false],
  ["busy", true],
] as const)(
  "a Send whose accept Dispatch refused as stale, to a session that does not say it streams cards, stands at its stored place, live and after a reload (%s)",
  async (_, busy) => {
    const { body, read, row, rows, send, stored, view } = await staleSteer({
      busy,
      dispatchCards: false,
    });
    const [history, resumed, answered] = rows;
    // Inside the window the session can still take the Send as its own turn.
    expect(drawnTurns()).toEqual([
      history.message.id,
      resumed.message.id,
      answered.message.id,
      send,
    ]);

    await view.storeThread([read], stored + 66_500);
    const live = [history.message.id, send, resumed.message.id, answered.message.id];
    await waitFor(() => expect(drawnTurns()).toEqual(live));
    expect(screen.getAllByText(body)).toEqual([within(row).getByText(body)]);

    reloadWith(view, busy ? [history, RUNNING_TURN, resumed, answered] : rows, false);
    await waitFor(() => expect(drawnTurns()).toEqual(live));
    expect(screen.getAllByText(body)).toHaveLength(1);
  }
);

// A session whose replay says it streams the card of a Dispatch message shows the card that takes
// the Send, so the Send waits below every row the session writes before that card comes.
test("a Send whose accept Dispatch refused as stale, to a session that says it streams cards, waits below later rows for its card", async () => {
  const { read, rows, send, stored, view } = await staleSteer({ busy: false, dispatchCards: true });
  const [history, resumed, answered] = rows;
  await view.storeThread([read], stored + 66_500);
  expect(drawnTurns()).toEqual([history.message.id, resumed.message.id, answered.message.id, send]);
});

/** How many reads of the conversation the page has made. */
function storedReads(): number {
  return (api.listAgentMessages as Mock<typeof api.listAgentMessages>).mock.calls.length;
}

/** `read` once the session accepted its attempt as its own turn at `acceptedAt`. */
function acceptedRead(read: AgentConversationRead, acceptedAt: number): AgentConversationRead {
  const deliveries = (read.message.deliveries ?? []).map((attempt) => ({
    ...attempt,
    accepted_as: "user_turn" as const,
    accepted_at: new Date(acceptedAt).toISOString(),
  }));
  return { ...read, message: { ...read.message, deliveries } };
}

/** A person's steer `body` to a session that does not say it streams cards, stored as `id` at
 *  `stored` with its one attempt to SESSION and bound by a read that gives no clock, so its
 *  accept window waits for the clock a row gives on the fake clock. Then the session writes
 *  `later`, which draws above the waiting Send (`waiting`) and below its stored place
 *  (`storedPlace`). */
async function steerBeforeLater(id: string, body: string) {
  const { at, held, history, row, view } = await steerOut(body, { dispatchCards: false });
  const stored = at + 100;
  const read = staleAcceptRead(id, body, new Date(stored).toISOString());
  await act(async () => held[0]?.resolve(read.message));
  await view.storeThread([read]);
  const send = `dispatch:${id}`;
  await waitFor(() => expect(row).toHaveAttribute("data-dispatch-turn", send));
  const later = assistantFrame(2, stored + 10_000, "Written after the Send was stored");
  view.frame(later);
  await screen.findByText("Written after the Send was stored");
  const waiting = [history.message.id, later.message.id, send];
  expect(drawnTurns()).toEqual(waiting);
  const storedPlace = [history.message.id, send, later.message.id];
  return { history, later, read, send, stored, storedPlace, view, waiting };
}

// A page that receives nothing more once the window closes still moves the Send: as the window
// ends it reads the stored message again, and moves the Send on that read.
test("a Send whose accept window closes with no read after it, to a session that does not say it streams cards, moves to its stored place as the window ends", async () => {
  const body = "Start an agent on the cache costs";
  const { read, stored, storedPlace, view, waiting } = await steerBeforeLater("window-end", body);
  await onFakeClock(async () => {
    await view.storeThread([read], stored + 1_000);
    await jump(DELIVERY_ACCEPT_WINDOW_MS - 1_100);
    expect(drawnTurns()).toEqual(waiting);
    const reads = storedReads();
    await jump(200);
    expect(storedReads()).toBe(reads + 1);
    expect(drawnTurns()).toEqual(storedPlace);
  });
});

// A window-end read that fails gives no rows from after the window, so the Send waits on. The
// next reading of Dispatch's clock, which another of its answers gives, has the page read again.
test("a Send whose window-end read fails, to a session that does not say it streams cards, waits until a later read answers", async () => {
  const body = "Start an agent on the cache costs";
  const { read, stored, storedPlace, view, waiting } = await steerBeforeLater("failed-read", body);
  const listAgentMessages = api.listAgentMessages as Mock<typeof api.listAgentMessages>;
  await onFakeClock(async () => {
    await view.storeThread([read], stored + 1_000);
    await jump(DELIVERY_ACCEPT_WINDOW_MS - 1_100);
    const reads = storedReads();
    listAgentMessages.mockRejectedValueOnce(
      new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
    );
    await jump(200);
    expect(storedReads()).toBe(reads + 1);
    expect(drawnTurns()).toEqual(waiting);

    act(() => noteDispatchTime(stored + 61_000));
    await tick(0);
    expect(storedReads()).toBe(reads + 2);
    expect(drawnTurns()).toEqual(storedPlace);
  });
});

// A session can accept the Send after the page's last stored read, inside the window. The page
// reads the stored message again as the window ends, and a read that starts while that one is
// out, as an event's refresh does, cancels it; the page moves the Send only on what the last of
// them finds. The page's read joins the first refresh's read, and a second refresh cancels that
// one too. The last read finds the accept, so the Send waits for its take below later rows and
// never stands at its stored place on the older read.
test("a Send the session accepts after the page's last stored read, to a session that does not say it streams cards, waits through the window's end for its take", async () => {
  const id = "late-accept";
  const body = "Start an agent on the cache costs";
  const { history, later, read, send, stored, view, waiting } = await steerBeforeLater(id, body);
  const accepted = acceptedRead(read, stored + 50_000);
  const refresh = () =>
    act(async () => {
      void view.invalidateQueries({ queryKey: ["agents", SESSION, "messages"] });
    });
  await onFakeClock(async () => {
    await view.storeThread([read], stored + 1_000);
    await jump(49_000);
    const newer = Promise.withResolvers<AgentConversationRead[]>();
    view.answerReads(newer.promise);
    const reads = storedReads();
    await jump(DELIVERY_ACCEPT_WINDOW_MS - 49_000);
    expect(storedReads()).toBe(reads + 1);
    await refresh();
    await refresh();
    await tick(0);
    expect(storedReads()).toBe(reads + 3);
    expect(drawnTurns()).toEqual(waiting);
    await act(async () => newer.resolve([accepted]));
    await tick(0);
    expect(drawnTurns()).toEqual(waiting);
    await view.storeThread([accepted], stored + 65_000);
    await tick(0);
    expect(drawnTurns()).toEqual(waiting);
  });

  const take = userFrame(3, stored + 70_000, body, id);
  const reply = assistantFrame(4, stored + 71_000, "The answer to the Send");
  view.frame(take);
  view.frame(reply);
  const live = [history.message.id, later.message.id, send, reply.message.id];
  await waitFor(() => expect(drawnTurns()).toEqual(live));

  reloadWith(view, [history, later, take, reply], false);
  await waitFor(() => expect(drawnTurns()).toEqual(live));
});

// One reading of Dispatch's clock, taken once the first window's read answered, can be later than
// a second Send's window end and than an accept the read was served before. The page moves each
// Send only on a read it started after that Send's window ended, so the second Send waits for the
// read its own window's end makes, which finds the accept.
test("a second Send whose accept window ends while the first one's window-end read is out, to a session that does not say it streams cards, waits for the read its own window's end makes", async () => {
  const first = "Start an agent on the cache costs";
  const second = "And one on the build times";
  const { at, held, history, view } = await steerOut(first, { dispatchCards: false });
  const stored = at + 100;
  const firstRead = staleAcceptRead("window-a", first, new Date(stored).toISOString());
  await act(async () => held[0]?.resolve(firstRead.message));
  const user = userEvent.setup();
  await type(user, composerInput(), second);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(held).toHaveLength(2));
  const secondRead = staleAcceptRead("window-b", second, new Date(stored + 400).toISOString());
  await act(async () => held[1]?.resolve(secondRead.message));
  await view.storeThread([firstRead, secondRead]);
  const later = assistantFrame(2, stored + 10_000, "Written after both Sends were stored");
  view.frame(later);
  await screen.findByText("Written after both Sends were stored");
  const [firstSend, secondSend] = ["dispatch:window-a", "dispatch:window-b"];
  await waitFor(() =>
    expect(drawnTurns()).toEqual([history.message.id, later.message.id, firstSend, secondSend])
  );

  await onFakeClock(async () => {
    await view.storeThread([firstRead, secondRead], stored + 1_000);
    await jump(DELIVERY_ACCEPT_WINDOW_MS - 1_100);
    const served = Promise.withResolvers<AgentConversationRead[]>();
    view.answerReads(served.promise);
    const reads = storedReads();
    // The first window ends at 60.0 s and the page's read of it goes out.
    await jump(200);
    expect(storedReads()).toBe(reads + 1);
    // Dispatch serves that read at 60.25 s, the session accepts the second Send at 60.3 s, and the
    // answer lands at about 60.55 s, after the second window ended at 60.4 s.
    await jump(450);
    view.answerReads([firstRead, acceptedRead(secondRead, stored + 60_300)]);
    await act(async () => {
      noteDispatchTime(stored + 60_250);
      served.resolve([firstRead, secondRead]);
    });
    await tick(0);
    expect(drawnTurns()).toEqual([history.message.id, firstSend, later.message.id, secondSend]);
    expect(storedReads()).toBe(reads + 2);
  });
});

// The page times the window on its own monotonic clock, which a step of the system clock leaves.
// The row steps `Date.now` itself: Bun's `jest.setSystemTime` moves `performance.timeOrigin` too,
// where a browser keeps the page's start as the origin.
test("a Send whose accept window closes with no read after it, to a session that does not say it streams cards, moves as the window ends though the system clock stepped back while it waited", async () => {
  const body = "Start an agent on the cache costs";
  const { read, stored, storedPlace, view, waiting } = await steerBeforeLater("clock-step", body);
  await onFakeClock(async () => {
    await view.storeThread([read], stored + 1_000);
    const fakeNow = Date.now;
    const stepped = spyOn(Date, "now").mockImplementation(() => fakeNow() - 3_600_000);
    try {
      await jump(DELIVERY_ACCEPT_WINDOW_MS - 1_100);
      expect(drawnTurns()).toEqual(waiting);
      await jump(200);
      expect(drawnTurns()).toEqual(storedPlace);
    } finally {
      stepped.mockRestore();
    }
  });
});

// Every stored read, of any session, gives the page Dispatch's clock, and no Send to a session that
// says it streams cards waits on that clock.
test("a new reading of Dispatch's clock does not merge again the transcript of a session that says it streams cards", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", "Where is the build log?"), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [userFrame(1, at, "A turn the session wrote")],
  });
  await screen.findByText("Where is the build log?");
  await screen.findByText("A turn the session wrote");
  const placements = spyOn(sendRows, "placeSendRows");
  try {
    act(() => noteDispatchTime(at + 120_000));
    expect(placements).not.toHaveBeenCalled();
  } finally {
    placements.mockRestore();
  }
});

// The page's stored read can be older than an accept the session made inside the window. The page
// then moves the Send to its stored place once the window ends, and the session's turn that took
// the Send moves it once more, to that turn's place, live as after a reload.
test("a Send moved to its stored place on a read older than the session's accept, to a session that does not say it streams cards, goes to the take's place when the take comes", async () => {
  const id = "stale-read";
  const body = "Start an agent on the cache costs";
  const { at, held, history, row, view } = await steerOut(body, { dispatchCards: false });
  const stored = at + 100;
  const read = staleAcceptRead(id, body, new Date(stored).toISOString());
  await act(async () => held[0]?.resolve(read.message));
  await view.storeThread([read], stored + 1_000);
  await waitFor(() => expect(row).toHaveAttribute("data-dispatch-turn", `dispatch:${id}`));
  const later = assistantFrame(2, stored + 10_000, "Written before the take reached the page");
  view.frame(later);
  await screen.findByText("Written before the take reached the page");
  const send = `dispatch:${id}`;

  await view.storeThread([read], stored + 66_500);
  await waitFor(() => expect(drawnTurns()).toEqual([history.message.id, send, later.message.id]));

  const take = userFrame(3, stored + 20_000, body, id);
  view.frame(take);
  const live = [history.message.id, later.message.id, send];
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.getAllByText(body)).toEqual([within(row).getByText(body)]);

  reloadWith(view, [history, later, take], false);
  await waitFor(() => expect(drawnTurns()).toEqual(live));
  expect(screen.getAllByText(body)).toHaveLength(1);
});

const ARCHITECT = {
  id: "architect-session",
  kind: "session",
  origin: { session_title: "Architect" },
} as const;

/** Each author whose message a card can deliver: the message's author fields, the sender its card
 *  names, and whether the card has Oh My Pi's card id rather than Claude Code's row id. */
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

// Whoever wrote the message a card delivers, the session took it at the card: the view draws the
// stored message there, not at Dispatch's time, and keeps the take for when the card leaves the
// replay. Dispatch's time here is later than every row, where the stored copy alone would stand.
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

// A card whose words are not the stored message's is no take of it: the stored copy stays at
// Dispatch's time, with its author, and the card is drawn where the session took it, never
// hidden. Its words are unverified, since any bus client can tag any words with a message id, so
// they go under no author's name and never the viewer's: the card is an event row under the
// sender its heading names, its notes under its words.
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

// A card whose message no stored read holds yet has no stored words to check, so it is drawn
// where the session took it, as an event row under the sender its heading names. Once a read
// holds the message in those words, the stored message takes the card's place under its author.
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

// After a reload the replay can come before the first stored read. A card that delivers a
// Dispatch message waits for that read, so a person's Send the session took as a card after its
// relay closed is drawn once, as their stored message at the card, and never first as an event
// row under their name.
test("a person's Send taken as a card is drawn once after a reload, as their stored message", async () => {
  const at = Date.parse("2026-09-27T21:16:15Z");
  const id = "reloaded-card";
  const body = "The relay closed but this message became a card";
  const firstRead = Promise.withResolvers<AgentConversationRead[]>();
  const before = assistantFrame(1, at + 100, "A tool's result before the card");
  const card = deliveredCard(2, at + 600, id, { cardId: true, sender: "sami", words: body });
  const reply = assistantFrame(3, at + 700, "The answer to the card");
  renderLiveView({
    agentState: {},
    messages: firstRead.promise,
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [before, card, reply],
  });
  await screen.findByText("The answer to the card");
  expect(drawnTurns()).toEqual([before.message.id, reply.message.id]);
  expect(screen.queryByText(body)).toBeNull();

  await act(async () => firstRead.resolve([answeredRead(id, body, MOVED_ACCEPTED_SEND_REPLY)]));
  await waitFor(() =>
    expect(drawnTurns()).toEqual([
      before.message.id,
      `dispatch:${id}`,
      reply.message.id,
      `dispatch:reply-${id}`,
    ])
  );
  expect(screen.getByText(body).closest("[data-message-id]")).toHaveAttribute(
    "data-testid",
    "agent-message-user"
  );
  expect(screen.queryByTestId("agent-message-event")).toBeNull();
});

// A first stored read slower than the bound holds the card no longer: it is drawn under its
// sender, and once the read brings its message it keeps that form and stands for the stored copy.
test("a card whose first stored read outlasts the bound is drawn under its sender and keeps that form", async () => {
  const at = Date.parse("2026-09-27T21:16:15Z");
  const id = "slow-read-card";
  const body = "The relay closed but this message became a card";
  const firstRead = Promise.withResolvers<AgentConversationRead[]>();
  renderLiveView({
    agentState: {},
    messages: firstRead.promise,
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const socket = sockets.latest();
  act(() => socket.open());
  const before = assistantFrame(1, at + 100, "A tool's result before the card");
  const card = deliveredCard(2, at + 600, id, { cardId: true, sender: "sami", words: body });
  const reply = assistantFrame(3, at + 700, "The answer to the card");
  await onFakeClock(async () => {
    answer(socket, [before, card, reply]);
    // The replay's rows draw in this round, inside `act`, on the clock that times the hold.
    await tick(0);
    expect(screen.getByText("The answer to the card")).toBeInTheDocument();
    await jump(REQUEST_DEADLINE_MS - 1_000);
    expect(screen.queryByTestId("agent-message-event")).toBeNull();
    await jump(1_000);
  });
  const event = screen.getByTestId("agent-message-event");
  expect(event).toHaveAttribute("data-message-id", card.message.id);
  expect(within(event).getByTestId("agent-event-source").textContent).toBe(
    "Envoy message from sami:"
  );

  await act(async () => firstRead.resolve([answeredRead(id, body, MOVED_ACCEPTED_SEND_REPLY)]));
  await screen.findByTestId("agent-dispatch-reply");
  expect(screen.getByTestId("agent-message-event")).toBe(event);
  expect(drawnTurns()).toEqual([
    before.message.id,
    card.message.id,
    reply.message.id,
    `dispatch:reply-${id}`,
  ]);
  expect(screen.getAllByText(body)).toHaveLength(1);
  expect(screen.queryByTestId("agent-message-user")).toBeNull();
});

// Where the session could not read in full a body its event carried in part, its card holds the
// server's cut of the body, with Dispatch's note as a part of its own. Words that are that cut
// exactly are the stored message's, and the view draws the whole stored message at the card.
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

// A message edited before the session read its long body whole: every runtime's card holds the
// stored body alone as its body part and the edit's mark as a note of its own, so the view draws
// the stored message once, at the card, and the stored message shows the edit.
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

// A card can deliver any stored message, so it goes to a person's Send only by the Send's message
// id: while the Send is out, the view knows none, and a card in any words is drawn as its own row,
// never in the Send's. Once Dispatch answers with the Send's message, that message's card stands
// as the Send's row.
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

  const card = deliveredCard(3, at + 400, "the-send", {
    cardId: true,
    sender: "sami",
    words: body,
  });
  view.frame(card);
  view.frame(assistantFrame(4, at + 500, "The answer to the Send"));
  await screen.findByText("The answer to the Send");
  const events = screen.getAllByTestId("agent-message-event");
  expect(events.map((drawn) => drawn.getAttribute("data-message-id"))).toEqual([
    event.getAttribute("data-message-id"),
    card.message.id,
  ]);
  expect(row).not.toContainElement(events[1] ?? null);

  await act(async () => held[0]?.resolve(message("the-send", body)));
  await waitFor(() => expect(screen.getAllByTestId("agent-message-event")).toEqual([event]));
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
  // The newer chain/replay no longer holds the take. Only its observed identity and position remain.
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

test("a genuinely never-taken accepted Send stays last live and reloads at its stored time, with no take evidence", async () => {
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
    answerAgentMessages().mockRejectedValue(refused);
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
    client.setQueryData(["agents", SESSION, "messages"], history);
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
  const messagesKey = ["agents", SESSION, "messages"];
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
  // The host clock is ahead of Dispatch's. The publisher stands each row a millisecond after the
  // one before it, so the answer stands after the echo whichever reaches the view first.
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
  if (origin === "cached") client.setQueryData(messagesKey, older);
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
  // A streamed answer that arrives before the echo is drawn above the waiting Send.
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
        // Lost echo: an answer drawn above the waiting Send moves below it at the echo.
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
          // Once its stored message is drawn with no take, a Send follows every streamed row:
          // here the older turn, whose host time a reload sorts after the stored answer too.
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
      // MID arrives before the echo: it is drawn above the waiting Send and stays there.
      const middleText = await screen.findByText(middle);
      expect(
        middleText.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
    }
    if (visibleAnswer) {
      // Check on the first commit with the answer, including when the echo is still missing.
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
    // A millisecond after the echo, the reply goes below the Send it answers.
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
    // The reply arrives before the second Send's turn, so it is drawn above that waiting Send.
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
    const { promise, reject } = Promise.withResolvers<Message>();
    const post = answerAgentMessages()
      .mockImplementationOnce(() => promise)
      .mockImplementation(async (_session, { body }) => {
        if (body === "Unseen acknowledgement") throw committed;
        return message(body, body);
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
      expect(view.getQueryState(["agents", SESSION, "messages"])?.fetchStatus).toBe("fetching");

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
      expect(view.getQueryState(["agents", SESSION, "messages"])?.fetchStatus).toBe("fetching");
    } finally {
      await act(async () => {
        read.resolve([]);
      });
    }
  }
);

// Dispatch's own refusal ends the send: the message stays on screen in its turn with the reason,
// Retry sends it again under a key of its own - Dispatch would answer the refused key with its
// refusal - and Discard drops it. A refused message holds nothing: Send stays open with text, and
// the next message is not held behind it.
test("a message Dispatch refuses offers Retry under a new key, Discard, and holds nothing", async () => {
  const refused = new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" });
  const createAgentMessage = spyOn(api, "createAgentMessage")
    .mockRejectedValueOnce(refused)
    .mockImplementationOnce(async (_session, input) => message("sent", input.body))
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

// A message whose Send Dispatch refuses is still one element from the press until
// its stored message is drawn. Its Retry goes under a key of its own, and the row it is drawn in
// keeps its element and its text through that Retry and through storage.
test("a refused Send that the person retries keeps its row through the Retry and storage", async () => {
  const refused = new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused it" });
  const createAgentMessage = spyOn(api, "createAgentMessage")
    .mockRejectedValueOnce(refused)
    .mockImplementationOnce(async (_session, input) => message("sent", input.body));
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

// A lasting outage would hold the message for good. Once it is late, Stop trying ends it after the
// attempt out: nothing more is sent, the message stays with what a Retry does, and a Retry goes
// under the same key, so it is delivered at most once.
test("Stop trying ends a late live view send, and its Retry goes under the same key", async () => {
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(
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

    createAgentMessage.mockResolvedValueOnce(message("sent", "try the other branch"));
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(0);
  });
  expect(createAgentMessage).toHaveBeenCalledTimes(6);
  expect(new Set(sentKeys(createAgentMessage)).size).toBe(1);
  expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument();
});

// A session whose plugin cannot reach its conversation advertises no mode, and one that lists only
// capabilities that are no mode takes none either: the live view says a message sent here records
// a failed attempt, before the person sends one, and names which of the two the session is.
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
  // The capability is no mode, so the composer offers what it offers a session listing none.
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
});

// Only a current agent list says a session is gone. One that is refilling says that instead, and
// one Dispatch could not read says that; neither narrows the delivery modes to none.
test("the live view says the session may have ended only from a current agent list", async () => {
  const putAgentState = () => spyOn(api, "putAgentState").mockResolvedValue({ unread_replies: 0 });
  const modes = async () =>
    [
      ...((await screen.findByRole("combobox", { name: "Delivery mode" })) as HTMLSelectElement)
        .options,
    ].map((option) => option.textContent);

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
  expect(await modes()).toEqual(["Send", "Aside", "BTW"]);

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
  expect(await modes()).toEqual(["Send", "Aside", "BTW"]);

  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  renderLiveView({ agentState: {}, agents: [], messages: [], putAgentState: putAgentState() });
  expect((await screen.findByTestId("agent-not-listed")).textContent).toBe(
    "Not in the live session list — it may have ended."
  );
  expect(screen.queryByTestId("agent-list-refilling")).not.toBeInTheDocument();
});

/** An assistant message the session streamed, optionally naming the model that produced it
 *  (LEGION-548); `streaming` leaves the turn mid-way, the session still producing it. */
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
    // The reasoning is done while the answer streams, and it is open with no press.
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
    // It stays open once the turn settles.
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    const href = `/issues/CORE-1/asks/${askId}`;
    await waitFor(() => {
      expect(turn.queryByTestId("agent-message-running")).not.toBeInTheDocument();
      expect(turn.getByRole("link", { name: "the question" })).toHaveAttribute("href", href);
      // The explicit link, the final bare address, and the resolved compact prefix.
      const links = turn.getAllByRole("link");
      expect(links.filter((link) => link.getAttribute("href") === href)).toHaveLength(3);
      expect(getAsk).toHaveBeenCalledWith(askId);
    });
    expect(getReferences).toHaveBeenCalledWith(prefix);
    expect(getAsk).not.toHaveBeenCalledWith("41");
  } finally {
    cleanup();
  }
});

type MessageFrame = Extract<AgentStreamFrame, { kind: "message" }>;

/** A turn whose reasoning a runtime's host finished, with the words of that reasoning; a later
 *  turn of the session, with its words; and the frame the host published while the reasoning
 *  streamed, which the Codex host never does: it publishes each row finished
 *  (`packages/claude-envoy/src/codex/codex-agent-stream.ts`). */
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

// Oh My Pi has no recording of its frames, and Claude Code's recorded frames are read only by the
// browser spec, so these turns are written as each host publishes them: Oh My Pi names an
// assistant turn `a<timestamp>` (`packages/pi-shared/src/agent-stream.ts`), Claude Code names a
// step's `a:<turn>:<step>` (`claudeStepStreamId`), and each publishes the turn again while it
// streams, then settled.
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

/** The frames a Codex host published for a rollout that holds one entry of each kind it reads,
 *  a reasoning summary among them (`packages/claude-envoy/tests/fixtures/codex/`: the rollout
 *  `rollout-kinds.jsonl` and its frames `conversation-kinds.frames.json`, which
 *  `codex-conversation-kinds.test.ts` there holds the host to). */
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

/** SESSION's live view of a session that answers, replaying `replay` when given. */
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

/** Draws `turn.done`, finished before the view first drew it, where a reader comes on it: as a
 *  frame of the live stream, in the replay of a reloaded page, or in a page of earlier turns. */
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

// The live view names the model next to the session's title, from its most recent turn, and
// marks the turn itself in the transcript (LEGION-548).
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

// A session whose client never reports a model (a build too old) shows nothing, in the header or
// on the turn, rather than a guess.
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

// The view decides no state of its own: a frame's count of the children it left out is counted
// in its pill, and only those it counts as running run.
test("a subagents frame that left children out counts them in its pill, and only those it counts as running as running", async () => {
  const user = userEvent.setup();
  const running = (id: string) => ({
    id,
    state: "running" as const,
    title: `Task ${id}`,
    toolCallId: "t1",
  });
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [
      assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Starting two tasks."),
      {
        kind: "subagents",
        omitted: 3,
        seq: 2,
        subagents: [running("ChronicPerch"), running("DefiniteSparrow")],
        v: 1,
      },
    ],
  });

  const pill = await screen.findByTestId("agent-subagents-pill");
  expect(pill.textContent).toBe("5 subagents · 2 running");
  await user.click(within(pill).getByRole("button"));
  const sheet = screen.getByRole("dialog", { name: "Subagents" });
  expect(within(sheet).getAllByTestId("agent-pinned-subagent")).toHaveLength(2);
  expect(sheet).toHaveTextContent("3 more subagents left out");
});

/** Draws the live view `width` px wide, as the page lays it out; every other box as before. */
function drawViewAt(width: number): () => void {
  const drawn = Element.prototype.getBoundingClientRect;
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.getAttribute("data-testid") === "agent-conversation"
      ? new DOMRect(0, 0, width, 800)
      : drawn.call(this);
  });
  return () => spy.mockRestore();
}

/** Where the browser keeps whether sami keeps the activity pane open. */
const PANE_KEY = "dispatch.agents.activity-pane:sami";

/** A session's to-do list and its subagents as their frames carry them: one entry of three done,
 *  one running child, one that finished and one whose runtime records no transcript of it. */
const ACTIVITY: AgentStreamFrame[] = [
  assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Starting."),
  {
    kind: "plan",
    plan: {
      entries: [
        { content: "Read the notes", status: "completed" },
        { content: "Write the summary", status: "pending" },
        { activeForm: "Counting the files", content: "Count the files", status: "in_progress" },
      ],
    },
    seq: 2,
    v: 1,
  },
  {
    kind: "subagents",
    seq: 3,
    subagents: [
      {
        endedAt: 61_000,
        id: "MinimumPuffin",
        startedAt: 1_000,
        state: "completed",
        title: "echo quick",
        toolCallId: "t1",
        toolCount: 1,
        transcript: "c:puffin",
      },
      {
        activity: "Running sleep 2400",
        agent: "task",
        id: "HappyGopher",
        state: "running",
        title: "Sleep forty minutes",
        toolCallId: "t1",
        toolCount: 3,
        transcript: "c:gopher",
      },
      { id: "Untracked", state: "running", title: "No record", toolCallId: "t1" },
    ],
    v: 1,
  },
];

// Happy Desktop's Activity pane: at the right of the transcript from 768 px of the view's own
// width, its header holding both counts and never scrolling, the to-do list in progress first and
// done last, the running subagents first and those that finished folded under "Finished N", each
// row with its live figures, and no pills while it stands.
test("from 768 px of the view's width the activity pane stands beside the transcript with both counts in its header, the to-do list in progress first and done last, and the finished subagents folded under Finished N", async () => {
  const user = userEvent.setup();
  const restore = drawViewAt(1200);
  try {
    renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: ACTIVITY,
    });
    const pane = await screen.findByTestId("agent-activity-pane");
    expect(pane).toHaveAccessibleName("Activity");
    expect(within(pane).getByTestId("agent-activity-header").textContent).toBe(
      "Activity1/3 done · 2 running"
    );
    expect(
      within(within(pane).getByTestId("agent-activity-todo"))
        .getAllByRole("listitem")
        .map((item) => item.getAttribute("data-status"))
    ).toEqual(["in_progress", "pending", "completed"]);
    const subagents = within(pane).getByTestId("agent-activity-subagents");
    const rows = () =>
      within(subagents)
        .getAllByTestId("agent-pinned-subagent")
        .map((row) => (row.textContent ?? "").replace(/\s+/g, " ").trim());
    expect(
      within(subagents)
        .getAllByRole("listitem")
        .map((row) => row.dataset.subagentId)
    ).toEqual(["HappyGopher", "Untracked"]);
    expect(rows().slice(0, 2)).toEqual([
      "Sleep forty minutes task running 3 tool calls Running sleep 2400",
      "No record running no transcript recorded",
    ]);
    const finished = within(subagents).getByRole("button", { name: "Finished 1" });
    expect(finished).toHaveAttribute("aria-expanded", "false");
    await user.click(finished);
    expect(rows()[2]).toBe("echo quick done 1m 00s 1 tool call");
    expect(screen.queryByTestId("agent-activity-pills")).toBeNull();
  } finally {
    restore();
  }
});

// The pane stays open until the person closes it with its own control; the choice is theirs,
// kept for every session they open, and the view's header opens a closed pane again. Each press
// takes its control away and draws the other one, which takes the focus.
test("the activity pane closes with its own control, the view remembers it, and the view's header opens it again, the focus going to the other control each time", async () => {
  const user = userEvent.setup();
  const restore = drawViewAt(1200);
  try {
    const view = renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: ACTIVITY,
    });
    const pane = await screen.findByTestId("agent-activity-pane");
    await user.click(within(pane).getByRole("button", { name: "Close the activity pane" }));
    expect(screen.queryByTestId("agent-activity-pane")).toBeNull();
    expect(window.localStorage.getItem(PANE_KEY)).toBe("closed");
    expect(screen.getByTestId("agent-todo-pill").textContent).toBe("1/3 done · Count the files");
    const header = screen.getByTestId("agent-view-header");
    const opener = within(header).getByRole("button", { name: "Open the activity pane" });
    expect(opener).toHaveAttribute("aria-expanded", "false");
    expect(document.activeElement).toBe(opener);

    view.clear();
    cleanup();
    renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: ACTIVITY,
    });
    await screen.findByTestId("agent-todo-pill");
    expect(screen.queryByTestId("agent-activity-pane")).toBeNull();
    await user.click(
      within(screen.getByTestId("agent-view-header")).getByRole("button", {
        name: "Open the activity pane",
      })
    );
    const reopened = screen.getByTestId("agent-activity-pane");
    expect(document.activeElement).toBe(
      within(reopened).getByRole("button", { name: "Close the activity pane" })
    );
    expect(window.localStorage.getItem(PANE_KEY)).toBe("open");
    expect(screen.queryByTestId("agent-activity-pills")).toBeNull();
  } finally {
    restore();
    window.localStorage.removeItem(PANE_KEY);
  }
});

test("with no to-do list and no subagent the activity pane says so", async () => {
  const restore = drawViewAt(1200);
  try {
    renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: [assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Nothing to track.")],
    });
    const pane = await screen.findByTestId("agent-activity-pane");
    expect(within(pane).getByTestId("agent-activity-empty").textContent).toBe(
      "No to-do list and no subagents."
    );
    expect(within(pane).getByTestId("agent-activity-header").textContent).toBe("Activity");
  } finally {
    restore();
  }
});

// The frames that end a turn come live after the replay, as the session sends them: the turn's
// last snapshot, which sends each call with no result as incomplete (`settledCallStatus` in
// pi-shared), the person's later message, and the turn frame that says no turn runs. Each header
// and the line of the run the two reads fold into draw the status the last snapshot sent.
test("each call of a turn reads incomplete in its header once the frames that end the turn come live after the replay", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const calls = [
    ["reading", "read", "in_progress"],
    ["reading-too", "read", "pending"],
    ["editing", "edit", "in_progress"],
  ] as const;
  const turn = (seq: number, streaming: boolean, ended: boolean) =>
    ({
      kind: "message",
      message: {
        at,
        id: "a-open",
        parts: [
          { text: "Counting the letters.", type: "text" },
          ...calls.map(([toolCallId, kind, status]) => ({
            argsText: "{}",
            kind,
            status: ended ? ("incomplete" as const) : status,
            title: toolCallId,
            toolCallId,
            toolName: kind,
            type: "tool-call" as const,
          })),
        ],
        role: "assistant",
        streaming,
      },
      seq,
      v: 1,
    }) as const satisfies AgentStreamFrame;
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [turn(1, true, false), RUNNING_TURN],
  });
  const thread = await screen.findByTestId("agent-thread");
  const drawn = () => [
    within(thread).getByTestId("agent-tool-group").textContent,
    ...calls.map(([toolCallId]) => {
      const call = thread.querySelector(`[data-tool-call-id="${toolCallId}"]`);
      return call?.querySelector('[data-testid="agent-tool-header"]')?.textContent;
    }),
  ];
  await waitFor(() =>
    expect(drawn()).toEqual([
      "Read 2 files 1 in progress · 1 pending",
      "Read reading in progress",
      "Read reading-too pending",
      "Edit editing in progress",
    ])
  );

  view.frame(turn(3, false, true));
  view.frame(userFrame(4, at + 1_000, "Stop there."));
  view.frame({ ...IDLE_TURN, seq: 5 });
  await within(thread).findByText("Stop there.");
  expect(drawn()).toEqual([
    "Read 2 files 2 incomplete",
    "Read reading incomplete",
    "Read reading-too incomplete",
    "Edit editing incomplete",
  ]);
});

// A 320 px pane leaves a view under 768 px too little transcript, as in a split view's narrowest
// pane, so the same lists show as the pills, the count alone, whatever the person chose.
test("below 768 px of the view's width the activity pane gives way to the pills, and the header offers no control for it", async () => {
  const restore = drawViewAt(700);
  try {
    renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: ACTIVITY,
    });
    expect((await screen.findByTestId("agent-todo-pill")).textContent).toBe("1/3 done");
    expect(screen.getByTestId("agent-subagents-pill").textContent).toBe("3 subagents · 2 running");
    expect(screen.queryByTestId("agent-activity-pane")).toBeNull();
    expect(screen.queryByTestId("agent-activity-toggle")).toBeNull();
  } finally {
    restore();
  }
});

// The pane stands from a view of 768 px exactly, and one a pixel narrower draws the pills.
test("a view 768 px wide draws the activity pane, and one 767 px wide draws the pills in its place", async () => {
  const restore = drawViewAt(768);
  try {
    const view = renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: ACTIVITY,
    });
    expect(await screen.findByTestId("agent-activity-pane")).toBeTruthy();
    expect(screen.queryByTestId("agent-activity-pills")).toBeNull();
    view.clear();
    cleanup();
  } finally {
    restore();
  }
  const narrow = drawViewAt(767);
  try {
    renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: ACTIVITY,
    });
    expect((await screen.findByTestId("agent-todo-pill")).textContent).toBe("1/3 done");
    expect(screen.queryByTestId("agent-activity-pane")).toBeNull();
  } finally {
    narrow();
  }
});

// A pinned row opens that subagent's own page in the main column, over the transcript, and the
// way back puts the reader on the row they pressed.
test("a pinned subagent's row opens its own page in the main column, and the way back returns to the row", async () => {
  const user = userEvent.setup();
  const restore = drawViewAt(1200);
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [],
    kind: "history",
    session_id: SESSION,
    v: 1,
  } as never);
  try {
    renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: ACTIVITY,
    });
    const pane = await screen.findByTestId("agent-activity-pane");
    const row = within(pane).getByRole("button", { name: /^Sleep forty minutes/ });
    await user.click(row);
    const page = screen.getByTestId("agent-subagent-page");
    expect(page).toHaveAccessibleName("Subagent Sleep forty minutes");
    expect(await within(page).findByText("Its transcript holds no rows yet.")).toBeTruthy();
    expect(read.mock.calls.map(([, before]) => before)).toEqual(["c:gopher"]);
    // The read-only page shows no message box and none of the rows under it, which act on the
    // session, and its breadcrumb's way back names the session.
    expect(screen.getByTestId("agent-composer")).not.toBeVisible();
    expect(screen.getByTestId("agent-composer-footer")).not.toBeVisible();
    await user.click(within(page).getByTestId("agent-subagent-back"));
    expect(screen.queryByTestId("agent-subagent-page")).toBeNull();
    expect(document.activeElement).toBe(row);
    expect(screen.getByTestId("agent-composer-footer")).toBeVisible();
  } finally {
    read.mockRestore();
    restore();
  }
});

/** Two turns that each started one subagent, as their results name them, which fold into one
 *  run, and the subagents frame that pins both. */
function startedTwo(at: number): AgentStreamFrame[] {
  const started = (seq: number, id: string, call: string, title: string): AgentStreamFrame[] => [
    {
      kind: "message",
      message: {
        at: at + seq,
        id: `a-${call}`,
        parts: [
          {
            argsText: "{}",
            kind: "subagent",
            toolCallId: call,
            toolName: "task",
            type: "tool-call",
          },
        ],
        role: "assistant",
        streaming: false,
      },
      seq,
      v: 1,
    },
    {
      kind: "tool-result",
      result: {
        at: at + seq,
        isError: false,
        output: "Spawned",
        toolCallId: call,
        toolName: "task",
        view: { children: [id], kind: "subagent", started: [{ id, state: "running", title }] },
      },
      seq: seq + 1,
      v: 1,
    },
  ];
  return [
    ...started(1, "HappyGopher", "t1", "Sleep forty minutes"),
    ...started(3, "MinimumPuffin", "t2", "echo quick"),
    {
      kind: "subagents",
      seq: 5,
      subagents: [
        {
          id: "HappyGopher",
          state: "running",
          title: "Sleep forty minutes",
          toolCallId: "t1",
          transcript: "c:gopher",
        },
        {
          id: "MinimumPuffin",
          state: "running",
          title: "echo quick",
          toolCallId: "t2",
          transcript: "c:puffin",
        },
      ],
      v: 1,
    },
  ];
}

// A row in the pane reaches the call that started its subagent: the run that call stands in
// opens, so the way back from the subagent's page finds the call drawn.
test("a press on a subagent's row in the activity pane opens the run of the call that started it", async () => {
  const user = userEvent.setup();
  const restore = drawViewAt(1200);
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [],
    kind: "history",
    session_id: SESSION,
    v: 1,
  } as never);
  try {
    renderLiveView({
      agentState: {},
      messages: [],
      putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
      replay: startedTwo(Date.parse("2026-09-27T21:16:16Z")),
    });
    const thread = await screen.findByTestId("agent-thread");
    const run = await within(thread).findByRole("button", { name: "Started 2 subagents" });
    expect(run).toHaveAttribute("aria-expanded", "false");
    const pane = screen.getByTestId("agent-activity-pane");
    await user.click(within(pane).getByRole("button", { name: /^echo quick/ }));
    await user.click(
      within(screen.getByTestId("agent-subagent-page")).getByTestId("agent-subagent-back")
    );
    expect(run).toHaveAttribute("aria-expanded", "true");
    expect(thread.querySelector('[data-tool-call-id="t2"]')?.closest("[hidden]")).toBeNull();
  } finally {
    read.mockRestore();
    restore();
  }
});

// The header says what the relay is doing: connecting until the session's first answer arrives on
// the tab's socket, live from then on, and reconnecting while that socket is lost.
test("the live view connects, goes live on the session's answer, and reconnects with the socket", async () => {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  expect(connectionStatus()).toEqual(["Connecting to the session"]);

  // An open socket is not yet an answer: the view goes live on its first frame.
  const first = sockets.latest();
  act(() => first.open());
  expect(first.subscribed("agent").view).toEqual({
    frames: AGENT_STREAM_STATE_FRAMES,
    kind: "agent",
    session_id: SESSION,
  });
  expect(connectionStatus()).toEqual(["Connecting to the session"]);
  answer(first, [assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Before the restart.")]);
  await within(screen.getByTestId("agent-thread")).findByText("Before the restart.");
  expect(connectionStatus()).toEqual(["Live"]);

  // Dispatch restarting (1012) is a gap the page shows until the next socket opens.
  act(() => first.restart());
  expect(connectionStatus()).toEqual(["Reconnecting"]);
  await waitFor(() => expect(sockets.latest()).not.toBe(first));
  const second = sockets.latest();
  act(() => second.open());
  expect(connectionStatus()).toEqual(["Live"]);
  expect(agentSubscription(second)).toBe(agentSubscription(first));
});

// Dispatch rotates every socket once it reaches its age. The new replay adds turns without
// taking back any turn this view already showed.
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

/** `frame`'s line under the id another plugin's publisher gives it. */
function renamed<F extends Extract<AgentStreamFrame, { kind: "message" }>>(
  frame: F,
  id: string
): F {
  return { ...frame, message: { ...frame.message, id } };
}

/** The session's replay with the host's cursor `earlier` before its first turn, on the page's
 *  current subscription. */
async function replayWithCursor(frames: AgentStreamFrame[], earlier: string): Promise<void> {
  const socket = sockets.latest();
  await act(async () => {
    socket.receive({
      type: "agent",
      sub: agentSubscription(socket),
      event: "replay",
      data: { earlier, frames, session_id: SESSION, v: 1 },
    });
  });
}

/**
 * The session's publisher starting again in a new process while the page watches, as a change of
 * the session's plugin starts it: the process's notice on the live subject has the page subscribe
 * again, and the new subscription brings its replay, `earlier` its cursor.
 */
async function replayFromNewProcess(
  frames: AgentStreamFrame[],
  notice: number,
  earlier: string | null = null
): Promise<void> {
  const socket = sockets.latest();
  const replayNeeded: AgentStreamReplayNeededFrame = { kind: "replay-needed", seq: notice, v: 1 };
  act(() => {
    socket.receive({
      type: "agent",
      sub: agentSubscription(socket),
      event: "frame",
      data: replayNeeded,
    });
  });
  await act(async () => {
    const sub = agentSubscription(socket);
    socket.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
    socket.receive({
      type: "agent",
      sub,
      event: "replay",
      data: { earlier, frames, session_id: SESSION, unwatchedThrough: notice, v: 1 },
    });
  });
}

// A Codex session watched across two changes of its plugin: each new process replays the whole
// rollout under ids of its own and numbers its frames from its clock at its start, above the last
// process's. The page draws each line once, live, as a reload does, after a change back to the
// older plugin as well.
test("a later publisher process's replay of the same lines under its own ids draws each line once", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const words = "SO7 words W. Do not call a tool. Reply only ACK-W.";
  const ack = "ACK-W";
  const line = "01a28bb8-b2d2-7c33-b014-8e52fb6dd056";
  const reply = "msg_04c48c545d63bf7a016b25d114469887d18bfede3708369b40";
  const olderPlugin = (start: number) => [
    renamed(userFrame(start * 1_000 + 1, at, words), `u${at}:${line}`),
    renamed(assistantFrame(start * 1_000 + 2, at + 1_000, ack), `a${at + 1_000}`),
  ];
  const newerPlugin = (start: number) => [
    renamed(userFrame(start * 1_000 + 1, at, words), line),
    renamed(assistantFrame(start * 1_000 + 2, at + 1_000, ack), reply),
  ];
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: olderPlugin(at + 2_000),
  });
  const thread = within(await screen.findByTestId("agent-thread"));
  await thread.findByText(ack);
  expect(drawnTurns()).toEqual([`u${at}:${line}`, `a${at + 1_000}`]);

  const newer = at + 60_000;
  await replayFromNewProcess(newerPlugin(newer), newer * 1_000 + 2);
  expect(drawnTurns()).toEqual([line, reply]);
  expect(thread.getAllByText(words)).toHaveLength(1);
  expect(thread.getAllByText(ack)).toHaveLength(1);

  const older = at + 120_000;
  await replayFromNewProcess(olderPlugin(older), older * 1_000 + 2);
  expect(drawnTurns()).toEqual([`u${at}:${line}`, `a${at + 1_000}`]);
});

// The same change while the page holds turns an earlier page read and a Send no turn took yet. The
// new process's replay starts after the turns the page read, which stay, as does the Send; the
// lines it repeats stand once, under its ids, and the stretch before them, which the page held
// whole, asks for no read.
test("a later publisher process's replay keeps a Send and the turns an earlier page read", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const older = at * 1_000;
  const newer = (at + 60_000) * 1_000;
  const first = "The first line, which a page read.";
  const second = "The second line, which the same page read.";
  const third = "The third line, which both processes replay.";
  const fourth = "The fourth line, which both processes replay.";
  const fifth = "A line only the new process wrote.";
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [
      renamed(userFrame(AGENT_STREAM_TRANSCRIPT_SEQ, at, first), "older-first"),
      renamed(assistantFrame(AGENT_STREAM_TRANSCRIPT_SEQ, at + 1_000, second), "older-second"),
    ],
    kind: "history",
    session_id: SESSION,
    v: 1,
  });
  spies.push(read);
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
  });
  await replayWithCursor(
    [
      renamed(userFrame(older + 3, at + 2_000, third), "older-third"),
      renamed(assistantFrame(older + 4, at + 3_000, fourth), "older-fourth"),
    ],
    "before:older-third"
  );
  const thread = within(await screen.findByTestId("agent-thread"));
  await userEvent.setup().click(await thread.findByRole("button", { name: "Load earlier turns" }));
  await thread.findByText(first);
  await sendMade(GAP_SEND);

  await replayFromNewProcess(
    [
      renamed(userFrame(newer + 3, at + 2_000, third), "newer-third"),
      renamed(assistantFrame(newer + 4, at + 3_000, fourth), "newer-fourth"),
      renamed(userFrame(newer + 5, at + 4_000, fifth), "newer-fifth"),
    ],
    newer + 5,
    "before:newer-third"
  );
  await thread.findByText(fifth);
  const lines = [first, second, third, fourth, fifth, GAP_SEND];
  expect(lines.map((text) => thread.queryAllByText(text).length)).toEqual(lines.map(() => 1));
  expect(drawnTurns().filter((turn) => turn !== "dispatch:sent")).toEqual([
    "older-first",
    "older-second",
    "newer-third",
    "newer-fourth",
    "newer-fifth",
  ]);
  expect(drawnTurns()).toContain("dispatch:sent");
  expect(thread.queryByTestId("agent-history-gap")).toBeNull();
  expect(read.mock.calls.map(([, cursor]) => cursor)).toEqual(["before:older-third"]);
});

// A later process whose replay starts after every turn the page held, as when the page missed more
// than a replay's worth while the plugin changed: the line between them reads the new process's
// pages, the last of which repeats the turns the page held under its own ids. Each line stands
// once, and the Send and the stored message stay.
test("a later publisher process's page takes the place of the turns it repeats under its own ids", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const older = at * 1_000;
  const newer = (at + 60_000) * 1_000;
  const stored = "A message Dispatch stored for the session.";
  const lines = ["Line one.", "Line two.", "Line three.", "Line four.", "Line five.", "Line six."];
  const names = ["first", "second", "third", "fourth", "fifth", "sixth"];
  const line = (seq: number, index: number, process: "older" | "newer") =>
    renamed(userFrame(seq, at + index * 1_000, lines[index] ?? ""), `${process}-${names[index]}`);
  const pages: Partial<Record<string, { earlier?: string; frames: AgentStreamFrame[] }>> = {
    "before:newer-fifth": {
      earlier: "before:newer-third",
      frames: [2, 3].map((index) => line(AGENT_STREAM_TRANSCRIPT_SEQ, index, "newer")),
    },
    "before:newer-third": {
      frames: [0, 1].map((index) => line(AGENT_STREAM_TRANSCRIPT_SEQ, index, "newer")),
    },
  };
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(async (_session, cursor) => {
    const page = pages[cursor];
    if (page === undefined) throw new Error(`no page before ${cursor}`);
    return { ...page, kind: "history", session_id: SESSION, v: 1 };
  });
  spies.push(read);
  renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", stored), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: [line(older + 1, 0, "older"), line(older + 2, 1, "older")],
  });
  const thread = within(await screen.findByTestId("agent-thread"));
  await thread.findByText("Line two.");
  await sendMade(GAP_SEND);

  await replayFromNewProcess(
    [line(newer + 5, 4, "newer"), line(newer + 6, 5, "newer")],
    newer + 6,
    "before:newer-fifth"
  );
  await waitFor(() =>
    expect(
      drawnTurns().filter((turn) => turn.startsWith("newer-") || turn.startsWith("older-"))
    ).toEqual(names.map((name) => `newer-${name}`))
  );
  const shown = [...lines, stored, GAP_SEND];
  expect(shown.map((text) => thread.queryAllByText(text).length)).toEqual(shown.map(() => 1));
  expect(drawnTurns()).toEqual(expect.arrayContaining(["dispatch:m1", "dispatch:sent"]));
  expect(read.mock.calls.map(([, cursor]) => cursor)).toEqual([
    "before:newer-fifth",
    "before:newer-third",
  ]);
});

// With no replay of a later process, a page only adds, even where it leaves out a turn the page
// holds in its stretch: here one that arrived after the replay that left it out.
test("with no later publisher process, a page only adds to the turns, the Send and the stored message", async () => {
  const at = Date.parse("2026-09-27T21:16:16Z");
  const older = at * 1_000;
  const stored = "A message Dispatch stored for the session.";
  const early = "A turn the page leaves out.";
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [
      renamed(userFrame(AGENT_STREAM_TRANSCRIPT_SEQ, at, "Line one."), "older-first"),
      renamed(assistantFrame(AGENT_STREAM_TRANSCRIPT_SEQ, at + 1_000, "Line two."), "older-second"),
    ],
    kind: "history",
    session_id: SESSION,
    v: 1,
  });
  spies.push(read);
  const view = renderLiveView({
    agentState: {},
    messages: [{ message: message("m1", stored), replies: [] }],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
  });
  const tail = [
    renamed(userFrame(older + 3, at + 2_000, "Line three."), "older-third"),
    renamed(assistantFrame(older + 4, at + 3_000, "Line four."), "older-fourth"),
  ];
  await replayWithCursor(tail, "before:older-third");
  view.frame(renamed(userFrame(older + 2, at + 500, early), "older-early"));
  const thread = within(await screen.findByTestId("agent-thread"));
  await thread.findByText(early);
  await sendMade(GAP_SEND);
  // The same process again, after a reconnect: its replay repeats the turns it held.
  await replayAfterDrop(tail, "before:older-third");

  await userEvent.setup().click(await thread.findByRole("button", { name: "Load earlier turns" }));
  await thread.findByText("Line one.");
  const shown = ["Line one.", early, "Line two.", "Line three.", "Line four.", stored, GAP_SEND];
  expect(shown.map((text) => thread.queryAllByText(text).length)).toEqual(shown.map(() => 1));
  expect(drawnTurns().filter((turn) => turn.startsWith("older-"))).toEqual([
    "older-first",
    "older-early",
    "older-second",
    "older-third",
    "older-fourth",
  ]);
  expect(drawnTurns()).toEqual(expect.arrayContaining(["dispatch:m1", "dispatch:sent"]));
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

/** The tab's socket dropping and the next one replaying `frames`, which start after a gap unless
 *  they reach the turns the view held. `earlier` is the host's cursor before them; left out, the
 *  replay is from a plugin with no history to page. */
async function replayAfterDrop(
  frames: AgentStreamFrame[],
  earlier?: string,
  dispatchCards = true
): Promise<void> {
  act(() => sockets.latest().drop(LIVE_SOCKET_MAX_AGE_CLOSE));
  const socket = sockets.latest();
  // Awaited: with a cursor, the gap's own read starts from a microtask of the replay's effect.
  await act(async () => {
    socket.open();
    const sub = agentSubscription(socket);
    socket.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
    socket.receive({
      type: "agent",
      sub,
      event: "replay",
      data: replayOf(frames, SESSION, dispatchCards, earlier),
    });
  });
}

const GAP_AT = Date.parse("2026-09-27T21:16:16Z");
/** The cursor a host gives before the first turn it replays at `GAP_AT`. */
const GAP_CURSOR = `before:u${GAP_AT}`;
const BEFORE_GAP = "The last turn before the socket dropped.";
const AFTER_GAP = "A later turn the same replay carries.";
const GAP_COMMAND = "!cat missing.txt";
const GAP_OUTPUT = "cat: missing.txt: No such file or directory";
const GAP_SEND = "Deploy the dashboard.";

/** A transcript whose first turn after a gap is drawn in `row`, found by a text it shows and its
 *  key: the turn's own row, or one standing in for it. */
interface GapRowShape {
  readonly name: string;
  /** What Dispatch holds for the session when the view opens. */
  readonly messages: AgentConversationRead[];
  /** The first socket's replay after `BEFORE_GAP`, all before the drop. */
  readonly replay: AgentStreamFrame[];
  /** What happens once the first replay shows, before the socket drops. */
  readonly before?: (view: LiveView) => Promise<void>;
  /** The first turn the next socket replays: the newer side of the gap. */
  readonly newer: AgentStreamFrame;
  /** The next replay's cursor (`replayAfterDrop`). */
  readonly earlier: string | undefined;
  readonly row: { readonly text: string; readonly key: RegExp };
}

/** Sends `body`, which Dispatch makes as `sent`, and waits for its row to name that message.
 *  Returns the stand-in that answered the POST. */
async function sendMade(body: string) {
  const post = answerAgentMessages().mockImplementation(async (_session, input) =>
    message("sent", input.body)
  );
  await modeSettled("steer");
  await sendFromLiveView(userEvent.setup(), body);
  const row = screen.getByText(body).closest("[data-message-id]");
  await waitFor(() => expect(row).toHaveAttribute("data-dispatch-turn", "dispatch:sent"));
  return post;
}

/** The person's `!` line stored with the session's report of it, which its own row shows. */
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
      // Dispatch made the message but its answer was lost: the Send waits for its read.
      answerAgentMessages().mockRejectedValue(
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

// Every gap in the view shows its line. History names the turn after a gap by its frame, and a
// frame the transcript draws in no row of its own - a report its stored command already shows, a
// repeat of one turn, a turn a Send holds back or took - is shown by the row standing in for it,
// so the line sits just before that row.
test.each(GAP_ROW_SHAPES)(
  "a gap's line is drawn just before the row that shows its newer turn: $name",
  async ({ before, earlier, messages, newer, replay, row }) => {
    // The gap's own read stays out, so the line stays as the replay drew it.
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
    // The replay's cursor decides the line: a page to read, or none from an older plugin.
    if (earlier === undefined) {
      expect(line).toHaveTextContent("This session cannot send earlier turns.");
    } else {
      expect(within(line).getByRole("button", { name: "Load missing turns" })).toBeTruthy();
    }
    expect(line.nextElementSibling).toBe(holder);
  }
);

// Dispatch relays a session's conversation only to a credential holding the `person` scope, which
// a signed-in browser holds. Refused, the view says it cannot reach the conversation, and that
// holds for this session: no reconnect of the tab's socket sends the view again or shows it
// reconnecting.
test("a missing-scope refusal shows the view unavailable", async () => {
  const queryClient = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  // The app's event feed rides the same socket, so the socket outlives the refused view.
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

// Two live views in one tab are two subscriptions on the tab's one socket, each answered on its
// own; leaving one lets only its subscription go.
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
    { frames: AGENT_STREAM_STATE_FRAMES, kind: "agent", session_id: SESSION },
    { frames: AGENT_STREAM_STATE_FRAMES, kind: "agent", session_id: REVIEWER },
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

/** The slash commands a session advertises (LEGION-394), in the order it lists them: one only its
 *  own terminal runs, listed first, and a prompt whose name holds another's as a substring. */
const COMMANDS: AgentStreamCommand[] = [
  { description: "Start a new session", name: "new", source: "builtin", terminalOnly: true },
  { description: "Compact the session's context", name: "compact", source: "builtin" },
  { description: "Show background jobs", name: "jobs", source: "builtin" },
  { name: "recompile", source: "prompt" },
];

function commandsFrame(seq: number, commands: AgentStreamCommand[]) {
  return { commands, kind: "commands", seq, v: 1 } as const satisfies AgentStreamFrame;
}

/** The live view of a session that sent `commands`, or none, with its composer's input. */
async function renderWithCommands(commands?: AgentStreamCommand[]): Promise<HTMLTextAreaElement> {
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    replay: commands === undefined ? [] : [commandsFrame(1, commands)],
  });
  const mode = (await screen.findByRole("combobox", {
    name: "Delivery mode",
  })) as HTMLSelectElement;
  await waitFor(() => expect(mode.value).toBe("steer"));
  return within(screen.getByTestId("agent-composer")).getByRole("textbox") as HTMLTextAreaElement;
}

/**
 * Writes `value` into the live composer, as one edit: the trigger popover follows every edit,
 * and a `clear` before the paste would be a delete it follows and a list it closed.
 */
async function type(user: UserEvent, input: HTMLTextAreaElement, value: string): Promise<void> {
  await user.click(input);
  await user.keyboard("{Control>}a{/Control}");
  await user.paste(value);
}

/** Moves the caret back to `at` with the arrow key a person would use: the composer reads
 *  `selectionStart` on every move of the caret, which is how the menu follows the caret rather
 *  than the last keystroke. The caret sits at the end of what was written. */
async function caretAt(user: UserEvent, input: HTMLTextAreaElement, at: number): Promise<void> {
  await user.keyboard("{ArrowLeft}".repeat(input.value.length - at));
}

function commandOptions(): string[] {
  return within(screen.getByRole("listbox", { name: "Slash commands" }))
    .queryAllByRole("option")
    .map((option) => option.textContent ?? "");
}

/** The three delivery-mode rows this session's list leads with, in the "Send as" order. */
const MODE_OPTIONS = ["Senddelivery mode", "Asidedelivery mode", "BTWdelivery mode"];

// A message that starts with `/` is a command line at the session's terminal, so the composer
// completes the session's own commands there, behind the delivery modes the list always offers:
// every runnable command first, one only its terminal runs after them (listed, so the person
// learns it will not run here), and as the person types, names that start with what they typed
// before names that merely hold it.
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

// Picking a command writes what the person would have typed at the terminal, never a directive
// the session would receive as markup, and Send carries it to the session unchanged.
test("picking a command puts /name in the message as plain text, and Enter sends it unchanged", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    async (_session, input) => message("sent", input.body)
  );
  spies.push(createAgentMessage);
  const input = await renderWithCommands(COMMANDS);

  await type(user, input, "/co");
  await waitFor(() => expect(commandOptions()).toHaveLength(2));
  // The paste left the caret in the input, so Enter reaches the open list.
  await user.keyboard("{Enter}");
  await waitFor(() => expect(input.value).toBe("/compact "));
  expect(screen.queryByRole("listbox", { name: "Slash commands" })).not.toBeInTheDocument();

  // With the list closed Enter is the composer's own Send again.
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

// The list is the keyboard's while it is open, and Escape hands Enter back to sending.
test("arrow keys move through the commands, and after Escape Enter sends what was typed", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    async (_session, input) => message("sent", input.body)
  );
  spies.push(createAgentMessage);
  const input = await renderWithCommands(COMMANDS);

  await type(user, input, "/");
  await waitFor(() => expect(commandOptions()).toHaveLength(MODE_OPTIONS.length + 4));
  // Four steps down from the first mode row reaches the second command, so the arrows are shown
  // crossing from the modes into the session's own commands.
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

// A session with every skill installed lists hundreds of commands; the list shows the best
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

// A command completion is offered only where the session has a list and takes the box as input
// it runs: a session that sent no command list has nothing to complete, and a BTW is a side
// question the session answers rather than input it runs. The delivery modes are the list's own
// rows and are offered throughout, since picking one is how a reader leaves BTW without reaching
// for the header. A query no mode and no command matches opens no list at all: an empty listbox
// says nothing and would take the Enter meant for Send.
test("no command completion is offered without a command list or in BTW", async () => {
  const user = userEvent.setup();
  const silent = await renderWithCommands();
  await type(user, silent, "/");
  await waitFor(() => expect(commandOptions()).toEqual(MODE_OPTIONS));

  // The second page opens the same session for the same login in the same tab, which restores
  // the draft the first page kept for a reload, so the first page's person signs out first.
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  for (const client of clients.splice(0)) {
    liveViewsOf(client).signOut("sami");
    liveSocketFor(client).close();
  }
  const input = await renderWithCommands(COMMANDS);

  await user.selectOptions(screen.getByRole("combobox", { name: "Delivery mode" }), "btw");
  await waitFor(() => expect(input).toHaveAccessibleName(/^Delivered as BTW/));
  await type(user, input, "/");
  await waitFor(() => expect(commandOptions()).toEqual(MODE_OPTIONS));
  await onFakeClock(async () => {
    await type(userOnFakeClock(), input, "/co");
    await jump(50);
  });
  expect(slashList()).not.toBeInTheDocument();
});

/** A description longer than its row, which the list shows whole rather than cutting (R5). */
const ASD_DESCRIPTION =
  "Use when English text must be parsed without a human to resolve ambiguity: tool descriptions, specifications, and the prompts a session runs unattended.";

/** A session whose list holds a skill. A skill reaches the viewer as `skill:<name>`
 *  (`AgentStreamCommand` in `packages/contracts/src/agent-stream.ts`, and the publisher's
 *  `refreshAgentStreamCommands` passes the host's names through), which is what a pick at the
 *  start of the message sends and what a pick inside a sentence drops. */
const SKILLS: AgentStreamCommand[] = [
  { description: "Compact the session's context", name: "compact", source: "builtin" },
  { description: ASD_DESCRIPTION, name: "skill:asd-ste100", source: "skill" },
];

function slashList(): HTMLElement | null {
  return screen.queryByRole("listbox", { name: "Slash commands" });
}

/** What the menu offers with `text` in the box and the caret at its end. The box is emptied
 *  first, so each answer is this text's and not the last one's. */
async function optionsFor(
  user: UserEvent,
  input: HTMLTextAreaElement,
  text: string
): Promise<string[]> {
  await typeAfresh(user, input, text);
  await waitFor(() => expect(slashList()).not.toBeNull());
  return commandOptions();
}

/** Whether the menu opens at all for `text`. Nothing opening is no event to wait for, so this
 *  gives the view its moment on the fake clock, where the moment costs no real time, and then
 *  looks, as the cases above for a BTW do. */
async function opensFor(input: HTMLTextAreaElement, text: string): Promise<boolean> {
  await onFakeClock(async () => {
    await typeAfresh(userOnFakeClock(), input, text);
    await jump(50);
  });
  return slashList() !== null;
}

/** Empties the box, then writes `text` in it. The emptying is an edit of its own, so the menu
 *  the case before left open is closed before this text arrives. */
async function typeAfresh(
  user: UserEvent,
  input: HTMLTextAreaElement,
  text: string
): Promise<void> {
  await user.clear(input);
  await waitFor(() => expect(slashList()).toBeNull());
  await type(user, input, text);
}

// The menu belongs to the `/` the caret sits in, wherever that is: a person naming a skill
// halfway through a sentence gets the same help as one typing a command line. A `/` inside a
// word is part of that word - a path, a date - and completing it would wreck what was typed.
// The delivery modes lead every list the `/` opens, wherever that `/` sits: picking one is how
// a reader sets "Send as" without reaching for the row under the box.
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

// What a pick writes is what the message means there. At the start it is the command line the
// session runs, with the `skill:` the session knows the skill by; inside a sentence nothing is
// run, so it is the skill's own name, with neither the slash nor that prefix.
test("a pick at the start writes the runnable command, and one inside a sentence the bare name", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    async (_session, input) => message("sent", input.body)
  );
  spies.push(createAgentMessage);
  const input = await renderWithCommands(SKILLS);

  await type(user, input, "/skil");
  await waitFor(() => expect(commandOptions()).toHaveLength(1));
  // The paste left the caret in the box, so Tab reaches the open list, which picks on it.
  await user.keyboard("{Tab}");
  await waitFor(() => expect(input.value).toBe("/skill:asd-ste100 "));

  // Send carries that command line to the session unchanged, which is what makes it runnable.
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

  // The caret inside the name, with the sentence running on after it: the pick replaces that
  // token and nothing else, so the rest of what was written stays where it was.
  await type(user, input, "please read /asd before you start");
  await waitFor(() => expect(slashList()).toBeNull());
  await caretAt(user, input, "please read /asd".length);
  await waitFor(() => expect(commandOptions()).toHaveLength(1));
  await user.keyboard("{Tab}");
  await waitFor(() => expect(input.value).toBe("please read asd-ste100 before you start"));
});

// A row is read to learn what the command does. Cut at the row's width, the half that says it is
// the half that goes, so the description wraps instead of ending in an ellipsis.
test("a row shows its whole description rather than cutting it", async () => {
  const user = userEvent.setup();
  const input = await renderWithCommands(SKILLS);

  await type(user, input, "/asd");
  await waitFor(() => expect(commandOptions()).toHaveLength(1));
  const row = within(screen.getByRole("listbox", { name: "Slash commands" })).getByRole("option");
  const description = within(row).getByText(ASD_DESCRIPTION);
  expect(description.className).not.toContain("truncate");
  expect(description.className).not.toContain("line-clamp");
  expect(description).not.toHaveAttribute("title");
});

// Picking a mode from the list is the header's "Send as" pick: it sets the mode, writes nothing
// into the message, and keeps whatever was typed after the name.
test("picking a delivery mode from the slash list sets Send as and writes no text", async () => {
  const user = userEvent.setup();
  const input = await renderWithCommands(COMMANDS);
  const mode = screen.getByRole("combobox", { name: "Delivery mode" }) as HTMLSelectElement;

  await type(user, input, "/bt");
  await waitFor(() => expect(commandOptions()).toEqual(["BTWdelivery mode"]));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(mode.value).toBe("btw"));
  expect(input.value).toBe("");
  expect(screen.queryByRole("listbox", { name: "Slash commands" })).not.toBeInTheDocument();
});

// The highlight is the reader's until they move it. The page renders again at every frame of the
// stream, and a list the popover is handed anew puts its highlight back on its first row, so a
// reader arrowing down while the session wrote was sent back to Send. The session sent no
// commands, so both lists the popover is handed - the modes and the commands - are the view's own.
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

  // Enter picks the row the reader moved to.
  await user.keyboard("{Enter}");
  const mode = screen.getByRole("combobox", { name: "Delivery mode" }) as HTMLSelectElement;
  await waitFor(() => expect(mode.value).toBe("aside"));
});

/** The models a session lists, in its own order: two providers interleaved, and a custom
 *  provider's id holding an `@` and a trailing `:<level>`, which a pick must send unchanged. */
const MODELS = ["anthropic/model-a", "openai/model-c", "anthropic/model-b", "custom/model@v2:high"];

/** A reported settings frame (INFRA-195): model-a at thinking `auto`, unless `fields` say
 *  otherwise. */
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

/** The commands of a session that runs `/model` and `/effort` from Dispatch. */
const SWITCHES: AgentStreamCommand[] = [
  ...COMMANDS,
  { name: "model", source: "builtin" },
  { name: "effort", source: "builtin" },
];

/** The live view of a session reporting `replay`, once its model picker is on screen. */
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

function picker(name: "Model" | "Thinking level"): HTMLSelectElement {
  return screen.getByRole("combobox", { name }) as HTMLSelectElement;
}

/** Whether a pending switch holds the picker: `aria-disabled`, so it keeps focus and its keys. */
function held(select: HTMLSelectElement): boolean {
  return select.getAttribute("aria-disabled") === "true";
}

/** Answers each switch's send as Dispatch stores it: the person's message, its attempt sent. */
function spyOnSwitchSends() {
  let count = 0;
  const createAgentMessage = answerAgentMessages().mockImplementation(async (_session, input) => {
    count += 1;
    return message(`switch-${count}`, input.body);
  });
  spies.push(createAgentMessage);
  return createAgentMessage;
}

/** The session's reply to stored message `id`. */
function sessionReply(id: string, body: string): Message {
  return message(`reply-${id}`, body, {
    author: { id: SESSION, kind: "session" },
    created_at: "2026-09-27T21:17:16Z",
    in_reply_to: id,
  });
}

// The header shows the model and thinking level the session's newest settings frame reports
// (INFRA-195), over the last turn's model, before any turn runs on them, and a change made
// anywhere else (the terminal, a fallback) as its frame arrives. What the header renders of a
// view, the pickers' options and keys included, is `SessionSettings.test.tsx`'s.
test("the header shows the model and thinking level each settings frame reports, as it arrives", async () => {
  const view = await renderWithPickers([
    assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Done.", "anthropic/old-model"),
    settingsFrame(2),
    commandsFrame(3, SWITCHES),
  ]);

  expect(picker("Model").value).toBe("anthropic/model-a");
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
  expect(picker("Thinking level").value).toBe("auto");
  expect(screen.queryByTestId("agent-settings-notice")).not.toBeInTheDocument();

  view.frame(
    settingsFrame(4, {
      model: "openai/fallback",
      thinking: { level: null, levels: ["low", "high"] },
    })
  );
  await waitFor(() => expect(picker("Model").value).toBe("openai/fallback"));
  expect(screen.getByTestId("agent-session-model").textContent).toBe("openai/fallback");
  expect(picker("Thinking level").value).toBe("");
  expect(screen.getByTestId("agent-session-thinking").textContent).toBe("model default");
});

// A session that does not answer the live view at all gets no settings notice: the empty
// transcript's own explanation says why, and the header says it is not answering rather than live.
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

// INFRA-4325, R2. A session that does not answer the live view while Dispatch keeps messages
// with it shows those messages, with one line above them, outside the scroller, saying why
// nothing streams in; the empty slot's text is not drawn as well. Its answering again takes the
// header back to live and the line away, without a reload.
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

// A view that showed turns the session streamed can lose the turns that came after them: Dispatch
// ends a view whose session stops answering while the view waits for its replay, and the view the
// page opens again hears that nobody answers. The line above the turns the view holds then says
// that records may be missing, beside why the session is not answering.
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

  // Dispatch ends the view, the page opens it again, and the relay says nobody answers.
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

// A session that never streamed a turn to the view has none to miss: the relay's word that nobody
// answers keeps the line it had, above the messages Dispatch keeps.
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

// R2. The relay's word that a session is silent outlives a lost socket: the header says the
// socket is reconnecting, which is the view's own connection, and the empty transcript keeps the
// relay's explanation rather than promising the next turn, until the relay answers again.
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

// R2. The same over the messages Dispatch keeps: the line above them stays through a reconnect.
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

// A session that answers shows neither line, with turns or without, and reads live.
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

// R2. A session can stop answering its heartbeats before the relay says it is silent, so the
// registry's poll tells the open view too: a session it next lists as unresponsive is named so in
// the header, with when it was last seen, in place of Live, and the line above the turns it
// streamed says what the list says, until a read lists it live again.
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

// R2. No frame ends the registry's word: a session the list holds as unresponsive has not ended
// and may still stream, and a turn it streams shows under the same header and the same line,
// which says only what the list says. A lost socket is the view's own connection, said beside
// the note, and the line stays through it.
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

// R2. A session the view has seen listed and the registry's next read no longer holds has left
// it: the header says so in place of Live, the transcript says what the list says - in its empty
// slot, then above a turn the session still streams, which ends nothing - and a read that lists
// it again takes both back.
test("a listed session the registry next leaves out reads not in the session list until it is listed again", async () => {
  const view = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    responding: true,
  });
  await screen.findByTestId("agent-footer-machine");
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(NOTHING_YET_TEXT);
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

// R2. Only a session the view has seen listed can leave the list: one the registry never held
// whose relay answers is no silent session, and its next turn still appears as it happens.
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
  expect(screen.getByTestId("agent-thread-empty").textContent).toBe(NOTHING_YET_TEXT);
  expect(screen.queryByTestId("agent-silence-line")).not.toBeInTheDocument();
});

// R2 (INFRA-4325, the tester's red test of the review round at ead082ee). A failed read of the
// registry list is no later current list, so the registry's last word on the session stands
// through it: the Unresponsive note the header keeps from that word is not drawn beside Live, and
// the transcript keeps the line that says what the list said; a session the list no longer held
// still reads as not in the list. Measured in a browser at ead082ee: after the list marked the
// session unresponsive, a refilling read drew "Live" beside "Unresponsive · seen just now", and the
// line went; after the session left the list, an unreachable read drew "Live" and no line.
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

/** The registry's two words that a session is silent, beside the relay's: the list its next read
 *  returns, the sentence the transcript says that list's word in, and whether the header keeps
 *  its Unresponsive note beside Not answering, which only a list that holds the session does. */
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

// R2 (INFRA-4325, spec v4). The relay and the registry's last list can both say a session is
// silent, and then the transcript names each in its own words: the relay's reason first, since it
// is the one that says nothing streams, then the list's sentence as it reads alone - above the
// messages Dispatch keeps, or in the empty slot's place. The header reads Not answering, the
// relay's word, which no fact of the list changes: beside the Unresponsive note for a session the
// list holds as unresponsive, and with no not-listed presence for one it no longer holds. Only a
// session the view saw listed can leave the list, so the first read holds it.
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

// A pick is the person's own Send of what they would type at the session's terminal: always a
// Send, since a BTW is a side question the session does not run, and the id exactly as the
// session listed it, even one `/model` could read a role or a level into. It asks for a session
// that is running now (`connected_only`): a line stored for one that is not would change its
// model at an unknown later time (INFRA-626).
test("a pick sends /model or /effort as a Send for a running session, whatever Send as says, the id unchanged", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOnSwitchSends();
  const send = spyOn(api, "send");
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);
  await user.selectOptions(screen.getByRole("combobox", { name: "Delivery mode" }), "btw");

  await user.selectOptions(picker("Model"), "custom/model@v2:high");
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

  await user.selectOptions(picker("Thinking level"), "high");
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

// One switch at a time, and the person's next prompt from this page reaches the session only
// after the switch answered. The header's values come from the session's frames alone, so the
// reply and the frame may arrive in either order. What a held picker does with a pick is
// `SessionSettings.test.tsx`'s.
test("while a switch waits the pickers and Send hold, and its reply and frame land in either order", async () => {
  const user = userEvent.setup();
  const createAgentMessage = spyOnSwitchSends();
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);
  const input = within(screen.getByTestId("agent-composer")).getByRole(
    "textbox"
  ) as HTMLTextAreaElement;
  await type(user, input, "and then run the tests");
  await waitFor(() => expect(sendHeld()).toBe(false));

  // The reply before the frame.
  await user.selectOptions(picker("Model"), "anthropic/model-b");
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
  // Nothing the session has not reported shows.
  expect(picker("Model").value).toBe("anthropic/model-a");

  const first = message("switch-1", "/model anthropic/model-b");
  await view.storeThread([
    { message: first, replies: [sessionReply("switch-1", "Model set to anthropic/model-b.")] },
  ]);
  await waitFor(() =>
    expect(screen.getByTestId("agent-switch-status").textContent).toBe(
      "The session answered: Model set to anthropic/model-b."
    )
  );
  expect(picker("Model").value).toBe("anthropic/model-a");
  expect(held(picker("Model"))).toBe(false);
  expect(sendHeld()).toBe(false);
  view.frame(settingsFrame(3, { model: "anthropic/model-b" }));
  await waitFor(() => expect(picker("Model").value).toBe("anthropic/model-b"));

  // The frame before the reply.
  await user.selectOptions(picker("Thinking level"), "high");
  await waitFor(() => expect(sendHeld()).toBe(true));
  view.frame(
    settingsFrame(4, {
      model: "anthropic/model-b",
      thinking: { level: "high", levels: ["auto", "low", "high"] },
    })
  );
  await waitFor(() => expect(picker("Thinking level").value).toBe("high"));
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
  expect(picker("Thinking level").value).toBe("high");
});

// A switch the session refuses publishes no new frame: the header keeps what the session last
// reported, and the line under it is the session's own reason.
test("a refused switch shows the session's reason and the header keeps its values", async () => {
  const user = userEvent.setup();
  spyOnSwitchSends();
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);

  await user.selectOptions(picker("Model"), "openai/model-c");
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
  expect(picker("Model").value).toBe("anthropic/model-a");
  expect(screen.getByTestId("agent-session-model").textContent).toBe("anthropic/model-a");
  expect(picker("Thinking level").value).toBe("auto");
});

/** What the header says of a switch the reader stopped or whose key ran out: it may have reached
 *  the session, and picking again is a switch of its own, since the header offers no Retry. */
const stoppedSwitch = stoppedWriteNote("the switch", "sent", {
  anew: "Picking a model or thinking level again sends a new switch.",
});

// A switch tried until Dispatch has forgotten its key is sent no more: the page says it may have
// been sent and that picking again sends a new switch, and the pickers are the reader's again, to
// send that new switch with.
test("a switch whose key has run out says so, and frees the pickers", async () => {
  const createAgentMessage = answerAgentMessages().mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
  );
  spies.push(createAgentMessage);
  await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);

  await onFakeClock(async () => {
    const user = userOnFakeClock();
    await user.selectOptions(picker("Model"), "anthropic/model-b");
    await tick(0);
    expect(createAgentMessage).toHaveBeenCalledTimes(1);

    // One jump crosses the key's whole life in a single round, which the shared stepping `tick`
    // would walk 500 ms at a time.
    await jump(IDEMPOTENCY_KEY_TTL_MS);
    expect(screen.getByTestId("agent-send-error").textContent).toBe(stoppedSwitch);
    expect(held(picker("Model"))).toBe(false);
  });
});

// A switch the reader stopped may have reached the session, and the header offers no Retry of it:
// picking again sends a switch of its own, under a new key. So the page says that, and not the
// composer's words, which promise a Retry under the same key that nothing here makes.
test("a switch the reader stopped says picking again sends a new switch", async () => {
  const createAgentMessage = answerAgentMessages().mockRejectedValue(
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
    const user = userOnFakeClock();
    await user.selectOptions(picker("Model"), "anthropic/model-b");
    await jump(SEND_DEADLINE_MS);
    const late = writesOf(view)
      .rows()
      .find((row) => row.label.startsWith("Switch "));
    expect(late?.status).toBe("late");
    act(() => writesOf(view).stop(late?.id ?? 0));
    await jump(30 * 60_000);
    expect(screen.getByTestId("agent-send-error").textContent).toBe(stoppedSwitch);
    expect(held(picker("Model"))).toBe(false);
  });
});

/** A turn the session is still producing: the thread is mid-turn while it lasts. */
const MID_TURN = [
  assistantFrame(1, Date.parse("2026-09-27T21:16:16Z"), "Working", undefined, true),
];

function composer(): HTMLElement {
  return screen.getByTestId("agent-composer");
}

/** What the one line under the message box reads: the Send control's own words about the next
 *  press, and nothing at rest (INFRA-812, R6). */
function composerHint(): string {
  return within(composer()).getByTestId("agent-composer-hint").textContent ?? "";
}

function composerInput(): HTMLTextAreaElement {
  return within(composer()).getByRole("textbox") as HTMLTextAreaElement;
}

/** The composer's Send, by what it reads: "Send", or "Sending…" while a send is out. */
function sendButton(name = "Send"): HTMLButtonElement {
  return within(composer()).getByRole("button", { name }) as HTMLButtonElement;
}

/** Whether Send is held, as a pending switch holds it: `aria-disabled`, never `disabled`, so a
 *  Send the reader pressed keeps the focus, and a press of it sends nothing. */
function sendHeld(): boolean {
  return heldNotDisabled(sendButton(), "Send");
}

/** Waits for the session list to settle the delivery mode on `expected`, then returns the
 *  composer's input. */
async function modeSettled(expected: string): Promise<HTMLTextAreaElement> {
  const mode = (await screen.findByRole("combobox", {
    name: "Delivery mode",
  })) as HTMLSelectElement;
  await waitFor(() => expect(mode.value).toBe(expected));
  return composerInput();
}

/** Waits for the session's mid-turn text to show in the thread. */
async function midTurnShown(): Promise<void> {
  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Working");
}

/** Dispatch accepting every send. */
function acceptSends() {
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    async (_session, input) => message("sent", input.body)
  );
  spies.push(createAgentMessage);
  return createAgentMessage;
}

/** How a row answers a send Dispatch is holding. */
interface HeldSend {
  resolve: (sent: Message) => void;
  reject: (reason: Error) => void;
}

/** Dispatch holding every send until the row answers it: `held[n]` answers the nth. */
function holdSends() {
  const held: HeldSend[] = [];
  const createAgentMessage = answerAgentMessages().mockImplementation(() => {
    const answer = Promise.withResolvers<Message>();
    held.push(answer);
    return answer.promise;
  });
  spies.push(createAgentMessage);
  return { createAgentMessage, held };
}

/** Follows the in-app link to the session titled `title` and returns its composer's input. */
async function switchTo(
  user: UserEvent,
  title: "Planner" | "Reviewer"
): Promise<HTMLTextAreaElement> {
  await user.click(screen.getByRole("link", { name: `Switch to ${title}` }));
  await screen.findByRole("heading", { level: 1, name: new RegExp(title) });
  return composerInput();
}

// A person talks to a session while it works, as at its terminal: a turn still streaming does
// not hold Send, and a click sends at once, as Send, the session's default.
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

// Enter is the keyboard's Send, and a turn still streaming does not swallow it.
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
  // The paste left the caret in the box, so Enter is the composer's own Send.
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

// Send sends the message as written, so an opening indent stays indented code; a box of
// whitespace alone sends nothing.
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

// The session's host runs a `/` command or a `!` shell command only from the start of the body,
// so a message that opens with one after whitespace goes trimmed, and still acts as that command.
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

// An empty box is the one thing that refuses Send, and Send says so: on its title, as its
// accessible description, and on a line in the composer a reader without a pointer can see. It
// stays focusable (aria-disabled, not disabled), and neither a click nor Enter sends. With text
// the line reads nothing: how to send is explained on the help page, not by this press.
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
  // At rest the reason is the button's own, where a screen reader reaches it; the line under the
  // box prints nothing until a person tries (INFRA-812, R6).
  expect(
    within(composer())
      .getAllByText("Type a message first.")
      .filter((line) => !line.classList.contains("sr-only"))
  ).toHaveLength(0);

  // Send is `aria-disabled`, never `disabled`, so the press is delivered and refused.
  await onFakeClock(async () => {
    // The presses are the fake clock's user, so user-event's own waits move the held clock.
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

// A picture still uploading is not in the draft yet, so a message sent then would go without it
// and the picture's line would land in the next, empty draft. Send names the upload and takes no
// press, and Enter - the send's own key in this one box - is refused by the form it submits
// rather than handed back to the box, so the reader gets the reason the send waits instead of a
// stray line break in their message. The message once the upload lands carries the picture.
test("the live view's send waits for a pasted picture still uploading, by Send and by Enter", async () => {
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
    // The presses are the fake clock's user, so user-event's own waits move the held clock.
    const user = userOnFakeClock();
    await user.click(send);
    await user.click(input);
    await user.keyboard("{Enter}");
    await jump(50);
  });
  expect(createAgentMessage).not.toHaveBeenCalled();
  // The key the send owns is refused, not given to the box: nothing is typed into the draft.
  expect(composerInput().value).toBe("Look");
  // And what holds the send is on screen under the box the picture was pasted into.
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

// A send Dispatch refuses is not lost: the message is held on screen with the reason, for Retry or
// Discard, and the box is free for the next one.
test("a refused send keeps the message on screen and says why", async () => {
  const user = userEvent.setup();
  spies.push(
    spyOn(api, "createAgentMessage").mockRejectedValue(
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

// The held turn draws the draft by the renderer, as the message it becomes will be drawn: its
// formatting is drawn, and a mention the picker wrote reads as the party's name. Drawn as the
// characters typed, the turn would keep the asterisks.
test("a held message reads as the message it becomes, never as the source typed", async () => {
  const user = userEvent.setup();
  spies.push(
    spyOn(api, "createAgentMessage").mockRejectedValue(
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

// A refusal belongs to the session that sent the message. One landing while the reader is on
// another session leaves that session's box and screen alone, and is waiting, message and reason,
// when they go back. A send out on one session does not hold Send on another.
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
  // The rejection and the 50 ms it is given to reach the screen run on the fake clock, so the
  // wait costs no real time. The checks below then hold that nothing of the refusal reached the
  // session on screen; the refusal itself is read after switching back.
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

// Messages to one session go out one after another, in press order: Send stays open while one is
// out, and a press - a click or Enter - while one is out is its own message, which waits its turn.
// A refused send is one turn, however often a Retry of it is refused, and it no longer holds the
// line: its Retry joins behind what was pressed since.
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
  // The paste left the caret in the box, so Enter is this second press.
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

// What a person is writing to one session stays with it: switching to another shows that
// session's own box, and switching back finds the draft where it was left.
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

// A view that sleeps is unmounted altogether (INFRA-812, D6), so what the person was writing
// belongs to the session's entry in the live-view store, not to the composer: the view that
// wakes puts it back in the box. Before this the draft died with the view.
test("a draft outlives the view it was written in and comes back when it wakes", async () => {
  const user = userEvent.setup();
  const queryClient = renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  await type(user, await modeSettled("steer"), "half a question for the planner");

  // The view sleeps: nothing of it is mounted.
  cleanup();
  expect(screen.queryByTestId("agent-conversation")).not.toBeInTheDocument();

  renderPage(queryClient, SESSION, true);
  expect((await modeSettled("steer")).value).toBe("half a question for the planner");
});

// A model or thinking switch pending on a session holds that session's Send (it keeps reading
// "Send", and the line under the box repeats its waiting hint) and holds no other's; a
// message out on another session holds nothing there either, and neither a press of Send nor
// Enter sends anything while a switch holds. What the switch's own answer then does is the row
// above's (`while a switch waits the pickers and Send hold`), on the one session.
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

  await user.selectOptions(picker("Model"), "anthropic/model-b");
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
  // The presses and the 50 ms they are given run on the fake clock, so the wait costs no real time
  // and a send a press put out at once is counted below. That the presses sent nothing at all is
  // held after the switch back, where the box still holds the draft.
  await onFakeClock(async () => {
    const clockUser = userOnFakeClock();
    // The paste left the caret in the box: a switch holds this press, and nothing is sent.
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

  // Back on the planner, which the shell mounts as a view of its own keyed by its session: what
  // belongs to the session is here - the draft its entry kept - and the reviewer's send, still
  // out, shows nothing on this page.
  const back = await switchTo(user, "Planner");
  expect(back.value).toBe("and then run the tests");
  expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument();

  // Both messages land, so neither session is left with a write of its own out. The moment they
  // are given to reach the screen runs on the fake clock, so it costs no real time.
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

// A session advertising no delivery mode keeps today's behaviour mid-turn too: Send is
// pressable, the message goes as an aside, and the warning that it records a failed attempt
// stays up once Dispatch has recorded that failed attempt. A list holding only capabilities that
// are no mode is the same case as an empty one.
for (const capabilities of [[], ["future-capability"]]) {
  test(`a session listing ${JSON.stringify(capabilities)} still takes a mid-turn send as an aside`, async () => {
    const user = userEvent.setup();
    // What Dispatch answers for a session that takes no mode: the message stored, its one attempt
    // failed.
    const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
      async (_session, input) =>
        message("sent", input.body, {
          deliveries: [
            {
              ...messageDeliveryFields(),
              attempt: 1,
              created_at: "2026-09-27T21:16:15Z",
              delivery: input.delivery,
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
    // The send has landed, its failed attempt recorded, and the warning is still the page's.
    await waitFor(() => expect(screen.queryByTestId("agent-send-held")).not.toBeInTheDocument());
    expect(screen.getByTestId("agent-takes-no-messages")).toBeTruthy();
  });
}

/** The slash list's own box and the rows in it: happy-dom lays nothing out, computes no
 *  overflow and scrolls nothing, so what `whatScrolls` reads to find the box and the
 *  rectangles the placement measures are stated here (`features/doc/readers-place.ts`). */
const COMMAND_LIST_TOP = 100;
const COMMAND_LIST_HEIGHT = 120;
const COMMAND_ROW_HEIGHT = 40;

test("the list keeping its highlighted command in view is the page's own move", async () => {
  const user = userEvent.setup();
  const input = await renderWithCommands(COMMANDS);
  await type(user, input, "/");
  // The list opens with the delivery modes' rows above the session's own commands.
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

  // The arrows move the highlight through a list taller than the popover, so each highlighted
  // row is kept in view. That is the page moving what it draws, written through the one call
  // that records it (`placeInView`, `features/doc/readers-place.ts`), which measures what the
  // browser's own `scrollIntoView({ block: "nearest" })` would do: the fourth row is below the
  // fold, so its bottom edge comes to the list's bottom edge and no further.
  await user.keyboard("{ArrowDown}".repeat(3));

  await waitFor(() => expect(list.scrollTop).toBe(COMMAND_ROW_HEIGHT * 4 - COMMAND_LIST_HEIGHT));
  expect(thePageLeftItThere(list)).toBe(true);

  // A scrollbar drag of the reader's own leaves the list standing where the page did not.
  list.scrollTop = 20;
  expect(thePageLeftItThere(list)).toBe(false);
});

// A corrected issue message reaches the session's own page too: its byline carries the edit,
// and a deleted one reads as deleted where its text was.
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

/** Dispatch's answer to a pin write: the session's whole state, with the time it took the pin
 *  and none once the viewer unpinned it. */
function answerPinWrites(): Mock<typeof api.putAgentState> {
  return answerAgentStates().mockImplementation(async (_session, input) =>
    input.pinned === true
      ? { pinned_at: "2026-09-27T22:00:00Z", unread_replies: 0 }
      : { unread_replies: 0 }
  );
}

// A person pins an agent from its live view as well as from its row on the Agents page
// (INFRA-812, R1): the pin is theirs, so it is written to Dispatch and the rail lists the
// session at once.
test("the live view's header pins the session, and the rail lists it", async () => {
  const user = userEvent.setup();
  const putAgentState = answerPinWrites();
  renderLiveView({ agentState: {}, messages: [], putAgentState });

  const pin = await screen.findByRole("button", { name: "Pin Planner" });
  expect(pin).toHaveAttribute("aria-pressed", "false");
  expect(
    screen.queryByRole("button", { name: "Unpin Planner from the sidebar" })
  ).not.toBeInTheDocument();

  await user.click(pin);

  await waitFor(() =>
    expect(screen.getByRole("button", { name: "Unpin Planner from the sidebar" })).toBeTruthy()
  );
  expect(screen.getByRole("button", { name: "Unpin Planner" })).toHaveAttribute(
    "aria-pressed",
    "true"
  );
  expect(putAgentState).toHaveBeenCalledWith(SESSION, { pinned: true }, keyedAttempt);
});

// And unpins it from the same place, which takes the rail's row with it.
test("the live view's header unpins the session, and the rail's row goes", async () => {
  const user = userEvent.setup();
  const putAgentState = answerPinWrites();
  renderLiveView({
    agentState: { [SESSION]: { pinned_at: "2026-09-27T21:00:00Z", unread_replies: 0 } },
    messages: [],
    putAgentState,
  });

  const unpin = await screen.findByRole("button", { name: "Unpin Planner" });
  expect(unpin).toHaveAttribute("aria-pressed", "true");
  await screen.findByRole("button", { name: "Unpin Planner from the sidebar" });

  await user.click(unpin);

  await waitFor(() =>
    expect(
      screen.queryByRole("button", { name: "Unpin Planner from the sidebar" })
    ).not.toBeInTheDocument()
  );
  expect(screen.getByRole("button", { name: "Pin Planner" })).toHaveAttribute(
    "aria-pressed",
    "false"
  );
  expect(putAgentState).toHaveBeenCalledWith(SESSION, { pinned: false }, keyedAttempt);
});

/** A `context` frame (INFRA-812): the two figures a session publishes about its window. */
function contextFrame(seq: number, tokens: number, contextWindow: number): AgentStreamFrame {
  return { contextWindow, kind: "context", seq, tokens, v: 1 };
}

/** A `context-cleared` frame (INFRA-4325): the session reports no window now. */
function clearedFrame(seq: number): AgentStreamFrame {
  return { kind: "context-cleared", seq, v: 1 };
}

/** The parts the one row under the message box carries, in the order a reader meets them. */
const FOOTER_PARTS = [
  "agent-delivery-picker",
  "agent-footer-machine",
  "agent-footer-dir",
  "agent-model-picker",
  "agent-thinking-picker",
  "agent-context-ring",
];

/** Which of `FOOTER_PARTS` the row holds, in document order. */
function footerParts(): string[] {
  return [...screen.getByTestId("agent-composer-footer").querySelectorAll("[data-testid]")]
    .map((part) => part.getAttribute("data-testid") ?? "")
    .filter((id) => FOOTER_PARTS.includes(id));
}

// R6. The header says what the person is looking at - the way back, the session's name with its
// running mark, whether the relay is live, and the pin - and nothing about how a message reaches
// the session: the pickers, the machine and the directory are in the row under the message box,
// and the paragraph that printed the relay's rules is off the page altogether.
test("the live view's header holds the back link, the name, the live state and the pin, and nothing that moved", async () => {
  await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);

  const header = screen.getByTestId("agent-view-header");
  expect(within(header).getByRole("link", { name: "← Agents" })).toBeTruthy();
  expect(within(header).getByRole("heading", { level: 1 }).textContent).toBe("Planner");
  expect(within(header).getByText("Live")).toBeTruthy();
  expect(within(header).getByRole("button", { name: "Pin Planner" })).toBeTruthy();

  expect(within(header).queryAllByRole("combobox")).toHaveLength(0);
  expect(within(header).queryByText(agent.host)).toBeNull();
  expect(within(header).queryByText(agent.dir)).toBeNull();
  expect(screen.queryByText(/relayed while this page is open/)).toBeNull();
  // Each of them is still on the page: in the row under the box, where the ring joins them as
  // soon as the session publishes its figures.
  expect(footerParts()).toEqual(FOOTER_PARTS.filter((id) => id !== "agent-context-ring"));
});

// R6. One row under the message box carries everything a person reads about the session and acts
// on it with, in one order, and it sits under the box rather than over the transcript. The
// directory is the part that shortens, so it keeps its whole path on `title`.
test("one row under the message box holds the delivery picker, the machine, the directory, both pickers and the ring", async () => {
  const view = await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);
  view.frame(contextFrame(3, 68_000, 200_000));
  await waitFor(() => expect(screen.getByTestId("agent-context-ring")).toBeTruthy());

  expect(footerParts()).toEqual(FOOTER_PARTS);
  const row = screen.getByTestId("agent-composer-footer");
  expect(within(row).getByTestId("agent-footer-machine").textContent).toBe(agent.host);
  const dir = within(row).getByTestId("agent-footer-dir");
  expect(dir.textContent).toBe(agent.dir);
  expect(within(dir).getByTitle(agent.dir)).toBeTruthy();
  expect(within(row).getByTestId("agent-context-share").textContent).toBe("34% of the window");
  expect(
    [
      ...screen
        .getByTestId("agent-conversation")
        .querySelectorAll('[data-testid="agent-composer"], [data-testid="agent-composer-footer"]'),
    ].map((part) => part.getAttribute("data-testid"))
  ).toEqual(["agent-composer", "agent-composer-footer"]);
});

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

// The Layout rule (`web/src/AGENTS.md`), point 2: the row's facts give way one whole group at a
// time. The model and thinking pickers are one group, Session: they sit in one flex item of the
// facts, so a row too narrow for both moves them to the next line together, never the thinking
// picker alone.
test("the model and thinking pickers are one flex item of the row's facts", async () => {
  await renderWithPickers([settingsFrame(1), commandsFrame(2, SWITCHES)]);

  const facts = screen.getByTestId("agent-composer-facts");
  const itemOf = (testId: string) => {
    let at: HTMLElement | null = within(facts).getByTestId(testId);
    while (at !== null && at.parentElement !== facts) at = at.parentElement;
    return at;
  };
  const session = itemOf("agent-model-picker");
  expect(session).not.toBeNull();
  expect(itemOf("agent-thinking-picker")).toBe(session);
  expect(session?.getAttribute("data-testid")).toBe("agent-session-group");
  expect(session?.className).toContain("flex-wrap");
  // The other groups are items of their own.
  expect(itemOf("agent-delivery-picker")).not.toBe(session);
  expect(itemOf("agent-footer-dir")).not.toBe(session);
});

// R3, R6. The ring reports what the session said about its window, so a session that published
// no `context` frame has no ring at all - never one drawn at zero - and one appears where it
// belongs the moment the session publishes.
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

// INFRA-4325, R1. A session that stops reporting a window - a switch to a model that has none -
// sends a clearing frame, and the ring goes with every figure it showed, rather than standing at
// the last reading.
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

// R1. A rebuild draws the ring from the replay alone, so a replay whose clearing frame came after
// its reading draws none, whatever the view drew before.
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
  // The message's body is drawn by the markdown engine, which loads lazily: the web-cold lane holds
  // that load, so the row waits for the text rather than reading it at once.
  expect(
    await within(screen.getByTestId("agent-thread")).findByText("Before the rotation.")
  ).toBeTruthy();
});

// The Layout rule (`web/src/AGENTS.md`), point 6: a panel the reader opened is the reader's. A
// clearing frame leaves the ring's open panel open, saying the window is not reported, and the
// next reading fills it. Closed by the reader, the ring goes with the reading, and a later
// reading draws it closed: a panel never opens by itself (INFRA-812's R1).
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

/** A dialog with an element of its own, open while it is drawn, as the search bar is. */
function OpenDialog(): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ onClose: () => undefined, open: true });
  return (
    <div aria-label="Search" ref={dialog.containerRef} role="dialog">
      <input aria-label="Search words" />
    </div>
  );
}

// A ring with no reading is drawn only while its panel is open. A dialog opening over the panel -
// the search bar - closes it, and the ring goes with it, so the dialog gives the focus back to the
// row the ring stood in, which stays and still draws the delivery picker, rather than to the
// page's body: the ring's own place in the row holds nothing once the ring has gone.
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

// R6. The one line under the box belongs to Send: it reads nothing at rest, and says why a press
// was refused once a person has made one. How to send is a rule of the page, and the page prints
// none.
test("the line under the message box reads nothing at rest and carries Send's refusal once a person presses it", async () => {
  const user = userEvent.setup();
  renderLiveView({
    agentState: {},
    messages: [],
    putAgentState: answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
  });
  const input = await modeSettled("steer");

  expect(composerHint()).toBe("");

  // Send is `aria-disabled`, never `disabled`, so the press is delivered and refused.
  await user.click(sendButton());

  await waitFor(() => expect(composerHint()).toBe("Type a message first."));

  await type(user, input, "run the tests");

  await waitFor(() => expect(composerHint()).toBe(""));

  await user.clear(composerInput());

  expect(composerHint()).toBe("");
});
