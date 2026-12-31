import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import type { Agent } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentConversationPage } from "./AgentConversationPage";
import { ANNOUNCE_GAP_MS } from "./live-announcements";
import { liveViewsOf } from "./live-views";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const BESIDE = "01b0e090-4848-7473-acc5-fc96e6a646d4";
const LOGIN = "alice";

function listed(session_id: string, title: string): Agent {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/planner",
    host: "planner-host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "planner-host",
    open_asks: 0,
    roles: [],
    session_id,
    state: "live",
    title,
  };
}

let sockets: FakeLiveSockets;
let queryClient: QueryClient | undefined;
const spies: { mockRestore(): void }[] = [];
const watchers: MutationObserver[] = [];

beforeEach(() => {
  sockets = installFakeLiveSockets();
  spies.push(
    spyOn(api, "listAgents").mockResolvedValue([
      listed(SESSION, "Planner"),
      listed(BESIDE, "Reviewer"),
    ]),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({})
  );
});

afterEach(() => {
  for (const watcher of watchers.splice(0)) watcher.disconnect();
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  if (queryClient !== undefined) {
    liveViewsOf(queryClient).signOut(LOGIN);
    liveSocketFor(queryClient).close();
  }
  queryClient = undefined;
  window.sessionStorage.removeItem(`dispatch.agents.open:${LOGIN}`);
  window.sessionStorage.removeItem(`dispatch.agents.last-live:${LOGIN}`);
  sockets.restore();
});

function renderViews(sessions: readonly string[] = [SESSION]): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: 0 } },
  });
  queryClient = client;
  if (sessions.length > 1) {
    const views = liveViewsOf(client);
    views.restore(LOGIN);
    views.show(sessions[0] ?? null, sessions[1] ?? null);
  }
  render(
    <MemoryRouter initialEntries={["/agents"]}>
      <QueryClientProvider client={client}>
        {sessions.map((session) => (
          <section data-session={session} key={session}>
            <AgentConversationPage front sessionId={session} />
          </section>
        ))}
      </QueryClientProvider>
    </MemoryRouter>
  );
  return client;
}

function subscription(session: string): string {
  const sub = sockets
    .latest()
    .subscribes()
    .filter((frame) => frame.view.kind === "agent" && frame.view.session_id === session)
    .map((frame) => frame.sub)
    .at(-1);
  if (sub === undefined) throw new Error(`the page subscribed no live view of ${session}`);
  return sub;
}

function replay(
  frames: readonly unknown[],
  {
    earlier = null,
    seq,
    session = SESSION,
  }: { earlier?: string | null; seq?: number; session?: string } = {}
): void {
  const socket = sockets.latest();
  if (socket.readyState !== 1) act(() => socket.open());
  const sub = subscription(session);
  act(() => {
    socket.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
    socket.receive({
      type: "agent",
      sub,
      event: "replay",
      data: { earlier, frames: frames as AgentStreamFrame[], seq, session_id: session, v: 1 },
    });
  });
}

function live(frame: unknown, session = SESSION): void {
  const socket = sockets.latest();
  const sub = subscription(session);
  act(() =>
    socket.receive({ type: "agent", sub, event: "frame", data: frame as AgentStreamFrame })
  );
}

function listen(): () => readonly string[] {
  const heard: string[] = [];
  const hear = (records: readonly MutationRecord[]): void => {
    for (const record of records) {
      const at = record.target instanceof Element ? record.target : record.target.parentElement;
      if (at?.closest('[data-testid="agent-live-announcer"]') == null) continue;
      if (record.type === "characterData") {
        const text = record.target.textContent ?? "";
        if (text !== "") heard.push(text);
        continue;
      }
      for (const node of record.addedNodes) {
        const text = node.textContent ?? "";
        if (text !== "") heard.push(text);
      }
    }
  };
  const watcher = new MutationObserver(hear);
  watcher.observe(document.body, { characterData: true, childList: true, subtree: true });
  watchers.push(watcher);
  return () => {
    hear(watcher.takeRecords());
    return [...heard];
  };
}

