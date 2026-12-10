import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { DISPATCH_EVENT_TYPES } from "@legion/contracts";

import { LIVE_SOCKET_SILENT_MS } from "../../web/src/api/timing";
import { CREDENTIAL_POLL_INTERVAL_MS } from "../../web/src/features/credentials/pending";
import { AGENT_REGISTRY_POLL_MS } from "../../web/src/features/refs/agent-registry";
import { SILENCE_WAITS } from "../tab-work/bounds";
import { eventsBefore } from "../tab-work/observer";
import type { TabWorkPage } from "../tab-work/pages";
import { answersDiffer, doubleRead, type TabAnswer } from "../tab-work/reads";
import {
  accountSpan,
  afterStep,
  calibrationUnknowns,
  clientFrame,
  type EventReading,
  gridTime,
  heldCounts,
  isPlaceableView,
  learnTimers,
  logSettle,
  MAX_FLUSH_STEPS,
  nextMove,
  nextQuietMove,
  observedFromHead,
  QUIET_STEPS,
  receivesEvents,
  SETTLE_MS,
  type SettleTime,
  SILENCE_MARGIN_MS,
  STEP_LIMIT_STEPS,
  serverFrame,
  settledWindow,
  settlesOf,
  stepWindow,
  subscriptionsOf,
  type TabLogEntry,
  type TimerRead,
  tabWroteSince,
  WINDOW_GUARD_STEPS,
  type WindowOpen,
  type WindowState,
  windowOpen,
  withoutOwnWrites,
} from "../tab-work/window";

// The frames are the real server's, as `e2e/tools/capture-live.ts` captured them
// (`fixtures/tab-work/frames.json`).

const ORIGIN = "http://127.0.0.1:4100";
const fixtures = new URL("./fixtures/tab-work/", import.meta.url);

interface CapturedFrame {
  readonly order: number;
  readonly socket: number;
  readonly direction: "sent" | "received" | "closed";
  readonly frame?: unknown;
}

const captured: readonly CapturedFrame[] = JSON.parse(
  readFileSync(new URL("frames.json", fixtures), "utf8")
);

/** The captured frames as one tab's log: each socket opened before its first frame. */
function capturedLog(page: TabWorkPage = "issue"): TabLogEntry[] {
  const log: TabLogEntry[] = [];
  const opened = new Set<number>();
  for (const frame of captured) {
    if (!opened.has(frame.socket)) {
      opened.add(frame.socket);
      log.push({
        entry: "socket-opened",
        page,
        seq: log.length,
        socket: frame.socket,
        url: `${ORIGIN.replace("http", "ws")}/ws/live`,
      });
    }
    if (frame.direction === "closed") {
      log.push({
        entry: "socket-closed",
        page,
        seq: log.length,
        socket: frame.socket,
        url: `${ORIGIN}/ws/live`,
      });
    } else {
      log.push({
        entry: frame.direction === "sent" ? "frame-sent" : "frame-received",
        frameText: JSON.stringify(frame.frame),
        page,
        seq: log.length,
        socket: frame.socket,
      });
    }
  }
  return log;
}

const event = (
  id: string,
  type: string,
  issueKey: string | null,
  projectKey: string | null
): EventReading => ({
  artifactId: null,
  eventId: id,
  eventType: type,
  issueKey,
  payload: {},
  projectKey,
});

const COMMENT = event("21", "comment.created", "SHAPE-1", "SHAPE");
const MARKER = event("22", "handoff.recorded", "MARK-1", "MARK");

/** A window of `comment.created` driven to the state just before `input`'s row. */
function windowAt(phase: "opened" | "marker-written" | "class-seen"): WindowState {
  let state = stepWindow(settledWindow("comment.created", "MARK"), { input: "open", seq: 10 });
  if (phase === "opened") return state;
  state = stepWindow(state, { call: "createComment", input: "write-returned" });
  state = stepWindow(state, { eventId: MARKER.eventId, input: "marker-written" });
  if (phase === "marker-written") return state;
  return stepWindow(state, { between: [COMMENT], input: "observer-saw-marker" });
}

