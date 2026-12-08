import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import type { EventType } from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import type { TabWorkOptions } from "../tab-work/args";
import {
  finalizeTabWorkReport,
  type RecordedTabLoss,
  readId,
  resolveOwnerIssues,
  runSignInStep,
  type SignInOutcome,
  type WindowOutcome,
} from "../tab-work/assembly";
import {
  type CrashWhere,
  type HiddenTab,
  type ListRead,
  type OwnerIssueRead,
  type RunStop,
  SIGNED_OUT_CLOCK_MS,
  type SignInSteps,
  TAB_WORK_GROUPS,
  unansweredPages,
} from "../tab-work/bounds";
import { classCall } from "../tab-work/classes";
import { LINE_PREFIX, type TabWorkLine } from "../tab-work/line";
import { boundedTabCall, completeMeasuredRun } from "../tab-work/orchestration";
import { TAB_WORK_PAGE_NAMES, type TabWorkPage } from "../tab-work/pages";
import type { ShownRead, TabAnswer } from "../tab-work/reads";
import { exitOf, readVerdict } from "../tab-work/report";
import {
  accountSpan,
  clientFrame,
  heldCounts,
  type ServerFrameReading,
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
type Failure =
  | "none"
  | "load"
  | "clock"
  | "captures"
  | "context"
  | "observer"
  | "close-bound"
  | "load-and-close";

interface Finalization {
  readonly ownerLookup?: (held: OwnerIssueRead) => Promise<TabAnswer>;
  readonly signInStep?: (doing: (what: string) => void) => Promise<SignInSteps>;
}

/** Emits captured state, with an optional failure at a real orchestration boundary. Both the row
 *  and these regressions use completeMeasuredRun and the concrete finalizeTabWorkReport. */
async function runFixture(
  out: string,
  failure: Failure,
  makeRaw = true,
  finalization: Finalization = {}
) {
  if (makeRaw) mkdirSync(join(out, "raw"));
  const log: TabLogEntry[] = [];
  const lost: RecordedTabLoss[] = [];
  const completed: CrashWhere[] = [];
  const outcomes: WindowOutcome[] = [];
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
  const observeRead = (page: TabWorkPage, path: string) => {
    const requestId = log.length;
    log.push({
      entry: "request",
      method: "GET",
      page,
      requestHeaders: {},
      requestId,
      seq: log.length,
      url: `${origin}${path}`,
    });
    log.push({
      entry: "finished",
      failed: false,
      page,
      requestId,
      responseBytes: 137,
      seq: log.length,
    });
  };
  await completeMeasuredRun({
    at: () => ({ page: onPage, what, where }),
    cleanup: () =>
      ["captures", "context", "observer"].map((kind) => ({
        close: async () => {
          called.push(`close ${kind}`);
          if (failure === kind || (failure === "load-and-close" && kind === "context")) {
            throw new Error(`${kind} close failed`);
          }
          if (failure === "close-bound" && kind === "captures") {
            return new Promise<never>(() => undefined);
          }
        },
        page: null,
        what: `the close of ${kind}`,
      })),
    cleanupMs: 1,
    diagnose: (line) => diagnostics.push(line),
    finalize: async () => {
      const { ownerIssues, ownerUnknowns } = await resolveOwnerIssues(
        { log, lost, origin, outcomes, planned, stop },
        finalization.ownerLookup ??
          (async () => {
            throw new Error("no owner lookup was expected in this fixture");
          }),
        1,
        (line) => diagnostics.push(line)
      );
      let signIn: SignInOutcome | null = null;
      if (stop === null) {
        called.push("sign-in");
        signIn = await runSignInStep(
          finalization.signInStep ??
            (async () => ({
              acceptedConfirms: [],
              changes: [
                { change: "the reader signs out", whoamiByTab: [1, 1] },
                { change: "the reader signs in", whoamiByTab: [1, 1] },
                { change: "another reader signs in", whoamiByTab: [1, 0] },
              ],
              settledSignedOutWhoami: [0, 0],
              signedOutClockMs: SIGNED_OUT_CLOCK_MS,
              signedOutStop: null,
            })),
          (line) => diagnostics.push(line)
        );
      }
      finalizeTabWorkReport(
        {
          completed,
          drewAt: new Map(),
          entered: planned.filter((step) => completed.includes(step) || step === where),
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
          runUnknowns: [],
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
      completed.push("the load");
      const quietFrom = log.length;
      for (let poll = 0; poll < 10; poll += 1) observeRead("issue", githubPath);
      quietSpan = { from: quietFrom, to: log.length };
      completed.push("the quiet step", "the calibration");
      onPage = null;
      for (const classType of classes) {
        where = classType;
        called.push(`window ${classType}`);
        what = `context.clock.runFor for ${classType}'s settle`;
        if (failure !== "none" && classType === "architecture.sync_failed") {
          lost.push({ cause: "crash", page: "board", seq: log.length, where, words: oom });
        }
        if (failure === "clock" && classType === "ask.answered") {
          observeRead("issue", "/api/v1/asks/partial");
          await boundedTabCall(what, new Promise<never>(() => undefined), 1, async () => {
            const unanswered = await unansweredPages(
              measured(),
              async () => {
                probes += 1;
                return true;
              },
              1
            );
            return unanswered.length;
          });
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
          observeRead(page, read.pathWithQuery);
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
        const flushedSeq = log.length;
        outcomes.push({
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
        });
        completed.push(classType);
      }
      where = "the hidden step";
      called.push("hidden");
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
      for (const page of measured()) {
        const held = heldCounts(subscriptionsOf(log, page, fiveMinutes));
        const shownFrom = log.length;
        observeRead(page, commentsPath);
        listReads.push({ itemsAnswered: 1, key: commentsKey, page });
        hiddenTabs.push({
          agentStreamsAtFiveMinutes: held.agentStreams,
          changedWhileHidden: [commentsKey],
          page,
          readsAfterShow: accountSpan(log, page, shownFrom, log.length, origin).reads.map(
            ({ bytes, key, requests }) => ({ bytes, key, requests })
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
      completed.push("the hidden step");
    },
    prepareCleanup: () => {
      observedFrames = frames;
      loggedBeforeClose = log.length;
    },
    stopped: (failure) => {
      stop = failure;
      if (!completed.includes("the load")) loadTo = log.length;
    },
  });
  return {
    called,
    diagnostics,
    probes,
    verdict: readVerdict(readFileSync(join(out, "verdict.json"), "utf8")),
  };
}

describe("the measured row and its concrete report finalizer", () => {
  test("a load failure writes partial raw data and UNKNOWN coverage without starting later pages", async () => {
    const out = directories();
    const { called, diagnostics, probes, verdict } = await runFixture(out, "load");
    expect(called).toEqual(["load issue", "close captures", "close context", "close observer"]);
    expect(probes).toBe(0);
    expect(verdict.breaches).toEqual([]);
    expect(verdict.lines).toHaveLength(TAB_WORK_PAGE_NAMES.length);
    const lines: TabWorkLine[] = readFileSync(join(out, "tab-work.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line.slice(LINE_PREFIX.length)));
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
      expect(unknowns.map((item) => [item.group, item.classType])).toEqual([
        ...classes.map((classType) => ["requests", classType]),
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

  test("a clock failure retains completed windows and partial raw work, separate from the earlier Board crash", async () => {
    const out = directories();
    const { called, diagnostics, probes, verdict } = await runFixture(out, "clock");
    expect(called).toEqual([
      ...TAB_WORK_PAGE_NAMES.map((page) => `load ${page}`),
      "window architecture.sync_failed",
      "window comment.created",
      "window ask.answered",
      "close captures",
      "close context",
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
    const lines: TabWorkLine[] = readFileSync(join(out, "tab-work.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line.slice(LINE_PREFIX.length)));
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
        ).toEqual(classes);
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
    expect(diagnostics[0]).toContain("every tab the context holds open answered a probe in 120 s");
    expect(exitOf(verdict)).toBe(2);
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
      expect(issueLine.classes.map((item) => item.classType)).toEqual(classes);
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
    expect(called).toEqual(["load issue", "close captures", "close context", "close observer"]);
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
    const lines: TabWorkLine[] = readFileSync(join(out, "tab-work.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line.slice(LINE_PREFIX.length)));
    expect(lines.map((line) => line.page)).toEqual(TAB_WORK_PAGE_NAMES);
    for (const line of lines) {
      expect(line.load).toMatchObject({ bytes: 137, requests: 1 });
      expect(line.classes.map((item) => item.classType)).toEqual(classes);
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

  test("a post-stop owner lookup that never answers stays bounded and preserves both earlier and later causes", async () => {
    const out = directories();
    const { verdict } = await runFixture(out, "clock", true, {
      ownerLookup: () => new Promise<never>(() => undefined),
    });
    expect(verdict.unknowns).toContainEqual({
      classType: "architecture.sync_failed",
      group: "requests",
      page: "issue",
      why: "/api/v1/asks/ask-1: the owner-issue lookup had no answer in 0.001 s",
    });
    expect(
      verdict.unknowns.some((item) => item.group === "run" && item.why.includes("ask.answered"))
    ).toBe(true);
    expect(verdict.breaches.filter((item) => item.crash !== undefined)).toHaveLength(1);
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
      expect(line.classes.map((item) => item.classType)).toEqual(classes);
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

  test("a filesystem serialization failure rejects rather than claiming a written verdict", async () => {
    const out = directories();
    await expect(runFixture(out, "load", false)).rejects.toThrow("ENOENT");
    expect(existsSync(join(out, "verdict.json"))).toBe(false);
  });
});
