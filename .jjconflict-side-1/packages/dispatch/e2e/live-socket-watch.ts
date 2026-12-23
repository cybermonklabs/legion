import { randomBytes } from "node:crypto";
import { request as httpRequest } from "node:http";
import { request as httpsRequest } from "node:https";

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

/** One `GET /ws/live` upgrade attempt observed over Chromium CDP, including HTTP 4xx refusals that
 *  close before a WebSocket opens and therefore carry no close frame or HTTP status on Playwright's
 *  `page.on("websocket")` event. */
export interface LiveSocketHandshakeAttempt {
  readonly requestId: string;
  readonly url: string;
  status?: number;
  statusText?: string;
  errorMessage?: string;
  closed: boolean;
}

export interface LiveSocketHandshakes {
  readonly attempts: LiveSocketHandshakeAttempt[];
  stop(): Promise<void>;
}

/** Records every `GET /ws/live` WebSocket creation and its HTTP handshake status through a direct
 *  Chromium CDP session. Call before `page.goto`. */
export async function watchLiveSocketHandshakes(page: Page): Promise<LiveSocketHandshakes> {
  const cdp = await page.context().newCDPSession(page);
  const byId = new Map<string, LiveSocketHandshakeAttempt>();
  const attempts: LiveSocketHandshakeAttempt[] = [];
  cdp.on("Network.webSocketCreated", (event) => {
    let parsed: URL;
    try {
      parsed = new URL(event.url);
    } catch {
      return;
    }
    if (!isLiveSocketUrl(parsed)) return;
    const attempt: LiveSocketHandshakeAttempt = {
      closed: false,
      requestId: event.requestId,
      url: event.url,
    };
    byId.set(event.requestId, attempt);
    attempts.push(attempt);
  });
  cdp.on("Network.webSocketHandshakeResponseReceived", (event) => {
    const attempt = byId.get(event.requestId);
    if (attempt === undefined) return;
    attempt.status = event.response.status;
    attempt.statusText = event.response.statusText;
  });
  cdp.on("Network.webSocketFrameError", (event) => {
    const attempt = byId.get(event.requestId);
    if (attempt === undefined) return;
    attempt.errorMessage = event.errorMessage;
    if (attempt.status === undefined) {
      const match = /Unexpected response code:\s*(\d{3})\b/.exec(event.errorMessage);
      if (match?.[1] !== undefined) {
        attempt.status = Number(match[1]);
      }
    }
  });
  cdp.on("Network.webSocketClosed", (event) => {
    const attempt = byId.get(event.requestId);
    if (attempt === undefined) return;
    attempt.closed = true;
  });
  await cdp.send("Network.enable");
  return {
    attempts,
    stop: async () => {
      await cdp.detach().catch(() => undefined);
    },
  };
}

export interface LiveSocketUpgradeResponse {
  readonly body: string;
  readonly status: number;
}

/** Makes a real HTTP upgrade request to `target`, returning a refusal's body or closing an
 *  accepted socket immediately. A direct backend target exposes refusals that an eagerly
 *  upgrading proxy would otherwise hide behind its own HTTP 101 response. */
export async function probeLiveSocketUpgrade(
  target: URL,
  headers: Record<string, string>
): Promise<LiveSocketUpgradeResponse> {
  const { promise, resolve, reject } = Promise.withResolvers<LiveSocketUpgradeResponse>();
  const request = target.protocol === "https:" ? httpsRequest : httpRequest;
  const req = request(
    target,
    {
      headers: {
        ...headers,
        Connection: "Upgrade",
        "Sec-WebSocket-Key": randomBytes(16).toString("base64"),
        "Sec-WebSocket-Version": "13",
        Upgrade: "websocket",
      },
    },
    (res) => {
      let body = "";
      res.setEncoding("utf8");
      res.on("data", (chunk: string) => {
        body += chunk;
      });
      res.on("end", () => resolve({ body, status: res.statusCode ?? 0 }));
      res.on("error", reject);
    }
  );
  req.on("upgrade", (res, socket) => {
    socket.destroy();
    resolve({ body: "", status: res.statusCode ?? 0 });
  });
  req.on("error", reject);
  req.end();
  return await promise;
}