describe("the captured frames", () => {
  test("each frame shape the server sent and the page sent reads as its own type", () => {
    const received = captured.filter((frame) => frame.direction === "received");
    const sent = captured.filter((frame) => frame.direction === "sent");
    const types = new Set(received.map((frame) => serverFrame(JSON.stringify(frame.frame)).type));
    for (const type of ["events_start", "event", "heartbeat", "ended", "error", "agent"]) {
      expect(types.has(type as never), type).toBe(true);
    }
    expect(types.has("unreadable")).toBe(false);
    const kinds = sent.map((frame) => clientFrame(JSON.stringify(frame.frame)).type);
    expect(new Set(kinds)).toEqual(new Set(["subscribe", "unsubscribe"]));
    const start = received
      .map((frame) => serverFrame(JSON.stringify(frame.frame)))
      .find((frame) => frame.type === "events_start");
    expect(start).toEqual({
      replayComplete: false,
      since: expect.any(String),
      sub: "events",
      type: "events_start",
    });
    const commented = received
      .map((frame) => serverFrame(JSON.stringify(frame.frame)))
      .find((frame) => frame.type === "event");
    expect(commented?.type === "event" && commented.event.issueKey).toBe("SHAPE-1");
    expect(serverFrame("not json")).toEqual({ frameText: "not json", type: "unreadable" });
    expect(clientFrame('{"type":"subscribe"}').type).toBe("unreadable");
  });

  test("subscriptions are held per open socket: an ended or refused view leaves, a closed socket takes its views", () => {
    const log = capturedLog();
    // Before the rotation's close: the first socket's subscribes, its `ended` agent view, its
    // refused one and its unsubscribe.
    const rotation = Math.min(
      ...log.filter((entry) => entry.entry === "socket-closed").map((entry) => entry.seq)
    );
    const first = subscriptionsOf(log, "issue", rotation);
    expect([...first.keys()]).toEqual([1]);
    expect([...(first.get(1)?.keys() ?? [])]).toEqual(["events"]);
    expect(receivesEvents(first)).toBe(true);
    // The rotation's close (4001) took the first socket's events view with it, with no unsubscribe;
    // the second socket holds its own, started by its own `events_start`.
    const end = subscriptionsOf(log, "issue");
    expect([...end.keys()]).toEqual([]);
    const afterSecondOpen =
      (log.filter((entry) => entry.entry === "frame-received" && entry.socket === 2).at(-1)?.seq ??
        0) + 1;
    const second = subscriptionsOf(log, "issue", afterSecondOpen);
    expect([...second.keys()]).toEqual([2]);
    expect(heldCounts(second)).toEqual({ agentStreams: 0, views: 1 });
    // Counted from every frame sent instead, the events view would be held twice.
    const sentSubscribes = log.filter(
      (entry) =>
        entry.entry === "frame-sent" &&
        clientFrame(entry.frameText).type === "subscribe" &&
        entry.frameText.includes('"events"')
    );
    expect(sentSubscribes).toHaveLength(2);
  });

  test("the views held at a point of the log are those of the entries before it, as a span's end is", () => {
    const log: TabLogEntry[] = [
      { entry: "socket-opened", page: "agents", seq: 0, socket: 3, url: "ws://h/ws/live" },
      {
        entry: "frame-sent",
        frameText: '{"type":"subscribe","sub":"a1","view":{"kind":"agent","session_id":"s1"}}',
        page: "agents",
        seq: 1,
        socket: 3,
      },
      // The hidden step's five minutes end here: a tab shown again subscribes at once.
      {
        entry: "frame-sent",
        frameText: '{"type":"subscribe","sub":"a2","view":{"kind":"agent","session_id":"s1"}}',
        page: "agents",
        seq: 2,
        socket: 3,
      },
    ];
    expect(heldCounts(subscriptionsOf(log, "agents", 2))).toEqual({ agentStreams: 1, views: 1 });
    expect(heldCounts(subscriptionsOf(log, "agents", 3))).toEqual({ agentStreams: 2, views: 2 });
  });

  test("a view the contract does not name cannot be placed; one sent no events_start receives nothing", () => {
    const log: TabLogEntry[] = [
      { entry: "socket-opened", page: "board", seq: 0, socket: 7, url: "ws://h/ws/live" },
      {
        entry: "frame-sent",
        frameText: '{"type":"subscribe","sub":"s1","view":{"kind":"events"}}',
        page: "board",
        seq: 1,
        socket: 7,
      },
      {
        entry: "frame-sent",
        frameText: '{"type":"subscribe","sub":"s2","view":{"kind":"board_rows"}}',
        page: "board",
        seq: 2,
        socket: 7,
      },
    ];
    const held = subscriptionsOf(log, "board");
    const kinds = [...held.values()].flatMap((views) =>
      [...views.values()].map((view) => view.viewKind)
    );
    expect(kinds.filter((kind) => !isPlaceableView(kind))).toEqual(["board_rows"]);
    expect(receivesEvents(held)).toBe(false);
    // A document socket holds no live view.
    const doc = subscriptionsOf(
      [{ entry: "socket-opened", page: "spec", seq: 0, socket: 1, url: "ws://h/ws/doc" }],
      "spec"
    );
    expect(doc.size).toBe(0);
  });
});

