import type { WebSocket as BrowserWebSocket, Page, WebSocketRoute } from "@playwright/test";

import type { LiveClientFrame, LiveServerFrame } from "../web/src/api/types";

/** Whether `url` is the page's one live socket, whatever query its address carries: the page names
 *  its build there (`LIVE_SOCKET_WEB_BUILD_PARAM`), so a matcher that ends at `/ws/live` stops
 *  intercepting it. It is every row's `page.routeWebSocket` matcher for that socket. */
export function isLiveSocketUrl(url: URL): boolean {
  return url.pathname === "/ws/live";
}

/** Whether a socket the page opened is its one live socket, the one every live view rides. */
export function isLiveSocket(socket: BrowserWebSocket): boolean {
  return isLiveSocketUrl(new URL(socket.url()));
}

/** Lets a routed live socket use Dispatch's own messages and preserves its close code, so a row
 *  that routes the live socket to hold one of its opens still talks to the real server. `closed`,
 *  where given, is told each code Dispatch closes the socket with, as the page is handed it. */
export function connect(route: WebSocketRoute, closed?: (code: number | undefined) => void): void {
  const server = route.connectToServer();
  server.onClose((code, reason) => {
    closed?.(code);
    return route.close({
      ...(code === undefined ? {} : { code }),
      ...(reason === undefined ? {} : { reason }),
    });
  });
}

/** What a page's live sockets did: those open now, every one it opened, every frame it sent, and
 *  the type of every frame it received, in order. */
export interface LiveSockets {
  readonly open: Set<BrowserWebSocket>;
  readonly opened: BrowserWebSocket[];
  readonly sent: LiveClientFrame[];
  readonly received: LiveServerFrame["type"][];
}

/** Records what the page's live sockets do from here on: call it before the page opens one. */
export function watchLiveSockets(page: Page): LiveSockets {
  const sockets: LiveSockets = { open: new Set(), opened: [], received: [], sent: [] };
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    sockets.open.add(socket);
    sockets.opened.push(socket);
    socket.on("close", () => sockets.open.delete(socket));
    // The page sends only the contract's client frames and Dispatch only its server frames, each
    // one JSON object.
    socket.on("framesent", ({ payload }) => {
      sockets.sent.push(JSON.parse(String(payload)) as LiveClientFrame);
    });
    socket.on("framereceived", ({ payload }) => {
      sockets.received.push((JSON.parse(String(payload)) as LiveServerFrame).type);
    });
  });
  return sockets;
}

/** Every frame the page's sockets bring from now on, each as its text, so a row can read a given
 *  event arrive: call it before the page opens one. It records every socket's frames, the live
 *  socket's among them. */
export function watchFrameTexts(page: Page): string[] {
  const frames: string[] = [];
  page.on("websocket", (socket) => {
    socket.on("framereceived", ({ payload }) => {
      frames.push(typeof payload === "string" ? payload : payload.toString("utf8"));
    });
  });
  return frames;
}
