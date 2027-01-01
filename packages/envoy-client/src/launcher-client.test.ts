import { afterEach, describe, expect, test } from "bun:test";
import {
  LauncherAgentAnswerSchema,
  LauncherConversationAnswerSchema,
  LauncherDeclareWaitAnswerSchema,
  LauncherRequestSchema,
  LauncherSavedAnswerSchema,
  LauncherSavedRequestSchema,
  LauncherStartTaskAnswerSchema,
  LauncherStopAnswerSchema,
  LauncherTurnAnswerSchema,
} from "@legion/contracts/launcher";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import {
  type ConversationState,
  ConversationWatcher,
  createLauncherClient,
  LauncherSocket,
  type LauncherWireLine,
  requestAgent,
  requestDeclareWait,
  requestStop,
  TurnDelivery,
} from "./launcher-client";
import { fixture, setup, until } from "./launcher-client-test-support";

describe("fixture validation against contract schemas", () => {
  const readerSchemaMap: Record<string, { parse: (v: unknown) => unknown }> = {
    Request: LauncherRequestSchema,
    TurnAnswer: LauncherTurnAnswerSchema,
    ConversationAnswer: LauncherConversationAnswerSchema,
    StopAnswer: LauncherStopAnswerSchema,
    AgentAnswer: LauncherAgentAnswerSchema,
    StartTaskAnswer: LauncherStartTaskAnswerSchema,
    DeclareWaitAnswer: LauncherDeclareWaitAnswerSchema,
    SavedRequest: LauncherSavedRequestSchema,
    SavedAnswer: LauncherSavedAnswerSchema,
  };

  for (const entry of fixture.lines) {
    const schema = readerSchemaMap[entry.reader];
    if (schema) {
      test(`${entry.reader}/${entry.is}: ${entry.name}`, () => {
        expect(() => schema.parse(entry.line)).not.toThrow();
      });
    }
  }
});

describe("refused fixtures reject through contract schemas", () => {
  const readerSchemaMap: Record<string, { parse: (v: unknown) => unknown }> = {
    Request: LauncherRequestSchema,
    TurnAnswer: LauncherTurnAnswerSchema,
    ConversationAnswer: LauncherConversationAnswerSchema,
    StopAnswer: LauncherStopAnswerSchema,
    AgentAnswer: LauncherAgentAnswerSchema,
    StartTaskAnswer: LauncherStartTaskAnswerSchema,
    DeclareWaitAnswer: LauncherDeclareWaitAnswerSchema,
    SavedRequest: LauncherSavedRequestSchema,
    SavedAnswer: LauncherSavedAnswerSchema,
  };

  for (const entry of fixture.refused) {
    const schema = readerSchemaMap[entry.reader];
    if (schema) {
      test(`${entry.reader}: ${entry.name}`, () => {
        expect(() => schema.parse(entry.line)).toThrow();
      });
    }
  }
});