describe("the state table", () => {
  test("Settled | open → Opened: the log is marked", () => {
    const state = stepWindow(settledWindow("comment.created", "MARK"), { input: "open", seq: 10 });
    expect(state.phase).toBe("opened");
    expect(state.openedSeq).toBe(10);
    expect(() => stepWindow(state, { input: "open", seq: 11 })).toThrow("takes no input open");
  });

  test("Opened | the class write returns → Written, and the marker written at once → MarkerWritten", () => {
    const written = stepWindow(windowAt("opened"), {
      call: "createComment",
      input: "write-returned",
    });
    expect(written.phase).toBe("written");
    expect(written.writeCall).toBe("createComment");
    const marked = stepWindow(written, { eventId: "22", input: "marker-written" });
    expect(marked.phase).toBe("marker-written");
    expect(marked.markerEventId).toBe("22");
  });

  test("Opened | the class write fails → UNKNOWN for the class, naming the call and its answer; the window still closes", () => {
    let state = stepWindow(windowAt("opened"), {
      answer: "409 ISSUE_CLOSED",
      call: "createComment",
      input: "write-failed",
    });
    expect(state.unknowns).toEqual([
      { page: null, scope: "class", why: "the write createComment failed: 409 ISSUE_CLOSED" },
    ]);
    state = stepWindow(state, { eventId: "22", input: "marker-written" });
    state = stepWindow(state, { between: [], input: "observer-saw-marker" });
    expect(state.phase).toBe("marker-seen");
    state = stepWindow(state, { flushSteps: 1, input: "flushed", seq: 30 });
    expect(stepWindow(state, { input: "judged" }).phase).toBe("judged");
    expect(state.unknowns).toHaveLength(1);
  });

  test("MarkerWritten | the observer receives the marker → MarkerSeen; exactly one event of the class → ClassSeen", () => {
    const state = windowAt("class-seen");
    expect(state.phase).toBe("class-seen");
    expect(state.classEvent).toEqual(COMMENT);
    expect(state.unknowns).toEqual([]);
  });

  test("MarkerSeen | no event between the write and the marker → UNKNOWN for the class; the window still flushes", () => {
    let state = stepWindow(windowAt("marker-written"), {
      between: [],
      input: "observer-saw-marker",
    });
    expect(state.phase).toBe("marker-seen");
    expect(state.unknowns).toEqual([
      { page: null, scope: "class", why: "the write made no event of comment.created" },
    ]);
    state = stepWindow(state, { flushSteps: 1, input: "flushed", seq: 30 });
    expect(state.phase).toBe("flushed");
  });

  test("MarkerSeen | an event of another type, or a second of the class → UNKNOWN naming it", () => {
    const other = stepWindow(windowAt("marker-written"), {
      between: [event("21", "artifact.version", "SHAPE-1", "SHAPE")],
      input: "observer-saw-marker",
    });
    expect(other.unknowns.map((item) => item.why)).toEqual([
      "the window holds a second event: event 21 (artifact.version on SHAPE-1)",
    ]);
    const twice = stepWindow(windowAt("marker-written"), {
      between: [COMMENT, event("23", "comment.created", "SHAPE-1", "SHAPE")],
      input: "observer-saw-marker",
    });
    expect(twice.unknowns.map((item) => item.why)).toEqual([
      "the window holds a second event: event 23 (comment.created on SHAPE-1)",
    ]);
    expect(twice.phase).toBe("marker-seen");
  });

  test("ClassSeen | a tab holding the events view has not yet received the class event's frame → wait for it", () => {
    let state = stepWindow(windowAt("class-seen"), {
      input: "receivers",
      pages: ["issue", "inbox"],
    });
    expect(state.waitingOn).toEqual(["issue", "inbox"]);
    expect(() => stepWindow(state, { flushSteps: 1, input: "flushed", seq: 30 })).toThrow(
      "takes no input flushed"
    );
    state = stepWindow(state, { event: COMMENT, input: "tab-frame", page: "issue" });
    expect(state.waitingOn).toEqual(["inbox"]);
    state = stepWindow(state, { event: COMMENT, input: "tab-frame", page: "inbox" });
    expect(state.waitingOn).toEqual([]);
  });

  test("MarkerSeen | a tab holds a view the measure cannot place → UNKNOWN for the page, naming the view", () => {
    const state = stepWindow(windowAt("class-seen"), {
      input: "tab-views",
      views: { board: ["events", "board_rows"], issue: ["events", "agent"] },
    });
    expect(state.unknowns).toEqual([
      {
        page: "board",
        scope: "page",
        why: "the page holds a view the measure cannot place: board_rows",
      },
    ]);
  });

  test("ClassSeen, every receiving tab has its frame | the clock settles and flushes → Flushed; one flush step too many is UNKNOWN", () => {
    const waited = stepWindow(
      stepWindow(windowAt("class-seen"), { input: "receivers", pages: [] }),
      {
        flushSteps: 1,
        input: "flushed",
        seq: 40,
      }
    );
    expect(waited.phase).toBe("flushed");
    expect(waited.flushedSeq).toBe(40);
    const unsettled = stepWindow(
      stepWindow(windowAt("class-seen"), { input: "receivers", pages: [] }),
      {
        flushSteps: MAX_FLUSH_STEPS + 1,
        input: "flushed",
        seq: 40,
      }
    );
    expect(unsettled.unknowns.map((item) => item.why)).toEqual([
      `the window did not settle in ${MAX_FLUSH_STEPS} flush steps`,
    ]);
  });

  test("Flushed | — → Judged: the window's requests are those each tab started between Opened and Flushed", () => {
    const log: TabLogEntry[] = [
      {
        entry: "request",
        method: "GET",
        page: "issue",
        requestHeaders: {},
        requestId: 1,
        seq: 5,
        url: `${ORIGIN}/api/v1/issues/SHAPE-1`,
      },
      { entry: "finished", failed: false, page: "issue", requestId: 1, responseBytes: 100, seq: 6 },
      {
        entry: "request",
        method: "GET",
        page: "issue",
        requestHeaders: { "dispatch-trees": "1" },
        requestId: 2,
        seq: 11,
        url: `${ORIGIN}/api/v1/issues/SHAPE-1/comments?order=asc&limit=50`,
      },
      {
        entry: "request",
        method: "GET",
        page: "issue",
        requestHeaders: {},
        requestId: 3,
        seq: 12,
        url: `${ORIGIN}/api/v1/issues/SHAPE-1/comments?limit=50&order=asc`,
      },
      {
        entry: "request",
        method: "GET",
        page: "inbox",
        requestHeaders: {},
        requestId: 4,
        seq: 13,
        url: `${ORIGIN}/api/v1/inbox`,
      },
      {
        entry: "request",
        method: "GET",
        page: "issue",
        requestHeaders: {},
        requestId: 5,
        seq: 14,
        url: `${ORIGIN}/assets/chunk.js`,
      },
      {
        entry: "request",
        method: "GET",
        page: "issue",
        requestHeaders: {},
        requestId: 6,
        seq: 15,
        url: "ws://127.0.0.1:4100/ws/live",
      },
      {
        entry: "frame-received",
        frameText: JSON.stringify({
          event: {
            id: 21,
            issue_key: "SHAPE-1",
            payload: {},
            project: "SHAPE",
            type: "comment.created",
          },
          id: "21",
          sub: "events",
          type: "event",
        }),
        page: "issue",
        seq: 16,
        socket: 1,
      },
      {
        entry: "finished",
        failed: false,
        page: "issue",
        requestId: 2,
        responseBytes: 700,
        seq: 41,
      },
      {
        entry: "finished",
        failed: false,
        page: "issue",
        requestId: 3,
        responseBytes: 700,
        seq: 42,
      },
      {
        entry: "request",
        method: "GET",
        page: "issue",
        requestHeaders: {},
        requestId: 7,
        seq: 45,
        url: `${ORIGIN}/api/v1/issues/SHAPE-1`,
      },
    ];
    const state = stepWindow(
      stepWindow(stepWindow(windowAt("class-seen"), { input: "receivers", pages: [] }), {
        flushSteps: 1,
        input: "flushed",
        seq: 40,
      }),
      { input: "judged" }
    );
    expect(state.phase).toBe("judged");
    const account = accountSpan(log, "issue", state.openedSeq ?? 0, state.flushedSeq ?? 0, ORIGIN);
    expect(account.reads).toEqual([
      {
        bytes: 1400,
        key: "GET /api/v1/issues/SHAPE-1/comments?limit=50&order=asc",
        kind: "dispatch",
        pathWithQuery: "/api/v1/issues/SHAPE-1/comments?order=asc&limit=50",
        requestHeaders: { "dispatch-trees": "1" },
        requests: 2,
      },
    ]);
    expect(account.framesReceived).toBe(1);
    expect(account.events.map((item) => item.eventId)).toEqual(["21"]);
  });

  test("byte accounting retains known sizes, a failed request's reported size included, and counts missing metadata as UNKNOWN beside the known request count", () => {
    const log: TabLogEntry[] = [0, 1, 2, 3, 4, 5].map(
      (requestId): TabLogEntry => ({
        entry: "request",
        method: "GET",
        page: "issue",
        requestHeaders: {},
        requestId,
        seq: requestId,
        url: `${ORIGIN}/api/v1/issues/SHAPE-1`,
      })
    );
    const finished = (requestId: number, responseBytes: number | null, failed = false) => {
      const seq = log.length;
      log.push({ entry: "finished", failed, page: "issue", requestId, responseBytes, seq });
    };
    finished(0, 100);
    finished(1, null);
    finished(2, 200);
    // A failed request's size is what `request.sizes()` reported for it, never 0 by its failure.
    finished(3, 40, true);
    finished(4, null, true);
    // The original request belongs to this span even though its metadata arrived after the end.
    // Unreadable metadata, of a failed request or any other, and a request with no recorded end
    // leave their bytes UNKNOWN.
    expect(accountSpan(log, "issue", 0, 6, ORIGIN).reads).toEqual([
      {
        bytes: 340,
        key: "GET /api/v1/issues/SHAPE-1",
        kind: "dispatch",
        pathWithQuery: "/api/v1/issues/SHAPE-1",
        requestHeaders: {},
        requests: 6,
        unknownSizes: 3,
      },
    ]);
  });

  test("any | a tab receives the frame of an event other than the class event and the marker → UNKNOWN on that page", () => {
    const state = windowAt("class-seen");
    expect(
      stepWindow(state, { event: MARKER, input: "tab-frame", page: "issue" }).unknowns
    ).toEqual([]);
    const stray = stepWindow(state, {
      event: event("24", "issue.updated", "SHAPE-2", "SHAPE"),
      input: "tab-frame",
      page: "board",
    });
    expect(stray.unknowns).toEqual([
      {
        page: "board",
        scope: "class",
        why: "the window holds a second event: event 24 (issue.updated on SHAPE-2)",
      },
    ]);
    // A marker written on A, not on project M, is such an event (step (4) of c-measure-runs).
    const onA = stepWindow(state, {
      event: event(MARKER.eventId, MARKER.eventType, "SHAPE-1", "SHAPE"),
      input: "tab-frame",
      page: "issue",
    });
    expect(onA.unknowns.map((item) => item.why)).toEqual([
      "the window holds a second event: event 22 (handoff.recorded on SHAPE-1)",
    ]);
  });

  test("before the first window | the calibration: a marker that moves only event_head passes; one that changes the login is UNKNOWN", () => {
    let calibration = stepWindow(settledWindow(null, "MARK"), { input: "open", seq: 1 });
    calibration = stepWindow(calibration, { call: "marker alone", input: "write-returned" });
    calibration = stepWindow(calibration, { eventId: MARKER.eventId, input: "marker-written" });
    calibration = stepWindow(calibration, { between: [], input: "observer-saw-marker" });
    calibration = stepWindow(calibration, { event: MARKER, input: "tab-frame", page: "issue" });
    calibration = stepWindow(calibration, { flushSteps: 1, input: "flushed", seq: 9 });
    expect(calibration.unknowns).toEqual([]);
    const pair = (name: string): { first: TabAnswer; second: TabAnswer } =>
      JSON.parse(readFileSync(new URL(`answers/${name}`, fixtures), "utf8"));
    const moved = pair("whoami-across-a-comment.equal.json");
    const logins = pair("whoami-two-logins.unequal.json");
    const changed = [
      { moved, name: "event_head only" },
      { moved: logins, name: "another login" },
    ]
      .filter(({ moved: answers }) => answersDiffer("/auth/whoami", answers.first, answers.second))
      .map(() => ({ key: "GET /auth/whoami", page: "issue" as const }));
    expect(calibrationUnknowns([], changed)).toEqual([
      { page: "issue", scope: "run", why: "the marker is not silent: it changed GET /auth/whoami" },
    ]);
    const requested = accountSpan(
      [
        {
          entry: "request",
          method: "GET",
          page: "inbox",
          requestHeaders: {},
          requestId: 1,
          seq: 3,
          url: `${ORIGIN}/api/v1/inbox`,
        },
      ],
      "inbox",
      1,
      9,
      ORIGIN
    );
    expect(calibrationUnknowns([requested], [])).toEqual([
      {
        page: "inbox",
        scope: "run",
        why: "the marker is not silent: the page requested GET /api/v1/inbox",
      },
    ]);
  });

  test("after the load | each shown read twice with no write: a field not on the volatile list is UNKNOWN for the run", () => {
    const twice = JSON.parse(
      readFileSync(new URL("answers/agents-twice.equal.json", fixtures), "utf8")
    );
    expect(
      doubleRead("GET /api/v1/agents", "/api/v1/agents", twice.first, twice.second).unlisted
    ).toEqual([]);
    const moved = {
      ...twice.second,
      body: [{ ...twice.second.body[0], title: "Renamed" }, ...twice.second.body.slice(1)],
    };
    expect(doubleRead("GET /api/v1/agents", "/api/v1/agents", twice.first, moved).unlisted).toEqual(
      ["[].title"]
    );
  });
});

