import { expect, test } from "bun:test";

import type { TreeNode } from "./issue-tree";
import type { NodeType } from "./page-words";
import { NARROW_LEVELS, NOTHING_OPENED, pathTo, treeRows } from "./tree-fold";
import {
  decisionBehind,
  everythingOpened,
  nextQuestion,
  nodesInOrder,
  rowKeyOf,
} from "./tree-keys";

function node(
  id: string,
  type: NodeType,
  children: readonly TreeNode[] = [],
  extra: Partial<TreeNode> = {}
): TreeNode {
  return {
    alsoUnder: [],
    children,
    chips: [],
    facts: [],
    gaps: [],
    held: children.reduce((total, child) => total + child.held + 1, 0),
    id,
    question: false,
    replaced: false,
    text: id,
    transcluded: false,
    type,
    waiting: false,
    ...extra,
  };
}

function issue(): TreeNode {
  return node("CORE-1", "issue", [
    node("spec", "document", [
      node("spec#b-q1", "ask", [], { question: true, reference: "dispatch://CORE-1/ask/one" }),
      node("spec#b-r1", "requirement", [], { reference: "dispatch://CORE-1/spec#b-r1" }),
      node("spec#b-q2", "ask", [], { question: true }),
      node("spec#b-answered", "ask"),
    ]),
    node("spec#b-d1", "decision", [], {
      chips: [
        {
          answered: true,
          gone: false,
          reading: { words: "R1" },
          ref: "dispatch://CORE-1/spec#b-r1@v3",
        },
      ],
    }),
    node("spec#b-d2", "decision", [], {
      chips: [
        {
          answered: true,
          gone: false,
          reading: { words: "R1" },
          ref: "dispatch://CORE-1/spec#b-r1",
        },
      ],
    }),
  ]);
}

test("the nodes read in the order the rows are drawn, the root first", () => {
  expect(nodesInOrder(issue()).map((one) => one.id)).toEqual([
    "CORE-1",
    "spec",
    "spec#b-q1",
    "spec#b-r1",
    "spec#b-q2",
    "spec#b-answered",
    "spec#b-d1",
    "spec#b-d2",
  ]);
});

test("the next-question key walks the open questions and reports past the last", () => {
  const root = issue();
  expect(nextQuestion(root, undefined)?.id).toBe("spec#b-q1");
  expect(nextQuestion(root, "spec#b-d1")?.id).toBe("spec#b-q1");
  expect(nextQuestion(root, "spec#b-q1")?.id).toBe("spec#b-q2");
  expect(nextQuestion(root, "spec#b-q2")).toBeUndefined();
  expect(nextQuestion(node("CORE-1", "issue", [node("a", "ask")]), undefined)).toBeUndefined();
});

test("the decision behind a node is the first that names it, whatever version it pins", () => {
  const root = issue();
  expect(decisionBehind(root, "spec#b-r1")?.id).toBe("spec#b-d1");
  expect(decisionBehind(root, "spec#b-q2")).toBeUndefined();
  expect(decisionBehind(root, "nothing-of-this-issue")).toBeUndefined();
});

test("the decision behind a node may be the answered question that shaped it", () => {
  const shaped = {
    answered: true,
    gone: false,
    reading: { words: "R1" },
    ref: "dispatch://CORE-1/spec#b-r1",
  };
  const root = node("CORE-1", "issue", [
    node("spec#b-open", "ask", [], { chips: [shaped], question: true, state: "open" }),
    node("spec#b-declined", "ask", [], { chips: [shaped], state: "declined" }),
    node("spec#b-r1", "requirement", [], { reference: "dispatch://CORE-1/spec#b-r1" }),
    node("ask-1", "ask", [], { chips: [shaped], state: "answered" }),
  ]);
  expect(decisionBehind(root, "spec#b-r1")?.id).toBe("ask-1");
});

test("the decision behind a check is the one that informed the requirement it serves", () => {
  const check = node("verification-md#b-c1", "check", [node("result-1", "result")]);
  const unserved = node("verification-md#b-c2", "check");
  const root = node("CORE-1", "issue", [
    node("spec#b-r1", "requirement", [check], { reference: "dispatch://CORE-1/spec#b-r1" }),
    node("spec#b-r2", "requirement", [unserved], { reference: "dispatch://CORE-1/spec#b-r2" }),
    node("spec#b-d1", "decision", [], {
      chips: [
        {
          answered: true,
          gone: false,
          reading: { words: "R1" },
          ref: "dispatch://CORE-1/spec#b-r1",
        },
      ],
    }),
  ]);
  expect(decisionBehind(root, "verification-md#b-c1")?.id).toBe("spec#b-d1");
  expect(decisionBehind(root, "verification-md#b-c2")).toBeUndefined();
  expect(decisionBehind(root, "result-1")).toBeUndefined();
});

