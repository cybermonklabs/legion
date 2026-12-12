/** The document sockets a layout row's page draws from beside its HTTP answers, recorded and
 *  replayed for the stubbed layout rows (`e2e/layout-rule.stub.e2e.ts`): `/ws/doc/<artifact>`, the
 *  live document a spec, a plan, a Verification document or an artifact is drawn from. A HAR
 *  records no socket and `page.routeWebSocket` has no replay mode, so this writes what the server
 *  sent beside the row's HAR, as `<row>.sockets.json`, and answers from it: the Hocuspocus and Yjs
 *  frames of the first connection to each document, in the order they crossed. On replay each
 *  frame the page sends is answered with the server's frames that followed the page's frame of
 *  the same position in the recording. The frames name the document by the artifact id the scene
 *  replays, and the page's own frames (its state vector, its awareness) change no frame the
 *  server answered with that the page reads.
 *
 *  `/ws/live`, over which an agent's turns reach its live view, is the stub fixture's on every
 *  stubbed row, these among them (`e2e/stub/live-frames.ts`). */
import { readFileSync, writeFileSync } from "node:fs";
import type { Page, TestInfo, WebSocketRoute } from "@playwright/test";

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
}

const DOC = /\/ws\/doc\//;

function frameOf(message: string | Buffer): Frame {
  return typeof message === "string"
    ? { binary: false, data: message }
    : { binary: true, data: message.toString("base64") };
}

function messageOf(frame: Frame): string | Buffer {
  return frame.binary ? Buffer.from(frame.data, "base64") : frame.data;
}

async function record(page: Page, testInfo: TestInfo): Promise<() => void> {
  const recorded: Recorded = { doc: {} };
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
  return () => {
    writeFileSync(recordingPath(testInfo, ".sockets.json"), `${JSON.stringify(recorded)}\n`);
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
}

/** Routes the page's document sockets for one stubbed layout row: recorded against the harness
 *  in a recording run, answered from the recording otherwise. Returns what the row calls after
 *  its last read, which writes the recording in a recording run and does nothing else. */
export async function routeLayoutSockets(page: Page, testInfo: TestInfo): Promise<() => void> {
  if (stubRecording()) return await record(page, testInfo);
  await replay(page, testInfo);
  return () => undefined;
}

/** Answers, on replay, one write the recording does not hold: the reader's read mark on an issue
 *  (`PUT /api/v1/me/issues/{key}/state`), with the server's `UserIssueState` - the fields the
 *  mark wrote over what a new reader holds. A replayed issue page sends it and the HAR holds no
 *  answer, so the stub aborted it. A read mark is a kept write
 *  (`features/writes/write-storage.ts`): the page sent it again on each load and each retry - six
 *  times in one replayed `issue-conversation` row - and each is a request under `/api/v1/me/`,
 *  which the settle wait counts as moving the Inbox number (`e2e/review-routes.ts`). One of the
 *  six, sent as the row moved to its next load, was never answered, and the wait timed out on it.
 *  Answered here, the mark lands once and nothing is sent again. A recording run reaches the
 *  server, which answers it, so this does nothing there. */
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
