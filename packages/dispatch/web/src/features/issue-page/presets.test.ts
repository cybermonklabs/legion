import { beforeAll, expect, test } from "bun:test";

import type { DisplayTree } from "@legion/contracts";
import { actorLabelText } from "../refs/AgentName";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { deletedLineText } from "../refs/post-marks";
import type { TreeNode } from "./issue-tree";
import { NODE_TYPE_NAMES, type NodeType, type Preset } from "./page-words";
import { filterSignals, isFilter, presetView } from "./presets";
import { parentLinkWords } from "./projection-fixture";
import { type DrawnRow, NOTHING_OPENED, treeRows } from "./tree-fold";
import { everythingOpened } from "./tree-keys";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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

function statement(
  id: string,
  children: readonly TreeNode[] = [],
  extra: Partial<TreeNode> = {}
): TreeNode {
  return node(id, "requirement", children, { statement: true, ...extra });
}

function idsOf(rows: readonly DrawnRow[]): string[] {
  return rows.map((row) => (row.kind === "deeper" ? `more:${row.of.id}` : row.node.id));
}

function drawn(root: TreeNode, preset: Preset, query = ""): string[] {
  const view = presetView(root, preset, query);
  const fold = view.filtering ? everythingOpened(view.root) : NOTHING_OPENED;
  const rows = treeRows(view.root, fold);
  return idsOf(view.rootRow ? rows : rows.slice(1));
}

function parentLines(root: TreeNode): Record<string, string> {
  const lines: Record<string, string> = {};
  const walk = (at: TreeNode): void => {
    if (at.parentLine !== undefined) {
      lines[at.id] = `${at.parentLine.type}: ${parentLinkWords(at.parentLine)}`;
    }
    for (const child of at.children) walk(child);
  };
  walk(root);
  return lines;
}

function issue(): TreeNode {
  const check = (transcluded: boolean) =>
    node("verification#b-c1", "check", [node("result-1", "result", [], { transcluded })], {
      state: "failed",
      transcluded,
    });
  return node("CORE-1", "issue", [
    node(
      "ask-1",
      "ask",
      [
        statement("spec#b-r1", [check(false), node("plan#b-t1", "plan_task")]),
        node("decision-1", "decision", [], { state: "kept" }),
      ],
      { state: "answered", text: "Which layout does the page take? The three pictures show it." }
    ),
    statement("spec#b-r2", [
      check(true),
      node("plan#b-t1", "plan_task", [], { transcluded: true }),
    ]),
    node("comment-1", "comment", [
      node("plan#b-t2", "plan_task"),
      node("decision-2", "decision", [], { state: "waiting_review", waiting: true }),
    ]),
    node("ask-2", "ask", [], { question: true, state: "open" }),
  ]);
}

test("with no filter on the view is the whole tree, folded to the frontier", () => {
  const root = issue();
  const view = presetView(root, "conversation", "");
  expect(view.filtering).toBe(false);
  expect(view.rootRow).toBe(true);
  expect(drawn(root, "conversation")).toEqual(idsOf(treeRows(root)));
  expect(parentLines(view.root)).toEqual({});
});

test("with no filter on the spec's memo callout is no row, unless the address names it", () => {
  const memo = node("spec#b-summary", "callout");
  const root = node("CORE-1", "issue", [memo, node("ask-1", "ask")]);
  const ids = (view: { root: TreeNode }) => view.root.children.map((child) => child.id);
  expect(ids(presetView(root, "conversation", "", new Set(), memo.id))).toEqual(["ask-1"]);
  expect(ids(presetView(root, "conversation", "", new Set([memo.id]), memo.id))).toEqual([
    "spec#b-summary",
    "ask-1",
  ]);
});

test("a filter by words with no filter on opens the path down to what it matched", () => {
  const root = issue();
  const view = presetView(root, "conversation", "b-t2");
  expect(view.filtering).toBe(true);
  expect([...view.context]).toEqual(["comment-1", "CORE-1"]);
  expect(drawn(root, "conversation", "b-t2")).toEqual(["CORE-1", "comment-1", "plan#b-t2"]);
});