describe("the clock rule", () => {
  const timer = (page: TabWorkPage, key: string, period: number, last: number): TimerRead => ({
    dueFrom: last + period,
    dueTo: last + period,
    key,
    maxSteps: period,
    minSteps: period,
    page,
  });
  const ROSTER = "GET /api/v1/agents";
  const CREDENTIALS = "GET /api/v1/credential-requests?approver=me";

  test("the bounds the rule rests on: a window's span is shorter than the app's 15 s polls, and a step stays inside the silence bound", () => {
    expect(gridTime({ originMs: 1_000 }, 3)).toBe(1_000 + 3 * SETTLE_MS);
    expect(WINDOW_GUARD_STEPS).toBeLessThan(Math.ceil(AGENT_REGISTRY_POLL_MS / SETTLE_MS));
    expect(WINDOW_GUARD_STEPS).toBeLessThan(Math.ceil(CREDENTIAL_POLL_INTERVAL_MS / SETTLE_MS));
    expect(STEP_LIMIT_STEPS * SETTLE_MS + SILENCE_MARGIN_MS).toBeLessThanOrEqual(
      LIVE_SOCKET_SILENT_MS
    );
    expect(STEP_LIMIT_STEPS).toBeGreaterThan(WINDOW_GUARD_STEPS);
    expect(QUIET_STEPS * SETTLE_MS).toBeGreaterThanOrEqual(5 * 60_000);
  });

  test("the quiet step learns each tab's timer reads by their spacing, and names a read it saw once", () => {
    const quiet = [
      { index: 3, key: ROSTER, page: "agents" as const },
      { index: 17, key: ROSTER, page: "agents" as const },
      { index: 31, key: ROSTER, page: "agents" as const },
      { index: 9, key: ROSTER, page: "issue" as const },
      { index: 23, key: ROSTER, page: "issue" as const },
      {
        index: 40,
        key: "GET /api/github/rest/repos/acme/widgets/issues/42",
        page: "issue" as const,
      },
    ];
    const learned = learnTimers(quiet, 36);
    expect(learned.timers).toEqual([
      { dueFrom: 45, dueTo: 45, key: ROSTER, maxSteps: 14, minSteps: 14, page: "agents" },
      { dueFrom: 37, dueTo: 37, key: ROSTER, maxSteps: 14, minSteps: 14, page: "issue" },
    ]);
    expect(learned.seenOnce.map((request) => request.index)).toEqual([40]);
    // A next due span that the quiet step's end has passed is put a period on, never in the past.
    expect(
      learnTimers(quiet, 41).timers.map((item) => [item.page, item.dueFrom, item.dueTo])
    ).toEqual([
      ["agents", 45, 45],
      ["issue", 51, 51],
    ]);
  });

  test("a timer due inside the coming window's span is fired first by a jump past it, and the window then opens", () => {
    const timers = [timer("agents", ROSTER, 14, 0), timer("inbox", CREDENTIALS, 14, 2)];
    const clock = { index: 12, lastFrameIndex: { agents: 12, inbox: 12 } };
    expect(nextMove(clock, timers)).toEqual({ move: "jump", toIndex: 16 });
    const after = afterStep(timers, {
      fromIndex: 12,
      jump: true,
      requests: [
        { key: ROSTER, page: "agents" },
        { key: CREDENTIALS, page: "inbox" },
      ],
      toIndex: 16,
    });
    expect(after.map((item) => [item.dueFrom, item.dueTo])).toEqual([
      [30, 30],
      [30, 30],
    ]);
    expect(nextMove({ ...clock, index: 16 }, after)).toEqual({ move: "open" });
  });

  test("a timer due beyond the window's span leaves it to open; one whose period fits inside the span is UNKNOWN for the run", () => {
    const later = timer("agents", ROSTER, 14, 10);
    expect(nextMove({ index: 10, lastFrameIndex: {} }, [later])).toEqual({ move: "open" });
    const fast = timer("issue", "GET /api/v1/fast", WINDOW_GUARD_STEPS, 0);
    expect(nextMove({ index: 1, lastFrameIndex: {} }, [fast])).toEqual({
      move: "refuse",
      timer: fast,
    });
  });

  test("a window's own request of a timer read re-arms it from the window; a span passed with no request puts it a period on", () => {
    const roster = timer("agents", ROSTER, 14, 0);
    const window = afterStep([roster], {
      fromIndex: 6,
      jump: false,
      requests: [{ key: ROSTER, page: "agents" }],
      toIndex: 9,
    });
    expect(window.map((item) => [item.dueFrom, item.dueTo])).toEqual([[20, 23]]);
    // Hidden, the timer ticks and fetches nothing: its due span rolls one period on.
    const hidden = afterStep([roster], { fromIndex: 10, jump: true, requests: [], toIndex: 15 });
    expect(hidden.map((item) => [item.dueFrom, item.dueTo])).toEqual([[28, 28]]);
    // Another tab's request of the same read re-arms nothing of this tab's.
    const other = afterStep([roster], {
      fromIndex: 6,
      jump: false,
      requests: [{ key: ROSTER, page: "issue" }],
      toIndex: 9,
    });
    expect(other).toEqual([{ ...roster, dueFrom: 14, dueTo: 14 }]);
  });

  test("no step passes the live socket's silence bound: a heartbeat first, and a long jump in parts", () => {
    const far = timer("agents", ROSTER, 400, -380);
    // The last frame stands too far back for the window's span: wait for a heartbeat first.
    expect(nextMove({ index: 40, lastFrameIndex: { agents: 40 - STEP_LIMIT_STEPS } }, [])).toEqual({
      move: "heartbeat",
    });
    // Just after a heartbeat, a jump to a timer due past the bound goes as far as the bound.
    expect(
      nextMove({ index: 10, lastFrameIndex: { agents: 10 } }, [
        { ...far, dueFrom: 12, dueTo: 10 + STEP_LIMIT_STEPS + 5 },
      ])
    ).toEqual({
      move: "jump",
      toIndex: 10 + STEP_LIMIT_STEPS,
    });
    expect(nextQuietMove({ index: 5, lastFrameIndex: { issue: 5 } })).toEqual({
      move: "jump",
      toIndex: 6,
    });
    expect(nextQuietMove({ index: 5 + STEP_LIMIT_STEPS, lastFrameIndex: { issue: 5 } })).toEqual({
      move: "heartbeat",
    });
  });

  // The rule run over a model of the app's timers, which TanStack Query re-arms at every update of
  // its query: five tabs, each with a 15 s roster poll and a 15 s credential poll at a phase of its
  // own, and the issue page's 30 s GitHub reads; some windows' events refetch the roster as well.
  // One window opens for each event class, and no timer falls due inside any window's span, nor does any step pass
  // the silence bound. The model's phases come from a fixed seed, so the row reads one run.
  test("over one window per event class of a model of the app's timers, no window holds a timer's request", () => {
    let seed = 7;
    const random = () => {
      seed = (seed * 1_103_515_245 + 12_345) % 2 ** 31;
      return seed / 2 ** 31;
    };
    const pages: TabWorkPage[] = ["issue", "inbox", "board", "agents", "spec"];
    interface ModelTimer {
      readonly page: TabWorkPage;
      readonly key: string;
      readonly periodMs: number;
      dueMs: number;
    }
    const model: ModelTimer[] = pages.flatMap((page) => [
      { dueMs: random() * 15_000, key: ROSTER, page, periodMs: AGENT_REGISTRY_POLL_MS },
      { dueMs: random() * 15_000, key: CREDENTIALS, page, periodMs: CREDENTIAL_POLL_INTERVAL_MS },
    ]);
    model.push({
      dueMs: random() * 30_000,
      key: "GET /api/github/rest/pulls",
      page: "issue",
      periodMs: 30_000,
    });
    const at = (index: number) => index * SETTLE_MS;
    let lastFrame: Record<string, number> = Object.fromEntries(pages.map((page) => [page, 0]));
    const breaks: string[] = [];
    /** A jump to `index`: every timer due by then fires there, once, and re-arms there. */
    const jump = (from: number, index: number): { key: string; page: TabWorkPage }[] => {
      if (index - Math.min(...Object.values(lastFrame)) > STEP_LIMIT_STEPS)
        breaks.push(`a jump to ${index} passes the silence bound`);
      const fired = model.filter((item) => item.dueMs <= at(index));
      for (const item of fired) item.dueMs = at(index) + item.periodMs;
      return fired.filter(() => from < index).map(({ key, page }) => ({ key, page }));
    };
    // The quiet step, in single steps, which the timers are learned from.
    const quiet: { index: number; key: string; page: TabWorkPage }[] = [];
    let index = 0;
    while (index < QUIET_STEPS) {
      const move = nextQuietMove({ index, lastFrameIndex: lastFrame });
      if (move.move === "heartbeat") {
        lastFrame = Object.fromEntries(pages.map((page) => [page, index]));
        continue;
      }
      if (move.move !== "jump") throw new Error(move.move);
      for (const request of jump(index, move.toIndex))
        quiet.push({ ...request, index: move.toIndex });
      index = move.toIndex;
    }
    let { timers } = learnTimers(quiet, index);
    expect(timers).toHaveLength(11);
    for (let window = 0; window < DISPATCH_EVENT_TYPES.length; window += 1) {
      for (let moves = 0; ; moves += 1) {
        if (moves > 20) throw new Error(`window ${window} never opened`);
        const move = nextMove({ index, lastFrameIndex: lastFrame }, timers);
        if (move.move === "open") break;
        if (move.move === "refuse") throw new Error(`refused ${move.timer.key}`);
        if (move.move === "heartbeat") {
          lastFrame = Object.fromEntries(pages.map((page) => [page, index]));
          continue;
        }
        const requests = jump(index, move.toIndex);
        timers = afterStep(timers, {
          fromIndex: index,
          jump: true,
          requests,
          toIndex: move.toIndex,
        });
        index = move.toIndex;
      }
      // The window: its frames reach every tab at the point it opens, its steps run to its end.
      const end = index + WINDOW_GUARD_STEPS;
      lastFrame = Object.fromEntries(pages.map((page) => [page, index]));
      for (const item of model) {
        if (item.dueMs > at(index) && item.dueMs <= at(end))
          breaks.push(`window ${window}: ${item.page} ${item.key}`);
      }
      // Every third window's event refetches the roster on the agents page, which re-arms its poll
      // at the point the request finished, anywhere in the window.
      const requests = window % 3 === 0 ? [{ key: ROSTER, page: "agents" as const }] : [];
      if (requests.length > 0) {
        const roster = model.find((item) => item.page === "agents" && item.key === ROSTER);
        if (roster !== undefined)
          roster.dueMs =
            at(index + 1 + Math.floor(random() * WINDOW_GUARD_STEPS)) + roster.periodMs;
      }
      timers = afterStep(timers, { fromIndex: index, jump: false, requests, toIndex: end });
      for (const item of model) if (item.dueMs <= at(end)) item.dueMs += item.periodMs;
      index = end;
    }
    expect(breaks).toEqual([]);
  });
});

