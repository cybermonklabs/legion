import { expect, test } from "bun:test";
import { DOCUMENT_ANSWER_START_MESSAGE } from "@legion/contracts/dispatch-api-limits";
import { Y } from "@legion/proof-editor/sync-wire";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import { DocWire, decodeFrame, type WireEnd } from "../witness/doc-wire";

// The witness's document-socket gate (`DocWire`, e2e/witness/doc-wire.ts), one row for each line
// of the plan's "The gate's state table", against a fake pair of socket ends that keep what each
// was sent and how each was closed. Frames are built the way a Hocuspocus peer writes them, as
// e2e/__tests__/visual-guard.test.ts builds them, so nothing a row checks comes from the code
// under test. The last row holds the gate's strict decoding.

const DOCUMENT = "the-document";

/** A frame of `DOCUMENT`: its name, the message type, then what `fields` writes. */
function frame(type: number, fields: (encoder: Encoder) => void): Buffer {
  const encoder = createEncoder();
  writeVarString(encoder, DOCUMENT);
  writeVarUint(encoder, type);
  fields(encoder);
  return Buffer.from(toUint8Array(encoder));
}

/** A Yjs update frame carrying `text` typed into a fresh document. */
function update(text: string): Buffer {
  const doc = new Y.Doc();
  doc.getText("t").insert(0, text);
  return frame(0, (encoder) => {
    writeVarUint(encoder, 2);
    writeVarUint8Array(encoder, Y.encodeStateAsUpdate(doc));
  });
}

/** The server's authentication answer granting `scope`. */
function authenticated(scope: string): Buffer {
  return frame(2, (encoder) => {
    writeVarUint(encoder, 2);
    writeVarString(encoder, scope);
  });
}

/** One end of a fake socket: what it was sent, and each close it was asked for. */
class FakeEnd implements WireEnd {
  readonly sent: (string | Buffer)[] = [];
  readonly closed: { code?: number; reason?: string }[] = [];
  send(message: string | Buffer): void {
    this.sent.push(message);
  }
  close(options: { code?: number; reason?: string }): void {
    this.closed.push(options);
  }
}

/** A gate of page `A` and one connection through it, between a fake page and a fake server. */
function opened(wire = new DocWire("A", () => 1_000)) {
  const page = new FakeEnd();
  const server = new FakeEnd();
  return { connection: wire.connect(page, () => server), page, server, wire };
}

/** A connection through `wire` whose dial counts each time the gate opens its server end. */
function dialled(wire: DocWire) {
  const page = new FakeEnd();
  const server = new FakeEnd();
  const dials = { count: 0 };
  const connection = wire.connect(page, () => {
    dials.count += 1;
    return server;
  });
  return { connection, dials, page, server };
}

const bytesOf = (message: Buffer) => message.toString("base64");

test("forwarding, a page frame: sent to the server, logged", () => {
  const { connection, page, server, wire } = opened();
  const frameSent = update("typed");
  connection.pageFrame(frameSent);
  expect(server.sent).toEqual([frameSent]);
  expect(page.sent).toEqual([]);
  expect(wire.frames).toMatchObject([
    {
      at: 1_000,
      bytes: bytesOf(frameSent),
      connection: "A#1",
      direction: "out",
      frame: { document: DOCUMENT, kind: "sync", step: "update" },
      page: "A",
      phase: "baseline",
    },
  ]);
});

test("forwarding, a server frame: sent to the page, logged, and an authentication frame's scope recorded", () => {
  const { connection, page, server, wire } = opened();
  const answer = authenticated("read-write");
  connection.serverFrame(answer);
  expect(page.sent).toEqual([answer]);
  expect(server.sent).toEqual([]);
  expect(wire.frames).toMatchObject([
    { direction: "in", frame: { kind: "auth", subtype: "authenticated" }, phase: "baseline" },
  ]);
  expect(wire.admissions).toEqual([
    { at: 1_000, connection: "A#1", page: "A", phase: "baseline", scope: "read-write" },
  ]);
});

