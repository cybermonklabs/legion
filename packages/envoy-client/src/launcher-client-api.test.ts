import { afterEach, describe, expect, test } from "bun:test";
import {
  createLauncherClient,
  LauncherSocket,
  type LauncherWireLine,
  requestAgent,
  requestDeclareWait,
  requestStop,
  TurnDelivery,
} from "./launcher-client";
import { setup } from "./launcher-client-test-support";

describe("pre-aborted and destroyed API calls", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("deliver with pre-aborted signal rejects immediately", async () => {
    env = setup();
    const ac = new AbortController();
    ac.abort();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    await expect(c.deliver("c1", "m1", [{ type: "text", text: "hi" }])).rejects.toThrow(
      "launcher client destroyed"
    );
    c.destroy();
  });

  test("stop with pre-aborted signal rejects immediately", async () => {
    env = setup();
    const ac = new AbortController();
    ac.abort();
    const c = createLauncherClient({ socketPath: env.socketPath, signal: ac.signal });
    await expect(c.stop("c1", "t1")).rejects.toThrow("launcher client destroyed");
    c.destroy();
  });

  test("agent after destroy rejects immediately", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    c.destroy();
    await expect(c.agent()).rejects.toThrow("launcher client destroyed");
  });

  test("declareWait after destroy rejects immediately", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    c.destroy();
    await expect(c.declareWait("k1")).rejects.toThrow("launcher client destroyed");
  });

  test("deliver after destroy rejects immediately", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    c.destroy();
    await expect(c.deliver("c1", "m1", [{ type: "text", text: "hi" }])).rejects.toThrow();
  });

  test("stop after destroy rejects immediately", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    c.destroy();
    await expect(c.stop("c1", "t1")).rejects.toThrow("launcher client destroyed");
  });
});

describe("requestStop", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("stopped", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStop(socket, "c1", "t1");
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "stopped" });
    expect((await p).state).toBe("stopped");
    socket.destroy();
  });

  test("nothing", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStop(socket, "c1", "t2");
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "nothing" });
    expect((await p).state).toBe("nothing");
    socket.destroy();
  });

  test("not-known", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStop(socket, "c1", "t3");
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "not-known" });
    expect((await p).state).toBe("not-known");
    socket.destroy();
  });

  test("aborted signal", async () => {
    const socket = new LauncherSocket("/tmp/x.sock");
    const ac = new AbortController();
    ac.abort();
    await expect(requestStop(socket, "c1", "t3", ac.signal)).rejects.toThrow();
    socket.destroy();
  });

  test("invalid stop state rejects", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStop(socket, "c1", "t4");
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "maybe" });
    await expect(p).rejects.toThrow();
    socket.destroy();
  });
});

