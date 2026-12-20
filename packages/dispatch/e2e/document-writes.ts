/** The writes a page sends on its document sockets (`/ws/doc/`), for a row that reads that an act
 *  of the page's - an open, a caret move, a key, a drag - wrote nothing to its document.
 *
 *  A live editor's change reaches the server's room only as a frame its page sends on the
 *  document's socket, at the transaction that makes the change, and the room writes a version
 *  only of what such frames bring it. So a row reads that absence at its cause: every frame the
 *  page sent, judged by the shared-corpus guard's reading of a frame (`documentWrite`,
 *  `e2e/corpus-guard.ts`) against a copy of the server's document (`documentFrames`). A frame
 *  that changes only attributes the editor derives on every load is no write, as the server
 *  settles such a change without a version. Every frame is forwarded: the watch stops nothing, so
 *  what the row does after it reads the absence still reaches the room.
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

export interface DocumentFrames {
  /** What each frame the page sent that writes would change, in the order the page sent them. */
  readonly writes: readonly string[];
  /** Judges a frame the page sent on a socket of the document at `path`, then follows it. */
  fromPage(path: string, frame: Uint8Array): void;
  /** Follows a frame the server sent on a socket of the document at `path`. */
  fromServer(path: string, frame: Uint8Array): void;
}

/**
 * The watch's reading of the frames on a page's document sockets. Each document has one copy of
 * the server's document, kept across every socket the page opens on it, which follows the frames
 * the server sent the page (`followServer`) and, since the watch forwards them all, the frames the
 * page sent the server.
 *
 * A copy of one socket's frames alone misreads a reconnect. The server closes a document's sockets
 * when its issue closes, and the page connects again and answers the server's state vector with a
 * sync reply that carries its document's whole delete set, as every Yjs v1 update does. The
 * server's own reply to that page, which already holds every struct, holds none, so a copy of the
 * new socket lacks the items that delete set names and reads a reply that deletes nothing the
 * server has not as a write. The copy also takes the page's own updates, which the server does
 * not send back: a page that deleted an item the server held sends that deletion again in each
 * reply.
 */
export function documentFrames(): DocumentFrames {
  const writes: string[] = [];
  const copies = new Map<string, Y.Doc>();
  const copyOf = (path: string): Y.Doc => {
    let copy = copies.get(path);
    if (copy === undefined) {
      copy = new Y.Doc();
      copies.set(path, copy);
    }
    return copy;
  };
  return {
    writes,
    fromPage(path, frame) {
      const copy = copyOf(path);
      const judged = documentWrite(frame, copy);
      if (judged !== undefined && judged !== "derived") writes.push(judged.write);
      followServer(frame, copy);
    },
    fromServer(path, frame) {
      followServer(frame, copyOf(path));
    },
  };
}

const bytes = (message: string | Buffer): Uint8Array =>
  new Uint8Array(typeof message === "string" ? new TextEncoder().encode(message) : message);

/** Routes every document socket `page` opens from now on through a watch of the writes it sends
 *  (`DocumentWrites`). */
export async function watchDocumentWrites(page: Page): Promise<DocumentWrites> {
  const frames = documentFrames();
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    const path = new URL(route.url()).pathname;
    const server = route.connectToServer();
    route.onMessage((message) => {
      frames.fromPage(path, bytes(message));
      server.send(message);
    });
    server.onMessage((message) => {
      frames.fromServer(path, bytes(message));
      route.send(message);
    });
  });
  return { heard: await routeSocketRoundTrips(page), writes: frames.writes };
}
