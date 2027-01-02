import { expect, test } from "bun:test";

import { referenceHref } from "../../refs/routes";
import { type AssembledTree, answerRowId, assembleTree, type TreeRow } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { rowIdOf } from "../row-id";
import { answered, KEY, READER, treeNode } from "../tree-fixtures";
import {
  besideOf,
  decisionEntries,
  decisionsNotAbove,
  decisionsOf,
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

function rowIn(tree: AssembledTree, id: string): TreeRow {
  const row = tree.rows.get(id);
  if (row === undefined) throw new Error(`the tree holds no ${id}`);
  return row;
}

type NodeWith = Partial<ConversationNode> & Pick<ConversationNode, "id" | "kind" | "text">;

function statement(
  id: string,
  parent: ConversationNode | null,
  more: object = {}
): ConversationNode {
  return treeNode(
    {
      id,
      kind: "requirement",
      made_at: "2026-12-20T13:00:00Z",
      state: "settled",
      text: `Statement ${id}.`,
      ...more,
    } as NodeWith,
    parent
  );
}

const STATEMENT_IDS = {
  a: "3f0c8e21-6b47-4d95-a1e3-7c2b9d5f8a10",
  b: "7a5d2c94-1e38-4f60-b9c7-4d1e8a3f6b25",
  c: "c2e9b716-4d83-4a05-9f12-8b6c3e7d1a94",
  d: "5b8f1a36-9c24-4e71-8d50-2f7a6c9e3b18",
} as const;

const statementRow = (id: string): string => rowIdOf("requirement", id);

test("the decisions of a statement are the answer above it, then each further source it names, each once", () => {
  const tree = assembleTree(viewNodes());
  const of = (id: string) => decisionsOf(tree, rowIn(tree, id));
  expect(of(VIEW_ROWS.r1)).toEqual([VIEW_ROWS.answer1]);
  expect(of(VIEW_ROWS.r2)).toEqual([VIEW_ROWS.answer1, VIEW_ROWS.answer2]);
  expect(of(VIEW_ROWS.r3)).toEqual([VIEW_ROWS.answer2, VIEW_ROWS.constraint]);
  expect(of(VIEW_ROWS.r4)).toEqual([VIEW_ROWS.post]);
});

test("a statement's own answer named again among its further sources stands once, first", () => {
  const tree = assembleTree(
    informedBy([
      `dispatch://${KEY}/comment/${VIEW_IDS.post}`,
      `dispatch://${KEY}/ask/${VIEW_IDS.q1}`,
      `dispatch://${KEY}/comment/${VIEW_IDS.post}`,
      `dispatch://${KEY}/ask/${VIEW_IDS.q2}`,
    ])
  );
  expect(decisionsOf(tree, rowIn(tree, VIEW_ROWS.r2))).toEqual([
    VIEW_ROWS.answer1,
    VIEW_ROWS.post,
    VIEW_ROWS.answer2,
  ]);
});

test("the walk up to a statement's decision goes on through an agent's post and another statement", () => {
  const [q1] = viewNodes();
  if (q1 === undefined) throw new Error("the fixture holds no question");
  const agentPost = treeNode(
    { id: "c-agent-between", kind: "comment", made_at: "2026-12-20T12:40:00Z", text: "Noted." },
    q1
  );
  const upper = statement(STATEMENT_IDS.a, agentPost);
  const lower = statement(STATEMENT_IDS.b, upper);
  const tree = assembleTree([...viewNodes(), agentPost, upper, lower]);
  expect(decisionsOf(tree, rowIn(tree, statementRow(STATEMENT_IDS.a)))).toEqual([
    VIEW_ROWS.answer1,
  ]);
  expect(decisionsOf(tree, rowIn(tree, statementRow(STATEMENT_IDS.b)))).toEqual([
    VIEW_ROWS.answer1,
  ]);
});

test("a statement written under a question before its answer came is decided by that answer", () => {
  const question = answered(
    treeNode({ id: "a-late", kind: "ask", made_at: "2026-12-20T10:00:00Z", text: "Which way?" }),
    { at: "2026-12-20T15:00:00Z", selected: ["This way"] }
  );
  const early = statement(STATEMENT_IDS.a, question);
  const tree = assembleTree([question, early]);
  const row = rowIn(tree, statementRow(STATEMENT_IDS.a));
  expect(row.parent).toBe(rowIdOf("ask", "a-late"));
  expect(decisionsOf(tree, row)).toEqual([answerRowId(rowIdOf("ask", "a-late"))]);
});

test("an open question, or nothing above, gives a statement no decision, and the walk stops at the open question", () => {
  const person = treeNode({
    author: [READER],
    id: "c-person-top",
    kind: "comment",
    made_at: "2026-12-20T09:00:00Z",
    text: "One page.",
  });
  const open = treeNode(
    { id: "a-open", kind: "ask", made_at: "2026-12-20T09:30:00Z", text: "Which page?" },
    person
  );
  const underOpen = statement(STATEMENT_IDS.a, open);
  const alone = statement(STATEMENT_IDS.b, null);
  const tree = assembleTree([person, open, underOpen, alone]);
  expect(decisionsOf(tree, rowIn(tree, statementRow(STATEMENT_IDS.a)))).toEqual([]);
  expect(decisionsOf(tree, rowIn(tree, statementRow(STATEMENT_IDS.b)))).toEqual([]);
});

test("a statement under an agent's post alone has no decision, and one under a constraint has that constraint", () => {
  const agentPost = treeNode({
    id: "c-agent-top",
    kind: "comment",
    made_at: "2026-12-20T09:00:00Z",
    text: "A plan.",
  });
  const constraint = treeNode({
    author: [READER],
    id: VIEW_IDS.constraint,
    kind: "constraint",
    made_at: "2026-12-20T09:10:00Z",
    text: "Nothing moves.",
  });
  const underAgent = statement(STATEMENT_IDS.a, agentPost);
  const underConstraint = statement(STATEMENT_IDS.b, constraint);
  const tree = assembleTree([agentPost, constraint, underAgent, underConstraint]);
  expect(decisionsOf(tree, rowIn(tree, statementRow(STATEMENT_IDS.a)))).toEqual([]);
  expect(decisionsOf(tree, rowIn(tree, statementRow(STATEMENT_IDS.b)))).toEqual([
    VIEW_ROWS.constraint,
  ]);
});

test("the decisions a statement does not stand under leave out every row above it and the answer of a question above it", () => {
  const question = answered(
    treeNode({ id: "a-late", kind: "ask", made_at: "2026-12-20T10:00:00Z", text: "Which way?" }),
    { at: "2026-12-20T15:00:00Z", selected: ["This way"] }
  );
  const person = treeNode({
    author: [READER],
    id: VIEW_IDS.post,
    kind: "comment",
    made_at: "2026-12-20T09:00:00Z",
    text: "Keep it short.",
  });
  const agentPost = treeNode(
    { id: "c-agent-under", kind: "comment", made_at: "2026-12-20T09:05:00Z", text: "Noted." },
    person
  );
  const early = statement(STATEMENT_IDS.a, question, {
    informed_by: [`dispatch://${KEY}/ask/a-late`, `dispatch://${KEY}/comment/${VIEW_IDS.post}`],
  });
  const deep = statement(STATEMENT_IDS.b, agentPost, {
    informed_by: [`dispatch://${KEY}/comment/${VIEW_IDS.post}`, `dispatch://${KEY}/ask/a-late`],
  });
  const tree = assembleTree([question, person, agentPost, early, deep]);
  const lateAnswer = answerRowId(rowIdOf("ask", "a-late"));
  expect(decisionsNotAbove(tree, rowIn(tree, statementRow(STATEMENT_IDS.a)))).toEqual([
    VIEW_ROWS.post,
  ]);
  expect(decisionsOf(tree, rowIn(tree, statementRow(STATEMENT_IDS.b)))).toEqual([
    VIEW_ROWS.post,
    lateAnswer,
  ]);
  expect(decisionsNotAbove(tree, rowIn(tree, statementRow(STATEMENT_IDS.b)))).toEqual([lateAnswer]);
  const fixture = assembleTree(viewNodes());
  expect(decisionsNotAbove(fixture, rowIn(fixture, VIEW_ROWS.r1))).toEqual([]);
  expect(decisionsNotAbove(fixture, rowIn(fixture, VIEW_ROWS.r2))).toEqual([VIEW_ROWS.answer2]);
  expect(decisionsNotAbove(fixture, rowIn(fixture, VIEW_ROWS.r3))).toEqual([VIEW_ROWS.constraint]);
});

function citingTree(): {
  readonly tree: AssembledTree;
  readonly cited: string;
  readonly named: string;
} {
  const cited = answered(
    treeNode({ id: "a-cited", kind: "ask", made_at: "2026-12-20T10:00:00Z", text: "Which store?" }),
    { selected: ["The log"] }
  );
  const named = answered(
    treeNode({ id: "a-named", kind: "ask", made_at: "2026-12-20T10:05:00Z", text: "How long?" }),
    { selected: ["A week"] }
  );
  const open = treeNode({
    id: "a-open",
    kind: "ask",
    made_at: "2026-12-20T10:10:00Z",
    text: "Which page?",
  });
  const person = treeNode({
    author: [READER],
    id: VIEW_IDS.post,
    kind: "comment",
    made_at: "2026-12-20T09:00:00Z",
    text: "Keep it short.",
  });
  const said = treeNode({
    author: [READER],
    id: "c-said",
    kind: "comment",
    made_at: "2026-12-20T09:20:00Z",
    text: "Nothing is lost.",
  });
  const citing = statement(STATEMENT_IDS.a, person, {
    informed_by: [`dispatch://${KEY}/ask/a-named`],
    text: [
      `Keep each write, as dispatch://${KEY}/ask/a-cited says,`,
      `for [a week](dispatch://${KEY}/ask/a-named),`,
      `not as dispatch://${KEY}/ask/a-open or dispatch://${KEY}/ask/a-elsewhere asks;`,
      `see dispatch://${KEY}/comment/c-said and dispatch://${KEY}/ask/a-cited again.`,
    ].join(" "),
  });
  const under = statement(STATEMENT_IDS.b, cited, {
    text: `The log first, as dispatch://${KEY}/ask/a-cited says.`,
  });
  return {
    cited: answerRowId(rowIdOf("ask", "a-cited")),
    named: answerRowId(rowIdOf("ask", "a-named")),
    tree: assembleTree([cited, named, open, person, said, citing, under]),
  };
}

test("a statement's decisions take in each answered ask it cites in its own words, after the one above it and the ones it names, each once; an open ask, an ask of no row here and a cited post give none", () => {
  const { cited, named, tree } = citingTree();
  const row = rowIn(tree, statementRow(STATEMENT_IDS.a));
  expect(decisionsOf(tree, row)).toEqual([VIEW_ROWS.post, named, cited]);
  expect(besideOf(tree, row)).toEqual([VIEW_ROWS.post, named, cited]);
  expect(decisionsOf(tree, rowIn(tree, statementRow(STATEMENT_IDS.b)))).toEqual([cited]);
});

test("a question cited by the address of its page counts as one cited by its reference, and an address in code is an example that cites nothing", () => {
  const question = answered(
    treeNode({ id: "a-cited", kind: "ask", made_at: "2026-12-20T10:00:00Z", text: "Which store?" }),
    { selected: ["The log"] }
  );
  const page = referenceHref({ id: "a-cited", key: KEY, kind: "ask" });
  if (page === undefined) throw new Error("the question has no page");
  const citedBy = (text: string) => {
    const tree = assembleTree([question, statement(STATEMENT_IDS.a, null, { text })]);
    return decisionsOf(tree, rowIn(tree, statementRow(STATEMENT_IDS.a)));
  };
  const answer = answerRowId(rowIdOf("ask", "a-cited"));
  expect(citedBy(`As [decided](${window.location.origin}${page}), the log.`)).toEqual([answer]);
  const command = `dispatch read --ref dispatch://${KEY}/ask/a-cited`;
  expect(citedBy(`Read it:\n\n\`\`\`sh\n${command}\n\`\`\`\n`)).toEqual([]);
  expect(citedBy(`Read it with \`${command}\`.`)).toEqual([]);
});

test("in Conversation an ask that a statement only cites gets no line under it, as its link stands in the statement's own words", () => {
  const { named, tree } = citingTree();
  expect(decisionsNotAbove(tree, rowIn(tree, statementRow(STATEMENT_IDS.a)))).toEqual([named]);
  expect(decisionsNotAbove(tree, rowIn(tree, statementRow(STATEMENT_IDS.b)))).toEqual([]);
});

test("the Spec groups each run of statements with the same decisions, and a statement with a further source starts its own group", () => {
  const question = answered(
    treeNode({ id: "a-one", kind: "ask", made_at: "2026-12-20T10:00:00Z", text: "Which way?" }),
    { selected: ["This way"] }
  );
  const person = treeNode({
    author: [READER],
    id: VIEW_IDS.post,
    kind: "comment",
    made_at: "2026-12-20T09:00:00Z",
    text: "Keep it short.",
  });
  const first = statement(STATEMENT_IDS.a, question, { made_at: "2026-12-20T13:00:00Z" });
  const second = statement(STATEMENT_IDS.b, question, { made_at: "2026-12-20T13:01:00Z" });
  const further = statement(STATEMENT_IDS.c, question, {
    informed_by: [`dispatch://${KEY}/comment/${VIEW_IDS.post}`],
    made_at: "2026-12-20T13:02:00Z",
  });
  const alone = statement(STATEMENT_IDS.d, null, { made_at: "2026-12-20T13:03:00Z" });
  const tree = assembleTree([person, question, first, second, further, alone]);
  const answer = answerRowId(rowIdOf("ask", "a-one"));
  expect(specGroups(tree)).toEqual([
    {
      beside: [answer],
      requirements: [statementRow(STATEMENT_IDS.a), statementRow(STATEMENT_IDS.b)],
    },
    { beside: [answer, VIEW_ROWS.post], requirements: [statementRow(STATEMENT_IDS.c)] },
    { beside: [], requirements: [statementRow(STATEMENT_IDS.d)] },
  ]);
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
      expect(besideOf(tree, rowIn(tree, id))).toEqual(group.beside);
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

test("beside a statement with no decision above it the Spec keeps the row it stands under, then its further sources", () => {
  const agentPost = treeNode({
    id: "c-agent-top",
    kind: "comment",
    made_at: "2026-12-20T09:00:00Z",
    text: "A plan.",
  });
  const open = treeNode({
    id: "a-open",
    kind: "ask",
    made_at: "2026-12-20T09:30:00Z",
    text: "Which?",
  });
  const person = treeNode({
    author: [READER],
    id: VIEW_IDS.post,
    kind: "comment",
    made_at: "2026-12-20T08:00:00Z",
    text: "Keep it short.",
  });
  const underAgent = statement(STATEMENT_IDS.a, agentPost, {
    informed_by: [`dispatch://${KEY}/comment/${VIEW_IDS.post}`],
  });
  const underOpen = statement(STATEMENT_IDS.b, open);
  const alone = statement(STATEMENT_IDS.c, null);
  const tree = assembleTree([person, agentPost, open, underAgent, underOpen, alone]);
  const beside = (id: string) => besideOf(tree, rowIn(tree, statementRow(id)));
  expect(beside(STATEMENT_IDS.a)).toEqual([rowIdOf("comment", "c-agent-top"), VIEW_ROWS.post]);
  expect(beside(STATEMENT_IDS.b)).toEqual([rowIdOf("ask", "a-open")]);
  expect(beside(STATEMENT_IDS.c)).toEqual([]);
  const fixture = assembleTree(viewNodes());
  expect(besideOf(fixture, rowIn(fixture, VIEW_ROWS.r2))).toEqual(
    decisionsOf(fixture, rowIn(fixture, VIEW_ROWS.r2))
  );
});