test("Spec draws the requirements as rows, the issue as none, and the ask above one as its line", () => {
  const root = issue();
  const view = presetView(root, "spec", "");
  expect(view.rootRow).toBe(false);
  expect(view.matches).toBe(2);
  expect(drawn(root, "spec")).toEqual(["spec#b-r1", "spec#b-r2"]);
  expect(parentLines(view.root)).toEqual({
    "spec#b-r1": "ask: Which layout does the page take?",
  });
});

// The Spec filter draws and counts statements alone. Schema version 23 adds two kinds of
// block, and neither is a statement: a `component` holds a part of the software, or an interface
// between two parts, that statements of The Spec are about, and a `conclusion` records what a
// change found. So Spec draws neither, and the conversation draws each where it stands. A
// component is drawn in the conversation: the Spec view (`spec-filter/spec-decided-by.ts`) groups
// the statements alone and draws every other row it is given below all of them.
test("Spec draws no component and no conclusion, and the conversation draws each where it stands", () => {
  const read = node("spec#b-read", "component", [], { text: "The tree read." });
  const root = node(issue().id, "issue", [
    statement("spec#b-names", [], { text: "The page names each component." }),
    node("spec#b-page", "component", [], { text: "The issue page." }),
    node("comment-parts", "comment", [read], { text: "Which parts does this change touch?" }),
    node("notes#b-found", "conclusion", [], { text: "The files differ from the approved spec." }),
  ]);
  const view = presetView(root, "spec", "");
  expect(drawn(root, "spec")).toEqual(["spec#b-names"]);
  expect(view.matches).toBe(1);
  expect(filterSignals(root, "").spec).toEqual({ count: 1 });
  expect(drawn(root, "spec", "tree read")).toEqual([]);
  // The conversation draws both at their places, folded to the frontier: the component under a
  // comment is under that comment's row, and the words filter finds it there.
  expect(drawn(root, "conversation")).toEqual([
    "CORE-1",
    "spec#b-names",
    "spec#b-page",
    "comment-parts",
    "notes#b-found",
  ]);
  expect(drawn(root, "conversation", "tree read")).toEqual([
    "CORE-1",
    "comment-parts",
    "spec#b-read",
  ]);
});

test("Verification draws each requirement as context with its checks under it and their results", () => {
  const root = issue();
  const view = presetView(root, "verification", "");
  expect(drawn(root, "verification")).toEqual([
    "spec#b-r1",
    "verification#b-c1",
    "result-1",
    "spec#b-r2",
    "verification#b-c1",
    "result-1",
  ]);
  expect([...view.context].sort()).toEqual(["spec#b-r1", "spec#b-r2"]);
  expect(view.matches).toBe(1);
  expect(parentLines(view.root)).toEqual({
    "spec#b-r1": "ask: Which layout does the page take?",
  });
});

test("Plan draws each plan task once, its requirement or comment one line on its row", () => {
  const root = issue();
  const view = presetView(root, "plan", "");
  expect(drawn(root, "plan")).toEqual(["plan#b-t1", "plan#b-t2"]);
  expect(view.matches).toBe(2);
  expect(view.context.size).toBe(0);
  expect(parentLines(view.root)).toEqual({
    "plan#b-t1": "requirement: spec#b-r1",
    "plan#b-t2": "comment: comment-1",
  });
});

test("Decisions draws the asks and decisions, a decision under its ask and another's parent a line", () => {
  const root = issue();
  const view = presetView(root, "decisions", "");
  expect(drawn(root, "decisions")).toEqual(["ask-1", "decision-1", "decision-2", "ask-2"]);
  expect(view.matches).toBe(4);
  expect(parentLines(view.root)).toEqual({ "decision-2": "comment: comment-1" });
});

test("a node the address names is drawn whatever the filter", () => {
  const root = issue();
  const view = presetView(root, "spec", "", new Set(["comment-1"]));
  expect(idsOf(treeRows(view.root, everythingOpened(view.root))).slice(1)).toEqual([
    "spec#b-r1",
    "spec#b-r2",
    "comment-1",
  ]);
  expect(view.matches).toBe(2);
});

test("each filter's signal is its count, with what of it asks something of the reader", () => {
  expect(filterSignals(issue(), "")).toEqual({
    decisions: { count: 4, flag: { count: 1, word: "to_review" } },
    plan: { count: 2, unit: "steps" },
    spec: { count: 2 },
    verification: { count: 1, flag: { count: 1, word: "failing" } },
  });
  expect(filterSignals(issue(), "b-t2").plan.count).toBe(1);
});

