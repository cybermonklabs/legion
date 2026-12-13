import { describe, expect, test } from "bun:test";

import { matchAbsentLines, matchOwedLines } from "../tools/excerpt-log-lines";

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