test("the timers a ci run learned place a window in a few jumps", () => {
  const learned: [TabWorkPage, string, number, number][] = [
    ["issue", "GET /api/v1/credential-requests?approver=me", 14, 283],
    ["issue", "GET /api/v1/agents", 14, 284],
    ["inbox", "GET /api/v1/credential-requests?approver=me", 14, 286],
    ["inbox", "GET /api/v1/agents", 14, 286],
    ["board", "GET /api/v1/credential-requests?approver=me", 14, 287],
    ["board", "GET /api/v1/agents", 14, 274],
    ["agents", "GET /api/v1/credential-requests?approver=me", 14, 275],
    ["agents", "GET /api/v1/agents", 14, 275],
    ["spec", "GET /api/v1/credential-requests?approver=me", 14, 277],
    ["spec", "GET /api/v1/agents", 14, 278],
    ["issue", "GET /api/github/rest/repos/acme/widgets/pulls/1", 28, 298],
    ["spec", "GET /api/github/rest/repos/acme/widgets/pulls/1", 28, 278],
  ];
  let timers: TimerRead[] = learned.map(([page, key, period, due]) => ({
    dueFrom: due,
    dueTo: due,
    key,
    maxSteps: period,
    minSteps: period,
    page,
  }));
  let index = 273;
  let jumps = 0;
  for (;;) {
    const move = nextMove({ index, lastFrameIndex: { issue: index } }, timers);
    if (move.move === "open") break;
    if (move.move !== "jump") throw new Error(move.move);
    jumps += 1;
    if (jumps > 4) throw new Error(`no window after ${jumps} jumps`);
    const fired = timers.filter((timer) => timer.dueTo <= move.toIndex);
    timers = afterStep(timers, {
      fromIndex: index,
      jump: true,
      requests: fired.map(({ key, page }) => ({ key, page })),
      toIndex: move.toIndex,
    });
    index = move.toIndex;
  }
  expect(jumps).toBeLessThanOrEqual(2);
  expect(timers.every((timer) => timer.dueFrom > index + WINDOW_GUARD_STEPS)).toBe(true);
});

