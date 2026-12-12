import { expect, test } from "bun:test";

import {
  type Breach,
  type BusySettle,
  broadRuleLines,
  type CrashWhere,
  type GroupUnknown,
  type HiddenTab,
  judgeCrash,
  judgeLists,
  judgeLost,
  judgeSockets,
  judgeStop,
  type ListAnswer,
  type ListRead,
  type LostJudgment,
  type StepCompletion,
  unreadAnswer,
  withCrashes,
} from "../tab-work/bounds";
import {
  formatLine,
  hiddenPart,
  LINE_PREFIX,
  summaryBlock,
  type TabWorkLine,
} from "../tab-work/line";
import { leftOutLines } from "../tab-work/reads";
import { exitOf, readVerdict, reportLines, type TabWorkVerdict } from "../tab-work/report";

// The report the runner prints from a run's verdict file: every `tab-work` line, then the
// breaches, then the UNKNOWNs; and its exit, 2 when any checked page, class or group is UNKNOWN
// for any cause but a renderer crash of its own page or a busy settle that the run names as a
// breach, else 1 when any checked bound breaks or such a cause's UNKNOWN stands, else 0.

const line = (page: TabWorkLine["page"]): TabWorkLine => ({
  classes: [
    {
      call: "createComment",
      changedReads: ["GET /api/v1/issues/SHAPE-1/comments"],
      classType: "comment.created",
      eventFrames: 1,
      eventId: "21",
      framesReceived: 2,
      reads: [
        { bytes: 700, judged: "changed", key: "GET /api/v1/issues/SHAPE-1/comments", requests: 1 },
      ],
      settles: [
        {
          ended: "returned",
          waitedMs: 1_840.5,
          what: "context.clock.runFor for comment.created's settle",
        },
      ],
      source: "write",
      unknown: null,
    },
  ],
  docSockets: 0,
  drewAt: "/issues/SHAPE-1/conversation",
  entryChunk: "/assets/index-a1.js",
  entryChunkHash: "ab".repeat(32),
  hidden: null,
  liveSockets: 1,
  load: {
    bytes: 9_000,
    reads: [{ bytes: 9_000, key: "GET /api/v1/issues/SHAPE-1", requests: 1 }],
    requests: 1,
  },
  page,
  polls: null,
  shape: "ci",
  unknowns: [],
});

const breach: Breach = {
  classType: "ask.opened",
  count: 1,
  group: "requests",
  hookWindow: true,
  page: "inbox",
  read: "GET /api/v1/inbox",
  why: "a request to a read that a published event did not change",
};

const unknown: GroupUnknown = {
  classType: null,
  group: "polls",
  page: "issue",
  why: "the issue page made no GitHub read in the 5 minutes: its clock did not run",
};

const verdict = (given: Partial<TabWorkVerdict>): TabWorkVerdict => ({
  breaches: [],
  broadRules: broadRuleLines(),
  checked: ["requests", "hidden", "polls", "lists", "live", "sign-in"],
  leftOut: leftOutLines(),
  lines: [formatLine(line("issue")), formatLine(line("inbox"))],
  shape: "ci",
  summary: [],
  unknowns: [],
  verdictVersion: 1,
  ...given,
});

test("a line is `tab-work` and its JSON, which reads back whole", () => {
  const printed = formatLine(line("issue"));
  expect(printed.startsWith(LINE_PREFIX)).toBe(true);
  expect(JSON.parse(printed.slice(LINE_PREFIX.length))).toEqual(line("issue"));
});

test("the report prints every line, then the breaches, then the UNKNOWNs, then its exit", () => {
  const report = reportLines(verdict({ breaches: [breach], unknowns: [unknown] }));
  const at = (match: (text: string) => boolean) => report.findIndex(match);
  const firstLine = at((text) => text.startsWith(`${LINE_PREFIX}{"classes"`));
  const lastLine = report.map((text) => text.startsWith(LINE_PREFIX)).lastIndexOf(true);
  const breachAt = at((text) =>
    text.startsWith("breach requests (hook window): inbox ask.opened GET /api/v1/inbox")
  );
  const unknownAt = at((text) =>
    text.startsWith("UNKNOWN polls: issue: the issue page made no GitHub read")
  );
  expect(firstLine).toBe(0);
  expect(lastLine).toBe(1);
  expect(breachAt).toBeGreaterThan(lastLine);
  expect(unknownAt).toBeGreaterThan(breachAt);
  expect(report.at(-1)).toBe("tab-work: UNKNOWN (exit 2)");
  // The lists of left-out fields and broad rules are printed, each item with its reason.
  expect(report).toContain(leftOutLines()[0]);
  expect(report).toContainEqual(expect.stringMatching(/^broad rule a window the test hook makes/u));
});

