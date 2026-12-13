import { describe, expect, test } from "bun:test";

import { matchOwedLines } from "../tools/excerpt-log-lines";

const COMMENT_EVENT = "dispatch: a graph excerpt's cut holds the task form's empty comment";
const MISS_EVENT =
  "dispatch: a graph excerpt keeps the task form's empty comment with no whole text to decide it";

/** A report of one row whose evidence owes a comment event and a miss of `cause` for `node`. */
function report(node: string, cause: string): unknown {
  const evidence = {
    owed_log: {
      cause,
      events: {
        comment: { attrs: { comments: 1, hidden: 0 }, message: COMMENT_EVENT },
        miss: { attrs: { cause, comments: 1 }, message: MISS_EVENT },
      },
      excerpt: "a cut",
      reads: [{ node }],
    },
  };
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
    const matched = matchOwedLines(report(node, "no proven whole text"), log);
    expect(matched.map(({ lines, owed }) => [owed.message, lines.length])).toEqual([
      [COMMENT_EVENT, 1],
      [MISS_EVENT, 1],
    ]);
  });

  test("leaves an owed miss unlogged where the server logged another cause or another node", () => {
    const otherCause = matchOwedLines(report(node, "gone source"), log);
    expect(otherCause.find(({ owed }) => owed.message === MISS_EVENT)?.lines).toEqual([]);
    const otherNode = matchOwedLines(report("DRAW/keptcuts-md#other", "no proven whole text"), log);
    expect(otherNode.every(({ lines }) => lines.length === 0)).toBe(true);
  });
});
