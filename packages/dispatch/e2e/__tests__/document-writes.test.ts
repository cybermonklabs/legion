import { expect, test } from "bun:test";
import { Y } from "@legion/proof-editor/sync-wire";
import { createDecoder, readVarUint } from "lib0/decoding";
import {
  createEncoder,
  toUint8Array,
  writeVarInt,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import {
  type DocumentSocketReader,
  type DocumentWriteReader,
  documentWriteReader,
} from "../document-writes";
import { documentWrite } from "../visual-guard";

// The document write watch (e2e/document-writes.ts) reads each frame a page sends against one copy
// of its document's server state, kept across the page's sockets, which takes a frame of the
// page's only once the room has answered it as taken. These rows hold a reconnect: the page's sync
// reply on its new socket repeats what the room holds and is no write. Controls: a change the page
// never sent is still a write, a copy started empty with each socket reads the same reply as a
// write, and a write the room refused is a write again when a later socket brings it.

/** A sync frame as the page's Hocuspocus provider and the server send it: the document's name,
 *  message type 0, then a y-protocols sync message of `subtype` (0 a state vector, 1 a sync reply,
 *  2 an update). */
function syncFrame(subtype: number, payload: Uint8Array): Uint8Array {
  const encoder = createEncoder();
  writeVarString(encoder, "spec");
  writeVarUint(encoder, 0);
  writeVarUint(encoder, subtype);
  writeVarUint8Array(encoder, payload);
  return toUint8Array(encoder);
}

/** The room's answer to a sync reply or update of the page's: message type 8, SyncStatus, 1 when
 *  the room took the update and 0 when it did not. */
function syncStatus(taken: boolean): Uint8Array {
  const encoder = createEncoder();
  writeVarString(encoder, "spec");
  writeVarUint(encoder, 8);
  writeVarInt(encoder, taken ? 1 : 0);
  return toUint8Array(encoder);
}

/** The server's authenticated answer granting `scope`. */
function authenticated(scope: string): Uint8Array {
  const encoder = createEncoder();
  writeVarString(encoder, "spec");
  writeVarUint(encoder, 2);
  writeVarUint(encoder, 2);
  writeVarString(encoder, scope);
  return toUint8Array(encoder);
}

/** What `doc` sends for `change`: the update its own transaction makes. */
function updateOf(doc: Y.Doc, change: (text: Y.XmlText) => void): Uint8Array {
  const before = Y.encodeStateVector(doc);
  doc.transact(() => {
    const paragraph = doc.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
    change(paragraph.get(0) as Y.XmlText);
  });
  return Y.encodeStateAsUpdate(doc, before);
}

const SOCKET = "/ws/doc/spec";

/** A server's document of one paragraph, a page that loaded it over its first socket, and the
 *  watch's reader after that load. */
function loaded(): {
  first: DocumentSocketReader;
  page: Y.Doc;
  reader: DocumentWriteReader;
  server: Y.Doc;
} {
  const server = new Y.Doc();
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("catXhat")]);
  server.getXmlFragment("prosemirror").insert(0, [paragraph]);
  const reader = documentWriteReader();
  const first = reader.socket(SOCKET);
  first.server(syncFrame(2, Y.encodeStateAsUpdate(server)));
  const page = new Y.Doc();
  Y.applyUpdate(page, Y.encodeStateAsUpdate(server));
  return { first, page, reader, server };
}

test("a reconnect's sync reply, which repeats the deletions the room holds, is no write", () => {
  const { first, page, reader, server } = loaded();
  // The page deletes a letter and sends it, a write the room takes.
  const deleting = updateOf(page, (text) => text.delete(3, 1));
  expect(first.page(syncFrame(2, deleting))).toBe(
    `a Yjs update to document spec (${deleting.length} bytes)`
  );
  first.server(syncStatus(true));
  Y.applyUpdate(server, deleting);

  // The room closes the socket and the page opens another. Its reply to the server's state vector
  // holds no struct, only the document's delete set.
  const second = reader.socket(SOCKET);
  const reply = Y.encodeStateAsUpdate(page, Y.encodeStateVector(server));
  expect(readVarUint(createDecoder(reply))).toBe(0);
  expect(second.page(syncFrame(1, reply))).toBeUndefined();
  // The server's own reply on that socket says the same, and the page's next reply still writes
  // nothing.
  second.server(syncFrame(1, Y.encodeStateAsUpdate(server, Y.encodeStateVector(page))));
  expect(second.page(syncFrame(1, reply))).toBeUndefined();

  // Control: read against a copy that starts empty with the socket, the same reply is a write of
  // deletions the copy cannot place.
  expect(documentWrite(syncFrame(1, reply), new Y.Doc())).toEqual({
    write: `a sync reply to document spec that changes it (${reply.length} bytes, structs of 0 client(s))`,
  });
});

