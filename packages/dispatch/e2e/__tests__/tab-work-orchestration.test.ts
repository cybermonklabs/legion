import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { performance } from "node:perf_hooks";

import type { EventType } from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Page, Request } from "@playwright/test";

import type { TabWorkOptions } from "../tab-work/args";
import {
  finalizeTabWorkReport,
  type RecordedTabLoss,
  readId,
  resolveOwnerIssues,
  runClassWindows,
  runSignInStep,
  type SignInOutcome,
  type WindowOutcome,
} from "../tab-work/assembly";
import {
  type BusySettleCause,
  type CrashWhere,
  type GroupUnknown,
  type HiddenTab,
  judgeSettle,
  judgeStop,
  type ListRead,
  type OwnerIssueRead,
  type RendererCrash,
  type RunStop,
  type SettleAtBound,
  type SettleProbe,
  SIGNED_OUT_CLOCK_MS,
  type SignInSteps,
  type StepCompletion,
  TAB_WORK_GROUPS,
  type TaskTimeRead,
  unansweredPages,
  withCrashes,
  withinBound,
} from "../tab-work/bounds";
import { classCall } from "../tab-work/classes";
import { singleRunLines } from "../tab-work/compare";
import { LINE_PREFIX, type TabWorkLine } from "../tab-work/line";
import {
  BusySettleError,
  boundedStep,
  boundedTabCall,
  cleanupCalls,
  completeMeasuredRun,
  HEAD_UNAVAILABLE_PAUSE_MS,
  inOwnResource,
  type LifecycleBounds,
  readEventHead,
  readShownAnswer,
  type SettleCall,
  type TabProbeResult,
} from "../tab-work/orchestration";
import { TAB_WORK_PAGE_NAMES, type TabWorkPage } from "../tab-work/pages";
import { answerDigest, type ShownRead, type TabAnswer } from "../tab-work/reads";
import { requestRecorder } from "../tab-work/recorder";
import { exitOf, readVerdict, type TabWorkVerdict } from "../tab-work/report";
import {
  accountSpan,
  clientFrame,
  heldCounts,
  logSettle,
  type ServerFrameReading,
  type SettleTime,
  serverFrame,
  subscriptionsOf,
  type TabLogEntry,
} from "../tab-work/window";

const directories = temporaryDirectories("tab-work-orchestration");
const origin = "http://dispatch.example";
const classes: readonly EventType[] = [
  "architecture.sync_failed",
  "comment.created",
  "ask.answered",
  "issue.created",
];
const planned: readonly CrashWhere[] = [
  "the load",
  "the quiet step",
  "the calibration",
  ...classes,
  "the hidden step",
];
const options: TabWorkOptions = {
  check: TAB_WORK_GROUPS,
  classes,
  out: null,
  pages: TAB_WORK_PAGE_NAMES,
  shape: "ci",
  web: null,
};
const oom = "V8 javascript OOM (MarkCompactCollector: young object promotion failed).";
const listKey = "GET /api/v1/inbox?limit=50";
const githubPath = "/api/github/rest/repos/acme/widgets/pulls/1";
const commentsPath = "/api/v1/issues/SHAPE-1/comments?limit=50";
const commentsKey = `GET ${commentsPath}`;
const loadSubscribe = JSON.stringify({
  sub: "agent",
  type: "subscribe",
  view: { kind: "agent", session_id: "f550e93f-68e3-405b-bdf1-8eab89bc8637" },
});
/** Why the fixture's `runWindow` refuses the comment.created window, as `placeWindow` words one. */
const refusal = "the timer read issue GET /api/v1/agents falls inside every window";
/** A measured sign-in step, which judges with no breach and no UNKNOWN. */
const SIGNED_IN: SignInSteps = {
  acceptedConfirms: [],
  changes: [
    { change: "the reader signs out", whoamiByTab: [1, 1] },
    { change: "the reader signs in", whoamiByTab: [1, 1] },
    { change: "another reader signs in", whoamiByTab: [1, 0] },
  ],
  settledSignedOutWhoami: [0, 0],
  signedOutClockMs: SIGNED_OUT_CLOCK_MS,
  signedOutStop: null,
};
/** The page-clock time the fixture's ask.answered settle moves every tab to, and a stalled tab's,
 *  which has not moved since the settle's start. */
const SETTLE_TARGET_MS = 1_765_000_001_101;
const STALLED_CLOCK_MS = SETTLE_TARGET_MS - 1_101;
/** Each tab's TaskDuration at the settle's start, and its read, answered 5 s into the run. */
const START_TASK_MS = 41_250;
const START_READ: TaskTimeRead = { answeredAtMs: 5_000, ms: START_TASK_MS, state: "read" };
/** How long after its start read's answer each probe's TaskDuration read answers. */
const READ_WALL_MS = 720_300;
/** A busy tab's task time over the settle: more than half of any wall time a bound of 1 ms waits
 *  in a unit row. */
const BUSY_TASK_MS = 600_000;

/** The ask.answered settle's start reads of each tab of `open`, and its target, as the row reads
 *  them before its clock call. */
function settleCall(open: readonly TabWorkPage[]): SettleCall {
  return {
    starts: new Map(open.map((page): [TabWorkPage, TaskTimeRead] => [page, START_READ])),
    targetMs: SETTLE_TARGET_MS,
    where: "ask.answered",
  };
}

/** An open tab's answered probe at the settle's bound: its page clock at `clockMs`, and its
 *  TaskDuration read `taskMs` of task time past its start read. */
function settleProbe(page: TabWorkPage, clockMs = SETTLE_TARGET_MS, taskMs = 25): SettleProbe {
  return {
    answered: true,
    clockMs,
    clockRead: "read",
    page,
    taskTime: { answeredAtMs: 5_000 + READ_WALL_MS, ms: START_TASK_MS + taskMs, state: "read" },
  };
}

type Failure =
  | "none"
  | "load"
  | "clock"
  | "busy"
  | "captures"
  | "context"
  | "observer"
  | "close-bound"
  | "load-and-close"
  | "crash"
  | "refused"
  | "refused-then-hidden"
  | "deferred-size"
  | "missing-size"
  | "unreadable-size"
  | "crash-unreadable-size"
  | "failed-requests";

/** The failures whose runs see no renderer crash; in every other failure that reaches the first
 *  class window, the Board crashes there. */
const noCrash: readonly Failure[] = ["none", "unreadable-size", "failed-requests"];

/** A request's response size, as Playwright's `request.sizes()` answers it. */
type Sizes = () => Promise<{ readonly responseBodySize: number }>;

/** The size of every read of the fixture but those a row names otherwise. */
const answered: Sizes = async () => ({ responseBodySize: 137 });

/** A size that cannot be read, as Playwright refuses one whose target has closed. */
const unreadable: Sizes = () => Promise.reject(new Error("Target closed"));

interface Finalization {
  readonly ownerLookup?: (held: OwnerIssueRead, signal: AbortSignal) => Promise<TabAnswer>;
  readonly signInStep?: (
    doing: (what: string) => void,
    diagnose: (line: string) => void
  ) => Promise<SignInSteps>;
}

/** The sign-in step of a fixture that supplies none: it measures `SIGNED_IN`. */
const measuredSignIn: NonNullable<Finalization["signInStep"]> = async () => SIGNED_IN;

/** One UNKNOWN by its group and its class. */
type Coverage = readonly [GroupUnknown["group"], GroupUnknown["classType"]];

/** The run's own UNKNOWN of the read `key` of `page`, in a class window or a step, whose response
 *  size could not be read for any of its `requests`: placed, and with no crash as cause. */
function unreadBytes(
  page: TabWorkPage,
  classType: EventType | null,
  span: string,
  key: string,
  requests = 1
): GroupUnknown {
  return {
    classType,
    group: "run",
    page,
    why: `${key}: the response size of ${requests} of its ${requests} requests in ${span} could not be read, so those bytes are UNKNOWN`,
  };
}

/** A page whose request events the fixture fires itself, as `e2e/__tests__/traffic.test.ts`'s
 *  stand-in is: the only part of a page the production recorder touches. */
function eventPage(): { page: Page; emit(event: string, request: Request): void } {
  const handlers = new Map<string, ((request: Request) => void)[]>();
  const page = {
    on: (event: string, handler: (request: Request) => void) => {
      handlers.set(event, [...(handlers.get(event) ?? []), handler]);
    },
  } as unknown as Page;
  return {
    emit: (event, request) => {
      for (const handler of handlers.get(event) ?? []) handler(request);
    },
    page,
  };
}

/** A GET of `url` as the recorder reads it, whose response size `sizes` answers. */
function tabRequest(url: string, sizes: Sizes): Request {
  return {
    headers: () => ({}),
    method: () => "GET",
    sizes,
    url: () => url,
  } as unknown as Request;
}

/** Emits captured state, with an optional failure at a real orchestration boundary. Both the row
 *  and these regressions use the production request recorder, `runClassWindows`, `cleanupCalls`,
 *  completeMeasuredRun and the concrete finalizeTabWorkReport. */