test("exit 2 on a checked UNKNOWN or one of the run, 1 on a checked breach, 0 otherwise", () => {
  expect(exitOf(verdict({ breaches: [breach], unknowns: [unknown] }))).toBe(2);
  expect(exitOf(verdict({ unknowns: [{ ...unknown, group: "run", page: null }] }))).toBe(2);
  expect(exitOf(verdict({ breaches: [breach] }))).toBe(1);
  expect(exitOf(verdict({}))).toBe(0);
  // A group left out of --check is printed and decides nothing.
  expect(exitOf(verdict({ breaches: [breach], checked: ["polls"] }))).toBe(0);
  expect(exitOf(verdict({ checked: ["requests"], unknowns: [unknown] }))).toBe(0);
  const sockets = judgeSockets([{ docSockets: 2, page: "spec" }]).breaches;
  expect(exitOf(verdict({ breaches: sockets }))).toBe(0);
  expect(exitOf(verdict({ breaches: sockets, checked: ["sockets"] }))).toBe(1);
});

test("the verdict file reads back as written, and a file that holds no verdict is refused", () => {
  const written = verdict({
    breaches: [breach],
    summary: ["tab-work summary"],
    unknowns: [unknown],
  });
  expect(readVerdict(JSON.stringify(written))).toEqual(written);
  expect(() => readVerdict("{}")).toThrow("no verdict of version 1");
  expect(() => readVerdict(JSON.stringify({ ...written, checked: ["speed"] }))).toThrow(
    "names no group"
  );
  expect(() =>
    readVerdict(JSON.stringify({ ...written, breaches: [{ ...breach, page: "home" }] }))
  ).toThrow("names no page");
  expect(() => readVerdict(JSON.stringify({ ...written, lines: [1] }))).toThrow("is no string");
});

const OOM = "V8 javascript OOM (MarkCompactCollector: young object promotion failed).";
const crashed = judgeCrash({ page: "board", where: "architecture.sync_failed", words: OOM }, [
  "the load",
  "the quiet step",
  "the calibration",
  "architecture.sync_failed",
  "comment.created",
  "the hidden step",
]);
const [crashUnknown] = crashed.unknowns;
/** A tab that went silent with no crash. */
const silent: GroupUnknown = {
  classType: null,
  group: "live",
  page: "issue",
  why: "the tab opened no /ws/live socket",
};

test("a run whose only UNKNOWNs are a renderer crash it names as a breach exits 1, printing the breach and each UNKNOWN with its cause", () => {
  const run = verdict({ breaches: [crashed.breach], unknowns: crashed.unknowns });
  expect(exitOf(run)).toBe(1);
  const report = reportLines(run);
  expect(report).toContain(
    `breach requests: board architecture.sync_failed: the renderer crashed at architecture.sync_failed: ${OOM}, 1`
  );
  expect(report).toContain(
    "UNKNOWN requests: board architecture.sync_failed: the renderer crashed at architecture.sync_failed"
  );
  expect(report).toContain(
    "UNKNOWN requests: board comment.created: the renderer crashed at architecture.sync_failed"
  );
  expect(report).toContain(
    "UNKNOWN hidden: board: the renderer crashed at architecture.sync_failed"
  );
  expect(report.at(-1)).toBe(
    "tab-work: a checked bound breaks; each UNKNOWN is a renderer crash or busy settle the run names (exit 1)"
  );
  // Beside a breach of another tab, the run still exits 1.
  expect(exitOf(verdict({ breaches: [breach, crashed.breach], unknowns: crashed.unknowns }))).toBe(
    1
  );
});