test("a waiting decision outside the review list is not counted as to review", () => {
  const root = node("CORE-1", "issue", [
    node("decision-1", "decision", [], { state: "waiting_review", waiting: true }),
    node("decision-2", "decision", [], { state: "waiting_review" }),
  ]);
  expect(filterSignals(root, "").decisions).toEqual({
    count: 2,
    flag: { count: 1, word: "to_review" },
  });
});

test("the Decisions count holds an agent's decision under an answered question as its own entry", () => {
  const answer = {
    at: "2026-11-14T08:00:00Z",
    by: { id: "alice", kind: "user" as const },
    selected: [],
    text: "Yes.",
  };
  const root = node("CORE-1", "issue", [
    node("ask-1", "ask", [node("decision-1", "decision")], { answer, state: "answered" }),
    node("ask-2", "ask", [node("decision-2", "decision")], { question: true, state: "open" }),
    node("decision-3", "decision"),
  ]);
  expect(filterSignals(root, "").decisions).toEqual({ count: 5 });
});

test("a parent line carries the parent's own address", () => {
  const root = node("CORE-1", "issue", [
    statement("spec#b-r1", [node("plan#b-t1", "plan_task")], {
      reference: "dispatch://CORE-1/spec#b-r1",
    }),
    node("comment-1", "comment", [node("plan#b-t2", "plan_task")]),
  ]);
  const lines = presetView(root, "plan", "").root.children.map((task) => task.parentLine);
  expect(lines).toEqual([
    {
      id: "spec#b-r1",
      reference: "dispatch://CORE-1/spec#b-r1",
      text: "spec#b-r1",
      type: "requirement",
    },
    { id: "comment-1", text: "comment-1", type: "comment" },
  ]);
});

test("a parent line carries a deleted or an edited parent's marks", () => {
  const by = { id: "alice", kind: "user" };
  const root = node("CORE-1", "issue", [
    node("comment-1", "comment", [node("plan#b-t1", "plan_task")], {
      deletedAt: "2026-11-05T12:00:00Z",
      deletedBy: by,
      text: "Deleted by alice · 2026-11-05T12:00:00Z",
    }),
    node("message-1", "message", [node("plan#b-t2", "plan_task")], {
      editedAt: "2026-11-05T13:00:00Z",
    }),
    node("comment-2", "comment", [node("plan#b-t3", "plan_task")]),
  ]);
  const lines = presetView(root, "plan", "").root.children.map((task) => task.parentLine);
  expect(lines).toEqual([
    {
      deletedAt: "2026-11-05T12:00:00Z",
      deletedBy: by,
      id: "comment-1",
      text: "Deleted by alice · 2026-11-05T12:00:00Z",
      type: "comment",
    },
    { editedAt: "2026-11-05T13:00:00Z", id: "message-1", text: "message-1", type: "message" },
    { id: "comment-2", text: "comment-2", type: "comment" },
  ]);
});

test("a parent's line draws its ellipsis only where the cut ended inside a sentence", () => {
  const kept = [
    "Which of the three layouts does the page take when a reader opens",
    "an issue that holds many asks and",
  ].join(" ");
  const root = node("CORE-1", "issue", [
    node("ask-1", "ask", [statement("spec#b-r1")], {
      state: "answered",
      text: `${kept} many comments?`,
    }),
    node("ask-2", "ask", [statement("spec#b-r2")], {
      state: "answered",
      text: "Which layout does the page take? The three pictures show it.",
    }),
  ]);
  const view = presetView(root, "spec", "");
  expect(drawn(root, "spec")).toEqual(["spec#b-r1", "spec#b-r2"]);
  const [long, short] = view.root.children.map((row) =>
    row.parentLine === undefined ? undefined : parentLinkWords(row.parentLine)
  );
  expect(long).toEndWith("…");
  expect(long).toBe(`${kept}…`);
  expect(short).toBe("Which layout does the page take?");
});