describe("requestAgent", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("agent with task (fixture values)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      issue: "LEGION-208",
      role: "implementer",
      session: "f2a7a0a4-6c55-4f0e-8a3a-0f3b9f0e2d61",
      task_issue: "LEGION-208",
      attempt: "3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d",
      launch: 2,
      binding_id: "c1d2e3f4-0516-4728-8394-a5b6c7d8e9f0",
      saved: "/work/.legion/saved",
    });
    const r = await p;
    expect(r.issue).toBe("LEGION-208");
    expect(r.attempt).toBe("3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d");
    expect(r.launch).toBe(2);
    expect(r.binding_id).toBe("c1d2e3f4-0516-4728-8394-a5b6c7d8e9f0");
    socket.destroy();
  });

  test("agent between tasks -- no launch triple", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      issue: "LEGION-208",
      role: "implementer",
      session: "f2a7a0a4-6c55-4f0e-8a3a-0f3b9f0e2d61",
      saved: "/work/.legion/saved",
    });
    const r = await p;
    expect(r.attempt).toBeUndefined();
    expect(r.launch).toBeUndefined();
    expect(r.binding_id).toBeUndefined();
    socket.destroy();
  });

  test("controller has no issue", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      role: "controller",
      session: "0c7d5f0e-9b7a-4f43-9a55-bb1d5d7a9e02",
      saved: "/work/.legion/saved",
    });
    const r = await p;
    expect(r.issue).toBeUndefined();
    expect(r.role).toBe("controller");
    socket.destroy();
  });

  test("version refusal throws", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "refused", code: "version", supported: [1] });
    await expect(p).rejects.toThrow("agent request refused");
    socket.destroy();
  });

  test("partial launch triple: attempt without launch rejects", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      role: "tester",
      session: "s",
      attempt: "a",
      saved: "/s",
    });
    await expect(p).rejects.toThrow(
      "task_issue, attempt, launch and binding_id must come together"
    );
    socket.destroy();
  });

  test("partial launch triple: launch without binding_id rejects", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      role: "tester",
      session: "s",
      attempt: "a",
      launch: 1,
      saved: "/s",
    });
    await expect(p).rejects.toThrow(
      "task_issue, attempt, launch and binding_id must come together"
    );
    socket.destroy();
  });

  test("launch 0 rejects (refused fixture)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      role: "tester",
      session: "s",
      attempt: "a",
      launch: 0,
      binding_id: "b",
      saved: "/s",
    });
    await expect(p).rejects.toThrow();
    socket.destroy();
  });

  test("task_issue with launch triple passes (v9)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      issue: "LEGION-100",
      role: "implementer",
      session: "s",
      task_issue: "LEGION-208",
      attempt: "a",
      launch: 1,
      binding_id: "b",
      saved: "/s",
    });
    const r = await p;
    expect(r.role).toBe("implementer");
    expect(r.attempt).toBe("a");
    expect(r.task_issue).toBe("LEGION-208");
    socket.destroy();
  });

  test("task_issue can differ from issue (cross-team task)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      issue: "LEGION-100",
      role: "implementer",
      session: "s",
      task_issue: "LEGION-311",
      attempt: "a",
      launch: 2,
      binding_id: "b",
      saved: "/s",
    });
    const r = await p;
    expect(r.issue).toBe("LEGION-100");
    expect(r.task_issue).toBe("LEGION-311");
    socket.destroy();
  });

  test("task_issue without launch triple rejects (v9)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      issue: "LEGION-100",
      role: "implementer",
      session: "s",
      task_issue: "LEGION-208",
      saved: "/s",
    });
    await expect(p).rejects.toThrow(
      "task_issue, attempt, launch and binding_id must come together"
    );
    socket.destroy();
  });

  test("attempt without task_issue rejects (v9)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      issue: "LEGION-100",
      role: "implementer",
      session: "s",
      attempt: "a",
      launch: 1,
      binding_id: "b",
      saved: "/s",
    });
    await expect(p).rejects.toThrow(
      "task_issue, attempt, launch and binding_id must come together"
    );
    socket.destroy();
  });
});
describe("requestDeclareWait", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("rejects a superseded answered reply even with a successful status", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestDeclareWait(socket, "wk-1");
    const req = await env.received();
    expect(req["key"]).toBe("wk-1");
    env.answerTo(req["id"] as string, {
      state: "answered",
      status: 200,
      body: '{"id":"0b9f3c0e","current":true}\n',
    });
    await expect(p).rejects.toThrow("declare-wait refused: answered");
    socket.destroy();
  });

  test("saved", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestDeclareWait(socket, "wk-2");
    const req = await env.received();
    expect(req["key"]).toBe("wk-2");
    env.answerTo(req["id"] as string, { state: "saved" });
    expect((await p).state).toBe("saved");
    socket.destroy();
  });

  test("version refusal throws (must not become saved)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestDeclareWait(socket, "wk-3");
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "refused", code: "version", supported: [1] });
    await expect(p).rejects.toThrow("declare-wait refused");
    socket.destroy();
  });

  test("answered with object body rejects", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestDeclareWait(socket, "wk-obj");
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "answered", status: 200, body: { ok: true } });
    await expect(p).rejects.toThrow();
    socket.destroy();
  });

  test("rejects the superseded answer even with a large body", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestDeclareWait(socket, "wk-big");
    const req = await env.received();
    const bigBody = `${"x".repeat(70_000)}\u03bb`;
    env.answerTo(req["id"] as string, { state: "answered", status: 200, body: bigBody });
    await expect(p).rejects.toThrow("declare-wait refused: answered");
    socket.destroy();
  });
});

describe("unknown optional fields and mixed case", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("unknown fields pass through LauncherSocket", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = socket.send({ v: 1, id: "uf-1", kind: "agent" });
    await env.received();
    env.answerTo("uf-1", {
      state: "ok",
      role: "controller",
      session: "s",
      saved: "/s",
      future_field: 42,
    });
    const answer = await p;
    expect(answer["future_field"]).toBe(42);
    socket.destroy();
  });

  test("mixed case field (Turn vs turn) -- fixture", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const busy = Promise.withResolvers<string>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "mc",
      blocks: [{ type: "text", text: "mixed" }],
      onConfirmed: () => {},
      onBusy: (turn) => busy.resolve(turn),
      onRefused: () => {},
      onError: () => {},
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "busy", turn: "turn-6", Turn: "turn-5" });
    expect(await busy.promise).toBe("turn-6");
    d.cancel();
    socket.destroy();
  });

  test("unknown fields in conversation answers reach the watcher", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const lines: LauncherWireLine[] = [];
    const got = Promise.withResolvers<void>();
    socket.subscribe({ v: 1, id: "uf-sub", kind: "conversation" }, (line) => {
      lines.push(line);
      got.resolve();
    });
    await env.received();
    env.answerTo("uf-sub", {
      state: "open",
      conversation: "c",
      cwd: "/",
      ended: { turn: "turn-7", reason: "completed", cost: 0.25 },
      later: null,
    });
    await got.promise;
    const first = lines[0];
    if (first === undefined) throw new Error("missing line");
    expect(first["later"]).toBeNull();
    expect((first["ended"] as Record<string, unknown>)["cost"]).toBe(0.25);
    socket.destroy();
  });
});

