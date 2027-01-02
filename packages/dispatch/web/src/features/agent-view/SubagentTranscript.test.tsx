import {
  afterAll,
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  spyOn,
  test,
} from "bun:test";
import type { Agent, AgentStreamFrame, AgentStreamSubagent } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  type Location,
  MemoryRouter,
  type NavigateFunction,
  useLocation,
  useNavigate,
} from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, pressHeld } from "../../__tests__/held-press";
import {
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "../../__tests__/live-socket-harness";
import { answerRegistry } from "../../__tests__/registry-states";
import { answerAgentStates } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentConversationPage } from "./AgentConversationPage";
import { liveViewsOf } from "./live-views";

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const CURSOR = "child.AAAAAAAAAAAAAAAAAAAAAA";
const EARLIER = `${CURSOR}.older`;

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

interface PageAnswer {
  readonly earlier?: string;
  readonly frames: AgentStreamFrame[];
  readonly kind: "history";
  readonly session_id: string;
  readonly v: number;
}

function said(id: string, role: "user" | "assistant", text: string, at: number): AgentStreamFrame {
  return {
    kind: "message",
    message: { at, id, parts: [{ text, type: "text" }], role, streaming: false },
    seq: 1,
    v: 1,
  };
}

const PARENT_TURN = said("a-parent", "assistant", "I asked a scout to map the relay.", 500);
const CHILD_PROMPT = said("u-child", "user", "Map the relay", 1_000);
const CHILD_ANSWER = said("a-child", "assistant", "The relay passes pages through.", 2_000);
const CHILD_LATER = said("a-child-2", "assistant", "It checks the session id too.", 3_000);
const CHILD_OLDER = said("a-child-0", "assistant", "Reading the relay's tests first.", 900);
const CURSOR_B = "child.BBBBBBBBBBBBBBBBBBBBBB";
const B_ANSWER = said("a-b", "assistant", "The parser is written.", 2_100);
const OTHER = "01a0e090-4848-7473-acc5-fc96e6a646d4";
const ENTRIES = ["/agents", `/agents/${SESSION}/live`];

function scout(fields: Partial<AgentStreamSubagent> = {}): AgentStreamSubagent {
  return {
    agent: "task",
    id: "Scout",
    state: "running",
    title: "Map the relay",
    transcriptCursor: CURSOR,
    ...fields,
  };
}

function writer(fields: Partial<AgentStreamSubagent> = {}): AgentStreamSubagent {
  return scout({ id: "Writer", title: "Write the parser", transcriptCursor: CURSOR_B, ...fields });
}

function subagents(seq: number, ...rows: AgentStreamSubagent[]): AgentStreamFrame {
  return { kind: "subagents", seq, subagents: rows, v: 1 };
}

function taskCall(id: string, toolCallId: string, at: number, seq: number): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at,
      id,
      parts: [
        {
          argsText: JSON.stringify({ prompt: "Map the relay" }),
          kind: "subagent",
          status: "in_progress",
          toolCallId,
          toolName: "task",
          type: "tool-call",
          view: { kind: "subagent", tasks: [{ title: "Map the relay" }] },
        },
      ],
      role: "assistant",
      streaming: false,
    },
    seq,
    v: 1,
  };
}

const TASK_CALL = taskCall("a-task", "call-task", 600, 2);

function taskResult(
  seq: number,
  state: AgentStreamSubagent["state"],
  toolCallId = "call-task",
  title = "Map the relay"
): AgentStreamFrame {
  return {
    kind: "tool-result",
    result: {
      at: 700,
      endedAt: 700,
      isError: false,
      output: "Started Scout",
      status: "completed",
      toolCallId,
      toolName: "task",
      view: { children: [{ agent: "task", id: "Scout", seq, state, title }], kind: "subagent" },
    },
    seq,
    v: 1,
  };
}

function page(frames: AgentStreamFrame[], earlier?: string): PageAnswer {
  return {
    frames,
    kind: "history",
    session_id: SESSION,
    v: 1,
    ...(earlier === undefined ? {} : { earlier }),
  };
}

const spies: { mockRestore: () => void }[] = [];
const clients: QueryClient[] = [];
let sockets: FakeLiveSockets;
let navigate: NavigateFunction | undefined;
let shown: Location | undefined;
let width: PropertyDescriptor | undefined;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  sockets = installFakeLiveSockets();
  columnWidth(700);
});

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  for (const client of clients.splice(0)) {
    liveViewsOf(client).signOut("sami");
    liveSocketFor(client).close();
  }
  sockets.restore();
  navigate = undefined;
  shown = undefined;
  if (width !== undefined) Object.defineProperty(HTMLElement.prototype, "clientWidth", width);
  width = undefined;
});

function Navigation(): null {
  navigate = useNavigate();
  shown = useLocation();
  return null;
}

function columnWidth(px: number): void {
  width ??= Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get: () => px,
  });
}

function wide(): void {
  columnWidth(1_400);
}

function subscription(socket: FakeLiveSocket, session = SESSION): string {
  const sent = socket
    .subscribes()
    .filter(({ view }) => view.kind === "agent" && view.session_id === session)
    .at(-1);
  if (sent === undefined) throw new Error("no live view was subscribed");
  return sent.sub;
}

