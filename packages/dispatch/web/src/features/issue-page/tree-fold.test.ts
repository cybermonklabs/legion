import { expect, test } from "bun:test";

import type { TreeNode } from "./issue-tree";
import type { NodeType } from "./page-words";
import {
  DRAWN_LEVELS,
  type DrawnRow,
  frontier,
  NARROW_LEVELS,
  NOTHING_OPENED,
  pathAlong,
  treeRows,
} from "./tree-fold";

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

function idsOf(rows: readonly DrawnRow[]): string[] {
  return rows.map((row) => (row.kind === "deeper" ? `more:${row.of.id}` : row.node.id));
}

function rowOf(rows: readonly DrawnRow[], id: string): DrawnRow | undefined {
  return rows.find((row) => row.kind === "node" && row.node.id === id);
}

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

test("the path to an open question is unfolded whatever its depth", () => {
  for (const depth of [1, 2, 6]) {
    const root = issueWithQuestionAt(depth);
    const rows = treeRows(root);
    const question = rowOf(rows, "question");
    expect(question, `no row for a question ${depth} levels down`).toBeDefined();
    expect(question?.kind === "node" ? question.level : 0).toBe(depth + 1);
    for (let level = 1; level < depth; level += 1) {
      const above = rowOf(rows, `doc-${level}`);
      expect(above?.kind === "node" ? above.expanded : undefined).toBe(true);
    }
  }
});

test("every other branch is folded to its first level with a count of what it holds", () => {
  const rows = treeRows(issueWithQuestionAt(2));
  const other = rowOf(rows, "other");
  expect(other?.kind === "node" ? other.expanded : undefined).toBe(false);
  expect(other?.kind === "node" ? other.folded : undefined).toBe(3);
  expect(idsOf(rows)).not.toContain("other#b-1");
});

test("a question's rows are not counted against the fold", () => {
  const withQuestion = issueWithQuestionAt(2);
  const answered = node("CORE-1", "issue", [
    node("doc-1", "document", [node("question", "ask", [], { state: "answered" })]),
    withQuestion.children[1] as TreeNode,
  ]);
  const before = idsOf(treeRows(withQuestion));
  const after = idsOf(treeRows(answered));
  expect(before).toContain("question");
  expect(after).not.toContain("question");
  expect(after.filter((id) => !before.includes(id))).toEqual([]);
  expect(after.length).toBeLessThan(before.length);
});

function proved(id: string): TreeNode {
  return node(id, "requirement", [node(`${id}-check`, "check", [], { state: "passed" })], {
    counts: { checks: 1, planTasks: 0 },
  });
}

test("a branch that holds nothing open arrives folded, with a count of what it holds", () => {
  const rows = treeRows(node("CORE-1", "issue", [proved("spec#b-r1")]));
  expect(idsOf(rows)).toEqual(["CORE-1", "spec#b-r1"]);
  const branch = rowOf(rows, "spec#b-r1");
  expect(branch?.kind === "node" ? branch.expanded : undefined).toBe(false);
  expect(branch?.kind === "node" ? branch.folded : undefined).toBe(1);
});

test("the path to an open question arrives unfolded and nothing beside it does", () => {
  const rows = treeRows(
    node("CORE-1", "issue", [
      node("spec", "document", [node("spec#b-q1", "ask", [], { question: true, state: "open" })]),
      proved("spec#b-r1"),
    ])
  );
  expect(idsOf(rows)).toEqual(["CORE-1", "spec", "spec#b-q1", "spec#b-r1"]);
  const above = rowOf(rows, "spec");
  expect(above?.kind === "node" ? above.expanded : undefined).toBe(true);
});

test("an open question is open and an answered one is not", () => {
  const rows = treeRows(
    node("CORE-1", "issue", [
      node("asked", "document", [node("asked#b-q", "ask", [], { question: true, state: "open" })]),
      node("answered", "document", [node("answered#b-q", "ask", [], { state: "answered" })]),
    ])
  );
  expect(idsOf(rows)).toEqual(["CORE-1", "asked", "asked#b-q", "answered"]);
  const settled = rowOf(rows, "answered");
  expect(settled?.kind === "node" ? settled.folded : undefined).toBe(1);
});

