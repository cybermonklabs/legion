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

export function isLiveSocketUrl(url: URL): boolean {
  return url.pathname === "/ws/live";
}

export function isLiveSocket(socket: BrowserWebSocket): boolean {
  return isLiveSocketUrl(new URL(socket.url()));
}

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

interface BacklinkCountFrame {
  readonly at: number;
  readonly count: number | null | undefined;
}

/** One frame a page received: what it was, and when on this process's `performance.now()`, the clock
 *  a test times the page's requests on. */
interface ReceivedFrame {
  readonly at: number;
  readonly name: string;
}

function frameName(frame: LiveServerFrame): string {
  if (frame.type === "event") return `event ${frame.event.type} ${frame.event.id}`;
  if (frame.type === "backlink_count") return `backlink_count ${frame.issue}`;
  return frame.type;
}

/** `frames` holds one entry for each entry of `received`, at the same index. */
export interface LiveSockets {
  readonly open: Set<BrowserWebSocket>;
  readonly opened: BrowserWebSocket[];
  readonly sent: LiveClientFrame[];
  readonly received: LiveServerFrame["type"][];
  readonly frames: ReceivedFrame[];
  readonly backlinkCounts: BacklinkCountFrame[];
}

export function watchLiveSockets(page: Page): LiveSockets {
  const sockets: LiveSockets = {
    backlinkCounts: [],
    frames: [],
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
    socket.on("framesent", ({ payload }) => {
      sockets.sent.push(JSON.parse(String(payload)) as LiveClientFrame);
    });
    socket.on("framereceived", ({ payload }) => {
      const at = performance.now();
      const frame = JSON.parse(String(payload)) as LiveServerFrame;
      if (frame.type === "backlink_count") {
        sockets.backlinkCounts.push({ at: sockets.received.length, count: frame.count });
      }
      sockets.received.push(frame.type);
      sockets.frames.push({ at, name: frameName(frame) });
    });
  });
  return sockets;
}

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

export function watchFrameTexts(page: Page): string[] {
  const frames: string[] = [];
  page.on("websocket", (socket) => {
    socket.on("framereceived", ({ payload }) => {
      frames.push(typeof payload === "string" ? payload : payload.toString("utf8"));
    });
  });
  return frames;
}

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
