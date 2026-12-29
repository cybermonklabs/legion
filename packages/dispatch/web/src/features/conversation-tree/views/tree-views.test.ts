import { expect, test } from "bun:test";

import { assembleTree } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { KEY } from "../tree-fixtures";
import { furtherSources, specGroups, verificationEntries } from "./tree-views";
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
  expect(verificationEntries(tree).map((entry) => entry.requirement)).toEqual(standing);
});
