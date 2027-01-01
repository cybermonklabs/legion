import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import {
  AGENT_STREAM_TRANSCRIPT_SEQ,
  type AgentStreamConversationFrame,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamReplay,
  type AgentStreamReplayNeededFrame,
  type AgentStreamResponder,
} from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_AGENT_HISTORY_PROBE_HEADER } from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import {
  errorFrame,
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "../../__tests__/live-socket-harness";
import { ApiError, api, createApiClient } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { limitBackgroundReads } from "../../api/read-purpose";
import { type AgentStreamState, useAgentStream } from "./useAgentStream";

const PLANNER = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const REVIEWER = "01a0e090-4848-7473-acc5-fc96e6a646d4";

let sockets: FakeLiveSockets;
let queryClient: QueryClient;

beforeEach(() => {
  sockets = installFakeLiveSockets();
  queryClient = new QueryClient();
});

afterEach(() => {
  cleanup();
  liveSocketFor(queryClient).close();
  sockets.restore();
});

function renderStream(session: string, onRender: () => void = () => {}) {
  return renderHook(
    ({ id }: { id: string }) => {
      onRender();
      return useAgentStream(id);
    },
    {
      initialProps: { id: session },
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
      ),
    }
  );
}

function subscription(socket: FakeLiveSocket, session: string): string {
  const sent = socket
    .subscribes()
    .filter((frame) => frame.view.kind === "agent" && frame.view.session_id === session)
    .at(-1);
  if (sent === undefined) throw new Error(`no live view of ${session} was subscribed`);
  return sent.sub;
}

function replay(
  socket: FakeLiveSocket,
  session: string,
  data: Partial<Omit<AgentStreamReplay, "frames">> & { readonly frames?: readonly unknown[] } = {
    earlier: null,
  }
): void {
  act(() =>
    socket.receive({
      type: "agent",
      sub: subscription(socket, session),
      event: "replay",
      data: { frames: [], session_id: session, v: 1, ...data },
    })
  );
}

function turn(id: string, at: number, seq: number): Extract<AgentStreamFrame, { kind: "message" }> {
  return {
    kind: "message",
    message: { at, id, parts: [{ text: id, type: "text" }], role: "user", streaming: false },
    seq,
    v: 1,
  };
}

function chain(id: string, seq: number, changed = false): AgentStreamConversationFrame {
  return { id, kind: "conversation", seq, v: 1, ...(changed && { changed: true as const }) };
}

function liveFrame(socket: FakeLiveSocket, session: string, data: unknown): void {
  act(() =>
    socket.receive({ type: "agent", sub: subscription(socket, session), event: "frame", data })
  );
}

function pressEarlier(stream: AgentStreamState): Promise<void> {
  const control = stream.history.control;
  if (control?.kind !== "page" || control.disabled) throw new Error("no earlier turns to load");
  return control.load(() => {});
}

function responder(
  socket: FakeLiveSocket,
  session: string,
  responding: boolean,
  why: Pick<AgentStreamResponder, "reason"> = {}
): void {
  act(() =>
    socket.receive({
      type: "agent",
      sub: subscription(socket, session),
      event: "responder",
      data: { responding, v: 1, ...why },
    })
  );
}

async function settleReads(): Promise<void> {
  for (let round = 0; round < 10; round += 1) await act(async () => {});
}

test("rotation counts each replay and keeps turns and metadata that the new replay omits", () => {
  const { result } = renderStream(PLANNER);
  const first = sockets.latest();
  act(() => first.open());
  expect(result.current.replays).toBe(0);

  const commands = [{ name: "compact", source: "builtin" }] as const;
  replay(first, PLANNER, {
    conversation: chain("same chain", 19),
    earlier: null,
    frames: [
      turn("kept", 1, 20),
      { commands, kind: "commands", seq: 21, v: 1 },
      { contextWindow: 100, kind: "context", seq: 22, tokens: 50, v: 1 },
    ],
  });
  expect(result.current).toMatchObject({ replays: 1, status: "live" });

  act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
  const second = sockets.latest();
  expect(second).not.toBe(first);
  act(() => second.open());
  expect(result.current.replays).toBe(1);
  replay(second, PLANNER, {
    conversation: chain("same chain", 22),
    earlier: null,
    frames: [turn("new", 2, 23), { kind: "context-cleared", seq: 24, v: 1 }],
  });
  expect(result.current).toMatchObject({ replays: 2, status: "live" });
  expect(result.current.conversation.messages.map((message) => message.id)).toEqual([
    "kept",
    "new",
  ]);
  expect(result.current.conversation.commands).toEqual(commands);
  expect(result.current.conversation.context).toBeUndefined();

  replay(second, PLANNER, { frames: [turn("legacy", 3, 25)] });
  expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
    "kept",
    "new",
    "legacy",
  ]);

  act(() => second.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
  const third = sockets.latest();
  act(() => third.open());
  liveFrame(third, PLANNER, turn("new branch live", 4, 27));
  replay(third, PLANNER, { conversation: chain("new chain", 26), earlier: null });
  expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["new branch live"]);
  expect(result.current.conversation.commands).toEqual(commands);
  expect(result.current.replays).toBe(4);
});

test("a replayed and a live turn that hold a part of an unknown type show their known parts", () => {
  const { result } = renderStream(PLANNER);
  const socket = sockets.latest();
  act(() => socket.open());
  const withImage = (frame: Extract<AgentStreamFrame, { kind: "message" }>) => ({
    ...frame,
    message: { ...frame.message, parts: [...frame.message.parts, { type: "image" }] },
  });
  replay(socket, PLANNER, { earlier: null, frames: [withImage(turn("replayed", 1, 1))] });
  liveFrame(socket, PLANNER, withImage(turn("live", 2, 2)));
  expect(result.current.conversation.messages).toEqual([
    turn("replayed", 1, 1).message,
    turn("live", 2, 2).message,
  ]);
  expect([...result.current.replayedIds]).toEqual(["replayed"]);
});

test("a queued notice from a discarded branch does not restart the replacement's replay", () => {
  const { result } = renderStream(PLANNER);
  const socket = sockets.latest();
  act(() => socket.open());
  responder(socket, PLANNER, true);
  replay(socket, PLANNER, {
    conversation: chain("old", 10),
    earlier: null,
    frames: [turn("old turn", 1, 11)],
  });
  liveFrame(socket, PLANNER, chain("new", 30, true));
  expect(socket.subscribes()).toHaveLength(2);
  replay(socket, PLANNER, {
    conversation: chain("new", 30, true),
    earlier: null,
    frames: [turn("new turn", 2, 31)],
  });
  liveFrame(socket, PLANNER, { kind: "replay-needed", seq: 29, v: 1 });
  expect(socket.subscribes()).toHaveLength(2);
  expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["new turn"]);
});

test.each([true, false])(
  "a watch after restart recovers missed turns outside the replay tail (announces chain: %j)",
  async (announcesChain) => {
    const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
      frames: [turn("t2", 2, 12), turn("t3", 3, 101), turn("t4", 4, 102)],
      kind: "history",
      session_id: PLANNER,
      v: 1,
    });
    try {
      const { result } = renderStream(PLANNER);
      const socket = sockets.latest();
      act(() => socket.open());
      responder(socket, PLANNER, true);
      replay(socket, PLANNER, {
        ...(announcesChain && { conversation: chain("same chain", 10) }),
        earlier: null,
        frames: [turn("t1", 1, 11), turn("t2", 2, 12)],
      });
      expect(socket.subscribes()).toHaveLength(1);

      if (announcesChain) liveFrame(socket, PLANNER, chain("same chain", 100));
      const notice: AgentStreamReplayNeededFrame = { kind: "replay-needed", seq: 103, v: 1 };
      liveFrame(socket, PLANNER, notice);
      expect(socket.subscribes()).toHaveLength(2);

      responder(socket, PLANNER, false);
      liveFrame(socket, PLANNER, turn("t6", 6, 104));
      expect(result.current.history.gaps).toEqual([{ beforeMessageId: "t6", kind: "waiting" }]);
      liveFrame(socket, PLANNER, notice);
      expect(socket.subscribes()).toHaveLength(2);

      responder(socket, PLANNER, true);
      await act(async () =>
        replay(socket, PLANNER, {
          ...(announcesChain && { conversation: chain("same chain", 100) }),
          earlier: "before t5",
          frames: [turn("t5", 5, 103)],
          unwatchedThrough: notice.seq,
        })
      );
      await waitFor(() => expect(result.current.history.gaps).toEqual([]));
      expect(read.mock.calls.map((call) => call[1])).toEqual(["before t5"]);
      expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
        "t1",
        "t2",
        "t3",
        "t4",
        "t5",
        "t6",
      ]);
      expect(result.current.replays).toBe(2);
      expect(socket.subscribes()).toHaveLength(2);
    } finally {
      read.mockRestore();
    }
  }
);

