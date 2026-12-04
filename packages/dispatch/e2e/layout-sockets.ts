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
 *  - `/ws/live`: each subscription's own frames, listed under its view in the order the page
 *    subscribed. On replay the n-th subscription to a view is answered with the n-th recorded
 *    one's frames, but an `event` frame of the event feed (`isFeedEvent`, below). A
 *    subscription carries an id the page picks (`sub`), so a replayed frame takes the id of the
 *    page's own subscription to that view, and a heartbeat is answered as the server answers it.
 *
 *  Registered on the page before its first load and after the stub fixture's own `/ws/live`
 *  answer, which it replaces for these rows: Playwright reads the last route registered first
 *  (`routeWebSocket` unshifts its handler, playwright-core 1.64.1). */
import { readFileSync, writeFileSync } from "node:fs";
import type { Page, TestInfo, WebSocketRoute } from "@playwright/test";

import { answerTo, type LiveClientFrame } from "./stub/live-frames";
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
  /** Each view's subscriptions in the order the page made them, each with its own frames. */
  readonly live: Record<string, readonly (readonly string[])[]>;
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
  const recorded: { doc: Record<string, DocConnection>; live: Record<string, string[][]> } = {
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
    // Each subscription's own frames, in the order the page subscribed to its view: the server
    // sends a subscription the events after the head its page resumed from, and pages of one row
    // resume from different heads, so one subscription's events are no other's.
    const frames = new Map<string, string[]>();
    const server = socket.connectToServer();
    socket.onMessage((message) => {
      if (typeof message === "string") {
        const sent = JSON.parse(message) as LiveClientFrame;
        if (sent.type === "subscribe" && sent.sub !== undefined) {
          const view = viewKey(sent.view);
          const own: string[] = [];
          frames.set(sent.sub, own);
          recorded.live[view] ??= [];
          recorded.live[view].push(own);
        }
      }
      server.send(message);
    });
    server.onMessage((message) => {
      if (typeof message === "string") {
        const answered = JSON.parse(message) as LiveClientFrame;
        if (answered.sub !== undefined) frames.get(answered.sub)?.push(message);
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
    let pageFramesReceived = 0;
    for (const frame of serverFramesAfterEachPageFrame[0] ?? []) socket.send(messageOf(frame));
    socket.onMessage(() => {
      pageFramesReceived += 1;
      for (const frame of serverFramesAfterEachPageFrame[pageFramesReceived] ?? []) {
        socket.send(messageOf(frame));
      }
    });
  });
  // The n-th subscription the page makes to a view, over every load of the row, is answered with
  // the frames the n-th recorded subscription to it got, and one past the last with the last's:
  // a subscription is sent the events after the head its page resumed from, so the frames of
  // another load's subscription are not this one's.
  const subscriptions = new Map<string, number>();
  await page.routeWebSocket(LIVE, (socket: WebSocketRoute) => {
    socket.onMessage((message) => {
      if (typeof message !== "string") return;
      const sent = JSON.parse(message) as LiveClientFrame;
      if (sent.type === "heartbeat") {
        socket.send(JSON.stringify(answerTo({ type: "heartbeat" })));
        return;
      }
      if (sent.type !== "subscribe" || sent.sub === undefined) return;
      const view = viewKey(sent.view);
      const made = recorded.live[view] ?? [];
      const index = subscriptions.get(view) ?? 0;
      subscriptions.set(view, index + 1);
      for (const frame of made[Math.min(index, made.length - 1)] ?? []) {
        const recordedFrame = JSON.parse(frame) as LiveClientFrame;
        if (isFeedEvent(view, recordedFrame)) continue;
        socket.send(JSON.stringify({ ...recordedFrame, sub: sent.sub }));
      }
    });
  });
}

/** Whether `frame`, recorded for `view`, is an event the event feed delivered: one the replay does
 *  not send. Such an event reaches a layout row's load by the server's own timing, never by the
 *  row - the edit notice the seed's last edit sends 30 s later (`edit_notices.go`,
 *  `defaultEditNoticeQuiet`), or the echo of the page's own read mark - and the page answers it
 *  with a refresh of what the event touches (`web/src/api/event-refresh.ts`). In the recording
 *  run that refresh can still be in flight when the row moves to its next load, so the HAR may
 *  not hold it, and the replay would abort it (`notFound: "abort"`) and draw the read's failure
 *  in place of the page the row measures. The page a layout row measures is the answer of its
 *  own reads, which the HAR holds; the feed's `events_start` frame, which opens the feed at its
 *  head, is still sent. */
function isFeedEvent(view: string, frame: LiveClientFrame): boolean {
  return view === viewKey({ kind: "events" }) && frame.type === "event";
}

/** Routes the page's document and live sockets for one stubbed layout row: recorded against the
 *  harness in a recording run, answered from the recording otherwise. Returns what the row calls
 *  after its last read, which writes the recording in a recording run and does nothing else. */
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
 *  server, which answers it, so this does nothing there.
 *
 *  A mark the row's next load cuts before its answer stays kept in the tab, and a later load
 *  takes it up as its landing seeds the page (`readLanding`, `web/src/api/queries.ts`). With no
 *  press waiting for it, its landing refreshes every read the page holds (`Writes.#landed`), each
 *  through its own route; a cold load's recording holds none of those, since the landing seeded
 *  them, so the stub aborted each one and the page drew "Couldn't load this issue" in place of
 *  the page the row measures. So each document of a replayed row starts with no kept write
 *  (`dispatch.write:<key>`, as `e2e/keyed-writes.ts` reads it), so no load takes up a write an
 *  earlier load left. */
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
  await page.addInitScript(() => {
    try {
      for (const key of Object.keys(window.sessionStorage)) {
        if (key.startsWith("dispatch.write:")) window.sessionStorage.removeItem(key);
      }
    } catch {
      // This frame has no storage of its own, and keeps no write.
    }
  });
}