test("an UNKNOWN exits 2 unless its one cause is a crash of its own page that a breach of the run names", () => {
  if (crashUnknown === undefined) throw new Error("the crash made no UNKNOWN");
  const exitBeside = (unknowns: readonly GroupUnknown[]) =>
    exitOf(verdict({ breaches: [crashed.breach], unknowns: [...crashed.unknowns, ...unknowns] }));
  // The crash's UNKNOWNs with the breach that names it removed.
  const unnamed = verdict({ unknowns: crashed.unknowns });
  expect(exitOf(unnamed)).toBe(2);
  expect(reportLines(unnamed).at(-1)).toBe("tab-work: UNKNOWN (exit 2)");
  // One crash UNKNOWN beside one of a tab that went silent with no crash.
  expect(exitOf(verdict({ breaches: [crashed.breach], unknowns: [crashUnknown, silent] }))).toBe(2);
  // A run-level UNKNOWN beside a crash, and one that names the crash.
  const runLevel: GroupUnknown = {
    classType: null,
    group: "run",
    page: null,
    why: "the calibration holds event 9",
  };
  expect(exitBeside([runLevel])).toBe(2);
  expect(exitBeside([{ ...crashUnknown, group: "run" }])).toBe(2);
  // An UNKNOWN of another page that names the board's crash.
  expect(exitBeside([{ ...crashUnknown, page: "issue" }])).toBe(2);
  // An UNKNOWN that names a crash no breach of the run names.
  expect(
    exitBeside([{ ...crashUnknown, crashOf: { page: "board", where: "the hidden step" } }])
  ).toBe(2);
  // A crash's UNKNOWN of a group left out of --check decides nothing, as any UNKNOWN of one.
  expect(exitOf(verdict({ checked: ["polls"], unknowns: crashed.unknowns }))).toBe(0);
  // A checked crash UNKNOWN exits 1 where the breach that names the crash is of a group left out:
  // the crash decides the exit through the UNKNOWN it caused.
  expect(
    exitOf(verdict({ breaches: [crashed.breach], checked: ["hidden"], unknowns: crashed.unknowns }))
  ).toBe(1);
});

test("the verdict file reads a crash back as written, and refuses a malformed one", () => {
  if (crashUnknown === undefined) throw new Error("the crash made no UNKNOWN");
  const written = verdict({
    breaches: [breach, crashed.breach],
    unknowns: [unknown, ...crashed.unknowns],
  });
  expect(readVerdict(JSON.stringify(written))).toEqual(written);
  const withUnknown = (item: unknown) => JSON.stringify({ ...written, unknowns: [item] });
  const withBreach = (item: unknown) => JSON.stringify({ ...written, breaches: [item] });
  expect(() =>
    readVerdict(withUnknown({ ...crashUnknown, crashOf: { page: "home", where: "the load" } }))
  ).toThrow("unknowns[0].crashOf.page names no page: home");
  expect(() =>
    readVerdict(withUnknown({ ...crashUnknown, crashOf: { page: "board", where: "the nap" } }))
  ).toThrow('unknowns[0].crashOf.where names no step or class: "the nap"');
  expect(() => readVerdict(withUnknown({ ...crashUnknown, crashOf: null }))).toThrow(
    "unknowns[0].crashOf is no crash"
  );
  expect(() => readVerdict(withBreach({ ...crashed.breach, crash: "board" }))).toThrow(
    "breaches[0].crash is no crash"
  );
  expect(() =>
    readVerdict(withBreach({ ...crashed.breach, crash: { where: "the load" } }))
  ).toThrow("breaches[0].crash.page names no page: null");
});

/** A busy settle as a run's stop names it (`judgeStop`): the issue tab stalled at its bound, half
 *  the wall time waited spent in tasks, and the other tabs' probes answered with each other kind of
 *  TaskDuration read: rejected, with no TaskDuration, unanswered and missing. */
