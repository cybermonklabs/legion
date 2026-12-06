import { expect, test } from "bun:test";

import { ask, decisionNode, node } from "./decisions-fixtures";
import { decisionsIndex } from "./decisions-index";
import type { AskEntry, DecisionEntry, DecisionsParts } from "./decisions-parts";

/**
 * The Parts index of the Contents pane and the Outline sheet (design part 3.2): one line for each
 * part of root R2 the Decisions view draws, in the view's order, with how many entries it holds.
 */

const question = (id: string): AskEntry => ({ kind: "ask", node: ask(id), shapes: [] });
const decided = (block: string): DecisionEntry => ({
  kind: "decision",
  node: decisionNode(block),
  shapes: [],
});

test("each part the view draws stands in the view's order with its count, and an empty part has no line", () => {
  const parts: DecisionsParts = {
    agents: [decided("agent-1"), decided("agent-2")],
    named: [{ kind: "named", node: node({ id: "spec#b-r1", type: "requirement" }), shapes: [] }],
    open_questions: [question("q-1")],
    others: [],
    review: [],
    yours: [decided("mine-1"), question("q-2"), decided("mine-2")],
  };
  expect(decisionsIndex(parts)).toEqual([
    { count: 1, part: "open_questions" },
    { count: 3, part: "yours" },
    { count: 2, part: "agents" },
  ]);
});