async function runFixture(
  out: string,
  failure: Failure,
  makeRaw = true,
  finalization: Finalization = {}
) {
  if (makeRaw) mkdirSync(join(out, "raw"));
  const log: TabLogEntry[] = [];
  const lost: RecordedTabLoss[] = [];
  const completion = new Map<CrashWhere, StepCompletion>();
  const outcomes: WindowOutcome[] = [];
  const runUnknowns: GroupUnknown[] = [];
  const hiddenTabs: HiddenTab[] = [];
  const listReads: ListRead[] = [];
  const loadFrom = new Map<TabWorkPage, number>();
  const measured = () =>
    TAB_WORK_PAGE_NAMES.filter((page) => !lost.some((item) => item.page === page));
  const called: string[] = [];
  const diagnostics: string[] = [];
  const frames = [serverFrame('{"type":"heartbeat","sub":"observer"}')];
  let observedFrames: readonly ServerFrameReading[] = [];
  let stop: RunStop | null = null;
  let where: CrashWhere = "the load";
  let what = "starting the load";
  let onPage: TabWorkPage | null = null;
  let loadTo = 0;
  let loggedBeforeClose = 0;
  let quietSpan: { from: number; to: number } | null = null;
  let probes = 0;
  const recorder = requestRecorder({
    log,
    origin,
    silent: (page) => lost.some((item) => item.page === page && item.cause === "silent"),
    silentWrites: [],
    stopped: () => stop !== null,
  });
  const tabs = new Map(
    TAB_WORK_PAGE_NAMES.map((page) => {
      const tab = eventPage();
      recorder.record(tab.page, page);
      return [page, tab] as const;
    })
  );
  // In the deferred-size run, the issue tab's read of the first window ends with its size still to
  // come, which answers only after a later window's call fails, and the inbox tab's size cannot be
  // read at all. In the failed-requests run both those reads fail, the issue tab's with a size
  // Playwright reports and the inbox tab's with none.
  const deferredSize = Promise.withResolvers<{ readonly responseBodySize: number }>();
  const sizesOf = new Map<string, Sizes>();
  const failedReads = new Set<string>();
  if (failure === "deferred-size" || failure === "missing-size") {
    sizesOf.set("architecture.sync_failed issue", () => deferredSize.promise);
  }
  if (failure === "failed-requests") {
    sizesOf.set("architecture.sync_failed issue", async () => ({ responseBodySize: 64 }));
    failedReads.add("architecture.sync_failed issue").add("architecture.sync_failed inbox");
  }
  if (
    failure === "deferred-size" ||
    failure === "missing-size" ||
    failure === "crash-unreadable-size" ||
    failure === "failed-requests"
  ) {
    sizesOf.set("architecture.sync_failed inbox", unreadable);
  }
  /** The size of every other read: in the unreadable-size run, none can be read. */
  const everySize = failure === "unreadable-size" ? unreadable : answered;
  let sizePendingAtStop = false;
  /** A read the tab `page` requests and that ends, or fails, with the size `sizes` answers. */
  const observeRead = (page: TabWorkPage, path: string, sizes = everySize, failed = false) => {
    const request = tabRequest(`${origin}${path}`, sizes);
    tabs.get(page)?.emit("request", request);
    tabs.get(page)?.emit(failed ? "requestfailed" : "requestfinished", request);
  };
  const runWindow = async (classType: EventType): Promise<WindowOutcome | string> => {
    where = classType;
    called.push(`window ${classType}`);
    what = `context.clock.runFor for ${classType}'s settle`;
    if (!noCrash.includes(failure) && classType === "architecture.sync_failed") {
      lost.push({ cause: "crash", page: "board", seq: log.length, where, words: oom });
    }
    // The ask.answered settle reaches its bound, and every tab the context still holds open
    // answers its probe. In the clock run each of their page clocks reached the settle's target,
    // so no tab is stalled; in the busy run the issue tab's has not moved, and that tab spent the
    // settle in main-thread tasks.
    if ((failure === "clock" || failure === "busy") && classType === "ask.answered") {
      observeRead("issue", "/api/v1/asks/partial");
      const busy = failure === "busy" ? "issue" : null;
      await boundedTabCall(
        what,
        new Promise<never>(() => undefined),
        1,
        async () => {
          const unanswered = await unansweredPages(
            measured(),
            async () => {
              probes += 1;
              return true;
            },
            1
          );
          return {
            closed: unanswered.length,
            probes: measured().map((page) =>
              page === busy ? settleProbe(page, STALLED_CLOCK_MS, BUSY_TASK_MS) : settleProbe(page)
            ),
          };
        },
        settleCall(measured())
      );
    }
    if (classType === "comment.created") {
      if (failure === "refused" || failure === "refused-then-hidden") return refusal;
      if (failure === "deferred-size" || failure === "missing-size") {
        throw new Error("clock.runFor: Target page, context or browser has been closed");
      }
    }
    const openedSeq = log.length;
    const shownBefore = new Map<TabWorkPage, Map<string, ShownRead>>();
    const before = new Map<string, string>();
    for (const page of measured()) {
      const read: ShownRead = {
        key: listKey,
        pathWithQuery: "/api/v1/inbox?limit=50",
        route: "/api/v1/inbox",
        tabHeaders: {},
      };
      shownBefore.set(page, new Map([[listKey, read]]));
      before.set(readId(read), "the captured answer");
      const at = `${classType} ${page}`;
      observeRead(page, read.pathWithQuery, sizesOf.get(at) ?? everySize, failedReads.has(at));
      listReads.push({ itemsAnswered: 1, key: listKey, page });
      if (
        finalization.ownerLookup !== undefined &&
        page === "issue" &&
        classType === "architecture.sync_failed"
      ) {
        const ask: ShownRead = {
          key: "GET /api/v1/asks/ask-1",
          pathWithQuery: "/api/v1/asks/ask-1",
          route: "/api/v1/asks/{id}",
          tabHeaders: {},
        };
        shownBefore.get(page)?.set(ask.key, ask);
        before.set(readId(ask), "the captured ask answer");
        observeRead(page, ask.pathWithQuery);
      }
    }
    // The window's settle answers in time, and its wait goes into the log of each tab the run
    // still reads, as the row's own settles do.
    await boundedTabCall(
      what,
      Promise.resolve(),
      600_000,
      async () => {
        throw new Error("a settle that answers in time probes no tab");
      },
      settleCall(measured()),
      (wait) => logSettle(log, measured(), wait)
    );
    const flushedSeq = log.length;
    return {
      after: new Map(before),
      before,
      classType,
      extra: [],
      flushedSeq,
      openedSeq,
      shownBefore,
      state: {
        classEvent: {
          artifactId: null,
          eventId: String(outcomes.length + 1),
          eventType: classType,
          issueKey: "SHAPE-1",
          payload: {},
          projectKey: "SHAPE",
        },
        classType,
        flushedSeq,
        markerEventId: "marker",
        markerProject: "MARK",
        openedSeq,
        phase: "judged",
        unknowns: [],
        waitingOn: [],
        writeCall: classCall(classType),
      },
    };
  };
  await completeMeasuredRun({
    at: () => ({ page: onPage, what, where }),
    cleanup: () => {
      const close = (kind: "captures" | "context" | "observer") => ({
        close: async () => {
          called.push(`close ${kind}`);
          // A request a tab starts in the teardown after the stop is no work the run counts.
          if (failure === "deferred-size" && kind === "context") {
            observeRead("issue", "/api/v1/teardown");
          }
          if (failure === kind || (failure === "load-and-close" && kind === "context")) {
            throw new Error(`${kind} close failed`);
          }
          if (failure === "close-bound" && kind === "captures") {
            return new Promise<never>(() => undefined);
          }
        },
        what: `the close of ${kind}`,
      });
      return cleanupCalls(stop !== null, {
        captures: close("captures"),
        context: close("context"),
        observer: close("observer"),
        sizes: {
          close: () => recorder.sizes(),
          what: "the sizes of the requests the tabs ended",
        },
      });
    },
    cleanupMs: 1,
    diagnose: (line) => diagnostics.push(line),
    finalize: async () => {
      const { ownerIssues, ownerUnknowns } = await resolveOwnerIssues(
        { log, lost, origin, outcomes, planned, stop },
        finalization.ownerLookup ??
          (async () => {
            throw new Error("no owner lookup was expected in this fixture");
          }),
        20,
        (line) => diagnostics.push(line)
      );
      let signIn: SignInOutcome | null = null;
      if (stop === null) {
        called.push("sign-in");
        const step = finalization.signInStep ?? measuredSignIn;
        signIn = await runSignInStep(
          (doing) => step(doing, (line) => diagnostics.push(line)),
          (line) => diagnostics.push(line)
        );
      }
      finalizeTabWorkReport(
        {
          completion,
          drewAt: new Map(),
          entryChunks: new Map(),
          hiddenTabs,
          listReads,
          loadFrom,
          loadTo,
          log,
          loggedBeforeClose,
          lost,
          observedFrames,
          options,
          origin,
          out,
          outcomes,
          ownerIssues,
          ownerUnknowns,
          planned,
          quietSpan,
          runMeta: { commit: "captured", dirty: true, web: "head build" },
          runUnknowns,
          signIn,
          stop,
        },
        () => undefined
      );
    },
    measure: async () => {
      for (const [socket, page] of TAB_WORK_PAGE_NAMES.entries()) {
        onPage = page;
        called.push(`load ${page}`);
        loadFrom.set(page, log.length);
        observeRead(page, "/api/v1/issues/SHAPE-1");
        what = `the ${page} page's open-issue-details step`;
        if (failure === "load" || failure === "load-and-close") {
          throw new Error(
            "locator.click: Timeout 600000ms exceeded.\nwaiting for scheduled navigations"
          );
        }
        log.push({
          entry: "socket-opened",
          page,
          seq: log.length,
          socket,
          url: "ws://dispatch.example/ws/live",
        });
        log.push({
          entry: "frame-sent",
          frameText: loadSubscribe,
          page,
          seq: log.length,
          socket,
        });
      }
      loadTo = log.length;
      completion.set("the load", { state: "completed" });
      const quietFrom = log.length;
      for (let poll = 0; poll < 10; poll += 1) observeRead("issue", githubPath);
      quietSpan = { from: quietFrom, to: log.length };
      completion.set("the quiet step", { state: "completed" });
      completion.set("the calibration", { state: "completed" });
      onPage = null;
      await runClassWindows(classes, runWindow, {
        completion,
        outcomes,
        phase: () => undefined,
        runUnknowns,
      });
      where = "the hidden step";
      called.push("hidden");
      if (failure === "refused-then-hidden") {
        onPage = "issue";
        what = "setHidden of the issue tab to hidden";
        throw new Error("page.evaluate: Target page, context or browser has been closed");
      }
      for (const page of measured()) {
        log.push({
          entry: "frame-sent",
          frameText: JSON.stringify({ sub: "agent", type: "unsubscribe" }),
          page,
          seq: log.length,
          socket: TAB_WORK_PAGE_NAMES.indexOf(page),
        });
      }
      const hiddenFrom = log.length;
      const fiveMinutes = log.length;
      const shownFrom = log.length;
      for (const page of measured()) {
        observeRead(page, commentsPath);
        listReads.push({ itemsAnswered: 1, key: commentsKey, page });
      }
      const shownTo = log.length;
      // The sizes of the reads the tabs sent as they were shown answer after the reads end.
      await recorder.sizes();
      for (const page of measured()) {
        const held = heldCounts(subscriptionsOf(log, page, fiveMinutes));
        hiddenTabs.push({
          agentStreamsAtFiveMinutes: held.agentStreams,
          changedWhileHidden: [commentsKey],
          page,
          readsAfterShow: accountSpan(log, page, shownFrom, shownTo, origin).reads.map(
            ({ bytes, key, requests, unknownSizes }) => ({ bytes, key, requests, unknownSizes })
          ),
          requestsWhileHidden: accountSpan(
            log,
            page,
            hiddenFrom,
            fiveMinutes,
            origin
          ).reads.flatMap((read) => Array.from({ length: read.requests }, () => read.key)),
          subscribedAtLoad: log
            .slice(0, loadTo)
            .some(
              (entry) =>
                entry.entry === "frame-sent" &&
                entry.page === page &&
                clientFrame(entry.frameText).type === "subscribe"
            ),
          viewsAtFiveMinutes: held.views,
        });
      }
      completion.set("the hidden step", { state: "completed" });
      await recorder.sizes();
    },
    prepareCleanup: () => {
      observedFrames = frames;
      loggedBeforeClose = log.length;
    },
    stopped: (runStop) => {
      stop = runStop;
      if (completion.get("the load")?.state !== "completed") loadTo = log.length;
      // In the deferred-size run, the later call has failed and only now does the first window's
      // pending size answer.
      sizePendingAtStop = !log.some(
        (entry) => entry.entry === "finished" && entry.responseBytes === 4_096
      );
      if (failure === "deferred-size") deferredSize.resolve({ responseBodySize: 4_096 });
    },
  });
  return {
    called,
    diagnostics,
    probes,
    sizePendingAtStop,
    verdict: readVerdict(readFileSync(join(out, "verdict.json"), "utf8")),
  };
}