describe("createLauncherClient", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("deliver confirmed", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m1", [{ type: "text", text: "hello" }]);
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "started", turn: "t-1", proof: "turn" });
    expect(await p).toEqual({ outcome: "confirmed", turn: "t-1", proof: "turn" });
    c.destroy();
  });

  test("deliver busy", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m1", [{ type: "text", text: "hi" }]);
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "busy", turn: "other" });
    expect(await p).toEqual({ outcome: "busy", turn: "other" });
    c.destroy();
  });

  test("deliver closing", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m1", [{ type: "text", text: "hi" }]);
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "refused", code: "closing" });
    expect(await p).toEqual({ outcome: "closing" });
    c.destroy();
  });

  test("deliver stopped (v9)", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m-stop", [{ type: "text", text: "hi" }]);
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "refused", code: "stopped" });
    expect(await p).toEqual({ outcome: "stopped" });
    c.destroy();
  });

  test("deliver other-conversation", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m1", [{ type: "text", text: "hi" }]);
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "refused", code: "other-conversation" });
    expect(await p).toEqual({ outcome: "refused", code: "other-conversation" });
    c.destroy();
  });

  test("deliver with existing", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m1", [{ type: "text", text: "hi" }], { turn: "prev", row: "r1" });
    const req = await env.received();
    expect(req["existing"]).toEqual({ turn: "prev", row: "r1" });
    env.answerTo(req["id"] as string, { state: "started", turn: "t-2", proof: "turn" });
    expect((await p).outcome).toBe("confirmed");
    c.destroy();
  });

  test("stop", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.stop("c1", "t-1");
    const req = await env.received();
    env.answerTo(req["id"] as string, { state: "stopped" });
    expect((await p).state).toBe("stopped");
    c.destroy();
  });

  test("agent", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.agent();
    const req = await env.received();
    env.answerTo(req["id"] as string, {
      state: "ok",
      issue: "X-1",
      role: "impl",
      session: "s",
      task_issue: "X-1",
      attempt: "a",
      launch: 1,
      binding_id: "b",
      saved: "/s",
    });
    expect((await p).issue).toBe("X-1");
    c.destroy();
  });

  test("declareWait", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.declareWait("wk-1");
    const req = await env.received();
    expect(req["key"]).toBe("wk-1");
    env.answerTo(req["id"] as string, { state: "saved" });
    expect((await p).state).toBe("saved");
    c.destroy();
  });

  test("signal abort destroys", () => {
    const ac = new AbortController();
    const c = createLauncherClient({ socketPath: "/tmp/nonexistent.sock", signal: ac.signal });
    ac.abort();
    expect(c.socket.destroyed).toBe(true);
  });

  test("fresh request ids", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p1 = c.deliver("c1", "m1", [{ type: "text", text: "a" }]);
    const p2 = c.deliver("c1", "m2", [{ type: "text", text: "b" }]);
    const r1 = await env.received();
    const r2 = await env.received();
    expect(r1["id"]).not.toBe(r2["id"]);
    env.answerTo(r1["id"] as string, { state: "started", turn: "t-1", proof: "turn" });
    env.answerTo(r2["id"] as string, { state: "started", turn: "t-2", proof: "turn" });
    await p1;
    await p2;
    c.destroy();
  });

  test("loopback disconnect and reconnect", async () => {
    env = setup();
    const disconnected = Promise.withResolvers<void>();
    const c = createLauncherClient({
      socketPath: env.socketPath,
      onDisconnected: () => disconnected.resolve(),
    });
    const probeP = c.deliver("c1", "probe-m", [{ type: "text", text: "hi" }]);
    const probeReq = await env.received();
    env.answerTo(probeReq["id"] as string, { state: "started", turn: "t-1", proof: "turn" });
    await probeP;
    for (const conn of [...env.connections]) conn.destroy();
    await disconnected.promise;
    await env.waitForReconnect(c.socket);
    const p = c.deliver("c1", "after-reconnect", [{ type: "text", text: "again" }]);
    const req = await env.received();
    expect(req["message"]).toBe("after-reconnect");
    env.answerTo(req["id"] as string, { state: "started", turn: "t-2", proof: "turn" });
    expect((await p).outcome).toBe("confirmed");
    c.destroy();
  });

  test("stable message ID across retries", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p1 = c.deliver("c1", "stable-id", [{ type: "text", text: "hi" }]);
    const req1 = await env.received();
    expect(req1["message"]).toBe("stable-id");
    env.answerTo(req1["id"] as string, { state: "started", turn: "t-1", proof: "turn" });
    await p1;
    const p2 = c.deliver("c1", "stable-id", [{ type: "text", text: "hi" }]);
    const req2 = await env.received();
    expect(req2["message"]).toBe("stable-id");
    expect(req2["id"]).not.toBe(req1["id"]);
    env.answerTo(req2["id"] as string, { state: "started", turn: "t-2", proof: "turn" });
    await p2;
    c.destroy();
  });
});
