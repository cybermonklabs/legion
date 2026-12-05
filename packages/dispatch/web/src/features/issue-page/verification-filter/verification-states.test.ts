import { expect, test } from "bun:test";

import type { CheckBlock } from "../../../api/types";
import { filterShown } from "../view-row-tools";
import { verificationReading } from "./statement-state";
import { check, checkNode, result, statementNode, verificationView } from "./verification-fixtures";
import { drawnReading, verificationFilter } from "./verification-states";

/**
 * The Verification view's states in the view row's Filter menu (design parts 5 and 5.3): a
 * check's seven and a statement's three, each counted over the issue, and what each leaves of the
 * view. Read over trees built as the tree places checks under the statements they serve.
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

const FAILED = failing("c-one");
const PASSED = passing("c-two");
const NO_RESULT = check({ block_id: "c-three", pass_stands: { answer: "no" }, results: [] });
const LOOSE_FAILED = failing("c-four");
const CHECKS = [FAILED, PASSED, NO_RESULT, LOOSE_FAILED];

// The first statement holds a failed and a passed check, so it is not met; the second the same
// passed check, which serves both, so it is met; two checks serve none.
const NOT_MET = statementNode("r1", "The page draws the checks.", [
  checkNode(FAILED),
  checkNode(PASSED),
]);
const MET = statementNode("r2", "The page draws one check.", [checkNode(PASSED)]);
const READING = verificationReading({
  checks: CHECKS,
  view: verificationView([NOT_MET, MET, checkNode(NO_RESULT), checkNode(LOOSE_FAILED)]),
});

/** What a reading draws: each statement with its checks, and the checks that serve none. */
function drawn(reading: typeof READING) {
  return {
    loose: reading.loose.map((one) => one.node.id),
    statements: reading.statements.map((statement) => ({
      checks: statement.checks.map((one) => one.node.id),
      id: statement.node.id,
    })),
  };
}

test("the menu offers All with the issue's checks, a check's seven states and a statement's three, each counted over the issue and a check under two statements once", () => {
  // All counts the issue's checks, each once, as the view's header does: the four, where the
  // issue holds two statements and the passed check serves both of them.
  expect(verificationFilter(READING).all).toBe(4);
  expect(
    verificationFilter(READING).groups.map((group) => ({
      heading: group.heading,
      states: group.states.map((state) => [state.token, state.word, state.count]),
      total: group.total,
    }))
  ).toEqual([
    {
      heading: "Checks",
      states: [
        ["failed", "Failed", 2],
        ["no-result", "No result", 1],
        ["older", "Out of date", 0],
        ["passed", "Passed", 1],
        ["retracted", "Retracted", 0],
        ["unmarked", "Cannot tell", 0],
        ["unreadable", "Could not read", 0],
      ],
      total: 4,
    },
    {
      heading: "Statements",
      states: [
        ["met", "Met", 1],
        ["not_met", "Not met", 1],
        ["unknown", "Unknown", 0],
      ],
      total: 2,
    },
  ]);
  // While the view's reads are out it offers the same states, and counts none of them.
  const unread = verificationFilter(undefined);
  expect([
    unread.all,
    ...unread.groups.flatMap((group) => [group.total, ...group.states.map((one) => one.count)]),
  ]).toEqual(Array.from({ length: 13 }, () => undefined));
});

test("Failed leaves each statement that holds a failed check with that check alone, and the failed checks that serve none", () => {
  expect(drawn(drawnReading(READING, READING, false, "failed"))).toEqual({
    loose: [checkNode(LOOSE_FAILED).id],
    statements: [{ checks: [checkNode(FAILED).id], id: NOT_MET.id }],
  });
  expect(drawn(drawnReading(READING, READING, false, "no-result"))).toEqual({
    loose: [checkNode(NO_RESULT).id],
    statements: [],
  });
});

test("a statement's state leaves the statements in it with every check, and no check that serves none", () => {
  expect(drawn(drawnReading(READING, READING, false, "met"))).toEqual({
    loose: [],
    statements: [{ checks: [checkNode(PASSED).id], id: MET.id }],
  });
  expect(drawn(drawnReading(READING, READING, false, undefined))).toEqual(drawn(READING));
});

// A words query that leaves out a statement's failed check never changes how the statement
// stands: under a statement's state the view, and the Checks index read by the same rule, keep
// the statements the issue's reading says stand in it, and no other.
test("under a words query a statement's state narrows by how the issue says each statement stands", () => {
  const queried = verificationReading({
    checks: CHECKS,
    view: verificationView([
      statementNode("r1", "The page draws the checks.", [checkNode(PASSED)]),
      MET,
    ]),
  });
  expect(drawn(drawnReading(queried, READING, true, "met")).statements).toEqual([
    { checks: [checkNode(PASSED).id], id: MET.id },
  ]);
  expect(drawn(drawnReading(queried, READING, true, "not_met")).statements).toEqual([
    { checks: [checkNode(PASSED).id], id: NOT_MET.id },
  ]);
});

test("with a state on, the view says how many of the issue's rows stand in it, in their noun", () => {
  const filter = verificationFilter(READING);
  expect(filterShown(filter, "failed")).toEqual({
    count: 2,
    total: 4,
    unit: "checks",
    word: "Failed",
  });
  expect(filterShown(filter, "met")).toEqual({
    count: 1,
    total: 2,
    unit: "statements",
    word: "Met",
  });
  // A token the view does not offer is no state, and the view says nothing.
  expect(filterShown(filter, "kept")).toBeUndefined();
  expect(filterShown(verificationFilter(undefined), "failed")).toBeUndefined();
});
