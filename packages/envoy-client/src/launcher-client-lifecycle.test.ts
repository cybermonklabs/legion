import { afterEach, describe, expect, jest, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { getEventListeners } from "node:events";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import fixtureData from "../../contracts/fixtures/launcher/lines.json";
import {
  type ConversationState,
  ConversationWatcher,
  createLauncherClient,
  LauncherSocket,
  type LauncherWireLine,
  requestStop,
  TurnDelivery,
} from "./launcher-client";
import { setup, until } from "./launcher-client-test-support";

function pendingSize(socket: LauncherSocket): number {
  const internal = socket as unknown as { pending: Map<string, unknown> };
  return internal.pending.size;
}

function streamsSize(socket: LauncherSocket): number {
  const internal = socket as unknown as { streams: Map<string, unknown> };
  return internal.streams.size;
}

describe("lifetime cleanup", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("cancel active delivery settles and cleans pending", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const ac = new AbortController();
    let aborted = 0;
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-active",
      blocks: [{ type: "text", text: "test" }],
      signal: ac.signal,
      onConfirmed() {},
      onBusy() {},
      onRefused() {},
      onError() {},
      onAborted() {
        aborted++;
      },
    });
    let settled = false;
    const op = delivery.request().finally(() => {
      settled = true;
    });
    await env.received();
    ac.abort();
    const { promise: deadline, resolve: trip } = Promise.withResolvers<string>();
    const timer = setTimeout(() => trip("hung"), 500);
    const result = await Promise.race([op.then(() => "settled"), deadline]);
    clearTimeout(timer);
    expect(result).toBe("settled");
    expect(settled).toBe(true);
    expect(aborted).toBe(1);
    expect(pendingSize(socket)).toBe(0);
    socket.destroy();
  });

  test("cancel reconnecting delivery settles and cleans pending", async () => {
    const socketPath = `/tmp/nonexistent-${randomUUID()}.sock`;
    const { promise: stale, resolve: staleResolve } = Promise.withResolvers<void>();
    const socket = new LauncherSocket(socketPath, {
      onDisconnected() {
        staleResolve();
      },
    });
    let aborted = 0;
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-reconnect",
      blocks: [{ type: "text", text: "test" }],
      onConfirmed() {},
      onBusy() {},
      onRefused() {},
      onError() {},
      onAborted() {
        aborted++;
      },
    });
    const op = delivery.request();
    await stale;
    await until(
      "delivery enters awaiting-turn after disconnect",
      () => delivery.state === "awaiting-turn"
    );
    expect(delivery.state).toBe("awaiting-turn");
    delivery.cancel();
    const { promise: deadline, resolve: trip } = Promise.withResolvers<string>();
    const timer = setTimeout(() => trip("hung"), 500);
    const result = await Promise.race([op.then(() => "settled"), deadline]);
    clearTimeout(timer);
    expect(result).toBe("settled");
    expect(aborted).toBe(1);
    socket.destroy();
  });

  test("stop abort cleans pending entry from socket map", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const ac = new AbortController();
    const p = requestStop(socket, "c1", "t-timeout", ac.signal);
    const req = await env.received();
    ac.abort();
    const answer = await p;
    expect(answer.state).toBe("not-known");
    expect(pendingSize(socket)).toBe(0);
    env.answerTo(req.id as string, { state: "stopped" });
    expect(pendingSize(socket)).toBe(0);
    socket.destroy();
  });

  test("cancel on already-confirmed delivery does not fire onAborted", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    let aborted = 0;
    let confirmed = 0;
    const { promise: done, resolve: onDone } = Promise.withResolvers<void>();
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-terminal",
      blocks: [{ type: "text", text: "test" }],
      onConfirmed() {
        confirmed++;
        onDone();
      },
      onBusy() {},
      onRefused() {},
      onError() {},
      onAborted() {
        aborted++;
      },
    });
    void delivery.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "started", turn: "t-done", proof: "turn" });
    await done;
    expect(delivery.state).toBe("confirmed");
    expect(confirmed).toBe(1);
    delivery.cancel();
    expect(aborted).toBe(0);
    expect(delivery.state).toBe("confirmed");
    socket.destroy();
  });

  test("cancel on already-stopped delivery does not fire onAborted", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    let aborted = 0;
    const { promise: done, resolve: onDone } = Promise.withResolvers<void>();
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-stopped",
      blocks: [{ type: "text", text: "test" }],
      onConfirmed() {},
      onBusy() {},
      onRefused() {
        onDone();
      },
      onError() {},
      onAborted() {
        aborted++;
      },
    });
    void delivery.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "refused", code: "stopped" });
    await done;
    expect(delivery.state).toBe("stopped");
    delivery.cancel();
    expect(aborted).toBe(0);
    socket.destroy();
  });

  test("no conversation subscription leak after stop", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const { promise: got, resolve: onGot } = Promise.withResolvers<void>();
    const states: ConversationState[] = [];
    const watcher = new ConversationWatcher({
      socket,
      onState(s) {
        states.push(s);
        onGot();
      },
      onError() {},
    });
    const req = await env.received();
    env.answerTo(req.id as string, { state: "open", conversation: "c1", cwd: "/w" });
    await got;
    expect(states.length).toBe(1);
    watcher.stop();
    expect(streamsSize(socket)).toBe(0);
    socket.destroy();
  });

  test("settled deliveries do not leak abort listeners", async () => {
    env = setup();
    const ac = new AbortController();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const before = getEventListeners(ac.signal, "abort").length;
    for (let i = 0; i < 50; i++) {
      const done = Promise.withResolvers<void>();
      const delivery = new TurnDelivery({
        socket,
        conversation: "c",
        messageId: `m-${i}`,
        blocks: [{ type: "text", text: "test" }],
        signal: ac.signal,
        onConfirmed() {
          done.resolve();
        },
        onBusy() {},
        onRefused() {},
        onError() {},
        onAborted() {},
      });
      void delivery.request();
      const req = await env.received();
      env.answerTo(req.id as string, { state: "started", turn: `t-${i}`, proof: "turn" });
      await done.promise;
    }
    const after = getEventListeners(ac.signal, "abort").length;
    expect(after).toBe(before);
    socket.destroy();
  });

  test("cancelled delivery removes its abort listener", async () => {
    env = setup();
    const ac = new AbortController();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const before = getEventListeners(ac.signal, "abort").length;
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-cancel",
      blocks: [{ type: "text", text: "test" }],
      signal: ac.signal,
      onConfirmed() {},
      onBusy() {},
      onRefused() {},
      onError() {},
      onAborted() {},
    });
    const op = delivery.request();
    await env.received();
    const during = getEventListeners(ac.signal, "abort").length;
    expect(during).toBe(before + 1);
    delivery.cancel();
    await op;
    const after = getEventListeners(ac.signal, "abort").length;
    expect(after).toBe(before);
    socket.destroy();
  });

  test("aborted signal removes its abort listener", async () => {
    env = setup();
    const ac = new AbortController();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const before = getEventListeners(ac.signal, "abort").length;
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-abort",
      blocks: [{ type: "text", text: "test" }],
      signal: ac.signal,
      onConfirmed() {},
      onBusy() {},
      onRefused() {},
      onError() {},
      onAborted() {},
    });
    const op = delivery.request();
    await env.received();
    ac.abort();
    await op;
    const after = getEventListeners(ac.signal, "abort").length;
    expect(after).toBe(before);
    socket.destroy();
  });

  test("pre-aborted signal adds no listener", () => {
    const ac = new AbortController();
    ac.abort();
    const before = getEventListeners(ac.signal, "abort").length;
    const socket = new LauncherSocket("/tmp/x.sock");
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-pre",
      blocks: [{ type: "text", text: "test" }],
      signal: ac.signal,
      onConfirmed() {},
      onBusy() {},
      onRefused() {},
      onError() {},
      onAborted() {},
    });
    expect(getEventListeners(ac.signal, "abort").length).toBe(before);
    expect(delivery.state).toBe("idle");
    socket.destroy();
  });

  test("watcher stop removes its abort listener", async () => {
    env = setup();
    const ac = new AbortController();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const before = getEventListeners(ac.signal, "abort").length;
    const watcher = new ConversationWatcher({
      socket,
      onState() {},
      onError() {},
      signal: ac.signal,
    });
    const req = await env.received();
    const during = getEventListeners(ac.signal, "abort").length;
    expect(during).toBe(before + 1);
    env.answerTo(req.id as string, { state: "open", conversation: "c1", cwd: "/w" });
    watcher.stop();
    const after = getEventListeners(ac.signal, "abort").length;
    expect(after).toBe(before);
    socket.destroy();
  });

  test("client destroy removes its abort listener", () => {
    const ac = new AbortController();
    const before = getEventListeners(ac.signal, "abort").length;
    const c = createLauncherClient({ socketPath: "/tmp/nonexistent.sock", signal: ac.signal });
    const during = getEventListeners(ac.signal, "abort").length;
    expect(during).toBe(before + 1);
    c.destroy();
    const after = getEventListeners(ac.signal, "abort").length;
    expect(after).toBe(before);
  });

  test("resume after busy reattaches abort listener", async () => {
    env = setup();
    const ac = new AbortController();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const busy = Promise.withResolvers<void>();
    const confirmed = Promise.withResolvers<void>();
    let abortedCount = 0;
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-resume",
      blocks: [{ type: "text", text: "test" }],
      signal: ac.signal,
      onConfirmed() {
        confirmed.resolve();
      },
      onBusy() {
        busy.resolve();
      },
      onRefused() {},
      onError() {},
      onAborted() {
        abortedCount++;
      },
    });
    void delivery.request();
    const req1 = await env.received();
    env.answerTo(req1.id as string, { state: "busy", turn: "t-busy" });
    await busy.promise;
    expect(delivery.state).toBe("busy-waiting");
    const afterBusy = getEventListeners(ac.signal, "abort").length;
    expect(afterBusy).toBe(0);
    delivery.resume();
    const afterResume = getEventListeners(ac.signal, "abort").length;
    expect(afterResume).toBe(1);
    const _req2 = await env.received();
    ac.abort();
    await until("delivery aborted", () => abortedCount > 0);
    expect(abortedCount).toBe(1);
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
    socket.destroy();
  });

  test("abort in gap before resume fires teardown on resume", async () => {
    env = setup();
    const ac = new AbortController();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const busy = Promise.withResolvers<void>();
    let abortedCount = 0;
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-gap",
      blocks: [{ type: "text", text: "test" }],
      signal: ac.signal,
      onConfirmed() {},
      onBusy() {
        busy.resolve();
      },
      onRefused() {},
      onError() {},
      onAborted() {
        abortedCount++;
      },
    });
    void delivery.request();
    const req1 = await env.received();
    env.answerTo(req1.id as string, { state: "busy", turn: "t-gap" });
    await busy.promise;
    expect(delivery.state).toBe("busy-waiting");
    ac.abort();
    expect(abortedCount).toBe(0);
    delivery.resume();
    expect(abortedCount).toBe(1);
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
    socket.destroy();
  });

  test("synchronous abort in onConfirmed does not fire onAborted", async () => {
    env = setup();
    const ac = new AbortController();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    let confirmedCount = 0;
    let abortedCount = 0;
    const done = Promise.withResolvers<void>();
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-sync",
      blocks: [{ type: "text", text: "test" }],
      signal: ac.signal,
      onConfirmed() {
        confirmedCount++;
        ac.abort();
      },
      onBusy() {},
      onRefused() {},
      onError() {},
      onAborted() {
        abortedCount++;
      },
    });
    void delivery.request().then(() => done.resolve());
    const req = await env.received();
    env.answerTo(req.id as string, { state: "started", turn: "t-sync", proof: "turn" });
    await done.promise;
    expect(confirmedCount).toBe(1);
    expect(abortedCount).toBe(0);
    expect(delivery.state).toBe("confirmed");
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
    socket.destroy();
  });

  test("synchronous abort in onBusy does not fire onAborted", async () => {
    env = setup();
    const ac = new AbortController();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    let busyCount = 0;
    let abortedCount = 0;
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-syncbusy",
      blocks: [{ type: "text", text: "test" }],
      signal: ac.signal,
      onConfirmed() {},
      onBusy() {
        busyCount++;
        ac.abort();
      },
      onRefused() {},
      onError() {},
      onAborted() {
        abortedCount++;
      },
    });
    void delivery.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "busy", turn: "t-syncbusy" });
    await until("busy callback fired", () => busyCount > 0);
    expect(busyCount).toBe(1);
    expect(abortedCount).toBe(0);
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
    socket.destroy();
  });

  test("pre-aborted client signal: socket destroyed, no listener", () => {
    const ac = new AbortController();
    ac.abort();
    const before = getEventListeners(ac.signal, "abort").length;
    const c = createLauncherClient({ socketPath: "/tmp/nonexistent.sock", signal: ac.signal });
    expect(c.socket.destroyed).toBe(true);
    expect(getEventListeners(ac.signal, "abort").length).toBe(before);
    c.destroy();
  });

  test("client signal abort removes its own listener", () => {
    const ac = new AbortController();
    const c = createLauncherClient({ socketPath: "/tmp/nonexistent.sock", signal: ac.signal });
    expect(getEventListeners(ac.signal, "abort").length).toBe(1);
    ac.abort();
    expect(c.socket.destroyed).toBe(true);
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
    c.destroy();
  });

  test("50 retired watchers + 1 live: destroy only stops the live one", async () => {
    env = setup();
    const ac = new AbortController();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    const trackers: Array<{ count: number }> = [];
    for (let i = 0; i < 50; i++) {
      const w = c.watchConversation(() => {});
      await env.received();
      const tracker = { count: 0 };
      const inner = w.stop.bind(w);
      w.stop = () => {
        tracker.count++;
        inner();
      };
      w.stop();
      trackers.push(tracker);
    }
    expect(trackers.every((t) => t.count === 1)).toBe(true);
    const live = c.watchConversation(() => {});
    await env.received();
    let liveStopCount = 0;
    const liveInner = live.stop.bind(live);
    live.stop = () => {
      liveStopCount++;
      liveInner();
    };
    expect(getEventListeners(ac.signal, "abort").length).toBe(2);
    c.destroy();
    expect(liveStopCount).toBe(1);
    expect(trackers.every((t) => t.count === 1)).toBe(true);
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
  });

  test("watch after destroy throws and adds no listener", async () => {
    env = setup();
    const ac = new AbortController();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    const _before = getEventListeners(ac.signal, "abort").length;
    c.destroy();
    expect(() => c.watchConversation(() => {})).toThrow("launcher client destroyed");
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
  });

  test("deliver after destroy rejects", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    c.destroy();
    await expect(c.deliver("c", "m", [{ type: "text", text: "x" }])).rejects.toThrow(
      "launcher client destroyed"
    );
  });

  test("client destroy stops watchers without manual stop", async () => {
    env = setup();
    const ac = new AbortController();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    const _w = c.watchConversation(() => {});
    await env.received();
    expect(getEventListeners(ac.signal, "abort").length).toBe(2);
    c.destroy();
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
    expect(c.socket.destroyed).toBe(true);
  });

  test("client signal abort stops watchers and clears listeners", async () => {
    env = setup();
    const ac = new AbortController();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    const _w = c.watchConversation(() => {});
    await env.received();
    expect(getEventListeners(ac.signal, "abort").length).toBe(2);
    ac.abort();
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
    expect(c.socket.destroyed).toBe(true);
  });

  test("stop from onState callback retires watcher before destroy", async () => {
    env = setup();
    const ac = new AbortController();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    let w: ConversationWatcher;
    let stateCount = 0;
    w = c.watchConversation((_state) => {
      stateCount++;
      w.stop();
    });
    const req = await env.received();
    env.answerTo(req.id as string, { state: "not-open" });
    await until("onState fires", () => stateCount > 0);
    expect(stateCount).toBe(1);
    expect(getEventListeners(ac.signal, "abort").length).toBe(1);
    let reStopCount = 0;
    const inner = w.stop.bind(w);
    w.stop = () => {
      reStopCount++;
      inner();
    };
    c.destroy();
    expect(reStopCount).toBe(0);
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
  });

  test("destroy while waiting for reply settles delivery", async () => {
    env = setup();
    const ac = new AbortController();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    const p = c.deliver("c1", "m-wait", [{ type: "text", text: "x" }]);
    await env.received();
    c.destroy();
    await expect(p).rejects.toThrow();
  });

  test("destroy during reconnect retry clears timers", async () => {
    jest.useFakeTimers();
    const socketPath = `/tmp/nonexistent-${randomUUID()}.sock`;
    const ac = new AbortController();
    const errors: string[] = [];
    const c = createLauncherClient({
      socketPath,
      signal: ac.signal,
      onError(e) {
        errors.push(e.message);
      },
    });
    const _w = c.watchConversation(() => {});
    await turnsUntil("initial connect error", () => errors.length > 0);
    const afterConnect = errors.length;
    jest.advanceTimersByTime(250);
    await turn();
    jest.advanceTimersByTime(250);
    await turn();
    const retries = errors.length - afterConnect;
    expect(retries).toBeGreaterThan(0);
    c.destroy();
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
    const afterDestroy = errors.length;
    jest.advanceTimersByTime(2000);
    await turn();
    expect(errors.length).toBe(afterDestroy);
    jest.useRealTimers();
  });

  test("resume in onBusy callback keeps abort listener", async () => {
    env = setup();
    const ac = new AbortController();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    let busyCount = 0;
    let abortedCount = 0;
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-reenter",
      blocks: [{ type: "text", text: "test" }],
      signal: ac.signal,
      onConfirmed() {},
      onBusy() {
        busyCount++;
        delivery.resume();
      },
      onRefused() {},
      onError() {},
      onAborted() {
        abortedCount++;
      },
    });
    void delivery.request();
    const req1 = await env.received();
    env.answerTo(req1.id as string, { state: "busy", turn: "t-reenter" });
    const _req2 = await env.received();
    expect(busyCount).toBe(1);
    expect(getEventListeners(ac.signal, "abort").length).toBe(1);
    ac.abort();
    await until("delivery aborted", () => abortedCount > 0);
    expect(abortedCount).toBe(1);
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
    socket.destroy();
  });

  test("resume in onRefused-stopped callback keeps abort listener", async () => {
    env = setup();
    const ac = new AbortController();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    let refusedCount = 0;
    let abortedCount = 0;
    const delivery = new TurnDelivery({
      socket,
      conversation: "c",
      messageId: "m-stopped-reenter",
      blocks: [{ type: "text", text: "test" }],
      signal: ac.signal,
      onConfirmed() {},
      onBusy() {},
      onRefused() {
        refusedCount++;
        delivery.resume();
      },
      onError() {},
      onAborted() {
        abortedCount++;
      },
    });
    void delivery.request();
    const req1 = await env.received();
    env.answerTo(req1.id as string, { state: "refused", code: "stopped" });
    const _req2 = await env.received();
    expect(refusedCount).toBe(1);
    expect(getEventListeners(ac.signal, "abort").length).toBe(1);
    ac.abort();
    await until("delivery aborted", () => abortedCount > 0);
    expect(abortedCount).toBe(1);
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
    socket.destroy();
  });

  test("facade deliver: 50 settled calls leave zero listeners on shared signal", async () => {
    env = setup();
    const ac = new AbortController();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    const clientOnly = getEventListeners(ac.signal, "abort").length;
    for (let i = 0; i < 50; i++) {
      const p = c.deliver("c1", `m-${i}`, [{ type: "text", text: "hi" }]);
      const req = await env.received();
      env.answerTo(req.id as string, { state: "started", turn: `t-${i}`, proof: "turn" });
      await p;
    }
    expect(getEventListeners(ac.signal, "abort").length).toBe(clientOnly);
    c.destroy();
    expect(getEventListeners(ac.signal, "abort").length).toBe(0);
  });
});

