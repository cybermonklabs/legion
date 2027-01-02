import { expect, test } from "bun:test";

import { assembleTree } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { rowIdOf } from "../row-id";
import { answered, KEY, READER, treeNode } from "../tree-fixtures";
import {
  decisionEntries,
  furtherSources,
  type PlanStep,
  planEntries,
  specGroups,
  verificationEntries,
} from "./tree-views";
import { VIEW_IDS, VIEW_ROWS, viewNodes } from "./view-fixtures";
import { storyNodes } from "./view-story-fixture";

function informedBy(values: readonly unknown[]): ConversationNode[] {
  return viewNodes().map((node) =>
    node.id === VIEW_IDS.r2 ? ({ ...node, informed_by: values } as ConversationNode) : node
  );
}

test("a further source is read from the canonical address of an ask as its answer, and of a comment or a constraint as that node", () => {
  const tree = assembleTree(
    informedBy([
      `dispatch://${KEY}/ask/${VIEW_IDS.q2}`,
      `dispatch://${KEY}/comment/${VIEW_IDS.post}`,
      `dispatch://constraint/${VIEW_IDS.constraint}`,
      `dispatch://${KEY}/ask/${VIEW_IDS.q2}`,
    ])
  );
  const r2 = tree.rows.get(VIEW_ROWS.r2);
  if (r2 === undefined) throw new Error("the tree holds no r2");
  expect(furtherSources(tree, r2)).toEqual([
    VIEW_ROWS.answer2,
    VIEW_ROWS.post,
    VIEW_ROWS.constraint,
  ]);
});

test("a further source the tree does not hold, a rejected one, the parent and a value that is not an address are left out", () => {
  const tree = assembleTree(
    informedBy([
      `dispatch://${KEY}/ask/a-not-here`,
      `dispatch://${KEY}/message/m-not-here`,
      `dispatch://requirement/${VIEW_IDS.rGone}`,
      `dispatch://${KEY}/ask/${VIEW_IDS.q1}`,
      42,
      `dispatch://${KEY}/comment/${VIEW_IDS.post}`,
    ])
  );
  const r2 = tree.rows.get(VIEW_ROWS.r2);
  if (r2 === undefined) throw new Error("the tree holds no r2");
  expect(furtherSources(tree, r2)).toEqual([VIEW_ROWS.post]);
});

test("in a long conversation each requirement nobody rejected is in the Spec once, in order, beside the words that caused it", () => {
  const nodes = storyNodes();
  expect(nodes.length).toBeGreaterThanOrEqual(40);
  const tree = assembleTree(nodes);
  const standing = tree.order.filter((id) => {
    const row = tree.rows.get(id);
    return row?.kind === "requirement" && row.state !== "gone";
  });
  const groups = specGroups(tree);
  expect(groups.flatMap((group) => group.requirements)).toEqual(standing);
  for (const group of groups) {
    for (const id of group.requirements)
      expect(tree.rows.get(id)?.parent ?? null).toBe(group.source);
  }
  expect(verificationEntries(tree, []).statements.map((entry) => entry.requirement)).toEqual(
    standing
  );
});

test("a decision lists every requirement below its answer, through a rejected proposal and the reply under it, and leaves rejected ones out", () => {
  const nodes = viewNodes();
  const gone = nodes.find((node) => node.id === VIEW_IDS.rGone);
  if (gone === undefined) throw new Error("the fixture holds no rejected requirement");
  const why = treeNode(
    {
      author: [READER],
      id: "c-view-why",
      kind: "comment",
      made_at: "2026-12-20T12:12:00Z",
      text: "Not a table: keep each one under its answer.",
    },
    gone
  );
  const deep = treeNode(
    {
      id: "6b2e8d14-3f57-4a90-8c61-2d9e7f4b1a38",
      kind: "requirement",
      made_at: "2026-12-20T12:14:00Z",
      state: "settled",
      text: "Each requirement stays under the answer that caused it.",
    },
    why
  );
  const deepGone = treeNode(
    {
      id: "3c9a1e57-8b24-4d06-a7f3-5e1b9c2d8f40",
      kind: "requirement",
      made_at: "2026-12-20T12:15:00Z",
      state: "gone",
      text: "Each requirement has a page of its own.",
    },
    why
  );
  const tree = assembleTree([...nodes, why, deep, deepGone]);
  const first = decisionEntries(tree).find((entry) => entry.question === VIEW_ROWS.q1);
  expect(first?.requirements).toEqual([
    VIEW_ROWS.r1,
    VIEW_ROWS.r2,
    rowIdOf("requirement", deep.id),
  ]);
});

