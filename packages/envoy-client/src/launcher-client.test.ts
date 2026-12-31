import { afterEach, describe, expect, jest, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { getEventListeners } from "node:events";
import { mkdtempSync, rmSync } from "node:fs";
import { createServer, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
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
  LauncherWaitBodySchema,
} from "@legion/contracts/launcher";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { until } from "@legion/test-fixtures/wait";
import fixtureData from "../../contracts/fixtures/launcher/lines.json";
import {
  type ConversationState,
  ConversationWatcher,
  createLauncherClient,
  LauncherSocket,
  type LauncherWireLine,
  requestAgent,
  requestDeclareWait,
  requestEnding,
  requestStartTask,
  requestStop,
  TurnDelivery,
} from "./launcher-client";

function setup() {
  const dir = mkdtempSync(join(tmpdir(), "lc-test-"));
  const socketPath = join(dir, "test.sock");
  const connections: Socket[] = [];
  const lines: { text: string; socket: Socket }[] = [];
  const waiters: Array<(v: { text: string; socket: Socket }) => void> = [];
  const server = createServer((conn) => {
    connections.push(conn);
    let buf = "";
    conn.setEncoding("utf8");
    conn.on("data", (chunk: string) => {
      buf += chunk;
      for (let end = buf.indexOf("\n"); end >= 0; end = buf.indexOf("\n")) {
        const entry = { text: buf.slice(0, end), socket: conn };
        buf = buf.slice(end + 1);
        const w = waiters.shift();
        if (w) w(entry);
        else lines.push(entry);
      }
    });
    conn.on("close", () => {
      const idx = connections.indexOf(conn);
      if (idx >= 0) connections.splice(idx, 1);
    });
  });
  server.listen(socketPath);
  return {
    dir,
    socketPath,
    connections,
    server,
    received(): Promise<Record<string, unknown>> {
      const e = lines.shift();
      if (e) return Promise.resolve(JSON.parse(e.text) as Record<string, unknown>);
      const { promise, resolve } = Promise.withResolvers<Record<string, unknown>>();
      waiters.push(({ text }) => resolve(JSON.parse(text) as Record<string, unknown>));
      return promise;
    },
    answerTo(id: string, data: Record<string, unknown>): void {
      const c = connections[connections.length - 1];
      if (!c) throw new Error("no connection");
      c.write(`${JSON.stringify({ id, ...data })}\n`);
    },
    rawWrite(bytes: string): void {
      const c = connections[connections.length - 1];
      if (!c) throw new Error("no connection");
      c.write(bytes);
    },
    async waitForReconnect(socket: LauncherSocket): Promise<void> {
      await until("socket reconnects", () => socket.connected);
    },
    cleanup(): void {
      for (const c of connections) c.destroy();
      connections.length = 0;
      lines.length = 0;
      waiters.length = 0;
      server.close();
      rmSync(dir, { recursive: true, force: true });
    },
  };
}

const fixture = fixtureData as {
  lines: Array<{
    name: string;
    reader: string;
    is: string;
    line: Record<string, unknown>;
    reads?: Record<string, unknown>;
  }>;
  refused: Array<{ name: string; reader: string; line: Record<string, unknown>; version?: number }>;
};

function _fixturesByReader(reader: string) {
  return fixture.lines.filter((e) => e.reader === reader);
}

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
    WaitBody: LauncherWaitBodySchema,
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
    WaitBody: LauncherWaitBodySchema,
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
    env.answerTo(req.id as string, { state: "not-open" });
    env.answerTo(req.id as string, { state: "open", conversation: "c-1", cwd: "/w", turn: "t-1" });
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
    env.answerTo(req.id as string, {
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
    expect(req1.after).toBe("last-ended");
    env.answerTo(req1.id as string, {
      state: "open",
      conversation: "c1",
      cwd: "/w",
      turn: "turn-1",
    });
    await until("first state callback fires", () => count >= 1);
    expect(w.lastTurn).toBe("last-ended");
    env.connections[env.connections.length - 1]?.destroy();
    const req2 = await env.received();
    expect(req2.after).toBe("last-ended");
    env.answerTo(req2.id as string, {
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
    expect(req.after).toBe("prev");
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
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "t-1", reason: "stopped" },
    });
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, { state: "open", cwd: "/w" });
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
    env.answerTo(req.id as string, {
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
    expect(req1.after).toBeUndefined();
    env.answerTo(req1.id as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "turn-1", reason: "completed" },
    });
    await until("first state callback with ended turn", () => count >= 1);
    expect(w.lastTurn).toBe("turn-1");
    env.connections[env.connections.length - 1]?.destroy();
    const req2 = await env.received();
    expect(req2.after).toBe("turn-1");
    expect(req2.kind).toBe("conversation");
    env.answerTo(req2.id as string, {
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
    env.answerTo(req1.id as string, { state: "open", conversation: "c-1", cwd: "/w" });
    await until("initial state callback", () => stateCount >= 1);

    env.connections[env.connections.length - 1]?.destroy();

    const req2 = await env.received();
    expect(req2.kind).toBe("conversation");

    env.answerTo(req2.id as string, { state: "open", conversation: "c-1", cwd: "/w" });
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
    env.answerTo(req1.id as string, {
      state: "open",
      conversation: "c-1",
      cwd: "/w",
      ended: { turn: "turn-1", reason: "completed" },
    });
    await until("first state callback in gap test", () => count >= 1);
    env.connections[env.connections.length - 1]?.destroy();
    const req2 = await env.received();
    env.answerTo(req2.id as string, {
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
        ids.push(req.id as string);
        serverRequests++;
        if (serverRequests === 2) {
          env.answerTo(req.id as string, { state: "started", turn: "t-retry", proof: "turn" });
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
        ids.push(req.id as string);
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
        ids.push(req.id as string);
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

  test("startTask after destroy rejects immediately", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    c.destroy();
    await expect(c.startTask()).rejects.toThrow("launcher client destroyed");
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
    env.answerTo(req.id as string, { state: "stopped" });
    expect((await p).state).toBe("stopped");
    socket.destroy();
  });

  test("nothing", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStop(socket, "c1", "t2");
    const req = await env.received();
    env.answerTo(req.id as string, { state: "nothing" });
    expect((await p).state).toBe("nothing");
    socket.destroy();
  });

  test("not-known", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStop(socket, "c1", "t3");
    const req = await env.received();
    env.answerTo(req.id as string, { state: "not-known" });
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
    env.answerTo(req.id as string, { state: "maybe" });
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
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, { state: "refused", code: "version", supported: [1] });
    await expect(p).rejects.toThrow("agent request refused");
    socket.destroy();
  });

  test("partial launch triple: attempt without launch rejects", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestAgent(socket);
    const req = await env.received();
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, {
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
    env.answerTo(req.id as string, {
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

describe("requestStartTask", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("may-start with launch triple (fixture values)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStartTask(socket);
    const req = await env.received();
    env.answerTo(req.id as string, {
      state: "may-start",
      issue: "LEGION-208",
      task: "build-api",
      attempt: "3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d",
      launch: 2,
      binding_id: "c1d2e3f4-0516-4728-8394-a5b6c7d8e9f0",
    });
    const r = await p;
    expect(r.state).toBe("may-start");
    if (r.state === "may-start") {
      expect(r.issue).toBe("LEGION-208");
      expect(r.task).toBe("build-api");
      expect(r.attempt).toBe("3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d");
      expect(r.launch).toBe(2);
      expect(r.binding_id).toBe("c1d2e3f4-0516-4728-8394-a5b6c7d8e9f0");
    }
    socket.destroy();
  });

  test("may-start without launch triple rejects (missing fields)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStartTask(socket);
    const req = await env.received();
    env.answerTo(req.id as string, { state: "may-start", issue: "LEGION-208", task: "build-api" });
    await expect(p).rejects.toThrow();
    socket.destroy();
  });

  test("wait", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStartTask(socket);
    const req = await env.received();
    env.answerTo(req.id as string, { state: "wait", reason: "paused" });
    expect((await p).state).toBe("wait");
    socket.destroy();
  });

  test("none", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStartTask(socket);
    const req = await env.received();
    env.answerTo(req.id as string, { state: "none" });
    expect((await p).state).toBe("none");
    socket.destroy();
  });

  test("version refusal throws (must not become none)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStartTask(socket);
    const req = await env.received();
    env.answerTo(req.id as string, { state: "refused", code: "version", supported: [1] });
    await expect(p).rejects.toThrow("start-task refused");
    socket.destroy();
  });

  for (const field of ["issue", "task", "attempt", "launch", "binding_id"] as const) {
    test(`wrong case ${field} rejects`, async () => {
      env = setup();
      const socket = new LauncherSocket(env.socketPath);
      socket.connect();
      const p = requestStartTask(socket);
      const req = await env.received();
      const good: Record<string, unknown> = {
        state: "may-start",
        issue: "LEGION-208",
        task: "build-api",
        attempt: "3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d",
        launch: 2,
        binding_id: "c1d2e3f4-0516-4728-8394-a5b6c7d8e9f0",
      };
      const bad = { ...good };
      bad[field.toUpperCase()] = bad[field];
      delete bad[field];
      env.answerTo(req.id as string, bad);
      await expect(p).rejects.toThrow();
      socket.destroy();
    });
  }

  for (const v of [0, 1.1, "2", null]) {
    test(`bad launch ${String(v)} rejects`, async () => {
      env = setup();
      const socket = new LauncherSocket(env.socketPath);
      socket.connect();
      const p = requestStartTask(socket);
      const req = await env.received();
      env.answerTo(req.id as string, {
        state: "may-start",
        issue: "LEGION-208",
        task: "build-api",
        attempt: "3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d",
        launch: v,
        binding_id: "c1d2e3f4-0516-4728-8394-a5b6c7d8e9f0",
      });
      await expect(p).rejects.toThrow();
      socket.destroy();
    });
  }

  test("may-start with unknown optional field passes", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestStartTask(socket);
    const req = await env.received();
    env.answerTo(req.id as string, {
      state: "may-start",
      issue: "LEGION-208",
      task: "build-api",
      attempt: "3f1c0c9e-3d1d-4f35-9f63-7f1a5a1b2c3d",
      launch: 2,
      binding_id: "c1d2e3f4-0516-4728-8394-a5b6c7d8e9f0",
      future: "optional",
    });
    const r = await p;
    expect(r.state).toBe("may-start");
    socket.destroy();
  });
});