test("a parent whose reading opens with a heading draws that heading alone as its line", () => {
  const heading = "Which layout the page takes";
  const reading: DisplayTree = {
    content: [
      { attrs: { level: 2 }, content: [{ text: heading, type: "text" }], type: "heading" },
      { content: [{ text: "The three pictures show it.", type: "text" }], type: "paragraph" },
    ],
    type: "doc",
  };
  const text = `## ${heading}\n\nThe three pictures show it.`;
  const root = node("CORE-1", "issue", [
    node("ask-1", "ask", [statement("spec#b-r1")], {
      state: "answered",
      text,
      tree: reading,
    }),
    node("ask-2", "ask", [statement("spec#b-r2")], { state: "answered", text }),
  ]);
  expect(parentLines(presetView(root, "spec", "").root)).toEqual({
    "spec#b-r1": `ask: ${heading}`,
    "spec#b-r2": `ask: ${heading}`,
  });
});

test("a parent with no words is drawn on its child's row as its kind's word, never its id", () => {
  const ruled: DisplayTree = { content: [{ type: "horizontal_rule" }], type: "doc" };
  const root = node("CORE-1", "issue", [
    statement("spec#b-r1", [node("plan#b-t1", "plan_task")], { text: "" }),
    node("comment-1", "comment", [node("plan#b-t2", "plan_task")], { text: "---", tree: ruled }),
    node("ask-1", "ask", [node("plan#b-t3", "plan_task")], { state: "answered", text: "" }),
  ]);
  const view = presetView(root, "plan", "");
  expect(drawn(root, "plan")).toEqual(["plan#b-t1", "plan#b-t2", "plan#b-t3"]);
  expect(parentLines(view.root)).toEqual({
    "plan#b-t1": `requirement: ${NODE_TYPE_NAMES.requirement}`,
    "plan#b-t2": `comment: ${NODE_TYPE_NAMES.comment}`,
    "plan#b-t3": `ask: ${NODE_TYPE_NAMES.ask}`,
  });
  for (const row of view.root.children) {
    const line = row.parentLine;
    expect(line === undefined ? undefined : parentLinkWords(line)).not.toBe(line?.id);
  }
});

test("the words filter matches the words a node draws, never its stored source", () => {
  const reading: DisplayTree = {
    content: [
      {
        content: [
          { marks: [{ type: "strong" }], text: "bold", type: "text" },
          { text: " text", type: "text" },
        ],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  const root = node("CORE-1", "issue", [
    node("comment-1", "comment", [], { text: "**bold** text", tree: reading }),
  ]);
  expect(presetView(root, "conversation", "bold text").matches).toBe(1);
  expect(drawn(root, "conversation", "bold text")).toEqual(["CORE-1", "comment-1"]);
  const markup = presetView(root, "conversation", "**");
  expect(markup.matches).toBe(0);
  expect(markup.root.children).toEqual([]);
});

test("the words filter matches a deleted post by no words", () => {
  const session = { id: "0f8e2c4a-1111-4222-8333-444455556666", kind: "session" } as const;
  const deletion = { at: "2026-11-05T12:00:00Z", by: session };
  const root = node("CORE-1", "issue", [
    node("comment-1", "comment", [], {
      deletedAt: deletion.at,
      deletedBy: session,
      text: `${deletedLineText(deletion, { label: actorLabelText })} · ${deletion.at}`,
    }),
    node("comment-2", "comment", [], { text: "Ship it on Friday." }),
  ]);
  const queries = [actorLabelText(session), "0f8e", "2026-11-05T12", "deleted by", "friday"];
  expect(
    Object.fromEntries(
      queries.map((query) => [
        query,
        drawn(root, "conversation", query).filter((id) => id.startsWith("comment")),
      ])
    )
  ).toEqual({
    [actorLabelText(session)]: [],
    "0f8e": [],
    "2026-11-05T12": [],
    "deleted by": [],
    friday: ["comment-2"],
  });
});

test("Dashboard and Conversation are no filter, and the four views are", () => {
  expect(isFilter("dashboard")).toBe(false);
  expect(isFilter("conversation")).toBe(false);
  for (const filter of ["spec", "verification", "plan", "decisions"] as const) {
    expect(isFilter(filter), filter).toBe(true);
  }
});

test("Threads is no filter", () => {
  expect(isFilter("threads")).toBe(false);
});
