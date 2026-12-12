import { describe, expect, test } from "bun:test";

import {
  type ObserverAction,
  type ObserverFeed,
  observerFeed,
  observerSocketAddress,
  RESUME_BACKOFF_MS,
  stepObserver,
  subscribeFrame,
} from "../tab-work/observer";
import { serverFrame } from "../tab-work/window";

// The observer's events view through rotations and losses of its `/ws/live` socket: what it
// records, what it resumes after, and when it gives up. Each frame is read as the observer reads
// the server's (`serverFrame`), in the wire's shape of
// `packages/envoy/internal/dispatch/api/live_events.go`.

const SUB = "observer";

/** The feed the helpers below step: each test sets it before its first step. */
let current: ObserverFeed = observerFeed(SUB);

function frame(value: Record<string, unknown>): ObserverAction {
  return stepObserver(current, { frame: serverFrame(JSON.stringify(value)), input: "frame" });
}

function start(since: string, replayComplete: boolean): ObserverAction {
  return frame({ replay_complete: replayComplete, since, sub: SUB, type: "events_start" });
}

function event(id: number, sub = SUB): ObserverAction {
  return frame({
    event: { id, issue_key: "SHAPE-1", project: "SHAPE", type: "comment.created" },
    id: String(id),
    sub,
    type: "event",
  });
}

function closed(code: number): ObserverAction {
  return stepObserver(current, { code, input: "closed" });
}

/** A feed whose first start began after `since` and that then received `ids`. */
function startedFeed(since: string, ids: readonly number[] = []): ObserverFeed {
  current = observerFeed(SUB);
  expect(start(since, false)).toEqual({ action: "started" });
  for (const id of ids) event(id);
  return current;
}

const ids = (feed: ObserverFeed) => feed.events.map((item) => item.eventId);

describe("the first start", () => {
  test("events_start settles the start and sets the cursor to its since", () => {
    current = observerFeed(SUB);
    expect(current.phase).toBe("starting");
    expect(current.cursor).toBeNull();
    expect(start("7", false)).toEqual({ action: "started" });
    expect(current.phase).toBe("started");
    expect(current.cursor).toBe("7");
    // The first subscribe resumes nothing, so its incomplete replay is no gap.
    expect(current.gaps).toEqual([]);
  });

  test("the first subscribe names no resume, and a resume names the cursor", () => {
    expect(subscribeFrame(SUB, null)).toEqual({
      sub: SUB,
      type: "subscribe",
      view: { kind: "events" },
    });
    expect(subscribeFrame(SUB, "12")).toEqual({
      resume: { since: "12" },
      sub: SUB,
      type: "subscribe",
      view: { kind: "events" },
    });
  });

  test("a close before events_start fails the start and tries nothing again", () => {
    current = observerFeed(SUB);
    expect(closed(1006)).toEqual({ action: "fail", why: "its socket closed with 1006" });
    expect(current.phase).toBe("failed");
    expect(closed(4001)).toEqual({ action: "none" });
    expect(start("7", true)).toEqual({ action: "none" });
    expect(current.phase).toBe("failed");
  });

  test("a socket failure before events_start fails the start", () => {
    current = observerFeed(SUB);
    expect(stepObserver(current, { input: "failed" })).toEqual({
      action: "fail",
      why: "its socket failed",
    });
    expect(stepObserver(current, { input: "failed" })).toEqual({ action: "none" });
  });

  test("an error frame for the sub before events_start fails the start", () => {
    current = observerFeed(SUB);
    expect(frame({ code: "INVALID_FRAME", message: "no", sub: SUB, type: "error" })).toEqual({
      action: "fail",
      why: "the server refused its subscribe with INVALID_FRAME",
    });
    expect(closed(1000)).toEqual({ action: "none" });
  });

  test("an ended frame for the sub before events_start fails the start", () => {
    current = observerFeed(SUB);
    expect(frame({ reason: "behind", sub: SUB, type: "ended" })).toEqual({
      action: "fail",
      why: "the server ended its subscribe (behind) before it started",
    });
  });

  test("a frame of another sub moves nothing", () => {
    current = observerFeed(SUB);
    expect(frame({ code: "INVALID_FRAME", sub: "other", type: "error" })).toEqual({
      action: "none",
    });
    expect(
      frame({ replay_complete: true, since: "3", sub: "other", type: "events_start" })
    ).toEqual({ action: "none" });
    expect(current.phase).toBe("starting");
  });
});