test("an initial replay covers its queued notice even when a history page is still needed", () => {
  const { result } = renderStream(PLANNER);
  const socket = sockets.latest();
  act(() => socket.open());
  responder(socket, PLANNER, true);
  replay(socket, PLANNER, {
    earlier: "before newest",
    frames: [turn("newest", 4, 104)],
    unwatchedThrough: 103,
  });
  const notice: AgentStreamReplayNeededFrame = { kind: "replay-needed", seq: 103, v: 1 };
  liveFrame(socket, PLANNER, notice);
  liveFrame(socket, PLANNER, notice);
  liveFrame(socket, PLANNER, { ...notice, seq: Number.MAX_SAFE_INTEGER + 1 });
  liveFrame(socket, PLANNER, { ...notice, seq: 105, v: 2 });
  expect(socket.subscribes()).toHaveLength(1);
  expect(result.current.replays).toBe(1);
  expect(result.current.history.control?.kind).toBe("page");
  expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["newest"]);
});

test("a publisher's first watch asks a mounted view to recover turns missed across two restarts", async () => {
  const { result } = renderStream(PLANNER);
  const socket = sockets.latest();
  act(() => socket.open());
  const initialChain = chain("same chain", 10);
  const initialNotice: AgentStreamReplayNeededFrame = { kind: "replay-needed", seq: 11, v: 1 };
  responder(socket, PLANNER, true);
  replay(socket, PLANNER, {
    conversation: initialChain,
    earlier: null,
    frames: [turn("t1", 1, 12), turn("t2", 2, 13)],
    unwatchedThrough: initialNotice.seq,
  });
  liveFrame(socket, PLANNER, initialChain);
  liveFrame(socket, PLANNER, initialNotice);
  expect(socket.subscribes()).toHaveLength(1);
  expect(result.current.replays).toBe(1);

  const restartedChain = chain(initialChain.id, 100);
  const restartedNotice: AgentStreamReplayNeededFrame = { kind: "replay-needed", seq: 101, v: 1 };
  liveFrame(socket, PLANNER, restartedChain);
  expect(socket.subscribes()).toHaveLength(1);
  liveFrame(socket, PLANNER, restartedNotice);
  expect(socket.subscribes()).toHaveLength(2);

  const newest = turn("t4", 4, 102);
  responder(socket, PLANNER, true);
  liveFrame(socket, PLANNER, newest);
  expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["t1", "t2", "t4"]);
  expect(result.current.history.gaps).toEqual([{ beforeMessageId: "t4", kind: "waiting" }]);

  const beforeT4 = "before t4";
  replay(socket, PLANNER, {
    conversation: restartedChain,
    earlier: beforeT4,
    frames: [newest],
    unwatchedThrough: restartedNotice.seq,
  });
  expect(socket.subscribes()).toHaveLength(2);
  expect(result.current.replays).toBe(2);
  expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["t1", "t2", "t4"]);
  const gap = result.current.history.gaps[0];
  expect(gap).toMatchObject({ beforeMessageId: "t4", disabled: false, kind: "gap" });
  if (gap?.kind !== "gap") throw new Error("expected an inline history control");

  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [
      turn("t1", 1, AGENT_STREAM_TRANSCRIPT_SEQ),
      turn("t2", 2, AGENT_STREAM_TRANSCRIPT_SEQ),
      turn("t3", 3, AGENT_STREAM_TRANSCRIPT_SEQ),
    ],
    kind: "history",
    session_id: PLANNER,
    v: 1,
  } satisfies AgentStreamHistoryPage);
  try {
    await act(() => gap.load());
    expect(read.mock.calls.map(([session, before]) => [session, before])).toEqual([
      [PLANNER, beforeT4],
    ]);
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
      "t1",
      "t2",
      "t3",
      "t4",
    ]);
    expect(result.current.history.gaps).toEqual([]);
  } finally {
    read.mockRestore();
  }
});

test.each([true, false])(
  "a live turn before the first replay leaves a loadable gap between them (watermark: %j)",
  async (hasWatermark) => {
    const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
      frames: [turn("t1", 1, 1), turn("t2", 2, 1), turn("t3", 3, 1), turn("t4", 4, 1)],
      kind: "history",
      session_id: PLANNER,
      v: 1,
    });
    try {
      const { result } = renderStream(PLANNER);
      const socket = sockets.latest();
      act(() => socket.open());
      responder(socket, PLANNER, true);
      liveFrame(socket, PLANNER, turn("t3", 3, 103));
      expect(result.current.replays).toBe(0);
      replay(socket, PLANNER, {
        earlier: "before t5",
        frames: [turn("t5", 5, 205)],
        ...(hasWatermark && { unwatchedThrough: 205 }),
      });
      if (hasWatermark) liveFrame(socket, PLANNER, { kind: "replay-needed", seq: 205, v: 1 });
      expect(socket.subscribes()).toHaveLength(1);
      expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["t3", "t5"]);
      const gap = result.current.history.gaps[0];
      expect(gap).toMatchObject({
        beforeMessageId: "t5",
        disabled: false,
        error: false,
        kind: "gap",
      });
      if (gap?.kind !== "gap") throw new Error("expected an inline history control");
      await act(() => gap.load());
      expect(read.mock.calls.map((call) => call[1])).toEqual(["before t5"]);
      expect(result.current.history.gaps).toEqual([]);
    } finally {
      read.mockRestore();
    }
  }
);

test("another session id unsubscribes the old view, subscribes the new one, and starts it afresh", () => {
  const { rerender, result } = renderStream(PLANNER);
  const socket = sockets.latest();
  act(() => socket.open());
  replay(socket, PLANNER);
  expect(result.current.status).toBe("live");
  const planner = subscription(socket, PLANNER);

  rerender({ id: REVIEWER });
  expect(socket.unsubscribes()).toEqual([{ type: "unsubscribe", sub: planner }]);
  expect(socket.subscribed("agent").view).toEqual({ kind: "agent", session_id: REVIEWER });
  expect(result.current).toMatchObject({ replays: 0, status: "connecting" });

  act(() =>
    socket.receive(
      errorFrame(subscription(socket, REVIEWER), "STREAM_UNAVAILABLE", "the relay is down")
    )
  );
  expect(result.current.status).toBe("unavailable");

  rerender({ id: PLANNER });
  expect(socket.subscribed("agent").view).toEqual({ kind: "agent", session_id: PLANNER });
  expect(result.current).toMatchObject({ replays: 0, status: "connecting" });
});

test("another session id starts with none of the subagents the old view remembered", () => {
  const { rerender, result } = renderStream(PLANNER);
  const socket = sockets.latest();
  act(() => socket.open());
  replay(socket, PLANNER);
  liveFrame(socket, PLANNER, {
    kind: "subagents",
    seq: 3,
    subagents: [{ id: "Scout", state: "completed", title: "Map the relay", toolCallId: "c1" }],
    v: 1,
  });
  expect(result.current.conversation.rememberedSubagents?.size).toBe(1);

  rerender({ id: REVIEWER });
  expect(result.current.conversation.rememberedSubagents).toBeUndefined();
});