const busySettle: BusySettle = {
  boundMs: 600_000,
  pages: ["issue"],
  probes: [
    {
      answered: true,
      clockMs: 1_765_000_000_000,
      clockRead: "read",
      page: "issue",
      taskTime: { answeredAtMs: 725_300, ms: 341_256, state: "read" },
    },
    {
      answered: true,
      clockMs: 1_765_000_001_101,
      clockRead: "read",
      page: "inbox",
      taskTime: { detail: "cdpSession.send: Target closed", state: "rejected" },
    },
    {
      answered: true,
      clockMs: 1_765_000_001_101,
      clockRead: "read",
      page: "board",
      taskTime: { state: "no-task-duration" },
    },
    {
      answered: true,
      clockMs: 1_765_000_001_101,
      clockRead: "read",
      page: "agents",
      taskTime: { state: "unanswered" },
    },
    {
      answered: true,
      clockMs: 1_765_000_001_101,
      clockRead: "read",
      page: "spec",
      taskTime: { state: "missing" },
    },
  ],
  stalled: [{ clockMs: 1_765_000_000_000, page: "issue", readWallMs: 720_300, taskMs: 300_006 }],
  targetMs: 1_765_000_001_101,
  waitedMs: 600_012,
  what: "context.clock.runFor for ask.answered's settle",
  where: "ask.answered",
};
const busyStopped = judgeStop(
  {
    busy: busySettle,
    error: "busy settle: the readings it names",
    page: null,
    what: busySettle.what,
    where: busySettle.where,
  },
  ["issue", "inbox"],
  ["the load", "ask.answered", "the hidden step"],
  new Map<CrashWhere, StepCompletion>([["the load", { state: "completed" }]]),
  [],
  true
);

test("the verdict file reads a busy settle back as written, every probe and task-time read with it, and the run exits 1; it refuses a malformed one", () => {
  const named = busyStopped.breach;
  if (named === null) throw new Error("the busy settle's stop named no breach");
  const written = verdict({ breaches: [named], unknowns: busyStopped.unknowns });
  expect(written.unknowns.every((item) => item.busyOf !== undefined)).toBe(true);
  const read = readVerdict(JSON.stringify(written));
  expect(read).toEqual(written);
  expect(exitOf(read)).toBe(1);
  const report = reportLines(read);
  expect(report).toContain(
    "breach requests: issue ask.answered: busy settle: the readings it names, 1"
  );
  expect(report.at(-1)).toBe(
    "tab-work: a checked bound breaks; each UNKNOWN is a renderer crash or busy settle the run names (exit 1)"
  );
  const withBusy = (busy: unknown) =>
    JSON.stringify({ ...written, breaches: [{ ...named, busy }] });
  const noPage = withBusy({ ...busySettle, pages: [] });
  expect(() => readVerdict(noPage)).toThrow("breaches[0].busy.pages names no stalled page");
  const noClock = withBusy({ ...busySettle, stalled: [{ page: "issue" }] });
  expect(() => readVerdict(noClock)).toThrow(
    "breaches[0].busy.stalled[0].clockMs is no finite number"
  );
  const [probe] = busySettle.probes;
  const zeroRead = withBusy({ ...busySettle, probes: [{ ...probe, taskTime: { state: "zero" } }] });
  expect(() => readVerdict(zeroRead)).toThrow(
    "breaches[0].busy.probes[0].taskTime is no task-time read"
  );
  const [first] = written.unknowns;
  const napping = { ...first, busyOf: { ...first?.busyOf, where: "the nap" } };
  expect(() => readVerdict(JSON.stringify({ ...written, unknowns: [napping] }))).toThrow(
    'unknowns[0].busyOf.where names no step or class: "the nap"'
  );
});

const wentSilent = judgeLost(
  { cause: "silent", missed: "marker", page: "inbox", where: "comment.created" },
  ["the load", "the quiet step", "the calibration", "comment.created", "the hidden step"]
);

test("a run whose only UNKNOWNs are a silent tab's exits 2, printing each with the silence as its cause", () => {
  expect(wentSilent.breach).toBeNull();
  const run = verdict({ unknowns: wentSilent.unknowns });
  expect(exitOf(run)).toBe(2);
  const report = reportLines(run);
  const why = "the tab went silent at comment.created: it received no frame of the marker in 600 s";
  expect(report).toContain(`UNKNOWN requests: inbox comment.created: ${why}`);
  expect(report).toContain(`UNKNOWN hidden: inbox: ${why}`);
  expect(report).toContain(`UNKNOWN live: inbox: ${why}`);
  expect(report.at(-1)).toBe("tab-work: UNKNOWN (exit 2)");
  // A silence's UNKNOWN of a group left out of --check decides nothing, as any UNKNOWN of one.
  expect(exitOf(verdict({ checked: ["polls"], unknowns: wentSilent.unknowns }))).toBe(0);
});

