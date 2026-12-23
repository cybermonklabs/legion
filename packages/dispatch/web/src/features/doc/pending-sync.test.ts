
import { afterEach, beforeAll, expect, test } from "bun:test";
import {
  artifactId,
  authenticatedFrame,
  closeStores,
  destroySyncs,
  type EditorView,
  frame,
  rowsOf,
  scripted,
  storeFor,
  syncStatusFrame,
  syncStep1Frame,
  syncStep2Frame,
  typeInto,
  varBytes,
  Y,
} from "@legion/proof-editor/testing";
import type { DocumentConnection, PendingEdits } from "@legion/proof-editor/transport";
import { waitFor } from "@testing-library/react";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";

import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { loadDocumentTransport } from "./connection";
import { createEditor } from "./editor";
import { createPendingWaiter } from "./pending-waiter";
import { compiledBlockSchema, compiledSchemaCreatable } from "./schema";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  destroySyncs();
  closeStores();
});

class OpenSocket extends EventTarget {
  static opened: OpenSocket[] = [];
  binaryType = "blob";
  readonly readyState: number = 1;
  readonly sent: Uint8Array[] = [];

  constructor(readonly url: string) {
    super();
    OpenSocket.opened.push(this);
    queueMicrotask(() => this.dispatchEvent(new Event("open")));
  }

  close(): void {}

  send(data: Uint8Array): void {
    this.sent.push(new Uint8Array(data));
  }

  receive(data: Uint8Array): void {
    this.dispatchEvent(new MessageEvent("message", { data: data.slice().buffer }));
  }
}

// version alone: any other token would make every socket of that server read-only. The query also
// names what the page's code can do, with a count of deletes or without: a socket that names no
// capability is an earlier page's, which the server refuses at a count above 0.
test("a connection presents its schema version, its creatable version and its capabilities, and its version as its token", async () => {
  const artifact = artifactId();
  const realSocket = globalThis.WebSocket;
  globalThis.WebSocket = OpenSocket as unknown as typeof WebSocket;
  OpenSocket.opened = [];
  let connection: DocumentConnection | undefined;
  try {
    const connect = await loadDocumentTransport();
    connection = connect(artifact, {
      deleteCount: undefined,
      onAdmission() {},
      onDeletedSinceOpened() {},
      onOutsideSchema() {},
      onPending() {},
      onStatus() {},
      onSynced() {},
      onUpdateRefused() {},
      schemaCreatable: 1,
      schemaVersion: 2,
      writer: { document: undefined, login: "alice" },
    });
    await waitFor(() => expect(OpenSocket.opened).toHaveLength(1));
    const socket = OpenSocket.opened[0] as OpenSocket;
    const query = new URL(socket.url).searchParams;
    expect(query.get("schema_version")).toBe("2");
    expect(query.get("schema_creatable")).toBe("1");
    expect(query.get("web_capabilities")).toBe("document-delete");
    const token = frame(artifact, [2, 0], varBytes(new TextEncoder().encode("2")));
    await waitFor(() => expect(socket.sent).toContainEqual(token));
  } finally {
    connection?.destroy();
    globalThis.WebSocket = realSocket;
  }
});

// A browser check holds the page's socket to keep an edit unsent (`window.__dispatchHoldSocketSends`,
// the fresh copy after 4410): while the hold is set, a typed edit reaches no socket and is a saved
// row, and once it is lifted the next edit goes out again. The held frame is not counted as sent,
// so the server's acknowledgement of the next frame clears that frame's row, never the held one.
test("while the send hold is set, a typed edit reaches no socket and is a saved row", async () => {
  const artifact = artifactId();
  const realSocket = globalThis.WebSocket;
  globalThis.WebSocket = OpenSocket as unknown as typeof WebSocket;
  let connection: DocumentConnection | undefined;
  try {
    let serve: () => void;
    ({ connection, serve } = await admitted(artifact, new Y.Doc(), "read-write"));
    const socket = OpenSocket.opened[0] as OpenSocket;
    const updates: Uint8Array[] = [];
    connection.doc.on("update", (update: Uint8Array) => updates.push(update));
    const updateFrame = (update: Uint8Array | undefined) =>
      frame(artifact, [0, 2], varBytes(update ?? new Uint8Array()));

    window.__dispatchHoldSocketSends = true;
    typeInto(connection.doc, "held");
    await connection.saved();

    expect(socket.sent).not.toContainEqual(updateFrame(updates[0]));
    expect(await rowsOf(artifact)).toHaveLength(1);

    window.__dispatchHoldSocketSends = undefined;
    typeInto(connection.doc, " sent");
    await waitFor(() => expect(socket.sent).toContainEqual(updateFrame(updates[1])));
    serve();
    await waitFor(async () => expect(await rowsOf(artifact)).toHaveLength(1));
    expect(
      (await rowsOf(artifact)).map((key) => key[2]),
      "the held edit stays a saved row"
    ).toEqual([1]);
    expect(socket.sent).not.toContainEqual(updateFrame(updates[0]));
  } finally {
    window.__dispatchHoldSocketSends = undefined;
    connection?.destroy();
    globalThis.WebSocket = realSocket;
  }
});

