/** The document transport a real-stack row proxies, in a module of its own rather than in
 *  `e2e/editor.ts`: it routes `/ws/doc/` itself, and stubbed spec files import helpers of
 *  `editor.ts`, while no module a stubbed spec file reaches may answer a route (row 2 of
 *  `e2e/__tests__/stub-answers-inventory.test.ts`). Only real-stack spec files import this one. */
import { MessageType, readField } from "@legion/proof-editor/sync-wire";
import type { Page, WebSocketRoute } from "@playwright/test";
import { createDecoder, readVarUint } from "lib0/decoding";

/** Identifies a Hocuspocus server acknowledgement without duplicating its wire constants. */
function isSyncStatusFrame(message: string | Buffer): boolean {
  if (typeof message === "string") {
    return false;
  }
  try {
    const decoder = createDecoder(message);
    readField(decoder); // the document name
    return readVarUint(decoder) === MessageType.SyncStatus;
  } catch {
    return false;
  }
}

/**
 * Proxies the document transport so a test owns its connections. `sever()` closes the ones it
 * made, the way a network blip or a server restart does, and the client reconnects. With
 * `holding`, or after `hold()`, new connections are held rather than connected, so the editor
 * does not sync: the open document reports no layout and every anchored card is still stacked at
 * the top of the margin, which is the state the link's hold exists for, and a reconnect after
 * `sever()` waits. `release()` connects what is held and anything that arrives afterwards.
 * `holdServerFrames()` holds only tag-8 server acknowledgements on connected routes, while still
 * applying each client update to the server. Install it before the page's first navigation: only
 * sockets opened afterwards are routed, and Playwright has no fallthrough for WebSocket routes.
 */
export async function documentTransport(
  page: Page,
  { holding = false }: { holding?: boolean } = {}
): Promise<{
  hold: () => void;
  holdServerFrames: () => void;
  release: () => Promise<void>;
  releaseServerFrames: () => Promise<void>;
  sever: () => Promise<void>;
}> {
  const connects: (() => void)[] = [];
  const heldServerFrames: { message: string | Buffer; route: WebSocketRoute }[] = [];
  const live: WebSocketRoute[] = [];
  let holdingServerFrames = false;
  let releasing = !holding;
  const connect = (route: WebSocketRoute): WebSocketRoute => {
    const server = route.connectToServer();
    live.push(route);
    server.onMessage((message) => {
      if (holdingServerFrames && isSyncStatusFrame(message)) {
        heldServerFrames.push({ message, route });
        return;
      }
      route.send(message);
    });
    return server;
  };
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    if (releasing) {
      connect(route);
      return;
    }
    // The page's sync messages are buffered rather than dropped: the provider sends its first
    // one the moment the socket opens, and a connection that misses it never syncs at all.
    let server: WebSocketRoute | undefined;
    const pending: (string | Buffer)[] = [];
    route.onMessage((message) => {
      if (server === undefined) {
        pending.push(message);
        return;
      }
      server.send(message);
    });
    connects.push(() => {
      server = connect(route);
      for (const message of pending.splice(0)) {
        server.send(message);
      }
    });
  });
  return {
    hold: () => {
      releasing = false;
    },
    holdServerFrames: () => {
      holdingServerFrames = true;
    },
    release: async () => {
      releasing = true;
      for (const connectHeld of connects.splice(0)) {
        connectHeld();
      }
    },
    releaseServerFrames: async () => {
      holdingServerFrames = false;
      for (const { message, route } of heldServerFrames.splice(0)) {
        route.send(message);
      }
    },
    sever: async () => {
      for (const route of live.splice(0)) {
        await route.close({ code: 1012, reason: "transport blip" });
      }
    },
  };
}
