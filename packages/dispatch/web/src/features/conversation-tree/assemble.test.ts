import { expect, test } from "bun:test";

import {
  type AssembledTree,
  answerRowId,
  assembleTree,
  checksServingOnly,
  hereOf,
  type KeptRow,
  keptRowOf,
  rowIdOf,
  treeMap,
  visibleRows,
} from "./assemble";
import { answered, IDS, KEY, READER, sampleNodes, treeNode } from "./tree-fixtures";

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

const ISSUE_PARENT = { first_line: "", id: KEY, kind: "issue", supertag: "issue" } as const;

function underTheIssue() {
  const post = treeNode({
    author: [READER],
    id: IDS.post,
    kind: "comment",
    made_at: "2026-12-20T10:00:00Z",
    parent: ISSUE_PARENT,
    text: "A log in order.",
  });
  const ask = answered(
    treeNode({
      id: IDS.q1,
      kind: "ask",
      made_at: "2026-12-20T10:01:00Z",
      parent: ISSUE_PARENT,
      text: "Which order?",
    }),
    { at: "2026-12-20T10:02:00Z", selected: ["Write order"] }
  );
  const requirement = treeNode({
    id: IDS.r1,
    kind: "requirement",
    made_at: "2026-12-20T10:03:00Z",
    parent: ISSUE_PARENT,
    state: "proposed",
    text: "Reads keep the order.",
  });
  return [post, ask, requirement];
}

test("the issue as the read's parent is the top of the tree, and the place each write named puts it under its node", () => {
  const nodes = underTheIssue();
  expect(assembleTree(nodes).roots).toEqual([POST, Q1, R1]);
  const placed = new Map<string, string | null>([
    [Q1, POST],
    [R1, Q1],
  ]);
  const tree = assembleTree(nodes, new Map(), placed);
  expect(tree.roots).toEqual([POST]);
  expect(tree.rows.get(Q1)).toMatchObject({ depth: 1, parent: POST });
  expect(tree.rows.get(R1)).toMatchObject({ depth: 3, parent: ANSWER });
});

test("a write placed under a rejected row the read leaves out stands under the kept row", () => {
  const nodes = underTheIssue();
  const placed = new Map<string, string | null>([
    [Q1, POST],
    [R1, Q1],
  ]);
  const kept = keptGone(assembleTree(nodes, new Map(), placed), R1);
  const reason = treeNode({
    author: [READER],
    id: IDS.reply1,
    kind: "comment",
    parent: ISSUE_PARENT,
    text: "Too wide.",
  });
  const read = [...nodes.filter((node) => node.id !== IDS.r1), reason];
  const tree = assembleTree(read, kept, new Map([...placed, [rowIdOf("comment", IDS.reply1), R1]]));
  expect(tree.rows.get(R1)).toMatchObject({ kept: true, state: "gone" });
  expect(tree.rows.get(rowIdOf("comment", IDS.reply1))).toMatchObject({ depth: 4, parent: R1 });
});

test("you are here: what waits on the reader in the branch they wrote in last, else what waits anywhere, newest first, else the newest", () => {
  const nodes = underTheIssue();
  const placed = new Map<string, string | null>([
    [Q1, POST],
    [R1, Q1],
  ]);
  const tree = assembleTree(nodes, new Map(), placed);
  expect(hereOf(tree, READER.id, true)).toBe(R1);
  expect(hereOf(tree, READER.id, false)).toBe(R1);
  const other = treeNode({
    id: IDS.q2,
    kind: "ask",
    made_at: "2026-12-20T10:05:00Z",
    parent: ISSUE_PARENT,
    text: "A question in another branch.",
  });
  const two = assembleTree([...nodes, other], new Map(), placed);
  expect(hereOf(two, READER.id, true)).toBe(R1);
  expect(hereOf(two, "someone-else", true)).toBe(rowIdOf("ask", IDS.q2));
  const settled = assembleTree(
    nodes.map((node) => (node.id === IDS.r1 ? { ...node, state: "settled" as const } : node)),
    new Map(),
    placed
  );
  expect(hereOf(settled, READER.id, true)).toBe(R1);
  expect(hereOf(assembleTree([]), READER.id, true)).toBe(undefined);
});

test("a row the reader wrote stays where they wrote it: first under its parent, or after the sibling it followed", () => {
  const nodes = underTheIssue();
  expect(assembleTree(nodes).roots).toEqual([POST, Q1, R1]);
  const first = assembleTree(nodes, new Map(), new Map(), new Map([[R1, { after: null }]]));
  expect(first.roots).toEqual([R1, POST, Q1]);
  const after = assembleTree(nodes, new Map(), new Map(), new Map([[R1, { after: POST }]]));
  expect(after.roots).toEqual([POST, R1, Q1]);
  const lost = assembleTree(
    nodes,
    new Map(),
    new Map(),
    new Map([[R1, { after: "comment/gone" }]])
  );
  expect(lost.roots).toEqual([POST, Q1, R1]);
});