describe("a tab that is busy, not silent", () => {
  const origin = "http://127.0.0.1:4100";
  const request = (seq: number, method: string, path: string): TabLogEntry => ({
    entry: "request",
    method,
    page: "issue",
    requestHeaders: {},
    requestId: seq,
    seq,
    url: `${origin}${path}`,
  });
  const event = (eventId: string, eventType: string, actorId: string): EventReading => ({
    actorId,
    artifactId: null,
    eventId,
    eventType,
    issueKey: "SHAPE-1",
    payload: {},
    projectKey: "SHAPE",
  });

  test("a marker 61 s late is within the marker wait, so the tab is not called silent", () => {
    // At production-10x the issue page took more than 60 s to receive one window's marker.
    expect(SILENCE_WAITS.marker.ms).toBeGreaterThan(61_000);
  });

  test("a write of a tab that went silent is still a tab's write in its window", () => {
    const log = [request(0, "GET", "/api/v1/issues/SHAPE-1")];
    expect(tabWroteSince(log, [], 0, origin)).toBe(false);
    expect(tabWroteSince(log, [1], 0, origin)).toBe(true);
    // A silent tab's write before the window opened explains nothing in it.
    expect(tabWroteSince(log, [0], 1, origin)).toBe(false);
    expect(
      tabWroteSince([...log, request(1, "PUT", "/api/v1/me/issues/SHAPE-1/state")], [], 1, origin)
    ).toBe(true);
  });

  test("the reader's later write is no second event when a tab wrote, and is one when none did", () => {
    const classEvent = event("40", "user_agent_state.updated", "alice");
    const own = event("41", "user_state.updated", "alice");
    const opened = (between: readonly EventReading[]) => {
      let state = settledWindow("user_agent_state.updated", "M");
      state = stepWindow(state, { input: "open", seq: 0 });
      state = stepWindow(state, { call: "publishTestEvent", input: "write-returned" });
      state = stepWindow(state, { eventId: "42", input: "marker-written" });
      return stepWindow(state, { between, input: "observer-saw-marker" });
    };
    const kept = withoutOwnWrites([classEvent, own], "user_agent_state.updated", "alice", true);
    expect(opened(kept)).toMatchObject({ phase: "class-seen", unknowns: [] });
    const counted = withoutOwnWrites([classEvent, own], "user_agent_state.updated", "alice", false);
    expect(opened(counted).unknowns.map((item) => item.why)).toEqual([
      "the window holds a second event: event 41 (user_state.updated on SHAPE-1)",
    ]);
  });
});