test.each(["an earlier page", "the first replay", "a later replay"])(
  "an end that the list shows and drops while %s is on its way stands against the older state it brings",
  async (answer) => {
    const call: AgentStreamFrame = {
      kind: "message",
      message: {
        at: 1,
        id: "a1",
        parts: [{ argsText: "{}", toolCallId: "c1", toolName: "task", type: "tool-call" }],
        role: "assistant",
        streaming: false,
      },
      seq: 1,
      v: 1,
    };
    const started: AgentStreamFrame = {
      kind: "tool-result",
      result: {
        at: 2,
        isError: false,
        output: "",
        toolCallId: "c1",
        toolName: "task",
        view: {
          children: [{ id: "Scout", seq: 10, state: "running", title: "Map the relay" }],
          kind: "subagent",
        },
      },
      seq: 2,
      v: 1,
    };
    const asked = Promise.withResolvers<HistoryAnswer>();
    const read = spyOn(api, "getAgentStreamHistory").mockReturnValueOnce(asked.promise);
    try {
      const { result } = renderStream(PLANNER);
      const socket = sockets.latest();
      act(() => socket.open());
      const listed = (seq: number, subagents: readonly object[]) =>
        liveFrame(socket, PLANNER, { kind: "subagents", seq, subagents, v: 1 });
      const scout = { id: "Scout", state: "completed", title: "Map the relay", toolCallId: "c1" };
      if (answer !== "the first replay") {
        replay(socket, PLANNER, { earlier: "before t3", frames: [turn("t3", 3, 3)] });
      }
      let loaded: Promise<void> | undefined;
      if (answer === "an earlier page") {
        act(() => {
          loaded = pressEarlier(result.current);
        });
      } else {
        responder(socket, PLANNER, false);
      }
      listed(20, [scout]);
      listed(21, []);
      if (answer === "an earlier page") {
        await act(async () => {
          asked.resolve(historyPage("before a1", [call, started]));
          await loaded;
        });
      } else {
        responder(socket, PLANNER, true);
        replay(socket, PLANNER, { earlier: null, frames: [call, started] });
      }
      const states = () =>
        [...(result.current.conversation.rememberedSubagents ?? [])].flatMap(([id, call]) =>
          Array.from(call.children.values(), ({ subagent }) => [id, subagent.id, subagent.state])
        );
      expect(states()).toEqual([["c1", "Scout", "completed"]]);
    } finally {
      read.mockRestore();
    }
  }
);

test("a session nobody answers reads not-answering until it speaks, under a lost socket and a refusal", async () => {
  const { result } = renderStream(PLANNER);
  const first = sockets.latest();
  act(() => first.open());

  responder(first, PLANNER, false);
  expect(result.current).toMatchObject({ responding: false, status: "not-answering" });

  act(() =>
    first.receive({
      type: "agent",
      sub: subscription(first, PLANNER),
      event: "frame",
      data: { kind: "context-cleared", seq: 1, v: 1 },
    })
  );
  expect(result.current).toMatchObject({ responding: true, status: "live" });

  responder(first, PLANNER, false);
  expect(result.current.status).toBe("not-answering");
  responder(first, PLANNER, true);
  expect(result.current).toMatchObject({ responding: true, status: "live" });

  responder(first, PLANNER, false);
  act(() => first.restart());
  expect(result.current.status).toBe("reconnecting");
  await waitFor(() => expect(sockets.latest()).not.toBe(first));
  const second = sockets.latest();
  act(() => second.open());
  expect(result.current.status).toBe("not-answering");

  await act(async () =>
    second.receive(
      errorFrame(subscription(second, PLANNER), "STREAM_UNAVAILABLE", "the relay is down")
    )
  );
  expect(result.current).toMatchObject({ responding: false, status: "unavailable" });
});

test("a view that waits for room reads crowded until it opens or the session is silent", () => {
  const { result } = renderStream(PLANNER);
  const socket = sockets.latest();
  act(() => socket.open());

  responder(socket, PLANNER, false, { reason: "too_many_views" });
  expect(result.current).toMatchObject({ crowded: true, status: "crowded" });
  responder(socket, PLANNER, false);
  expect(result.current).toMatchObject({ crowded: false, status: "not-answering" });
  responder(socket, PLANNER, false, { reason: "too_many_views" });
  expect(result.current.status).toBe("crowded");
  responder(socket, PLANNER, true);
  expect(result.current).toMatchObject({ crowded: false, status: "live" });
});

test("a settled replay can probe history without treating a relay failure as an old plugin", async () => {
  const read = spyOn(api, "getAgentStreamHistory").mockRejectedValue(
    new ApiError(503, { code: "STREAM_UNAVAILABLE" })
  );
  try {
    const { result } = renderStream(PLANNER);
    const socket = sockets.latest();
    act(() => socket.open());
    expect(read).not.toHaveBeenCalled();
    const commands = { commands: [], kind: "commands", seq: 1, v: 1 } as const;
    await act(async () => replay(socket, PLANNER, { frames: [commands] }));
    expect(read).toHaveBeenCalledWith(PLANNER, "probe", expect.any(AbortSignal));
    expect(result.current.history.control).toBeUndefined();
    expect(result.current.status).toBe("live");
  } finally {
    read.mockRestore();
  }
});

test.each<[string, Partial<AgentStreamReplay>]>([
  ["the start of its transcript", { earlier: null }],
  ["its conversation", { conversation: chain("same chain", 1) }],
  ["its sequence", { seq: 1 }],
])(
  "an empty replay is no answer and starts no history probe until one names %s",
  async (_place, placed) => {
    const read = spyOn(api, "getAgentStreamHistory").mockRejectedValue(
      new ApiError(503, { code: "STREAM_UNAVAILABLE" })
    );
    try {
      const { result } = renderStream(PLANNER);
      const socket = sockets.latest();
      act(() => socket.open());
      responder(socket, PLANNER, true);
      await act(async () => replay(socket, PLANNER, {}));
      expect(result.current.replays).toBe(0);
      expect(read).not.toHaveBeenCalled();

      await act(async () => replay(socket, PLANNER, placed));
      expect(result.current.replays).toBe(1);
    } finally {
      read.mockRestore();
    }
  }
);

test.each(["an unsupported answer", "an older Dispatch's refusal", "a page with no supported"])(
  "a history support probe sends its header and reads %s",
  async (answer) => {
    const requested: [string, string | null][] = [];
    const errors: unknown[] = [];
    const client = createApiClient(async (input, init) => {
      requested.push([
        input.toString(),
        new Headers(init?.headers).get(DISPATCH_AGENT_HISTORY_PROBE_HEADER),
      ]);
      if (answer === "an older Dispatch's refusal") {
        return Response.json({ code: "AGENT_HISTORY_NO_ANSWER" }, { status: 409 });
      }
      return Response.json({
        frames: [],
        kind: "history",
        session_id: PLANNER,
        v: 1,
        ...(answer === "an unsupported answer" && { supported: false }),
      });
    });
    const read = spyOn(api, "getAgentStreamHistory").mockImplementation((...args) =>
      client.getAgentStreamHistory(...args).catch((error: unknown) => {
        errors.push(error);
        throw error;
      })
    );
    try {
      const { result } = renderStream(PLANNER);
      const socket = sockets.latest();
      act(() => socket.open());
      await act(async () => replay(socket, PLANNER, { frames: [turn("kept", 1, 1)] }));
      expect(requested).toEqual([
        [`/api/v1/agents/${PLANNER}/stream/history?before=probe`, "true"],
      ]);
      expect(result.current.history).toEqual({
        control:
          answer === "a page with no supported" ? { kind: "checking" } : { kind: "unavailable" },
        gaps: [],
        pages: 0,
      });
      expect(result.current.status).toBe("live");
      expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["kept"]);
      if (answer === "an older Dispatch's refusal") {
        expect(errors).toHaveLength(1);
        expect(errors[0]).toMatchObject({ code: "AGENT_HISTORY_NO_ANSWER", status: 409 });
      } else {
        expect(errors).toEqual([]);
      }
    } finally {
      read.mockRestore();
    }
  }
);

test.each([undefined, true])(
  "a history probe page restores support after an unsupported answer (support option %#)",
  async (supported) => {
    const read = spyOn(api, "getAgentStreamHistory")
      .mockResolvedValueOnce({
        frames: [],
        kind: "history",
        session_id: PLANNER,
        supported: false,
        v: 1,
      })
      .mockResolvedValueOnce({
        frames: [],
        kind: "history",
        session_id: PLANNER,
        ...(supported === undefined ? {} : { supported }),
        v: 1,
      });
    try {
      const { result } = renderStream(PLANNER);
      const socket = sockets.latest();
      act(() => socket.open());
      await act(async () => replay(socket, PLANNER, { frames: [turn("kept", 1, 1)] }));
      expect(result.current.history.control).toEqual({ kind: "unavailable" });
      await act(async () => replay(socket, PLANNER, { frames: [turn("kept", 1, 1)] }));
      expect(read).toHaveBeenCalledTimes(2);
      expect(result.current.history).toEqual({
        control: { kind: "checking" },
        gaps: [],
        pages: 0,
      });
      expect(result.current.status).toBe("live");
    } finally {
      read.mockRestore();
    }
  }
);

test.each([
  [undefined, undefined],
  [false, { kind: "unavailable" as const }],
])("a last page with supported %p leaves %p at the top", async (supported, control) => {
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [turn("oldest held", 2, 1)],
    kind: "history",
    session_id: PLANNER,
    ...(supported === undefined ? {} : { supported }),
    v: 1,
  });
  try {
    const { result } = renderStream(PLANNER);
    const socket = sockets.latest();
    act(() => socket.open());
    replay(socket, PLANNER, { earlier: "older", frames: [turn("live", 3, 2)] });
    await act(() => pressEarlier(result.current));
    expect(result.current.history).toMatchObject({ gaps: [], pages: 1 });
    expect(result.current.history.control).toEqual(control);
  } finally {
    read.mockRestore();
  }
});