function openLiveView(
  read: (before: string) => PageAnswer | Promise<PageAnswer>,
  entries: readonly (string | { pathname: string; state: unknown })[] = ENTRIES,
  sessions: readonly string[] = [SESSION],
  {
    earlier = null,
    held = 0,
    inMain = false,
  }: { earlier?: string | null; held?: number; inMain?: boolean } = {}
) {
  const { listAgentStates, listAgents } = answerRegistry(
    sessions.map((session_id, index) => ({
      ...agent,
      session_id,
      title: `Planner ${index || ""}`.trim(),
    }))
  );
  const history = spyOn(api, "getAgentStreamHistory").mockImplementation(
    async (session, before) => ({
      ...(await read(before)),
      session_id: session,
    })
  );
  spies.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "sami" }),
    listAgents,
    listAgentStates,
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    history
  );
  const client = new QueryClient({
    defaultOptions: { queries: { gcTime: held, retry: false, staleTime: 0 } },
  });
  clients.push(client);
  const views = sessions.map((session) => (
    <div data-testid={`view-${session}`} key={session}>
      <AgentConversationPage front sessionId={session} />
    </div>
  ));
  render(
    <MemoryRouter initialEntries={[...entries]} initialIndex={entries.length - 1}>
      <QueryClientProvider client={client}>
        <Navigation />
        {inMain ? <main>{views}</main> : views}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const socket = sockets.latest();
  act(() => socket.open());
  act(() => {
    for (const session of sessions) {
      const sub = subscription(socket, session);
      socket.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
      socket.receive({
        type: "agent",
        sub,
        event: "replay",
        data: { earlier, frames: [PARENT_TURN], session_id: session, v: 1 },
      });
    }
  });
  const frame = (next: AgentStreamFrame, session = SESSION) =>
    act(() =>
      socket.receive({
        type: "agent",
        sub: subscription(socket, session),
        event: "frame",
        data: next,
      })
    );
  const frames = (...next: AgentStreamFrame[]) =>
    act(() => {
      for (const data of next) {
        socket.receive({ type: "agent", sub: subscription(socket), event: "frame", data });
      }
    });
  const reconnect = (replayed: AgentStreamFrame[]) => {
    act(() => socket.receive({ type: "ended", sub: subscription(socket), reason: "dropped" }));
    act(() => {
      const sub = subscription(socket);
      socket.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
      socket.receive({
        type: "agent",
        sub,
        event: "replay",
        data: { earlier: null, frames: replayed, session_id: SESSION, v: 1 },
      });
    });
  };
  const reads = () => history.mock.calls.map((call) => call[1]);
  const readSessions = () => history.mock.calls.map((call) => call[0]);
  return { frame, frames, readSessions, reads, reconnect };
}

async function openFromPill(
  title: string | RegExp,
  where: HTMLElement = document.body
): Promise<HTMLElement> {
  await userEvent.click(await within(where).findByRole("button", { name: /subagent/u }));
  const list = await screen.findByRole("dialog", { name: "Subagents" });
  await userEvent.click(within(list).getByRole("button", { name: title }));
  return within(where).findByRole("region", { name: /Transcript of Map the relay/u });
}

async function paneRow(name: RegExp): Promise<HTMLElement> {
  const pane = await screen.findByRole("complementary", { name: "Activity" });
  return within(pane).getByRole("button", { name });
}

function transcript(where: HTMLElement = document.body): HTMLElement | null {
  return within(where).queryByRole("region", { name: /Transcript of/u });
}

function markOf(location: Location | undefined): unknown {
  return (location?.state as Record<string, unknown> | null)?.agentSubagent;
}

function rows(where: HTMLElement): string[] {
  return [...where.querySelectorAll("[data-message-id]")].map((row) => row.textContent ?? "");
}