function topElements(doc: Y.Doc): string[] {
  return doc
    .getXmlFragment("prosemirror")
    .toArray()
    .map((child) => (child instanceof Y.XmlElement ? child.nodeName : "#text"));
}

interface Admitted {
  connection: DocumentConnection;
  serve(): void;
}

async function admitted(
  artifact: string,
  server: Y.Doc,
  scope: "readonly" | "read-write"
): Promise<Admitted> {
  OpenSocket.opened = [];
  let synced = false;
  const connect = await loadDocumentTransport();
  const connection = connect(artifact, {
    deleteCount: undefined,
    onAdmission() {},
    onDeletedSinceOpened() {},
    onOutsideSchema() {},
    onPending() {},
    onStatus() {},
    onSynced: () => {
      synced = true;
    },
    onUpdateRefused() {},
    schemaCreatable: compiledSchemaCreatable,
    schemaVersion: compiledBlockSchema.version,
    writer: { document: undefined, login: "alice" },
  });
  await waitFor(() => expect(OpenSocket.opened[0]?.sent.length).toBeGreaterThan(0));
  const socket = OpenSocket.opened[0] as OpenSocket;
  socket.receive(authenticatedFrame(scope, artifact));
  socket.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
  socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
  await waitFor(() => expect(synced).toBe(true));
  let served = 0;
  return {
    connection,
    serve() {
      for (const sent of socket.sent.slice(served)) {
        served += 1;
        const decoder = createDecoder(sent);
        readVarString(decoder);
        if (readVarUint(decoder) !== 0 || readVarUint(decoder) === 0) {
          continue;
        }
        const update = readVarUint8Array(decoder);
        if (scope === "read-write") {
          Y.applyUpdate(server, update, "page");
        }
        socket.receive(syncStatusFrame(scope === "read-write", artifact));
      }
    },
  };
}

function serverWithFutureBlock(): Y.Doc {
  const server = new Y.Doc();
  server.clientID = 100;
  const known = new Y.XmlElement("paragraph");
  known.insert(0, [new Y.XmlText("Known text.")]);
  const inner = new Y.XmlElement("paragraph");
  inner.insert(0, [new Y.XmlText("Written by a newer build.")]);
  const future = new Y.XmlElement("future_block");
  future.insert(0, [inner]);
  server.getXmlFragment("prosemirror").insert(0, [known, future]);
  return server;
}

test("an element the editor cannot build survives a read-only session and a later writable admission", async () => {
  const artifact = artifactId();
  const server = serverWithFutureBlock();

  const realSocket = globalThis.WebSocket;
  globalThis.WebSocket = OpenSocket as unknown as typeof WebSocket;
  const root = document.body.appendChild(document.createElement("div"));
  const opened: DocumentConnection[] = [];
  try {
    const readOnly = await admitted(artifact, server, "readonly");
    opened.push(readOnly.connection);
    const editor = await createEditor(root, {
      awareness: null,
      blockSchema: compiledBlockSchema,
      onAskBlockHosts: () => {},
      watchPicture: () => () => {},
      access: "read",
      user: { color: "#f59e0b", name: "alice" },
      ydoc: readOnly.connection.doc,
    });
    expect(topElements(readOnly.connection.doc)).toEqual(["paragraph"]);
    readOnly.serve();
    expect(topElements(server)).toEqual(["paragraph", "future_block"]);
    await editor.destroy();
    readOnly.connection.destroy();

    const writable = await admitted(artifact, server, "read-write");
    opened.push(writable.connection);
    writable.serve();
    expect(topElements(writable.connection.doc)).toEqual(["paragraph", "future_block"]);
    expect(topElements(server)).toEqual(["paragraph", "future_block"]);
    expect(server.getXmlFragment("prosemirror").toString()).toContain("Written by a newer build.");
  } finally {
    for (const connection of opened) {
      connection.destroy();
    }
    root.remove();
    globalThis.WebSocket = realSocket;
  }
});

