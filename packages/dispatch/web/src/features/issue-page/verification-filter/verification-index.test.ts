import { expect, test } from "bun:test";

import type { CheckBlock } from "../../../api/types";
import type { TreeNode } from "../issue-tree";
import { statementNumbers } from "../spec-filter/spec-index";
import { verificationReading } from "./statement-state";
import {
  check,
  checkNode,
  node,
  result,
  statementNode,
  verificationView,
} from "./verification-fixtures";
import { verificationIndex } from "./verification-index";

/**
 * The Checks index of the Contents pane and the Outline sheet (design part 3.2): one line for
 * each statement the Verification view draws, in its order, with its checks counted by the state
 * each one's row draws, and a last line for the checks that serve no statement. Read from the
 * reading the view draws, over trees built as the tree places checks.
 */

/** A check whose one result passed at the commit the page names. */
function passing(blockId: string): CheckBlock {
  return check({
    block_id: blockId,
    pass_stands: { answer: "yes" },
    results: [result({ check_block_id: blockId, id: `result-${blockId}` })],
  });
}

/** A check whose one result failed there. */
function failing(blockId: string): CheckBlock {
  return check({
    block_id: blockId,
    pass_stands: { answer: "no" },
    results: [
      result({ check_block_id: blockId, failed: 1, id: `result-${blockId}`, verdict: "fail" }),
    ],
  });
}

/** The index of the view over `under`, numbered over the whole issue `whole`. */
function indexOf(under: readonly TreeNode[], checks: readonly CheckBlock[], whole = under) {
  const issue = node({ children: [...whole], id: "CORE-1", type: "issue" });
  return verificationIndex(
    verificationReading({ checks, view: verificationView(under) }),
    statementNumbers(issue)
  ).map((line) => ({
    checks: line.checks,
    id: line.node?.id,
    number: line.number,
    states: line.states,
  }));
}

test("each statement stands with its checks counted by state, and the checks that serve none last", () => {
  const blocks = [failing("c-one"), passing("c-two")];
  const loose = check({ block_id: "c-three", pass_stands: { answer: "no" }, results: [] });
  const first = statementNode("r1", "The page draws the checks.", blocks.map(checkNode));
  const second = statementNode("r2", "Nothing proves this.");
  expect(indexOf([first, second, checkNode(loose)], [...blocks, loose])).toEqual([
    {
      checks: 2,
      id: first.id,
      number: 1,
      states: [
        { count: 1, state: "failed" },
        { count: 1, state: "passed" },
      ],
    },
    { checks: 0, id: second.id, number: 2, states: [] },
    { checks: 1, id: undefined, number: undefined, states: [{ count: 1, state: "no-result" }] },
  ]);
});

// The index narrows with the view: a statement the view leaves out has no line, and the others
// keep the numbers the whole spec gives them. Where every check serves a statement there is no
// last line.
test("a view of some statements draws their lines alone, each under its own number", () => {
  const blocks = [passing("c-one")];
  const first = statementNode("r1", "The page draws the checks.");
  const second = statementNode("r2", "The page draws the one check.", blocks.map(checkNode));
  expect(indexOf([second], blocks, [first, second])).toEqual([
    { checks: 1, id: second.id, number: 2, states: [{ count: 1, state: "passed" }] },
  ]);
});