function said(text: string, at: number, seq: number) {
  return {
    kind: "message",
    message: { at, id: `a${at}`, parts: [{ text, type: "text" }], role: "assistant" },
    seq,
    v: 1,
  };
}

function plan(seq: number, current: string, extra = "Write the tests") {
  return {
    entries: [
      { content: "Read the notes", status: "completed" },
      { content: current, status: "in_progress" },
      { content: extra, status: "pending" },
    ],
    kind: "plan",
    seq,
    v: 1,
  };
}

type ChildState = "pending" | "running" | "completed" | "failed" | "incomplete";

function subagents(seq: number, children: Readonly<Record<string, ChildState>>) {
  return {
    kind: "subagents",
    seq,
    subagents: Object.entries(children).map(([title, state]) => ({
      id: title.replaceAll(" ", "-"),
      state,
      title,
    })),
    v: 1,
  };
}

const running = (seq: number, turnId = "turn-1") => ({
  kind: "turn",
  running: true,
  seq,
  stoppable: true,
  turnId,
  v: 1,
});
const idle = (seq: number) => ({ kind: "turn", running: false, seq, stoppable: true, v: 1 });

function question(
  seq: number,
  id: string,
  at: number,
  status: "pending" | "in_progress" | "completed" = "pending"
) {
  return {
    kind: "message",
    message: {
      at,
      id: `m-${id}`,
      parts: [
        {
          argsText: JSON.stringify({
            html: '<form><label>Which file first? <input name="file" /></label></form>',
          }),
          kind: "question",
          status,
          toolCallId: id,
          toolName: "ask",
          type: "tool-call",
        },
      ],
      role: "assistant",
    },
    seq,
    v: 1,
  };
}

const QUESTION = "The agent is waiting for your answer.";
const TURN_ENDED = "The agent's turn ended.";

async function liveView(frames: readonly unknown[] = [said("Ready.", 1_000, 1)]): Promise<void> {
  renderViews();
  replay(frames);
  await within(screen.getByTestId("agent-thread")).findByText("Ready.");
}

test("a change of the to-do list's current entry is said once, and the session's first list and a list that keeps its entry say nothing", async () => {
  await liveView();
  const heard = listen();
  live(plan(2, "Write the parser"));
  expect(heard()).toEqual([]);

  live(plan(3, "Write the importer"));
  expect(heard()).toEqual(["Current to-do: Write the importer."]);
  live(plan(4, "Write the importer", "Write the docs"));
  live(plan(4, "Write the importer"));
  expect(heard()).toEqual(["Current to-do: Write the importer."]);
});

test("a to-do that becomes current again after the list had no current entry is said again", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  const heard = listen();
  await onFakeClock(async () => {
    live(plan(3, "Write the importer"));
    await tick(ANNOUNCE_GAP_MS);
    live({
      entries: [{ content: "Read the notes", status: "completed" }],
      kind: "plan",
      seq: 4,
      v: 1,
    });
    await tick(ANNOUNCE_GAP_MS);
    live(plan(5, "Write the importer"));
  });
  expect(heard()).toEqual([
    "Current to-do: Write the importer.",
    "Current to-do: Write the importer.",
  ]);
});