describe("events", () => {
  test("an event is recorded once and moves the cursor to its id", () => {
    const feed = startedFeed("7", [8, 9]);
    expect(ids(feed)).toEqual(["8", "9"]);
    expect(feed.cursor).toBe("9");
    expect(event(9)).toEqual({ action: "none" });
    expect(ids(feed)).toEqual(["8", "9"]);
    expect(event(10, "other")).toEqual({ action: "none" });
    expect(ids(feed)).toEqual(["8", "9"]);
  });

  test("an event replayed after a reconnect is not recorded again", () => {
    const feed = startedFeed("7", [8, 9]);
    closed(4001);
    expect(start("8", true)).toEqual({ action: "none" });
    event(9);
    event(10);
    expect(ids(feed)).toEqual(["8", "9", "10"]);
    expect(feed.cursor).toBe("10");
    expect(feed.gaps).toEqual([]);
  });
});

describe("after the start", () => {
  test("a 4001 asks for a new socket at once, resuming after the newest event", () => {
    const feed = startedFeed("7", [8, 9]);
    expect(closed(4001)).toEqual({
      action: "reconnect",
      delayMs: 0,
      subscribe: subscribeFrame(SUB, "9"),
    });
    expect(feed.phase).toBe("resuming");
    expect(start("9", true)).toEqual({ action: "none" });
    expect(feed.phase).toBe("started");
  });

  test("with no event yet, a reconnect resumes after the id the start began after", () => {
    startedFeed("7");
    expect(closed(4001)).toEqual({
      action: "reconnect",
      delayMs: 0,
      subscribe: subscribeFrame(SUB, "7"),
    });
  });

  test("a 1012, 1013 or 1006 asks for a new socket after the backoff", () => {
    for (const code of [1012, 1013, 1006]) {
      startedFeed("7", [8]);
      expect(closed(code)).toEqual({
        action: "reconnect",
        delayMs: RESUME_BACKOFF_MS[0],
        subscribe: subscribeFrame(SUB, "8"),
      });
    }
    startedFeed("7", [8]);
    expect(stepObserver(current, { input: "failed" })).toEqual({
      action: "reconnect",
      delayMs: RESUME_BACKOFF_MS[0],
      subscribe: subscribeFrame(SUB, "8"),
    });
  });

  test("each reconnect that comes to no start waits longer, up to 1 s, and a start resets it", () => {
    const feed = startedFeed("7", [8]);
    const delays = [closed(4001)];
    for (let index = 0; index < 6; index += 1) delays.push(closed(1006));
    expect(delays.map((action) => (action.action === "reconnect" ? action.delayMs : null))).toEqual(
      [0, 50, 100, 250, 500, 1000, 1000]
    );
    expect(feed.phase).toBe("resuming");
    start("8", true);
    expect(closed(1012)).toMatchObject({ action: "reconnect", delayMs: 50 });
  });

  test("an ended frame asks for a subscribe again at once on the open socket", () => {
    const feed = startedFeed("7", [8, 9]);
    expect(frame({ reason: "behind", sub: SUB, type: "ended" })).toEqual({
      action: "resubscribe",
      delayMs: 0,
      subscribe: subscribeFrame(SUB, "9"),
    });
    expect(feed.phase).toBe("resuming");
    // One that ends again before it started waits out the backoff.
    expect(frame({ reason: "dropped", sub: SUB, type: "ended" })).toEqual({
      action: "resubscribe",
      delayMs: 50,
      subscribe: subscribeFrame(SUB, "9"),
    });
    expect(start("9", true)).toEqual({ action: "none" });
    expect(feed.phase).toBe("started");
  });

  test("a refusal of a resume asks for a subscribe again after the backoff", () => {
    startedFeed("7", [8]);
    closed(4001);
    expect(frame({ code: "UNAVAILABLE", sub: SUB, type: "error" })).toEqual({
      action: "resubscribe",
      delayMs: 50,
      subscribe: subscribeFrame(SUB, "8"),
    });
  });

  test("a resume Dispatch replayed nothing of records the gap", () => {
    const feed = startedFeed("7", [8, 9]);
    closed(4001);
    expect(start("400", false)).toEqual({ action: "none" });
    expect(feed.gaps).toEqual([{ resumedAfter: "9", startedAfter: "400" }]);
    expect(feed.phase).toBe("started");
    event(401);
    expect(feed.cursor).toBe("401");
    frame({ reason: "behind", sub: SUB, type: "ended" });
    expect(start("401", true)).toEqual({ action: "none" });
    expect(feed.gaps).toEqual([{ resumedAfter: "9", startedAfter: "400" }]);
  });

  test("a close after the measure closed the observer asks for nothing", () => {
    const feed = startedFeed("7", [8]);
    expect(stepObserver(feed, { input: "stopped" })).toEqual({ action: "none" });
    expect(feed.phase).toBe("closed");
    expect(closed(4001)).toEqual({ action: "none" });
    expect(closed(1006)).toEqual({ action: "none" });
    expect(frame({ reason: "behind", sub: SUB, type: "ended" })).toEqual({ action: "none" });
    expect(event(9)).toEqual({ action: "none" });
    expect(ids(feed)).toEqual(["8"]);
  });

  test("a close after the measure closed a resuming observer asks for nothing", () => {
    const feed = startedFeed("7", [8]);
    closed(1006);
    stepObserver(feed, { input: "stopped" });
    expect(closed(1006)).toEqual({ action: "none" });
    expect(start("8", true)).toEqual({ action: "none" });
    expect(feed.phase).toBe("closed");
  });
});

