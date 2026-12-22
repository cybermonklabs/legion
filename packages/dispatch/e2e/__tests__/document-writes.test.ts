import { expect, test } from "bun:test";
import { Y } from "@legion/proof-editor/sync-wire";
import type { Page, WebSocketRoute } from "@playwright/test";
import { createDecoder, readVarUint } from "lib0/decoding";
import {
  createEncoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import { documentWrite, followServer } from "../corpus-guard";
import { SYNC_STEP_2, SYNC_UPDATE } from "../document-frames";
import { documentFrames, watchDocumentWrites } from "../document-writes";

// The watch of a page's document writes (e2e/document-writes.ts) reads each frame the page sends
// against one copy of the server's document per document, across the page's sockets. These rows
// hold its reading of a reconnect, as the page makes one once its issue closes and the server
// closes the document's sockets, and the controls: the same reply read against the new socket's
// frames alone, and a reply that carries a deletion the server never got. The last row drives
// `watchDocumentWrites` itself through a page whose sockets it opens by hand, since the watch's
// route is where each socket's frames reach the copy.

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

/** A page whose document sockets the row opens by hand: the watch's route of `/ws/doc/` takes
 *  each one, and each keeps what the watch forwarded to the server and to the page. It stands in
 *  for Playwright's page and socket route, of which the watch calls these members alone, so the
 *  two are cast to those types. */
function routedPage() {
  let route: ((socket: WebSocketRoute) => unknown) | undefined;
  let connected = 0;
  const page = {
    routeWebSocket(url: RegExp | ((url: URL) => boolean), handler: typeof route) {
      if (url instanceof RegExp && url.test(PATH)) route = handler;
      return Promise.resolve();
    },
  } as unknown as Page;
  const open = () => {
    if (route === undefined) throw new Error("the watch routes no document socket");
    let fromPage: ((message: Buffer) => unknown) | undefined;
    let fromServer: ((message: Buffer) => unknown) | undefined;
    const toPage: Buffer[] = [];
    const toServer: Buffer[] = [];
    const socket = {
      url: () => `ws://127.0.0.1${PATH}?schema_version=1`,
      onMessage: (handler: typeof fromPage) => {
        fromPage = handler;
      },
      send: (message: Buffer) => toPage.push(message),
      connectToServer: () => {
        connected += 1;
        return {
          onMessage: (handler: typeof fromServer) => {
            fromServer = handler;
          },
          send: (message: Buffer) => toServer.push(message),
        };
      },
    } as unknown as WebSocketRoute;
    route(socket);
    return {
      fromPage: (bytes: Uint8Array) => fromPage?.(Buffer.from(bytes)),
      fromServer: (bytes: Uint8Array) => fromServer?.(Buffer.from(bytes)),
      toPage,
      toServer,
    };
  };
  return { connected: () => connected, open, page };
}

test("the watch keeps a document's copy across the page's sockets and forwards each frame", async () => {
  const rig = routedPage();
  const watch = await watchDocumentWrites(rig.page);
  const server = new Y.Doc();
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("catXhat")]);
  server.getXmlFragment("prosemirror").insert(0, [paragraph]);
  const page = new Y.Doc();
  Y.applyUpdate(page, Y.encodeStateAsUpdate(server));

  // The first socket: the server's state, then the page's deletion of an item the server sent.
  const first = rig.open();
  const loaded = frame(SYNC_STEP_2, Y.encodeStateAsUpdate(server));
  first.fromServer(loaded);
  const before = Y.encodeStateVector(page);
  ((page.getXmlFragment("prosemirror").get(0) as Y.XmlElement).get(0) as Y.XmlText).delete(6, 1);
  const deletion = Y.encodeStateAsUpdate(page, before);
  const deleted = frame(SYNC_UPDATE, deletion);
  first.fromPage(deleted);
  Y.applyUpdate(server, deletion);
  const written = `a Yjs update to document spec (${deletion.length} bytes)`;
  expect(watch.writes).toEqual([written]);

  // The second socket, a reconnect: both sync replies hold no struct, only the delete set.
  const second = rig.open();
  const serverReply = Y.encodeStateAsUpdate(server, Y.encodeStateVector(page));
  const pageReply = Y.encodeStateAsUpdate(page, Y.encodeStateVector(server));
  expect(readClients(serverReply)).toBe(0);
  expect(readClients(pageReply)).toBe(0);
  second.fromServer(frame(SYNC_STEP_2, serverReply));
  second.fromPage(frame(SYNC_STEP_2, pageReply));
  expect(watch.writes).toEqual([written]);

  expect(rig.connected()).toBe(2);
  expect(first.toPage).toEqual([Buffer.from(loaded)]);
  expect(first.toServer).toEqual([Buffer.from(deleted)]);
  expect(second.toPage).toEqual([Buffer.from(frame(SYNC_STEP_2, serverReply))]);
  expect(second.toServer).toEqual([Buffer.from(frame(SYNC_STEP_2, pageReply))]);
});