test("a subagent that finishes or fails is said once, and one that starts or ends incomplete says nothing", async () => {
  await liveView();
  const heard = listen();
  live(subagents(2, { "Map the relay": "running", "Read the notes": "running" }));
  expect(heard()).toEqual([]);

  await onFakeClock(async () => {
    live(subagents(3, { "Map the relay": "completed", "Read the notes": "running" }));
    expect(heard()).toEqual(["Subagent Map the relay: done."]);
    await tick(ANNOUNCE_GAP_MS);
    live(subagents(4, { "Map the relay": "completed", "Read the notes": "failed" }));
    expect(heard()).toEqual(["Subagent Map the relay: done.", "Subagent Read the notes: failed."]);
    await tick(ANNOUNCE_GAP_MS);
    live(
      subagents(5, {
        "Check the docs": "running",
        "Map the relay": "completed",
        "Read the notes": "failed",
        "Write the tests": "incomplete",
      })
    );
    live(subagents(6, { "Map the relay": "completed" }));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Subagent Map the relay: done.", "Subagent Read the notes: failed."]);
});

test("a subagent that ends incomplete and later finishes is said when it finishes", async () => {
  await liveView();
  live(subagents(2, { Child: "running" }));
  const heard = listen();
  live(subagents(3, { Child: "incomplete" }));
  expect(heard()).toEqual([]);
  live(subagents(4, { Child: "completed" }));
  expect(heard()).toEqual(["Subagent Child: done."]);
});

test("a subagent that finished during the pause and runs again when the pause ends is not said", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  live(subagents(3, { Child: "running" }));
  const heard = listen();
  await onFakeClock(async () => {
    live(plan(4, "Write the importer"));
    live(subagents(5, { Child: "completed" }));
    live(subagents(6, { Child: "running" }));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer."]);
});

test("a subagent that finished during the pause and left the list before it ended is still said", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  live(subagents(3, { Child: "running" }));
  const heard = listen();
  await onFakeClock(async () => {
    live(plan(4, "Write the importer"));
    live(subagents(5, { Child: "failed" }));
    live(subagents(6, {}));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer.", "Subagent Child: failed."]);
});

test("a subagent whose end changed during the pause is said with its last state, though it left the list", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  live(subagents(3, { Child: "running", Other: "running" }));
  const heard = listen();
  await onFakeClock(async () => {
    live(plan(4, "Write the importer"));
    live(subagents(5, { Child: "completed", Other: "completed" }));
    live(subagents(6, { Child: "failed", Other: "incomplete" }));
    live(subagents(7, {}));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer.", "Subagent Child: failed."]);
});

test("a plan and a subagent that changed while the view was disconnected are not said, however late they come", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  live(subagents(3, { Child: "running", Other: "running" }));
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)]);
    await tick(2 * ANNOUNCE_GAP_MS);
    live(plan(4, "Write the importer"));
    live(subagents(5, { Child: "completed", Other: "running" }));
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([]);
    live(plan(6, "Write the guide"));
    await tick(ANNOUNCE_GAP_MS);
    live(subagents(7, { Child: "completed", Other: "completed" }));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the guide.", "Subagent Other: done."]);
});

test("the first change after a reconnect that changed nothing is said", async () => {
  await liveView();
  const known = [plan(2, "Write the parser"), subagents(3, { Child: "running" })];
  for (const frame of known) live(frame);
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)]);
    for (const frame of known) live(frame);
    live(plan(4, "Write the importer"));
    await tick(ANNOUNCE_GAP_MS);
    live(subagents(5, { Child: "failed" }));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer.", "Subagent Child: failed."]);
});

test("a change that is drawn together with the restored state is said", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  live(subagents(3, { Child: "running" }));
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)]);
    await tick(2 * ANNOUNCE_GAP_MS);
    act(() => {
      live(plan(2, "Write the parser"));
      live(plan(4, "Write the importer"));
    });
    await tick(ANNOUNCE_GAP_MS);
    act(() => {
      live(subagents(3, { Child: "running" }));
      live(subagents(5, { Child: "completed" }));
    });
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer.", "Subagent Child: done."]);
});

test("the first change after a replay drawn together with its state is said", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  const heard = listen();
  await onFakeClock(async () => {
    act(() => {
      replay([said("Ready.", 1_000, 1)]);
      live(plan(2, "Write the parser"));
    });
    await tick(2 * ANNOUNCE_GAP_MS);
    live(plan(3, "Write the importer"));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer."]);
});

test("news that waits when the connection drops is not said", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  const heard = listen();
  await onFakeClock(async () => {
    live(plan(3, "Write the importer"));
    live(question(4, "ask-1", 2_000));
    act(() => sockets.latest().restart());
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer."]);
});

test("the first to-do and the first subagent of a session that had none are said", async () => {
  await liveView();
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)], { seq: 1 });
    live(plan(2, "Write the parser"));
    await tick(ANNOUNCE_GAP_MS);
    live(subagents(3, { Child: "running" }));
    live(subagents(4, { Child: "completed" }));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the parser.", "Subagent Child: done."]);
});