test("a conversation that starts anew after a taking back shows only what its replay brings", () => {
  const { result } = renderStream(PLANNER);
  const socket = sockets.latest();
  act(() => socket.open());
  const runs = { kind: "turn", running: true, seq: 103, stoppable: true, turnId: "t2", v: 1 };
  const ended = { kind: "turn", running: false, seq: 104, stoppable: true, v: 1 };
  const shown = () => result.current.conversation.messages.map(({ id }) => id);
  replay(socket, PLANNER, {
    conversation: chain("log:a", 100),
    earlier: null,
    frames: [turn("first", 1, 101)],
  });
  liveFrame(socket, PLANNER, turn("second", 2, 102));
  liveFrame(socket, PLANNER, runs);
  expect(shown()).toEqual(["first", "second"]);
  expect(result.current.conversation.turn?.running).toBe(true);

  replay(socket, PLANNER, {
    conversation: chain("log:a~4", 104),
    earlier: null,
    frames: [turn("first", 1, 101), ended],
  });
  expect(shown()).toEqual(["first"]);
  expect(result.current.conversation.turn?.running).toBe(false);
  liveFrame(socket, PLANNER, turn("third", 3, 105));
  expect(shown()).toEqual(["first", "third"]);
});

test("a subagent that runs keeps its line after a taking back, from the list with the number of the taking back", () => {
  const { result } = renderStream(PLANNER);
  const socket = sockets.latest();
  act(() => socket.open());
  const listed = (seq: number) => ({
    kind: "subagents",
    seq,
    subagents: [{ id: "Scout", state: "running", title: "Map the relay", toolCallId: "c1" }],
    v: 1,
  });
  const remembered = () =>
    result.current.conversation.rememberedSubagents?.get("c1")?.children.get("Scout")?.subagent
      .state;
  replay(socket, PLANNER, {
    conversation: chain("log:a", 100),
    earlier: null,
    frames: [turn("first", 1, 101)],
  });
  liveFrame(socket, PLANNER, listed(102));
  expect(remembered()).toBe("running");

  for (const [log, takenBack] of [
    ["log:a~4", 104],
    ["log:a~6", 106],
  ] as const) {
    replay(socket, PLANNER, {
      conversation: chain(log, takenBack),
      earlier: null,
      frames: [turn("first", 1, 101)],
    });
    liveFrame(socket, PLANNER, listed(takenBack));
    expect(remembered()).toBe("running");
  }
});

test("an expired history cursor falls back to the newer replay on the next press", async () => {
  const read = spyOn(api, "getAgentStreamHistory")
    .mockResolvedValueOnce({
      earlier: "page cursor from old host",
      frames: [turn("first page", 2, 1)],
      kind: "history",
      session_id: PLANNER,
      v: 1,
    })
    .mockRejectedValueOnce(new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER" }))
    .mockResolvedValueOnce({
      frames: [turn("start", 1, 1)],
      kind: "history",
      session_id: PLANNER,
      v: 1,
    });
  try {
    const { result } = renderStream(PLANNER);
    const first = sockets.latest();
    act(() => first.open());
    replay(first, PLANNER, { earlier: "old host", frames: [turn("live", 3, 2)] });
    await act(() => pressEarlier(result.current));

    act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    const second = sockets.latest();
    act(() => second.open());
    replay(second, PLANNER, { earlier: "new host" });
    await act(() => pressEarlier(result.current));
    expect(read.mock.calls.map((call) => call[1])).toEqual([
      "old host",
      "page cursor from old host",
    ]);
    expect(result.current.history.control).toMatchObject({ error: true, kind: "page" });

    await act(() => pressEarlier(result.current));
    expect(read.mock.calls.map((call) => call[1])).toEqual([
      "old host",
      "page cursor from old host",
      "new host",
    ]);
    expect(result.current.conversation.messages.map((message) => message.id)).toEqual([
      "start",
      "first page",
      "live",
    ]);
    expect(result.current.history.control).toBeUndefined();
  } finally {
    read.mockRestore();
  }
});

test.each(["press first", "replay first"])(
  "an empty Claude Code restart replay preserves a retryable top (%s)",
  async (order) => {
    const read = spyOn(api, "getAgentStreamHistory")
      .mockRejectedValueOnce(new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER" }))
      .mockResolvedValueOnce({
        frames: Array.from({ length: 10 }, (_, index) => turn(`t${index + 1}`, index + 1, 1)),
        kind: "history",
        session_id: PLANNER,
        v: 1,
      });
    try {
      const { result } = renderStream(PLANNER);
      const first = sockets.latest();
      act(() => first.open());
      responder(first, PLANNER, true);
      replay(first, PLANNER, {
        earlier: "old before t11",
        frames: Array.from({ length: 30 }, (_, index) =>
          turn(`t${index + 11}`, index + 11, index + 11)
        ),
      });

      let socket = first;
      if (order === "replay first") {
        act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
        socket = sockets.latest();
        act(() => socket.open());
        responder(socket, PLANNER, true);
        replay(socket, PLANNER, { earlier: "restarted tail" });
      }
      await act(() => pressEarlier(result.current));
      expect(read.mock.calls.map((call) => call[1])).toEqual(["old before t11"]);
      expect(result.current.history.control).toMatchObject({ error: true, kind: "page" });
      expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(
        Array.from({ length: 30 }, (_, index) => `t${index + 11}`)
      );

      if (order === "press first") {
        responder(socket, PLANNER, true);
        expect(result.current.history.control).toMatchObject({ disabled: true, kind: "page" });
        replay(socket, PLANNER, { earlier: "restarted tail" });
      }
      await act(() => pressEarlier(result.current));
      expect(read.mock.calls.map((call) => call[1])).toEqual(["old before t11", "restarted tail"]);
      expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(
        Array.from({ length: 40 }, (_, index) => `t${index + 1}`)
      );
      expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 1 });

      liveFrame(socket, PLANNER, turn("t41", 41, 41));
      expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(
        Array.from({ length: 41 }, (_, index) => `t${index + 1}`)
      );
      expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 1 });
    } finally {
      read.mockRestore();
    }
  }
);

test("a turn received before the missing first replay stays on the older side of a gap", async () => {
  const read = spyOn(api, "getAgentStreamHistory")
    .mockResolvedValueOnce({
      earlier: "before t3",
      frames: [turn("t3", 3, 1), turn("t4", 4, 1)],
      kind: "history",
      session_id: PLANNER,
      v: 1,
    })
    .mockResolvedValueOnce({
      frames: [turn("t1", 1, 1), turn("t2", 2, 1)],
      kind: "history",
      session_id: PLANNER,
      v: 1,
    });
  try {
    const { result } = renderStream(PLANNER);
    const first = sockets.latest();
    act(() => first.open());
    responder(first, PLANNER, true);
    liveFrame(first, PLANNER, turn("t3", 3, 3));
    expect(result.current.replays).toBe(0);

    act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    const second = sockets.latest();
    act(() => second.open());
    responder(second, PLANNER, true);
    replay(second, PLANNER, {
      earlier: "before t5",
      frames: [turn("t5", 5, 5), turn("t6", 6, 6)],
    });
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["t3", "t5", "t6"]);
    expect(result.current.history.control).toMatchObject({ disabled: false, kind: "page" });
    expect(result.current.history.gaps).toMatchObject([{ beforeMessageId: "t5", kind: "gap" }]);

    await act(() => {
      const gap = result.current.history.gaps[0];
      if (gap?.kind !== "gap") throw new Error("expected an inline history control");
      return gap.load();
    });
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
      "t3",
      "t4",
      "t5",
      "t6",
    ]);
    expect(result.current.history.gaps).toEqual([]);

    await act(() => pressEarlier(result.current));
    expect(read.mock.calls.map((call) => call[1])).toEqual(["before t5", "before t3"]);
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
      "t1",
      "t2",
      "t3",
      "t4",
      "t5",
      "t6",
    ]);
    expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 2 });
  } finally {
    read.mockRestore();
  }
});