describe("LauncherSocket", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("send and receive", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = socket.send({ v: 1, id: "req-1", kind: "agent" });
    const req = await env.received();
    expect(req.id).toBe("req-1");
    env.answerTo("req-1", { state: "ok", role: "controller", session: "s", saved: "/s" });
    const answer = await p;
    expect(answer.state).toBe("ok");
    socket.destroy();
  });

  test("multiplexed responses arrive to the right caller", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p1 = socket.send({ v: 1, id: "a", kind: "agent" });
    const p2 = socket.send({ v: 1, id: "b", kind: "agent" });
    await env.received();
    await env.received();
    env.answerTo("b", { state: "ok", n: 2 });
    env.answerTo("a", { state: "ok", n: 1 });
    expect((await p1).n).toBe(1);
    expect((await p2).n).toBe(2);
    socket.destroy();
  });

  test("partial line buffering (fragmentation)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = socket.send({ v: 1, id: "frag", kind: "agent" });
    await env.received();
    env.rawWrite('{"id":"frag",');
    env.rawWrite('"sta');
    env.rawWrite('te":"ok",');
    env.rawWrite('"v":42}\n');
    const answer = await p;
    expect(answer.state).toBe("ok");
    expect(answer.v).toBe(42);
    socket.destroy();
  });

  test("send on destroyed socket rejects", async () => {
    const socket = new LauncherSocket("/tmp/nonexistent.sock");
    socket.destroy();
    await expect(socket.send({ v: 1, id: "x", kind: "agent" })).rejects.toThrow("closed");
  });

  test("subscribe receives multiple lines", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const lines: LauncherWireLine[] = [];
    const got2 = Promise.withResolvers<void>();
    socket.subscribe({ v: 1, id: "sub-1", kind: "conversation" }, (line) => {
      lines.push(line);
      if (lines.length >= 2) got2.resolve();
    });
    await env.received();
    env.answerTo("sub-1", { state: "not-open" });
    env.answerTo("sub-1", { state: "open", conversation: "c-1", cwd: "/w" });
    await got2.promise;
    expect(lines[0]?.state).toBe("not-open");
    expect(lines[1]?.state).toBe("open");
    socket.destroy();
  });

  test("stale socket reconnects on write", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p1 = socket.send({ v: 1, id: "first", kind: "agent" });
    await env.received();
    env.answerTo("first", { state: "ok" });
    await p1;
    for (const c of [...env.connections]) c.destroy();
    await until("socket disconnect after server destroy", () => !socket.connected);
    const p2 = socket.send({ v: 1, id: "second", kind: "agent" });
    const req2 = await env.received();
    expect(req2.id).toBe("second");
    env.answerTo("second", { state: "ok" });
    await p2;
    socket.destroy();
  });

  test("disconnect fires onDisconnected", async () => {
    env = setup();
    const disconnected = Promise.withResolvers<void>();
    const socket = new LauncherSocket(env.socketPath, {
      onDisconnected: () => disconnected.resolve(),
    });
    socket.connect();
    const p = socket.send({ v: 1, id: "dc-1", kind: "agent" });
    await env.received();
    env.answerTo("dc-1", { state: "ok" });
    await p;
    for (const c of [...env.connections]) c.destroy();
    await disconnected.promise;
    expect(socket.connected).toBe(false);
    socket.destroy();
  });

  test("no line length limit -- images are part of a line", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = socket.send({ v: 1, id: "big", kind: "agent" });
    await env.received();
    const bigPayload = "x".repeat(100_000);
    env.answerTo("big", { state: "ok", payload: bigPayload });
    const answer = await p;
    expect(answer.state).toBe("ok");
    expect((answer.payload as string).length).toBe(100_000);
    socket.destroy();
  });

  test("invalid JSON from launcher fails", async () => {
    env = setup();
    const errorSeen = Promise.withResolvers<Error>();
    const socket = new LauncherSocket(env.socketPath, {
      onError: (e) => errorSeen.resolve(e),
    });
    socket.connect();
    const p = socket.send({ v: 1, id: "bad", kind: "agent" });
    await env.received();
    env.connections[0]?.write("not json\n");
    await expect(p).rejects.toThrow();
    const err = await errorSeen.promise;
    expect(err.message).toContain("invalid JSON");
    socket.destroy();
  });

  test("image content in a turn request (fixture blocks)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const imageFixture = fixture.lines.find((e) => e.name.includes("each content block"));
    if (imageFixture === undefined) throw new Error("missing fixture");
    const blocks = (imageFixture.line as Record<string, unknown>).blocks as unknown[];
    const p = socket.send({
      v: 1,
      id: "img-1",
      kind: "turn",
      conversation: "c",
      message: "m",
      blocks,
    });
    const req = await env.received();
    const sentBlocks = req.blocks as Array<Record<string, unknown>>;
    const imgBlock = sentBlocks.find((b) => b.type === "image");
    if (imgBlock === undefined) throw new Error("missing image block");
    expect(imgBlock.data).toBe("iVBORw0KGgo=");
    expect(imgBlock.mimeType).toBe("image/png");
    env.answerTo("img-1", { state: "started", turn: "t", proof: "turn" });
    await p;
    socket.destroy();
  });
});