test("the to-do list and the ended subagent that a session kept are not said on the first load, however late they come", async () => {
  renderViews();
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)], { seq: 3 });
    await tick(20 * ANNOUNCE_GAP_MS);
    live(plan(2, "Write the parser"));
    live(subagents(3, { Child: "completed", Other: "running" }));
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([]);
    live(plan(4, "Write the importer"));
    await tick(ANNOUNCE_GAP_MS);
    live(subagents(5, { Child: "completed", Other: "failed" }));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer.", "Subagent Other: failed."]);
});

test("a change made after the replay is said although the session never sent the state it replaced", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  live(subagents(3, { Child: "running" }));
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)], { seq: 3 });
    live(plan(4, "Write the importer"));
    await tick(ANNOUNCE_GAP_MS);
    live(subagents(5, { Child: "completed" }));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer.", "Subagent Child: done."]);
});

test("changes that the replay already counted and that come after it say nothing, one by one and together, and a later change is said", async () => {
  await liveView();
  live(plan(1, "Read the plan"));
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)], { seq: 7 });
    live(plan(2, "Write the parser"));
    live(subagents(3, { Child: "running", Other: "running" }));
    live(plan(4, "Write the importer"));
    live(subagents(5, { Child: "completed", Other: "running" }));
    await tick(ANNOUNCE_GAP_MS);
    act(() => {
      live(plan(6, "Write the guide"));
      live(subagents(7, { Child: "completed", Other: "failed" }));
    });
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([]);
    live(plan(8, "Write the notes"));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the notes."]);
});

test("a change drawn together with the kept lists before it is said, and the kept ones are not", async () => {
  await liveView();
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)], { seq: 4 });
    act(() => {
      live(subagents(2, { Child: "running", Other: "running" }));
      live(subagents(4, { Child: "completed", Other: "running" }));
      live(subagents(5, { Child: "completed", Other: "completed" }));
    });
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Subagent Other: done."]);
});

test("lists that a session read back from its record after the replay say nothing, and a later change is said", async () => {
  await liveView();
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)], { seq: 4 });
    live({ entries: [], kind: "plan", seq: 2, v: 1 });
    live(subagents(3, {}));
    await tick(ANNOUNCE_GAP_MS);
    live({ ...plan(5, "Write the parser"), kept: true });
    live({ ...subagents(6, { Child: "completed", Other: "running" }), kept: true });
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([]);
    live(plan(7, "Write the importer"));
    await tick(ANNOUNCE_GAP_MS);
    live(subagents(8, { Child: "completed", Other: "failed" }));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer.", "Subagent Other: failed."]);
});

test("a change that waits for the pause is dropped when the session reads other lists back from its record", async () => {
  await liveView();
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)], { seq: 2 });
    live(plan(3, "Write the parser"));
    await tick(0);
    live(plan(4, "Write the importer"));
    live(subagents(5, { Child: "running" }));
    live(subagents(6, { Child: "completed" }));
    await tick(0);
    live({ ...plan(7, "Read the old notes"), kept: true });
    live({ ...subagents(8, { Child: "failed", Other: "failed" }), kept: true });
    await tick(ANNOUNCE_GAP_MS);
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the parser."]);
});

test("an older list that comes after a newer one drops no change that waits for the pause", async () => {
  await liveView();
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)], { seq: 3 });
    live(plan(4, "Write the parser"));
    await tick(0);
    live(subagents(5, { Child: "completed" }));
    await tick(0);
    live(plan(2, "Read the notes"));
    live(subagents(3, { Child: "running" }));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the parser.", "Subagent Child: done."]);
});

test("a to-do that is current again after the session read another list back is said again", async () => {
  await liveView();
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)], { seq: 2 });
    live(plan(3, "Write the parser"));
    await tick(ANNOUNCE_GAP_MS);
    live({ ...plan(4, "Read the old notes"), kept: true });
    await tick(ANNOUNCE_GAP_MS);
    live(plan(5, "Write the parser"));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the parser.", "Current to-do: Write the parser."]);
});