test("a renderer crash the run names beside a tab that went silent exits 2", () => {
  const run = verdict({
    breaches: [crashed.breach],
    unknowns: [...crashed.unknowns, ...wentSilent.unknowns],
  });
  expect(exitOf(run)).toBe(2);
  expect(reportLines(run).at(-1)).toBe("tab-work: UNKNOWN (exit 2)");
  // Beside a breach of another tab as well.
  expect(exitOf(verdict({ breaches: [breach], unknowns: wentSilent.unknowns }))).toBe(2);
  // The verdict file reads the silence back as written, with no crash as its cause.
  expect(readVerdict(JSON.stringify(run))).toEqual(run);
  expect(
    readVerdict(JSON.stringify(run)).unknowns.filter((item) => item.crashOf === undefined)
  ).toEqual([...wentSilent.unknowns]);
});

const stoppedAnswering = judgeLost({ cause: "hung", page: "inbox", where: "comment.created" }, [
  "the load",
  "the quiet step",
  "the calibration",
  "comment.created",
  "the hidden step",
]);

test("a run whose only UNKNOWNs are a tab's whose renderer stopped answering exits 2, printing each with the hang as its cause", () => {
  expect(stoppedAnswering.breach).toBeNull();
  expect(stoppedAnswering.unknowns.filter((item) => item.crashOf !== undefined)).toEqual([]);
  const run = verdict({ unknowns: stoppedAnswering.unknowns });
  expect(exitOf(run)).toBe(2);
  const report = reportLines(run);
  const why = "the renderer stopped answering at comment.created";
  // The tab's line says so too: its `unknowns` hold the loss's `why`.
  expect(stoppedAnswering.why).toBe(why);
  expect(report).toContain(`UNKNOWN requests: inbox comment.created: ${why}`);
  expect(report).toContain(`UNKNOWN hidden: inbox: ${why}`);
  expect(report).toContain(`UNKNOWN live: inbox: ${why}`);
  expect(report.at(-1)).toBe("tab-work: UNKNOWN (exit 2)");
  // A hang's UNKNOWN of a group left out of --check decides nothing, as any UNKNOWN of one.
  expect(exitOf(verdict({ checked: ["polls"], unknowns: stoppedAnswering.unknowns }))).toBe(0);
});

test("a renderer crash the run names beside another tab whose renderer stopped answering exits 2", () => {
  const run = verdict({
    breaches: [crashed.breach],
    unknowns: [...crashed.unknowns, ...stoppedAnswering.unknowns],
  });
  expect(exitOf(run)).toBe(2);
  expect(reportLines(run).at(-1)).toBe("tab-work: UNKNOWN (exit 2)");
  // The verdict file reads the hang back as written, with no crash as its cause.
  expect(readVerdict(JSON.stringify(run))).toEqual(run);
  expect(
    readVerdict(JSON.stringify(run)).unknowns.filter((item) => item.crashOf === undefined)
  ).toEqual([...stoppedAnswering.unknowns]);
});

// A list read whose answers went uncounted (`judgeLists`): an UNKNOWN of `lists` that names its
// page and read. The board's crash is its cause only where the run had seen that crash when the
// answer went unread (`unreadAnswer`): the run then exits 1, as on the crash alone, and on every
// other uncounted answer it exits 2.
const BOARD_ISSUES = "GET /api/v1/issues?limit=200&project=P";
const ROSTER_200 = "GET /api/v1/agents?limit=200";
/** An answer the board's crash cut off, as the run takes it once it has seen the crash. */
const cutOffByCrash = unreadAnswer({
  cause: "crash",
  page: "board",
  where: "architecture.sync_failed",
  words: OOM,
});
/** An answer that went unread while the board was still read, before its crash. */
const lostBeforeCrash = unreadAnswer(undefined);
const ofBoard = (answer: ListAnswer): ListRead => ({
  ...answer,
  key: BOARD_ISSUES,
  page: "board",
});
/** The run of `reads` beside the losses `lost`, by default the board's crash alone. */
const listsRun = (reads: readonly ListRead[], lost: readonly LostJudgment[] = [crashed]) => {
  const verdicts = withCrashes([judgeLists(reads)], lost);
  return verdict({
    breaches: verdicts.flatMap((item) => item.breaches),
    unknowns: verdicts.flatMap((item) => item.unknowns),
  });
};

