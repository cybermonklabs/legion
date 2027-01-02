import { afterEach, describe, expect, jest, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import {
  type ConversationState,
  ConversationWatcher,
  createLauncherClient,
  LauncherSocket,
  TurnDelivery,
} from "./launcher-client";
import { setup, until } from "./launcher-client-test-support";

describe("ConversationWatcher", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("not-open then open", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const states: ConversationState[] = [];
    const got2 = Promise.withResolvers<void>();
    const w = new ConversationWatcher({
      socket,
      onState(s) {
        states.push(s);
        if (states.length >= 2) got2.resolve();
      },
      onError() {},
    });
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "not-open" });
    env.answerTo(req["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      turn: "t-1",
    });
    await got2.promise;
    expect(states[0]).toEqual({ state: "not-open" });
    w.stop();
    socket.destroy();
  });

  test("turn end tracked", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const got = Promise.withResolvers<ConversationState>();
    const w = new ConversationWatcher({
      socket,
      onState(s) {
        got.resolve(s);
      },
      onError() {},
    });
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "t-1", reason: "completed" },
    });
    const s = (await got.promise) as Extract<ConversationState, { state: "open" }>;
    expect(s.ended).toEqual({ turn: "t-1", reason: "completed" });
    expect(w.lastTurn).toBe("t-1");
    w.stop();
    socket.destroy();
  });

  test("running turn does NOT advance cursor (after tracks ended only)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const states: ConversationState[] = [];
    const secondState = Promise.withResolvers<void>();
    let count = 0;
    const w = new ConversationWatcher({
      socket,
      after: "last-ended",
      onState(s) {
        states.push(s);
        count++;
        if (count >= 2) secondState.resolve();
      },
      onError() {},
    });
    const req1 = await env.received();
    expect(req1["after"]).toBe("last-ended");
    env.answerTo(req1["id"] as string, {
      state: "open",
      conversation: "c1",
      cwd: "/w",
      turn: "turn-1",
    });
    await until("first state callback fires", () => count >= 1);
    expect(w.lastTurn).toBe("last-ended");
    env.connections[env.connections.length - 1]?.destroy();
    const req2 = await env.received();
    expect(req2["after"]).toBe("last-ended");
    env.answerTo(req2["id"] as string, {
      state: "open",
      conversation: "c1",
      cwd: "/w",
      ended: { turn: "turn-2", reason: "interrupted" },
    });
    await secondState.promise;
    expect(w.lastTurn).toBe("turn-2");
    w.stop();
    socket.destroy();
  });

  test("after parameter", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const w = new ConversationWatcher({ socket, after: "prev", onState() {}, onError() {} });
    const req = await env.received();
    expect(req["after"]).toBe("prev");
    w.stop();
    socket.destroy();
  });

  test("gap flag", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const got = Promise.withResolvers<ConversationState>();
    const w = new ConversationWatcher({
      socket,
      onState(s) {
        got.resolve(s);
      },
      onError() {},
    });
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "turn-12", reason: "interrupted" },
      gap: true,
    });
    const s = (await got.promise) as Extract<ConversationState, { state: "open" }>;
    expect(s.gap).toBe(true);
    w.stop();
    socket.destroy();
  });

  test("stopped vs interrupted end reasons", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const states: ConversationState[] = [];
    const got2 = Promise.withResolvers<void>();
    const w = new ConversationWatcher({
      socket,
      onState(s) {
        states.push(s);
        if (states.length >= 2) got2.resolve();
      },
      onError() {},
    });
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "t-1", reason: "stopped" },
    });
    env.answerTo(req["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "t-2", reason: "interrupted" },
    });
    await got2.promise;
    const s0 = states[0] as Extract<ConversationState, { state: "open" }>;
    const s1 = states[1] as Extract<ConversationState, { state: "open" }>;
    const e1 = s0.ended;
    const e2 = s1.ended;
    if (e1 === undefined || e2 === undefined) throw new Error("ended missing");
    expect(e1.reason).toBe("stopped");
    expect(e2.reason).toBe("interrupted");
    expect(w.lastTurn).toBe("t-2");
    w.stop();
    socket.destroy();
  });

  test("stopped watcher via signal", () => {
    const socket = new LauncherSocket("/tmp/x.sock");
    const ac = new AbortController();
    ac.abort();
    const w = new ConversationWatcher({ socket, signal: ac.signal, onState() {}, onError() {} });
    expect(w.lastTurn).toBeUndefined();
    socket.destroy();
  });

  test("invalid end reason calls onError", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const error = Promise.withResolvers<Error>();
    const w = new ConversationWatcher({
      socket,
      onState() {},
      onError(e) {
        error.resolve(e);
      },
    });
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "t-bad", reason: "exploded" },
    });
    const e = await error.promise;
    expect(e).toBeInstanceOf(Error);
    w.stop();
    socket.destroy();
  });

  test("missing conversation field calls onError", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const error = Promise.withResolvers<Error>();
    const w = new ConversationWatcher({
      socket,
      onState() {},
      onError(e) {
        error.resolve(e);
      },
    });
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "open", cwd: "/w" });
    const e = await error.promise;
    expect(e).toBeInstanceOf(Error);
    w.stop();
    socket.destroy();
  });

  test("null optional field calls onError (from refused fixture)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const error = Promise.withResolvers<Error>();
    const w = new ConversationWatcher({
      socket,
      onState() {},
      onError(e) {
        error.resolve(e);
      },
    });
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      gap: null,
    });
    const e = await error.promise;
    expect(e).toBeInstanceOf(Error);
    w.stop();
    socket.destroy();
  });
});