test("an older plugin's replay has no counter, so the first list after it says nothing and the next change is said", async () => {
  renderViews();
  const heard = listen();
  await onFakeClock(async () => {
    replay([said("Ready.", 1_000, 1)]);
    await tick(20 * ANNOUNCE_GAP_MS);
    live(plan(2, "Write the parser"));
    live(subagents(3, { Child: "completed", Other: "running" }));
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([]);
    live(plan(4, "Write the importer"));
    await tick(ANNOUNCE_GAP_MS);
    live(subagents(5, { Child: "completed", Other: "completed" }));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer.", "Subagent Other: done."]);
});

const outOfSight = (seq: number) => ({
  ...idle(seq),
  reason: "this session has no current turn state",
  stoppable: false,
});

test("a turn that the view loses sight of is not said to end until it does", async () => {
  await liveView([said("Ready.", 1_000, 1), running(2)]);
  const heard = listen();
  await onFakeClock(async () => {
    live(outOfSight(3));
    live(running(4));
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([]);
    live(idle(5));
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([TURN_ENDED]);
    live(running(6, "turn-2"));
    live(outOfSight(7));
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([TURN_ENDED]);
    live(idle(8));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual([TURN_ENDED, TURN_ENDED]);
});

test("a turn that lost its stop path, and then its watch, is not said to end", async () => {
  await liveView([said("Ready.", 1_000, 1), running(2)]);
  const heard = listen();
  await onFakeClock(async () => {
    live({ ...running(3), reason: "this session has no stop path", stoppable: false });
    live(outOfSight(4));
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([]);
    live(running(5));
    live(idle(6));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual([TURN_ENDED]);
});

test("the end of a turn that cannot be stopped is said when the session says that it is idle", async () => {
  const unstoppable = { reason: "this session has no stop path", stoppable: false };
  await liveView([said("Ready.", 1_000, 1), { ...running(2), ...unstoppable }]);
  const heard = listen();
  live({ ...outOfSight(3), ...unstoppable, idle: true });
  expect(heard()).toEqual([TURN_ENDED]);
});

test("a turn that the view never saw end is said to have ended once another turn runs", async () => {
  await liveView([said("Ready.", 1_000, 1), running(2)]);
  const heard = listen();
  await onFakeClock(async () => {
    live(outOfSight(3));
    live(outOfSight(4));
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([]);
    live(running(5, "turn-2"));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual([TURN_ENDED]);
});

test("a turn's end that a replay cleared before it was said is said when it comes again", async () => {
  await liveView([said("Ready.", 1_000, 1), running(2)]);
  live(plan(3, "Write the parser"));
  const heard = listen();
  await onFakeClock(async () => {
    live(plan(4, "Write the importer"));
    live(idle(5));
    replay([said("Ready.", 1_000, 1), running(6)]);
    live(idle(7));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual(["Current to-do: Write the importer.", TURN_ENDED]);
});

test("a turn's end that a replay after a reconnect brings again is said once", async () => {
  await liveView([said("Ready.", 1_000, 1), running(2)]);
  const heard = listen();
  await onFakeClock(async () => {
    live(idle(3));
    replay([said("Ready.", 1_000, 1), running(4)]);
    live(idle(5));
    await tick(ANNOUNCE_GAP_MS);
    live(running(6, "turn-2"));
    live(idle(7));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual([TURN_ENDED, TURN_ENDED]);
});

test("a turn that ends is said once, and a turn that keeps running says nothing", async () => {
  await liveView([said("Ready.", 1_000, 1), running(2)]);
  const heard = listen();
  live(running(3));
  expect(heard()).toEqual([]);

  live(idle(4));
  expect(heard()).toEqual([TURN_ENDED]);
  live(idle(5));
  expect(heard()).toEqual([TURN_ENDED]);
});

test("a question that waits for the person is said once when it appears, and its result says nothing", async () => {
  await liveView();
  const heard = listen();
  live(question(2, "ask-1", 2_000));
  await screen.findByText("Question from the agent");
  expect(heard()).toEqual([QUESTION]);

  live(question(3, "ask-1", 2_000, "in_progress"));
  live({
    kind: "tool-result",
    result: { at: 2_500, isError: false, output: "Yes", toolCallId: "ask-1", toolName: "ask" },
    seq: 4,
    v: 1,
  });
  live(question(5, "ask-1", 2_000, "completed"));
  expect(heard()).toEqual([QUESTION]);
});

test("an older plugin's ask call, which has no kind, is said when the page draws it as a question", async () => {
  await liveView();
  const heard = listen();
  live({
    kind: "message",
    message: {
      at: 2_000,
      id: "m-ask-old",
      parts: [
        {
          argsText: JSON.stringify({
            html: '<form><label>Which file first? <input name="file" /></label></form>',
          }),
          toolCallId: "ask-old",
          toolName: "ask",
          type: "tool-call",
        },
      ],
      role: "assistant",
    },
    seq: 2,
    v: 1,
  });
  await screen.findByText("Question from the agent");
  expect(heard()).toEqual([QUESTION]);
});

test("a question that the agent still writes is said once it is whole", async () => {
  await liveView();
  const heard = listen();
  const written = question(2, "ask-1", 2_000);
  live({ ...written, message: { ...written.message, streaming: true } });
  expect(heard()).toEqual([]);
  live(question(3, "ask-1", 2_000));
  expect(heard()).toEqual([QUESTION]);
});

test("the first load says nothing for the plan, the ended subagents, the running turn and the waiting question it finds, and a later change is still said", async () => {
  renderViews();
  const heard = listen();
  replay([said("Ready.", 1_000, 1), running(2), question(3, "ask-1", 2_000)]);
  await within(screen.getByTestId("agent-thread")).findByText("Ready.");
  live(plan(4, "Write the parser"));
  live(subagents(5, { "Map the relay": "completed", "Read the notes": "failed" }));
  live(running(6));
  expect(heard()).toEqual([]);

  live(idle(7));
  expect(heard()).toEqual([TURN_ENDED]);
});

test("a replay after a reconnect or a rotation says nothing for what it brings, and a later change is still said", async () => {
  await liveView([said("Ready.", 1_000, 1), running(2)]);
  live(plan(3, "Write the parser"));
  live(subagents(4, { "Map the relay": "running" }));
  const heard = listen();

  const first = sockets.latest();
  act(() => first.restart());
  await waitFor(() => expect(sockets.latest()).not.toBe(first));
  replay([said("Ready.", 1_000, 1), idle(9), question(10, "ask-1", 3_000)]);
  live(plan(3, "Write the parser"));
  live(subagents(4, { "Map the relay": "running" }));
  await screen.findByText("Question from the agent");
  expect(heard()).toEqual([]);

  await onFakeClock(async () => {
    act(() => sockets.latest().drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    replay([said("Ready.", 1_000, 1), running(11, "turn-2"), question(12, "ask-2", 4_000)]);
    replay([said("Ready.", 1_000, 1), idle(13), question(12, "ask-2", 4_000)]);
    live(plan(3, "Write the parser"));
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual([]);

    live(plan(14, "Write the importer"));
  });
  expect(heard()).toEqual(["Current to-do: Write the importer."]);
});

test("a reconnect drops what waits to be said, and the lists the session sends again after it make what changed while the view was away known without saying it", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  live(subagents(3, { Child: "running" }));
  const heard = listen();
  await onFakeClock(async () => {
    live(plan(4, "Write the importer"));
    live(question(5, "ask-1", 2_000));
    expect(heard()).toEqual(["Current to-do: Write the importer."]);

    act(() => sockets.latest().drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    replay([said("Ready.", 1_000, 1), question(5, "ask-1", 2_000)]);
    live(plan(6, "Write the reader"));
    live(subagents(7, { Child: "completed" }));
    live(plan(8, "Write the writer"));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual([
    "Current to-do: Write the importer.",
    "Current to-do: Write the writer.",
  ]);
});

test("earlier turns that load say nothing for a question they hold, and a new question is still said", async () => {
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [question(1, "ask-old", 500)],
    kind: "history",
    session_id: SESSION,
    v: 1,
  } as never);
  spies.push(read);
  renderViews();
  replay([said("Ready.", 1_000, 2)], { earlier: "before a1000" });
  await within(screen.getByTestId("agent-thread")).findByText("Ready.");
  const heard = listen();
  await userEvent.setup().click(await screen.findByRole("button", { name: "Load earlier turns" }));
  await screen.findByText("Question from the agent");
  expect(heard()).toEqual([]);

  live(question(3, "ask-new", 2_000));
  expect(heard()).toEqual([QUESTION]);
});

test("with two live views side by side each announcement begins with its session's name", async () => {
  renderViews([SESSION, BESIDE]);
  const heard = listen();
  replay([said("Ready.", 1_000, 1)], { session: SESSION });
  replay([said("Ready.", 1_000, 1), running(2)], { session: BESIDE });
  await waitFor(() => expect(screen.getAllByText("Ready.")).toHaveLength(2));
  const [planner, reviewer] = [SESSION, BESIDE].map((session) => {
    const view = document.querySelector(`[data-session="${session}"]`);
    if (!(view instanceof HTMLElement)) throw new Error(`no view of ${session}`);
    return within(view).getByRole("button", { name: /^Pin / }).getAttribute("aria-label")?.slice(4);
  });
  expect(planner).not.toBe(reviewer);
  live(plan(3, "Write the parser"), SESSION);
  live(plan(4, "Write the importer"), SESSION);
  live(idle(5), BESIDE);
  expect(heard()).toEqual([
    `${planner}: Current to-do: Write the importer.`,
    `${reviewer}: ${TURN_ENDED}`,
  ]);
  expect(screen.getAllByTestId("agent-live-announcer")).toHaveLength(2);
});

test("a burst of changes says the first at once and the rest in one line after a pause", async () => {
  await liveView([said("Ready.", 1_000, 1), running(2)]);
  live(plan(3, "Write the parser"));
  live(
    subagents(4, {
      "Check the docs": "running",
      "Map the relay": "running",
      "Read the notes": "running",
    })
  );
  const heard = listen();
  await onFakeClock(async () => {
    live(plan(5, "Write the importer"));
    live(plan(6, "Write the reader"));
    live(
      subagents(7, {
        "Check the docs": "completed",
        "Map the relay": "running",
        "Read the notes": "running",
      })
    );
    live(
      subagents(8, {
        "Check the docs": "completed",
        "Map the relay": "completed",
        "Read the notes": "failed",
      })
    );
    live(plan(9, "Write the writer"));
    live(question(10, "ask-1", 2_000));
    live(idle(11));
    expect(heard()).toEqual(["Current to-do: Write the importer."]);
    await tick(ANNOUNCE_GAP_MS - 100);
    expect(heard()).toHaveLength(1);
    await tick(100);
    expect(heard()).toEqual([
      "Current to-do: Write the importer.",
      `${QUESTION} 3 subagents ended: 2 done, 1 failed. Current to-do: Write the writer. ${TURN_ENDED}`,
    ]);
    await tick(ANNOUNCE_GAP_MS * 2);
  });
  expect(heard()).toHaveLength(2);
});

test("when the pause ends a to-do that is no longer current and a question that got its answer are not said, and what still holds is", async () => {
  await liveView();
  live(plan(2, "Write the parser"));
  const heard = listen();
  await onFakeClock(async () => {
    live(plan(3, "Write the importer"));
    live(plan(4, "Write the reader"));
    live({
      entries: [{ content: "Read the notes", status: "completed" }],
      kind: "plan",
      seq: 5,
      v: 1,
    });
    live(question(6, "ask-1", 2_000));
    live({
      kind: "tool-result",
      result: { at: 2_500, isError: false, output: "Yes", toolCallId: "ask-1", toolName: "ask" },
      seq: 7,
      v: 1,
    });
    await tick(ANNOUNCE_GAP_MS);
    expect(heard()).toEqual(["Current to-do: Write the importer."]);

    live(question(8, "ask-2", 3_000));
    live(plan(9, "Write the writer"));
    live(question(10, "ask-3", 4_000));
    await tick(ANNOUNCE_GAP_MS);
  });
  expect(heard()).toEqual([
    "Current to-do: Write the importer.",
    QUESTION,
    `${QUESTION} Current to-do: Write the writer.`,
  ]);
});