describe("a subagent's transcript", () => {
  test("pressing a subagent opens its own rows read-only in place of the parent's, and the way back shows the parent's thread as it was", async () => {
    const view = openLiveView((before) =>
      before === CURSOR ? page([CHILD_PROMPT, CHILD_ANSWER]) : page([])
    );
    view.frame(subagents(1, scout()));
    const parentThread = await screen.findByTestId("agent-thread");
    expect(
      await within(parentThread).findByText("I asked a scout to map the relay.")
    ).toBeVisible();

    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay passes pages through.");
    expect(view.reads()).toEqual([CURSOR]);
    expect(rows(child)).toEqual(["PlannerMap the relay", "The relay passes pages through."]);
    expect(within(child).getByTestId("agent-subagent-bar")).toHaveTextContent(
      /Planner.*Map the relay.*task.*running/u
    );
    expect(within(child).getByTestId("agent-read-only")).toHaveTextContent(
      "Read-only: Map the relay's own session"
    );
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(screen.queryByRole("combobox", { name: "Delivery mode" })).toBeNull();
    expect(screen.getByTestId("agent-composer-footer").closest("[inert]")).not.toBeNull();

    await userEvent.click(within(child).getByRole("button", { name: /Planner/u }));
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: /Transcript of Map the relay/u })).toBeNull()
    );
    expect(screen.getByTestId("agent-thread")).toBe(parentThread);
    expect(within(parentThread).getByText("I asked a scout to map the relay.")).toBeVisible();
    expect(screen.getByRole("textbox")).toBeVisible();
    expect(screen.getByRole("combobox", { name: "Delivery mode" })).toBeVisible();
    expect(screen.getByTestId("agent-composer-footer").closest("[inert]")).toBeNull();
  });

  test("the line of the call that started a subagent draws its entry from the session's list, and a press on it opens its rows", async () => {
    const view = openLiveView((before) =>
      before === CURSOR ? page([CHILD_PROMPT, CHILD_ANSWER]) : page([])
    );
    view.frame(TASK_CALL);
    view.frame(subagents(3, scout({ toolCallId: "call-task" })));
    const parentThread = await screen.findByTestId("agent-thread");
    const line = await within(parentThread).findByTestId("agent-subagent-line");
    expect(line).toHaveTextContent("Map the relay · task · running");

    await userEvent.click(within(line).getByRole("button", { name: /Map the relay/u }));
    const child = await screen.findByRole("region", { name: /Transcript of Map the relay/u });
    await within(child).findByText("The relay passes pages through.");
    expect(view.reads()).toEqual([CURSOR]);
  });

  test("a child that ended keeps its end on its call's line after it leaves the list, runs again when it resumes, and a remembered run never wins over an end the result carries", async () => {
    const view = openLiveView(() => page([]));
    view.frame(TASK_CALL);
    view.frame(taskResult(3, "running"));
    view.frame(subagents(4, scout({ toolCallId: "call-task" })));
    const parentThread = await screen.findByTestId("agent-thread");
    const line = () => within(parentThread).getByTestId("agent-subagent-line");
    await waitFor(() => expect(line()).toHaveTextContent("Map the relay · task · running"));

    view.frame(subagents(5, scout({ state: "completed", toolCallId: "call-task" })));
    expect(line()).toHaveTextContent("Map the relay · task · done");
    view.frame(subagents(6));
    expect(line()).toHaveTextContent("Map the relay · task · done");

    view.frame(subagents(7, scout({ toolCallId: "call-task" })));
    expect(line()).toHaveTextContent("Map the relay · task · running");

    view.frame(taskResult(8, "completed"));
    view.frame(subagents(9));
    expect(line()).toHaveTextContent("Map the relay · task · done");
  });

  test("an end that comes in one batch with the list that drops its child stays on its call's line", async () => {
    const view = openLiveView(() => page([]));
    view.frame(TASK_CALL);
    view.frame(taskResult(3, "running"));
    view.frame(subagents(4, scout({ toolCallId: "call-task" })));
    const parentThread = await screen.findByTestId("agent-thread");
    const line = () => within(parentThread).getByTestId("agent-subagent-line");
    await waitFor(() => expect(line()).toHaveTextContent("Map the relay · task · running"));

    view.frames(subagents(5, scout({ state: "completed", toolCallId: "call-task" })), subagents(6));
    expect(line()).toHaveTextContent("Map the relay · task · done");
  });

  test("a child id that a second call starts again leaves the first call's line with its own title and end", async () => {
    const view = openLiveView(() => page([]));
    const again = (seq: number, state: AgentStreamSubagent["state"]) =>
      subagents(seq, scout({ state, title: "Check the relay", toolCallId: "call-again" }));
    view.frame(TASK_CALL);
    view.frame(taskResult(3, "running"));
    view.frame(subagents(4, scout({ toolCallId: "call-task" })));
    view.frame(subagents(5, scout({ state: "completed", toolCallId: "call-task" })));
    view.frame(said("a-between", "assistant", "I asked a scout to check it again.", 700));
    view.frame(taskCall("a-again", "call-again", 800, 6));
    view.frame(taskResult(7, "running", "call-again", "Check the relay"));
    view.frame(again(8, "running"));
    view.frame(again(9, "failed"));
    view.frame(subagents(10));
    const parentThread = await screen.findByTestId("agent-thread");
    await waitFor(() =>
      expect(
        within(parentThread)
          .getAllByTestId("agent-subagent-line")
          .map((line) => line.textContent)
      ).toEqual(["Map the relay · task · done", "Check the relay · task · failed"])
    );
  });

  test("an end a replay brings after a reconnect wins over an older end the page saw in the list", async () => {
    const view = openLiveView(() => page([]));
    view.frame(TASK_CALL);
    view.frame(taskResult(3, "running"));
    view.frame(subagents(4, scout({ toolCallId: "call-task" })));
    await screen.findByTestId("agent-thread");
    const line = () =>
      within(screen.getByTestId("agent-thread")).getByTestId("agent-subagent-line");
    await waitFor(() => expect(line()).toHaveTextContent("Map the relay · task · running"));
    view.frame(subagents(5, scout({ state: "completed", toolCallId: "call-task" })));
    view.frame(subagents(6));
    expect(line()).toHaveTextContent("Map the relay · task · done");

    view.reconnect([PARENT_TURN, TASK_CALL, taskResult(10, "failed")]);
    view.frame(subagents(11));
    await waitFor(() => expect(line()).toHaveTextContent("Map the relay · task · failed"));
  });

  test("a result newer than the list says its child's state, live and in a replay, until a newer list comes", async () => {
    const view = openLiveView(() => page([]));
    view.frame(TASK_CALL);
    view.frame(taskResult(3, "running"));
    view.frame(subagents(4, scout({ toolCallId: "call-task" })));
    await screen.findByTestId("agent-thread");
    const line = () =>
      within(screen.getByTestId("agent-thread")).getByTestId("agent-subagent-line");
    await waitFor(() => expect(line()).toHaveTextContent("Map the relay · task · running"));

    view.frame(taskResult(5, "completed"));
    expect(line()).toHaveTextContent("Map the relay · task · done");
    view.frame(subagents(6, scout({ toolCallId: "call-task" })));
    expect(line()).toHaveTextContent("Map the relay · task · running");

    view.reconnect([PARENT_TURN, TASK_CALL, taskResult(7, "failed")]);
    await waitFor(() => expect(line()).toHaveTextContent("Map the relay · task · failed"));
  });

  test.each([
    ["completed", 4, "running", 3, "done"],
    ["completed", 4, "running", 7, "running"],
    ["running", 4, "completed", 7, "done"],
    ["failed", 4, "completed", 7, "done"],
    ["incomplete", 4, "completed", 3, "incomplete"],
  ] as const)(
    "a child that the list showed %s at %i, while an earlier page that says it is %s since %i was on its way, reads %s",
    async (listed, listSeq, paged, pageSeq, shown) => {
      const older = Promise.withResolvers<PageAnswer>();
      const view = openLiveView(
        (before) => (before === "older" ? older.promise : page([])),
        ENTRIES,
        [SESSION],
        { earlier: "older" }
      );
      await userEvent.click(await screen.findByRole("button", { name: "Load earlier turns" }));
      expect(view.reads()).toEqual(["older"]);
      view.frame(subagents(listSeq, scout({ state: listed, toolCallId: "call-task" })));
      view.frame(subagents(5));
      await act(async () =>
        older.resolve(page([taskCall("a-task", "call-task", 400, 1), taskResult(pageSeq, paged)]))
      );
      const parentThread = await screen.findByTestId("agent-thread");
      expect(await within(parentThread).findByTestId("agent-subagent-line")).toHaveTextContent(
        `Map the relay · task · ${shown}`
      );
    }
  );

  test("Escape and the browser's Back each go back to the parent", async () => {
    const view = openLiveView(() => page([CHILD_PROMPT, CHILD_ANSWER]));
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay passes pages through.");
    await waitFor(() => expect(child).toContainElement(document.activeElement as HTMLElement));
    await userEvent.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: /Transcript of/u })).toBeNull()
    );
    expect(screen.getByTestId("agent-composer-footer")).toHaveFocus();

    await openFromPill(/Map the relay/u);
    act(() => navigate?.(-1));
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: /Transcript of/u })).toBeNull()
    );
    expect(screen.getByTestId("agent-thread")).toBeVisible();
    expect(screen.getByRole("textbox")).toBeVisible();
  });

  test("while the subagent runs, each change of its entry reads its newest page again, and its end reads it once more", async () => {
    let answered = [CHILD_PROMPT, CHILD_ANSWER];
    const view = openLiveView(() => page(answered));
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay passes pages through.");

    answered = [CHILD_PROMPT, CHILD_ANSWER, CHILD_LATER];
    view.frame(subagents(2, scout({ activity: "read relay.go", toolCount: 1 })));
    await within(child).findByText("It checks the session id too.");
    expect(rows(child)).toHaveLength(3);

    view.frame(subagents(3, scout({ state: "completed", toolCount: 1 })));
    await waitFor(() => expect(view.reads()).toEqual([CURSOR, CURSOR, CURSOR]));
    expect(within(child).getByTestId("agent-subagent-bar")).toHaveTextContent(/done/u);
  });

  test("Load earlier turns reads the page before the subagent's newest one", async () => {
    const view = openLiveView((before) =>
      before === EARLIER ? page([CHILD_OLDER]) : page([CHILD_PROMPT, CHILD_ANSWER], EARLIER)
    );
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay passes pages through.");
    await userEvent.click(within(child).getByRole("button", { name: "Load earlier turns" }));
    await within(child).findByText("Reading the relay's tests first.");
    expect(view.reads()).toEqual([CURSOR, EARLIER]);
    expect(rows(child)[0]).toBe("Reading the relay's tests first.");
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(transcript()).toBeNull());
  });

  test("Load earlier turns stays while its read is out, sends one read for two presses, can be pressed again after a read that failed, and gives the focus to the subagent's own transcript once no earlier turn is left", async () => {
    const user = userEvent.setup();
    const refused = Promise.withResolvers<PageAnswer>();
    const last = Promise.withResolvers<PageAnswer>();
    const older = [refused.promise, last.promise];
    spies.push({ mockRestore: emulateChromiumFocusFixup() });
    const view = openLiveView(
      (before) =>
        before === EARLIER
          ? (older.shift() ?? page([]))
          : page([CHILD_PROMPT, CHILD_ANSWER], EARLIER),
      ENTRIES,
      [SESSION],
      { inMain: true }
    );
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    const name = "Load earlier turns";
    const button = await within(child).findByRole("button", { name });
    await pressHeld(user, button, { name, sent: () => view.reads().length - 1 });
    expect(button).toHaveTextContent("Loading earlier turns…");

    await act(async () => refused.reject(new ApiError(503, { code: "STREAM_UNAVAILABLE" })));
    await within(child).findByText("Could not load earlier turns. Try again.");
    await afterFrameAndTasks();
    expect(button).toHaveTextContent(name);
    expect(button).not.toHaveAttribute("aria-disabled");
    expect(focusedName(button, name)).toBe(name);

    await pressHeld(user, button, { name, sent: () => view.reads().length - 2 });
    await act(async () => last.resolve(page([CHILD_OLDER])));
    await within(child).findByText("Reading the relay's tests first.");
    await afterFrameAndTasks();
    expect(button).not.toBeInTheDocument();
    expect(within(child).getByTestId("agent-subagent-thread")).toHaveFocus();
    expect(view.reads()).toEqual([CURSOR, EARLIER, EARLIER]);
  });

  test("a subagent with no recorded turns says so in words, for one that runs and one that ended", async () => {
    const view = openLiveView(() => page([]));
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    expect(
      await within(child).findByText(
        "No transcript is recorded yet. Its turns show here once it has some."
      )
    ).toBeVisible();
    view.frame(subagents(2, scout({ state: "completed" })));
    expect(await within(child).findByText("No transcript is recorded.")).toBeVisible();
  });

  test("a running subagent with no recorded turns that leaves the list no longer says that its turns will show", async () => {
    const view = openLiveView(() => page([]));
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText(/No transcript is recorded yet/u);
    view.frame(subagents(2));
    expect(await within(child).findByText("No transcript is recorded.")).toBeVisible();
  });

  test("in a list whose other subagents carry a transcript, a subagent with none says that no transcript is recorded", async () => {
    const view = openLiveView(() => page([]));
    view.frame(subagents(1, scout(), writer({ transcriptCursor: undefined })));
    await userEvent.click(await screen.findByRole("button", { name: /subagent/u }));
    const list = await screen.findByRole("dialog", { name: "Subagents" });
    const [opens, none] = within(list).getAllByTestId("agent-subagent");
    expect(opens).not.toHaveTextContent("No transcript is recorded");
    expect(none).toHaveTextContent(/Write the parser.*No transcript is recorded/u);
    expect(within(list).queryByRole("button", { name: /Write the parser/u })).toBeNull();
  });

  test("a read that gets no answer or fails says so in words, and Try again keeps the focus while it reads the page again, sends one read for two presses, can be pressed again after another failure, and leaves the focus in the subagent's view once the page is in", async () => {
    const user = userEvent.setup();
    const refused = Promise.withResolvers<PageAnswer>();
    const answered = Promise.withResolvers<PageAnswer>();
    const answers: (() => PageAnswer | Promise<PageAnswer>)[] = [
      () => {
        throw new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER" });
      },
      () => refused.promise,
      () => answered.promise,
    ];
    const view = openLiveView(() => (answers.shift() ?? (() => page([])))(), ENTRIES, [SESSION], {
      inMain: true,
    });
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    expect(
      await within(child).findByText("The session did not send this subagent's transcript.")
    ).toBeVisible();
    const again = within(child).getByRole("button", { name: "Try again" });
    await pressHeld(user, again, { name: "Try again", sent: () => view.reads().length - 1 });
    expect(again).toHaveTextContent("Trying again…");

    await act(async () => refused.reject(new ApiError(503, { code: "STREAM_UNAVAILABLE" })));
    expect(
      await within(child).findByText("Could not read this subagent's transcript.")
    ).toBeVisible();
    await afterFrameAndTasks();
    expect(again).toHaveTextContent("Try again");
    expect(again).not.toHaveAttribute("aria-disabled");
    expect(focusedName(again, "Try again")).toBe("Try again");

    await pressHeld(user, again, { name: "Try again", sent: () => view.reads().length - 2 });
    await act(async () => answered.resolve(page([CHILD_PROMPT, CHILD_ANSWER])));
    await within(child).findByText("The relay passes pages through.");
    await afterFrameAndTasks();
    expect(again).not.toBeInTheDocument();
    expect(within(child).queryByRole("button", { name: "Try again" })).toBeNull();
    expect(child).toHaveFocus();
    expect(view.reads()).toEqual([CURSOR, CURSOR, CURSOR]);
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(transcript()).toBeNull());
  });

  test("Try again returns focus to its transcript when the answer has no recorded turn", async () => {
    const user = userEvent.setup();
    const answered = Promise.withResolvers<PageAnswer>();
    let reads = 0;
    const view = openLiveView(
      () => {
        reads += 1;
        if (reads === 1) throw new ApiError(503, { code: "STREAM_UNAVAILABLE" });
        return answered.promise;
      },
      ENTRIES,
      [SESSION],
      { inMain: true }
    );
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    const again = await within(child).findByRole("button", { name: "Try again" });
    await pressHeld(user, again, { name: "Try again", sent: () => reads - 1 });
    await act(async () => answered.resolve(page([])));
    await within(child).findByText(/No transcript is recorded yet/u);
    await afterFrameAndTasks();
    expect(again).not.toBeInTheDocument();
    expect(child).toHaveFocus();
    expect(reads).toBe(2);
  });

  test("Try again returns focus to its transcript when Dispatch refuses the read", async () => {
    const answers = [503, 403];
    const view = openLiveView(
      () => {
        throw new ApiError(answers.shift() ?? 403, { code: "TEST" });
      },
      ENTRIES,
      [SESSION],
      { inMain: true }
    );
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    const again = await within(child).findByRole("button", { name: "Try again" });
    act(() => again.focus());
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(again).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(within(child).getByText("Could not read this subagent's transcript.")).toBeVisible();
    expect(child).toHaveFocus();
  });

  test("a transcript that Dispatch refuses says so in words and offers no Try again", async () => {
    const view = openLiveView(() => {
      throw new ApiError(403, { code: "FORBIDDEN" });
    });
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    expect(
      await within(child).findByText("Could not read this subagent's transcript.")
    ).toBeVisible();
    expect(within(child).queryByRole("button", { name: "Try again" })).toBeNull();
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(transcript()).toBeNull());
  });

  test("a second subagent opened over the first shows none of the first's rows, and one Escape from where the press left focus reaches the parent's own history entry", async () => {
    wide();
    const second = Promise.withResolvers<PageAnswer>();
    const view = openLiveView((before) =>
      before === CURSOR ? page([CHILD_PROMPT, CHILD_ANSWER]) : second.promise
    );
    view.frame(subagents(1, scout(), writer()));
    const parentEntry = shown?.key;
    await userEvent.click(await paneRow(/Map the relay/u));
    await screen.findByText("The relay passes pages through.");

    await userEvent.click(await paneRow(/Write the parser/u));
    const writing = await screen.findByRole("region", { name: "Transcript of Write the parser" });
    expect(rows(writing)).toEqual([]);
    await act(async () => second.resolve(page([B_ANSWER])));
    await within(writing).findByText("The parser is written.");
    expect(writing).toContainElement(document.activeElement as HTMLElement);
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(transcript()).toBeNull());
    expect(shown?.key).toBe(parentEntry);
  });

  test("a row pressed twice opens one history entry, so one press of the way back reaches the parent's own", async () => {
    wide();
    const view = openLiveView(() => page([CHILD_PROMPT, CHILD_ANSWER]));
    view.frame(subagents(1, scout()));
    const parentEntry = shown?.key;
    await userEvent.dblClick(await paneRow(/Map the relay/u));
    const child = await screen.findByRole("region", { name: /Transcript of Map the relay/u });
    await userEvent.click(within(child).getByRole("button", { name: /^Back to/u }));
    await waitFor(() => expect(transcript()).toBeNull());
    expect(shown?.key).toBe(parentEntry);
  });

  test("after a reload on a subagent's own history entry, opening it again and going back reaches the parent", async () => {
    const view = openLiveView(
      () => page([CHILD_PROMPT, CHILD_ANSWER]),
      [
        ...ENTRIES,
        {
          pathname: `/agents/${SESSION}/live`,
          state: { agentSubagent: [{ id: "Scout", session: SESSION }] },
        },
      ]
    );
    view.frame(subagents(1, scout()));
    expect(transcript()).toBeNull();
    const child = await openFromPill(/Map the relay/u);
    await userEvent.click(within(child).getByRole("button", { name: /^Back to/u }));
    await waitFor(() => expect(transcript()).toBeNull());
    expect(markOf(shown)).toBeUndefined();
  });

  test("with a subagent open in each of two views, going back in one and then in the other leaves both closed", async () => {
    const view = openLiveView(() => page([CHILD_PROMPT, CHILD_ANSWER]), ENTRIES, [SESSION, OTHER]);
    view.frame(subagents(1, scout()), SESSION);
    view.frame(subagents(1, scout()), OTHER);
    const left = screen.getByTestId(`view-${SESSION}`);
    const right = screen.getByTestId(`view-${OTHER}`);
    const inLeft = await openFromPill(/Map the relay/u, left);
    const inRight = await openFromPill(/Map the relay/u, right);
    await userEvent.click(within(inLeft).getByRole("button", { name: /^Back to/u }));
    await waitFor(() => expect(transcript(left)).toBeNull());
    expect(transcript(right)).not.toBeNull();
    await userEvent.click(within(inRight).getByRole("button", { name: /^Back to/u }));
    await waitFor(() => expect(transcript(right)).toBeNull());
    expect(transcript(left)).toBeNull();
  });

  test("a subagent that leaves the session's list shows no clock and no running state, says that it left the list, and its transcript is read once more", async () => {
    const view = openLiveView(() => page([CHILD_PROMPT, CHILD_ANSWER]));
    view.frame(subagents(1, scout({ startedAt: Date.now() - 60_000 })));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay passes pages through.");
    expect(within(child).getByTestId("agent-subagent-bar")).toHaveTextContent(/running 1m/u);

    view.frame(subagents(2));
    await waitFor(() => expect(view.reads()).toEqual([CURSOR, CURSOR]));
    const bar = within(child).getByTestId("agent-subagent-bar");
    expect(bar).toHaveTextContent("No longer in the session's list");
    expect(bar).not.toHaveTextContent(/running|1m/u);
  });

  test("a subagent that ended and left the session's list stays in the list open at that moment, opens from it, and says that it left", async () => {
    const view = openLiveView(() => page([CHILD_PROMPT, CHILD_ANSWER]));
    view.frame(subagents(1, scout({ endedAt: 2_000, startedAt: 1_000, state: "completed" })));
    await userEvent.click(await screen.findByRole("button", { name: /subagent/u }));
    const list = await screen.findByRole("dialog", { name: "Subagents" });
    await within(list).findByRole("button", { name: /Map the relay/u });

    view.frame(subagents(2));
    await waitFor(() => expect(within(list).getAllByTestId("agent-subagent")).toHaveLength(1));
    expect(within(list).getByTestId("agent-subagent")).not.toHaveTextContent("No transcript");
    await userEvent.click(within(list).getByRole("button", { name: /Map the relay/u }));
    const child = await screen.findByRole("region", { name: /Transcript of Map the relay/u });
    await within(child).findByText("The relay passes pages through.");
    const bar = within(child).getByTestId("agent-subagent-bar");
    expect(bar).toHaveTextContent("Map the relay");
    expect(bar).toHaveTextContent("task · done 1s · No longer in the session's list");
    await userEvent.click(within(child).getByRole("button", { name: /^Back to/u }));
    await waitFor(() => expect(transcript()).toBeNull());
  });

  test("an unanswered question in a subagent's record is drawn without the words about the message box", async () => {
    const asked: AgentStreamFrame = {
      kind: "message",
      message: {
        at: 2_500,
        id: "a-ask",
        parts: [
          {
            argsText: JSON.stringify({
              html: "<form><fieldset><legend>Which relay should I read first?</legend><label><input name='relay' type='radio' value='a'>The first</label></fieldset></form>",
            }),
            toolCallId: "c-ask",
            toolName: "ask",
            type: "tool-call",
          },
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 1,
      v: 1,
    };
    const view = openLiveView(() => page([CHILD_PROMPT, CHILD_ANSWER, asked]));
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    const question = await within(child).findByTestId("agent-native-question");
    expect(question).toHaveTextContent("Which relay should I read first?");
    expect(question).not.toHaveTextContent(/message box/u);
    expect(question).toHaveTextContent(/only where the session runs/u);
  });

  test("a subagent opened again from the list on its own entry, after a reload, closes the list", async () => {
    const view = openLiveView(
      () => page([CHILD_PROMPT, CHILD_ANSWER]),
      [
        ...ENTRIES,
        {
          pathname: `/agents/${SESSION}/live`,
          state: { agentSubagent: [{ id: "Scout", session: SESSION }] },
        },
      ]
    );
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay passes pages through.");
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Subagents" })).toBeNull());
  });

  test("a subagent whose session sends no cursor is a plain row, as before", async () => {
    const view = openLiveView(() => page([]));
    view.frame(subagents(1, scout({ transcriptCursor: undefined })));
    await userEvent.click(await screen.findByRole("button", { name: /subagent/u }));
    const list = await screen.findByRole("dialog", { name: "Subagents" });
    expect(within(list).getByTestId("agent-subagent")).toHaveTextContent("Map the relay");
    expect(within(list).getByTestId("agent-subagent")).not.toHaveTextContent("transcript");
    expect(within(list).queryByRole("button", { name: /Map the relay/u })).toBeNull();
    expect(view.reads()).toEqual([]);
  });
});

