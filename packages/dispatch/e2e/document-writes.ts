/** The writes a page sends on its document sockets (`/ws/doc/`), for a row that reads that an act
 *  of the page's - an open, a caret move, a key, a drag - wrote nothing to its document.
 *
 *  A live editor's change reaches the server's room only as a frame its page sends on the
 *  document's socket, at the transaction that makes the change, and the room writes a version
 *  only of what such frames bring it. So a row reads that absence at its cause: every frame the
 *  page sent, judged by the shared-corpus guard's reading of a frame (`documentWrite`,
 *  `e2e/corpus-guard.ts`) against a copy of the server's document that follows the frames the
 *  server sent the page (`followServer`). A frame that changes only attributes the editor derives
 *  on every load is no write, as the server settles such a change without a version. Every frame
 *  is forwarded: the watch stops nothing, so what the row does after it reads the absence still
 *  reaches the room.
 *
 *  A row installs the watch before the page's first navigation: Playwright routes only the sockets
 *  a page opens after the route is in place. */

import { Y } from "@legion/proof-editor/sync-wire";
import type { Page } from "@playwright/test";

import { documentWrite, followServer } from "./corpus-guard";
import { routeSocketRoundTrips } from "./round-trips";

export interface DocumentWrites {
  /** What each frame the page sent that writes would change, in the order the page sent them. */
  readonly writes: readonly string[];
  /** Answers once every frame the page sent on a document socket before the call has been read
   *  here: a socket round trip (`routeSocketRoundTrips`), since Playwright hands this process the
   *  frames a page sends on its routed sockets in the order the page sent them. */
  heard(): Promise<void>;
}

const bytes = (message: string | Buffer): Uint8Array =>
  new Uint8Array(typeof message === "string" ? new TextEncoder().encode(message) : message);

/** Routes every document socket `page` opens from now on through a watch of the writes it sends
 *  (`DocumentWrites`). */
export async function watchDocumentWrites(page: Page): Promise<DocumentWrites> {
  const writes: string[] = [];
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    const server = route.connectToServer();
    const shadow = new Y.Doc();
    route.onMessage((message) => {
      const judged = documentWrite(bytes(message), shadow);
      if (judged !== undefined && judged !== "derived") writes.push(judged.write);
      server.send(message);
    });
    server.onMessage((message) => {
      followServer(bytes(message), shadow);
      route.send(message);
    });
  });
  return { heard: await routeSocketRoundTrips(page), writes };
}
