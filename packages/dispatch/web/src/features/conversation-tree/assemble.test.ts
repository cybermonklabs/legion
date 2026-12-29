import { expect, test } from "bun:test";

import {
  type AssembledTree,
  answerRowId,
  assembleTree,
  checksServingOnly,
  type KeptRow,
  keptRowOf,
  rowIdOf,
  treeMap,
  visibleRows,
} from "./assemble";
import { IDS, READER, sampleNodes, treeNode } from "./tree-fixtures";

const Q1 = rowIdOf("ask", IDS.q1);
const ANSWER = answerRowId(Q1);
const R1 = rowIdOf("requirement", IDS.r1);
const R2 = rowIdOf("requirement", IDS.r2);
const R3 = rowIdOf("requirement", IDS.r3);
const C1 = rowIdOf("check", IDS.c1);
const C2 = rowIdOf("check", IDS.c2);
const POST = rowIdOf("comment", IDS.post);

test("an answered question gives its answer its own row, with the proposals it caused under it and the replies after it", () => {
  const tree = assembleTree(sampleNodes());
  expect(tree.order).toEqual([
    Q1,
    ANSWER,
    R1,
    C1,
    R2,
    rowIdOf("comment", IDS.reply1),
    rowIdOf("ask", IDS.q2),
    POST,
    rowIdOf("comment", IDS.reply2),
    R3,
    C2,
    rowIdOf("constraint", IDS.constraint),
  ]);
  const answer = tree.rows.get(ANSWER);
  expect(answer).toMatchObject({
    by: READER,
    chosen: ["Under the answer"],
    depth: 1,
    kind: "answer",
    parent: Q1,
    person: true,
  });
  expect(tree.rows.get(R1)).toMatchObject({
    address: `dispatch://requirement/${IDS.r1}`,
    depth: 2,
    kind: "requirement",
    parent: ANSWER,
    state: "proposed",
  });
  expect(tree.rows.get(C1)).toMatchObject({ depth: 3, kind: "check", parent: R1 });
  expect(tree.rows.get(rowIdOf("ask", IDS.q2))?.children).toEqual([]);
  expect(tree.byAddress.get(`dispatch://check/${IDS.c2}`)).toBe(C2);
});

test("a node whose parent the read does not hold stands at the root", () => {
  const stray = treeNode({ id: "c-stray", kind: "comment", text: "A reply to a thread left out." });
  const tree = assembleTree([
    { ...stray, parent: { first_line: "", id: "gone", kind: "comment", supertag: "comment" } },
  ]);
  expect(tree.roots).toEqual(["comment/c-stray"]);
  expect(tree.rows.get("comment/c-stray")?.depth).toBe(0);
});

function keptGone(tree: AssembledTree, id: string): Map<string, KeptRow> {
  const kept = keptRowOf(tree, id);
  if (kept === undefined) throw new Error(`the tree holds no row ${id}`);
  return new Map([[id, { ...kept, node: { ...kept.node, state: "gone" } }]]);
}

test("a rejected row the read leaves out is drawn again at its place, and keeps a check the read moved up under it", () => {
  const before = assembleTree(sampleNodes());
  const kept = keptGone(before, R1);
  const read = sampleNodes()
    .filter((node) => node.id !== IDS.r1)
    .map((node) =>
      node.id === IDS.c1
        ? { ...node, parent: { first_line: "", id: IDS.q1, kind: "ask", supertag: "ask" } }
        : node
    );
  const moved = assembleTree(read);
  expect(moved.rows.get(C1)?.parent).toBe(ANSWER);
  const after = assembleTree(read, kept);
  expect(after.order).toEqual(before.order);
  expect(after.rows.get(R1)).toMatchObject({ kept: true, parent: ANSWER, state: "gone" });
  expect(after.rows.get(C1)?.parent).toBe(R1);
  expect(after.rows.get(ANSWER)?.children).toEqual([R1, R2]);
});

test("a kept copy gives way to the read once the read holds the node again", () => {
  const before = assembleTree(sampleNodes());
  const kept = keptGone(before, R1);
  const after = assembleTree(sampleNodes(), kept);
  expect(after.rows.get(R1)).toMatchObject({ kept: false, state: "proposed" });
  expect(after.order).toEqual(before.order);
});

test("rejecting a requirement takes the checks that serve only it, and leaves a check that also serves another live requirement", () => {
  const nodes = sampleNodes().map((node) =>
    node.id === IDS.c2
      ? {
          ...node,
          serves: [`dispatch://requirement/${IDS.r3}`, `dispatch://requirement/${IDS.r1}`],
        }
      : node
  );
  const tree = assembleTree(nodes);
  expect(checksServingOnly(tree, R1)).toEqual([C1]);
  expect(checksServingOnly(tree, R3)).toEqual([]);
  const r1Gone = assembleTree(
    nodes.map((node) => (node.id === IDS.r1 ? { ...node, state: "gone" as const } : node))
  );
  expect(checksServingOnly(r1Gone, R3)).toEqual([C2]);
});

test("the map lists each root, the rows that hold requirements, and marks what waits only for a reader who may settle", () => {
  const tree = assembleTree(sampleNodes());
  const settling = treeMap(tree, true);
  expect(settling.map((entry) => [entry.id, entry.sub, entry.requirements, entry.waiting])).toEqual(
    [
      [Q1, false, 2, true],
      [ANSWER, true, 2, true],
      [rowIdOf("ask", IDS.q2), false, 0, false],
      [POST, false, 1, true],
      [rowIdOf("constraint", IDS.constraint), false, 0, false],
    ]
  );
  expect(treeMap(tree, false).some((entry) => entry.waiting)).toBe(false);
});

test("the map marks a row as waiting while a proposal anywhere under it waits, also under a rejected requirement", () => {
  const kept = keptGone(assembleTree(sampleNodes()), R1);
  const read = sampleNodes()
    .filter((node) => node.id !== IDS.r1)
    .map((node) => {
      if (node.id === IDS.c1) {
        return { ...node, parent: { first_line: "", id: IDS.q1, kind: "ask", supertag: "ask" } };
      }
      return node.id === IDS.r2 ? { ...node, state: "settled" as const } : node;
    });
  const after = assembleTree(read, kept);
  expect(after.rows.get(C1)).toMatchObject({ parent: R1, state: "proposed" });
  const answer = treeMap(after, true).find((entry) => entry.id === ANSWER);
  expect(answer).toMatchObject({ requirements: 1, waiting: true });
});

test("nothing is folded unless the reader folds it, and a folded row hides its whole branch", () => {
  const tree = assembleTree(sampleNodes());
  expect(visibleRows(tree, new Set())).toEqual(tree.order);
  const shown = visibleRows(tree, new Set([ANSWER]));
  expect(shown).toContain(ANSWER);
  expect(shown).not.toContain(R1);
  expect(shown).not.toContain(C1);
  expect(shown).toContain(rowIdOf("comment", IDS.reply1));
});
