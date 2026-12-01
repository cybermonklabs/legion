import { expect, test } from "bun:test";

import type { CheckBlock } from "../../../api/types";
import { presetView } from "../presets";
import {
  check,
  checkNode,
  node,
  result,
  statementNode,
} from "../verification-filter/verification-fixtures";
import { specIndex, statementNumbers } from "./spec-index";

/**
 * The Statements index of the Contents pane and the Outline sheet (design part 3.2): one line for
 * each statement the Spec view draws, in its order, with its number among the spec's statements
 * and the mark its row carries (`statementMark`). Read over trees built as the tree places checks
 * under the statements they serve.
 */

/** A check whose one result passed at the commit the page names. */
const PASSING: CheckBlock = check({
  block_id: "c-one",
  pass_stands: { answer: "yes" },
  results: [result({ check_block_id: "c-one", id: "result-c-one" })],
});

const MET = statementNode("r1", "The page draws the checks.", [checkNode(PASSING)]);
const UNPROVEN = statementNode("r2", "Nothing proves this.");
const ISSUE = node({ children: [MET, UNPROVEN], id: "CORE-1", type: "issue" });

test("each statement stands with its number and the mark its row carries, in the view's order", () => {
  const view = presetView(ISSUE, "spec", "").root;
  expect(
    specIndex({ checks: [PASSING], root: ISSUE, view }).map((line) => ({
      id: line.node.id,
      mark: line.mark,
      number: line.number,
    }))
  ).toEqual([
    { id: MET.id, mark: "met", number: 1 },
    { id: UNPROVEN.id, mark: "no_check", number: 2 },
  ]);
});

// The index narrows with the view: a statement the view leaves out has no line, and the others
// keep the numbers the whole spec gives them; a statement the view draws twice is one line.
test("a view of some statements draws their lines alone, each once and under its own number", () => {
  const view = node({ children: [UNPROVEN, UNPROVEN], id: "CORE-1", type: "issue" });
  expect(
    specIndex({ checks: [PASSING], root: ISSUE, view }).map((line) => [line.node.id, line.number])
  ).toEqual([[UNPROVEN.id, 2]]);
  expect([...statementNumbers(ISSUE)]).toEqual([
    [MET.id, 1],
    [UNPROVEN.id, 2],
  ]);
});