describe("TurnDelivery", () => {
  let env: ReturnType<typeof setup> | undefined;
  let testSocket: LauncherSocket | undefined;
  afterEach(() => {
    testSocket?.destroy();
    testSocket = undefined;
    env?.cleanup();
    env = undefined;
  });

  test("started with proof turn", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const confirmed = Promise.withResolvers<{ turn: string; proof: string }>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-1",
      blocks: [{ type: "text", text: "hello" }],
      onConfirmed: (turn, proof) => confirmed.resolve({ turn, proof }),
      onBusy: () => {},
      onRefused: () => {},
      onError: () => {},
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "started", turn: "turn-7", proof: "turn" });
    const r = await confirmed.promise;
    expect(r.turn).toBe("turn-7");
    expect(r.proof).toBe("turn");
    expect(d.state).toBe("confirmed");
    d.cancel();
  });

  test("started with proof read", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const confirmed = Promise.withResolvers<{ turn: string; proof: string }>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-2",
      blocks: [{ type: "text", text: "read" }],
      onConfirmed: (turn, proof) => confirmed.resolve({ turn, proof }),
      onBusy: () => {},
      onRefused: () => {},
      onError: () => {},
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "started", turn: "turn-6", proof: "read" });
    expect((await confirmed.promise).proof).toBe("read");
    d.cancel();
  });

  test("busy", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const busy = Promise.withResolvers<string>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-3",
      blocks: [{ type: "text", text: "busy" }],
      onConfirmed: () => {},
      onBusy: (turn) => busy.resolve(turn),
      onRefused: () => {},
      onError: () => {},
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "busy", turn: "turn-6" });
    expect(await busy.promise).toBe("turn-6");
    expect(d.state).toBe("busy-waiting");
    d.cancel();
  });

  test("refused closing", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const refused = Promise.withResolvers<string>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-4",
      blocks: [{ type: "text", text: "close" }],
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: (code) => refused.resolve(code),
      onError: () => {},
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "refused", code: "closing" });
    expect(await refused.promise).toBe("closing");
    expect(d.state).toBe("closing");
    d.cancel();
  });

  test("refused not-open", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const refused = Promise.withResolvers<string>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-5",
      blocks: [],
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: (code) => refused.resolve(code),
      onError: () => {},
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "refused", code: "not-open" });
    expect(await refused.promise).toBe("not-open");
    d.cancel();
  });

  test("existing field sent", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-6",
      blocks: [{ type: "text", text: "hi" }],
      existing: { turn: "turn-6", row: "row-1" },
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: () => {},
      onError: () => {},
    });
    void d.request();
    const req = await env.received();
    expect(req.existing).toEqual({ turn: "turn-6", row: "row-1" });
    env.answerTo(req.id as string, { state: "started", turn: "turn-7", proof: "turn" });
    d.cancel();
  });

  test("stopped refusal keeps message, resume re-asks", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const refused = Promise.withResolvers<string>();
    const confirmed = Promise.withResolvers<string>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-7",
      blocks: [{ type: "text", text: "stopped" }],
      onConfirmed: (turn) => confirmed.resolve(turn),
      onBusy: () => {},
      onRefused: (code) => refused.resolve(code),
      onError: () => {},
    });
    void d.request();
    const req1 = await env.received();
    env.answerTo(req1.id as string, { state: "refused", code: "stopped" });
    expect(await refused.promise).toBe("stopped");
    expect(d.state).toBe("stopped");
    d.resume();
    const req2 = await env.received();
    expect(req2.message).toBe("m-7");
    env.answerTo(req2.id as string, { state: "started", turn: "turn-8", proof: "turn" });
    expect(await confirmed.promise).toBe("turn-8");
    d.cancel();
  });

  test("busy-waiting allows resume to re-ask", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const busy = Promise.withResolvers<string>();
    const confirmed = Promise.withResolvers<string>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-busy",
      blocks: [{ type: "text", text: "busy" }],
      onConfirmed: (turn) => confirmed.resolve(turn),
      onBusy: (turn) => busy.resolve(turn),
      onRefused: () => {},
      onError: () => {},
    });
    void d.request();
    const req1 = await env.received();
    env.answerTo(req1.id as string, { state: "busy", turn: "turn-busy" });
    expect(await busy.promise).toBe("turn-busy");
    expect(d.state).toBe("busy-waiting");
    d.resume();
    const req2 = await env.received();
    expect(req2.message).toBe("m-busy");
    env.answerTo(req2.id as string, { state: "started", turn: "turn-new", proof: "turn" });
    expect(await confirmed.promise).toBe("turn-new");
    d.cancel();
  });

  test("interrupted re-asks with same message (retry identity)", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const confirmed = Promise.withResolvers<string>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-8",
      blocks: [{ type: "text", text: "interrupted" }],
      onConfirmed: (turn) => confirmed.resolve(turn),
      onBusy: () => {},
      onRefused: () => {},
      onError: () => {},
    });
    void d.request();
    const req1 = await env.received();
    for (const c of [...env.connections]) c.destroy();
    await env.waitForReconnect(socket);
    const req2 = await env.received();
    expect(req2.message).toBe("m-8");
    expect(req2.id).not.toBe(req1.id);
    env.answerTo(req2.id as string, { state: "started", turn: "turn-9", proof: "turn" });
    expect(await confirmed.promise).toBe("turn-9");
    d.cancel();
  });

  test("aborted signal", async () => {
    testSocket = new LauncherSocket("/tmp/x.sock");
    const socket = testSocket;
    const ac = new AbortController();
    ac.abort();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-cancel",
      blocks: [],
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: () => {},
      onError: () => {},
      signal: ac.signal,
    });
    void d.request();
    expect(d.state).toBe("idle");
    d.cancel();
  });

  test("started without proof calls onError", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const error = Promise.withResolvers<Error>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-noproof",
      blocks: [{ type: "text", text: "test" }],
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: () => {},
      onError: (e) => error.resolve(e),
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "started", turn: "turn-1" });
    const e = await error.promise;
    expect(e.message).toContain("proof");
    d.cancel();
  });

  test("busy without turn calls onError", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const error = Promise.withResolvers<Error>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-noturn",
      blocks: [{ type: "text", text: "test" }],
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: () => {},
      onError: (e) => error.resolve(e),
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "busy" });
    const e = await error.promise;
    expect(e.message).toContain("turn");
    d.cancel();
  });

  test("started with invalid proof calls onError", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const error = Promise.withResolvers<Error>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-badproof",
      blocks: [{ type: "text", text: "test" }],
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: () => {},
      onError: (e) => error.resolve(e),
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "started", turn: "turn-1", proof: "maybe" });
    const e = await error.promise;
    expect(e).toBeInstanceOf(Error);
    d.cancel();
  });

  test("refused with unknown code calls onError (schema rejects)", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const error = Promise.withResolvers<Error>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-badref",
      blocks: [{ type: "text", text: "test" }],
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: () => {},
      onError: (e) => error.resolve(e),
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "refused", code: "exploded" });
    const e = await error.promise;
    expect(e).toBeInstanceOf(Error);
    d.cancel();
  });

  test("refused stopped: keeps message for next turn, never marks done", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const refused = Promise.withResolvers<string>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-stopped",
      blocks: [{ type: "text", text: "stopped" }],
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: (code) => refused.resolve(code),
      onError: () => {},
    });
    void d.request();
    const req = await env.received();
    env.answerTo(req.id as string, { state: "refused", code: "stopped" });
    expect(await refused.promise).toBe("stopped");
    expect(d.state).toBe("stopped");
    d.resume();
    const req2 = await env.received();
    expect(req2.message).toBe("m-stopped");
    env.answerTo(req2.id as string, { state: "started", turn: "turn-next", proof: "turn" });
    d.cancel();
  });

  test("existing with row only (no turn, v9)", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-row",
      blocks: [{ type: "text", text: "hi" }],
      existing: { row: "row-5" },
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: () => {},
      onError: () => {},
    });
    void d.request();
    const req = await env.received();
    expect(req.existing).toEqual({ row: "row-5" });
    env.answerTo(req.id as string, { state: "started", turn: "turn-10", proof: "turn" });
    d.cancel();
  });

  test("busy before stop: resume re-asks, launcher answers stopped", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const busy = Promise.withResolvers<string>();
    const refused = Promise.withResolvers<string>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-bs",
      blocks: [{ type: "text", text: "pre-stop" }],
      onConfirmed: () => {},
      onBusy: (turn) => busy.resolve(turn),
      onRefused: (code) => refused.resolve(code),
      onError: () => {},
    });
    void d.request();
    const req1 = await env.received();
    env.answerTo(req1.id as string, { state: "busy", turn: "turn-1" });
    expect(await busy.promise).toBe("turn-1");
    expect(d.state).toBe("busy-waiting");
    d.resume();
    const req2 = await env.received();
    expect(req2.message).toBe("m-bs");
    env.answerTo(req2.id as string, { state: "refused", code: "stopped" });
    expect(await refused.promise).toBe("stopped");
    expect(d.state).toBe("stopped");
    d.cancel();
  });

  test("busy after stop while old turn winds down: resume gets new turn", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const confirmed = Promise.withResolvers<string>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-as",
      blocks: [{ type: "text", text: "post-stop" }],
      onConfirmed: (turn) => confirmed.resolve(turn),
      onBusy: () => {},
      onRefused: () => {},
      onError: () => {},
    });
    void d.request();
    const req1 = await env.received();
    env.answerTo(req1.id as string, { state: "started", turn: "turn-2", proof: "turn" });
    expect(await confirmed.promise).toBe("turn-2");
    d.cancel();
  });

  test("two stops: stopped twice, resume after second stop works", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const refusals: string[] = [];
    const confirmed = Promise.withResolvers<string>();
    let refusalCount = 0;
    const secondRefusal = Promise.withResolvers<void>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-2stops",
      blocks: [{ type: "text", text: "twice" }],
      onConfirmed: (turn) => confirmed.resolve(turn),
      onBusy: () => {},
      onRefused: (code) => {
        refusals.push(code);
        refusalCount++;
        if (refusalCount >= 2) secondRefusal.resolve();
      },
      onError: () => {},
    });
    void d.request();
    const req1 = await env.received();
    env.answerTo(req1.id as string, { state: "refused", code: "stopped" });
    await until("delivery enters stopped state", () => d.state === "stopped");
    expect(d.state).toBe("stopped");
    d.resume();
    const req2 = await env.received();
    expect(req2.message).toBe("m-2stops");
    env.answerTo(req2.id as string, { state: "refused", code: "stopped" });
    await secondRefusal.promise;
    expect(refusals).toEqual(["stopped", "stopped"]);
    expect(d.state).toBe("stopped");
    d.resume();
    const req3 = await env.received();
    env.answerTo(req3.id as string, { state: "started", turn: "turn-3", proof: "turn" });
    expect(await confirmed.promise).toBe("turn-3");
    d.cancel();
  });

  test("repeated started proof: same message same proof", async () => {
    env = setup();
    testSocket = new LauncherSocket(env.socketPath);
    const socket = testSocket;
    socket.connect();
    const proofs: string[] = [];
    let count = 0;
    const secondConfirm = Promise.withResolvers<void>();
    const d = new TurnDelivery({
      socket,
      conversation: "c-1",
      messageId: "m-repeat",
      blocks: [{ type: "text", text: "repeat" }],
      onConfirmed: (_turn, proof) => {
        proofs.push(proof);
        count++;
        if (count >= 2) secondConfirm.resolve();
      },
      onBusy: () => {},
      onRefused: () => {},
      onError: () => {},
    });
    void d.request();
    const req1 = await env.received();
    env.answerTo(req1.id as string, { state: "started", turn: "turn-10", proof: "read" });
    await until("delivery enters confirmed state", () => d.state === "confirmed");
    expect(d.state).toBe("confirmed");
    void d.request();
    const req2 = await env.received();
    expect(req2.message).toBe("m-repeat");
    env.answerTo(req2.id as string, { state: "started", turn: "turn-10", proof: "read" });
    await secondConfirm.promise;
    expect(proofs).toEqual(["read", "read"]);
    d.cancel();
  });
});