describe("the open of a window over the head read just before it", () => {
  const event = (
    eventId: string,
    eventType: string,
    actorId: string,
    issueKey = "SHAPE-1",
    projectKey = "SHAPE"
  ): EventReading => ({
    actorId,
    artifactId: null,
    eventId,
    eventType,
    issueKey,
    payload: {},
    projectKey,
  });
  const held = [
    event("71", "block.repaired", "hook"),
    event("72", "handoff.recorded", "hook", "MARK-1", "MARK"),
  ];
  // `readMarker` (73) is the issue page's own read-marker write answering 71.
  const readMarker = event("73", "user_state.updated", "alice");

  /** Opens a `child.added` window as the measure does, over the head `head`: the observer holds
   *  `held`, each received before the clock last flushed, and receives each event of `late`,
   *  committed before the open, only while the measure waits for it. `windowOpen` decides each
   *  move: on `wait` the observer receives the next late event, on `flush` the clock flushes what
   *  it holds, and on `ready` the window opens. The observer then receives `beforeOpen`, committed
   *  after the head was read, before the clock step that opens the window, and the window begins
   *  where `observedFromHead` puts it. After that step it receives what is left of `late`, then
   *  `afterOpen`, whose last event is the window's marker. Answers each move and the window once
   *  the observer saw its marker; no tab writes in the window. */
  const openOver = (
    head: bigint,
    late: readonly EventReading[],
    beforeOpen: readonly EventReading[],
    afterOpen: readonly EventReading[]
  ): { moves: WindowOpen[]; state: WindowState } => {
    const events = [...held];
    const owed = [...late];
    let flushedThrough = events.length;
    const moves: WindowOpen[] = [];
    for (;;) {
      const move = windowOpen(head, { events, flushedThrough, startedAfter: 23n });
      moves.push(move);
      if (move.open === "ready") break;
      if (moves.length > 10) throw new Error(`the window never opened: ${JSON.stringify(moves)}`);
      if (move.open === "flush") flushedThrough = events.length;
      else events.push(...owed.splice(0, 1));
    }
    events.push(...beforeOpen);
    const observedFrom = observedFromHead(events, head);
    events.push(...owed, ...afterOpen);
    const markerId = afterOpen.at(-1)?.eventId ?? "";
    let state = settledWindow("child.added", "MARK");
    state = stepWindow(state, { input: "open", seq: 0 });
    state = stepWindow(state, { call: "publishTestEvent", input: "write-returned" });
    state = stepWindow(state, { eventId: markerId, input: "marker-written" });
    const between = eventsBefore({ events }, observedFrom, markerId) ?? [];
    state = stepWindow(state, {
      between: withoutOwnWrites(between, "child.added", "alice", false),
      input: "observer-saw-marker",
    });
    return { moves, state };
  };

  test("an event committed before the open and received late: the window waits for it, flushes for it, opens after it and does not count it", () => {
    const { moves, state } = openOver(
      73n,
      [readMarker],
      [],
      [
        event("74", "child.added", "hook"),
        event("75", "handoff.recorded", "hook", "MARK-1", "MARK"),
      ]
    );
    expect(state).toMatchObject({
      classEvent: { eventId: "74" },
      phase: "class-seen",
      unknowns: [],
    });
    expect(moves).toEqual([
      { eventId: "73", open: "wait" },
      { late: [readMarker], open: "flush" },
      { open: "ready" },
    ]);
  });

  test("an event committed after the open still makes the window UNKNOWN: the open waits for no event above the head", () => {
    const { moves, state } = openOver(
      73n,
      [readMarker],
      [],
      [
        event("74", "comment.created", "bob"),
        event("75", "child.added", "hook"),
        event("76", "handoff.recorded", "hook", "MARK-1", "MARK"),
      ]
    );
    expect(state.unknowns.map((item) => item.why)).toEqual([
      "the window holds a second event: event 74 (comment.created on SHAPE-1)",
    ]);
    expect(moves.map((move) => move.open)).toEqual(["wait", "flush", "ready"]);
  });

  test("an event committed after the head read and received before the open's clock step is in the window: a second event", () => {
    // The issue page's read-marker write, committed after the head was read, reaches the observer
    // before the clock step that opens the window.
    const { moves, state } = openOver(
      72n,
      [],
      [readMarker],
      [
        event("74", "child.added", "hook"),
        event("75", "handoff.recorded", "hook", "MARK-1", "MARK"),
      ]
    );
    expect(state.unknowns.map((item) => item.why)).toEqual([
      "the window holds a second event: event 73 (user_state.updated on SHAPE-1)",
    ]);
    expect(moves).toEqual([{ open: "ready" }]);
  });
});