describe("requestDeclareWait", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test("answered with string body (fixture)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestDeclareWait(socket, "wk-1");
    const req = await env.received();
    expect(req.key).toBe("wk-1");
    env.answerTo(req.id as string, {
      state: "answered",
      status: 200,
      body: '{"id":"0b9f3c0e","current":true}\n',
    });
    const r = await p;
    expect(r.state).toBe("answered");
    if (r.state === "answered") {
      expect(r.status).toBe(200);
      expect(typeof r.body).toBe("string");
    }
    socket.destroy();
  });

  test("saved", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestDeclareWait(socket, "wk-2");
    const req = await env.received();
    env.answerTo(req.id as string, { state: "saved" });
    expect((await p).state).toBe("saved");
    socket.destroy();
  });

  test("version refusal throws (must not become saved)", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestDeclareWait(socket, "wk-3");
    const req = await env.received();
    env.answerTo(req.id as string, { state: "refused", code: "version", supported: [1] });
    await expect(p).rejects.toThrow("declare-wait refused");
    socket.destroy();
  });

  test("answered with object body rejects", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestDeclareWait(socket, "wk-obj");
    const req = await env.received();
    env.answerTo(req.id as string, { state: "answered", status: 200, body: { ok: true } });
    await expect(p).rejects.toThrow();
    socket.destroy();
  });

  test("answered with large string body passes", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestDeclareWait(socket, "wk-big");
    const req = await env.received();
    const bigBody = `${"x".repeat(70_000)}\u03bb`;
    env.answerTo(req.id as string, { state: "answered", status: 200, body: bigBody });
    const r = await p;
    expect(r.state).toBe("answered");
    if (r.state === "answered") {
      expect(r.body).toBe(bigBody);
    }
    socket.destroy();
  });
});

