import { describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { matchAbsentLines, matchOwedLines } from "../tools/excerpt-log-lines";
import { rowLimit, runBounded } from "./bounded-subprocess";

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

function evidenceReport(evidence: unknown): unknown {
  const body = Buffer.from(JSON.stringify(evidence)).toString("base64");
  return {
    suites: [
      {
        specs: [
          {
            tests: [{ results: [{ attachments: [{ body, contentType: "application/json" }] }] }],
            title: "task drawing/excerpt-kept",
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
        kind: null,
        node: bodyNode,
        node_kind: "block",
        startedAt: "2026-12-12T23:21:24.000Z",
        to: "dispatch://DRAW/artifact/target.md",
      },
      {
        kind: null,
        node: bodyNode,
        node_kind: "block",
        startedAt: "2026-12-12T23:21:25.000Z",
        to: "dispatch://DRAW/artifact/target.md",
      },
      {
        kind: "part_of",
        node: otherBodyNode,
        node_kind: "block",
        startedAt: "2026-12-12T23:21:26.000Z",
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

describe("body excerpt event cardinality", () => {
  test("matches each node's repeated reads once despite repeated evidence references", () => {
    const repeated = evidenceReport([bodyEvidence, { reference: bodyEvidence }]);
    const seedLine = bodyLines[0].replace("23:21:24.859Z", "23:21:23.859Z");
    const matched = matchOwedLines(repeated, [seedLine, ...bodyLines].join("\n"));
    expect(matched.map(({ expected, lines, nodes }) => ({ expected, lines, nodes }))).toEqual([
      { expected: 2, lines: [bodyLines[0], bodyLines[1]], nodes: [bodyNode] },
      { expected: 1, lines: [bodyLines[2]], nodes: [otherBodyNode] },
    ]);
  });

  test("keeps separate reads whose ISO start times round to the same millisecond", () => {
    const reads = [0.1, 0.2].map((fraction) => ({
      ...bodyEvidence.owed_log.reads[0],
      startedAtMs: Date.parse("2026-12-12T23:21:24.000Z") + fraction,
    }));
    const repeated = evidenceReport({
      owed_log: { ...bodyEvidence.owed_log, reads: [reads[0], reads[1], reads[0]] },
    });
    const matched = matchOwedLines(repeated, [bodyLines[0], bodyLines[1]].join("\n"));
    expect(matched.map(({ expected, lines, nodes }) => ({ expected, lines, nodes }))).toEqual([
      { expected: 2, lines: [bodyLines[0], bodyLines[1]], nodes: [bodyNode] },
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
    { code: 0, lines: [...bodyLines], name: "one event for each observed read" },
    { code: 1, lines: [bodyLines[0], bodyLines[2]], name: "a missing repeated read" },
    {
      code: 1,
      lines: [...bodyLines, bodyLines[0]],
      name: "a duplicated body event",
    },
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
      const scratch = mkdtempSync(join(tmpdir(), "excerpt-log-lines-"));
      try {
        const reportPath = join(scratch, "report.json");
        const logPath = join(scratch, "server.log");
        const outPath = join(scratch, "lines.json");
        writeFileSync(reportPath, JSON.stringify(evidenceReport([bodyEvidence, bodyEvidence])));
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
        expect(result.code, result.stderr + result.stdout).toBe(code);
        const stored = JSON.parse(readFileSync(outPath, "utf8")) as {
          owed: {
            expected: number;
            nodes: string[];
            lines: string[];
            owed: { attrs: Record<string, unknown> };
          }[];
        };
        expect(stored.owed.map(({ expected, nodes }) => ({ expected, nodes }))).toEqual([
          { expected: 2, nodes: [bodyNode] },
          { expected: 1, nodes: [otherBodyNode] },
        ]);
        expect(stored.owed.map(({ owed }) => owed.attrs)).toEqual([
          { comments: 2, hidden: 0, node: bodyNode, node_kind: "block" },
          { comments: 2, hidden: 0, node: otherBodyNode, node_kind: "block" },
        ]);
        if (code === 0) {
          expect(stored.owed.map(({ lines: actual }) => actual)).toEqual([
            [bodyLines[0], bodyLines[1]],
            [bodyLines[2]],
          ]);
        }
      } finally {
        rmSync(scratch, { force: true, recursive: true });
      }
    },
    rowLimit("short")
  );
});
