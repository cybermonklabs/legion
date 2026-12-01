import { expect, test } from "bun:test";

import type { TreeNode } from "./issue-tree";
import type { NodeType } from "./page-words";
import { type DrawnRow, indentOf, NOTHING_OPENED, treeRows, zoomBreadcrumb } from "./tree-fold";

/**
 * The fold, over a tree built by hand: every level is drawn, unfolded, and a row is folded only
 * where the reader folded it (dispatch://INFRA-6968's design part 5.1, part T's R11).
 */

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

/** The ids of every row drawn, in reading order. */
function idsOf(rows: readonly DrawnRow[]): string[] {
  return rows.map((row) => row.node.id);
}

function rowOf(rows: readonly DrawnRow[], id: string): DrawnRow | undefined {
  return rows.find((row) => row.node.id === id);
}

/** An issue whose open question sits `depth` levels below it, inside a chain of documents, with
 *  one other document of three blocks beside it, which holds nothing open. */
function issueWithQuestionAt(depth: number): TreeNode {
  let deepest = node("question", "ask", [], { question: true, state: "open" });
  for (let level = depth - 1; level > 0; level -= 1) {
    deepest = node(`doc-${level}`, "document", [deepest]);
  }
  const other = node("other", "document", [
    node("other#b-1", "requirement"),
    node("other#b-2", "requirement"),
    node("other#b-3", "requirement"),
  ]);
  return node("CORE-1", "issue", [deepest, other]);
}

// Design part 5.1: every level is drawn at every width, whatever is open in it - a question's
// path and a branch that holds nothing open alike, a replaced decision's branch too - and no
// branch folds to a counted line.
test("every branch is drawn unfolded at every depth, whatever it holds", () => {
  const rows = treeRows(
    node("CORE-1", "issue", [
      issueWithQuestionAt(6).children[0] ?? node("none", "document"),
      node("decisions-md#b-d1", "decision", [node("asked", "ask")], { replaced: true }),
      node("spec#b-r1", "requirement", [node("v#b-c1", "check", [], { state: "passed" })]),
    ])
  );
  expect(idsOf(rows)).toEqual([
    "CORE-1",
    "doc-1",
    "doc-2",
    "doc-3",
    "doc-4",
    "doc-5",
    "question",
    "decisions-md#b-d1",
    "asked",
    "spec#b-r1",
    "v#b-c1",
  ]);
  expect(rowOf(rows, "question")?.level).toBe(7);
  for (const id of ["doc-1", "doc-5", "decisions-md#b-d1", "spec#b-r1"]) {
    expect(rowOf(rows, id), `${id} is not drawn open`).toMatchObject({ expanded: true });
    expect(rowOf(rows, id)?.folded, `${id} says it holds rows nobody sees`).toBeUndefined();
  }
  expect(rowOf(rows, "question")?.expanded).toBeUndefined();
});

// R1: the fold control says Fold and ArrowLeft folds, so every branch with children folds by the
// reader's hand, and draws what it holds as a count until it is unfolded again.
test("a branch the reader folds shut stays shut with a count of what it holds, and unfolds whole", () => {
  const root = issueWithQuestionAt(3);
  const folded = treeRows(root, { closed: new Set(["doc-1", "other"]) });
  expect(idsOf(folded)).toEqual(["CORE-1", "doc-1", "other"]);
  expect(rowOf(folded, "doc-1")).toMatchObject({ expanded: false, folded: 2 });
  expect(rowOf(folded, "other")).toMatchObject({ expanded: false, folded: 3 });
  // The issue is the tree's root, drawn open whatever is closed.
  expect(idsOf(treeRows(root, { closed: new Set(["CORE-1"]) }))).toContain("question");
  expect(idsOf(treeRows(root, NOTHING_OPENED))).toEqual(idsOf(treeRows(root)));
  expect(idsOf(treeRows(root))).toEqual([
    "CORE-1",
    "doc-1",
    "doc-2",
    "question",
    "other",
    "other#b-1",
    "other#b-2",
    "other#b-3",
  ]);
});

// Root R16: every level is drawn, and past six levels a row's indent stops growing, so its words
// keep their width at 390 px. The issue is no row, so the outline's first row is level 1.
test("the indent stops growing past six levels", () => {
  let deepest = node("reply-9", "comment");
  for (let at = 8; at > 0; at -= 1) deepest = node(`reply-${at}`, "comment", [deepest]);
  const rows = treeRows(node("CORE-1", "issue", [deepest]))
    .slice(1)
    .map((row) => ({ ...row, level: row.level - 1 }));
  expect(idsOf(rows)).toEqual(Array.from({ length: 9 }, (_, at) => `reply-${at + 1}`));
  expect(rows.map((row) => indentOf(row.level))).toEqual([0, 1, 2, 3, 4, 5, 5, 5, 5]);
});

// `.` zooms into a node under the breadcrumb of its ancestors from the issue down, and the rows
// drawn from it keep their path from the issue.
test("a zoom draws its node's branch under the breadcrumb of its ancestors", () => {
  const root = issueWithQuestionAt(3);
  expect(zoomBreadcrumb(root, undefined)).toEqual([]);
  const doc = rowOf(treeRows(root), "doc-1")?.node ?? root;
  const inside = treeRows(doc, NOTHING_OPENED, ["CORE-1"]);
  expect(idsOf(inside)).toEqual(["doc-1", "doc-2", "question"]);
  expect(rowOf(inside, "question")?.trail).toEqual(["CORE-1", "doc-1", "doc-2"]);
  expect(zoomBreadcrumb(root, "doc-1").map((one) => one.id)).toEqual(["CORE-1"]);
});