test("holding out, a page frame: queued and logged held, not sent", () => {
  const { connection, server, wire } = opened();
  wire.hold("out");
  connection.pageFrame(update("held"));
  expect(server.sent).toEqual([]);
  expect(wire.frames).toMatchObject([{ direction: "out", fate: "queued", phase: "held" }]);
  expect(wire.queued("out")).toHaveLength(1);
});

test("holding out, a server frame: sent to the page", () => {
  const { connection, page, wire } = opened();
  wire.hold("out");
  const answer = update("from the server");
  connection.serverFrame(answer);
  expect(page.sent).toEqual([answer]);
  expect(wire.queued("in")).toEqual([]);
});

test("holding in, a server frame: queued and logged held, not sent", () => {
  const { connection, page, wire } = opened();
  wire.hold("in");
  connection.serverFrame(update("relayed"));
  expect(page.sent).toEqual([]);
  expect(wire.frames).toMatchObject([{ direction: "in", fate: "queued", phase: "held" }]);
  expect(wire.queued("in")).toHaveLength(1);
});

test("holding in, a page frame: sent to the server unless out is held", () => {
  const { connection, server, wire } = opened();
  wire.hold("in");
  const first = update("first");
  connection.pageFrame(first);
  expect(server.sent).toEqual([first]);
  wire.hold("out");
  connection.pageFrame(update("second"));
  expect(server.sent).toEqual([first]);
  expect(wire.queued("out")).toHaveLength(1);
});

test("holding out, release out: the queue sent in order, each frame logged released with its place", () => {
  const { connection, server, wire } = opened();
  wire.hold("out");
  const frames = [update("one"), update("two"), update("three")];
  for (const held of frames) connection.pageFrame(held);
  expect(wire.release("out")).toBe(3);
  expect(server.sent).toEqual(frames);
  const fates = wire.frames.filter((entry) => entry.phase === "held").map((entry) => entry.fate);
  expect(fates).toEqual(["released", "released", "released"]);
  expect(
    wire.frames
      .filter((entry) => entry.phase === "released")
      .map(({ bytes, direction, place }) => ({ bytes, direction, place }))
  ).toEqual(frames.map((held, place) => ({ bytes: bytesOf(held), direction: "out", place })));
  expect(wire.releases).toEqual([{ at: 1_000, direction: "out", sent: 3 }]);
  expect(wire.holding("out")).toBe(false);
});

test("holding in, release in: the queue sent to the page in order, each logged", () => {
  const { connection, page, wire } = opened();
  wire.hold("in");
  const frames = [update("relayed one"), update("relayed two")];
  for (const held of frames) connection.serverFrame(held);
  expect(wire.release("in")).toBe(2);
  expect(page.sent).toEqual(frames);
  expect(
    wire.frames
      .filter((entry) => entry.phase === "released")
      .map(({ direction, place }) => ({ direction, place }))
  ).toEqual([
    { direction: "in", place: 0 },
    { direction: "in", place: 1 },
  ]);
});

test("released, a page frame: sent, logged after-merge", () => {
  const { connection, server, wire } = opened();
  wire.hold("out");
  wire.release("out");
  const cleanup = update("cleanup");
  connection.pageFrame(cleanup);
  expect(server.sent).toEqual([cleanup]);
  expect(wire.frames).toMatchObject([{ direction: "out", phase: "after-merge" }]);
});

test("any state, the server closes: the page gets the same code and reason, and the close is recorded with its connection", () => {
  const { connection, page, server, wire } = opened();
  connection.serverClosed(4409, "DOC_SCHEMA");
  expect(page.closed).toEqual([{ code: 4409, reason: "DOC_SCHEMA" }]);
  expect(server.closed).toEqual([]);
  expect(wire.closes).toEqual([
    {
      at: 1_000,
      by: "server",
      code: 4409,
      connection: "A#1",
      means: "outside the schema",
      page: "A",
      reason: "DOC_SCHEMA",
      unsent: 0,
    },
  ]);
  connection.pageFrame(update("after the close"));
  expect(server.sent).toEqual([]);
  expect(wire.frames).toEqual([]);
});