import {
  LauncherAgentAnswerSchema,
  LauncherAgentIdentitySchema,
  LauncherAgentRequestSchema,
  LauncherConversationAnswerSchema,
  LauncherConversationNotOpenSchema,
  LauncherConversationOpenSchema,
  LauncherConversationRequestSchema,
  LauncherDeclareWaitRequestSchema,
  LauncherExistingMessageSchema,
  LauncherMayStartSchema,
  LauncherMustWaitSchema,
  LauncherNoTaskSchema,
  LauncherRequestSchema,
  LauncherSavedAnswerSchema,
  LauncherSavedReportSchema,
  LauncherSavedRequestSchema,
  LauncherSavedWaitSchema,
  LauncherStartTaskAnswerSchema,
  LauncherStartTaskRequestSchema,
  LauncherStopRequestSchema,
  LauncherStopResultSchema,
  LauncherTurnAnswerSchema,
  LauncherTurnBusySchema,
  LauncherTurnRefusedSchema,
  LauncherTurnRequestSchema,
  LauncherTurnStartedSchema,
  LauncherVersionRefusedSchema,
  LauncherWaitAnsweredSchema,
  LauncherWaitRefusedSchema,
  LauncherWaitSavedSchema,
} from "@legion/contracts/launcher";
import type { ZodTypeAny } from "zod";

