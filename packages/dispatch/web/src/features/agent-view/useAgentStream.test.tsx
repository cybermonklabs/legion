import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import type {
  AgentStreamFrame,
  AgentStreamHistoryPage,
  AgentStreamReplay,
} from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import {
  errorFrame,
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
  snapshotFrame,
} from "../../__tests__/live-socket-harness";
import { ApiError, api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import type { DeliveryLiveBody, DeliveryLiveView } from "../../api/types";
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

/** `useAgentStream` on the tab's socket, watching the session `rerender` names. `onRender` is
 *  told each time the hook's component renders. */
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

/** The id of `session`'s live view subscription, as the page last sent it on `socket`. */
function subscription(socket: FakeLiveSocket, session: string): string {
  const sent = socket
    .subscribes()
    .filter((frame) => frame.view.kind === "agent" && frame.view.session_id === session)
    .at(-1);
  if (sent === undefined) throw new Error(`no live view of ${session} was subscribed`);
  return sent.sub;
}

/** The replay Dispatch passes on after a subscription. */
function replay(
  socket: FakeLiveSocket,
  session: string,
  data: Partial<AgentStreamReplay> = { earlier: null }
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

function turn(id: string, at: number, seq: number): AgentStreamFrame {
  return {
    kind: "message",
    message: { at, id, parts: [{ text: id, type: "text" }], role: "user", streaming: false },
    seq,
    v: 1,
  };
}

function pressEarlier(stream: AgentStreamState): Promise<void> {
  const control = stream.history.control;
  if (control?.kind !== "page" || control.disabled) throw new Error("no earlier turns to load");
  return control.load(() => {});
}

/** Dispatch passing on the relay's answer to whether `session` answers on its control subject. */
function responder(socket: FakeLiveSocket, session: string, responding: boolean): void {
  act(() =>
    socket.receive({
      type: "agent",
      sub: subscription(socket, session),
      event: "responder",
      data: { responding, v: 1 },
    })
  );
}

// `replays` is what tells the transcript it was rebuilt, so it counts the first subscription's
// replay and the one that follows each time the socket sends the subscription again - here after
// Dispatch rotated the socket at its age, which the page answers by reopening at once.
test("rotation counts each replay and keeps turns and metadata that the new replay omits", () => {
  const { result } = renderStream(PLANNER);
  const first = sockets.latest();
  act(() => first.open());
  expect(result.current.replays).toBe(0);

  const commands = [{ name: "compact", source: "builtin" }] as const;
  replay(first, PLANNER, {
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
});

// The hook watches the session it is given now: another id lets the old subscription go and sends
// one for the new session, whose view starts over - nothing heard, nothing refused - so a session
// Dispatch refused reads as connecting again when the page comes back to it.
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

// The relay's word that nobody answers the session's control subject is a status of its own, and
// the session speaking again - any frame, or a later answer of `true` - takes it back to live
// without a reconnect. A lost socket outranks it, and a refusal outranks everything.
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

  // Refused, the view lets its subscription go and the socket, holding nothing else, closes a
  // microtask later: the act awaits that too.
  await act(async () =>
    second.receive(
      errorFrame(subscription(second, PLANNER), "STREAM_UNAVAILABLE", "the relay is down")
    )
  );
  expect(result.current).toMatchObject({ responding: false, status: "unavailable" });
});

// The socket's state also carries what the delivery pages show - the last change time, how long
// it has been lost - which moves with every delivery delta. The live view reads only whether the
// socket is connected, so none of that re-renders it.
test("a change to the socket's state other than its connection re-renders nothing", () => {
  let renders = 0;
  renderStream(PLANNER, () => {
    renders += 1;
  });
  const socket = sockets.latest();
  act(() => socket.open());
  const live = liveSocketFor(queryClient);
  const view = {
    kind: "timeline",
    query: "",
    window: { preset: 28 },
  } satisfies DeliveryLiveView;
  void live.subscribe(["delivery", "timeline", view], view);
  const before = renders;

  act(() =>
    socket.receive(
      snapshotFrame(socket.subscribed("timeline").sub, {} as DeliveryLiveBody, {
        changedAt: "2026-10-24T10:00:00Z",
      })
    )
  );
  expect(live.state().changedAt).toBe("2026-10-24T10:00:00Z");
  expect(renders).toBe(before);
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
    await act(async () => replay(socket, PLANNER, {}));
    expect(read).toHaveBeenCalledWith(PLANNER, "probe", expect.any(AbortSignal));
    expect(result.current.history.control).toBeUndefined();
    expect(result.current.status).toBe("live");
  } finally {
    read.mockRestore();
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