describe("reconnect and disconnect", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("ConversationWatcher resubscribes after disconnect with cursor", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const states: ConversationState[] = [];
    const secondState = Promise.withResolvers<void>();
    let count = 0;
    const w = new ConversationWatcher({
      socket,
      onState(s) {
        states.push(s);
        count++;
        if (count >= 2) secondState.resolve();
      },
      onError() {},
    });
    const req1 = await env.received();
    expect(req1["after"]).toBeUndefined();
    env.answerTo(req1["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "turn-1", reason: "completed" },
    });
    await until("first state callback with ended turn", () => count >= 1);
    expect(w.lastTurn).toBe("turn-1");
    env.connections[env.connections.length - 1]?.destroy();
    const req2 = await env.received();
    expect(req2["after"]).toBe("turn-1");
    expect(req2["kind"]).toBe("conversation");
    env.answerTo(req2["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "turn-2", reason: "interrupted" },
    });
    await secondState.promise;
    expect(states.length).toBe(2);
    expect((states[0] as Extract<ConversationState, { state: "open" }>).ended?.turn).toBe("turn-1");
    expect((states[1] as Extract<ConversationState, { state: "open" }>).ended?.turn).toBe("turn-2");
    w.stop();
    socket.destroy();
  });

  test("exactly one subscription after disconnect (no duplicate)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    let stateCount = 0;
    const w = new ConversationWatcher({
      socket,
      onState() {
        stateCount++;
      },
      onError() {},
    });
    const req1 = await env.received();
    env.answerTo(req1["id"] as string, { state: "open", conversation: "c-1", cwd: "/w" });
    await until("initial state callback", () => stateCount >= 1);

    env.connections[env.connections.length - 1]?.destroy();

    const req2 = await env.received();
    expect(req2["kind"]).toBe("conversation");

    env.answerTo(req2["id"] as string, { state: "open", conversation: "c-1", cwd: "/w" });
    await until("reconnect state callback", () => stateCount >= 2);

    const dup = { arrived: false };
    void env.received().then(() => {
      dup.arrived = true;
    });
    await turn();
    await turn();
    expect(dup.arrived).toBe(false);

    w.stop();
    socket.destroy();
  });

  test("gap flag on reconnect", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const states: ConversationState[] = [];
    const gapState = Promise.withResolvers<void>();
    let count = 0;
    const w = new ConversationWatcher({
      socket,
      onState(s) {
        states.push(s);
        count++;
        if (count >= 2) gapState.resolve();
      },
      onError() {},
    });
    const req1 = await env.received();
    env.answerTo(req1["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "turn-1", reason: "completed" },
    });
    await until("first state callback in gap test", () => count >= 1);
    env.connections[env.connections.length - 1]?.destroy();
    const req2 = await env.received();
    env.answerTo(req2["id"] as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "turn-5", reason: "interrupted" },
      gap: true,
    });
    await gapState.promise;
    const s2 = states[1] as Extract<ConversationState, { state: "open" }>;
    expect(s2.gap).toBe(true);
    expect(s2.ended?.turn).toBe("turn-5");
    expect(w.lastTurn).toBe("turn-5");
    w.stop();
    socket.destroy();
  });
});