test("a reconnect's sync reply that carries a change the page never sent is a write", () => {
  const { page, reader, server } = loaded();
  // The page deletes a letter while it has no socket open; its reply on the next socket is the
  // first frame that carries that deletion.
  updateOf(page, (text) => text.delete(0, 1));
  const second = reader.socket(SOCKET);
  const deleting = Y.encodeStateAsUpdate(page, Y.encodeStateVector(server));
  expect(readVarUint(createDecoder(deleting))).toBe(0);
  expect(second.page(syncFrame(1, deleting))).toBe(
    `a sync reply to document spec that changes it (${deleting.length} bytes, structs of 0 client(s))`
  );

  // A letter typed with no socket open is a write too.
  const before = Y.encodeStateVector(server);
  updateOf(page, (text) => text.insert(0, "X"));
  const typed = Y.encodeStateAsUpdate(page, before);
  expect(reader.socket(SOCKET).page(syncFrame(1, typed))).toMatch(
    /^a sync reply to document spec that changes it/u
  );
});

test("a write the room refused is a write again when a later socket brings it", () => {
  const { first, page, reader, server } = loaded();
  // On a read-only socket the page inserts text and sends it. The room answers SyncStatus 0 and
  // keeps nothing.
  const inserting = updateOf(page, (text) => text.insert(6, "[picture]"));
  expect(first.page(syncFrame(2, inserting))).toBe(
    `a Yjs update to document spec (${inserting.length} bytes)`
  );
  first.server(syncStatus(false));

  // The issue reopens: the room closes that socket and the page opens a read-write one. The page's
  // sync reply there carries the insertion, and the room takes it this time.
  const second = reader.socket(SOCKET);
  second.server(syncFrame(0, Y.encodeStateVector(server)));
  const reply = Y.encodeStateAsUpdate(page, Y.encodeStateVector(server));
  expect(second.page(syncFrame(1, reply))).toBe(
    `a sync reply to document spec that changes it (${reply.length} bytes, structs of 1 client(s))`
  );
  Y.applyUpdate(server, reply);
  expect(server.getXmlFragment("prosemirror").toString()).toContain("[picture]");
});

test("each document is read against its own copy", () => {
  const { first, page, reader, server } = loaded();
  const deleting = updateOf(page, (text) => text.delete(3, 1));
  first.page(syncFrame(2, deleting));
  first.server(syncStatus(true));
  Y.applyUpdate(server, deleting);
  const reply = Y.encodeStateAsUpdate(page, Y.encodeStateVector(server));
  // Another document's socket has heard nothing of this one: the reply there places nothing.
  expect(reader.socket("/ws/doc/other").page(syncFrame(1, reply))).toMatch(
    /^a sync reply to document spec that changes it/u
  );
  expect(reader.socket(SOCKET).page(syncFrame(1, reply))).toBeUndefined();
});

test("a socket is listed with its scope once its sync has ended both ways, and once", () => {
  const { page, reader, server } = loaded();
  const socket = reader.socket(SOCKET);
  socket.server(authenticated("readonly"));
  socket.server(syncFrame(1, Y.encodeStateAsUpdate(server, Y.encodeStateVector(page))));
  expect(reader.synced).toEqual([]);
  const reply = syncFrame(1, Y.encodeStateAsUpdate(page, Y.encodeStateVector(server)));
  socket.page(reply);
  expect(reader.synced).toEqual(["readonly"]);
  socket.page(reply);
  expect(reader.synced).toEqual(["readonly"]);
});