test("a top press reads on past a page with no turn and shows an error only for a failed read", async () => {
  type Page = Awaited<ReturnType<typeof api.getAgentStreamHistory>>;
  const page = (earlier: string, frames: AgentStreamFrame[]): Page => ({
    earlier,
    frames,
    kind: "history",
    session_id: PLANNER,
    v: 1,
  });
  const listed: AgentStreamFrame = {
    kind: "tool-result",
    result: { at: 2, isError: false, output: "listed", toolCallId: "list", toolName: "bash" },
    seq: AGENT_STREAM_TRANSCRIPT_SEQ,
    v: 1,
  };
  const older = turn("t2", 2, AGENT_STREAM_TRANSCRIPT_SEQ);
  const continuation = Promise.withResolvers<Page>();
  const read = spyOn(api, "getAgentStreamHistory")
    .mockResolvedValueOnce(page("before list", [listed]))
    .mockReturnValueOnce(continuation.promise)
    .mockResolvedValueOnce(page("before t1", [older]))
    .mockRejectedValueOnce(new ApiError(503, { code: "STREAM_UNAVAILABLE" }));
  try {
    const { result } = renderStream(PLANNER);
    const socket = sockets.latest();
    act(() => socket.open());
    replay(socket, PLANNER, { earlier: "before t3", frames: [turn("t3", 3, 3), turn("t4", 4, 4)] });
    const ids = () => result.current.conversation.messages.map(({ id }) => id);
    const shownAtKeepPlace: number[] = [];
    const control = result.current.history.control;
    if (control?.kind !== "page" || control.disabled) throw new Error("no earlier turns to load");
    await act(() => control.load(() => shownAtKeepPlace.push(ids().length)));
    await act(async () => {});
    expect(read.mock.calls.map((call) => call[1])).toEqual(["before t3", "before list"]);
    expect(result.current.history.control).toMatchObject({
      disabled: true,
      error: false,
      kind: "page",
    });

    await act(async () => continuation.resolve(page("before t2", [older])));
    expect(shownAtKeepPlace).toEqual([2, 2]);
    expect(ids()).toEqual(["t2", "t3", "t4"]);
    expect(result.current.history.control).toMatchObject({
      disabled: false,
      error: false,
      kind: "page",
    });
    await act(async () => {});
    expect(read).toHaveBeenCalledTimes(2);

    await act(() => pressEarlier(result.current));
    await act(async () => {});
    expect(read.mock.calls.map((call) => call[1])).toEqual([
      "before t3",
      "before list",
      "before t2",
      "before t1",
    ]);
    expect(result.current.history.control).toMatchObject({
      disabled: false,
      error: true,
      kind: "page",
    });
    expect(ids()).toEqual(["t2", "t3", "t4"]);
  } finally {
    read.mockRestore();
  }
});

test("a replay that starts after every turn the view kept leaves the turns between reachable", async () => {
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: [turn("t1", 1, 1), turn("t2", 2, 1), turn("t3", 3, 1)],
    kind: "history",
    session_id: PLANNER,
    v: 1,
  } satisfies AgentStreamHistoryPage);
  try {
    const { result } = renderStream(PLANNER);
    const first = sockets.latest();
    act(() => first.open());
    replay(first, PLANNER, { earlier: null, frames: [turn("t1", 1, 2)] });
    expect(result.current.history.control).toBeUndefined();

    act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    const second = sockets.latest();
    act(() => second.open());
    replay(second, PLANNER, { earlier: "before t4", frames: [turn("t4", 4, 5)] });
    expect(result.current.conversation.messages.map((message) => message.id)).toEqual(["t1", "t4"]);
    expect(result.current.history.gaps[0]).toMatchObject({ kind: "gap" });

    await act(() => {
      const gap = result.current.history.gaps[0];
      if (gap?.kind !== "gap") throw new Error("no gap to load");
      return gap.load();
    });
    expect(read).toHaveBeenCalledWith(PLANNER, "before t4", expect.any(AbortSignal));
    expect(result.current.conversation.messages.map((message) => message.id)).toEqual([
      "t1",
      "t2",
      "t3",
      "t4",
    ]);
  } finally {
    read.mockRestore();
  }
});

test("a cursorless replay after an outage keeps both sets of turns with a notice between them", async () => {
  const read = spyOn(api, "getAgentStreamHistory").mockRejectedValue(
    new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER" })
  );
  try {
    const { result } = renderStream(PLANNER);
    const first = sockets.latest();
    act(() => first.open());
    await act(async () => replay(first, PLANNER, { frames: [turn("kept", 1, 1)] }));
    expect(result.current.history).toEqual({
      control: { kind: "unavailable" },
      gaps: [],
      pages: 0,
    });

    act(() => first.restart());
    await waitFor(() => expect(sockets.latest()).not.toBe(first));
    const second = sockets.latest();
    act(() => second.open());
    responder(second, PLANNER, true);
    liveFrame(second, PLANNER, turn("live before replay", 5, 6));
    await act(async () => replay(second, PLANNER, { frames: [turn("new start", 4, 5)] }));
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
      "kept",
      "new start",
      "live before replay",
    ]);
    expect(result.current.history).toEqual({
      control: { kind: "unavailable" },
      gaps: [{ beforeMessageId: "new start", kind: "unavailable" }],
      pages: 0,
    });
    expect(read.mock.calls.map((call) => call[1])).toEqual(["probe", "probe"]);
  } finally {
    read.mockRestore();
  }
});

test("a metadata-only reconnect marks the first new live turn and a replacement chain clears the gap", () => {
  const { result } = renderStream(PLANNER);
  const first = sockets.latest();
  act(() => first.open());
  replay(first, PLANNER, {
    conversation: chain("old", 1),
    earlier: null,
    frames: [turn("oldest kept", 1, 2), turn("newest kept", 2, 3)],
  });

  act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
  const second = sockets.latest();
  act(() => second.open());
  responder(second, PLANNER, true);
  const context = { contextWindow: 100, kind: "context", seq: 4, tokens: 50, v: 1 } as const;
  replay(second, PLANNER, { frames: [context] });
  expect(result.current.conversation.context).toEqual(context);
  expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
    "oldest kept",
    "newest kept",
  ]);
  expect(result.current.history.gaps).toEqual([]);

  liveFrame(second, PLANNER, turn("first new live", 5, 5));
  expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
    "oldest kept",
    "newest kept",
    "first new live",
  ]);
  expect(result.current.history.gaps).toEqual([
    { beforeMessageId: "first new live", kind: "unavailable" },
  ]);

  const replacement = chain("new", 6, true);
  liveFrame(second, PLANNER, replacement);
  replay(second, PLANNER, { conversation: replacement, earlier: null });
  liveFrame(second, PLANNER, turn("new chain live", 7, 7));
  expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["new chain live"]);
  expect(result.current.history.gaps).toEqual([]);
});

test("a failed native restore leaves a pageable gap before the first new live turn", async () => {
  const lastPage = Promise.withResolvers<Awaited<ReturnType<typeof api.getAgentStreamHistory>>>();
  const read = spyOn(api, "getAgentStreamHistory")
    .mockRejectedValueOnce(new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER" }))
    .mockResolvedValueOnce({
      earlier: "before t6",
      frames: [turn("t6", 6, 1)],
      kind: "history",
      session_id: PLANNER,
      v: 1,
    })
    .mockReturnValueOnce(lastPage.promise);
  try {
    const { result } = renderStream(PLANNER);
    const first = sockets.latest();
    act(() => first.open());
    replay(first, PLANNER, { earlier: null, frames: [turn("t1", 1, 1), turn("t2", 2, 2)] });

    act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    const second = sockets.latest();
    act(() => second.open());
    responder(second, PLANNER, true);
    const failedRestore = {
      earlier: "tail",
      frames: [{ commands: [], kind: "commands", seq: 3, v: 1 }],
    } satisfies Partial<AgentStreamReplay>;
    replay(second, PLANNER, failedRestore);
    replay(second, PLANNER, failedRestore);
    expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 0 });
    expect(read).not.toHaveBeenCalled();

    const live = turn("t5", 5, 5);
    const snapshot = { ...live, message: { ...live.message, streaming: true } };
    liveFrame(second, PLANNER, snapshot);
    expect(result.current.history.gaps).toMatchObject([
      { beforeMessageId: "t5", error: false, kind: "gap" },
    ]);
    await act(async () => {});
    expect(result.current.history.gaps).toMatchObject([
      { beforeMessageId: "t5", error: true, kind: "gap" },
    ]);
    expect(result.current.history.control).toBeUndefined();
    expect(read.mock.calls.map((call) => call[1])).toEqual(["tail"]);
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["t1", "t2", "t5"]);

    responder(second, PLANNER, true);
    replay(second, PLANNER, { earlier: "restored tail", frames: [snapshot] });
    expect(result.current.history.gaps).toMatchObject([
      { beforeMessageId: "t5", error: false, kind: "gap" },
    ]);
    await act(async () => {});
    expect(result.current.history.gaps).toMatchObject([
      { beforeMessageId: "t5", error: false, kind: "gap" },
      { beforeMessageId: "t6", error: false, kind: "gap" },
    ]);
    await act(async () => {
      lastPage.resolve({
        frames: [turn("t2", 2, 1), turn("t3", 3, 1), turn("t4", 4, 1), turn("t5", 5, 1)],
        kind: "history",
        session_id: PLANNER,
        v: 1,
      });
    });
    expect(read.mock.calls.map((call) => call[1])).toEqual(["tail", "restored tail", "before t6"]);
    expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 2 });
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
      "t1",
      "t2",
      "t3",
      "t4",
      "t5",
      "t6",
    ]);
    expect(result.current.conversation.messages.find(({ id }) => id === "t5")).toEqual(
      snapshot.message
    );
  } finally {
    read.mockRestore();
  }
});

