import { expect, test } from "bun:test";

import {
  type Breach,
  broadRuleLines,
  type GroupUnknown,
  type HiddenTab,
  judgeSockets,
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
// breaches, then the UNKNOWNs; and its exit, 2 when any checked page, class or group is UNKNOWN,
// else 1 when any checked bound breaks, else 0.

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
