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

import { SYNC_STEP_2, SYNC_UPDATE } from "../document-frames";
import { documentFrames } from "../document-writes";
import { documentWrite, followServer } from "../visual-guard";

// The watch of a page's document writes (e2e/document-writes.ts) reads each frame the page sends
// against one copy of the server's document per document, across the page's sockets. These rows
// hold its reading of a reconnect, as the page makes one once its issue closes and the server
// closes the document's sockets, and the controls: the same reply read against the new socket's
// frames alone, and a reply that carries a deletion the server never got.

const PATH = "/ws/doc/spec";

/** A frame as the page's Hocuspocus provider and the server send it: the document's name, the
 *  message type 0, then a y-protocols sync message of `subtype` carrying `payload`. */
function frame(subtype: number, payload: Uint8Array) {
  const encoder = createEncoder();
  writeVarString(encoder, "spec");
  writeVarUint(encoder, 0);
  writeVarUint(encoder, subtype);
  writeVarUint8Array(encoder, payload);
  return toUint8Array(encoder);
}

/** How many clients' structs a Yjs v1 update holds: its first number. */
function readClients(update: Uint8Array): number {
  return readVarUint(createDecoder(update));
}

/** The page's open of a one-line document over its first socket, and its paste of a picture into
 *  the line, which the server took: the editor deletes the line's last character and writes it
 *  again after the picture, so the page's document deletes an item the server sent it. */
function openedAndPasted() {
  const server = new Y.Doc();
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("catXhat")]);
  server.getXmlFragment("prosemirror").insert(0, [paragraph]);
  const frames = documentFrames();
  frames.fromServer(PATH, frame(SYNC_STEP_2, Y.encodeStateAsUpdate(server)));
  const page = new Y.Doc();
  Y.applyUpdate(page, Y.encodeStateAsUpdate(server));
  const before = Y.encodeStateVector(page);
  page.transact(() => {
    const line = page.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
    (line.get(0) as Y.XmlText).delete(6, 1);
    line.insert(1, [new Y.XmlElement("image"), new Y.XmlText("t")]);
  });
  const paste = Y.encodeStateAsUpdate(page, before);
  frames.fromPage(PATH, frame(SYNC_UPDATE, paste));
  Y.applyUpdate(server, paste);
  return { frames, page, server };
}

test("a reconnect's sync reply that deletes nothing the server has not is no write", () => {
  const { frames, page, server } = openedAndPasted();
  expect(frames.writes).toHaveLength(1);
  expect(frames.writes[0]).toMatch(/^a Yjs update to document spec/u);

  // The second socket: the server's reply to a page that holds every struct holds none, and the
  // page's reply to the server's state vector holds none either, only its whole delete set.
  const serverReply = Y.encodeStateAsUpdate(server, Y.encodeStateVector(page));
  const pageReply = Y.encodeStateAsUpdate(page, Y.encodeStateVector(server));
  expect(readClients(serverReply)).toBe(0);
  expect(readClients(pageReply)).toBe(0);
  expect(pageReply.length).toBeGreaterThan(2);
  frames.fromServer(PATH, frame(SYNC_STEP_2, serverReply));
  frames.fromPage(PATH, frame(SYNC_STEP_2, pageReply));
  expect(frames.writes).toHaveLength(1);

  // The page's reply read before the server's reply reaches the watch is no write either: the
  // copy holds the paste the page sent.
  const reordered = openedAndPasted();
  reordered.frames.fromPage(
    PATH,
    frame(SYNC_STEP_2, Y.encodeStateAsUpdate(reordered.page, Y.encodeStateVector(reordered.server)))
  );
  expect(reordered.frames.writes).toHaveLength(1);

  // Control: read against a copy of the second socket's frames alone, the reply's delete set names
  // items that copy does not hold, and the reply reads as a write.
  const alone = new Y.Doc();
  followServer(frame(SYNC_STEP_2, serverReply), alone);
  expect(documentWrite(frame(SYNC_STEP_2, pageReply), alone)).toEqual({
    write: `a sync reply to document spec that changes it (${pageReply.length} bytes, structs of 0 client(s))`,
  });
});

test("a reconnect's sync reply that carries a deletion the server never got is a write", () => {
  const { frames, page, server } = openedAndPasted();
  // A deletion the page made while no socket was open, which only its reply carries.
  ((page.getXmlFragment("prosemirror").get(0) as Y.XmlElement).get(0) as Y.XmlText).delete(0, 1);
  frames.fromServer(
    PATH,
    frame(SYNC_STEP_2, Y.encodeStateAsUpdate(server, Y.encodeStateVector(page)))
  );
  const pageReply = Y.encodeStateAsUpdate(page, Y.encodeStateVector(server));
  expect(readClients(pageReply)).toBe(0);
  frames.fromPage(PATH, frame(SYNC_STEP_2, pageReply));
  expect(frames.writes).toHaveLength(2);
  expect(frames.writes[1]).toBe(
    `a sync reply to document spec that changes it (${pageReply.length} bytes, structs of 0 client(s))`
  );
});