const validSchemaMap: Record<string, ZodTypeAny> = {
  TurnRequest: LauncherTurnRequestSchema,
  TurnStarted: LauncherTurnStartedSchema,
  TurnBusy: LauncherTurnBusySchema,
  TurnRefused: LauncherTurnRefusedSchema,
  ConversationRequest: LauncherConversationRequestSchema,
  ConversationOpen: LauncherConversationOpenSchema,
  ConversationNotOpen: LauncherConversationNotOpenSchema,
  StopRequest: LauncherStopRequestSchema,
  StopResult: LauncherStopResultSchema,
  AgentRequest: LauncherAgentRequestSchema,
  AgentIdentity: LauncherAgentIdentitySchema,
  StartTaskRequest: LauncherStartTaskRequestSchema,
  MayStart: LauncherMayStartSchema,
  MustWait: LauncherMustWaitSchema,
  NoTask: LauncherNoTaskSchema,
  VersionRefused: LauncherVersionRefusedSchema,
  DeclareWaitRequest: LauncherDeclareWaitRequestSchema,
  WaitAnswered: LauncherWaitAnsweredSchema,
  WaitSaved: LauncherWaitSavedSchema,
  WaitRefused: LauncherWaitRefusedSchema,
  SavedReport: LauncherSavedReportSchema,
  SavedWait: LauncherSavedWaitSchema,
  SavedAnswer: LauncherSavedAnswerSchema,
  ExistingMessage: LauncherExistingMessageSchema,
};

