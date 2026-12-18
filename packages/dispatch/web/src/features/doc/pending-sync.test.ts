/**
 * The pending-edit store's sync as the page drives it: through the transport the page loads
 * (`loadDocumentTransport`), under the page's editor (`createEditor`), and answering the page's
 * wait for its edits to reach the server (`pending-waiter.ts`). The rows that drive the sync
 * alone, frame by frame, are `packages/proof-editor/tests/pending-sync.test.ts`.
 */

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

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  destroySyncs();
  closeStores();
});

/** A socket already open, as the browser's is once it connects; the test plays the server. */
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

// The server reads the page's schema when it accepts the socket, from the query, and again when
// the provider authenticates, from the token. A server that predates `schema_creatable` ignores
// that query parameter and compares the whole token with its own version, so the token stays the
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
    // A Hocuspocus Auth message (2) carrying a Token (0).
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

/** The names of the elements at the top of a document's Proof fragment, in order. */
function topElements(doc: Y.Doc): string[] {
  return doc
    .getXmlFragment("prosemirror")
    .toArray()
    .map((child) => (child instanceof Y.XmlElement ? child.nodeName : "#text"));
}

interface Admitted {
  connection: DocumentConnection;
  /** Answers every frame the page sent since the last call as the document server does: a
   *  writable socket's Update or SyncStep2 is applied to `server` and acknowledged with 1, and a
   *  read-only socket's is dropped and acknowledged with 0 (`ygo`'s `applySyncUpdate`). */
  serve(): void;
}

/** A page admitted to `server`'s document over a real provider, once its first sync completes. */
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
        readVarString(decoder); // the document name
        if (readVarUint(decoder) !== 0 || readVarUint(decoder) === 0) {
          continue; // not a Sync message, or a SyncStep1, which changes nothing on the server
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

/** A server document holding a paragraph and then `future_block`, an element of a newer build
 *  that this page's schema does not have, holding a paragraph of its own. */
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

// A newer build wrote an element this page's schema does not have. y-prosemirror (1.3.7) cannot
// build it, so the editor deletes it from the page's copy of the document (`createNodeFromYElement`
// in its `sync-plugin.js`). The server holds the page read-only, which drops the deletion. That
// deletion is the editor's repair, not an edit, so the browser must not keep it either: a later
// writable admission, a page of the newer build among them, replays the edits the browser kept,
// and would delete the element from the document for everyone.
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
      // This row reads the document the editor keeps, never its decision blocks.
      onAskBlockHosts: () => {},
      // No picture in this row's document, so nothing ever asks for a latest version.
      watchPicture: () => () => {},
      access: "read",
      user: { color: "#f59e0b", name: "alice" },
      ydoc: readOnly.connection.doc,
    });
    // The pinned y-prosemirror deletes the element from the page's copy of the document.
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

// The editor's repair and an edit typed in the editor reach the document with the same origin,
// y-prosemirror's sync plugin key. The browser keeps the edit, and only the edit: replaying what
// it kept adds the typed text and keeps the element the editor could not build.
test("an edit typed in the editor is kept, and the editor's repair beside it is not", async () => {
  const server = serverWithFutureBlock();
  const { artifact, doc } = await scripted(artifactId(), Y.encodeStateAsUpdate(server));
  const root = document.body.appendChild(document.createElement("div"));
  const editor = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    // This row reads the document the editor keeps, never its decision blocks.
    onAskBlockHosts: () => {},
    // No picture in this row's document, so nothing ever asks for a latest version.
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

// The editor builds a document a batch of blocks at a time, and takes the reader's typing from its
// first batch (`@legion/proof-editor`'s `progressive-build.ts`). An edit typed before the last
// batch lands is a person's edit like any other: the browser keeps it until the server has it, so
// a socket that drops it, or a page closed before it was sent, loses nothing a reload cannot send.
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
    // The build waits after its first batch until the row has typed, so the edit is made while
    // most of the document is still to be built.
    betweenBatches: async (batchesDone) => {
      if (batchesDone === 1) {
        firstBatch.resolve();
        await lastBatches.promise;
      }
    },
    blockSchema: compiledBlockSchema,
    // This row reads the document the browser keeps, never its decision blocks.
    onAskBlockHosts: () => {},
    // No picture in this row's document, so nothing ever asks for a latest version.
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

// A report's count is a read of the store, and a row written while that read is in flight lands
// behind it: the count answers for the document as it was, without that row, and on a document
// with nothing else pending it reads none pending. The margin waits for this browser's edits to
// reach the server before it sends a refused compose again, and the row such a count misses can
// be the very mark it is waiting for, so that count is no report to give (`pending-waiter.ts`).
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
      // The first count - the one the sync takes as it starts - reads the store now and answers
      // later, exactly as a count a row's own write queues behind does.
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

  // That count read a document with no row in it, and this tab has written one since, so it is
  // dropped: the only report is the one taken once the row was stored, which counts it.
  await waitFor(() => expect(states.map((state) => state.count)).toEqual([1]));

  // The wait the dropped report would have answered - with none pending, while the row it is
  // waiting for was still being written - is answered by nothing this run reported.
  const waiter = createPendingWaiter();
  let answered = false;
  void waiter.whenSent(artifact, 60_000).then(() => {
    answered = true;
  });
  for (const state of states) waiter.report(artifact, state);
  await Promise.resolve();
  await Promise.resolve();
  expect(answered).toBe(false);

  // The report that comes once the server has taken that row does answer it, so the wait was
  // waiting for the one thing the dropped report could not say.
  waiter.report(artifact, { count: 0, kept: 0, readOnly: false, stored: true });
  await waitFor(() => expect(answered).toBe(true));
});