test("any state, the page closes: the server's side is closed, and the close is recorded", () => {
  const wire = new DocWire("A", () => 1_000);
  const first = opened(wire);
  first.connection.pageClosed(1000, "the page left");
  expect(first.server.closed).toEqual([{ code: 1000, reason: "the page left" }]);
  // 1006 is a code a browser never lets a script send, so the server's side closes with none.
  const second = opened(wire);
  second.connection.pageClosed(1006, undefined);
  expect(second.server.closed).toEqual([{}]);
  expect(wire.closes.map(({ by, code, connection }) => ({ by, code, connection }))).toEqual([
    { by: "page", code: 1000, connection: "A#1" },
    { by: "page", code: 1006, connection: "A#2" },
  ]);
});

test("holding, the socket closes with frames queued: the queued frames recorded as never sent", () => {
  const { connection, server, wire } = opened();
  wire.hold("out");
  wire.hold("in");
  connection.pageFrame(update("held out"));
  connection.serverFrame(update("held in"));
  connection.serverClosed(1012, "the server restarts");
  expect(wire.frames.map((entry) => entry.fate)).toEqual(["never sent", "never sent"]);
  expect(wire.closes).toMatchObject([{ by: "server", unsent: 2 }]);
  expect(wire.release("out")).toBe(0);
  expect(wire.release("in")).toBe(0);
  expect(server.sent).toEqual([]);
});

test("any state, the page opens a new connection: a new connection id, and the page's holds apply to it", () => {
  const wire = new DocWire("A", () => 1_000);
  const first = opened(wire);
  wire.hold("out");
  first.connection.serverClosed(1012, "the server restarts");
  const second = opened(wire);
  expect(second.connection.id).toBe("A#2");
  expect(wire.current()).toBe("A#2");
  const held = update("typed on the reconnect");
  second.connection.pageFrame(held);
  expect(second.server.sent).toEqual([]);
  expect(wire.queued("out")).toMatchObject([{ connection: "A#2", phase: "held" }]);
  expect(wire.release("out")).toBe(1);
  expect(second.server.sent).toEqual([held]);
});

test("each frame decodes strictly: a byte past its message, a field past its end or a text frame is malformed, and is logged so", () => {
  const good = update("good");
  expect(decodeFrame(good)).toMatchObject({ kind: "sync", step: "update" });
  expect(decodeFrame(authenticated("readonly"))).toMatchObject({
    kind: "auth",
    subtype: "authenticated",
    text: "readonly",
  });
  const trailing = Buffer.concat([good, Buffer.from([0])]);
  expect(decodeFrame(trailing)).toMatchObject({ kind: "malformed" });
  expect(decodeFrame(good.subarray(0, good.length - 1))).toMatchObject({ kind: "malformed" });
  expect(decodeFrame("a text frame")).toMatchObject({ kind: "malformed" });
  const unknownAuth = frame(2, (encoder) => {
    writeVarUint(encoder, 7);
    writeVarString(encoder, "?");
  });
  expect(decodeFrame(unknownAuth)).toMatchObject({ kind: "malformed" });
  const { connection, server, wire } = opened();
  connection.pageFrame(trailing);
  expect(server.sent).toEqual([trailing]);
  expect(wire.frames).toMatchObject([{ frame: { kind: "malformed" } }]);
});