const refusedSchemaMap: Record<string, ZodTypeAny> = {
  TurnAnswer: LauncherTurnAnswerSchema,
  ConversationAnswer: LauncherConversationAnswerSchema,
  AgentAnswer: LauncherAgentAnswerSchema,
  StartTaskAnswer: LauncherStartTaskAnswerSchema,
  Request: LauncherRequestSchema,
  SavedRequest: LauncherSavedRequestSchema,
  SavedAnswer: LauncherSavedAnswerSchema,
};

describe("fixture validation (6725ace2 — v9/v10)", () => {
  test(`fixture counts: ${fixtureData.lines.length} valid, ${fixtureData.refused.length} refused`, () => {
    expect(fixtureData.lines.length).toBe(51);
    expect(fixtureData.refused.length).toBe(26);
  });

  for (const entry of fixtureData.lines) {
    test(`valid: ${entry.name}`, () => {
      const schema = validSchemaMap[entry.is];
      expect(schema).toBeDefined();
      expect(() => schema?.parse(entry.line)).not.toThrow();
    });
  }

  for (const entry of fixtureData.refused) {
    test(`refused: ${entry.name}`, () => {
      const schema = refusedSchemaMap[entry.reader];
      expect(schema).toBeDefined();
      expect(() => schema?.parse(entry.line)).toThrow();
    });
  }
});