test("the last state of the cycle opens every branch of the tree", () => {
  const opened = everythingOpened(issue());
  expect(opened.branches.has("spec")).toBe(true);
  expect(opened.deeper.has("spec")).toBe(true);
  expect([...opened.branches]).toEqual([
    "CORE-1",
    "spec",
    "spec#b-q1",
    "spec#b-r1",
    "spec#b-q2",
    "spec#b-answered",
    "spec#b-d1",
    "spec#b-d2",
  ]);
});

test("a row is told from another by the path from the root down to it", () => {
  const one = node("spec#b-r1", "requirement");
  expect(rowKeyOf({ kind: "node", level: 2, node: one, trail: ["CORE-1"] })).toBe(
    "CORE-1>spec#b-r1"
  );
  expect(rowKeyOf({ kind: "node", level: 1, node: one, trail: [] })).toBe("spec#b-r1");
  expect(
    rowKeyOf({ held: 3, kind: "deeper", level: 4, of: one, trail: ["CORE-1", "spec#b-r2"] })
  ).toBe("deeper:CORE-1>spec#b-r2>spec#b-r1");
});

test("a node drawn under two requirements gives every row below it a key of its own", () => {
  const check = (): TreeNode =>
    node("verification-md#b-c1", "check", [node("res1", "result", [node("note", "callout")])], {
      state: "passed",
    });
  const root = node("CORE-1", "issue", [
    node("spec#b-r1", "requirement", [check()]),
    node("spec#b-r2", "requirement", [check()]),
  ]);

  const open = treeRows(root, everythingOpened(root)).map(rowKeyOf);
  expect(new Set(open).size).toBe(open.length);
  expect(open).toContain("CORE-1>spec#b-r1>verification-md#b-c1>res1");
  expect(open).toContain("CORE-1>spec#b-r2>verification-md#b-c1>res1");
  const folded = treeRows(root, {
    branches: new Set(["spec#b-r1", "spec#b-r2", "verification-md#b-c1", "res1"]),
    closed: new Set(),
    deeper: new Set(),
  }).map(rowKeyOf);
  expect(new Set(folded).size).toBe(folded.length);
  expect(folded.filter((key) => key.startsWith("deeper:"))).toEqual([
    "deeper:CORE-1>spec#b-r1>verification-md#b-c1>res1",
    "deeper:CORE-1>spec#b-r2>verification-md#b-c1>res1",
  ]);
});

test("a row keeps its key when the tree is drawn from the node a zoom is on", () => {
  const root = node("CORE-1", "issue", [
    node("spec#b-r1", "requirement", [node("verification-md#b-c1", "check")]),
  ]);
  const above = pathTo(root, "spec#b-r1") ?? [];

  const whole = treeRows(root, everythingOpened(root)).map(rowKeyOf);
  const zoomed = treeRows(
    above.at(-1) ?? root,
    everythingOpened(root),
    above.slice(0, -1).map((one) => one.id)
  ).map(rowKeyOf);
  expect(zoomed).toEqual(["CORE-1>spec#b-r1", "CORE-1>spec#b-r1>verification-md#b-c1"]);
  expect(whole).toEqual(["CORE-1", ...zoomed]);
});

test("every row of a narrow drawing has a key of its own", () => {
  const under = node("spec#b-r1", "requirement", [
    node("spec#b-q1", "ask", [], { question: true, state: "open" }),
  ]);
  const root = node("CORE-1", "issue", [node("spec", "document", [under]), under]);

  const keys = treeRows(root, NOTHING_OPENED, [], NARROW_LEVELS).map(rowKeyOf);
  expect(new Set(keys).size).toBe(keys.length);
  expect(keys).toEqual([
    "CORE-1",
    "CORE-1>spec",
    "CORE-1>spec>spec#b-r1",
    "CORE-1>spec>spec#b-r1>spec#b-q1",
    "CORE-1>spec#b-r1",
    "CORE-1>spec#b-r1>spec#b-q1",
  ]);
});