test("a harness sever closes every open link with 1012, never a server refusal, drops its queued frames and leaves the reconnect held", async () => {
  const wire = new DocWire("B", () => 2_000);
  const first = opened(wire);
  const second = opened(wire);
  wire.hold("out");
  wire.hold("in");
  first.connection.pageFrame(update("first local"));
  first.connection.serverFrame(update("never received"));
  second.connection.pageFrame(update("second local"));
  expect(await wire.sever()).toBe(2);
  const close = { code: 1012, reason: "witness transport blip" };
  for (const { page, server } of [first, second]) {
    expect(page.closed).toEqual([close]);
    expect(server.closed).toEqual([{}]);
  }
  expect(wire.closes).toEqual([
    { ...close, at: 2_000, by: "harness", connection: "B#1", page: "B", unsent: 2 },
    { ...close, at: 2_000, by: "harness", connection: "B#2", page: "B", unsent: 1 },
  ]);
  expect(wire.closes.filter(({ by }) => by === "server")).toEqual([]);
  expect(wire.frames.map(({ fate }) => fate)).toEqual(["never sent", "never sent", "never sent"]);
  expect(wire.queued("out")).toEqual([]);
  expect(wire.queued("in")).toEqual([]);
  // The close callbacks can follow the sever; neither side gets relabelled.
  first.connection.serverClosed(1012, "witness transport blip");
  second.connection.pageClosed(1006, undefined);
  expect(wire.closes).toHaveLength(2);
  expect(await wire.sever()).toBe(0);
  const reconnected = opened(wire);
  const typed = update("typing retained on reconnect");
  reconnected.connection.pageFrame(typed);
  expect(reconnected.server.sent).toEqual([]);
  expect(wire.queued("out")).toMatchObject([{ connection: "B#3", fate: "queued" }]);
  expect(wire.holding("in")).toBe(true);
  expect(wire.release("out")).toBe(1);
  expect(reconnected.server.sent).toEqual([typed]);
  expect(first.server.sent).toEqual([]);
  expect(second.server.sent).toEqual([]);
});

test("held both ways and kept off the server, the page's next link dials no server until the gate reaches the server, then the release sends what the page wrote", () => {
  const wire = new DocWire("B", () => 2_000);
  wire.hold("out");
  wire.hold("in");
  wire.keepOffServer();
  const away = dialled(wire);
  const typed = update("typed while away");
  away.connection.pageFrame(typed);
  expect(away.dials.count).toBe(0);
  expect(wire.queued("out")).toMatchObject([{ connection: "B#1", fate: "queued" }]);
  expect(() => wire.release("out")).toThrow("off the server");
  expect(wire.holding("out")).toBe(true);
  expect(wire.reachServer()).toEqual(["B#1"]);
  expect(away.dials.count).toBe(1);
  expect(away.server.sent).toEqual([]);
  const relayed = update("sent once the server holds the link");
  away.connection.serverFrame(relayed);
  expect(wire.queued("in")).toMatchObject([{ connection: "B#1", fate: "queued" }]);
  expect(wire.release("out")).toBe(1);
  expect(away.server.sent).toEqual([typed]);
  expect(wire.release("in")).toBe(1);
  expect(away.page.sent).toEqual([relayed]);
  // Once the gate reached the server, a link the page opens dials it at once.
  const later = dialled(wire);
  expect(later.dials.count).toBe(1);
  const after = update("after");
  later.connection.pageFrame(after);
  expect(later.server.sent).toEqual([after]);
  expect(wire.reachServer()).toEqual([]);
});

test("a link kept off the server that closes, or that the harness severs, is never dialled; keeping links off needs both directions held", async () => {
  const wire = new DocWire("B", () => 2_000);
  wire.hold("out");
  expect(() => wire.keepOffServer()).toThrow("holds both ways");
  wire.hold("in");
  wire.keepOffServer();
  const left = dialled(wire);
  left.connection.pageFrame(update("never sent"));
  left.connection.pageClosed(1000, "the page left");
  const severed = dialled(wire);
  expect(await wire.sever()).toBe(1);
  expect(severed.page.closed).toEqual([{ code: 1012, reason: "witness transport blip" }]);
  expect(wire.closes).toMatchObject([
    { by: "page", connection: "B#1", unsent: 1 },
    { by: "harness", connection: "B#2", unsent: 0 },
  ]);
  expect(wire.reachServer()).toEqual([]);
  expect(left.dials.count + severed.dials.count).toBe(0);
});

test("a Stateless message decodes with the text it carries, strictly", () => {
  const start = frame(5, (encoder) => writeVarString(encoder, DOCUMENT_ANSWER_START_MESSAGE));
  expect(decodeFrame(start)).toEqual({
    document: DOCUMENT,
    kind: "stateless",
    text: DOCUMENT_ANSWER_START_MESSAGE,
  });
  expect(decodeFrame(Buffer.concat([start, Buffer.from([0])]))).toMatchObject({
    kind: "malformed",
  });
});
