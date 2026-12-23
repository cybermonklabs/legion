import { Y } from "@legion/proof-editor/sync-wire";
import type { Page } from "@playwright/test";

import { documentWrite, followServer } from "./corpus-guard";
import { routeSocketRoundTrips } from "./round-trips";

export interface DocumentWrites {
  readonly writes: readonly string[];
  heard(): Promise<void>;
}

export interface DocumentFrames {
  readonly writes: readonly string[];
  fromPage(path: string, frame: Uint8Array): void;
  fromServer(path: string, frame: Uint8Array): void;
}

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