/** The lines `out`'s `tab-work.jsonl` holds. */
function linesOf(out: string): TabWorkLine[] {
  return readFileSync(join(out, "tab-work.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line.slice(LINE_PREFIX.length)));
}

describe("reading the event head before a window", () => {
  test("a valid event head returns its exact BigInt", async () => {
    const operations: string[] = [];
    const head = await readEventHead(
      async () => ({ body: { event_head: "9007199254740993" }, status: 200 }),
      1_000,
      100,
      1_000,
      (what) => operations.push(what),
      () => 0
    );
    expect(head).toBe(9_007_199_254_740_993n);
    expect(operations).toEqual(["reading the event head before a window"]);
  });

  test("repeated unavailable heads keep their reason when the final read straddles the deadline", async () => {
    let time = 0;
    const signals: AbortSignal[] = [];
    const head = await readEventHead(
      (signal) => {
        signals.push(signal);
        if (signals.length <= 2) {
          time += 1;
          return Promise.resolve({ body: { code: "EVENT_HEAD_UNAVAILABLE" }, status: 503 });
        }
        signal.addEventListener(
          "abort",
          () => {
            time = 3;
          },
          { once: true }
        );
        return new Promise<never>(() => undefined);
      },
      3,
      1,
      3,
      () => undefined,
      () => time
    );
    expect(head).toBe(
      "the head could not be read before the open: GET /auth/whoami answered 503 EVENT_HEAD_UNAVAILABLE"
    );
    expect(signals.map((signal) => signal.aborted)).toEqual([false, false, true]);
    expect(time).toBe(3);
  });

  test("a first read that never answers is aborted at the remaining deadline and refuses the window", async () => {
    const signals: AbortSignal[] = [];
    const head = await readEventHead(
      (signal) => {
        signals.push(signal);
        return new Promise<never>(() => undefined);
      },
      1,
      1_000,
      1_000,
      () => undefined,
      () => 0
    );
    expect(head).toBe(
      "the head could not be read before the open: GET /auth/whoami had no answer in 0.001 s"
    );
    expect(signals.map((signal) => signal.aborted)).toEqual([true]);
  });

  test("a non-503 refusal keeps its status and code", async () => {
    const head = await readEventHead(
      async () => ({ body: { code: "FORBIDDEN" }, status: 403 }),
      1_000,
      100,
      1_000,
      () => undefined,
      () => 0
    );
    expect(head).toBe(
      "the head could not be read before the open: GET /auth/whoami answered 403 FORBIDDEN"
    );
  });

  test("an expired open refuses the window without starting a read", async () => {
    let reads = 0;
    const head = await readEventHead(
      async () => {
        reads += 1;
        return { body: { event_head: "1" }, status: 200 };
      },
      1_000,
      100,
      1_000,
      () => undefined,
      () => 1_000
    );
    expect(head).toBe(
      "the head could not be read before the open: GET /auth/whoami had no time left in the open's 1 s"
    );
    expect(reads).toBe(0);
  });

  test("a transport failure still propagates", async () => {
    const failure = new Error("head transport failed");
    await expect(
      readEventHead(
        async () => {
          throw failure;
        },
        1_000,
        100,
        1_000,
        () => undefined,
        () => 0
      )
    ).rejects.toBe(failure);
  });
});

// A shown read's answer before and after a window, by which the window's event changed the read or
// not. A server error says nothing of that.
describe("reading a shown read's answer", () => {
  const whoami = "/auth/whoami";
  const signedIn: TabAnswer = { body: { login: "alice" }, status: 200 };
  const forbidden: TabAnswer = { body: { code: "FORBIDDEN" }, status: 403 };
  const unavailable: TabAnswer = { body: { code: "EVENT_HEAD_UNAVAILABLE" }, status: 503 };

  test("a read the server answers 200 before a window and 503 after it is no changed read: the read after it throws, and the window it stops is UNKNOWN", async () => {
    const answers: TabAnswer[] = [
      signedIn,
      { body: { code: "EVENT_HEAD_READ_FAILED" }, status: 503 },
    ];
    const read = async (): Promise<TabAnswer> => {
      const next = answers.shift();
      if (next === undefined) throw new Error("the read was asked more often than it answers");
      return next;
    };
    const what = "the server's answers to the shown reads";
    const digests: string[] = [];
    const stops: RunStop[] = [];
    await completeMeasuredRun({
      at: () => ({ page: null, what, where: "comment.created" }),
      cleanup: () => [],
      cleanupMs: 1,
      diagnose: () => undefined,
      finalize: async () => undefined,
      measure: async () => {
        // Once before the window and once after it, as the row reads each shown read.
        digests.push(answerDigest(whoami, await readShownAnswer(whoami, read, 1_000)));
        digests.push(answerDigest(whoami, await readShownAnswer(whoami, read, 1_000)));
      },
      prepareCleanup: () => undefined,
      stopped: (stop) => {
        stops.push(stop);
      },
    });
    // The answer after the window left no digest, so no compare can name the read changed.
    expect(digests).toHaveLength(1);
    const error = "/auth/whoami: the server read answered 503 EVENT_HEAD_READ_FAILED";
    expect(stops).toEqual([{ error, page: null, what, where: "comment.created" }]);
    const [stop] = stops;
    if (stop === undefined) throw new Error("the run recorded no stop");
    const completion = new Map<CrashWhere, StepCompletion>(
      planned
        .slice(0, planned.indexOf("comment.created"))
        .map((step): [CrashWhere, StepCompletion] => [step, { state: "completed" }])
    );
    const stopped = judgeStop(stop, TAB_WORK_PAGE_NAMES, planned, completion, [], true);
    expect(stopped.breach).toBeNull();
    expect(stopped.unknowns).toContainEqual({
      classType: "comment.created",
      group: "requests",
      page: "issue",
      why: stopped.why,
    });
  });

  test("a 503 EVENT_HEAD_UNAVAILABLE is asked again within the read's deadline, after the app's own wait, and the answer after it is the read's, a refusal below 500 as much as a 200", async () => {
    for (const after of [signedIn, forbidden]) {
      const answers = [unavailable, unavailable, after];
      const signals: AbortSignal[] = [];
      const pauses: number[] = [];
      const answer = await readShownAnswer(
        whoami,
        async (signal) => {
          signals.push(signal);
          return answers.shift() ?? after;
        },
        1_000,
        () => 0,
        async (ms) => {
          pauses.push(ms);
        }
      );
      expect(answer).toEqual(after);
      expect(signals).toHaveLength(3);
      expect(pauses).toEqual([HEAD_UNAVAILABLE_PAUSE_MS, HEAD_UNAVAILABLE_PAUSE_MS]);
    }
  });

  test("a 503 EVENT_HEAD_UNAVAILABLE that lasts to the read's deadline throws, naming it, and no wait between its reads outlasts the time left", async () => {
    let time = 0;
    const pauses: number[] = [];
    await expect(
      readShownAnswer(
        whoami,
        async () => {
          time += 1;
          return unavailable;
        },
        3,
        () => time,
        async (ms) => {
          pauses.push(ms);
        }
      )
    ).rejects.toThrow("/auth/whoami: the server read answered 503 EVENT_HEAD_UNAVAILABLE");
    expect(time).toBe(3);
    expect(pauses).toEqual([2, 1]);
  });
});

// The wall time a settle waited, which `boundedTabCall` hands its `waited` for every settle and
// not only for one that reaches its bound, read on the clock and from the start its bound reads.
describe("the wall time a settle waited", () => {
  test("a settle that answers in time records that it returned and the wall time from the start of its wait to its answer, and probes no tab", async () => {
    const what = "context.clock.runFor for comment.created's settle";
    const call = Promise.withResolvers<string>();
    const probed: (Omit<SettleAtBound, "probes"> | undefined)[] = [];
    const waits: SettleTime[] = [];
    const before = performance.now();
    const waiting = boundedTabCall(
      what,
      call.promise,
      600_000,
      async (_, atBound) => {
        probed.push(atBound);
        return { closed: 0, probes: [] };
      },
      settleCall(TAB_WORK_PAGE_NAMES),
      (wait) => {
        waits.push(wait);
      }
    );
    // The call's wait started before `boundedTabCall` handed back its promise, and nothing has
    // answered it yet.
    const startedBy = performance.now();
    expect(waits).toEqual([]);
    const answeredFrom = performance.now();
    call.resolve("moved");
    expect(await waiting).toBe("moved");
    const after = performance.now();
    expect(probed).toEqual([]);
    expect(waits).toEqual([{ ended: "returned", waitedMs: expect.any(Number), what }]);
    const waitedMs = waits[0]?.waitedMs ?? Number.NaN;
    // At least from the latest the wait can have started to the earliest the call can have
    // answered, and at most the span in which the caller saw the whole wait.
    expect(waitedMs).toBeGreaterThanOrEqual(answeredFrom - startedBy);
    expect(waitedMs).toBeLessThanOrEqual(after - before);
  });
});

// `boundedTabCall` at a settle's bound. Where every tab the context holds open answered its probe,
// the probe's readings alone decide the stop, whatever the call does during the probe; a call that
// is no settle and answers during the probe goes on. A tab that answered no probe is lost first,
// and the call is waited on again, and no later bound of that call is a busy settle.
describe("a call at its bound, and a settle's probe readings", () => {
  const what = "context.clock.runFor for ask.answered's settle";
  /** Every step before the ask.answered window, each measured to its end. */
  const completion = new Map<CrashWhere, StepCompletion>(
    planned
      .slice(0, planned.indexOf("ask.answered"))
      .map((step): [CrashWhere, StepCompletion] => [step, { state: "completed" }])
  );
  /** The probe of each tab after the issue tab, each answered at the settle's target. */
  const settled = TAB_WORK_PAGE_NAMES.slice(1).map((page) => settleProbe(page));

  /** What a call came to: its value, or what it threw. */
  interface CallOutcome {
    error?: unknown;
    value?: string;
  }

  /** Runs `boundedTabCall` on `call` at a bound of 1 ms inside `completeMeasuredRun`, as the row
   *  runs its measured calls, each bound's probe answering what `probe` gives. Answers what the
   *  call came to, what each probe was handed, each stop the run recorded, and each wait the
   *  call's `waited` heard. */
  async function measuredCall(
    call: Promise<string>,
    probe: () => TabProbeResult,
    settle?: SettleCall
  ) {
    const handed: (Omit<SettleAtBound, "probes"> | undefined)[] = [];
    const outcome: CallOutcome = {};
    const stops: RunStop[] = [];
    const waits: SettleTime[] = [];
    await completeMeasuredRun({
      at: () => ({ page: null, what, where: "ask.answered" }),
      cleanup: () => [],
      cleanupMs: 1,
      diagnose: () => undefined,
      finalize: async () => undefined,
      measure: async () => {
        try {
          outcome.value = await boundedTabCall(
            what,
            call,
            1,
            async (_, atBound) => {
              handed.push(atBound);
              return probe();
            },
            settle,
            (wait) => {
              waits.push(wait);
            }
          );
        } catch (error) {
          outcome.error = error;
          throw error;
        }
      },
      prepareCleanup: () => undefined,
      stopped: (stop) => {
        stops.push(stop);
      },
    });
    return { handed, outcome, stops, waits };
  }

  /** `measuredCall` on a call that answers `"moved"` while its tabs are probed, the probe
   *  answering `probed`. */
  function probedCall(probed: TabProbeResult, settle?: SettleCall) {
    const call = Promise.withResolvers<string>();
    return measuredCall(
      call.promise,
      () => {
        // The call answers while the probe reads the tabs, as a clock call that ends inside the
        // probe window does.
        call.resolve("moved");
        return probed;
      },
      settle
    );
  }

  /** The verdict of a run that `stop` stopped in the ask.answered window, every step before it
   *  measured and no tab lost. */
  function stopVerdict(stop: RunStop): TabWorkVerdict {
    const stopped = judgeStop(stop, TAB_WORK_PAGE_NAMES, planned, completion, [], true);
    const groups = withCrashes([], [stopped]);
    return {
      breaches: groups.flatMap((item) => item.breaches),
      broadRules: [],
      checked: TAB_WORK_GROUPS,
      leftOut: [],
      lines: [],
      shape: "ci",
      summary: [],
      unknowns: [
        ...stopped.unknowns.filter((item) => item.group === "run"),
        ...groups.flatMap((item) => item.unknowns),
      ],
      verdictVersion: 1,
    };
  }

  test("a busy settle whose call answers during the probe is still the stop: the call rejects with the busy settle, and its stop's verdict exits 1", async () => {
    const settle = settleCall(TAB_WORK_PAGE_NAMES);
    const probes = [settleProbe("issue", STALLED_CLOCK_MS, BUSY_TASK_MS), ...settled];
    const { handed, outcome, stops } = await probedCall({ closed: 0, probes }, settle);
    expect(outcome.value).toBeUndefined();
    const { error } = outcome;
    if (!(error instanceof BusySettleError)) throw new Error(`no busy settle: ${String(error)}`);
    // The judgment takes the wall time the probe was handed.
    expect(handed).toEqual([{ ...settle, boundMs: 1, waitedMs: expect.any(Number), what }]);
    const waitedMs = handed[0]?.waitedMs;
    if (waitedMs === undefined) throw new Error("the probe was handed no settle");
    expect(waitedMs).toBeGreaterThan(0);
    expect(error.busy).toEqual({
      boundMs: 1,
      pages: ["issue"],
      probes,
      stalled: [
        {
          clockMs: STALLED_CLOCK_MS,
          page: "issue",
          readWallMs: READ_WALL_MS,
          taskMs: BUSY_TASK_MS,
        },
      ],
      targetMs: SETTLE_TARGET_MS,
      waitedMs,
      what,
      where: "ask.answered",
    });
    expect(error.message).toStartWith("busy settle: ");
    expect(stops).toEqual([
      { busy: error.busy, error: error.message, page: null, what, where: "ask.answered" },
    ]);
    const [stop] = stops;
    if (stop === undefined) throw new Error("the run recorded no stop");
    const verdict = stopVerdict(stop);
    expect(verdict.breaches).toEqual([
      expect.objectContaining({ busy: error.busy, classType: "ask.answered", page: "issue" }),
    ]);
    expect(exitOf(verdict)).toBe(1);
  });

  test("a settle that is no busy settle, its stalled tab below half, whose call answers during the probe still rejects with the readings, and its stop's verdict exits 2", async () => {
    const settle = settleCall(TAB_WORK_PAGE_NAMES);
    const probes = [settleProbe("issue", STALLED_CLOCK_MS, 0), ...settled];
    const { outcome, stops } = await probedCall({ closed: 0, probes }, settle);
    expect(outcome.value).toBeUndefined();
    expect(outcome.error).toBeInstanceOf(Error);
    expect(outcome.error).not.toBeInstanceOf(BusySettleError);
    const message = outcome.error instanceof Error ? outcome.error.message : "";
    expect(message).toStartWith(
      `${what}: no answer in 0.001 s, and every tab the context holds open answered a probe in 120 s; not a busy settle: a stalled tab's task time is below half the wall time waited; `
    );
    expect(message).toContain(
      `issue: stalled, page-clock ${STALLED_CLOCK_MS} ms < target ${SETTLE_TARGET_MS} ms, task time 0 ms, read-to-read wall time ${READ_WALL_MS} ms`
    );
    expect(stops).toEqual([{ error: message, page: null, what, where: "ask.answered" }]);
    const [stop] = stops;
    if (stop === undefined) throw new Error("the run recorded no stop");
    const verdict = stopVerdict(stop);
    expect(verdict.breaches).toEqual([]);
    expect(verdict.unknowns.filter((item) => item.busyOf !== undefined)).toEqual([]);
    expect(exitOf(verdict)).toBe(2);
  });

  test("a call with no settle that answers during the probe goes on with its value", async () => {
    const { handed, outcome, stops } = await probedCall({ closed: 0, probes: [] });
    expect(outcome).toEqual({ value: "moved" });
    expect(handed).toEqual([undefined]);
    expect(stops).toEqual([]);
  });

  test("at a settle's bound, a tab that answers no probe is lost and no busy settle is named, though every other reading is busy: the call, freed by that tab's close, goes on with its value", async () => {
    const settle = settleCall(TAB_WORK_PAGE_NAMES);
    const hung: SettleProbe = {
      answered: false,
      clockMs: null,
      clockRead: "unanswered",
      page: "agents",
      taskTime: { state: "unanswered" },
    };
    const probes = [
      settleProbe("issue", STALLED_CLOCK_MS, BUSY_TASK_MS),
      settleProbe("inbox"),
      settleProbe("board"),
      hung,
      settleProbe("spec"),
    ];
    // The probe loses the agents tab and closes it, which ends the call's wait on that tab.
    const { handed, outcome, stops } = await probedCall({ closed: 1, probes }, settle);
    expect(outcome).toEqual({ value: "moved" });
    expect(handed).toEqual([{ ...settle, boundMs: 1, waitedMs: expect.any(Number), what }]);
    expect(stops).toEqual([]);
    // The readings that tab's loss names are no busy settle.
    const [atBound] = handed;
    if (atBound === undefined) throw new Error("the probe was handed no settle");
    expect(judgeSettle({ ...atBound, probes }).why).toStartWith(
      "not a busy settle: a tab did not answer the probe; "
    );
  });

  test("once a settle's probe has closed a tab that did not answer it, a later bound of that call is no busy settle, though the open tabs' readings there are one: the call, never answering, rejects with the plain error and those readings, and its stop's verdict exits 2", async () => {
    const settle = settleCall(TAB_WORK_PAGE_NAMES);
    const hung: SettleProbe = {
      answered: false,
      clockMs: null,
      clockRead: "unanswered",
      page: "agents",
      taskTime: { state: "unanswered" },
    };
    const open = TAB_WORK_PAGE_NAMES.filter((page) => page !== "agents");
    // At the later bound the issue tab is stalled and spent more than half the wait in its own
    // tasks, and every other open tab is at the target: those readings alone are a busy settle.
    const busy = open.map((page) =>
      page === "issue" ? settleProbe(page, STALLED_CLOCK_MS, BUSY_TASK_MS) : settleProbe(page)
    );
    const bounds: TabProbeResult[] = [
      { closed: 1, probes: [...open.map((page) => settleProbe(page)), hung] },
      { closed: 0, probes: busy },
    ];
    const { handed, outcome, stops } = await measuredCall(
      new Promise<string>(() => undefined),
      () => {
        const next = bounds.shift();
        if (next === undefined) throw new Error("a third bound probed the tabs");
        return next;
      },
      settle
    );
    expect(handed).toEqual([
      { ...settle, boundMs: 1, waitedMs: expect.any(Number), what },
      { ...settle, boundMs: 1, waitedMs: expect.any(Number), what },
    ]);
    const [, later] = handed;
    if (later === undefined) throw new Error("the later bound's probe was handed no settle");
    expect(judgeSettle({ ...later, probes: busy }).busy).toBe(true);
    expect(outcome.value).toBeUndefined();
    expect(outcome.error).toBeInstanceOf(Error);
    expect(outcome.error).not.toBeInstanceOf(BusySettleError);
    const message = outcome.error instanceof Error ? outcome.error.message : "";
    const { readings } = judgeSettle({ ...later, probes: busy });
    expect(message).toBe(
      `${what}: no answer in 0.001 s, and every tab the context holds open answered a probe in 120 s; not a busy settle: a tab did not answer the probe at an earlier bound; ${readings}`
    );
    // The readings name the bound, each open tab's probe, and the stalled tab against its target.
    expect(message).toContain("wall-time bound 1 ms");
    expect(message).toContain(
      `issue: stalled, page-clock ${STALLED_CLOCK_MS} ms < target ${SETTLE_TARGET_MS} ms, task time`
    );
    expect(stops).toEqual([{ error: message, page: null, what, where: "ask.answered" }]);
    const [stop] = stops;
    if (stop === undefined) throw new Error("the run recorded no stop");
    const verdict = stopVerdict(stop);
    expect(verdict.breaches).toEqual([]);
    expect(verdict.unknowns.filter((item) => item.busyOf !== undefined)).toEqual([]);
    expect(exitOf(verdict)).toBe(2);
  });

  test("a settle at its bound records the wait its bound measured: a busy settle the wall time its breach names, and one that goes on once a hung tab is lost the time to its answer, past that bound", async () => {
    const settle = settleCall(TAB_WORK_PAGE_NAMES);
    const busy = await probedCall(
      { closed: 0, probes: [settleProbe("issue", STALLED_CLOCK_MS, BUSY_TASK_MS), ...settled] },
      settle
    );
    const { error } = busy.outcome;
    if (!(error instanceof BusySettleError)) throw new Error(`no busy settle: ${String(error)}`);
    // The call answered during the probe, and the bound still decided: the wait ended there.
    expect(busy.waits).toEqual([{ ended: "unanswered", waitedMs: error.busy.waitedMs, what }]);

    const hung: SettleProbe = {
      answered: false,
      clockMs: null,
      clockRead: "unanswered",
      page: "agents",
      taskTime: { state: "unanswered" },
    };
    const open = TAB_WORK_PAGE_NAMES.filter((page) => page !== "agents");
    const goesOn = await probedCall(
      { closed: 1, probes: [...open.map((page) => settleProbe(page)), hung] },
      settle
    );
    expect(goesOn.outcome).toEqual({ value: "moved" });
    expect(goesOn.stops).toEqual([]);
    const boundWaitedMs = goesOn.handed[0]?.waitedMs;
    if (boundWaitedMs === undefined) throw new Error("the probe was handed no settle");
    expect(goesOn.waits).toEqual([{ ended: "returned", waitedMs: expect.any(Number), what }]);
    expect(goesOn.waits[0]?.waitedMs).toBeGreaterThanOrEqual(boundWaitedMs);
  });
});

describe("the measured row and its concrete report finalizer", () => {
  test("a load failure writes partial raw data and UNKNOWN coverage without starting later pages", async () => {
    const out = directories();
    const { called, diagnostics, probes, verdict } = await runFixture(out, "load");
    // A run that stopped closes the tabs' context before their captures, as the row does.
    expect(called).toEqual(["load issue", "close context", "close captures", "close observer"]);
    expect(probes).toBe(0);
    expect(verdict.breaches).toEqual([]);
    expect(verdict.lines).toHaveLength(TAB_WORK_PAGE_NAMES.length);
    const lines = linesOf(out);
    expect(lines[0]?.load).toMatchObject({ bytes: 137, requests: 1 });
    expect(
      lines.every(
        (line) => line.classes.length === 0 && line.hidden === null && line.polls === null
      )
    ).toBe(true);
    const raw: TabLogEntry[] = JSON.parse(readFileSync(join(out, "raw", "issue.json"), "utf8"));
    expect(raw).toEqual([
      expect.objectContaining({
        entry: "request",
        page: "issue",
        url: `${origin}/api/v1/issues/SHAPE-1`,
      }),
      expect.objectContaining({ entry: "finished", responseBytes: 137 }),
    ]);
    for (const page of TAB_WORK_PAGE_NAMES) {
      const unknowns = verdict.unknowns.filter((item) => item.page === page);
      expect(unknowns.map((item): Coverage => [item.group, item.classType])).toEqual([
        ...classes.map((classType): Coverage => ["requests", classType]),
        ["hidden", null],
        ["polls", null],
        ["lists", null],
        ["live", null],
        ["sockets", null],
      ]);
      expect(unknowns.every((item) => item.crashOf === undefined)).toBe(true);
      expect(
        unknowns.every((item) => item.why.includes("the operation was on the issue page"))
      ).toBe(true);
      if (page !== "issue") {
        expect(JSON.parse(readFileSync(join(out, "raw", `${page}.json`), "utf8"))).toEqual([]);
      }
    }
    expect(JSON.parse(readFileSync(join(out, "raw", "observer.json"), "utf8"))).toEqual([
      expect.objectContaining({ type: "heartbeat" }),
    ]);
    expect(verdict.unknowns.some((item) => item.group === "sign-in")).toBe(true);
    expect(verdict.unknowns.filter((item) => item.group === "run")).toHaveLength(1);
    expect(diagnostics[0]).toContain("waiting for scheduled navigations");
    expect(diagnostics[0]).toContain("at ");
    expect(exitOf(verdict)).toBe(2);
  });

  test("a clock failure at the settle's bound, every tab answering and none stalled, is no busy settle: it exits 2, and retains completed windows and partial raw work, separate from the earlier Board crash", async () => {
    const out = directories();
    const { called, diagnostics, probes, verdict } = await runFixture(out, "clock");
    expect(called).toEqual([
      ...TAB_WORK_PAGE_NAMES.map((page) => `load ${page}`),
      "window architecture.sync_failed",
      "window comment.created",
      "window ask.answered",
      "close context",
      "close captures",
      "close observer",
    ]);
    expect(probes).toBe(TAB_WORK_PAGE_NAMES.length - 1);
    expect(verdict.breaches.filter((item) => item.crash !== undefined)).toEqual([
      expect.objectContaining({
        classType: "architecture.sync_failed",
        crash: { page: "board", where: "architecture.sync_failed" },
        page: "board",
        why: `the renderer crashed at architecture.sync_failed: ${oom}`,
      }),
    ]);
    expect(
      verdict.breaches.filter((item) => item.page === "issue").map((item) => item.classType)
    ).toEqual(["architecture.sync_failed", "comment.created"]);
    const lines = linesOf(out);
    expect(lines[0]?.classes.map((item) => item.classType)).toEqual([
      "architecture.sync_failed",
      "comment.created",
    ]);
    expect(
      lines[0]?.classes.map((item) => item.reads.map((read) => [read.requests, read.bytes]))
    ).toEqual([[[1, 137]], [[1, 137]]]);
    expect(lines[0]?.polls).toEqual({
      reads: [{ bytes: 1_370, key: `GET ${githubPath}`, kind: "github", requests: 10 }],
    });
    const raw: TabLogEntry[] = JSON.parse(readFileSync(join(out, "raw", "issue.json"), "utf8"));
    expect(raw.some((entry) => entry.entry === "request" && entry.url.endsWith("/partial"))).toBe(
      true
    );
    for (const page of TAB_WORK_PAGE_NAMES) {
      const unknowns = verdict.unknowns.filter((item) => item.page === page);
      if (page === "board") {
        expect(
          unknowns.filter((item) => item.group === "requests").map((item) => item.classType)
        ).toEqual([...classes]);
        expect(
          unknowns.every(
            (item) =>
              item.crashOf?.page === "board" && item.crashOf.where === "architecture.sync_failed"
          )
        ).toBe(true);
      } else {
        expect(unknowns.map((item) => [item.group, item.classType])).toEqual([
          ["requests", "ask.answered"],
          ["requests", "issue.created"],
          ["hidden", null],
          ["lists", null],
          ["live", null],
          ["sockets", null],
        ]);
        expect(unknowns.every((item) => item.crashOf === undefined)).toBe(true);
        expect(unknowns.every((item) => item.why.includes("no page is attributed"))).toBe(true);
      }
    }
    expect(verdict.unknowns.filter((item) => item.group === "run")).toEqual([
      expect.objectContaining({
        page: null,
        why: expect.stringContaining("context.clock.runFor for ask.answered's settle"),
      }),
    ]);
    // The settle reached its bound with every tab the context still holds open answering at the
    // settle's target page-clock time, the crashed Board unprobed: no tab is stalled, so it is no
    // busy settle, and its stop is an UNKNOWN that names the readings.
    const [stopped] = verdict.unknowns.filter((item) => item.group === "run");
    expect(stopped?.why).toContain("not a busy settle: no tab is stalled; ");
    expect(stopped?.why).toContain("wall-time bound 1 ms");
    for (const page of TAB_WORK_PAGE_NAMES.filter((name) => name !== "board")) {
      expect(stopped?.why).toContain(`${page}: probe answered, page-clock ${SETTLE_TARGET_MS} ms`);
    }
    expect(stopped?.why).not.toContain("board: probe");
    expect(verdict.breaches.filter((item) => item.busy !== undefined)).toEqual([]);
    expect(verdict.unknowns.filter((item) => item.busyOf !== undefined)).toEqual([]);
    expect(diagnostics[0]).toContain("every tab the context holds open answered a probe in 120 s");
    expect(exitOf(verdict)).toBe(2);
  });

  test("a busy settle after the Board's crash exits 1 through the row's report and verdict file, naming both breaches, and the crashed tab is no tab that left the probe unanswered", async () => {
    const out = directories();
    const { called, probes, verdict } = await runFixture(out, "busy");
    expect(called).toEqual([
      ...TAB_WORK_PAGE_NAMES.map((page) => `load ${page}`),
      "window architecture.sync_failed",
      "window comment.created",
      "window ask.answered",
      "close context",
      "close captures",
      "close observer",
    ]);
    // Only the four tabs the context still holds open are probed: the crash closed the Board's.
    expect(probes).toBe(TAB_WORK_PAGE_NAMES.length - 1);
    const crashed: RendererCrash = { page: "board", where: "architecture.sync_failed" };
    const named = verdict.breaches.filter(
      (item) => item.crash !== undefined || item.busy !== undefined
    );
    expect(named.map((item) => [item.page, item.crash, item.busy?.pages])).toEqual([
      ["board", crashed, undefined],
      ["issue", undefined, ["issue"]],
    ]);
    const busy = named.find((item) => item.busy !== undefined);
    expect(busy).toMatchObject({ classType: "ask.answered", group: "requests", page: "issue" });
    expect(busy?.why).toStartWith("busy settle: ");
    expect(busy?.busy).toMatchObject({
      boundMs: 1,
      targetMs: SETTLE_TARGET_MS,
      what: "context.clock.runFor for ask.answered's settle",
      where: "ask.answered",
    });
    expect(busy?.busy?.probes.map((probe) => [probe.page, probe.answered])).toEqual([
      ["issue", true],
      ["inbox", true],
      ["agents", true],
      ["spec", true],
    ]);
    expect(busy?.busy?.stalled).toEqual([
      { clockMs: STALLED_CLOCK_MS, page: "issue", readWallMs: READ_WALL_MS, taskMs: BUSY_TASK_MS },
    ]);
    // The Board's UNKNOWNs keep its crash as their one cause; every other UNKNOWN, the run's own
    // and sign-in's among them, has the busy settle as its one cause.
    const cause: BusySettleCause = {
      pages: ["issue"],
      what: "context.clock.runFor for ask.answered's settle",
      where: "ask.answered",
    };
    const board = verdict.unknowns.filter((item) => item.page === "board");
    expect(board.length).toBeGreaterThan(0);
    expect(board.map((item) => [item.crashOf, item.busyOf])).toEqual(
      board.map(() => [crashed, undefined])
    );
    const others = verdict.unknowns.filter((item) => item.page !== "board");
    expect(others.filter((item) => item.group === "run")).toHaveLength(1);
    expect(others.map((item) => [item.busyOf, item.crashOf])).toEqual(
      others.map(() => [cause, undefined])
    );
    expect(exitOf(verdict)).toBe(1);
  });

  for (const failure of ["captures", "context", "observer", "close-bound"] as const) {
    test(`a ${failure} cleanup failure still writes measured data and a non-crash stop verdict`, async () => {
      const out = directories();
      const { called, diagnostics, verdict } = await runFixture(out, failure);
      expect(called.filter((call) => call.startsWith("close "))).toEqual([
        "close captures",
        "close context",
        "close observer",
      ]);
      expect(called).not.toContain("sign-in");
      const issueLine: TabWorkLine = JSON.parse(
        verdict.lines[0]?.slice(LINE_PREFIX.length) ?? "null"
      );
      expect(issueLine.classes.map((item) => item.classType)).toEqual([...classes]);
      expect(issueLine.hidden).not.toBeNull();
      expect(issueLine.polls).not.toBeNull();
      expect(issueLine.hidden?.readsAfterShow).toEqual([
        { bytes: 137, key: commentsKey, requests: 1 },
      ]);
      expect(issueLine.polls?.reads).toEqual([
        { bytes: 1_370, key: `GET ${githubPath}`, kind: "github", requests: 10 },
      ]);
      expect(
        verdict.unknowns.filter((item) => item.page === "issue").map((item) => item.group)
      ).toEqual(["lists", "live", "sockets"]);
      const stopped = verdict.unknowns.filter((item) => item.group === "run");
      expect(stopped).toHaveLength(1);
      expect(stopped[0]?.why).toContain(
        `the close of ${failure === "close-bound" ? "captures" : failure}`
      );
      expect(stopped[0]?.crashOf).toBeUndefined();
      expect(verdict.breaches.filter((item) => item.crash !== undefined)).toHaveLength(1);
      const raw: TabLogEntry[] = JSON.parse(readFileSync(join(out, "raw", "issue.json"), "utf8"));
      expect(raw.filter((entry) => entry.entry === "finished")).toHaveLength(classes.length + 12);
      expect(diagnostics).toHaveLength(1);
      if (failure === "close-bound") expect(diagnostics[0]).toContain("it is not awaited again");
      expect(exitOf(verdict)).toBe(2);
    });
  }

  test("a cleanup failure after a load stop is diagnostic, not a second stop or a lost report", async () => {
    const out = directories();
    const { called, diagnostics, verdict } = await runFixture(out, "load-and-close");
    expect(called).toEqual(["load issue", "close context", "close captures", "close observer"]);
    const stopped = verdict.unknowns.filter((item) => item.group === "run");
    expect(stopped).toHaveLength(1);
    expect(stopped[0]?.why).toContain("open-issue-details");
    expect(stopped[0]?.why).not.toContain("context close failed");
    expect(diagnostics).toHaveLength(2);
    expect(diagnostics[1]).toContain("context close failed");
    expect(existsSync(join(out, "raw", "issue.json"))).toBe(true);
    expect(exitOf(verdict)).toBe(2);
  });

  test("a no-stop run preserves completed observations and known breaches without adding UNKNOWNs", async () => {
    const out = directories();
    const { called, diagnostics, probes, verdict } = await runFixture(out, "none");
    expect(called).toContain("sign-in");
    expect(diagnostics).toEqual([]);
    expect(probes).toBe(0);
    expect(verdict.unknowns).toEqual([]);
    expect(verdict.breaches).toHaveLength(TAB_WORK_PAGE_NAMES.length * classes.length);
    for (const page of TAB_WORK_PAGE_NAMES) {
      expect(
        verdict.breaches
          .filter((item) => item.page === page)
          .map((item) => [item.group, item.classType, item.read, item.count, item.crash])
      ).toEqual(classes.map((classType) => ["requests", classType, listKey, 1, undefined]));
    }
    const lines = linesOf(out);
    expect(lines.map((line) => line.page)).toEqual([...TAB_WORK_PAGE_NAMES]);
    for (const line of lines) {
      expect(line.load).toMatchObject({ bytes: 137, requests: 1 });
      expect(line.classes.map((item) => item.classType)).toEqual([...classes]);
      expect(line.classes.every((item) => item.unknown === null)).toBe(true);
      expect(line.liveSockets).toBe(1);
      expect(line.docSockets).toBe(0);
      expect(line.hidden).toEqual({
        agentStreamsAtFiveMinutes: 0,
        readsAfterShow: [{ bytes: 137, key: commentsKey, requests: 1 }],
        requestsWhileHidden: [],
        viewsAtFiveMinutes: 0,
      });
      expect(line.polls).toEqual({
        reads:
          line.page === "issue"
            ? [{ bytes: 1_370, key: `GET ${githubPath}`, kind: "github", requests: 10 }]
            : [],
      });
      expect(line.unknowns).toEqual([]);
      const raw: TabLogEntry[] = JSON.parse(
        readFileSync(join(out, "raw", `${line.page}.json`), "utf8")
      );
      expect(
        raw.filter((entry) => entry.entry === "request" && entry.url === `${origin}${commentsPath}`)
      ).toHaveLength(1);
    }
    expect(verdict.summary).toContain("sign-in (checked): 0 breaches, 0 UNKNOWN");
    expect(verdict.summary).toContain(`  listed apart: issue GitHub GET ${githubPath}: 10`);
    expect(exitOf(verdict)).toBe(1);
  });

  test("each class window's settle that ends in time is on each page's class line and in its raw log with how its wait ended and how long it waited, beside the same breaches and no UNKNOWN; a tab lost before the window holds none of it", async () => {
    const out = directories();
    const { verdict } = await runFixture(out, "none");
    expect(verdict.unknowns).toEqual([]);
    expect(verdict.breaches).toHaveLength(TAB_WORK_PAGE_NAMES.length * classes.length);
    expect(exitOf(verdict)).toBe(1);
    /** The settle the fixture runs in `classType`'s window, with any wall time. */
    const settleOf = (classType: EventType): SettleTime => ({
      ended: "returned",
      waitedMs: expect.any(Number),
      what: `context.clock.runFor for ${classType}'s settle`,
    });
    const lines = linesOf(out);
    const first = lines[0]?.classes.map((item) => item.settles);
    for (const line of lines) {
      expect(line.classes.map((item) => item.settles)).toEqual(
        classes.map((classType) => [settleOf(classType)])
      );
      // One settle moves every tab's clock, so each page holds the same wall times.
      expect(line.classes.map((item) => item.settles)).toEqual(first);
      const raw: TabLogEntry[] = JSON.parse(
        readFileSync(join(out, "raw", `${line.page}.json`), "utf8")
      );
      expect(raw.filter((entry) => entry.entry === "settle")).toEqual(
        classes.map((classType) => ({
          ...settleOf(classType),
          entry: "settle",
          page: line.page,
          seq: expect.any(Number),
        }))
      );
    }
    for (const settles of first ?? []) expect(settles[0]?.waitedMs).toBeGreaterThanOrEqual(0);

    // The Board crashed as the first window began, so the measure no longer read it at that
    // window's settle.
    const refused = directories();
    await runFixture(refused, "refused");
    for (const line of linesOf(refused)) {
      expect(line.classes.map((item) => item.settles)).toEqual([
        line.page === "board" ? [] : [settleOf("architecture.sync_failed")],
      ]);
    }
    const board: TabLogEntry[] = JSON.parse(
      readFileSync(join(refused, "raw", "board.json"), "utf8")
    );
    expect(board.some((entry) => entry.entry === "settle")).toBe(false);
  });

  test("an owner transport exception keeps the completed hook window UNKNOWN, never another owner's", async () => {
    const out = directories();
    let lookups = 0;
    const { diagnostics, verdict } = await runFixture(out, "none", true, {
      ownerLookup: async () => {
        lookups += 1;
        throw new Error("owner transport failed\ntransport detail");
      },
    });
    expect(lookups).toBe(1);
    expect(verdict.unknowns).toEqual([
      {
        classType: "architecture.sync_failed",
        group: "requests",
        page: "issue",
        why: "/api/v1/asks/ask-1: the owner-issue lookup failed: owner transport failed",
      },
    ]);
    expect(verdict.breaches).toHaveLength(TAB_WORK_PAGE_NAMES.length * classes.length - 1);
    expect(verdict.breaches.some((item) => item.read === "GET /api/v1/asks/ask-1")).toBe(false);
    const line: TabWorkLine = JSON.parse(verdict.lines[0]?.slice(LINE_PREFIX.length) ?? "null");
    expect(line.classes[0]?.reads.map((read) => [read.key, read.requests, read.bytes])).toEqual([
      ["GET /api/v1/asks/ask-1", 1, 137],
      [listKey, 1, 137],
    ]);
    expect(line.classes[0]?.unknown).toContain("owner transport failed");
    expect(line.classes.slice(1).every((item) => item.unknown === null)).toBe(true);
    const raw: TabLogEntry[] = JSON.parse(readFileSync(join(out, "raw", "issue.json"), "utf8"));
    expect(
      raw.some((entry) => entry.entry === "request" && entry.url.endsWith("/asks/ask-1"))
    ).toBe(true);
    expect(diagnostics[0]).toContain("transport detail");
    expect(diagnostics[0]).toContain("at ");
    expect(exitOf(verdict)).toBe(2);
  });

  test("an owner lookup the server answers 503 keeps the completed hook window UNKNOWN, never another owner's", async () => {
    const out = directories();
    let lookups = 0;
    const { diagnostics, verdict } = await runFixture(out, "none", true, {
      ownerLookup: async () => {
        lookups += 1;
        return { body: {}, status: 503 };
      },
    });
    const why =
      "/api/v1/asks/ask-1: the owner-issue lookup failed: /api/v1/asks/ask-1: the server read answered 503";
    expect(lookups).toBe(1);
    expect(verdict.unknowns).toEqual([
      { classType: "architecture.sync_failed", group: "requests", page: "issue", why },
    ]);
    expect(verdict.breaches.some((item) => item.read === "GET /api/v1/asks/ask-1")).toBe(false);
    expect(linesOf(out)[0]?.classes[0]?.unknown).toBe(why);
    expect(
      diagnostics.some(
        (line) =>
          line.startsWith("/api/v1/asks/ask-1: the owner-issue lookup failed:\n") &&
          line.includes("/api/v1/asks/ask-1: the server read answered 503")
      )
    ).toBe(true);
    expect(exitOf(verdict)).toBe(2);
  });

  for (const { name, answer, owner } of [
    {
      name: "a named issue",
      answer: { body: { ask: { issue_key: "SHAPE-1" } }, status: 200 },
      owner: true,
    },
    { name: "no named issue", answer: { body: { ask: {} }, status: 200 }, owner: false },
    { name: "a refused read", answer: { body: {}, status: 404 }, owner: false },
  ]) {
    test(`a normal owner lookup answering ${name} preserves its existing judgment`, async () => {
      const out = directories();
      let lookups = 0;
      const { verdict } = await runFixture(out, "none", true, {
        ownerLookup: async () => {
          lookups += 1;
          return answer;
        },
      });
      expect(lookups).toBe(1);
      expect(verdict.unknowns).toEqual([]);
      expect(
        verdict.breaches.filter((item) => item.read === "GET /api/v1/asks/ask-1")
      ).toHaveLength(owner ? 0 : 1);
      const line: TabWorkLine = JSON.parse(verdict.lines[0]?.slice(LINE_PREFIX.length) ?? "null");
      expect(
        line.classes[0]?.reads.find((read) => read.key === "GET /api/v1/asks/ask-1")
      ).toMatchObject({
        bytes: 137,
        judged: owner ? "owner" : "unchanged",
        requests: 1,
      });
      expect(exitOf(verdict)).toBe(1);
    });
  }

  for (const answer of [
    { body: {}, status: 404 },
    { body: { ask: {} }, status: 200 },
  ]) {
    test(`a stopped run's normal owner answer ${answer.status} naming no issue keeps the completed hook window's judgment`, async () => {
      const out = directories();
      let lookups = 0;
      const { diagnostics, verdict } = await runFixture(out, "clock", true, {
        ownerLookup: async () => {
          lookups += 1;
          return answer;
        },
      });
      expect(lookups).toBe(1);
      expect(
        verdict.unknowns.filter(
          (item) => item.page === "issue" && item.classType === "architecture.sync_failed"
        )
      ).toEqual([]);
      expect(verdict.breaches.filter((item) => item.read === "GET /api/v1/asks/ask-1")).toEqual([
        expect.objectContaining({
          classType: "architecture.sync_failed",
          count: 1,
          group: "requests",
          page: "issue",
        }),
      ]);
      const window = linesOf(out).find((line) => line.page === "issue")?.classes[0];
      expect(window?.unknown).toBeNull();
      expect(window?.reads.find((read) => read.key === "GET /api/v1/asks/ask-1")).toMatchObject({
        judged: "unchanged",
        requests: 1,
      });
      expect(diagnostics).toContain(
        `ask:ask-1: the server named no issue that holds it (status ${answer.status}), so a hook window reads it as another owner's`
      );
      expect(
        verdict.unknowns.some((item) => item.group === "run" && item.why.includes("ask.answered"))
      ).toBe(true);
      expect(exitOf(verdict)).toBe(2);
    });
  }

  test("a post-stop owner lookup that never answers stays bounded and preserves both earlier and later causes", async () => {
    const out = directories();
    const { verdict } = await runFixture(out, "clock", true, {
      ownerLookup: () => new Promise<never>(() => undefined),
    });
    expect(verdict.unknowns).toContainEqual({
      classType: "architecture.sync_failed",
      group: "requests",
      page: "issue",
      why: "/api/v1/asks/ask-1: the owner-issue lookup failed: /api/v1/asks/ask-1: the server read had no answer in 0.02 s",
    });
    expect(
      verdict.unknowns.some((item) => item.group === "run" && item.why.includes("ask.answered"))
    ).toBe(true);
    expect(verdict.breaches.filter((item) => item.crash !== undefined)).toHaveLength(1);
    expect(exitOf(verdict)).toBe(2);
  });

  for (const failure of ["none", "crash"] as const) {
    test(`an owner lookup that never answers on a ${failure === "none" ? "normal" : "crash-only"} run is UNKNOWN at its own bound, its signal aborted, and the report is written`, async () => {
      const out = directories();
      const signals: AbortSignal[] = [];
      const { called, verdict } = await runFixture(out, failure, true, {
        ownerLookup: (_, signal) => {
          signals.push(signal);
          return new Promise<never>(() => undefined);
        },
      });
      const unanswered: GroupUnknown = {
        classType: "architecture.sync_failed",
        group: "requests",
        page: "issue",
        why: "/api/v1/asks/ask-1: the owner-issue lookup failed: /api/v1/asks/ask-1: the server read had no answer in 0.02 s",
      };
      expect(verdict.unknowns.filter((item) => item.crashOf === undefined)).toEqual([unanswered]);
      // The deadline ends the lookup's read, its body included, rather than leaving it running.
      expect(signals.map((signal) => signal.aborted)).toEqual([true]);
      expect(verdict.unknowns.some((item) => item.group === "run")).toBe(false);
      expect(called).toContain("sign-in");
      expect(verdict.summary).toContain("sign-in (checked): 0 breaches, 0 UNKNOWN");
      expect(verdict.breaches.filter((item) => item.crash !== undefined)).toHaveLength(
        failure === "crash" ? 1 : 0
      );
      expect(linesOf(out)[0]?.classes[0]?.unknown).toBe(unanswered.why);
      expect(exitOf(verdict)).toBe(2);
    });
  }

  test("a request's size that answers only after a later call fails is kept for its completed window, an unreadable one is UNKNOWN, and a teardown request is never counted", async () => {
    const out = directories();
    const { called, sizePendingAtStop, verdict } = await runFixture(out, "deferred-size");
    expect(sizePendingAtStop).toBe(true);
    expect(called).toEqual([
      ...TAB_WORK_PAGE_NAMES.map((page) => `load ${page}`),
      "window architecture.sync_failed",
      "window comment.created",
      "close context",
      "close captures",
      "close observer",
    ]);
    const lines = linesOf(out);
    const firstWindow = (page: TabWorkPage) =>
      lines.find((line) => line.page === page)?.classes[0]?.reads;
    expect(lines[0]?.classes.map((item) => item.classType)).toEqual(["architecture.sync_failed"]);
    expect(firstWindow("issue")).toEqual([
      expect.objectContaining({ bytes: 4_096, key: listKey, requests: 1 }),
    ]);
    expect(firstWindow("issue")?.[0]?.unknownSizes).toBeUndefined();
    expect(firstWindow("inbox")).toEqual([
      expect.objectContaining({ bytes: 0, key: listKey, requests: 1, unknownSizes: 1 }),
    ]);
    expect(firstWindow("agents")?.[0]).toMatchObject({ bytes: 137, requests: 1 });
    expect(verdict.summary).toContain(
      "issue: load 1 requests 137 bytes; 1 classes 1 requests 4096 bytes; /ws/live 1, /ws/doc 0"
    );
    expect(verdict.summary).toContain(
      "inbox: load 1 requests 137 bytes; 1 classes 1 requests 0 bytes + UNKNOWN bytes of 1 requests; /ws/live 1, /ws/doc 0"
    );
    // The known request counts and breaches of the window stand beside the UNKNOWN bytes.
    expect(
      verdict.breaches
        .filter((item) => item.classType === "architecture.sync_failed" && item.crash === undefined)
        .map((item) => [item.page, item.read, item.count])
    ).toEqual([
      ["issue", listKey, 1],
      ["inbox", listKey, 1],
      ["agents", listKey, 1],
      ["spec", listKey, 1],
    ]);
    const raw = (page: TabWorkPage): TabLogEntry[] =>
      JSON.parse(readFileSync(join(out, "raw", `${page}.json`), "utf8"));
    const sizeOf = (page: TabWorkPage) => {
      const entries = raw(page);
      const listRead = entries.find(
        (entry) => entry.entry === "request" && entry.url === `${origin}/api/v1/inbox?limit=50`
      );
      return entries.find(
        (entry) =>
          entry.entry === "finished" &&
          listRead?.entry === "request" &&
          entry.requestId === listRead.requestId
      );
    };
    expect(sizeOf("issue")).toMatchObject({
      entry: "finished",
      failed: false,
      responseBytes: 4_096,
    });
    expect(sizeOf("inbox")).toMatchObject({
      entry: "finished",
      failed: false,
      responseBytes: null,
    });
    expect(
      raw("issue").some((entry) => entry.entry === "request" && entry.url.endsWith("/teardown"))
    ).toBe(false);
    // The unreadable size of the completed window is the run's own UNKNOWN beside the stop's.
    expect(verdict.unknowns.filter((item) => item.group === "run")).toEqual([
      expect.objectContaining({ why: expect.stringContaining("comment.created's settle") }),
      unreadBytes("inbox", "architecture.sync_failed", "its class window", listKey),
    ]);
    expect(exitOf(verdict)).toBe(2);
  });

  test("a response size that never answers cannot hold stopped-row cleanup or turn its completed window's bytes into an unmarked zero", async () => {
    const out = directories();
    const { called, diagnostics, verdict } = await runFixture(out, "missing-size");
    expect(called.slice(-3)).toEqual(["close context", "close captures", "close observer"]);
    const issue = linesOf(out).find((line) => line.page === "issue");
    expect(issue?.classes[0]?.reads).toEqual([
      expect.objectContaining({ bytes: 0, key: listKey, requests: 1, unknownSizes: 1 }),
    ]);
    const known = linesOf(out).find((line) => line.page === "agents");
    expect(known?.classes[0]?.reads).toEqual([
      expect.objectContaining({ bytes: 137, key: listKey, requests: 1 }),
    ]);
    expect(verdict.breaches).toContainEqual(
      expect.objectContaining({
        classType: "architecture.sync_failed",
        count: 1,
        page: "issue",
        read: listKey,
      })
    );
    expect(diagnostics).toHaveLength(2);
    expect(diagnostics[1]).toContain("the sizes of the requests the tabs ended");
    expect(diagnostics[1]).toContain("no answer in 0.001 s");
    expect(verdict.unknowns.filter((item) => item.group === "run")).toEqual([
      expect.objectContaining({ why: expect.stringContaining("comment.created's settle") }),
      unreadBytes("issue", "architecture.sync_failed", "its class window", listKey),
      unreadBytes("inbox", "architecture.sync_failed", "its class window", listKey),
    ]);
    const raw: TabLogEntry[] = JSON.parse(readFileSync(join(out, "raw", "issue.json"), "utf8"));
    expect(
      raw.some((entry) => entry.entry === "request" && entry.url.endsWith("inbox?limit=50"))
    ).toBe(true);
    expect(exitOf(verdict)).toBe(2);
  });

  test("a normal run whose response sizes cannot be read, with no other failure, places a run UNKNOWN for each such read and exits 2, its counts and breaches standing", async () => {
    const out = directories();
    const { called, diagnostics, verdict } = await runFixture(out, "unreadable-size");
    expect(called).toContain("sign-in");
    expect(diagnostics).toEqual([]);
    const unread = verdict.unknowns.filter((item) => item.group === "run");
    // Each page's load read, its read in each class window and its read once shown after the
    // hidden step, and the issue tab's GitHub read of the quiet step; nothing else is UNKNOWN.
    expect(unread).toHaveLength(TAB_WORK_PAGE_NAMES.length * (classes.length + 2) + 1);
    expect(verdict.unknowns).toEqual(unread);
    for (const page of TAB_WORK_PAGE_NAMES) {
      expect(unread).toContainEqual(
        unreadBytes(page, null, "the load", "GET /api/v1/issues/SHAPE-1")
      );
      for (const classType of classes) {
        expect(unread).toContainEqual(unreadBytes(page, classType, "its class window", listKey));
      }
      expect(unread).toContainEqual(unreadBytes(page, null, "the hidden step", commentsKey));
    }
    expect(unread).toContainEqual(
      unreadBytes("issue", null, "the quiet step", `GET ${githubPath}`, 10)
    );
    expect(verdict.breaches).toHaveLength(TAB_WORK_PAGE_NAMES.length * classes.length);
    for (const line of linesOf(out)) {
      expect(line.load).toMatchObject({ bytes: 0, requests: 1, unknownSizes: 1 });
      expect(line.classes.map((item) => item.reads)).toEqual(
        classes.map(() => [
          expect.objectContaining({ bytes: 0, key: listKey, requests: 1, unknownSizes: 1 }),
        ])
      );
    }
    // The verdict as written and read back keeps each UNKNOWN's placement, and the compare prints
    // the window reads of one page and one read together, with each class.
    const compared = singleRunLines("unreadable/verdict.json", verdict);
    expect(compared).toContain(`run: ${unread.length} UNKNOWN`);
    const inboxWindows = unreadBytes("inbox", null, "its class window", listKey).why;
    expect(compared).toContain(`  UNKNOWN run: inbox: ${inboxWindows}: ${classes.join(", ")}`);
    expect(exitOf(verdict)).toBe(2);
  });

  test("an unreadable size stays the run's own non-crash UNKNOWN beside another page's renderer crash, and exits 2 where the crash alone exits 1", async () => {
    const crashOnly = await runFixture(directories(), "crash");
    expect(crashOnly.verdict.unknowns.every((item) => item.crashOf !== undefined)).toBe(true);
    expect(exitOf(crashOnly.verdict)).toBe(1);
    const { verdict } = await runFixture(directories(), "crash-unreadable-size");
    expect(verdict.unknowns.filter((item) => item.crashOf === undefined)).toEqual([
      unreadBytes("inbox", "architecture.sync_failed", "its class window", listKey),
    ]);
    expect(verdict.unknowns.filter((item) => item.crashOf !== undefined)).toEqual([
      ...crashOnly.verdict.unknowns,
    ]);
    expect(verdict.breaches).toEqual(crashOnly.verdict.breaches);
    expect(exitOf(verdict)).toBe(2);
  });

  test("a failed request keeps the size Playwright reports for it, and one whose size cannot be read is the run's placed UNKNOWN, never a measured 0", async () => {
    const out = directories();
    const { verdict } = await runFixture(out, "failed-requests");
    const lines = linesOf(out);
    const firstWindow = (page: TabWorkPage) =>
      lines.find((line) => line.page === page)?.classes[0]?.reads;
    expect(firstWindow("issue")).toEqual([
      expect.objectContaining({ bytes: 64, key: listKey, requests: 1 }),
    ]);
    expect(firstWindow("issue")?.[0]?.unknownSizes).toBeUndefined();
    expect(firstWindow("inbox")).toEqual([
      expect.objectContaining({ bytes: 0, key: listKey, requests: 1, unknownSizes: 1 }),
    ]);
    const failedEnds = (page: TabWorkPage) =>
      (JSON.parse(readFileSync(join(out, "raw", `${page}.json`), "utf8")) as TabLogEntry[]).filter(
        (entry) => entry.entry === "finished" && entry.failed
      );
    expect(failedEnds("issue")).toEqual([
      expect.objectContaining({ failed: true, responseBytes: 64 }),
    ]);
    expect(failedEnds("inbox")).toEqual([
      expect.objectContaining({ failed: true, responseBytes: null }),
    ]);
    expect(verdict.unknowns).toEqual([
      unreadBytes("inbox", "architecture.sync_failed", "its class window", listKey),
    ]);
    // A failed request is still a request: every window's known breach stands.
    expect(verdict.breaches).toHaveLength(TAB_WORK_PAGE_NAMES.length * classes.length);
    expect(exitOf(verdict)).toBe(2);
  });

  test("a refused class window, and each after it, keeps the refusal as its cause though no later step fails", async () => {
    const out = directories();
    const { called, verdict } = await runFixture(out, "refused");
    expect(called).toEqual([
      ...TAB_WORK_PAGE_NAMES.map((page) => `load ${page}`),
      "window architecture.sync_failed",
      "window comment.created",
      "hidden",
      "close captures",
      "close context",
      "close observer",
      "sign-in",
    ]);
    for (const page of TAB_WORK_PAGE_NAMES.filter((name) => name !== "board")) {
      expect(verdict.unknowns.filter((item) => item.page === page)).toEqual([
        {
          classType: "comment.created",
          group: "requests",
          page,
          why: `the window was refused: ${refusal}`,
        },
        ...(["ask.answered", "issue.created"] as const).map(
          (classType): GroupUnknown => ({
            classType,
            group: "requests",
            page,
            why: `not run after comment.created's window was refused: ${refusal}`,
          })
        ),
      ]);
    }
    // The Board crashed before the refusal: every window it missed keeps that crash.
    const board = verdict.unknowns.filter((item) => item.page === "board");
    expect(board.filter((item) => item.group === "requests").map((item) => item.classType)).toEqual(
      [...classes]
    );
    expect(board.every((item) => item.crashOf?.where === "architecture.sync_failed")).toBe(true);
    expect(verdict.unknowns.filter((item) => item.group === "run")).toEqual([
      { classType: null, group: "run", page: null, why: `comment.created: ${refusal}` },
    ]);
    for (const line of linesOf(out).filter((item) => item.page !== "board")) {
      expect(line.classes.map((item) => item.classType)).toEqual(["architecture.sync_failed"]);
      expect(line.hidden).not.toBeNull();
      expect(line.unknowns).toEqual([
        `requests comment.created: the window was refused: ${refusal}`,
        `requests ask.answered: not run after comment.created's window was refused: ${refusal}`,
        `requests issue.created: not run after comment.created's window was refused: ${refusal}`,
      ]);
    }
    expect(verdict.summary).toContain("sign-in (checked): 0 breaches, 0 UNKNOWN");
    expect(exitOf(verdict)).toBe(2);
  });

  test("a refused class window followed by a hidden-step failure keeps the refusal, the stop and the earlier crash each as its own cause", async () => {
    const out = directories();
    const { called, verdict } = await runFixture(out, "refused-then-hidden");
    expect(called).toEqual([
      ...TAB_WORK_PAGE_NAMES.map((page) => `load ${page}`),
      "window architecture.sync_failed",
      "window comment.created",
      "hidden",
      "close context",
      "close captures",
      "close observer",
    ]);
    const stopWhy =
      "the run stopped at the hidden step: setHidden of the issue tab to hidden; the operation was on the issue page: page.evaluate: Target page, context or browser has been closed";
    for (const page of TAB_WORK_PAGE_NAMES.filter((name) => name !== "board")) {
      const unknowns = verdict.unknowns.filter((item) => item.page === page);
      expect(unknowns.map((item): Coverage => [item.group, item.classType])).toEqual([
        ["requests", "comment.created"],
        ["requests", "ask.answered"],
        ["requests", "issue.created"],
        ["hidden", null],
        ["lists", null],
        ["live", null],
        ["sockets", null],
      ]);
      expect(unknowns.map((item) => item.why)).toEqual([
        `the window was refused: ${refusal}`,
        `not run after comment.created's window was refused: ${refusal}`,
        `not run after comment.created's window was refused: ${refusal}`,
        stopWhy,
        stopWhy,
        stopWhy,
        stopWhy,
      ]);
      expect(unknowns.every((item) => item.crashOf === undefined)).toBe(true);
    }
    const board = verdict.unknowns.filter((item) => item.page === "board");
    expect(board.filter((item) => item.group === "requests").map((item) => item.classType)).toEqual(
      [...classes]
    );
    expect(
      board.every(
        (item) =>
          item.crashOf?.page === "board" && item.crashOf.where === "architecture.sync_failed"
      )
    ).toBe(true);
    expect(verdict.unknowns.filter((item) => item.group === "run").map((item) => item.why)).toEqual(
      [`comment.created: ${refusal}`, stopWhy]
    );
    expect(verdict.breaches.filter((item) => item.crash !== undefined)).toHaveLength(1);
    expect(linesOf(out)[0]?.classes.map((item) => item.classType)).toEqual([
      "architecture.sync_failed",
    ]);
    expect(exitOf(verdict)).toBe(2);
  });

  test("a failed sign-in operation preserves completed tabs and writes its own non-crash UNKNOWN", async () => {
    const out = directories();
    let attempts = 0;
    const { diagnostics, verdict } = await runFixture(out, "none", true, {
      signInStep: async (doing) => {
        attempts += 1;
        doing("clicking the signed-in tab's Sign out button");
        throw new Error("locator.click: sign-in timed out\nwaiting for navigation");
      },
    });
    expect(attempts).toBe(1);
    expect(verdict.unknowns).toEqual([
      {
        classType: null,
        group: "sign-in",
        page: null,
        why: "the sign-in step failed during clicking the signed-in tab's Sign out button: locator.click: sign-in timed out",
      },
    ]);
    expect(verdict.breaches).toHaveLength(TAB_WORK_PAGE_NAMES.length * classes.length);
    const lines: TabWorkLine[] = verdict.lines.map((line) =>
      JSON.parse(line.slice(LINE_PREFIX.length))
    );
    for (const line of lines) {
      expect(line.classes.map((item) => item.classType)).toEqual([...classes]);
      expect(line.classes.every((item) => item.unknown === null)).toBe(true);
      expect(line.hidden).not.toBeNull();
      expect(line.polls).not.toBeNull();
    }
    const raw: TabLogEntry[] = JSON.parse(readFileSync(join(out, "raw", "issue.json"), "utf8"));
    expect(raw.filter((entry) => entry.entry === "finished")).toHaveLength(classes.length + 12);
    expect(diagnostics[0]).toContain("waiting for navigation");
    expect(diagnostics[0]).toContain("at ");
    expect(exitOf(verdict)).toBe(2);
  });

  test("a sign-in operation and its context's close both failing report the operation's error and diagnose the close apart", async () => {
    const out = directories();
    const closes: string[] = [];
    const { diagnostics, verdict } = await runFixture(out, "none", true, {
      signInStep: (doing, diagnose) => {
        const bounds: LifecycleBounds = { diagnose, doing, ms: 1 };
        const context = {
          close: async () => {
            closes.push("the signed-in context");
            throw new Error("browserContext.close: context close failed\nclose detail");
          },
          newPage: async () => {
            throw new Error("browserContext.newPage: Target closed\nnewPage detail");
          },
        };
        return inOwnResource(
          bounds,
          {
            close: (held) => held.close(),
            open: async () => context,
            what: "the signed-in context",
          },
          (held) => boundedStep(bounds, "opening the first signed-in tab", () => held.newPage())
        );
      },
    });
    expect(verdict.unknowns).toEqual([
      {
        classType: null,
        group: "sign-in",
        page: null,
        why: "the sign-in step failed during opening the first signed-in tab: browserContext.newPage: Target closed",
      },
    ]);
    // The close was attempted once, and its failure is a line of its own.
    expect(closes).toEqual(["the signed-in context"]);
    expect(diagnostics).toHaveLength(2);
    expect(diagnostics[0]).toContain("closing the signed-in context after the step failed");
    expect(diagnostics[0]).toContain("browserContext.close: context close failed");
    expect(diagnostics[0]).toContain("close detail");
    expect(diagnostics[1]).toContain(
      "the sign-in step failed during opening the first signed-in tab"
    );
    expect(diagnostics[1]).toContain("newPage detail");
    expect(diagnostics[1]).not.toContain("context close failed");
    expect(verdict.breaches).toHaveLength(TAB_WORK_PAGE_NAMES.length * classes.length);
    expect(linesOf(out).every((line) => line.classes.length === classes.length)).toBe(true);
    expect(exitOf(verdict)).toBe(2);
  });

  test("a sign-in context whose open never answers fails sign-in at that call's own bound and is closed once it opens", async () => {
    const out = directories();
    const opening = Promise.withResolvers<string>();
    const closes: string[] = [];
    let used = false;
    const { verdict } = await runFixture(out, "none", true, {
      signInStep: (doing, diagnose) =>
        inOwnResource(
          { diagnose, doing, ms: 1 },
          {
            close: async (held: string) => {
              closes.push(held);
            },
            open: () => opening.promise,
            what: "the signed-in context",
          },
          async () => {
            used = true;
            return SIGNED_IN;
          }
        ),
    });
    expect(verdict.unknowns).toEqual([
      {
        classType: null,
        group: "sign-in",
        page: null,
        why: "the sign-in step failed during opening the signed-in context: no answer in 0.001 s; it is not awaited again",
      },
    ]);
    expect(used).toBe(false);
    expect(closes).toEqual([]);
    expect(verdict.breaches).toHaveLength(TAB_WORK_PAGE_NAMES.length * classes.length);
    // No caller holds the context that opens after its bound, so the step closes it as it opens.
    opening.resolve("the late context");
    await opening.promise;
    expect(closes).toEqual(["the late context"]);
  });

  test("a sign-in context whose close never answers after the step succeeded fails sign-in as the close, at its own bound", async () => {
    const out = directories();
    const { verdict } = await runFixture(out, "none", true, {
      signInStep: (doing, diagnose) =>
        inOwnResource(
          { diagnose, doing, ms: 1 },
          {
            close: () => new Promise<never>(() => undefined),
            open: async () => "the signed-out context",
            what: "the signed-out context",
          },
          async () => SIGNED_IN
        ),
    });
    expect(verdict.unknowns).toEqual([
      {
        classType: null,
        group: "sign-in",
        page: null,
        why: "the sign-in step failed during closing the signed-out context: no answer in 0.001 s; it is not awaited again",
      },
    ]);
    expect(verdict.breaches).toHaveLength(TAB_WORK_PAGE_NAMES.length * classes.length);
    expect(exitOf(verdict)).toBe(2);
  });

  for (const operation of [
    "signing the signed-in context in as the reader",
    "opening the first signed-in tab",
    "installing the signed-out context's clock",
  ]) {
    test(`a sign-in lifecycle call that never answers during ${operation} is bounded and closes its owned context`, async () => {
      const out = directories();
      const closed: string[] = [];
      const { verdict } = await runFixture(out, "none", true, {
        signInStep: (doing, diagnose) => {
          const bounds: LifecycleBounds = { diagnose, doing, ms: 1 };
          return inOwnResource(
            bounds,
            {
              close: async (context: string) => {
                closed.push(context);
              },
              open: async () => "the owned context",
              what: "the owned context",
            },
            () => boundedStep(bounds, operation, () => Promise.withResolvers<SignInSteps>().promise)
          );
        },
      });
      expect(verdict.unknowns).toEqual([
        {
          classType: null,
          group: "sign-in",
          page: null,
          why: `the sign-in step failed during ${operation}: no answer in 0.001 s; it is not awaited again`,
        },
      ]);
      expect(closed).toEqual(["the owned context"]);
      expect(verdict.breaches).toHaveLength(TAB_WORK_PAGE_NAMES.length * classes.length);
      expect(exitOf(verdict)).toBe(2);
    });
  }

  test("each lifecycle call of the sign-in step has a bound of its own, and the step as a whole has none", async () => {
    const out = directories();
    const { diagnostics, verdict } = await runFixture(out, "none", true, {
      signInStep: (doing, diagnose) => {
        const bounds: LifecycleBounds = { diagnose, doing, ms: 1 };
        const context = {
          close: async () => undefined,
          open: async () => "the signed-in context",
          what: "the signed-in context",
        };
        return inOwnResource(bounds, context, async () => {
          for (const call of ["opening the first signed-in tab", "opening the second one"]) {
            await boundedStep(bounds, call, async () => call);
            // A call's whole bound passes between two calls, so the step outlasts any one bound.
            await withinBound(new Promise<never>(() => undefined), 1);
          }
          return SIGNED_IN;
        });
      },
    });
    expect(diagnostics).toEqual([]);
    expect(verdict.unknowns).toEqual([]);
    expect(verdict.summary).toContain("sign-in (checked): 0 breaches, 0 UNKNOWN");
    expect(exitOf(verdict)).toBe(1);
  });

  test("a filesystem serialization failure rejects rather than claiming a written verdict", async () => {
    const out = directories();
    await expect(runFixture(out, "load", false)).rejects.toThrow("ENOENT");
    expect(existsSync(join(out, "verdict.json"))).toBe(false);
  });
});
