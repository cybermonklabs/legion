import { expect, test } from "bun:test";

import { filterShown } from "../view-row-tools";
import { ask, decisionNode, node } from "./decisions-fixtures";
import type { AskEntry, DecisionEntry, DecisionsParts } from "./decisions-parts";
import { decisionsFilter, narrowedParts } from "./decisions-states";

/**
 * The Decisions view's states in the view row's Filter menu (design parts 5 and 5.6): each part
 * the view draws with its count, and what each leaves of the list.
 */

const question = (id: string): AskEntry => ({ kind: "ask", node: ask(id), shapes: [] });
const decided = (block: string): DecisionEntry => ({
  kind: "decision",
  node: decisionNode(block),
  shapes: [],
});

const PARTS: DecisionsParts = {
  agents: [decided("agent-1"), decided("agent-2")],
  named: [{ kind: "named", node: node({ id: "spec#b-r1", type: "requirement" }), shapes: [] }],
  open_questions: [question("q-1")],
  others: [],
  review: [],
  yours: [decided("mine-1"), question("q-2"), decided("mine-2")],
};

test("the menu offers All and each part the view draws, in its order, with its count, out of all the parts hold", () => {
  expect(decisionsFilter(PARTS).all).toBe(6);
  expect(
    decisionsFilter(PARTS).groups.map((group) => ({
      heading: group.heading,
      states: group.states.map((state) => [state.token, state.word, state.count]),
      total: group.total,
      unit: group.unit,
    }))
  ).toEqual([
    {
      heading: "Parts",
      states: [
        ["open_questions", "Open questions", 1],
        ["yours", "Your decisions", 3],
        ["agents", "Agent decisions that no statement rests on", 2],
      ],
      total: 6,
      unit: undefined,
    },
  ]);
  // Before the view's reads are in, it offers no part.
  expect(decisionsFilter(undefined)).toEqual({ groups: [] });
});

test("a part leaves its own entries and the node the address names, and every other part empty", () => {
  const narrowed = narrowedParts(PARTS, "yours");
  expect(narrowed.yours).toBe(PARTS.yours);
  expect(narrowed.named).toBe(PARTS.named);
  expect([narrowed.agents, narrowed.open_questions, narrowed.others, narrowed.review]).toEqual([
    [],
    [],
    [],
    [],
  ]);
  expect(narrowedParts(PARTS, undefined)).toBe(PARTS);
  // The entries are of several kinds, so the words of what is shown name no noun.
  expect(filterShown(decisionsFilter(PARTS), "agents")).toEqual({
    count: 2,
    total: 6,
    word: "Agent decisions that no statement rests on",
  });
});
