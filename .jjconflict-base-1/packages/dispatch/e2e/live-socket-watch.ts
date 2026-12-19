import { randomBytes } from "node:crypto";
import { request as httpRequest } from "node:http";
import { request as httpsRequest } from "node:https";

import {
  type WebSocket as BrowserWebSocket,
  expect,
  type Page,
  type WebSocketRoute,
} from "@playwright/test";

import type { LiveClientFrame, LiveServerFrame } from "../web/src/api/types";
import { COUNT_WORK_SQL, readStoredCounts } from "./corpus-test";
import { sql } from "./psql";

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

/** One `backlink_count` frame a page's live socket received: its place among every frame received
 *  (its index in `LiveSockets.received`), and its `count` member as Dispatch sent it - on a
 *  subscription's first frame the reader's stored count, a number, or null where none is stored,
 *  and on a notice no member (`undefined`). */
interface BacklinkCountFrame {
  readonly at: number;
  readonly count: number | null | undefined;
}

/** What a page's live sockets did: those open now, every one it opened, every frame it sent, the
 *  type of every frame it received, in order, and beside those types each `backlink_count` frame's
 *  count. */
export interface LiveSockets {
  readonly open: Set<BrowserWebSocket>;
  readonly opened: BrowserWebSocket[];
  readonly sent: LiveClientFrame[];
  readonly received: LiveServerFrame["type"][];
  readonly backlinkCounts: BacklinkCountFrame[];
}

/** Records what the page's live sockets do from here on: call it before the page opens one. */
export function watchLiveSockets(page: Page): LiveSockets {
  const sockets: LiveSockets = {
    backlinkCounts: [],
    open: new Set(),
    opened: [],
    received: [],
    sent: [],
  };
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
      const frame = JSON.parse(String(payload)) as LiveServerFrame;
      if (frame.type === "backlink_count") {
        sockets.backlinkCounts.push({ at: sockets.received.length, count: frame.count });
      }
      sockets.received.push(frame.type);
    });
  });
  return sockets;
}

/** Waits until a count of `issue` is stored (`readStoredCounts`) and the server's backlink count
 *  work is quiet (`COUNT_WORK_SQL` reads 0: no mark left untaken, no issue mark left owed, no fill
 *  of the newest definition that has not ended, started or not, and no sweep running). An issue
 *  page that loads the issue next then shows that count, and its backlink_count view's first frame
 *  carries the same number, on which the page reads nothing more. Before a count is stored the
 *  first frame carries null, and a mark the setup's writes left that the worker counts during the
 *  load sends a notice, though the count does not move: the page reads the issue again on each
 *  (`useBacklinkCountNotice`, `web/src/features/issue/issue-page-read.ts`). A row that asserts a
 *  count or counts what a load reads starts here, so what it reads does not hang on how far the
 *  worker has got. The reset does not wait for the server to register its definition again
 *  (`resetDatabase`), and a count is stored only under a registered definition, so this wait
 *  covers the registration too: the server's identity timer registers it within a second of the
 *  reset (`refs.BacklinkIdentityTick`), which wakes its mark loop and its fill at once, and the
 *  fill of a database of a few issues ends well inside 15 s. Its `stored` check is what holds it
 *  until then: right after a reset whose seed left no mark, the work reads 0 before the server
 *  has registered anything (`reset.e2e.ts`). */
export async function untilCountSettled(issue: string): Promise<void> {
  await expect
    .poll(
      async () => ({
        stored: (await readStoredCounts([issue]))[issue]?.stored,
        work: await sql(COUNT_WORK_SQL),
      }),
      {
        intervals: [100],
        message: `${issue}'s count was not stored with the backlink count work quiet`,
        timeout: 15_000,
      }
    )
    .toEqual({ stored: true, work: "0" });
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