test("a check that has not passed is open and a passed one is not", () => {
  for (const state of [
    "failed",
    "no-result",
    "older",
    "retracted",
    "unmarked",
    "unreadable",
  ] as const) {
    const rows = treeRows(
      node("CORE-1", "issue", [
        node("spec#b-r1", "requirement", [node("v#b-c1", "check", [], { state })], {
          counts: { checks: 1, planTasks: 0 },
        }),
      ])
    );
    expect(idsOf(rows), `a ${state} check is drawn nowhere`).toEqual([
      "CORE-1",
      "spec#b-r1",
      "v#b-c1",
    ]);
  }
  expect(idsOf(treeRows(node("CORE-1", "issue", [proved("spec#b-r1")])))).toEqual([
    "CORE-1",
    "spec#b-r1",
  ]);
});

test("a decision waiting for the reader's review is open and a settled one is not", () => {
  const rows = treeRows(
    node("CORE-1", "issue", [
      node(
        "spec#b-q1",
        "ask",
        [node("spec#b-d1", "decision", [], { state: "waiting_review", waiting: true })],
        { state: "answered" }
      ),
      node("spec#b-q2", "ask", [node("spec#b-d2", "decision", [], { state: "kept" })], {
        state: "answered",
      }),
    ])
  );
  expect(idsOf(rows)).toEqual(["CORE-1", "spec#b-q1", "spec#b-d1", "spec#b-q2"]);
  const settled = rowOf(rows, "spec#b-q2");
  expect(settled?.kind === "node" ? settled.folded : undefined).toBe(1);
});

test("a plan task is not open, and the check beside it is what opens their branch", () => {
  const settled = treeRows(
    node("CORE-1", "issue", [
      node(
        "spec#b-r1",
        "requirement",
        [node("plan-md#b-t1", "plan_task"), node("v#b-c1", "check", [], { state: "passed" })],
        { counts: { checks: 1, planTasks: 1 } }
      ),
      proved("spec#b-r2"),
    ])
  );
  expect(idsOf(settled)).toEqual(["CORE-1", "spec#b-r1", "spec#b-r2"]);
  const folded = rowOf(settled, "spec#b-r1");
  expect(folded?.kind === "node" ? folded.expanded : undefined).toBe(false);
  expect(folded?.kind === "node" ? folded.folded : undefined).toBe(2);

  const open = treeRows(
    node("CORE-1", "issue", [
      node(
        "spec#b-r1",
        "requirement",
        [node("plan-md#b-t1", "plan_task"), node("v#b-c1", "check", [], { state: "failed" })],
        { counts: { checks: 1, planTasks: 1 } }
      ),
      proved("spec#b-r2"),
    ])
  );
  expect(idsOf(open)).toEqual(["CORE-1", "spec#b-r1", "plan-md#b-t1", "v#b-c1", "spec#b-r2"]);
});

test("a requirement no check serves is open, and one outside the coverage read is not", () => {
  const rows = treeRows(
    node("CORE-1", "issue", [
      node("spec", "document", [
        node("spec#b-r1", "requirement", [], { counts: { checks: 0, planTasks: 0 } }),
      ]),
      node("branch", "document", [node("branch#b-r1", "requirement")]),
    ])
  );
  expect(idsOf(rows)).toEqual(["CORE-1", "spec", "spec#b-r1", "branch"]);
  const outside = rowOf(rows, "branch");
  expect(outside?.kind === "node" ? outside.folded : undefined).toBe(1);
});

function chain(length: number): TreeNode {
  let deepest = node(`doc-${length}`, "document", [node("note", "callout")]);
  for (let at = length - 1; at > 0; at -= 1) {
    deepest = node(`doc-${at}`, "document", [deepest]);
  }
  return node("CORE-1", "issue", [deepest]);
}

function openedChain(length: number) {
  return {
    branches: new Set(Array.from({ length }, (_, at) => `doc-${at + 1}`)),
    closed: new Set<string>(),
    deeper: new Set<string>(),
  };
}

test("a branch the reader opens below the drawn levels is one row saying how many it holds", () => {
  const root = chain(4);
  const opened = treeRows(root, openedChain(4));
  expect(idsOf(opened)).toEqual(["CORE-1", "doc-1", "doc-2", "doc-3", "more:doc-3"]);
  const more = opened.at(-1);
  expect(more?.kind === "deeper" ? more.held : 0).toBe(2);
  expect(more?.kind === "deeper" ? more.level : 0).toBe(DRAWN_LEVELS + 2);
  const branch = rowOf(opened, "doc-3");
  expect(branch?.kind === "node" ? branch.folded : undefined).toBe(2);
  expect(branch?.kind === "node" ? branch.expanded : undefined).toBe(true);
  const inPlace = treeRows(root, { ...openedChain(4), deeper: new Set(["doc-3"]) });
  expect(idsOf(inPlace)).toContain("doc-4");
});