describe("abort and destroy", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("facade deliver rejects on signal abort", async () => {
    env = setup();
    const ac = new AbortController();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    const p = c.deliver("c1", "m-abort", [{ type: "text", text: "hi" }]);
    await env.received();
    ac.abort();
    await expect(p).rejects.toThrow("aborted");
    c.destroy();
  });

  test("facade deliver rejects with pre-aborted signal", async () => {
    env = setup();
    const ac = new AbortController();
    ac.abort();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    const p = c.deliver("c1", "m-pre", [{ type: "text", text: "hi" }]);
    await expect(p).rejects.toThrow("launcher client destroyed");
    c.destroy();
  });

  test("facade deliver rejects on destroy", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m-dest", [{ type: "text", text: "hi" }]);
    await env.received();
    c.destroy();
    await expect(p).rejects.toThrow();
  });

  test("pending send rejected on disconnect does not spin reconnects", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = socket.send({ v: 1, id: "pending-1", kind: "agent" });
    await env.received();
    env.connections[env.connections.length - 1]?.destroy();
    await expect(p).rejects.toThrow();
    await env.waitForReconnect(socket);
    expect(socket.connected).toBe(true);
    socket.destroy();
  });

  test("late reply after timeout does not double-notify", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const results: string[] = [];
    const p = socket.send({ v: 1, id: "late-1", kind: "agent" });
    await env.received();
    env.connections[env.connections.length - 1]?.destroy();
    p.then(
      () => results.push("resolved"),
      () => results.push("rejected")
    );
    await until("rejection handler settles", () => results.length > 0);
    expect(results).toEqual(["rejected"]);
    socket.destroy();
  });
});