test("a history reply in flight is discarded when the view changes session", async () => {
  const page = {
    frames: [turn("planner history", 1, 1)],
    kind: "history",
    session_id: PLANNER,
    v: 1,
  } satisfies AgentStreamHistoryPage;
  const answer = Promise.withResolvers<typeof page>();
  const read = spyOn(api, "getAgentStreamHistory").mockReturnValue(answer.promise);
  try {
    const { result, rerender } = renderStream(PLANNER);
    const socket = sockets.latest();
    act(() => socket.open());
    replay(socket, PLANNER, { earlier: "private cursor" });
    let loading: Promise<void> | undefined;
    act(() => {
      loading = pressEarlier(result.current);
    });

    rerender({ id: REVIEWER });
    replay(socket, REVIEWER, { earlier: null, frames: [turn("reviewer", 2, 1)] });
    expect(read.mock.calls[0]?.[2].aborted).toBe(true);
    await act(async () => {
      answer.resolve(page);
      await loading;
    });
    expect(result.current.conversation.messages.map((message) => message.id)).toEqual(["reviewer"]);
    expect(result.current.history.pages).toBe(0);
  } finally {
    read.mockRestore();
  }
});

test("a same-session notice clears turns and results, cancels a pending page, and uses the new cursor", async () => {
  const fresh = {
    frames: [turn("new history", 1, 1)],
    kind: "history",
    session_id: PLANNER,
    v: 1,
  } satisfies AgentStreamHistoryPage;
  const pending = Promise.withResolvers<typeof fresh>();
  const read = spyOn(api, "getAgentStreamHistory")
    .mockReturnValueOnce(pending.promise)
    .mockResolvedValueOnce(fresh);
  try {
    const { result } = renderStream(PLANNER);
    const socket = sockets.latest();
    act(() => socket.open());
    replay(socket, PLANNER, {
      conversation: chain("old", 10),
      earlier: "old cursor",
      frames: [
        turn("abandoned", 3, 11),
        {
          kind: "tool-result",
          result: {
            at: 4,
            isError: false,
            output: "old output",
            toolCallId: "tool",
            toolName: "read",
          },
          seq: 12,
          v: 1,
        },
      ],
    });
    const oldSubscription = subscription(socket, PLANNER);
    let loading: Promise<void> | undefined;
    act(() => {
      loading = pressEarlier(result.current);
    });

    const notice = chain("new", 20, true);
    liveFrame(socket, PLANNER, notice);
    expect(subscription(socket, PLANNER)).not.toBe(oldSubscription);
    expect(sockets.latest()).toBe(socket);
    expect(read.mock.calls[0]?.[2].aborted).toBe(true);
    expect(result.current.conversation.messages).toEqual([]);
    expect(result.current.conversation.results).toEqual({});
    expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 0 });

    replay(socket, PLANNER, {
      conversation: notice,
      earlier: "fresh cursor",
      frames: [turn("new tail", 2, 21)],
    });
    liveFrame(socket, PLANNER, turn("queued old live turn", 4, 19));
    liveFrame(socket, PLANNER, chain("old", 10, true));
    await act(async () => {
      pending.resolve({ ...fresh, frames: [turn("abandoned history", 1, 1)] });
      await loading;
    });
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["new tail"]);
    await act(() => pressEarlier(result.current));
    expect(read.mock.calls.map((call) => call[1])).toEqual(["old cursor", "fresh cursor"]);
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
      "new history",
      "new tail",
    ]);
    expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 1 });
  } finally {
    read.mockRestore();
  }
});

test.each([true, false])("a duplicate page needs coverage to clear a gap (%j)", async (covered) => {
  const frames = Array.from({ length: 5 }, (_, i) => turn(`t${i + 1}`, i + 1, i + 1));
  const read = spyOn(api, "getAgentStreamHistory").mockResolvedValue({
    frames: covered ? frames : frames.slice(-1),
    kind: "history",
    session_id: PLANNER,
    v: 1,
  });
  try {
    const { result } = renderStream(PLANNER);
    const first = sockets.latest();
    act(() => first.open());
    replay(first, PLANNER, { earlier: null, frames: frames.slice(0, 4) });

    act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    const second = sockets.latest();
    act(() => second.open());
    responder(second, PLANNER, true);
    replay(second, PLANNER, { earlier: "tail" });
    liveFrame(second, PLANNER, turn("t5", 5, 5));
    expect(result.current.history.gaps).toMatchObject([
      { beforeMessageId: "t5", error: false, kind: "gap" },
    ]);
    await act(async () => {});
    expect(read.mock.calls.map((call) => call[1])).toEqual(["tail"]);
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual([
      "t1",
      "t2",
      "t3",
      "t4",
      "t5",
    ]);
    if (covered) {
      expect(result.current.history.gaps).toEqual([]);
    } else {
      expect(result.current.history.gaps).toMatchObject([
        { beforeMessageId: "t5", disabled: false, error: true, kind: "gap" },
      ]);
    }
  } finally {
    read.mockRestore();
  }
});

test("a retry of a gap whose read reached the first record asks for a replay that closes it", async () => {
  type Page = Awaited<ReturnType<typeof api.getAgentStreamHistory>>;
  const page = (earlier: string | undefined, frames: AgentStreamFrame[]): Page => ({
    ...(earlier !== undefined && { earlier }),
    frames,
    kind: "history",
    session_id: PLANNER,
    v: 1,
  });
  const result1 = (seq: number): AgentStreamFrame => ({
    kind: "tool-result",
    result: { at: 3, isError: false, output: "r1 output", toolCallId: "r1", toolName: "read" },
    seq,
    v: 1,
  });
  const stored = result1(AGENT_STREAM_TRANSCRIPT_SEQ);
  const pages: Partial<Record<string, Page>> = {
    "before r1": page(undefined, [
      turn("t1", 1, AGENT_STREAM_TRANSCRIPT_SEQ),
      turn("t2", 2, AGENT_STREAM_TRANSCRIPT_SEQ),
    ]),
    "before t3": page("before r1", [stored]),
  };
  const tail = Promise.withResolvers<Page>();
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(async (_session, before) => {
    if (before === "tail") return tail.promise;
    const answer = pages[before];
    if (answer === undefined) throw new Error(`no page before ${before}`);
    return answer;
  });
  try {
    const { result } = renderStream(PLANNER);
    const socket = sockets.latest();
    act(() => socket.open());
    responder(socket, PLANNER, true);
    liveFrame(socket, PLANNER, turn("t2", 2, 2));
    liveFrame(socket, PLANNER, result1(3));
    replay(socket, PLANNER, { earlier: "tail" });
    let press: Promise<void> | undefined;
    act(() => {
      press = pressEarlier(result.current);
    });
    liveFrame(socket, PLANNER, turn("t3", 4, 4));
    await act(async () => {
      tail.resolve(page("before r1", [stored]));
      await press;
    });
    await settleReads();
    const ids = () => result.current.conversation.messages.map(({ id }) => id);
    expect(read.mock.calls.map((call) => call[1])).toEqual(["tail", "before r1"]);
    expect(ids()).toEqual(["t1", "t2", "t3"]);
    expect(result.current.history).toMatchObject({
      control: undefined,
      gaps: [{ beforeMessageId: "t3", error: true, kind: "gap" }],
    });

    const sub = subscription(socket, PLANNER);
    await act(() => {
      const gap = result.current.history.gaps[0];
      if (gap?.kind !== "gap") throw new Error("expected an inline history control");
      return gap.load();
    });
    await act(async () => {});
    expect(read.mock.calls.map((call) => call[1])).toEqual(["tail", "before r1", "before r1"]);
    expect(result.current.history.gaps).toMatchObject([
      { beforeMessageId: "t3", error: true, kind: "gap" },
    ]);
    expect(subscription(socket, PLANNER)).not.toBe(sub);

    responder(socket, PLANNER, true);
    replay(socket, PLANNER, { earlier: "before t3", frames: [turn("t3", 4, 4)] });
    await settleReads();
    expect(read.mock.calls.map((call) => call[1])).toEqual([
      "tail",
      "before r1",
      "before r1",
      "before t3",
      "before r1",
    ]);
    expect(ids()).toEqual(["t1", "t2", "t3"]);
    expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 5 });
  } finally {
    read.mockRestore();
  }
});

