import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
import type { Page, TestInfo, WebSocketRoute } from "@playwright/test";

import { answerTo, type LiveClientFrame } from "./fake/live";
import { recordingPath } from "./stub/recordings";
import { stubRecording } from "./stub/selection";

interface Frame {
  readonly binary: boolean;
  readonly data: string;
}

interface DocConnection {
  readonly frames: readonly ({ readonly from: "page" | "server" } & Frame)[];
}

interface Recorded {
  readonly doc: Record<string, DocConnection>;
  readonly live: Record<string, readonly string[]>;
}

const DOC = /\/ws\/doc\//;
const LIVE = /\/ws\/live/;

function frameOf(message: string | Buffer): Frame {
  return typeof message === "string"
    ? { binary: false, data: message }
    : { binary: true, data: message.toString("base64") };
}

function messageOf(frame: Frame): string | Buffer {
  return frame.binary ? Buffer.from(frame.data, "base64") : frame.data;
}

function viewKey(view: unknown): string {
  return JSON.stringify(view ?? null);
}

async function record(page: Page, testInfo: TestInfo): Promise<() => void> {
  const recorded: { doc: Record<string, DocConnection>; live: Record<string, string[]> } = {
    doc: {},
    live: {},
  };
  await page.routeWebSocket(DOC, (socket: WebSocketRoute) => {
    const path = new URL(socket.url()).pathname;
    const frames: ({ from: "page" | "server" } & Frame)[] | undefined =
      recorded.doc[path] === undefined ? [] : undefined;
    if (frames !== undefined) recorded.doc[path] = { frames };
    const server = socket.connectToServer();
    socket.onMessage((message) => {
      frames?.push({ from: "page", ...frameOf(message) });
      server.send(message);
    });
    server.onMessage((message) => {
      frames?.push({ from: "server", ...frameOf(message) });
      socket.send(message);
    });
  });
  await page.routeWebSocket(LIVE, (socket: WebSocketRoute) => {
    const views = new Map<string, string>();
    const server = socket.connectToServer();
    socket.onMessage((message) => {
      if (typeof message === "string") {
        const sent = JSON.parse(message) as LiveClientFrame;
        if (sent.type === "subscribe" && sent.sub !== undefined) {
          views.set(sent.sub, viewKey(sent.view));
        }
      }
      server.send(message);
    });
    server.onMessage((message) => {
      if (typeof message === "string") {
        const answered = JSON.parse(message) as LiveClientFrame;
        const view = answered.sub === undefined ? undefined : views.get(answered.sub);
        if (view !== undefined) {
          recorded.live[view] ??= [];
          recorded.live[view].push(message);
        }
      }
      socket.send(message);
    });
  });
  return () => {
    const file = recordingPath(testInfo, ".sockets.json");
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, `${JSON.stringify(recorded)}\n`);
  };
}

async function replay(page: Page, testInfo: TestInfo): Promise<void> {
  const recorded = JSON.parse(
    readFileSync(recordingPath(testInfo, ".sockets.json"), "utf8")
  ) as Recorded;
  await page.routeWebSocket(DOC, (socket: WebSocketRoute) => {
    const connection = recorded.doc[new URL(socket.url()).pathname];
    if (connection === undefined) return;
    const serverFramesAfterEachPageFrame: Frame[][] = [[]];
    for (const frame of connection.frames) {
      if (frame.from === "page") serverFramesAfterEachPageFrame.push([]);
      else serverFramesAfterEachPageFrame[serverFramesAfterEachPageFrame.length - 1]?.push(frame);
    }
    let pageFramesReceived = 0;
    for (const frame of serverFramesAfterEachPageFrame[0] ?? []) socket.send(messageOf(frame));
    socket.onMessage(() => {
      pageFramesReceived += 1;
      for (const frame of serverFramesAfterEachPageFrame[pageFramesReceived] ?? []) {
        socket.send(messageOf(frame));
      }
    });
  });
  await page.routeWebSocket(LIVE, (socket: WebSocketRoute) => {
    socket.onMessage((message) => {
      if (typeof message !== "string") return;
      const sent = JSON.parse(message) as LiveClientFrame;
      if (sent.type === "heartbeat") {
        socket.send(JSON.stringify(answerTo({ type: "heartbeat" })));
        return;
      }
      if (sent.type !== "subscribe" || sent.sub === undefined) return;
      for (const frame of recorded.live[viewKey(sent.view)] ?? []) {
        socket.send(JSON.stringify({ ...(JSON.parse(frame) as LiveClientFrame), sub: sent.sub }));
      }
    });
  });
}

export async function routeLayoutSockets(page: Page, testInfo: TestInfo): Promise<() => void> {
  if (stubRecording()) return await record(page, testInfo);
  await replay(page, testInfo);
  return () => undefined;
}

export async function answerIssueReadMarks(page: Page): Promise<void> {
  if (stubRecording()) return;
  await page.route(/\/api\/v1\/me\/issues\/[^/]+\/state$/, async (route) => {
    if (route.request().method() !== "PUT") {
      await route.fallback();
      return;
    }
    const wrote = (route.request().postDataJSON() ?? {}) as Record<string, unknown>;
    await route.fulfill({
      json: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0, ...wrote },
    });
  });
}