test("below 1024 px one level is drawn below the node the outline is on", () => {
  const opened = treeRows(chain(2), openedChain(2), [], NARROW_LEVELS);
  expect(idsOf(opened)).toEqual(["CORE-1", "doc-1", "more:doc-1"]);
});

test("a branch the reader opens stays open though nothing in it is open", () => {
  const root = node("CORE-1", "issue", [proved("spec#b-r1")]);
  expect(idsOf(treeRows(root))).toEqual(["CORE-1", "spec#b-r1"]);
  const opened = treeRows(root, {
    branches: new Set(["spec#b-r1"]),
    closed: new Set(),
    deeper: new Set(),
  });
  expect(idsOf(opened)).toEqual(["CORE-1", "spec#b-r1", "spec#b-r1-check"]);
  const branch = rowOf(opened, "spec#b-r1");
  expect(branch?.kind === "node" ? branch.expanded : undefined).toBe(true);
});

test("a replaced decision folds to one line with a count, and is not deleted", () => {
  const root = node("CORE-1", "issue", [
    node("spec#b-d1", "decision", [node("question", "ask", [], { question: true })], {
      replaced: true,
    }),
  ]);
  const rows = treeRows(root);
  const replaced = rowOf(rows, "spec#b-d1");
  expect(replaced?.kind === "node" ? replaced.folded : undefined).toBe(1);
  expect(idsOf(rows)).not.toContain("question");
  const opened = treeRows(root, {
    branches: new Set(["spec#b-d1"]),
    closed: new Set(),
    deeper: new Set(),
  });
  expect(idsOf(opened)).toContain("question");
});

test("a branch the reader folds shut stays shut, whatever drew it open", () => {
  const root = node("CORE-1", "issue", [
    node("spec#b-r1", "requirement", [
      node("verification-md#b-c1", "check", [], { state: "no-result" }),
    ]),
    node("doc-1", "document", [node("question", "ask", [], { question: true, state: "open" })]),
  ]);
  expect(idsOf(treeRows(root))).toEqual([
    "CORE-1",
    "spec#b-r1",
    "verification-md#b-c1",
    "doc-1",
    "question",
  ]);
  const folded = treeRows(root, {
    branches: new Set(),
    closed: new Set(["spec#b-r1", "doc-1"]),
    deeper: new Set(),
  });
  expect(idsOf(folded)).toEqual(["CORE-1", "spec#b-r1", "doc-1"]);
  const requirement = rowOf(folded, "spec#b-r1");
  expect(requirement?.kind === "node" ? requirement.expanded : undefined).toBe(false);
  expect(requirement?.kind === "node" ? requirement.folded : undefined).toBe(1);
  const reopened = treeRows(root, {
    branches: new Set(["spec#b-r1", "doc-1"]),
    closed: new Set(),
    deeper: new Set(),
  });
  expect(idsOf(reopened)).toContain("verification-md#b-c1");
  expect(idsOf(reopened)).toContain("question");
});

test("the frontier holds every node above an open question and no question itself", () => {
  expect([...frontier(issueWithQuestionAt(2))].sort()).toEqual(["CORE-1", "doc-1"]);
});

test("below 1024 px the frontier's paths are drawn whatever their depth", () => {
  const root = issueWithQuestionAt(3);
  const rows = treeRows(root, NOTHING_OPENED, [], NARROW_LEVELS);
  expect(idsOf(rows)).toEqual(["CORE-1", "doc-1", "doc-2", "question", "other"]);
  expect(rowOf(rows, "question")?.level).toBe(4);
  const other = rowOf(rows, "other");
  expect(other?.kind === "node" ? other.folded : undefined).toBe(3);
  const doc = rowOf(rows, "doc-1");
  const inside = treeRows(
    doc?.kind === "node" ? doc.node : root,
    NOTHING_OPENED,
    ["CORE-1"],
    NARROW_LEVELS
  );
  expect(idsOf(inside)).toEqual(["doc-1", "doc-2", "question"]);
});

test("an exact path locates the named placement of a node drawn twice", () => {
  const first = node("decision", "decision", [], { text: "First placement" });
  const second = node("decision", "decision", [], { text: "Second placement" });
  const root = node("CORE-1", "issue", [
    node("first", "ask", [first]),
    node("second", "ask", [second]),
  ]);
  expect(pathAlong(root, ["CORE-1", "first", "decision"])?.at(-1)).toBe(first);
  expect(pathAlong(root, ["CORE-1", "second", "decision"])?.at(-1)).toBe(second);
  expect(pathAlong(root, ["CORE-1", "decision"])).toBeUndefined();
});
