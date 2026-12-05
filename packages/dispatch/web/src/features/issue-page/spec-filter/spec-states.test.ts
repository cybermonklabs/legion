import { expect, test } from "bun:test";

import { statementNode } from "../verification-filter/verification-fixtures";
import { filterShown } from "../view-row-tools";
import type { SpecMark, SpecReading, SpecStatement } from "./spec-decided-by";
import { narrowedSpec, specFilter, statementMarks } from "./spec-states";

/**
 * The Spec view's states in the view row's Filter menu (design parts 5 and 5.2): the four marks a
 * statement carries, each counted over the statements the view draws, and what each leaves of the
 * view's runs and parents.
 */

/** Statement `id`, drawn with `mark`. */
function statement(id: string, mark: SpecMark): SpecStatement {
  return {
    alsoShapedBy: [],
    changedSince: false,
    mark,
    node: statementNode(id, `Statement ${id}.`),
  };
}

// Two parents: the first's statements in two runs, one decision's and none's; the second's in one.
// The statement r3 hangs under both parents, and is one statement.
const READING: SpecReading = {
  groups: [
    {
      parent: { id: "ask-1", line: "Which views?", type: "ask" },
      runs: [
        { statements: [statement("r1", "met"), statement("r2", "not_met")] },
        { statements: [statement("r3", "no_check")] },
      ],
    },
    {
      parent: { id: "comment-1", line: "And the rest.", type: "comment" },
      runs: [{ statements: [statement("r3", "no_check"), statement("r4", "met")] }],
    },
  ],
  others: [statementNode("named", "A node the address names.")],
};

/** What a reading draws: each parent's runs, each run's statements by id, and the other rows. */
function drawn(reading: SpecReading) {
  return {
    groups: reading.groups.map((group) => ({
      parent: group.parent?.id,
      runs: group.runs.map((run) => run.statements.map((one) => one.node.id)),
    })),
    others: reading.others.map((node) => node.id),
  };
}

test("the menu offers All and the four marks, each counted over the statements drawn, a statement under two parents once", () => {
  expect(specFilter(statementMarks(READING)).all).toBe(4);
  expect(
    specFilter(statementMarks(READING)).groups.map((group) => ({
      heading: group.heading,
      states: group.states.map((state) => [state.token, state.word, state.count]),
      total: group.total,
    }))
  ).toEqual([
    {
      heading: "Statements",
      states: [
        ["met", "Met", 2],
        ["not_met", "Not met", 1],
        ["unknown", "Unknown", 0],
        ["no_check", "No check", 1],
      ],
      total: 4,
    },
  ]);
  // Before the marks are held, All and the same marks with no count.
  expect(specFilter(undefined).all).toBeUndefined();
  expect(specFilter(undefined).groups[0]?.states.map((state) => state.count)).toEqual([
    undefined,
    undefined,
    undefined,
    undefined,
  ]);
});

test("a mark leaves the statements that carry it in their runs and under their parents, and no run, parent or other row left empty", () => {
  expect(drawn(narrowedSpec(READING, "met"))).toEqual({
    groups: [
      { parent: "ask-1", runs: [[statementNode("r1", "").id]] },
      { parent: "comment-1", runs: [[statementNode("r4", "").id]] },
    ],
    others: [],
  });
  expect(drawn(narrowedSpec(READING, "no_check"))).toEqual({
    groups: [
      { parent: "ask-1", runs: [[statementNode("r3", "").id]] },
      { parent: "comment-1", runs: [[statementNode("r3", "").id]] },
    ],
    others: [],
  });
  expect(drawn(narrowedSpec(READING, "unknown"))).toEqual({ groups: [], others: [] });
  expect(narrowedSpec(READING, undefined)).toBe(READING);
});

test("with a mark on, the view says how many of its statements carry it", () => {
  expect(filterShown(specFilter(statementMarks(READING)), "met")).toEqual({
    count: 2,
    total: 4,
    unit: "statements",
    word: "Met",
  });
});