describe("silence retry and stale requests", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("silence timer triggers retry and cancels stale pending", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const confirmed = Promise.withResolvers<string>();
    const ids: string[] = [];
    let serverRequests = 0;
    const serverAnswered = Promise.withResolvers<void>();
    void (async () => {
      while (true) {
        const req = await env.received();
        ids.push(req["id"] as string);
        serverRequests++;
        if (serverRequests === 2) {
          env.answerTo(req["id"] as string, { state: "started", turn: "t-retry", proof: "turn" });
          serverAnswered.resolve();
          break;
        }
      }
    })();
    const delivery = new TurnDelivery({
      socket,
      conversation: "c1",
      messageId: "m-silence",
      blocks: [{ type: "text", text: "hi" }],
      silenceMs: 100,
      onConfirmed(turn) {
        confirmed.resolve(turn);
      },
      onBusy() {},
      onRefused() {},
      onError() {},
    });
    void delivery.request();
    await serverAnswered.promise;
    const confirmedTurn = await confirmed.promise;
    expect(confirmedTurn).toBe("t-retry");
    expect(ids.length).toBe(2);
    expect(ids[0]).not.toBe(ids[1]);
    socket.destroy();
  });

  test("late reply to stale request ID is discarded", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const events: string[] = [];
    const confirmed = Promise.withResolvers<string>();
    const ids: string[] = [];
    let serverRequests = 0;
    void (async () => {
      while (true) {
        const req = await env.received();
        ids.push(req["id"] as string);
        serverRequests++;
        if (serverRequests === 2) {
          const first = ids[0];
          const second = ids[1];
          if (first === undefined || second === undefined) throw new Error("missing id");
          env.answerTo(first, { state: "started", turn: "stale-turn", proof: "turn" });
          await turn();
          env.answerTo(second, { state: "started", turn: "real-turn", proof: "turn" });
          break;
        }
      }
    })();
    const delivery = new TurnDelivery({
      socket,
      conversation: "c1",
      messageId: "m-late",
      blocks: [{ type: "text", text: "hi" }],
      silenceMs: 100,
      onConfirmed(turn) {
        events.push(`confirmed:${turn}`);
        confirmed.resolve(turn);
      },
      onBusy() {
        events.push("busy");
      },
      onRefused() {
        events.push("refused");
      },
      onError(e) {
        events.push(`error:${e.message}`);
      },
    });
    void delivery.request();
    const confirmedTurn = await confirmed.promise;
    expect(confirmedTurn).toBe("real-turn");
    expect(events).toEqual(["confirmed:real-turn"]);
    socket.destroy();
  });

  test("no unbounded outstanding requests after multiple silence retries", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const ids: string[] = [];
    const confirmed = Promise.withResolvers<string>();
    void (async () => {
      for (let i = 0; i < 4; i++) {
        const req = await env.received();
        ids.push(req["id"] as string);
      }
      const last = ids[3];
      if (last === undefined) throw new Error("missing id");
      env.answerTo(last, { state: "started", turn: "t-bound", proof: "turn" });
    })();
    const delivery = new TurnDelivery({
      socket,
      conversation: "c1",
      messageId: "m-bound",
      blocks: [{ type: "text", text: "hi" }],
      silenceMs: 40,
      onConfirmed(turn) {
        confirmed.resolve(turn);
      },
      onBusy() {},
      onRefused() {},
      onError() {},
    });
    void delivery.request();
    const confirmedTurn = await confirmed.promise;
    expect(confirmedTurn).toBe("t-bound");
    expect(new Set(ids).size).toBe(4);
    delivery.cancel();
    socket.destroy();
  });
});

describe("bounded reconnect", () => {
  afterEach(() => {
    if (jest.isFakeTimers()) jest.useRealTimers();
  });

  test("socket retries at RECONNECT_MS intervals without a watcher", async () => {
    jest.useFakeTimers();
    const socketPath = `/tmp/nonexistent-${randomUUID()}.sock`;
    const errors: string[] = [];
    const socket = new LauncherSocket(socketPath, {
      onError(e) {
        errors.push(e.message);
      },
    });
    socket.connect();

    await turnsUntil("initial connect error", () => errors.length > 0);
    const afterConnect = errors.length;

    for (let interval = 0; interval < 12; interval++) {
      jest.advanceTimersByTime(250);
      await turn();
    }
    const retries = errors.length - afterConnect;
    expect(retries).toBeGreaterThan(2);
    expect(retries).toBeLessThan(30);

    socket.destroy();
    const afterDestroy = errors.length;
    jest.advanceTimersByTime(2000);
    await turn();
    expect(errors.length).toBe(afterDestroy);
  });

  test("socket plus watcher retries stay bounded, cleanup halts them", async () => {
    jest.useFakeTimers();
    const socketPath = `/tmp/nonexistent-${randomUUID()}.sock`;
    const errors: string[] = [];
    const socket = new LauncherSocket(socketPath, {
      onError(e) {
        errors.push(e.message);
      },
    });
    socket.connect();
    const w = new ConversationWatcher({
      socket,
      onState() {},
      onError(e) {
        errors.push(e.message);
      },
    });

    await turnsUntil("initial connect error", () => errors.length > 0);
    const afterConnect = errors.length;

    for (let interval = 0; interval < 12; interval++) {
      jest.advanceTimersByTime(250);
      await turn();
    }
    const retriesIn3s = errors.length - afterConnect;
    expect(retriesIn3s).toBeGreaterThan(2);
    expect(retriesIn3s).toBeLessThan(30);

    w.stop();
    socket.destroy();
    const afterCleanup = errors.length;
    jest.advanceTimersByTime(2000);
    await turn();
    expect(errors.length).toBe(afterCleanup);
  });
});
