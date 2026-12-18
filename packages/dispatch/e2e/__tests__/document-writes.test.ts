import { expect, test } from "bun:test";
import { Y } from "@legion/proof-editor/sync-wire";
import { createDecoder, readVarUint } from "lib0/decoding";
import {
  createEncoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import { type DocumentWriteReader, documentWriteReader } from "../document-writes";
import { documentWrite } from "../visual-guard";

// The document write watch (e2e/document-writes.ts) reads each frame a page sends against one copy
// of its document's server state, kept across the page's sockets. These rows hold a reconnect: the
// page's sync reply on its new socket repeats what the room holds and is no write, and the controls
// that a change the page never sent is still one, and that a copy started over with the socket, as
// the watch kept it before, reads the same reply as a write.

/** A sync frame as the page's Hocuspocus provider and the server send it: the document's name,
 *  message type 0, then a y-protocols sync message of `subtype` (1 a sync reply, 2 an update). */
function syncFrame(subtype: number, payload: Uint8Array): Uint8Array {
  const encoder = createEncoder();
  writeVarString(encoder, "spec");
  writeVarUint(encoder, 0);
  writeVarUint(encoder, subtype);
  writeVarUint8Array(encoder, payload);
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
function loaded(): { page: Y.Doc; reader: DocumentWriteReader; server: Y.Doc } {
  const server = new Y.Doc();
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("catXhat")]);
  server.getXmlFragment("prosemirror").insert(0, [paragraph]);
  const reader = documentWriteReader();
  reader.server(SOCKET, syncFrame(2, Y.encodeStateAsUpdate(server)));
  const page = new Y.Doc();
  Y.applyUpdate(page, Y.encodeStateAsUpdate(server));
  return { page, reader, server };
}

test("a reconnect's sync reply, which repeats the deletions the room holds, is no write", () => {
  const { page, reader, server } = loaded();
  // The page deletes a letter and sends it, a write the room takes.
  const deleting = updateOf(page, (text) => text.delete(3, 1));
  expect(reader.page(SOCKET, syncFrame(2, deleting))).toBe(
    `a Yjs update to document spec (${deleting.length} bytes)`
  );
  Y.applyUpdate(server, deleting);

  // The room closes the socket and the page opens another. Its reply to the server's state vector
  // holds no struct, only the document's delete set.
  const reply = Y.encodeStateAsUpdate(page, Y.encodeStateVector(server));
  expect(readVarUint(createDecoder(reply))).toBe(0);
  expect(reader.page(SOCKET, syncFrame(1, reply))).toBeUndefined();
  // The server's own reply on that socket says the same, and the page's next reply still writes
  // nothing.
  reader.server(SOCKET, syncFrame(1, Y.encodeStateAsUpdate(server, Y.encodeStateVector(page))));
  expect(reader.page(SOCKET, syncFrame(1, reply))).toBeUndefined();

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
  const deleting = Y.encodeStateAsUpdate(page, Y.encodeStateVector(server));
  expect(readVarUint(createDecoder(deleting))).toBe(0);
  expect(reader.page(SOCKET, syncFrame(1, deleting))).toBe(
    `a sync reply to document spec that changes it (${deleting.length} bytes, structs of 0 client(s))`
  );

  // A letter typed with no socket open is a write too.
  const before = Y.encodeStateVector(server);
  updateOf(page, (text) => text.insert(0, "X"));
  const typed = Y.encodeStateAsUpdate(page, before);
  expect(reader.page(SOCKET, syncFrame(1, typed))).toMatch(
    /^a sync reply to document spec that changes it/u
  );
});

test("each document is read against its own copy", () => {
  const { page, reader, server } = loaded();
  const deleting = updateOf(page, (text) => text.delete(3, 1));
  reader.page(SOCKET, syncFrame(2, deleting));
  Y.applyUpdate(server, deleting);
  const reply = Y.encodeStateAsUpdate(page, Y.encodeStateVector(server));
  // Another document's socket has heard nothing of this one: the reply there places nothing.
  expect(reader.page("/ws/doc/other", syncFrame(1, reply))).toMatch(
    /^a sync reply to document spec that changes it/u
  );
  expect(reader.page(SOCKET, syncFrame(1, reply))).toBeUndefined();
});
