/** The two sockets a layout row's page draws from beside its HTTP answers, recorded and replayed
 *  for the stubbed layout rows (`e2e/layout-rule.stub.e2e.ts`): `/ws/doc/<artifact>`, the live
 *  document a spec, a plan, a Verification document or an artifact is drawn from, and `/ws/live`,
 *  over which an agent's turns reach its live view. A HAR records no socket and
 *  `page.routeWebSocket` has no replay mode (`e2e/stub/live-frames.ts`), so this writes what the
 *  server sent beside the row's HAR, as `<row>.sockets.json`, and answers from it.
 *
 *  - `/ws/doc`: the Hocuspocus and Yjs frames of the first connection to each document, in the
 *    order they crossed. On replay each frame the page sends is answered with the server's frames
 *    that followed the page's frame of the same position in the recording. The frames name the
 *    document by the artifact id the scene replays, and the page's own frames (its state vector,
 *    its awareness) change no frame the server answered with that the page reads.
 *  - `/ws/live`: each subscription's frames, keyed by its view. A subscription carries an id the
 *    page picks (`sub`), so a replayed frame takes the id of the page's own subscription to that
 *    view, and a heartbeat is answered as the server answers it. The recording run keeps every
 *    subscription it made to a view in one list, each load's opening frame (`events_start` or
 *    `snapshot`) among them. A new subscription receives that list in order, with each run of
 *    consecutive openings that differ only in their id sent once; every other frame is sent as
 *    recorded, the same opening again after another frame among them (`subscriptionFrames`,
 *    held by `e2e/__tests__/layout-sockets.test.ts`).
 *
 *  Registered on the page before its first load and after the stub fixture's own `/ws/live`
 *  answer, which it replaces for these rows: Playwright reads the last route registered first
 *  (`routeWebSocket` unshifts its handler, playwright-core 1.64.1). */
import { readFileSync, writeFileSync } from "node:fs";
import { Y } from "@legion/proof-editor/sync-wire";
import type { Page, TestInfo, WebSocketRoute } from "@playwright/test";

import { bytesOf, documentWrite, followServer, WRITE_METHODS } from "./document-writes";
import { answerTo, type LiveClientFrame } from "./stub/live-frames";
import { recordingPath } from "./stub/recordings";
import { stubRecording } from "./stub/selection";

/**
 * The writes a layout row's page made while the row held it to none (`armWrites`): each HTTP
 * request to the API or the sign-in routes whose method writes, and each Yjs update or changing
 * sync reply the page sent on a document socket, read against the document as the server sent
 * it (`documentWrite`, `e2e/document-writes.ts`). A stamp the editor derives on load counts too, as
 * any update the page sends does. Presence (awareness), authentication and the sync handshake
 * pass: the server relays presence and stores none of it. The reader's issue read mark passes
 * too (`ISSUE_READ_MARK_PATH`): a dwell on the end of the conversation sends it whenever the
 * reading leaves that end on screen for a second, and on replay the row answers it itself
 * (`answerIssueReadMarks`), so no server takes it. A document write is not forwarded in a
 * recording run, so it changes no later row's corpus. A page with no entry is not held.
 */
const heldWrites = new WeakMap<Page, string[]>();

/** Holds `page` to no write from now until `disarmWrites`. A page already held is refused: a new
 *  hold would drop the writes of the one before it unanswered. */
export function armWrites(page: Page): void {
  if (heldWrites.has(page)) {
    throw new Error("armWrites: the page is already held; disarmWrites must answer its writes");
  }
  heldWrites.set(page, []);
}

/** Ends the hold `armWrites` began and answers the writes the page made under it. */
export function disarmWrites(page: Page): readonly string[] {
  const writes = heldWrites.get(page) ?? [];
  heldWrites.delete(page);
  return writes;
}

/** Records a frame the page sent on a document socket where the page is held and the frame
 *  writes, and answers whether it did, so a recording run keeps it from the server. */
function heldDocumentWrite(page: Page, message: string | Buffer, shadow: Y.Doc): boolean {
  const writes = heldWrites.get(page);
  if (writes === undefined) return false;
  const judged = documentWrite(bytesOf(message), shadow);
  if (judged === undefined) return false;
  writes.push(judged === "derived" ? "a Yjs update stamping a derived attribute" : judged.write);
  return true;
}

/** Records each request of `page` that writes while the page is held (`armWrites`). */
function holdRequestWrites(page: Page): void {
  page.on("request", (request) => {
    const writes = heldWrites.get(page);
    if (writes === undefined || WRITE_METHODS[request.method()] !== true) return;
    const path = new URL(request.url()).pathname;
    if (isIssueReadMark(request.method(), path)) return;
    if (path.startsWith("/api/") || path.startsWith("/auth/")) {
      writes.push(`${request.method()} ${path}`);
    }
  });
}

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

/** A frame the server sent on `/ws/live`, parsed whole: every field it carried, a field no type
 *  here names among them. */