test("an edit typed in the editor is kept, and the editor's repair beside it is not", async () => {
  const server = serverWithFutureBlock();
  const { artifact, doc } = await scripted(artifactId(), Y.encodeStateAsUpdate(server));
  const root = document.body.appendChild(document.createElement("div"));
  const editor = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc: doc,
  });
  try {
    expect(topElements(doc)).toEqual(["paragraph"]);
    editor.view.dispatch(editor.view.state.tr.insertText("Typed. ", 1));

    await waitFor(async () => expect((await rowsOf(artifact)).length).toBeGreaterThan(0));
    for (const row of await (await storeFor(artifact, -1)).restoreRows()) {
      Y.applyUpdate(server, row.update);
    }
    expect(topElements(server)).toEqual(["paragraph", "future_block"]);
    expect(server.getXmlFragment("prosemirror").toString()).toContain("Typed. Known text.");
  } finally {
    await editor.destroy();
    root.remove();
  }
});

test("an edit typed in a block the batches have built, before the last batch lands, is kept", async () => {
  const server = new Y.Doc();
  server.clientID = 100;
  server.getXmlFragment("prosemirror").insert(
    0,
    Array.from({ length: 40 }, (_, index) => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.setAttribute("blockId", `block-${index}`);
      paragraph.insert(0, [new Y.XmlText(`Paragraph ${index}.`)]);
      return paragraph;
    })
  );
  const { artifact, doc } = await scripted(artifactId(), Y.encodeStateAsUpdate(server));
  const root = document.body.appendChild(document.createElement("div"));
  const firstBatch = Promise.withResolvers<void>();
  const lastBatches = Promise.withResolvers<void>();
  let view: EditorView | undefined;
  const building = createEditor(root, {
    awareness: null,
    beforeBuild: (constructed) => {
      view = constructed;
    },
    betweenBatches: async (batchesDone) => {
      if (batchesDone === 1) {
        firstBatch.resolve();
        await lastBatches.promise;
      }
    },
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc: doc,
  });
  try {
    await firstBatch.promise;
    if (view === undefined) throw new Error("the editor was never constructed");
    view.dispatch(view.state.tr.insertText("Typed. ", 1));
    expect(doc.getXmlFragment("prosemirror").toString()).toContain("Typed. Paragraph 0.");

    await waitFor(async () => expect((await rowsOf(artifact)).length).toBeGreaterThan(0));
    for (const row of await (await storeFor(artifact, -1)).restoreRows()) {
      Y.applyUpdate(server, row.update);
    }
    expect(server.getXmlFragment("prosemirror").toString()).toContain("Typed. Paragraph 0.");
  } finally {
    lastBatches.resolve();
    const editor = await building;
    await editor.destroy();
    root.remove();
  }
});

test("a count taken before a row was written is never reported, and answers no wait", async () => {
  const held = Promise.withResolvers<void>();
  let counts = 0;
  const wrapStore = (edits: PendingEdits): PendingEdits => ({
    ...edits,
    async tally() {
      counts += 1;
      if (counts > 1) {
        return edits.tally();
      }
      const taken = await edits.tally();
      await held.promise;
      return taken;
    },
  });
  const { artifact, states, type } = await scripted(artifactId(), undefined, wrapStore);
  await waitFor(() => expect(counts).toBe(1));

  type("first");
  await waitFor(async () => expect((await rowsOf(artifact)).length).toBe(1));
  held.resolve();

  await waitFor(() => expect(states.map((state) => state.count)).toEqual([1]));

  const waiter = createPendingWaiter();
  let answered = false;
  void waiter.whenSent(artifact, 60_000).then(() => {
    answered = true;
  });
  for (const state of states) waiter.report(artifact, state);
  await Promise.resolve();
  await Promise.resolve();
  expect(answered).toBe(false);

  waiter.report(artifact, { count: 0, kept: 0, readOnly: false, stored: true });
  await waitFor(() => expect(answered).toBe(true));
});
