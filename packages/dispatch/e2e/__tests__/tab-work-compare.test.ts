import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import {
  type Breach,
  type BusySettle,
  broadRuleLines,
  type CrashWhere,
  type GroupUnknown,
  judgeCrash,
  judgeSettle,
  judgeStop,
  type SettleProbe,
  type TaskTimeRead,
} from "../tab-work/bounds";
import {
  breachIdentity,
  COMPARE_IDENTITY_RULE,
  compareBreaches,
  compareRunsLines,
  groupedBreachLines,
  groupedUnknownLines,
  normalizeRead,
  parseCompareArgs,
  singleRunLines,
} from "../tab-work/compare";
import { formatLine, LINE_PREFIX, type TabWorkLine } from "../tab-work/line";
import type { TabWorkPage } from "../tab-work/pages";
import { leftOutLines } from "../tab-work/reads";
import { readGitRun, readVerdict, type TabWorkRun, type TabWorkVerdict } from "../tab-work/report";
import { bounds, rowLimit, runBounded } from "./bounded-subprocess";
import { committed } from "./committed-tree";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const compareTool = fileURLToPath(new URL("../tools/tab-work-compare.ts", import.meta.url));

const directories = temporaryDirectories("tw-");

/** The `short` waits of one `readGitRun` that finds git: up to three git children, one after
 *  another, each bounded at `bounds.short`. A git binary that is missing starts none. */
const readGitRunWaits = ["short", "short", "short"] as const;