test("a list answer its page's crash cut off is that crash's UNKNOWN, naming the page and read, and the run exits 1", () => {
  const run = listsRun([
    ofBoard(cutOffByCrash),
    ofBoard({ itemsAnswered: 40 }),
    { itemsAnswered: 40, key: ROSTER_200, page: "agents" },
  ]);
  expect(exitOf(run)).toBe(1);
  const report = reportLines(run);
  expect(report).toContain(
    `UNKNOWN lists: board: the project's issues, which the board reads: 1 of 2 answers to ${BOARD_ISSUES} went uncounted: the renderer crashed at architecture.sync_failed before they were read`
  );
  expect(report.at(-1)).toBe(
    "tab-work: a checked bound breaks; each UNKNOWN is a renderer crash or busy settle the run names (exit 1)"
  );
});

test("a list answer that went uncounted for any cause but its own page's crash exits 2", () => {
  // With no crash in the run at all.
  const alone = judgeLists([{ itemsAnswered: null, key: ROSTER_200, page: "agents" }]);
  expect(exitOf(verdict({ unknowns: alone.unknowns }))).toBe(2);
  // Lost while the board was still read: its later crash is no cause of it.
  expect(exitOf(listsRun([ofBoard(lostBeforeCrash)]))).toBe(2);
  // Beside one the crash cut off, of the same read; and beside a counted one, which hides it not.
  expect(exitOf(listsRun([ofBoard(lostBeforeCrash), ofBoard(cutOffByCrash)]))).toBe(2);
  expect(exitOf(listsRun([ofBoard(lostBeforeCrash), ofBoard({ itemsAnswered: 40 })]))).toBe(2);
  // Another page's uncounted answer beside the board's crash.
  const ofAgents: ListRead = { itemsAnswered: null, key: ROSTER_200, page: "agents" };
  expect(exitOf(listsRun([ofBoard(cutOffByCrash), ofAgents]))).toBe(2);
  // An answer of a tab whose renderer stopped answering takes no cause, beside the board's crash.
  const INBOX_50 = "GET /api/v1/inbox?limit=50";
  const unanswered = unreadAnswer({ cause: "hung", page: "inbox", where: "comment.created" });
  const ofInbox: ListRead = { ...unanswered, key: INBOX_50, page: "inbox" };
  const hung = listsRun([ofBoard(cutOffByCrash), ofInbox], [crashed, stoppedAnswering]);
  expect(
    hung.unknowns.filter((item) => item.why.includes(INBOX_50)).map((item) => item.crashOf)
  ).toEqual([undefined]);
  expect(exitOf(hung)).toBe(2);
});

// A list answer of a tab still read when a busy settle stopped the run: where the stop cut it off
// unread (`unreadAnswer`), the settle is its cause, as it is of every other UNKNOWN the stop makes,
// and the run exits 1. An answer whose read failed before the stop has no cause: exit 2.
const INBOX_READ = "GET /api/v1/inbox?limit=50";
const ofInbox = (answer: ListAnswer): ListRead => ({ ...answer, key: INBOX_READ, page: "inbox" });
/** An answer the inbox had not read when the busy settle stopped the run. */
const cutOffByBusy = unreadAnswer(undefined, busySettle);

test("a list answer a busy settle's stop cut off unread is that settle's UNKNOWN, naming the page and read, and the run exits 1, beside a crash whose answer keeps its own cause", () => {
  const run = listsRun([ofInbox(cutOffByBusy), ofInbox({ itemsAnswered: 3 })], [busyStopped]);
  const ofRead = run.unknowns.filter((item) => item.why.includes(INBOX_READ));
  expect(ofRead.map((item) => [item.group, item.busyOf, item.crashOf])).toEqual([
    ["lists", { pages: ["issue"], what: busySettle.what, where: "ask.answered" }, undefined],
  ]);
  expect(exitOf(run)).toBe(1);
  const report = reportLines(run);
  expect(report).toContain(
    `UNKNOWN lists: inbox: the Inbox: 1 of 2 answers to ${INBOX_READ} went uncounted: a busy settle stopped the run at ask.answered during ${busySettle.what} before they were read`
  );
  expect(report.at(-1)).toBe(
    "tab-work: a checked bound breaks; each UNKNOWN is a renderer crash or busy settle the run names (exit 1)"
  );
  expect(readVerdict(JSON.stringify(run))).toEqual(run);
  // The board crashed before the stop: its answer keeps the crash as its one cause.
  const both = listsRun([ofBoard(cutOffByCrash), ofInbox(cutOffByBusy)], [crashed, busyStopped]);
  expect(
    both.unknowns
      .filter((item) => item.why.includes(BOARD_ISSUES))
      .map((item) => [item.crashOf, item.busyOf])
  ).toEqual([[{ page: "board", where: "architecture.sync_failed" }, undefined]]);
  expect(exitOf(both)).toBe(1);
});