describe("a picture on a subagent's page", () => {
  const PNG =
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==";
  const PNG_BYTES = atob(PNG).length;
  const SHOWN = `PNG from the conversation, ${PNG_BYTES} B`;
  const PICTURE = `${CURSOR}.pic-1`;
  const naturalWidth = Object.getOwnPropertyDescriptor(HTMLImageElement.prototype, "naturalWidth");

  beforeAll(() => {
    Object.defineProperty(HTMLImageElement.prototype, "naturalWidth", {
      configurable: true,
      get: () => 1,
    });
  });

  afterAll(() => {
    if (naturalWidth !== undefined) {
      Object.defineProperty(HTMLImageElement.prototype, "naturalWidth", naturalWidth);
    }
  });

  function childShot(cursor: string): AgentStreamFrame {
    return {
      kind: "message",
      message: {
        at: 2_500,
        id: "a-child-shot",
        images: [{ bytes: PNG_BYTES, cursor, mimeType: "image/png" }],
        parts: [
          { text: "The relay's board:", type: "text" },
          { text: "[image]", type: "text" },
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 2,
      v: 1,
    } as unknown as AgentStreamFrame;
  }

  const bytes = () =>
    ({ frames: [], image: { data: PNG }, kind: "history", session_id: SESSION, v: 1 }) as never;

  function childTool(cursor: string): AgentStreamFrame[] {
    return [
      {
        kind: "message",
        message: {
          at: 2_400,
          id: "a-child-tool",
          parts: [
            {
              argsText: '{"path":"board.png"}',
              toolCallId: "call-1",
              toolName: "read",
              type: "tool-call",
            },
          ],
          role: "assistant",
          streaming: false,
        },
        seq: 2,
        v: 1,
      },
      {
        kind: "tool-result",
        result: {
          at: 2_450,
          images: [{ bytes: PNG_BYTES, cursor, mimeType: "image/png" }],
          isError: false,
          output: "Read image file [image/png]\n[image]",
          toolCallId: "call-1",
          toolName: "read",
        },
        seq: 3,
        v: 1,
      },
    ] as unknown as AgentStreamFrame[];
  }

  test("the page says it is loading, then draws it from the parent session's answer, in place of its [image] text", async () => {
    const held = Promise.withResolvers<void>();
    const view = openLiveView(async (before) => {
      if (before !== PICTURE) return page([CHILD_PROMPT, childShot(PICTURE)]);
      await held.promise;
      return bytes();
    });
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay's board:");

    expect(await within(child).findByText("Loading the image…")).toBeTruthy();
    await act(async () => {
      held.resolve();
      await held.promise;
    });

    const picture = await within(child).findByRole("img", { name: SHOWN });
    expect(picture.getAttribute("src")).toStartWith("data:image/png;base64,");
    expect(child).not.toHaveTextContent("[image]");
    expect(view.reads()).toEqual([CURSOR, PICTURE]);
    expect(view.readSessions()).toEqual([SESSION, SESSION]);
  });

  test("a picture of a tool row on the page shows when the row is opened", async () => {
    const view = openLiveView((before) =>
      before === PICTURE ? bytes() : page([CHILD_PROMPT, ...childTool(PICTURE)])
    );
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    const row = await within(child).findByTestId("agent-tool-call");
    expect(view.reads()).toEqual([CURSOR]);

    await userEvent.click(within(row).getByRole("button"));
    expect(await within(row).findByRole("img", { name: SHOWN })).toBeTruthy();
    expect(within(row).getByTestId("agent-tool-result").textContent?.trim()).toBe(
      "Read image file [image/png]"
    );
    expect(view.reads()).toEqual([CURSOR, PICTURE]);
  });

  test("a picture the session does not answer says so, and is read once", async () => {
    const view = openLiveView((before) => {
      if (before !== PICTURE) return page([CHILD_PROMPT, childShot(PICTURE)]);
      throw new ApiError(409, {
        code: "AGENT_HISTORY_NO_ANSWER",
        error: "The session did not answer.",
      });
    });
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);

    expect(await within(child).findByText("This image cannot be shown.")).toBeTruthy();
    expect(within(child).queryByRole("img", { name: SHOWN })).toBeNull();
    expect(view.reads().filter((before) => before === PICTURE)).toEqual([PICTURE]);
  });

  test("a picture the session did not answer is read again when the subagent is opened again, while its failed read is still held", async () => {
    let answered = false;
    const view = openLiveView(
      (before) => {
        if (before !== PICTURE) return page([CHILD_PROMPT, childShot(PICTURE)]);
        if (answered) return bytes();
        throw new ApiError(409, {
          code: "AGENT_HISTORY_NO_ANSWER",
          error: "The session did not answer.",
        });
      },
      ENTRIES,
      [SESSION],
      { held: 300_000 }
    );
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("This image cannot be shown.");

    await userEvent.click(within(child).getByRole("button", { name: /Planner/u }));
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: /Transcript of Map the relay/u })).toBeNull()
    );
    answered = true;
    const again = await openFromPill(/Map the relay/u);

    expect(await within(again).findByRole("img", { name: SHOWN })).toBeTruthy();
    expect(view.reads().filter((before) => before === PICTURE)).toEqual([PICTURE, PICTURE]);
  });

  test("a picture the subagent's page cannot read subscribes to no session, while the covered conversation's picture still subscribes once more", async () => {
    const PARENT_PICTURE = "pic-parent-1";
    const parentShot = {
      kind: "message",
      message: {
        at: 2_600,
        id: "a-parent-shot",
        images: [{ bytes: PNG_BYTES, cursor: PARENT_PICTURE, mimeType: "image/png" }],
        parts: [{ text: "The parent's board:", type: "text" }],
        role: "assistant",
        streaming: false,
      },
      seq: 3,
      v: 1,
    } as unknown as AgentStreamFrame;
    const view = openLiveView((before) => {
      if (before !== PICTURE && before !== PARENT_PICTURE) {
        return page([CHILD_PROMPT, childShot(PICTURE)]);
      }
      throw new ApiError(409, {
        code: "AGENT_HISTORY_NO_ANSWER",
        error: "The session did not answer.",
      });
    });
    view.frame(subagents(1, scout()));
    const socket = sockets.latest();
    const subscribed = socket.subscribes().length;
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("This image cannot be shown.");

    expect(socket.subscribes().length).toBe(subscribed);

    view.frame(parentShot);
    await waitFor(() => expect(socket.subscribes().length).toBe(subscribed + 1));
    expect(view.reads().filter((before) => before === PICTURE)).toEqual([PICTURE]);
  });
});
