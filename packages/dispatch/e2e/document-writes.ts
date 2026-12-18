/** The writes a page sends on its document sockets (`/ws/doc/`), for a row that reads that an act
 *  of the page's - an open, a caret move, a key, a drag - wrote nothing to its document.
 *
 *  A live editor's change reaches the server's room only as a frame its page sends on the
 *  document's socket, at the transaction that makes the change, and the room writes a version
 *  only of what such frames bring it. So a row reads that absence at its cause: every frame the
 *  page sent, judged by the visual guard's reading of a frame (`documentWrite`,
 *  `e2e/visual-guard.ts`) against a copy of the server's document (`documentWriteReader`). A frame
 *  that changes only attributes the editor derives on every load is no write, as the server
 *  settles such a change without a version. Every frame is forwarded: the watch stops nothing, so
 *  what the row does after it reads the absence still reaches the room.
 *
 *  A row installs the watch before the page's first navigation: Playwright routes only the sockets
 *  a page opens after the route is in place. */

import { Y } from "@legion/proof-editor/sync-wire";
import type { Page } from "@playwright/test";

import { routeSocketRoundTrips } from "./round-trips";
import { documentWrite, followServer } from "./visual-guard";
import { decodeFrame, frameBytes } from "./witness/doc-wire";

export interface DocumentWrites {
  /** What each frame the page sent that writes would change, in the order the page sent them. */
  readonly writes: readonly string[];
  /** The scope the server admitted each document socket of the page with (`read-write` or
   *  `readonly`, as its authenticated answer names it), in the order their sync ended: a socket
   *  is listed once the watch has read the page's sync reply and handed the page the server's,
   *  so every frame of that socket's own sync was sent before. A socket that closed before then
   *  is not listed. */
  readonly synced: readonly string[];
  /** Answers once every frame the page sent on a document socket before the call has been read
   *  here: a socket round trip (`routeSocketRoundTrips`), since Playwright hands this process the
   *  frames a page sends on its routed sockets in the order the page sent them. */
  heard(): Promise<void>;
}

/** The watch's reading of the frames of one page, apart from the sockets that carry them, so that
 *  `e2e/__tests__/document-writes.test.ts` drives it with frames. `document` is the path of the
 *  socket a frame crossed, which names one document (`wsUrl`, `web/src/features/doc/
 *  connection.ts`). */
export interface DocumentWriteReader {
  /** The write a frame the page sent would make (`documentWrite`), or undefined for a frame that
   *  writes nothing. */
  page(document: string, frame: Uint8Array): string | undefined;
  /** Takes in a frame the server sent the page. */
  server(document: string, frame: Uint8Array): void;
}

/** Reads each frame against one copy of its document's server state, kept across every socket
 *  the page opens for that document: what the server sent the page, and what the page sent the
 *  server, since the watch forwards every frame and the room holds it then. A copy that started
 *  over with each socket would hold nothing of the document when a reconnect's sync begins, while
 *  the page holds all of it: the page's sync reply on the new socket, which carries no struct the
 *  server lacks but the document's whole delete set, as every Yjs v1 update does, would read as a
 *  write of deletions the copy cannot place. A server closes a socket under a page that stays open
 *  - a closed issue's room is closed so its browsers reconnect read-only (`setRoomIssueOpen`,
 *  `packages/envoy/internal/dispatch/docs/service.go`) - and the page reconnects at a moment of its
 *  own (`reconnectDelayMs`). Against the kept copy, that reply repeats what the room holds and
 *  writes nothing, and a change the page made with no socket open, which the reply carries, is
 *  still a write. */
export function documentWriteReader(): DocumentWriteReader {
  const copies = new Map<string, Y.Doc>();
  const copyOf = (document: string): Y.Doc => {
    let copy = copies.get(document);
    if (copy === undefined) {
      copy = new Y.Doc();
      copies.set(document, copy);
    }
    return copy;
  };
  return {
    page: (document, frame) => {
      const copy = copyOf(document);
      const judged = documentWrite(frame, copy);
      // The page's frame reaches the room as the server's own would, so the copy takes it in the
      // same way once it is judged.
      followServer(frame, copy);
      return judged === undefined || judged === "derived" ? undefined : judged.write;
    },
    server: (document, frame) => followServer(frame, copyOf(document)),
  };
}

/** Routes every document socket `page` opens from now on through a watch of the writes it sends
 *  (`DocumentWrites`). */
export async function watchDocumentWrites(page: Page): Promise<DocumentWrites> {
  const writes: string[] = [];
  const synced: string[] = [];
  const reader = documentWriteReader();
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    const server = route.connectToServer();
    const document = new URL(route.url()).pathname;
    let scope: string | undefined;
    let pageReplied = false;
    let serverReplied = false;
    let listed = false;
    const listOnceSynced = () => {
      if (listed || scope === undefined || !pageReplied || !serverReplied) return;
      listed = true;
      synced.push(scope);
    };
    route.onMessage((message) => {
      const frame = frameBytes(message);
      const write = reader.page(document, frame);
      if (write !== undefined) writes.push(write);
      const read = decodeFrame(frame);
      if (read.kind === "sync" && read.step === "step2") pageReplied = true;
      server.send(message);
      listOnceSynced();
    });
    server.onMessage((message) => {
      const frame = frameBytes(message);
      reader.server(document, frame);
      const read = decodeFrame(frame);
      if (read.kind === "auth" && read.subtype === "authenticated") scope = read.text;
      if (read.kind === "sync" && read.step === "step2") serverReplied = true;
      route.send(message);
      listOnceSynced();
    });
  });
  return { heard: await routeSocketRoundTrips(page), synced, writes };
}