test("the button for earlier messages works while a gap's own read waits for its start", async () => {
  const frames = Array.from({ length: 10 }, (_, i) => turn(`t${i + 1}`, i + 1, i + 1));
  const read = spyOn(api, "getAgentStreamHistory").mockReturnValue(
    Promise.withResolvers<HistoryAnswer>().promise
  );
  const { promise: start, resolve: grant } = Promise.withResolvers<number>();
  limitBackgroundReads({ claim: () => start });
  const asked = () => read.mock.calls.map((call) => call[1]);
  try {
    const { result, unmount } = renderStream(PLANNER);
    const first = sockets.latest();
    act(() => first.open());
    replay(first, PLANNER, { earlier: "before t5", frames: frames.slice(4, 6) });
    act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    const second = sockets.latest();
    act(() => second.open());
    responder(second, PLANNER, true);
    replay(second, PLANNER, { earlier: "before t9", frames: frames.slice(8) });
    await settleReads();
    expect(asked()).toEqual([]);

    act(() => void pressEarlier(result.current));
    expect(asked()).toEqual(["before t5"]);
    await act(async () => grant(1));
    await settleReads();
    expect(asked()).toEqual(["before t5"]);
    unmount();
  } finally {
    limitBackgroundReads(undefined);
    read.mockRestore();
  }
});

test("the later pages of a gap that a person loads by its line wait for no start", async () => {
  const frames = Array.from({ length: 10 }, (_, i) => turn(`t${i + 1}`, i + 1, i + 1));
  const read = spyOn(api, "getAgentStreamHistory")
    .mockRejectedValueOnce(new ApiError(503, { code: "STREAM_UNAVAILABLE" }))
    .mockResolvedValueOnce(historyPage("before t8", frames.slice(7, 8)))
    .mockReturnValue(Promise.withResolvers<HistoryAnswer>().promise);
  let starts = 1;
  limitBackgroundReads({
    claim: () => {
      starts -= 1;
      return starts < 0 ? Promise.withResolvers<number>().promise : Promise.resolve(1);
    },
  });
  const asked = () => read.mock.calls.map((call) => call[1]);
  try {
    const { result, unmount } = renderStream(PLANNER);
    const first = sockets.latest();
    act(() => first.open());
    replay(first, PLANNER, { earlier: "before t5", frames: frames.slice(4, 6) });
    act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    const second = sockets.latest();
    act(() => second.open());
    responder(second, PLANNER, true);
    replay(second, PLANNER, { earlier: "before t9", frames: frames.slice(8) });
    await settleReads();
    expect(asked()).toEqual(["before t9"]);

    await act(async () => {
      const gap = result.current.history.gaps.find(({ kind }) => kind === "gap");
      if (gap?.kind !== "gap") throw new Error("expected an inline history control");
      await gap.load();
    });
    await settleReads();
    expect(asked()).toEqual(["before t9", "before t9", "before t8"]);
    unmount();
  } finally {
    limitBackgroundReads(undefined);
    read.mockRestore();
  }
});

test.each<[string, () => Promise<HistoryAnswer>]>([
  ["finds no page", () => Promise.reject(new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER" }))],
  ["reaches the first record", () => Promise.resolve(historyPage(undefined, [turn("t8", 8, 8)]))],
])(
  "the page of the replay that a person's retry asks for waits for no start, when the retry %s",
  async (_end, retried) => {
    const frames = Array.from({ length: 12 }, (_, i) => turn(`t${i + 1}`, i + 1, i + 1));
    const read = spyOn(api, "getAgentStreamHistory")
      .mockRejectedValueOnce(new ApiError(503, { code: "STREAM_UNAVAILABLE" }))
      .mockImplementationOnce(retried)
      .mockReturnValue(Promise.withResolvers<HistoryAnswer>().promise);
    let starts = 1;
    limitBackgroundReads({
      claim: () => {
        starts -= 1;
        return starts < 0 ? Promise.withResolvers<number>().promise : Promise.resolve(1);
      },
    });
    const asked = () => read.mock.calls.map((call) => call[1]);
    try {
      const { result, unmount } = renderStream(PLANNER);
      const first = sockets.latest();
      act(() => first.open());
      replay(first, PLANNER, { earlier: "before t5", frames: frames.slice(4, 6) });
      act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
      const second = sockets.latest();
      act(() => second.open());
      responder(second, PLANNER, true);
      replay(second, PLANNER, { earlier: "before t9", frames: frames.slice(8) });
      await settleReads();
      expect(asked()).toEqual(["before t9"]);

      await act(async () => {
        const gap = result.current.history.gaps.find(({ kind }) => kind === "gap");
        if (gap?.kind !== "gap") throw new Error("expected an inline history control");
        await gap.load();
      });
      responder(second, PLANNER, true);
      replay(second, PLANNER, { earlier: "before t11", frames: frames.slice(10) });
      await settleReads();
      expect(asked()).toEqual(["before t9", "before t9", "before t11"]);

      responder(second, PLANNER, true);
      replay(second, PLANNER, { earlier: "before t12", frames: frames.slice(11) });
      await settleReads();
      expect(asked()).toEqual(["before t9", "before t9", "before t11"]);
      unmount();
    } finally {
      limitBackgroundReads(undefined);
      read.mockRestore();
    }
  }
);

test("an expired top press resubscribes despite an inline gap and the replay restarts both walks", async () => {
  const frames = Array.from({ length: 10 }, (_, i) => turn(`t${i + 1}`, i + 1, i + 1));
  const read = spyOn(api, "getAgentStreamHistory")
    .mockRejectedValueOnce(new ApiError(503, { code: "STREAM_UNAVAILABLE" }))
    .mockRejectedValueOnce(new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER" }))
    .mockResolvedValueOnce({
      earlier: "new before t5",
      frames: frames.slice(4, 8),
      kind: "history",
      session_id: PLANNER,
      v: 1,
    })
    .mockResolvedValueOnce({
      frames: frames.slice(0, 4),
      kind: "history",
      session_id: PLANNER,
      v: 1,
    });
  try {
    const { result } = renderStream(PLANNER);
    const first = sockets.latest();
    act(() => first.open());
    replay(first, PLANNER, { earlier: "old before t5", frames: frames.slice(4, 6) });

    act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    const second = sockets.latest();
    act(() => second.open());
    const sub = subscription(second, PLANNER);
    responder(second, PLANNER, true);
    await act(async () =>
      replay(second, PLANNER, { earlier: "old before t9", frames: frames.slice(8) })
    );
    expect(result.current.history.gaps).toMatchObject([
      { beforeMessageId: "t9", error: true, kind: "gap" },
    ]);

    await act(() => pressEarlier(result.current));
    expect(read.mock.calls.map((call) => call[1])).toEqual(["old before t9", "old before t5"]);
    expect(subscription(second, PLANNER)).not.toBe(sub);
    responder(second, PLANNER, true);
    await act(async () =>
      replay(second, PLANNER, { earlier: "new before t9", frames: frames.slice(8) })
    );
    expect(result.current.history.gaps).toEqual([]);
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(
      frames.slice(4).map(({ message }) => message.id)
    );

    await act(() => pressEarlier(result.current));
    expect(read.mock.calls.map((call) => call[1])).toEqual([
      "old before t9",
      "old before t5",
      "new before t9",
      "new before t5",
    ]);
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(
      frames.map(({ message }) => message.id)
    );
    expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 2 });
  } finally {
    read.mockRestore();
  }
});

type HistoryAnswer = Awaited<ReturnType<typeof api.getAgentStreamHistory>>;

function historyPage(earlier: string | undefined, frames: AgentStreamFrame[]): HistoryAnswer {
  return {
    ...(earlier !== undefined && { earlier }),
    frames,
    kind: "history",
    session_id: PLANNER,
    v: 1,
  };
}

function toolResults(first: number, last: number): AgentStreamFrame[] {
  return Array.from({ length: last - first + 1 }, (_, offset): AgentStreamFrame => {
    const at = 20_010 + first + offset;
    const id = `r${first + offset}`;
    return {
      kind: "tool-result",
      result: { at, isError: false, output: id, toolCallId: id, toolName: "bash" },
      seq: at,
      v: 1,
    };
  });
}

test("a relay ended frame stops the read and drops what the connection proved", async () => {
  const u10 = turn("u10", 10_000, 10_000);
  const a20 = turn("a20", 20_000, 20_000);
  const steered = turn("U", 20_005, 20_071);
  const a100 = turn("a100", 100_000, 100_000);
  const stopped = Promise.withResolvers<HistoryAnswer>();
  const delivered = Promise.withResolvers<HistoryAnswer>();
  const read = spyOn(api, "getAgentStreamHistory")
    .mockReturnValueOnce(stopped.promise)
    .mockResolvedValueOnce(historyPage("before:r22", toolResults(22, 39)))
    .mockReturnValueOnce(delivered.promise);
  try {
    const { result } = renderStream(PLANNER);
    const socket = sockets.latest();
    act(() => socket.open());
    const ended = () =>
      act(() =>
        socket.receive({ type: "ended", sub: subscription(socket, PLANNER), reason: "behind" })
      );
    const resubscribed = () => {
      responder(socket, PLANNER, true);
      replay(socket, PLANNER, { earlier: "before:r40", frames: [...toolResults(40, 60), a100] });
    };
    const ids = () => result.current.conversation.messages.map(({ id }) => id);
    responder(socket, PLANNER, true);
    replay(socket, PLANNER, { earlier: null, frames: [u10, a20, ...toolResults(1, 39)] });
    expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 0 });

    ended();
    resubscribed();
    const line = { beforeMessageId: "a100", error: false, kind: "gap" };
    expect(result.current.history.gaps).toMatchObject([line]);
    await settleReads();
    expect(read.mock.calls.map((call) => call[1])).toEqual(["before:r40"]);

    ended();
    expect(read.mock.calls[0]?.[2]?.aborted).toBe(true);
    await act(async () => stopped.resolve(historyPage("before:r22", toolResults(22, 39))));
    expect(result.current.history.pages).toBe(0);

    resubscribed();
    await settleReads();
    expect(read.mock.calls.map((call) => call[1])).toEqual([
      "before:r40",
      "before:r40",
      "before:r22",
    ]);
    expect(result.current.history).toMatchObject({ gaps: [{ ...line, disabled: true }], pages: 1 });
    expect(ids()).toEqual(["u10", "a20", "a100"]);

    await act(async () =>
      delivered.resolve(historyPage("before:a20", [a20, steered, ...toolResults(1, 21)]))
    );
    expect(ids()).toEqual(["u10", "a20", "U", "a100"]);
    expect(result.current.history).toEqual({ control: undefined, gaps: [], pages: 2 });
  } finally {
    read.mockRestore();
  }
});