// A settle of the page clock goes into the log of each tab the measure still reads (`logSettle`),
// and is no work of a tab: it counts in no read, frame, view or write, and `settlesOf` reads it
// back by its span.
describe("a settle in the log", () => {
  test("a settle is written into each page's log at a place of its own, counts in no read, frame, view or write, and is read back by the span it ran in", () => {
    const log: TabLogEntry[] = [
      { entry: "socket-opened", page: "issue", seq: 0, socket: 1, url: "ws://h/ws/live" },
      {
        entry: "frame-sent",
        frameText: '{"type":"subscribe","sub":"e1","view":{"kind":"events"}}',
        page: "issue",
        seq: 1,
        socket: 1,
      },
      {
        entry: "request",
        method: "GET",
        page: "issue",
        requestHeaders: {},
        requestId: 1,
        seq: 2,
        url: `${ORIGIN}/api/v1/issues/SHAPE-1`,
      },
    ];
    const settle: SettleTime = {
      ended: "returned",
      waitedMs: 1_250.5,
      what: "context.clock.runFor for comment.created's settle",
    };
    const flush: SettleTime = {
      ended: "returned",
      waitedMs: 3.25,
      what: "context.clock.runFor for comment.created's flush",
    };
    logSettle(log, ["issue", "inbox"], settle);
    log.push({
      entry: "finished",
      failed: false,
      page: "issue",
      requestId: 1,
      responseBytes: 100,
      seq: log.length,
    });
    logSettle(log, ["issue"], flush);
    expect(log.slice(3).map(({ entry, page, seq }) => [entry, page, seq])).toEqual([
      ["settle", "issue", 3],
      ["settle", "inbox", 4],
      ["finished", "issue", 5],
      ["settle", "issue", 6],
    ]);
    expect(settlesOf(log, "issue", 0, log.length)).toEqual([settle, flush]);
    expect(settlesOf(log, "inbox", 0, log.length)).toEqual([settle]);
    expect(settlesOf(log, "issue", 4, log.length)).toEqual([flush]);
    expect(settlesOf(log, "issue", 0, 3)).toEqual([]);
    // What each tab did reads as though the log held no settle.
    expect(accountSpan(log, "issue", 0, log.length, ORIGIN)).toEqual({
      events: [],
      framesReceived: 0,
      page: "issue",
      reads: [
        {
          bytes: 100,
          key: "GET /api/v1/issues/SHAPE-1",
          kind: "dispatch",
          pathWithQuery: "/api/v1/issues/SHAPE-1",
          requestHeaders: {},
          requests: 1,
        },
      ],
    });
    expect(accountSpan(log, "inbox", 0, log.length, ORIGIN)).toEqual({
      events: [],
      framesReceived: 0,
      page: "inbox",
      reads: [],
    });
    expect(heldCounts(subscriptionsOf(log, "issue"))).toEqual({ agentStreams: 0, views: 1 });
    expect(subscriptionsOf(log, "inbox").size).toBe(0);
    expect(tabWroteSince(log, [], 0, ORIGIN)).toBe(false);
  });
});
