import { expect, test } from "bun:test";

import { assembleTree, rowIdOf } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { answered, KEY, READER, treeNode } from "../tree-fixtures";
import {
  decisionEntries,
  furtherSources,
  specGroups,
  treeInForce,
  verificationEntries,
} from "./tree-views";
import { VIEW_IDS, VIEW_ROWS, viewNodes, withChange } from "./view-fixtures";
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
  expect(verificationEntries(tree).map((entry) => entry.requirement)).toEqual(standing);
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

test("what is in force of a changed requirement is the version a person accepted, under the answer it was accepted under, with every other row where it was", () => {
  const before = treeInForce(assembleTree(viewNodes()));
  const tree = treeInForce(
    assembleTree(withChange(VIEW_IDS.r2, { text: "Another text." }, VIEW_IDS.post))
  );
  expect(tree.rows.get(VIEW_ROWS.r2)).toMatchObject({
    parent: VIEW_ROWS.answer1,
    state: "settled",
    text: before.rows.get(VIEW_ROWS.r2)?.text,
  });
  expect([...tree.order].sort()).toEqual([...before.order].sort());
  const beside = specGroups(tree).find((group) => group.source === VIEW_ROWS.answer1);
  expect(new Set(beside?.requirements)).toEqual(new Set([VIEW_ROWS.r1, VIEW_ROWS.r2]));
});

test("a tree with no waiting change of an accepted node is in force as it is", () => {
  const tree = assembleTree(viewNodes());
  expect(treeInForce(tree)).toBe(tree);
});

test("an accepted place that now stands beneath the node keeps no row out of the views", () => {
  const nodes = withChange(VIEW_IDS.r4, { text: "Another text." }, VIEW_IDS.q2);
  const beneath = nodes.map((node) =>
    node.id === VIEW_IDS.post
      ? { ...node, parent: { first_line: "", id: VIEW_IDS.r4, kind: "requirement", supertag: "" } }
      : node
  );
  const tree = treeInForce(assembleTree(beneath));
  expect(tree.rows.get(VIEW_ROWS.r4)).toMatchObject({
    parent: VIEW_ROWS.answer2,
    state: "settled",
    text: "Each check names how it could fail.",
  });
  expect(tree.rows.has(VIEW_ROWS.post)).toBe(true);
});

test("a check stands under the requirements it was accepted for, and its change alone under one it would newly serve", () => {
  const now = assembleTree(
    withChange(VIEW_IDS.c1, {
      serves: [`dispatch://requirement/${VIEW_IDS.r1}`, `dispatch://requirement/${VIEW_IDS.r3}`],
    })
  );
  expect(verificationEntries(treeInForce(now), now)).toEqual([
    { checks: [VIEW_ROWS.c1], proposed: [], requirement: VIEW_ROWS.r1 },
    { checks: [VIEW_ROWS.c1], proposed: [], requirement: VIEW_ROWS.r2 },
    { checks: [], proposed: [VIEW_ROWS.c1], requirement: VIEW_ROWS.r3 },
    { checks: [VIEW_ROWS.c2], proposed: [], requirement: VIEW_ROWS.r4 },
  ]);
});