test("a press of a pending top control reads on through pages of tool results to a turn, with no error", async () => {
  const u10 = turn("u10", 10_000, AGENT_STREAM_TRANSCRIPT_SEQ);
  const a20 = turn("a20", 20_000, 20_000);
  const continuation = Promise.withResolvers<HistoryAnswer>();
  const read = spyOn(api, "getAgentStreamHistory")
    .mockResolvedValueOnce(historyPage("before:r22", toolResults(22, 39)))
    .mockReturnValueOnce(continuation.promise)
    .mockResolvedValueOnce(historyPage("before:u10", [u10, a20]));
  try {
    const { result } = renderStream(PLANNER);
    const socket = sockets.latest();
    act(() => socket.open());
    responder(socket, PLANNER, true);
    liveFrame(socket, PLANNER, a20);
    replay(socket, PLANNER, { earlier: "before:r40", frames: toolResults(40, 60) });
    expect(result.current.history).toMatchObject({
      control: { disabled: false, error: false, kind: "page" },
      gaps: [],
    });

    await act(() => pressEarlier(result.current));
    await settleReads();
    expect(read.mock.calls.map((call) => call[1])).toEqual(["before:r40", "before:r22"]);
    expect(result.current.history.control).toMatchObject({
      disabled: true,
      error: false,
      kind: "page",
    });

    await act(async () => continuation.resolve(historyPage("before:r1", toolResults(1, 21))));
    await settleReads();
    expect(read.mock.calls.map((call) => call[1])).toEqual([
      "before:r40",
      "before:r22",
      "before:r1",
    ]);
    expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["u10", "a20"]);
    expect(result.current.history).toMatchObject({
      control: { disabled: false, error: false, kind: "page" },
      gaps: [],
      pages: 3,
    });
  } finally {
    read.mockRestore();
  }
});

function spyOnCursorsGoingRound(first: string) {
  const pages: Partial<Record<string, HistoryAnswer>> = {
    [first]: historyPage("A", toolResults(1, 1)),
    A: historyPage("B", toolResults(2, 2)),
    B: historyPage("A", toolResults(3, 3)),
  };
  return spyOn(api, "getAgentStreamHistory").mockImplementation(async (_session, before) => {
    const answer = pages[before];
    if (answer === undefined) throw new Error(`no page before ${before}`);
    return answer;
  });
}

test("a press whose pages go round two cursors stops at the repeat with an error", async () => {
  const read = spyOnCursorsGoingRound("before t3");
  try {
    const { result } = renderStream(PLANNER);
    const socket = sockets.latest();
    act(() => socket.open());
    replay(socket, PLANNER, { earlier: "before t3", frames: [turn("t3", 30_000, 30_000)] });
    await act(() => pressEarlier(result.current));
    await settleReads();
    expect(read.mock.calls.map((call) => call[1])).toEqual(["before t3", "A", "B"]);
    expect(result.current.history.control).toMatchObject({
      disabled: false,
      error: true,
      kind: "page",
    });
  } finally {
    read.mockRestore();
  }
});

test("a line's automatic reads stop at a repeated cursor, and a retry press asks for one fresh replay", async () => {
  const read = spyOnCursorsGoingRound("before t9");
  try {
    const { result } = renderStream(PLANNER);
    const first = sockets.latest();
    act(() => first.open());
    replay(first, PLANNER, { earlier: null, frames: [turn("t1", 10_000, 10_000)] });
    act(() => first.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
    const second = sockets.latest();
    act(() => second.open());
    responder(second, PLANNER, true);
    replay(second, PLANNER, { earlier: "before t9", frames: [turn("t9", 90_000, 90_000)] });
    await settleReads();
    expect(read.mock.calls.map((call) => call[1])).toEqual(["before t9", "A", "B"]);
    expect(result.current.history.gaps).toMatchObject([
      { beforeMessageId: "t9", disabled: false, error: true, kind: "gap" },
    ]);

    const sub = subscription(second, PLANNER);
    await act(() => {
      const gap = result.current.history.gaps[0];
      if (gap?.kind !== "gap") throw new Error("expected an inline history control");
      return gap.load();
    });
    await settleReads();
    expect(read.mock.calls.map((call) => call[1])).toEqual(["before t9", "A", "B", "B", "A"]);
    expect(result.current.history.gaps).toMatchObject([
      { beforeMessageId: "t9", error: true, kind: "gap" },
    ]);
    expect(subscription(second, PLANNER)).not.toBe(sub);
  } finally {
    read.mockRestore();
  }
});

test("a pending line stands across a responder with no replay, and the next live turn draws it as a line", () => {
  const { result } = renderStream(PLANNER);
  const socket = sockets.latest();
  act(() => socket.open());
  responder(socket, PLANNER, true);
  replay(socket, PLANNER, { earlier: null, frames: [turn("t1", 1, 1), turn("t2", 2, 2)] });
  responder(socket, PLANNER, true);
  replay(socket, PLANNER, { earlier: "tail", frames: [] });
  expect(result.current.history.gaps).toEqual([]);

  responder(socket, PLANNER, true);
  liveFrame(socket, PLANNER, turn("t5", 5, 5));
  expect(result.current.conversation.messages.map(({ id }) => id)).toEqual(["t1", "t2", "t5"]);
  expect(result.current.history.gaps).toMatchObject([
    { beforeMessageId: "t5", error: false, kind: "gap" },
  ]);
});