const pageLine = (
  page: TabWorkLine["page"],
  overrides: Partial<Pick<TabWorkLine, "entryChunk" | "entryChunkHash">> = {}
): TabWorkLine => ({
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
        {
          ended: "returned",
          waitedMs: 212.25,
          what: "context.clock.runFor for comment.created's flush",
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
  shape: "production",
  unknowns: [],
  ...overrides,
});

const sampleRun: TabWorkRun = {
  commit: "1234567890abcdef1234567890abcdef12345678",
  dirty: false,
  web: "head build",
};

const makeVerdict = (given: Partial<TabWorkVerdict> = {}): TabWorkVerdict => ({
  breaches: [],
  broadRules: broadRuleLines(),
  checked: ["requests", "polls"],
  leftOut: leftOutLines(),
  lines: [formatLine(pageLine("issue")), formatLine(pageLine("inbox"))],
  run: sampleRun,
  shape: "production",
  summary: [
    "tab-work summary",
    "requests (checked): 0 breaches, 0 UNKNOWN",
    "polls (checked): 0 breaches, 0 UNKNOWN",
  ],
  unknowns: [],
  verdictVersion: 2,
  ...given,
});

async function runCompareCli(argv: readonly string[]) {
  return runBounded({
    argv: ["bun", compareTool, ...argv],
    bound: "short",
    cwd: dispatchPackage,
    from: import.meta.url,
  });
}

test("normalizeRead replaces UUIDs and after=<digits> and preserves everything else", () => {
  expect(normalizeRead(null)).toBeNull();
  expect(
    normalizeRead(
      "GET /api/v1/asks/20df1482-76f9-41ec-9d11-dffddc8a6bb4?artifact=3E15F91C-879D-49A5-8D80-DD2FDE9410D9"
    )
  ).toBe("GET /api/v1/asks/<uuid>?artifact=<uuid>");
  expect(normalizeRead("GET /api/v1/issues/SHAPE-1/events?after=28&limit=1")).toBe(
    "GET /api/v1/issues/SHAPE-1/events?after=<n>&limit=1"
  );
  expect(normalizeRead("GET /api/v1/issues/SHAPE-1/events?limit=1&after=0")).toBe(
    "GET /api/v1/issues/SHAPE-1/events?limit=1&after=<n>"
  );
  expect(normalizeRead("GET /api/v1/inbox")).toBe("GET /api/v1/inbox");

  const baseBreach: Breach = {
    classType: "ask.opened",
    count: 1,
    group: "requests",
    hookWindow: true,
    page: "issue",
    read: "GET /api/v1/asks/11111111-2222-3333-4444-555555555555",
    why: "a request to a read that a published event did not change",
  };
  const sameDifferentUuid: Breach = {
    ...baseBreach,
    read: "GET /api/v1/asks/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
  };
  const differentWindowKind: Breach = { ...baseBreach, hookWindow: false };
  expect(breachIdentity(baseBreach)).toBe(breachIdentity(sameDifferentUuid));
  expect(breachIdentity(baseBreach)).not.toBe(breachIdentity(differentWindowKind));
});

test("groupedBreachLines groups by group, page, window kind, read and reason with classes on one line", () => {
  const breaches: Breach[] = [
    {
      classType: "ask.opened",
      count: 1,
      group: "requests",
      hookWindow: true,
      page: "inbox",
      read: "GET /api/v1/inbox",
      why: "a request to a read that a published event did not change",
    },
    {
      classType: "comment.created",
      count: 1,
      group: "requests",
      hookWindow: true,
      page: "inbox",
      read: "GET /api/v1/inbox",
      why: "a request to a read that a published event did not change",
    },
    {
      classType: "comment.created",
      count: 2,
      group: "requests",
      hookWindow: false,
      page: "inbox",
      read: "GET /api/v1/inbox",
      why: "a request to a read that the event did not change",
    },
    {
      classType: null,
      count: 2,
      group: "sign-in",
      hookWindow: false,
      page: null,
      read: null,
      why: "tab 1 when alice signs out: /auth/whoami requests",
    },
  ];
  expect(groupedBreachLines(breaches)).toEqual([
    "breach requests (hook window) inbox GET /api/v1/inbox: a request to a read that a published event did not change: ask.opened=1, comment.created=1",
    "breach requests inbox GET /api/v1/inbox: a request to a read that the event did not change: comment.created=2",
    "breach sign-in: tab 1 when alice signs out: /auth/whoami requests: 2",
  ]);
});

test("compareBreaches and compareRunsLines report only-in-each, count changes, and ignore UUID/after diffs", () => {
  const onlyInFirst: Breach = {
    classType: "comment.created",
    count: 1,
    group: "requests",
    hookWindow: false,
    page: "issue",
    read: "GET /api/v1/issues/SHAPE-1/comments",
    why: "a request to a read that the event did not change",
  };
  const onlyInOther: Breach = {
    classType: "issue.closed",
    count: 1,
    group: "requests",
    hookWindow: false,
    page: "inbox",
    read: "GET /api/v1/projects",
    why: "a request to a read that the event did not change",
  };
  const countChangeFirst: Breach = {
    classType: null,
    count: 19,
    group: "polls",
    hookWindow: false,
    page: "issue",
    read: "GET /api/v1/agents",
    why: "a request on a timer",
  };
  const countChangeOther: Breach = { ...countChangeFirst, count: 21 };
  const uuidEqualFirst: Breach = {
    classType: "ask.opened",
    count: 1,
    group: "requests",
    hookWindow: true,
    page: "issue",
    read: "GET /api/v1/asks/11111111-1111-1111-1111-111111111111",
    why: "a request to a read that a published event did not change",
  };
  const uuidEqualOther: Breach = {
    ...uuidEqualFirst,
    read: "GET /api/v1/asks/22222222-2222-2222-2222-222222222222",
  };
  const afterEqualFirst: Breach = {
    classType: "comment.edited",
    count: 2,
    group: "requests",
    hookWindow: false,
    page: "issue",
    read: "GET /api/v1/issues/SHAPE-1/events?after=41&limit=1",
    why: "more than one request to a new read",
  };
  const afterEqualOther: Breach = {
    ...afterEqualFirst,
    read: "GET /api/v1/issues/SHAPE-1/events?after=88&limit=1",
  };

  const first = makeVerdict({
    breaches: [onlyInFirst, countChangeFirst, uuidEqualFirst, afterEqualFirst],
  });
  const other = makeVerdict({
    breaches: [onlyInOther, countChangeOther, uuidEqualOther, afterEqualOther],
    run: {
      commit: "abcdef0123456789abcdef0123456789abcdef01",
      dirty: true,
      web: "/tmp/base-web/dist",
    },
  });

  const diff = compareBreaches(first.breaches, other.breaches);
  expect(diff.onlyInFirst).toEqual([onlyInFirst]);
  expect(diff.onlyInOther).toEqual([onlyInOther]);
  expect(diff.countDiffers).toEqual([{ first: countChangeFirst, other: countChangeOther }]);
  expect(diff.bothEqual).toHaveLength(2);

  const output = compareRunsLines("head/verdict.json", first, "base/verdict.json", other);
  expect(output[0]).toBe(COMPARE_IDENTITY_RULE);
  expect(output).toContain(`commit: ${sampleRun.commit} (clean)`);
  expect(output).toContain(`web: head build; entry /assets/index-a1.js (${"ab".repeat(32)})`);
  expect(output).toContain("shape: production; check: requests,polls; exit: 1");
  expect(output).toContain(
    "issue: load 1 requests 9000 bytes; 1 classes 1 requests 700 bytes; /ws/live 1, /ws/doc 0"
  );
  expect(output).toContain(
    `against: base/verdict.json; commit abcdef0123456789abcdef0123456789abcdef01 (dirty); web /tmp/base-web/dist; entry /assets/index-a1.js (${"ab".repeat(32)}); shape production; check requests,polls; exit 1`
  );
  expect(output).toContain("breaches only in this run (1):");
  expect(output).toContain(
    "  breach requests issue GET /api/v1/issues/SHAPE-1/comments: a request to a read that the event did not change: comment.created=1"
  );
  expect(output).toContain("breaches only in base/verdict.json (1):");
  expect(output).toContain(
    "  breach requests inbox GET /api/v1/projects: a request to a read that the event did not change: issue.closed=1"
  );
  expect(output).toContain("breaches in both runs whose count differs (1):");
  expect(output).toContain(
    "  breach polls issue GET /api/v1/agents: a request on a timer: this=19, against=21"
  );
  expect(output).toContain("breaches in both runs (3):");
  expect(output).toContain("  requests: 2");
  expect(output).toContain("  polls: 1 (0 equal, 1 count differs)");
  // The UUID-only and after-only matches are not reported as different.
  expect(output.join("\n")).not.toContain("11111111-1111-1111-1111-111111111111");
  expect(output.join("\n")).not.toContain("after=41");
});

/** The breach a run names for a busy settle that stopped it (`judgeSettle`, `judgeStop`): the call
 *  `what` at `where`, probed after `waitedMs` of wall time, with each tab of `stalled` stalled and
 *  that much task time spent since the settle's start, probed in that order. */
const busySettleBreach = (
  what: string,
  where: CrashWhere,
  waitedMs: number,
  stalled: readonly (readonly [page: TabWorkPage, taskMs: number])[]
): Breach => {
  const targetMs = 1_765_000_001_101;
  const startMs = 41_250;
  const started: TaskTimeRead = { answeredAtMs: 5_000, ms: startMs, state: "read" };
  const probes = stalled.map(
    ([page, taskMs]): SettleProbe => ({
      answered: true,
      clockMs: targetMs - 1_101,
      clockRead: "read",
      page,
      taskTime: { answeredAtMs: 725_300, ms: startMs + taskMs, state: "read" },
    })
  );
  const pages = probes.map((probe) => probe.page);
  const judged = judgeSettle({
    boundMs: 600_000,
    probes,
    starts: new Map(pages.map((page): [TabWorkPage, TaskTimeRead] => [page, started])),
    targetMs,
    waitedMs,
    what,
    where,
  });
  if (!judged.busy) throw new Error(`no busy settle: ${judged.why}`);
  const { breach } = judgeStop(
    { busy: judged.settle, error: judged.why, page: null, what, where },
    pages,
    [where],
    new Map(),
    [],
    false
  );
  if (breach === null) throw new Error("the busy settle's stop named no breach");
  return breach;
};

/** `first` and `other` pair as one breach in both runs of equal count, and neither run lists a
 *  breach of its own. */
const expectPaired = (first: Breach, other: Breach) => {
  const diff = compareBreaches([first], [other]);
  expect(diff.bothEqual).toEqual([first]);
  expect([diff.onlyInFirst, diff.onlyInOther, diff.countDiffers]).toEqual([[], [], []]);
  const output = compareRunsLines(
    "head/verdict.json",
    makeVerdict({ breaches: [first] }),
    "base/verdict.json",
    makeVerdict({ breaches: [other] })
  );
  expect(output).toContain("breaches only in this run: 0");
  expect(output).toContain("breaches only in base/verdict.json: 0");
  expect(output).toContain("breaches in both runs whose count differs: 0");
  expect(output).toContain("breaches in both runs (1):");
  expect(output).toContain("  requests: 1");
};

/** `first` and `other` do not pair: each is only in its own run. */
const expectApart = (first: Breach, other: Breach) => {
  const diff = compareBreaches([first], [other]);
  expect(diff.onlyInFirst).toEqual([first]);
  expect(diff.onlyInOther).toEqual([other]);
  expect([diff.bothEqual, diff.countDiffers]).toEqual([[], []]);
};

test("a busy settle in both runs pairs by its call, window and stalled pages in any order, whatever readings its reason holds; another call, window or set of pages does not pair", () => {
  const what = "context.clock.runFor for ask.answered's settle";
  const first = busySettleBreach(what, "ask.answered", 600_012.4, [
    ["issue", 300_106],
    ["inbox", 310_002],
  ]);
  const other = busySettleBreach(what, "ask.answered", 600_019.7, [
    ["inbox", 305_117],
    ["issue", 300_480],
  ]);
  // The two runs' reasons differ in their readings, and their stalled pages in order.
  expect(first.why).not.toBe(other.why);
  expect([first.busy?.pages, other.busy?.pages]).toEqual([
    ["issue", "inbox"],
    ["inbox", "issue"],
  ]);
  expectPaired(first, other);

  // Another step or class window, another call, or another set of stalled pages is another busy
  // settle, though it shares everything else.
  const settle = other.busy;
  if (settle === undefined) throw new Error("the busy settle's breach names no settle");
  const apart: BusySettle[] = [
    { ...settle, where: "comment.created" },
    { ...settle, what: "context.clock.runFor for comment.created's settle" },
    { ...settle, pages: ["inbox", "issue", "board"] },
  ];
  for (const busy of apart) expectApart(first, { ...other, busy });
});

test("a renderer crash in both runs pairs by its page, class and step or class window, whatever words Chromium gave; a crash in another step does not pair", () => {
  const steps: CrashWhere[] = [
    "the load",
    "the quiet step",
    "the calibration",
    "architecture.sync_failed",
    "comment.created",
    "the hidden step",
  ];
  const crashed = (where: CrashWhere, words: string | null): Breach =>
    judgeCrash({ page: "board", where, words }, steps).breach;
  const where: CrashWhere = "architecture.sync_failed";
  const first = crashed(where, "V8 javascript OOM (Scavenger: semi-space copy).");
  const other = crashed(
    where,
    "V8 javascript OOM (MarkCompactCollector: young object promotion failed)."
  );
  expect(first.why).not.toBe(other.why);
  expectPaired(first, other);

  // Two crashes of one page in two steps, where neither names a class, are two crashes.
  expectApart(crashed("the quiet step", null), crashed("the calibration", null));
});

test("compare retains known byte totals and prints UNKNOWN sizes instead of silently treating them as zero", () => {
  const page = pageLine("issue");
  const incomplete: TabWorkLine = {
    ...page,
    classes: page.classes.map((window) => ({
      ...window,
      reads: window.reads.map((read) => ({ ...read, requests: 3, unknownSizes: 2 })),
    })),
    load: { ...page.load, requests: 2, unknownSizes: 1 },
  };
  const verdict = makeVerdict({ lines: [formatLine(incomplete)] });
  const output = singleRunLines("incomplete/verdict.json", verdict);
  expect(output).toContain(
    "issue: load 2 requests 9000 bytes + UNKNOWN bytes of 1 requests; 1 classes 3 requests 700 bytes + UNKNOWN bytes of 2 requests; /ws/live 1, /ws/doc 0"
  );
});

test("a line's settle times change no total, and a line an earlier run wrote, which holds no settle times, reads and compares as before", () => {
  const page = pageLine("issue");
  // JSON leaves out a field whose value is undefined, as a line written before the field was.
  const earlier = `${LINE_PREFIX}${JSON.stringify({
    ...page,
    classes: page.classes.map((window) => ({ ...window, settles: undefined })),
  })}`;
  expect(earlier).not.toContain("settles");
  const withSettles = makeVerdict({ lines: [formatLine(page)] });
  const withoutSettles = makeVerdict({ lines: [earlier] });
  expect(singleRunLines("run/verdict.json", withoutSettles)).toEqual(
    singleRunLines("run/verdict.json", withSettles)
  );
  expect(
    compareRunsLines("earlier/verdict.json", withoutSettles, "head/verdict.json", withSettles)
  ).toEqual(
    compareRunsLines("earlier/verdict.json", withSettles, "head/verdict.json", withSettles)
  );
});

test("singleRunLines prints per-page entry chunks when pages disagree, plus UNKNOWNs in full", () => {
  const unknown: GroupUnknown = {
    classType: null,
    group: "polls",
    page: "issue",
    why: "the issue page made no GitHub read in the 5 minutes: its clock did not run",
  };
  const v = makeVerdict({
    lines: [
      formatLine(
        pageLine("issue", { entryChunk: "/assets/a.js", entryChunkHash: "11".repeat(32) })
      ),
      formatLine(
        pageLine("inbox", { entryChunk: "/assets/b.js", entryChunkHash: "22".repeat(32) })
      ),
    ],
    unknowns: [unknown],
  });
  const lines = singleRunLines("run/verdict.json", v);
  expect(lines).toContain("web: head build");
  expect(lines).toContain(`  issue: entry /assets/a.js (${"11".repeat(32)})`);
  expect(lines).toContain(`  inbox: entry /assets/b.js (${"22".repeat(32)})`);
  expect(lines).toContain("shape: production; check: requests,polls; exit: 2");
  expect(lines).toContain("unknowns (1), grouped:");
  expect(lines).toContain(`  UNKNOWN polls: issue: ${unknown.why}`);
});

test("version 1 verdict without run reads back and compares with commit printed as unknown", () => {
  const v1Raw = {
    breaches: [
      {
        classType: "ask.opened",
        count: 1,
        group: "requests",
        hookWindow: true,
        page: "inbox",
        read: "GET /api/v1/inbox",
        why: "a request to a read that a published event did not change",
      },
    ],
    broadRules: broadRuleLines(),
    checked: ["requests"],
    leftOut: leftOutLines(),
    lines: [formatLine(pageLine("inbox"))],
    shape: "ci",
    summary: ["tab-work summary", "requests (checked): 1 breaches, 0 UNKNOWN"],
    unknowns: [],
    verdictVersion: 1,
  };
  const parsedV1 = readVerdict(JSON.stringify(v1Raw));
  expect(parsedV1.verdictVersion).toBe(1);
  expect(parsedV1.run).toBeUndefined();

  const single = singleRunLines("old/verdict.json", parsedV1);
  expect(single).toContain("commit: unknown");
  expect(single).toContain(`web: unknown; entry /assets/index-a1.js (${"ab".repeat(32)})`);

  const compared = compareRunsLines(
    "old/verdict.json",
    parsedV1,
    "head/verdict.json",
    makeVerdict()
  );
  expect(compared[0]).toBe(COMPARE_IDENTITY_RULE);
  expect(compared).toContain("commit: unknown");

  // Version 2 without run is refused.
  expect(() => readVerdict(JSON.stringify({ ...v1Raw, verdictVersion: 2 }))).toThrow(
    "version 2 names no run"
  );
  // Version 2 with run round-trips.
  const v2 = makeVerdict();
  expect(readVerdict(JSON.stringify(v2))).toEqual(v2);
});

test(
  "readGitRun reports commit and dirty state, and falls back to unknown when git is missing",
  async () => {
    const missingGit = readGitRun(
      dispatchPackage,
      "head build",
      "/nonexistent/git-binary-12345",
      bounds.short
    );
    expect(missingGit).toEqual({ commit: "unknown", dirty: "unknown", web: "head build" });

    const outsideRepo = directories();
    expect(readGitRun(outsideRepo, "/some/web", "git", bounds.short)).toEqual({
      commit: "unknown",
      dirty: "unknown",
      web: "/some/web",
    });

    const repo = await committed(directories, { "file.txt": "hello\n" });
    const head = await runBounded({
      argv: ["git", "rev-parse", "HEAD"],
      bound: "short",
      cwd: repo,
      from: import.meta.url,
    });
    expect(head.code).toBe(0);
    const sha = head.stdout.trim();
    expect(readGitRun(repo, "head build", "git", bounds.short)).toEqual({
      commit: sha,
      dirty: false,
      web: "head build",
    });

    writeFileSync(join(repo, "file.txt"), "changed\n");
    expect(readGitRun(repo, "/custom/dist", "git", bounds.short)).toEqual({
      commit: sha,
      dirty: true,
      web: "/custom/dist",
    });
  },
  // The missing binary starts no child. Then, one after another: the outside read's git children,
  // the committed tree's three and the rev-parse, and each read of the repository's.
  rowLimit(
    ...readGitRunWaits,
    "short",
    "short",
    "short",
    "short",
    ...readGitRunWaits,
    ...readGitRunWaits
  )
);

test(
  "readGitRun reports unknown in a directory of no repository, whatever repository GIT_DIR names",
  async () => {
    const repo = await committed(directories, { "file.txt": "hello\n" });
    const outsideRepo = directories();
    const restore = captureEnvironment(["GIT_DIR"]);
    try {
      process.env.GIT_DIR = join(repo, ".git");
      expect(readGitRun(repo, "head build", "git", bounds.short)).toEqual({
        commit: expect.stringMatching(/^[0-9a-f]{40,64}$/),
        dirty: false,
        web: "head build",
      });
      expect(readGitRun(outsideRepo, "head build", "git", bounds.short)).toEqual({
        commit: "unknown",
        dirty: "unknown",
        web: "head build",
      });
    } finally {
      restore();
    }
  },
  // The committed tree's three git children, then each of the two reads.
  rowLimit("short", "short", "short", ...readGitRunWaits, ...readGitRunWaits)
);

test("parseCompareArgs reads positional and optional --against and refuses bad invocations", () => {
  expect(parseCompareArgs(["a/verdict.json"])).toEqual({
    args: { against: null, file: "a/verdict.json" },
    parsed: true,
  });
  expect(parseCompareArgs(["a/verdict.json", "--against", "b/verdict.json"])).toEqual({
    args: { against: "b/verdict.json", file: "a/verdict.json" },
    parsed: true,
  });
  expect(parseCompareArgs(["--against=b/verdict.json", "a/verdict.json"])).toEqual({
    args: { against: "b/verdict.json", file: "a/verdict.json" },
    parsed: true,
  });
  expect(parseCompareArgs([]).parsed).toBe(false);
  expect(parseCompareArgs(["a.json", "--against"]).parsed).toBe(false);
  expect(parseCompareArgs(["a.json", "--bogus"]).parsed).toBe(false);
  expect(parseCompareArgs(["a.json", "b.json"]).parsed).toBe(false);
});

test(
  "CLI exits 2 with UNKNOWN for missing file, non-verdict file, and empty lines; exits 0 on valid runs",
  async () => {
    const dir = directories();
    const missing = join(dir, "nope.json");
    const missingResult = await runCompareCli([missing]);
    expect(missingResult.code).toBe(2);
    expect(missingResult.stderr).toContain("UNKNOWN:");

    const notVerdict = join(dir, "bad.json");
    writeFileSync(notVerdict, JSON.stringify({ hello: "world" }));
    const badResult = await runCompareCli([notVerdict]);
    expect(badResult.code).toBe(2);
    expect(badResult.stderr).toContain("UNKNOWN:");

    const emptyLines = join(dir, "empty.json");
    writeFileSync(emptyLines, JSON.stringify(makeVerdict({ lines: [] })));
    const emptyResult = await runCompareCli([emptyLines]);
    expect(emptyResult.code).toBe(2);
    expect(emptyResult.stderr).toContain("UNKNOWN:");
    expect(emptyResult.stderr).toContain("no page line");

    const validA = join(dir, "a.json");
    const validB = join(dir, "b.json");
    writeFileSync(validA, JSON.stringify(makeVerdict()));
    writeFileSync(validB, JSON.stringify(makeVerdict()));

    const singleResult = await runCompareCli([validA]);
    expect(singleResult.code).toBe(0);
    expect(singleResult.stdout).toContain(`commit: ${sampleRun.commit} (clean)`);

    const compareResult = await runCompareCli([validA, "--against", validB]);
    expect(compareResult.code).toBe(0);
    expect(compareResult.stdout.split("\n")[0]).toBe(COMPARE_IDENTITY_RULE);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test("a crashed tab's UNKNOWNs print as one line naming every class it could not measure", () => {
  const crashed = (classType: string | null, group: "requests" | "live" = "requests") => ({
    classType,
    group,
    page: "board" as const,
    why: "the renderer crashed at architecture.sync_failed",
  });
  const lines = groupedUnknownLines([
    crashed("architecture.sync_failed"),
    crashed("architecture.synced"),
    crashed(null, "live"),
    { classType: "ask.opened", group: "requests", page: "inbox", why: "the page made no request" },
  ] as Parameters<typeof groupedUnknownLines>[0]);
  expect(lines).toEqual([
    "UNKNOWN requests: board: the renderer crashed at architecture.sync_failed: architecture.sync_failed, architecture.synced",
    "UNKNOWN live: board: the renderer crashed at architecture.sync_failed",
    "UNKNOWN requests: inbox: the page made no request: ask.opened",
  ]);
});