type ServerFrame = Readonly<Record<string, unknown>>;

/** One recorded `/ws/live` frame as the page's subscription `sub` receives it: the frame the server
 *  sent, every field of it, under the id the page picked rather than the recording run's. */
export function asSubscribed(frame: ServerFrame, sub: string): string {
  return JSON.stringify({ ...frame, sub });
}

/** What one new subscription to a view is answered with, from the frames the recording run kept
 *  for that view, parsed once for the row. The run kept the frames of every subscription it made
 *  to the view in one list, in order, and the server opens each subscription with one frame of
 *  the view's whole state: an events view's `events_start`, a delivery or Legion view's
 *  `snapshot` (`packages/contracts/src/dispatch-api-live.ts`). So each load of the page in that
 *  run left one more opening, and a run of openings that the page would receive byte for byte
 *  alike (`asSubscribed`) is kept once. Every other frame is kept, in its place: an opening that
 *  differs from the one before it, the same opening again after another frame, and every frame
 *  of another type, an `event`, a `delta` or an `error` among them, however often it repeats. */
export function subscriptionFrames(recorded: readonly string[]): readonly ServerFrame[] {
  const frames: ServerFrame[] = [];
  let opening: string | undefined;
  for (const text of recorded) {
    const frame = JSON.parse(text) as ServerFrame;
    if (frame.type !== "events_start" && frame.type !== "snapshot") {
      frames.push(frame);
      opening = undefined;
      continue;
    }
    // Read under one id for every frame: two openings alike under it are alike under the page's
    // own id too, which stands in the same place in each.
    const state = asSubscribed(frame, "");
    if (state !== opening) frames.push(frame);
    opening = state;
  }
  return frames;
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
    const shadow = new Y.Doc();
    socket.onMessage((message) => {
      frames?.push({ from: "page", ...frameOf(message) });
      if (heldDocumentWrite(page, message, shadow)) return;
      server.send(message);
    });
    server.onMessage((message) => {
      frames?.push({ from: "server", ...frameOf(message) });
      followServer(bytesOf(message), shadow);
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
    const shadow = new Y.Doc();
    const answer = (frame: Frame) => {
      const message = messageOf(frame);
      followServer(bytesOf(message), shadow);
      socket.send(message);
    };
    let pageFramesReceived = 0;
    for (const frame of serverFramesAfterEachPageFrame[0] ?? []) answer(frame);
    socket.onMessage((message) => {
      heldDocumentWrite(page, message, shadow);
      pageFramesReceived += 1;
      for (const frame of serverFramesAfterEachPageFrame[pageFramesReceived] ?? []) answer(frame);
    });
  });
  const live = new Map<string, readonly ServerFrame[]>();
  for (const [view, frames] of Object.entries(recorded.live)) {
    live.set(view, subscriptionFrames(frames));
  }
  await page.routeWebSocket(LIVE, (socket: WebSocketRoute) => {
    socket.onMessage((message) => {
      if (typeof message !== "string") return;
      const sent = JSON.parse(message) as LiveClientFrame;
      if (sent.type === "heartbeat") {
        socket.send(JSON.stringify(answerTo({ type: "heartbeat" })));
        return;
      }
      if (sent.type !== "subscribe" || sent.sub === undefined) return;
      for (const frame of live.get(viewKey(sent.view)) ?? []) {
        socket.send(asSubscribed(frame, sent.sub));
      }
    });
  });
}

/** Routes the page's document and live sockets for one stubbed layout row: recorded against the
 *  harness in a recording run, answered from the recording otherwise. Returns what the row calls
 *  after its last read, which writes the recording in a recording run and does nothing else. */
export async function routeLayoutSockets(page: Page, testInfo: TestInfo): Promise<() => void> {
  holdRequestWrites(page);
  if (stubRecording()) return await record(page, testInfo);
  await replay(page, testInfo);
  return () => undefined;
}

/** The reader's read mark on an issue, `PUT /api/v1/me/issues/{key}/state`: the one write a
 *  layout row answers itself on replay (`answerIssueReadMarks`), so the HAR's answer to it is
 *  never served. */
const ISSUE_READ_MARK_PATH = /\/api\/v1\/me\/issues\/[^/]+\/state$/;

/** Whether a request is that read mark: the hold on a layout row's writes lets it through, and
 *  `e2e/__tests__/stub-recordings.test.ts` leaves it out of the answers it reads. */
export function isIssueReadMark(method: string, path: string): boolean {
  return method === "PUT" && ISSUE_READ_MARK_PATH.test(path);
}

/** Answers replayed issue read marks with the server's `UserIssueState` shape: the fields written
 *  over a new reader's defaults. The HAR's answer is not used, because a recording need not hold
 *  every read mark that a replayed page sends. Other methods fall through to the recording.
 *  Recording runs send the write to the real server instead. */
export async function answerIssueReadMarks(page: Page): Promise<void> {
  if (stubRecording()) return;
  await page.route(ISSUE_READ_MARK_PATH, async (route) => {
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
