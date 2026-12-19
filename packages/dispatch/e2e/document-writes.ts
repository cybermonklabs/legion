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
 *  `e2e/__tests__/document-writes.test.ts` drives it with frames. */
export interface DocumentWriteReader {
  /** As `DocumentWrites.synced`. */
  readonly synced: readonly string[];
  /** The reading of one socket the page opened to `document`, the socket's path, which names one
   *  document (`wsUrl`, `web/src/features/doc/connection.ts`). */
  socket(document: string): DocumentSocketReader;
}

/** The reading of one document socket of the page. */
export interface DocumentSocketReader {
  /** The write a frame the page sent would make (`documentWrite`), or undefined for a frame that
   *  writes nothing. */
  page(frame: Uint8Array): string | undefined;
  /** Takes in a frame the server sent the page. */
  server(frame: Uint8Array): void;
}

/** Reads each frame against one copy per document, kept across every socket the page opens for
 *  that document. A server closes a socket under a page that stays open (a closed issue's room
 *  closes so its browsers reconnect read-only: `setRoomIssueOpen`,
 *  `packages/envoy/internal/dispatch/docs/service.go`), and the page reconnects at a moment of its
 *  own (`reconnectDelayMs`). Its sync reply on the new socket carries no struct the room lacks but
 *  the document's whole delete set, as every Yjs v1 update does. Against the kept copy that reply
 *  writes nothing; against a copy started empty with the socket it would read as deletions the
 *  copy cannot place. A change the page made with no socket open is still a write.
 *
 *  The room answers each sync reply and update a page sends with one SyncStatus frame, in the
 *  order sent: 1 when it took the update, 0 when it did not. The copy holds what the server sent
 *  the page, and each frame of the page's that the room answered as taken (SyncStatus 1). A write
 *  the room refused, as it refuses each write a read-only socket sends, stays out of the copy, so
 *  it is a write again when a later socket brings it to the room. */
export function documentWriteReader(): DocumentWriteReader {
  const copies = new Map<string, Y.Doc>();
  const synced: string[] = [];
  return {
    socket: (document) => {
      const copy = copies.get(document) ?? new Y.Doc();
      copies.set(document, copy);
      // The page's sync replies and updates on this socket that the room has not answered yet.
      const unanswered: Uint8Array[] = [];
      let scope: string | undefined;
      let pageReplied = false;
      let serverReplied = false;
      let listed = false;
      const listOnceSynced = () => {
        if (listed || scope === undefined || !pageReplied || !serverReplied) return;
        listed = true;
        synced.push(scope);
      };
      return {
        page: (frame) => {
          const judged = documentWrite(frame, copy);
          const read = decodeFrame(frame);
          if (read.kind === "sync" && read.step !== "step1") unanswered.push(frame);
          if (read.kind === "sync" && read.step === "step2") pageReplied = true;
          listOnceSynced();
          return judged === undefined || judged === "derived" ? undefined : judged.write;
        },
        server: (frame) => {
          const read = decodeFrame(frame);
          if (read.kind === "sync-status") {
            const answered = unanswered.shift();
            if (read.applied && answered !== undefined) followServer(answered, copy);
          } else {
            followServer(frame, copy);
          }
          if (read.kind === "auth" && read.subtype === "authenticated") scope = read.text;
          if (read.kind === "sync" && read.step === "step2") serverReplied = true;
          listOnceSynced();
        },
      };
    },
    synced,
  };
}

/** Routes every document socket `page` opens from now on through a watch of the writes it sends
 *  (`DocumentWrites`). */
export async function watchDocumentWrites(page: Page): Promise<DocumentWrites> {
  const writes: string[] = [];
  const reader = documentWriteReader();
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    const server = route.connectToServer();
    const socket = reader.socket(new URL(route.url()).pathname);
    route.onMessage((message) => {
      server.send(message);
      const write = socket.page(frameBytes(message));
      if (write !== undefined) writes.push(write);
    });
    server.onMessage((message) => {
      route.send(message);
      socket.server(frameBytes(message));
    });
  });
  return { heard: await routeSocketRoundTrips(page), synced: reader.synced, writes };
}