const DECISIONS_BUDGET_MS = 1_000;

test("Decisions lists forty thousand requirements of one answer in one pass", () => {
  const count = 40_000;
  const question = answered(treeNode({ id: "a-many", kind: "ask", text: "Which?" }), {
    text: "All of them.",
  });
  const requirements = Array.from({ length: count }, (_, index) =>
    treeNode(
      {
        id: `r-${index}`,
        kind: "requirement",
        made_at: "2026-12-20T12:00:00Z",
        state: "settled",
        text: `Requirement ${index}.`,
      },
      question
    )
  );
  const tree = assembleTree([question, ...requirements]);
  const started = performance.now();
  const entries = decisionEntries(tree);
  expect(performance.now() - started).toBeLessThan(DECISIONS_BUDGET_MS);
  expect(entries[0]?.requirements).toHaveLength(count);
  expect(entries[0]?.requirements.at(-1)).toBe(rowIdOf("requirement", `r-${count - 1}`));
});

const requirement = (id: string): string => `dispatch://requirement/${id}`;

function planOf(
  steps: readonly PlanStep[],
  nodes: ConversationNode[] = viewNodes()
): readonly { requirement: string; steps: readonly string[] }[] {
  return planEntries(assembleTree(nodes), steps).map((entry) => ({
    requirement: entry.requirement,
    steps: entry.steps.map((step) => step.id),
  }));
}

test("the plan lists every standing requirement in the tree's order, each with its steps in the plan's order, and one that no step serves with none", () => {
  expect(
    planOf([
      { id: "t1", serves: [requirement(VIEW_IDS.r4)] },
      { id: "t2", serves: [requirement(VIEW_IDS.r1)] },
      { id: "t3", serves: [requirement(VIEW_IDS.r4)] },
    ])
  ).toEqual([
    { requirement: VIEW_ROWS.r1, steps: ["t2"] },
    { requirement: VIEW_ROWS.r2, steps: [] },
    { requirement: VIEW_ROWS.r3, steps: [] },
    { requirement: VIEW_ROWS.r4, steps: ["t1", "t3"] },
  ]);
});

test("a step that serves two requirements is under both, once under each", () => {
  const entries = planOf([
    {
      id: "t1",
      serves: [requirement(VIEW_IDS.r3), requirement(VIEW_IDS.r1), requirement(VIEW_IDS.r3)],
    },
  ]);
  expect(entries.filter((entry) => entry.steps.length > 0)).toEqual([
    { requirement: VIEW_ROWS.r1, steps: ["t1"] },
    { requirement: VIEW_ROWS.r3, steps: ["t1"] },
  ]);
});

test("a rejected and a deleted requirement are left out of the plan, and a step that serves only such a one draws no plan", () => {
  const nodes = viewNodes().map((node) =>
    node.id === VIEW_IDS.r2 ? { ...node, state: "deleted" as const } : node
  );
  const dead = [requirement(VIEW_IDS.rGone), requirement(VIEW_IDS.r2)];
  expect(planOf([{ id: "t1", serves: [...dead, requirement(VIEW_IDS.r1)] }], nodes)).toEqual([
    { requirement: VIEW_ROWS.r1, steps: ["t1"] },
    { requirement: VIEW_ROWS.r3, steps: [] },
    { requirement: VIEW_ROWS.r4, steps: [] },
  ]);
  expect(planOf([{ id: "t1", serves: dead }], nodes)).toEqual([]);
});

test("a step that serves only a block of the spec, a requirement of another tree or a row of another kind is in no part of the plan", () => {
  const elsewhere = [
    { id: "t1", serves: [`dispatch://${KEY}/spec#b-r1`] },
    { id: "t2", serves: [requirement("00000000-0000-4000-8000-000000000001")] },
    { id: "t3", serves: [`dispatch://check/${VIEW_IDS.c1}`] },
    { id: "t4", serves: [] },
  ];
  expect(planOf(elsewhere)).toEqual([]);
  expect(
    planOf([...elsewhere, { id: "t5", serves: [requirement(VIEW_IDS.r1)] }]).flatMap(
      (entry) => entry.steps
    )
  ).toEqual(["t5"]);
});