// The address the observer opens its socket at names the build the server serves, since Dispatch
// refuses a signed-in live socket that names none
// (`packages/envoy/internal/dispatch/api/live_socket.go`).

/** The tag a built `index.html` loads its entry chunk with, as Vite writes it. */
const ENTRY_SCRIPT = '<script type="module" crossorigin src="/assets/index-C9qIWdh7.js"></script>';

/** An `index.html` whose `<head>` holds `head`. */
const indexHtml = (head: string) =>
  `<!doctype html>\n<html lang="en">\n<head>\n${head}\n</head>\n<body></body>\n</html>\n`;

describe("the socket address", () => {
  test("names in web_build the entry chunk the server's index.html loads", () => {
    expect(observerSocketAddress("http://127.0.0.1:41001", indexHtml(ENTRY_SCRIPT))).toBe(
      "ws://127.0.0.1:41001/ws/live?web_build=%2Fassets%2Findex-C9qIWdh7.js"
    );
  });

  test("is a wss: address on an https: server", () => {
    expect(observerSocketAddress("https://127.0.0.1:41001", indexHtml(ENTRY_SCRIPT))).toBe(
      "wss://127.0.0.1:41001/ws/live?web_build=%2Fassets%2Findex-C9qIWdh7.js"
    );
  });

  test("a page that names no entry chunk is refused, naming the page", () => {
    // A page of Vite's dev server loads the app's source, no entry chunk of a build.
    const devPage = indexHtml('<script type="module" src="/src/main.tsx"></script>');
    expect(() => observerSocketAddress("http://127.0.0.1:41001", devPage)).toThrow(
      "http://127.0.0.1:41001/ names no entry chunk"
    );
  });
});
