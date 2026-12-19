import { describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { matchAbsentLines, matchOwedLines } from "../tools/excerpt-log-lines";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { capturedEntry, stderrLine, withValues } from "./production-look-fixture";

const COMMENT_EVENT = "dispatch: a graph excerpt's cut holds the task form's empty comment";
const MISS_EVENT =
  "dispatch: a graph excerpt keeps the task form's empty comment with no whole text to decide it";

/** A report of one row whose evidence owes, for each of `reads`, a comment event and a miss of
 *  its cause for its node, or, where its cause is null, no miss, which it names absent. */
function report(...reads: readonly { node: string; cause: string | null }[]): unknown {
  const evidence = reads.map(({ cause, node }) => ({
    owed_log: {
      absent: cause === null ? [MISS_EVENT] : [],
      cause,
      events: {
        comment: { attrs: { comments: 1, hidden: 0 }, message: COMMENT_EVENT },
        miss: cause === null ? null : { attrs: { cause, comments: 1 }, message: MISS_EVENT },
      },
      excerpt: "a cut",
      reads: [{ node }],
    },
  }));
  return evidenceReport(evidence);
}

function evidenceReport(evidence: unknown, title = "task drawing/excerpt-kept") {
  const body = Buffer.from(JSON.stringify(evidence)).toString("base64");
  return {
    suites: [
      {
        specs: [
          {
            tests: [{ results: [{ attachments: [{ body, contentType: "application/json" }] }] }],
            title,
          },
        ],
      },
    ],
  };
}

const node = "DRAW/keptcuts-md#41d36d7b";
const log = [
  "  ✓  1 [chromium] › e2e/task-comment-drawing.e2e.ts › a row",
  `time=2026-12-12T23:21:24.859Z level=INFO msg="${COMMENT_EVENT}" node_kind=block node=${node} comments=1 hidden=0`,
  `time=2026-12-12T23:21:24.859Z level=INFO msg="${MISS_EVENT}" cause="no proven whole text" node_kind=block node=${node} comments=1`,
].join("\n");

describe("matchOwedLines", () => {
  test("finds the server's own line of each owed event of the node", () => {
    const matched = matchOwedLines(report({ cause: "no proven whole text", node }), log);
    expect(matched.map(({ lines, owed }) => [owed.message, lines.length])).toEqual([
      [COMMENT_EVENT, 1],
      [MISS_EVENT, 1],
    ]);
  });

  test("leaves an owed miss unlogged where the server logged another cause or another node", () => {
    const otherCause = matchOwedLines(report({ cause: "gone source", node }), log);
    expect(otherCause.find(({ owed }) => owed.message === MISS_EVENT)?.lines).toEqual([]);
    const other = report({ cause: "no proven whole text", node: "DRAW/keptcuts-md#other" });
    expect(matchOwedLines(other, log).every(({ lines }) => lines.length === 0)).toBe(true);
  });
});

describe("matchAbsentLines", () => {
  test("names the miss line of a node no read owes a miss for, and none where the node logged none", () => {
    const spurious = matchAbsentLines(report({ cause: null, node }), log);
    expect(spurious.map(({ lines, message }) => [message, lines.length])).toEqual([
      [MISS_EVENT, 1],
    ]);
    const quiet = matchAbsentLines(report({ cause: null, node: "DRAW/keptcuts-md#other" }), log);
    expect(quiet.map(({ lines, nodes }) => [nodes, lines])).toEqual([
      [["DRAW/keptcuts-md#other"], []],
    ]);
  });

  test("leaves out a node another read of the report owes the event for", () => {
    const owedElsewhere = report({ cause: null, node }, { cause: "no proven whole text", node });
    expect(matchAbsentLines(owedElsewhere, log)).toEqual([
      {
        excerpt: "a cut",
        lines: [],
        message: MISS_EVENT,
        nodes: [],
        row: "task drawing/excerpt-kept",
      },
    ]);
  });
});

/** The line `logging.NewCloudHandler` wrote for an excerpt event: the event's entry of the
 *  fixture (`capturedEntry`, rendered from `logExcerptComments`' own message and attributes
 *  through the handler) at `time`, with `attrs` set, as the server writes it to stderr. */
function jsonLine(time: string, message: string, attrs: Record<string, string | number>): string {
  return stderrLine(withValues(capturedEntry(message), { time, ...attrs }));
}

describe("the JSON form of this tree's server, beside the text form of a pinned build", () => {
  // The fixture's two events are this node's, at the instants of the text lines above.
  const jsonLog = [
    "  ✓  1 [chromium] › e2e/task-comment-drawing.e2e.ts › a row",
    stderrLine(capturedEntry(COMMENT_EVENT)),
    stderrLine(capturedEntry(MISS_EVENT)),
  ];

  test("finds the server's own JSON line of each owed event of the node", () => {
    const matched = matchOwedLines(
      report({ cause: "no proven whole text", node }),
      jsonLog.join("\n")
    );
    expect(matched.map(({ lines, owed }) => [owed.message, lines])).toEqual([
      [COMMENT_EVENT, [jsonLog[1]]],
      [MISS_EVENT, [jsonLog[2]]],
    ]);
  });

  test("names the JSON miss line of a node no read owes a miss for", () => {
    const spurious = matchAbsentLines(report({ cause: null, node }), jsonLog.join("\n"));
    expect(spurious.map(({ lines, message }) => [message, lines])).toEqual([
      [MISS_EVENT, [jsonLog[2]]],
    ]);
  });

  test("reads a log that holds both forms, one line of each", () => {
    const mixed = [log.split("\n")[1], jsonLog[2]].join("\n");
    const matched = matchOwedLines(report({ cause: "no proven whole text", node }), mixed);
    expect(matched.map(({ lines, owed }) => [owed.message, lines.length])).toEqual([
      [COMMENT_EVENT, 1],
      [MISS_EVENT, 1],
    ]);
  });

  test("attributes each body read's JSON record by its time, which is the instant itself", () => {
    const records = [
      { at: bodyNode, time: "2026-12-12T23:21:24.859301442Z" },
      { at: bodyNode, time: "2026-12-12T23:21:25.859301442Z" },
      { at: otherBodyNode, time: "2026-12-12T23:21:26.859301442Z" },
    ].map(({ at, time }) =>
      jsonLine(time, COMMENT_EVENT, { node_kind: "block", node: at, comments: 2, hidden: 0 })
    );
    const matched = matchOwedLines(evidenceReport(bodyEvidence), records.join("\n"));
    expect(matched.map(({ ambiguous, lines }) => ({ ambiguous, lines }))).toEqual(
      records.map((line) => ({ ambiguous: [], lines: [line] }))
    );
  });
});

const bodyNode = "comment/9c4b682b#b1";
const otherBodyNode = "comment/c42ada09#b1";
const bodyEvidence = {
  owed_log: {
    absent: [MISS_EVENT],
    events: {
      comment: { attrs: { comments: 2, hidden: 0 }, message: COMMENT_EVENT },
      miss: null,
    },
    excerpt: "a comment block",
    per_read: true,
    reads: [
      {
        endedAtMs: Date.parse("2026-12-12T23:21:24.999Z"),
        kind: null,
        node: bodyNode,
        node_kind: "block",
        requestId: "read-1",
        startedAt: "2026-12-12T23:21:24.000Z",
        startedAtMs: Date.parse("2026-12-12T23:21:24.000Z"),
        to: "dispatch://DRAW/artifact/target.md",
      },
      {
        endedAtMs: Date.parse("2026-12-12T23:21:25.999Z"),
        kind: null,
        node: bodyNode,
        node_kind: "block",
        requestId: "read-2",
        startedAt: "2026-12-12T23:21:25.000Z",
        startedAtMs: Date.parse("2026-12-12T23:21:25.000Z"),
        to: "dispatch://DRAW/artifact/target.md",
      },
      {
        endedAtMs: Date.parse("2026-12-12T23:21:26.999Z"),
        kind: "part_of",
        node: otherBodyNode,
        node_kind: "block",
        requestId: "read-3",
        startedAt: "2026-12-12T23:21:26.000Z",
        startedAtMs: Date.parse("2026-12-12T23:21:26.000Z"),
        to: "dispatch://DRAW-1/comment/c42ada09",
      },
    ],
  },
};
const bodyLines = [
  `time=2026-12-12T23:21:24.859Z level=INFO msg="${COMMENT_EVENT}" node_kind=block node=${bodyNode} comments=2 hidden=0`,
  `time=2026-12-12T23:21:25.859Z level=INFO msg="${COMMENT_EVENT}" node_kind=block node=${bodyNode} comments=2 hidden=0`,
  `time=2026-12-12T23:21:26.859Z level=INFO msg="${COMMENT_EVENT}" node_kind=block node=${otherBodyNode} comments=2 hidden=0`,
] as const;

type BodyRead = (typeof bodyEvidence.owed_log.reads)[number];

function withReads(reads: readonly Partial<BodyRead>[]) {
  return { owed_log: { ...bodyEvidence.owed_log, reads } };
}

function separateRows(...evidence: unknown[]) {
  return {
    suites: evidence.flatMap((value, index) => evidenceReport(value, `row ${index + 1}`).suites),
  };
}

interface StoredLines {
  owed: {
    expected?: number;
    nodes: string[];
    lines: string[];
    reads?: BodyRead[];
    records: { lineNumber: number; line: string }[];
    ambiguous?: {
      lineNumber: number;
      line: string;
      candidates: { requestId?: string }[];
    }[];
    problems?: string[];
    owed: { attrs: Record<string, unknown> };
  }[];
  absent: { lines: string[] }[];
}

async function checkStoredLines(report: unknown, lines: readonly string[]) {
  const scratch = mkdtempSync(join(tmpdir(), "excerpt-log-lines-"));
  try {
    const reportPath = join(scratch, "report.json");
    const logPath = join(scratch, "server.log");
    const outPath = join(scratch, "lines.json");
    writeFileSync(reportPath, JSON.stringify(report));
    writeFileSync(logPath, lines.join("\n"));
    const result = await runBounded({
      argv: [
        process.execPath,
        fileURLToPath(new URL("../tools/excerpt-log-lines.ts", import.meta.url)),
        "--report",
        reportPath,
        "--log",
        logPath,
        "--out",
        outPath,
        "--require-events",
      ],
      bound: "short",
      from: import.meta.url,
    });
    return { ...result, stored: JSON.parse(readFileSync(outPath, "utf8")) as StoredLines };
  } finally {
    rmSync(scratch, { force: true, recursive: true });
  }
}

describe("body excerpt request attribution", () => {
  test("deduplicates copied requests and exposes each request's own physical server record", () => {
    const copied = JSON.parse(JSON.stringify(bodyEvidence));
    const repeated = separateRows([bodyEvidence, { reference: copied }], copied);
    const seedLine = bodyLines[0].replace("23:21:24.859Z", "23:21:23.859Z");
    const matched = matchOwedLines(repeated, [seedLine, ...bodyLines].join("\n"));
    expect(
      matched.map(({ expected, lines, nodes, reads }) => ({ expected, lines, nodes, reads }))
    ).toEqual([
      {
        expected: 1,
        lines: [bodyLines[0]],
        nodes: [bodyNode],
        reads: [bodyEvidence.owed_log.reads[0]],
      },
      {
        expected: 1,
        lines: [bodyLines[1]],
        nodes: [bodyNode],
        reads: [bodyEvidence.owed_log.reads[1]],
      },
      {
        expected: 1,
        lines: [bodyLines[2]],
        nodes: [otherBodyNode],
        reads: [bodyEvidence.owed_log.reads[2]],
      },
    ]);
  });

  test("still forbids both events for a no-comment cut", () => {
    const quiet = evidenceReport({
      owed_log: {
        ...bodyEvidence.owed_log,
        absent: [COMMENT_EVENT, MISS_EVENT],
        events: "none: the cut holds no comment",
        reads: [bodyEvidence.owed_log.reads[0]],
      },
    });
    expect(matchOwedLines(quiet, bodyLines[0])).toEqual([]);
    expect(matchAbsentLines(quiet, "").map(({ lines }) => lines)).toEqual([[], []]);
    expect(
      matchAbsentLines(quiet, bodyLines[0]).map(({ lines, message }) => ({ lines, message }))
    ).toEqual([
      { lines: [bodyLines[0]], message: COMMENT_EVENT },
      { lines: [], message: MISS_EVENT },
    ]);
  });

  test.each([
    { code: 0, lines: [...bodyLines], name: "one event in each observed request interval" },
    { code: 1, lines: [bodyLines[0], bodyLines[2]], name: "a missing repeated read" },
    {
      code: 1,
      lines: [bodyLines[0], bodyLines[0], bodyLines[2]],
      name: "duplicate first-read records and a missing second-read record",
    },
    { code: 1, lines: [...bodyLines, bodyLines[0]], name: "a duplicated body event" },
    {
      code: 1,
      lines: [bodyLines[0], bodyLines[1], bodyLines[1]],
      name: "the right total on the wrong nodes",
    },
    {
      code: 1,
      lines: [bodyLines[0], bodyLines[1], bodyLines[2].replace(otherBodyNode, "comment/other#b1")],
      name: "another node's event",
    },
    {
      code: 1,
      lines: [
        bodyLines[0],
        bodyLines[1],
        bodyLines[2].replace("node_kind=block", "node_kind=comment"),
      ],
      name: "the wrong node kind",
    },
    {
      code: 1,
      lines: [bodyLines[0], bodyLines[1], bodyLines[2].replace("comments=2", "comments=1")],
      name: "the wrong literal comment count",
    },
    {
      code: 1,
      lines: [bodyLines[0], bodyLines[1], bodyLines[2].replace("hidden=0", "hidden=2")],
      name: "task-form classification hides in body mode",
    },
    {
      code: 1,
      lines: [...bodyLines, bodyLines[0].replace("hidden=0", "hidden=1")],
      name: "an extra event with disagreeing attributes",
    },
    {
      code: 1,
      lines: [
        ...bodyLines,
        `time=2026-12-12T23:21:26.859Z level=INFO msg="${MISS_EVENT}" cause="no proven whole text" node_kind=block node=${otherBodyNode} comments=2`,
      ],
      name: "a spurious body miss",
    },
    { code: 1, lines: [], name: "no body events" },
  ])(
    "the stored-line checker judges $name",
    async ({ code, lines }) => {
      const copied = JSON.parse(JSON.stringify(bodyEvidence));
      const result = await checkStoredLines(evidenceReport([bodyEvidence, copied]), lines);
      expect(result.code, result.stderr + result.stdout).toBe(code);
      expect(
        result.stored.owed.map(({ expected, nodes, reads }) => ({
          expected,
          nodes,
          requests: reads?.map(({ requestId }) => requestId),
        }))
      ).toEqual([
        { expected: 1, nodes: [bodyNode], requests: ["read-1"] },
        { expected: 1, nodes: [bodyNode], requests: ["read-2"] },
        { expected: 1, nodes: [otherBodyNode], requests: ["read-3"] },
      ]);
      expect(result.stored.owed.map(({ owed }) => owed.attrs)).toEqual([
        { comments: 2, hidden: 0, node: bodyNode, node_kind: "block" },
        { comments: 2, hidden: 0, node: bodyNode, node_kind: "block" },
        { comments: 2, hidden: 0, node: otherBodyNode, node_kind: "block" },
      ]);
      if (code === 0) {
        expect(
          result.stored.owed.map(({ records }) =>
            records.map(({ lineNumber, line }) => ({
              line,
              lineNumber,
            }))
          )
        ).toEqual(bodyLines.map((line, index) => [{ line, lineNumber: index + 1 }]));
      }
    },
    rowLimit("short")
  );

  const first = bodyEvidence.owed_log.reads[0];
  const second = bodyEvidence.owed_log.reads[1];
  const sameInterval = { ...first, requestId: "another-actual-read" };
  const atBoundary = bodyLines[1].replace("25.859Z", "25.000Z");
  const adjacent = [{ ...first, endedAtMs: second.startedAtMs }, second];
  const overlapping = [
    first,
    { ...second, startedAt: "2026-12-12T23:21:24.800Z", startedAtMs: first.startedAtMs + 800 },
  ];
  const submillisecond = [
    { ...first, startedAtMs: first.startedAtMs + 0.1, endedAtMs: first.startedAtMs + 0.4 },
    { ...sameInterval, startedAtMs: first.startedAtMs + 0.5, endedAtMs: first.startedAtMs + 0.8 },
  ];

  test.each([
    {
      code: 0,
      evidence: separateRows(withReads([first]), withReads([second])),
      lines: [bodyLines[0], bodyLines[1]],
      name: "distinct groups with one unambiguous event in each interval",
    },
    {
      code: 0,
      evidence: evidenceReport({
        owed_log: {
          ...bodyEvidence.owed_log,
          per_read: undefined,
          reads: [{ node: bodyNode }],
        },
      }),
      lines: [bodyLines[0]],
      name: "legacy non-per-read evidence without request metadata",
    },
    {
      code: 1,
      evidence: separateRows(withReads([first]), {
        owed_log: {
          ...bodyEvidence.owed_log,
          per_read: undefined,
          reads: [{ node: bodyNode }],
        },
      }),
      lines: [bodyLines[0]],
      name: "one record claimed by both request-local and legacy groups",
    },
    {
      code: 1,
      evidence: separateRows(withReads([first]), withReads([sameInterval])),
      lines: [bodyLines[0]],
      name: "one physical record claimed by distinct groups",
    },
    {
      code: 1,
      evidence: evidenceReport(withReads([first, sameInterval])),
      lines: [bodyLines[0], bodyLines[0]],
      name: "equal request intervals even with two physical records",
    },
    {
      code: 1,
      evidence: evidenceReport(withReads(overlapping)),
      lines: [bodyLines[0], bodyLines[1]],
      name: "an event in overlapping request intervals",
    },
    {
      code: 0,
      evidence: evidenceReport(withReads(overlapping)),
      lines: [bodyLines[0].replace("24.859Z", "24.500Z"), bodyLines[1]],
      name: "overlapping requests with individually unambiguous events",
    },
    {
      code: 0,
      evidence: evidenceReport(withReads(adjacent)),
      lines: [bodyLines[0], bodyLines[1]],
      name: "adjacent intervals with interior events",
    },
    {
      code: 1,
      evidence: evidenceReport(withReads(adjacent)),
      lines: [bodyLines[0], atBoundary],
      name: "an event on the shared adjacent boundary",
    },
    {
      code: 1,
      evidence: evidenceReport(withReads(submillisecond)),
      lines: [atBoundary.replace("25.000Z", "24.000Z"), atBoundary.replace("25.000Z", "24.000Z")],
      name: "distinct same-millisecond reads unresolved by millisecond log precision",
    },
    {
      code: 0,
      evidence: evidenceReport(withReads(submillisecond)),
      lines: [
        bodyLines[0].replace("24.859Z", "24.000200Z"),
        bodyLines[0].replace("24.859Z", "24.000600Z"),
      ],
      name: "same-millisecond reads resolved by finer log precision",
    },
    {
      code: 1,
      evidence: evidenceReport(withReads([{ ...first, startedAtMs: first.startedAtMs + 859.5 }])),
      lines: [bodyLines[0]],
      name: "a timestamp bucket that straddles the request start",
    },
    {
      code: 1,
      evidence: evidenceReport(withReads([{ ...first, endedAtMs: first.startedAtMs + 859.5 }])),
      lines: [bodyLines[0]],
      name: "a timestamp bucket that straddles the request end",
    },
    {
      code: 0,
      evidence: separateRows(withReads([first]), JSON.parse(JSON.stringify(withReads([first])))),
      lines: [bodyLines[0]],
      name: "copied evidence of the same captured request across groups",
    },
    {
      code: 1,
      evidence: evidenceReport([
        withReads([first]),
        withReads([{ ...first, endedAtMs: first.endedAtMs + 1000 }]),
      ]),
      lines: [bodyLines[0]],
      name: "conflicting intervals under a copied request identity",
    },
    {
      code: 1,
      evidence: evidenceReport(withReads([{ ...first, endedAtMs: undefined }])),
      lines: [bodyLines[0]],
      name: "per-read evidence without an observed end",
    },
    {
      code: 1,
      evidence: evidenceReport(withReads([{ ...first, requestId: undefined }])),
      lines: [bodyLines[0]],
      name: "per-read evidence without a captured request identity",
    },
    {
      code: 1,
      evidence: evidenceReport(withReads([first])),
      lines: [bodyLines[0], bodyLines[0].replace("24.859Z", "not-a-time")],
      name: "an event with an unreadable timestamp",
    },
  ])(
    "the CLI handles $name",
    async ({ code, evidence, lines }) => {
      const result = await checkStoredLines(evidence, lines);
      expect(result.code, result.stderr + result.stdout).toBe(code);
      const records = result.stored.owed.flatMap(({ records }) => records);
      expect(new Set(records.map(({ lineNumber }) => lineNumber)).size).toBe(records.length);
      if (code === 0) {
        expect<readonly string[]>(result.stored.owed.flatMap(({ lines }) => lines)).toEqual(lines);
      }
    },
    rowLimit("short")
  );

  test(
    "stored ambiguity identifies the physical record and every competing request",
    async () => {
      const result = await checkStoredLines(
        separateRows(withReads([first]), withReads([sameInterval])),
        [bodyLines[0]]
      );
      expect(result.code, result.stderr + result.stdout).toBe(1);
      expect(
        result.stored.owed.map(({ lines, reads, ambiguous }) => ({
          lines,
          request: reads?.[0].requestId,
          ambiguous: ambiguous?.map(({ lineNumber, line, candidates }) => ({
            line,
            lineNumber,
            requests: candidates.map(({ requestId }) => requestId),
          })),
        }))
      ).toEqual([
        {
          ambiguous: [
            { line: bodyLines[0], lineNumber: 1, requests: ["read-1", "another-actual-read"] },
          ],
          lines: [],
          request: "read-1",
        },
        {
          ambiguous: [
            { line: bodyLines[0], lineNumber: 1, requests: ["read-1", "another-actual-read"] },
          ],
          lines: [],
          request: "another-actual-read",
        },
      ]);
    },
    rowLimit("short")
  );

  test("a body read's node logs an absent event nowhere in the run that no read owes it", () => {
    const missBefore = bodyLines[0]
      .replace(COMMENT_EVENT, MISS_EVENT)
      .replace("24.859Z", "23.859Z");
    const missAfter = bodyLines[0].replace(COMMENT_EVENT, MISS_EVENT).replace("24.859Z", "25.859Z");
    expect(
      matchAbsentLines(evidenceReport(withReads([first])), [missBefore, missAfter].join("\n")).map(
        ({ lines }) => lines
      )
    ).toEqual([[missBefore, missAfter]]);
  });

  test(
    "a miss owed elsewhere excuses no body miss inside this request, only outside it",
    async () => {
      const miss = bodyLines[0].replace(COMMENT_EVENT, MISS_EVENT);
      const missOutside = miss.replace("24.859Z", "25.859Z");
      const evidence = separateRows(withReads([first]), {
        owed_log: {
          events: { miss: { message: MISS_EVENT, attrs: { comments: 2 } } },
          excerpt: "another read's miss",
          reads: [{ node: bodyNode }],
        },
      });
      const result = await checkStoredLines(evidence, [bodyLines[0], miss, missOutside]);
      expect(result.code, result.stderr + result.stdout).toBe(1);
      expect(result.stored.absent.flatMap(({ lines }) => lines)).toEqual([miss]);
    },
    rowLimit("short")
  );
});