describe("requestEnding", () => {
  let env: ReturnType<typeof setup> | undefined;
  afterEach(() => {
    env?.cleanup();
    env = undefined;
  });

  test.each([
    { answer: { state: "noted" }, noted: true },
    { answer: { state: "refused", code: "version", supported: [2] }, noted: false },
  ])("$answer.state", async ({ answer, noted }) => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestEnding(socket, "the role is held");
    const req = await env.received();
    expect(req).toMatchObject({ kind: "ending", reason: "the role is held" });
    env.answerTo(req.id as string, answer);
    expect(await p).toBe(noted);
    socket.destroy();
  });

  test("a launcher that does not know the request does not hold the end up", async () => {
    env = setup();
    const socket = new LauncherSocket(env.socketPath);
    socket.connect();
    const p = requestEnding(socket, "the role is held");
    await env.received();
    expect(await p).toBe(false);
    socket.destroy();
  });

  test("a destroyed client answers at once", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    c.destroy();
    expect(await c.ending("the role is held")).toBe(false);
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
    expect(answer.future_field).toBe(42);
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
    env.answerTo(req.id as string, { state: "busy", turn: "turn-6", Turn: "turn-5" });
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
    expect(first.later).toBeNull();
    expect((first.ended as Record<string, unknown>).cost).toBe(0.25);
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
    env.answerTo(req.id as string, { state: "started", turn: "t-1", proof: "turn" });
    expect(await p).toEqual({ outcome: "confirmed", turn: "t-1", proof: "turn" });
    c.destroy();
  });

  test("deliver busy", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m1", [{ type: "text", text: "hi" }]);
    const req = await env.received();
    env.answerTo(req.id as string, { state: "busy", turn: "other" });
    expect(await p).toEqual({ outcome: "busy", turn: "other" });
    c.destroy();
  });

  test("deliver closing", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m1", [{ type: "text", text: "hi" }]);
    const req = await env.received();
    env.answerTo(req.id as string, { state: "refused", code: "closing" });
    expect(await p).toEqual({ outcome: "closing" });
    c.destroy();
  });

  test("deliver stopped (v9)", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m-stop", [{ type: "text", text: "hi" }]);
    const req = await env.received();
    env.answerTo(req.id as string, { state: "refused", code: "stopped" });
    expect(await p).toEqual({ outcome: "stopped" });
    c.destroy();
  });

  test("deliver other-conversation", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m1", [{ type: "text", text: "hi" }]);
    const req = await env.received();
    env.answerTo(req.id as string, { state: "refused", code: "other-conversation" });
    expect(await p).toEqual({ outcome: "refused", code: "other-conversation" });
    c.destroy();
  });

  test("deliver with existing", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.deliver("c1", "m1", [{ type: "text", text: "hi" }], { turn: "prev", row: "r1" });
    const req = await env.received();
    expect(req.existing).toEqual({ turn: "prev", row: "r1" });
    env.answerTo(req.id as string, { state: "started", turn: "t-2", proof: "turn" });
    expect((await p).outcome).toBe("confirmed");
    c.destroy();
  });

  test("stop", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.stop("c1", "t-1");
    const req = await env.received();
    env.answerTo(req.id as string, { state: "stopped" });
    expect((await p).state).toBe("stopped");
    c.destroy();
  });

  test("agent", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.agent();
    const req = await env.received();
    env.answerTo(req.id as string, {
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

  test("startTask", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.startTask();
    const req = await env.received();
    env.answerTo(req.id as string, {
      state: "may-start",
      issue: "T-1",
      task: "do",
      attempt: "a",
      launch: 1,
      binding_id: "b",
    });
    expect((await p).state).toBe("may-start");
    c.destroy();
  });

  test("declareWait", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p = c.declareWait("wk-1");
    const req = await env.received();
    env.answerTo(req.id as string, { state: "answered", status: 200, body: "ok" });
    expect((await p).state).toBe("answered");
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
    expect(r1.id).not.toBe(r2.id);
    env.answerTo(r1.id as string, { state: "started", turn: "t-1", proof: "turn" });
    env.answerTo(r2.id as string, { state: "started", turn: "t-2", proof: "turn" });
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
    env.answerTo(probeReq.id as string, { state: "started", turn: "t-1", proof: "turn" });
    await probeP;
    for (const conn of [...env.connections]) conn.destroy();
    await disconnected.promise;
    await env.waitForReconnect(c.socket);
    const p = c.deliver("c1", "after-reconnect", [{ type: "text", text: "again" }]);
    const req = await env.received();
    expect(req.message).toBe("after-reconnect");
    env.answerTo(req.id as string, { state: "started", turn: "t-2", proof: "turn" });
    expect((await p).outcome).toBe("confirmed");
    c.destroy();
  });

  test("stable message ID across retries", async () => {
    env = setup();
    const c = createLauncherClient({ socketPath: env.socketPath });
    const p1 = c.deliver("c1", "stable-id", [{ type: "text", text: "hi" }]);
    const req1 = await env.received();
    expect(req1.message).toBe("stable-id");
    env.answerTo(req1.id as string, { state: "started", turn: "t-1", proof: "turn" });
    await p1;
    const p2 = c.deliver("c1", "stable-id", [{ type: "text", text: "hi" }]);
    const req2 = await env.received();
    expect(req2.message).toBe("stable-id");
    expect(req2.id).not.toBe(req1.id);
    env.answerTo(req2.id as string, { state: "started", turn: "t-2", proof: "turn" });
    await p2;
    c.destroy();
  });
});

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
  LauncherAgentIdentitySchema,
  LauncherAgentRequestSchema,
  LauncherConversationNotOpenSchema,
  LauncherConversationOpenSchema,
  LauncherConversationRequestSchema,
  LauncherDeclareWaitRequestSchema,
  LauncherEndingNotedSchema,
  LauncherEndingRequestSchema,
  LauncherExistingMessageSchema,
  LauncherMayStartSchema,
  LauncherMustWaitSchema,
  LauncherNoTaskSchema,
  LauncherSavedReportSchema,
  LauncherSavedWaitSchema,
  LauncherStartTaskRequestSchema,
  LauncherStopRequestSchema,
  LauncherStopResultSchema,
  LauncherTurnBusySchema,
  LauncherTurnRefusedSchema,
  LauncherTurnRequestSchema,
  LauncherTurnStartedSchema,
  LauncherVersionRefusedSchema,
  LauncherWaitAnsweredSchema,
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
  EndingRequest: LauncherEndingRequestSchema,
  EndingNoted: LauncherEndingNotedSchema,
  WaitBody: LauncherWaitBodySchema,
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
  WaitBody: LauncherWaitBodySchema,
};

describe("fixture validation (6725ace2 — v9/v10)", () => {
  test(`fixture counts: ${fixtureData.lines.length} valid, ${fixtureData.refused.length} refused`, () => {
    expect(fixtureData.lines.length).toBe(54);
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