test("a list answer whose read failed before a busy settle stopped the run takes no cause, and the run exits 2", () => {
  const failedBefore = ofInbox(unreadAnswer(undefined));
  const alone = listsRun([failedBefore], [busyStopped]);
  expect(
    alone.unknowns.filter((item) => item.why.includes(INBOX_READ)).map((item) => item.busyOf)
  ).toEqual([undefined]);
  expect(exitOf(alone)).toBe(2);
  expect(reportLines(alone).at(-1)).toBe("tab-work: UNKNOWN (exit 2)");
  // Beside one the stop cut off, of the same read.
  expect(exitOf(listsRun([failedBefore, ofInbox(cutOffByBusy)], [busyStopped]))).toBe(2);
});

test("the summary names each page's totals and each breach and UNKNOWN by name, then each checked group", () => {
  const summary = summaryBlock(
    [line("issue"), line("inbox")],
    [{ breaches: [breach], group: "requests", listedApart: [], unknowns: [] }],
    [unknown],
    ["requests"]
  );
  expect(summary[0]).toBe("tab-work summary");
  expect(summary).toContain(
    "issue: load 1 requests 9000 bytes; 1 classes 1 requests 700 bytes; /ws/live 1, /ws/doc 0"
  );
  expect(summary).toContain(
    "  breach requests (hook window): inbox ask.opened GET /api/v1/inbox: a request to a read that a published event did not change, 1"
  );
  expect(summary).toContain(`  UNKNOWN polls: issue: ${unknown.why}`);
  expect(summary).toContain("requests (checked): 1 breaches, 0 UNKNOWN");
});

// The `empty` shape prints no line, and the run's UNKNOWN of each page must still reach the summary,
// as must an UNKNOWN of any page the run printed no line of.
test("the summary prints each UNKNOWN of a page that has no line", () => {
  const why = "the shape holds no row";
  const pages = (["issue", "spec"] as const).map(
    (page): GroupUnknown => ({ classType: null, group: "run", page, why })
  );
  expect(summaryBlock([], [], pages, ["requests"])).toEqual([
    "tab-work summary",
    `  UNKNOWN run: issue: ${why}`,
    `  UNKNOWN run: spec: ${why}`,
  ]);
  // Where the page has a line, its UNKNOWN is printed under it, once.
  const printed = summaryBlock([line("issue")], [], pages, ["requests"]);
  expect(printed.filter((text) => text === `  UNKNOWN run: issue: ${why}`)).toHaveLength(1);
  expect(printed).toContain(`  UNKNOWN run: spec: ${why}`);
});

test("a line's hidden part holds each read once shown with its requests and their bytes", () => {
  const hidden: HiddenTab = {
    agentStreamsAtFiveMinutes: 0,
    changedWhileHidden: ["GET /api/v1/issues/SHAPE-1/comments"],
    page: "issue",
    readsAfterShow: [{ bytes: 812, key: "GET /api/v1/issues/SHAPE-1/comments", requests: 1 }],
    requestsWhileHidden: [],
    subscribedAtLoad: true,
    viewsAtFiveMinutes: 0,
  };
  const printed = formatLine({ ...line("issue"), hidden: hiddenPart(hidden) });
  expect(JSON.parse(printed.slice(LINE_PREFIX.length)).hidden).toEqual({
    agentStreamsAtFiveMinutes: 0,
    readsAfterShow: [{ bytes: 812, key: "GET /api/v1/issues/SHAPE-1/comments", requests: 1 }],
    requestsWhileHidden: [],
    viewsAtFiveMinutes: 0,
  });
});
