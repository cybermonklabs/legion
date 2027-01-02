import { afterEach, expect, test } from "bun:test";
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import displayTrees from "../../web/src/features/refs/__fixtures__/display-trees.json";
import { markdownTree } from "./documents";
import { UnmodelledRequest } from "./endpoint";
import {
  CONVERSATION_KEY,
  CONVERSATION_SPEC,
  conversationScenario,
} from "./scenarios/conversation";
import { shellScenario } from "./scenarios/shell";
import { type Fake, startFake } from "./server";

interface Frame {
  readonly type: number;
  readonly step?: number;
  readonly payload?: Uint8Array;
  readonly status?: number;
  readonly scope?: string;
}

interface Block {
  readonly from: number;
  readonly id: string;
  readonly to: number;
  readonly type: string;
}

interface Edge {
  readonly excerpt: { readonly block_id: string; readonly text: string };
  readonly node: { readonly block_id: string; readonly id: string };
}

const started: Fake[] = [];
const sockets: WebSocket[] = [];

afterEach(async () => {
  for (const socket of sockets.splice(0)) socket.close();
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

function launch(scenario = conversationScenario()): Fake {
  const fake = startFake({ endpoints: scenario.endpoints, log: () => {}, world: scenario.world });
  started.push(fake);
  return fake;
}

function framed(type: number, write: (encoder: Encoder) => void): Uint8Array<ArrayBuffer> {
  const encoder = createEncoder();
  writeVarString(encoder, CONVERSATION_SPEC);
  writeVarUint(encoder, type);
  write(encoder);
  return new Uint8Array(toUint8Array(encoder));
}

function decoded(bytes: Uint8Array): Frame {
  const decoder = createDecoder(bytes);
  readVarString(decoder);
  const type = readVarUint(decoder);
  switch (type) {
    case MessageType.Auth: {
      const subtype = readVarUint(decoder);
      return { scope: readVarString(decoder), status: subtype, type };
    }
    case MessageType.Sync: {
      const step = readVarUint(decoder);
      return { payload: readVarUint8Array(decoder), step, type };
    }
    case MessageType.SyncStatus:
      return { status: readVarUint(decoder), type };
    case MessageType.Awareness:
      return { payload: readVarUint8Array(decoder), type };
    default:
      return { type };
  }
}

class Peer {
  readonly frames: Frame[] = [];
  readonly doc = new Y.Doc();
  private waiting: (() => void)[] = [];

  private constructor(readonly socket: WebSocket) {
    socket.binaryType = "arraybuffer";
    socket.addEventListener("message", (event) => {
      this.frames.push(decoded(new Uint8Array(event.data as ArrayBuffer)));
      for (const wake of this.waiting.splice(0)) wake();
    });
  }

  static async open(fake: Fake, id = CONVERSATION_SPEC): Promise<Peer> {
    const socket = new WebSocket(`${fake.url.replace("http", "ws")}/ws/doc/${id}`);
    sockets.push(socket);
    const { promise, reject, resolve } = Promise.withResolvers<void>();
    socket.addEventListener("open", () => resolve());
    socket.addEventListener("error", () => reject(new Error("the socket did not open")));
    await promise;
    return new Peer(socket);
  }

  send(type: number, write: (encoder: Encoder) => void): void {
    this.socket.send(framed(type, write));
  }

  async frame(matches: (frame: Frame) => boolean): Promise<Frame> {
    for (;;) {
      const found = this.frames.find(matches);
      if (found !== undefined) {
        this.frames.splice(this.frames.indexOf(found), 1);
        return found;
      }
      const { promise, resolve } = Promise.withResolvers<void>();
      this.waiting.push(resolve);
      await promise;
    }
  }

  async sync(): Promise<void> {
    this.send(MessageType.Auth, (encoder) => {
      writeVarUint(encoder, 0);
      writeVarString(encoder, "token");
    });
    expect(await this.frame((frame) => frame.type === MessageType.Auth)).toEqual({
      scope: "read-write",
      status: 2,
      type: MessageType.Auth,
    });
    this.send(MessageType.Sync, (encoder) => {
      writeVarUint(encoder, 0);
      writeVarUint8Array(encoder, Y.encodeStateVector(this.doc));
    });
    const step2 = await this.frame((frame) => frame.type === MessageType.Sync && frame.step === 1);
    Y.applyUpdate(this.doc, step2.payload ?? new Uint8Array());
    await this.frame((frame) => frame.type === MessageType.Sync && frame.step === 0);
  }
}

async function json(fake: Fake, path: string): Promise<{ status: number; body: unknown }> {
  const response = await fetch(`${fake.url}${path}`);
  return { body: await response.json(), status: response.status };
}

async function reads(fake: Fake) {
  const text = (await json(fake, `/api/v1/artifacts/${CONVERSATION_SPEC}/text`)).body as {
    markdown: string;
  };
  const blocks = (await json(fake, `/api/v2/artifacts/${CONVERSATION_SPEC}?include=blocks`))
    .body as { blocks: Block[] };
  const to = encodeURIComponent(`dispatch://${CONVERSATION_KEY}/spec`);
  const edges = (await json(fake, `/api/v1/references?to=${to}&kind=part_of`)).body as {
    edges: Edge[];
  };
  return { blocks: blocks.blocks, edges: edges.edges, markdown: text.markdown };
}

const SEED =
  "# Readable sync log\n\nEach line of the sync log names what moved and where it went.\n";

test("the spec of CORE-40 gives its text, its blocks and one part_of edge for each block, all from one document", async () => {
  const fake = launch();

  const { blocks, edges, markdown } = await reads(fake);

  expect(markdown).toBe(SEED);
  expect(blocks.map(({ from, to, type }) => [type, from, to])).toEqual([
    ["heading", 0, 19],
    ["paragraph", 21, 82],
  ]);
  expect(edges.map((edge) => edge.node.id).sort()).toEqual(
    blocks.map((block) => `${CONVERSATION_KEY}/spec#${block.id}`).sort()
  );
  for (const block of blocks) {
    expect(edges.find((edge) => edge.node.block_id === block.id)?.excerpt).toEqual({
      block_id: block.id,
      text: markdown.slice(block.from, block.to),
    });
  }
  expect(fake.unanswered).toEqual([]);
});

test("two launches give the same block ids, so a seeded page reads the same each time", async () => {
  const first = (await reads(launch())).blocks.map((block) => block.id);
  const second = (await reads(launch())).blocks.map((block) => block.id);

  expect(second).toEqual(first);
  expect(new Set(first).size).toBe(first.length);
});

test("the document socket admits a person read-write and hands over the held document", async () => {
  const fake = launch();
  const peer = await Peer.open(fake);

  await peer.sync();

  const fragment = peer.doc.getXmlFragment("prosemirror");
  expect(fragment.toArray().map((node) => (node as Y.XmlElement).nodeName)).toEqual([
    "heading",
    "paragraph",
  ]);
  expect(fragment.toString()).toContain("Each line of the sync log names what moved");
});

test("an edit on the socket is acked, reaches the other peer, and changes the text, blocks and part_of reads", async () => {
  const fake = launch();
  const writer = await Peer.open(fake);
  const reader = await Peer.open(fake);
  await writer.sync();
  await reader.sync();
  const updates: Uint8Array[] = [];
  writer.doc.on("update", (update: Uint8Array) => updates.push(update));

  const paragraph = writer.doc.getXmlFragment("prosemirror").get(1) as Y.XmlElement;
  const words = paragraph.get(0) as Y.XmlText;
  words.insert(words.length, " Fast.");
  for (const update of updates) {
    writer.send(MessageType.Sync, (encoder) => {
      writeVarUint(encoder, 2);
      writeVarUint8Array(encoder, update);
    });
  }

  expect(await writer.frame((frame) => frame.type === MessageType.SyncStatus)).toEqual({
    status: 1,
    type: MessageType.SyncStatus,
  });
  const relayed = await reader.frame(
    (frame) => frame.type === MessageType.Sync && frame.step === 2
  );
  Y.applyUpdate(reader.doc, relayed.payload ?? new Uint8Array());
  expect(reader.doc.getXmlFragment("prosemirror").toString()).toContain("where it went. Fast.");
  const { blocks, edges, markdown } = await reads(fake);
  expect(markdown).toBe(
    "# Readable sync log\n\nEach line of the sync log names what moved and where it went. Fast.\n"
  );
  expect(blocks.map(({ from, to, type }) => [type, from, to])).toEqual([
    ["heading", 0, 19],
    ["paragraph", 21, 88],
  ]);
  const last = blocks[1];
  expect(edges.find((edge) => edge.node.block_id === last?.id)?.excerpt.text).toBe(
    "Each line of the sync log names what moved and where it went. Fast."
  );
});

test("awareness is relayed, and a query for it is answered with what the other peers sent", async () => {
  const fake = launch();
  const first = await Peer.open(fake);
  const second = await Peer.open(fake);
  await first.sync();
  await second.sync();

  second.send(MessageType.QueryAwareness, () => {});
  expect(await second.frame((frame) => frame.type === MessageType.Awareness)).toEqual({
    payload: Uint8Array.of(0),
    type: MessageType.Awareness,
  });
  const state = Uint8Array.of(1, 7, 1, 2, 123, 125);
  first.send(MessageType.Awareness, (encoder) => writeVarUint8Array(encoder, state));
  expect(await second.frame((frame) => frame.type === MessageType.Awareness)).toEqual({
    payload: state,
    type: MessageType.Awareness,
  });
  second.send(MessageType.QueryAwareness, () => {});
  expect(await second.frame((frame) => frame.type === MessageType.Awareness)).toEqual({
    payload: state,
    type: MessageType.Awareness,
  });
});

test("a document the fixture does not hold is refused at the handshake and named in the report", async () => {
  const fake = launch(shellScenario());
  const unknown = "019a2c01-0000-7000-8000-00000000dfff";

  const response = await fetch(`${fake.url}/ws/doc/${unknown}`, {
    headers: {
      connection: "Upgrade",
      "sec-websocket-key": "dGhlIHNhbXBsZSBub25jZQ==",
      "sec-websocket-version": "13",
      upgrade: "websocket",
    },
  });

  expect(response.status).toBe(501);
  expect(((await response.json()) as { code: string }).code).toBe("FAKE_UNANSWERED");
  expect(fake.unanswered).toEqual([`GET /ws/doc/${unknown}: document absent from the fixture`]);
  const peer = await Peer.open(fake, "019a2c01-0000-7000-8000-00000000d012");
  await peer.sync();
  expect(peer.doc.getXmlFragment("prosemirror").toString()).toContain("Lease handover");
});

test("a text's tree is the tree Dispatch draws for it, and a text the editor cannot read is unmodelled", async () => {
  const { schema } = await createHeadlessProof();
  const unread: string[] = [];
  const apart: string[] = [];

  for (const { latest, markdown, name } of displayTrees) {
    let tree: DocumentJSON;
    try {
      tree = markdownTree(markdown);
    } catch (error) {
      expect(error).toBeInstanceOf(UnmodelledRequest);
      unread.push(name);
      continue;
    }
    const service = documentFromJSON(schema, latest as DocumentJSON).toJSON();
    if (!Bun.deepEquals(documentFromJSON(schema, tree).toJSON(), service)) apart.push(name);
  }

  expect({ apart, read: displayTrees.length - unread.length, unread }).toEqual({
    apart: [],
    read: 45,
    unread: ["an-answered-decision"],
  });
});
