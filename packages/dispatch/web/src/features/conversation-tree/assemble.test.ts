import { beforeAll, expect, test } from "bun:test";

import { displayTree } from "../../__tests__/display-trees";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  answerRowId,
  askedBy,
  assembleTree,
  checksServingOnly,
  firstLineIn,
  hereOf,
  isOpenQuestion,
  isRemoved,
  rowIdOf,
  rowKindOf,
  type TreeRow,
  treeMap,
  visibleRows,
  waitsOnReader,
} from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { AGENT, answered, IDS, KEY, READER, sampleNodes, treeNode } from "./tree-fixtures";
import { keepStanding } from "./tree-standing";

const Q1 = rowIdOf("ask", IDS.q1);
const ANSWER = answerRowId(Q1);
const R1 = rowIdOf("requirement", IDS.r1);
const R2 = rowIdOf("requirement", IDS.r2);
const R3 = rowIdOf("requirement", IDS.r3);
const C1 = rowIdOf("check", IDS.c1);
const C2 = rowIdOf("check", IDS.c2);
const POST = rowIdOf("comment", IDS.post);

beforeAll(warmMarkdownRenderer);

const worded = (text: string): Pick<TreeRow, "chosen" | "chosenTrees" | "text" | "tree"> => ({
  chosen: [],
  chosenTrees: undefined,
  text,
  tree: displayTree(text),
});

test("an answered question gives its answer its own row, and what was written under the question after the answer stands under the answer in stored order", () => {
  const tree = assembleTree(sampleNodes());
  expect(tree.order).toEqual([
    Q1,
    ANSWER,
    rowIdOf("comment", IDS.reply1),
    R1,
    C1,
    R2,
    rowIdOf("ask", IDS.q2),
    POST,
    rowIdOf("comment", IDS.reply2),
    R3,
    C2,
    rowIdOf("constraint", IDS.constraint),
  ]);
  expect(tree.rows.get(rowIdOf("comment", IDS.reply1))).toMatchObject({ depth: 2, parent: ANSWER });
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

test("a post made before the answer stays under the question above the answer, and the answer's arrival moves no row", () => {
  const question = treeNode({
    id: IDS.q1,
    kind: "ask",
    made_at: "2026-12-20T10:00:00Z",
    text: "Which order?",
  });
  const before = treeNode(
    {
      author: [READER],
      id: IDS.reply1,
      kind: "comment",
      made_at: "2026-12-20T10:30:00Z",
      text: "One note first.",
    },
    question
  );
  const unanswered = assembleTree([question, before]);
  const REPLY = rowIdOf("comment", IDS.reply1);
  expect(unanswered.order).toEqual([Q1, REPLY]);
  const asked = answered(question, { at: "2026-12-20T11:00:00Z" });
  const after = treeNode(
    {
      author: [READER],
      id: IDS.reply2,
      kind: "comment",
      made_at: "2026-12-20T11:10:00Z",
      text: "Written after.",
    },
    asked
  );
  const tree = assembleTree([asked, after, before]);
  const AFTER = rowIdOf("comment", IDS.reply2);
  expect(tree.order).toEqual([Q1, REPLY, ANSWER, AFTER]);
  expect(tree.rows.get(REPLY)).toMatchObject({ depth: 1, parent: Q1 });
  expect(tree.rows.get(AFTER)).toMatchObject({ depth: 2, parent: ANSWER });
  expect(tree.order.slice(0, 2)).toEqual([...unanswered.order]);
});

test("a changed answer keeps the rows written under it after the first answer: they are placed by the first answer's time, not the change's", () => {
  const question = treeNode({
    id: IDS.q1,
    kind: "ask",
    made_at: "2026-12-20T10:00:00Z",
    text: "Which order?",
  });
  const rule = (asked: ConversationNode) =>
    treeNode(
      {
        id: IDS.r1,
        kind: "requirement",
        made_at: "2026-12-20T11:30:00Z",
        state: "settled",
        text: "Writes keep their order.",
      },
      asked
    );
  const changed = answered(question, {
    at: "2026-12-20T12:00:00Z",
    first_at: "2026-12-20T11:00:00Z",
  });
  const kept = assembleTree([changed, rule(changed)]);
  expect(kept.order).toEqual([Q1, ANSWER, R1]);
  expect(kept.rows.get(R1)).toMatchObject({ depth: 2, parent: ANSWER });
  const firstLate = answered(question, { at: "2026-12-20T12:00:00Z" });
  const late = assembleTree([firstLate, rule(firstLate)]);
  expect(
    late.rows.get(R1),
    "an answer first given after the requirement was made leaves it under the question"
  ).toMatchObject({
    depth: 1,
    parent: Q1,
  });
});

test("a first answer's time that is not a time leaves the rows placed by the answer's own time", () => {
  const question = treeNode({
    id: IDS.q1,
    kind: "ask",
    made_at: "2026-12-20T10:00:00Z",
    text: "Which order?",
  });
  for (const first_at of ["", "soon"]) {
    const asked = answered(question, { at: "2026-12-20T12:00:00Z", first_at });
    const before = treeNode(
      {
        id: IDS.r1,
        kind: "requirement",
        made_at: "2026-12-20T11:30:00Z",
        state: "settled",
        text: "Writes keep their order.",
      },
      asked
    );
    const after = treeNode(
      { id: IDS.reply2, kind: "comment", made_at: "2026-12-20T12:30:00Z", text: "Agreed." },
      asked
    );
    const tree = assembleTree([asked, before, after]);
    expect(tree.rows.get(R1)?.parent, `first_at "${first_at}": the row made before`).toBe(Q1);
    expect(
      tree.rows.get(rowIdOf("comment", IDS.reply2))?.parent,
      `first_at "${first_at}": the row made after`
    ).toBe(ANSWER);
  }
});

test("a node whose parent the read does not hold stands at the root", () => {
  const stray = treeNode({ id: "c-stray", kind: "comment", text: "A reply to a thread left out." });
  const tree = assembleTree([
    { ...stray, parent: { first_line: "", id: "absent", kind: "comment", supertag: "comment" } },
  ]);
  expect(tree.roots).toEqual(["comment/c-stray"]);
  expect(tree.rows.get("comment/c-stray")?.depth).toBe(0);
});

test("siblings keep the read's order, also when their times say otherwise", () => {
  const late = treeNode({
    id: "c-late",
    kind: "comment",
    made_at: "2026-12-22T09:00:00Z",
    text: "Written last, placed first.",
  });
  const early = treeNode({
    id: "c-early",
    kind: "comment",
    made_at: "2026-12-20T09:00:00Z",
    text: "Written first, placed second.",
  });
  const middle = treeNode({
    id: "c-middle",
    kind: "comment",
    made_at: "2026-12-21T09:00:00Z",
    text: "Placed third.",
  });
  expect(assembleTree([late, early, middle]).roots).toEqual([
    "comment/c-late",
    "comment/c-early",
    "comment/c-middle",
  ]);
  const parent = treeNode({ id: "c-parent", kind: "comment", text: "A post with replies." });
  const second = treeNode(
    { id: "c-second", kind: "comment", made_at: "2026-12-20T08:00:00Z", text: "Second." },
    parent
  );
  const first = treeNode(
    { id: "c-first", kind: "comment", made_at: "2026-12-23T08:00:00Z", text: "First." },
    parent
  );
  expect(assembleTree([parent, first, second]).rows.get("comment/c-parent")?.children).toEqual([
    "comment/c-first",
    "comment/c-second",
  ]);
});

function withState(
  nodes: readonly ConversationNode[],
  id: string,
  change: Partial<ConversationNode>
): ConversationNode[] {
  return nodes.map((node) => (node.id === id ? { ...node, ...change } : node));
}

test("a rejected or withdrawn row stands in its place with what is under it, and no longer counts or waits", () => {
  const before = assembleTree(sampleNodes());
  const nodes = withState(
    withState(sampleNodes(), IDS.r1, {
      rejected_at: "2026-12-22T09:00:00Z",
      rejected_by: READER,
      state: "rejected",
    }),
    IDS.r3,
    { state: "withdrawn", withdrawn_at: "2026-12-22T09:05:00Z", withdrawn_by: AGENT }
  );
  const tree = assembleTree(nodes);
  expect(tree.order).toEqual(before.order);
  expect(tree.rows.get(R1)).toMatchObject({ parent: ANSWER, state: "rejected" });
  expect(tree.rows.get(R1)?.node.rejected_by).toEqual(READER);
  expect(tree.rows.get(C1)?.parent).toBe(R1);
  expect(tree.rows.get(R3)).toMatchObject({ parent: POST, state: "withdrawn" });
  expect(tree.rows.get(C2)?.parent).toBe(R3);
  expect([
    isRemoved("rejected"),
    isRemoved("withdrawn"),
    isRemoved("gone"),
    isRemoved("proposed"),
  ]).toEqual([true, true, true, false]);
  const map = treeMap(tree, true, READER.id);
  expect(map.find((entry) => entry.id === ANSWER)?.requirements).toBe(1);
  expect(map.find((entry) => entry.id === POST)?.requirements).toBe(0);
  const r3 = tree.rows.get(R3);
  if (r3 === undefined) throw new Error("the tree holds no withdrawn row");
  expect(waitsOnReader(r3, true, READER.id)).toBe(false);
});

test("rejecting a requirement takes the checks that serve only it, and leaves a check that also serves another live requirement", () => {
  const nodes = withState(sampleNodes(), IDS.c2, {
    serves: [`dispatch://requirement/${IDS.r3}`, `dispatch://requirement/${IDS.r1}`],
  });
  const tree = assembleTree(nodes);
  expect(checksServingOnly(tree, R1)).toEqual([C1]);
  expect(checksServingOnly(tree, R3)).toEqual([]);
  const r1Rejected = assembleTree(withState(nodes, IDS.r1, { state: "rejected" }));
  expect(checksServingOnly(r1Rejected, R3)).toEqual([C2]);
});

test("a serves, attributes or resolution of the wrong shape costs only that field, and a node of the right shape is the same object", () => {
  const wrong = (node: ConversationNode, fields: Record<string, unknown>) =>
    ({ ...node, ...fields }) as unknown as ConversationNode;
  const nodes = sampleNodes().map((node) => {
    if (node.id === IDS.c1) return wrong(node, { attributes: null, serves: { 0: "x" } });
    if (node.id === IDS.c2) {
      return wrong(node, {
        attributes: { run: "bun test", when: 1 },
        serves: [7, `dispatch://requirement/${IDS.r3}`],
      });
    }
    if (node.id === IDS.q2) return wrong(node, { resolution: null });
    return node;
  });
  const tree = assembleTree(nodes);
  expect(checksServingOnly(tree, R1)).toEqual([]);
  expect(checksServingOnly(tree, R3)).toEqual([C2]);
  expect(tree.rows.get(C1)?.node).toMatchObject({ attributes: {} });
  expect(tree.rows.get(C1)?.node.serves).toBeUndefined();
  expect(tree.rows.get(C2)?.node).toMatchObject({
    attributes: { run: "bun test" },
    serves: [`dispatch://requirement/${IDS.r3}`],
  });
  const q2 = tree.rows.get(rowIdOf("ask", IDS.q2));
  if (q2 === undefined) throw new Error("the tree holds no second question");
  expect(q2.node.resolution).toBeUndefined();
  expect(isOpenQuestion(q2)).toBe(true);
  expect(tree.rows.get(R1)?.node).toBe(
    nodes.find((node) => node.id === IDS.r1) as ConversationNode
  );
});

test("an answer that is not an object is left out, and an answer whose parts have the wrong shape keeps its question answered with only those parts left out", () => {
  const wrong = (node: ConversationNode, fields: Record<string, unknown>) =>
    ({ ...node, ...fields }) as unknown as ConversationNode;
  const Q2 = rowIdOf("ask", IDS.q2);
  const shaped = (q1: Record<string, unknown>, q2: unknown) =>
    assembleTree(
      sampleNodes().map((node) => {
        if (node.id === IDS.q1) return wrong(node, { answer: q1 });
        if (node.id === IDS.q2) return wrong(node, { answer: q2 });
        return node;
      })
    );
  const broken = shaped(
    { at: 5, by: null, first_at: 3, selected: "Under the answer", text: null },
    null
  );
  const q1 = broken.rows.get(Q1);
  if (q1 === undefined) throw new Error("the tree holds no first question");
  expect(isOpenQuestion(q1)).toBe(false);
  expect(broken.rows.get(ANSWER)).toMatchObject({
    at: null,
    by: undefined,
    chosen: [],
    person: false,
    text: "",
  });
  expect(broken.rows.get(R1)?.parent).toBe(Q1);
  const q2 = broken.rows.get(Q2);
  if (q2 === undefined) throw new Error("the tree holds no second question");
  expect(q2.node.answer).toBeUndefined();
  expect(isOpenQuestion(q2)).toBe(true);
  expect(broken.rows.has(answerRowId(Q2))).toBe(false);
  const partly = shaped(
    {
      at: "2026-12-20T11:00:00Z",
      by: { id: 3 },
      selected: [1, "Under the answer"],
      text: "Under the answer.",
    },
    7
  );
  expect(partly.rows.get(ANSWER)).toMatchObject({
    at: "2026-12-20T11:00:00Z",
    by: undefined,
    chosen: ["Under the answer"],
    person: false,
    text: "Under the answer.",
  });
  expect(partly.rows.get(R1)?.parent).toBe(ANSWER);
  expect(partly.rows.get(Q2)?.node.answer).toBeUndefined();
  const plain = sampleNodes();
  expect(assembleTree(plain).rows.get(Q1)?.node).toBe(
    plain.find((node) => node.id === IDS.q1) as ConversationNode
  );
});

test("the map lists each root, the rows that hold requirements, and marks what waits: an open question for any reader, a proposal only for a reader who may settle", () => {
  const tree = assembleTree(sampleNodes());
  const settling = treeMap(tree, true, READER.id);
  expect(settling.map((entry) => [entry.id, entry.sub, entry.requirements, entry.waiting])).toEqual(
    [
      [Q1, false, 2, true],
      [ANSWER, true, 2, true],
      [rowIdOf("ask", IDS.q2), false, 0, true],
      [POST, false, 1, true],
      [rowIdOf("constraint", IDS.constraint), false, 0, false],
    ]
  );
  expect(
    treeMap(tree, false, READER.id)
      .filter((entry) => entry.waiting)
      .map((entry) => entry.id)
  ).toEqual([rowIdOf("ask", IDS.q2)]);
});

test("the map reads each row of a chain a few times, not once for each row above or below it", () => {
  const size = 2_000;
  const chain: ConversationNode[] = [];
  for (let index = 0; index < size; index += 1) {
    chain.push(
      treeNode(
        { id: `r-chain-${index}`, kind: "requirement", state: "proposed", text: `Link ${index}.` },
        chain.at(-1) ?? null
      )
    );
  }
  const tree = assembleTree(chain);
  let reads = 0;
  const rows = new Map(tree.rows);
  const get = rows.get.bind(rows);
  rows.get = (id: string) => {
    reads += 1;
    return get(id);
  };
  const entries = treeMap({ ...tree, rows }, true, READER.id);
  expect(entries).toHaveLength(size - 1);
  expect(entries.at(-1)).toMatchObject({ depth: size - 2, requirements: 1, waiting: true });
  expect(reads).toBeLessThan(4 * size);
});

test("the map marks a row as waiting while a proposal anywhere under it waits, also under a rejected requirement", () => {
  const nodes = withState(withState(sampleNodes(), IDS.r1, { state: "rejected" }), IDS.r2, {
    state: "settled",
  });
  const tree = assembleTree(nodes);
  expect(tree.rows.get(C1)).toMatchObject({ parent: R1, state: "proposed" });
  const answer = treeMap(tree, true, READER.id).find((entry) => entry.id === ANSWER);
  expect(answer).toMatchObject({ requirements: 1, waiting: true });
});

test("the map marks a branch whose only waiting row is an open question under it", () => {
  let nodes = sampleNodes();
  for (const id of [IDS.r1, IDS.r2, IDS.r3, IDS.c1, IDS.c2]) {
    nodes = withState(nodes, id, { state: "settled" });
  }
  const settled = treeMap(assembleTree(nodes), true, READER.id);
  expect(settled.find((entry) => entry.id === ANSWER)?.waiting).toBe(false);
  const under = nodes.find((node) => node.id === IDS.r1)?.parent;
  if (under == null) throw new Error("the sample's requirement stands under nothing");
  const map = treeMap(assembleTree(withState(nodes, IDS.q2, { parent: under })), true, READER.id);
  expect(map.find((entry) => entry.id === Q1)?.waiting).toBe(true);
  expect(map.find((entry) => entry.id === ANSWER)?.waiting).toBe(true);
});

test("under a requirement its checks stand first, before the replies written under it, also replies the read lists earlier", () => {
  const nodes = sampleNodes();
  const r1 = nodes.find((node) => node.id === IDS.r1);
  if (r1 === undefined) throw new Error("the sample holds no requirement");
  const reply = treeNode(
    { id: "c-reply-under-r1", kind: "comment", made_at: "2026-12-20T09:00:00Z", text: "A reply." },
    r1
  );
  const at = nodes.findIndex((node) => node.id === IDS.c1);
  const tree = assembleTree([...nodes.slice(0, at), reply, ...nodes.slice(at)]);
  const children = tree.rows.get(R1)?.children ?? [];
  expect(children).toEqual([C1, rowIdOf("comment", "c-reply-under-r1")]);
  expect(tree.order.indexOf(C1)).toBe(tree.order.indexOf(R1) + 1);
});

test("nothing is folded unless the reader folds it, and a folded row hides its whole branch", () => {
  const tree = assembleTree(sampleNodes());
  expect(visibleRows(tree, new Set())).toEqual(tree.order);
  const shown = visibleRows(tree, new Set([ANSWER]));
  expect(shown).toContain(ANSWER);
  expect(shown).not.toContain(R1);
  expect(shown).not.toContain(C1);
  expect(shown).not.toContain(rowIdOf("comment", IDS.reply1));
  expect(shown).toContain(rowIdOf("ask", IDS.q2));
});

const ISSUE_PARENT = { first_line: "", id: KEY, kind: "issue", supertag: "issue" } as const;

function underTheIssue(): ConversationNode[] {
  const post = treeNode({
    author: [READER],
    id: IDS.post,
    kind: "comment",
    made_at: "2026-12-20T10:00:00Z",
    parent: ISSUE_PARENT,
    text: "A log in order.",
  });
  const ask = answered(
    treeNode(
      { id: IDS.q1, kind: "ask", made_at: "2026-12-20T10:01:00Z", text: "Which order?" },
      post
    ),
    { at: "2026-12-20T10:02:00Z", selected: ["Write order"] }
  );
  const requirement = treeNode(
    {
      id: IDS.r1,
      kind: "requirement",
      made_at: "2026-12-20T10:03:00Z",
      state: "proposed",
      text: "Reads keep the order.",
    },
    ask
  );
  return [post, ask, requirement];
}

test("the issue as the read's parent is the top of the tree, and a node under a question stands under its answer", () => {
  const flat = underTheIssue().map((node) => ({ ...node, parent: ISSUE_PARENT }));
  expect(assembleTree(flat).roots).toEqual([POST, Q1, R1]);
  const tree = assembleTree(underTheIssue());
  expect(tree.roots).toEqual([POST]);
  expect(tree.rows.get(Q1)).toMatchObject({ depth: 1, parent: POST });
  expect(tree.rows.get(R1)).toMatchObject({ depth: 3, parent: ANSWER });
});

test("you are here: what waits on the reader in the branch they wrote in last, else what waits anywhere, newest first, else the newest", () => {
  const nodes = underTheIssue();
  const tree = assembleTree(nodes);
  expect(hereOf(tree, READER.id, true)).toBe(R1);
  expect(hereOf(tree, READER.id, false)).toBe(R1);
  const other = treeNode({
    id: IDS.q2,
    kind: "ask",
    made_at: "2026-12-20T10:05:00Z",
    parent: ISSUE_PARENT,
    text: "A question in another branch.",
  });
  const two = assembleTree([...nodes, other]);
  expect(hereOf(two, READER.id, true)).toBe(R1);
  expect(hereOf(two, "someone-else", true)).toBe(rowIdOf("ask", IDS.q2));
  const settled = assembleTree(withState(nodes, IDS.r1, { state: "settled" }));
  expect(hereOf(settled, READER.id, true)).toBe(R1);
  expect(hereOf(assembleTree([]), READER.id, true)).toBe(undefined);
});

test("a question that is gone, or answered, no longer waits on the reader, and its branch in the map no longer waits", () => {
  const open = treeNode({ id: IDS.q2, kind: "ask", text: "A question nobody answered." });
  const gone: ConversationNode = { ...open, state: "gone" };
  const rowOf = (node: ConversationNode) => {
    const row = assembleTree([node]).rows.get(rowIdOf("ask", IDS.q2));
    if (row === undefined) throw new Error("the tree holds no question");
    return row;
  };
  expect(waitsOnReader(rowOf(open), true, READER.id)).toBe(true);
  expect(waitsOnReader(rowOf(gone), true, READER.id)).toBe(false);
  expect(waitsOnReader(rowOf(answered(open)), true, READER.id)).toBe(false);
  expect(treeMap(assembleTree([gone]), true, READER.id).map((entry) => entry.waiting)).toEqual([
    false,
  ]);
});

test("a question closed with no answer, or a deleted post, no longer waits on the reader", () => {
  const open = treeNode({ id: IDS.q2, kind: "ask", text: "A question nobody answered." });
  const closed: ConversationNode = {
    ...open,
    resolution: { at: "2026-12-22T10:00:00Z", by: READER, kind: "declined", reason: "" },
  };
  const rowOf = (node: ConversationNode) => {
    const row = assembleTree([node]).rows.get(rowIdOf("ask", IDS.q2));
    if (row === undefined) throw new Error("the tree holds no question");
    return row;
  };
  expect(waitsOnReader(rowOf(open), true, READER.id)).toBe(true);
  expect(waitsOnReader(rowOf(closed), true, READER.id)).toBe(false);
  expect(isRemoved("deleted")).toBe(true);
});

test("a node the read drops while a written row stands under it or after it stays in its place as withdrawn", () => {
  const previous = sampleNodes();
  const read = previous.filter((node) => node.id !== IDS.r2);
  expect(keepStanding(read, previous, new Set())).toBe(read);
  expect(assembleTree(keepStanding(read, previous, new Set([R3]))).rows.has(R2)).toBe(false);
  const kept = keepStanding(read, previous, new Set([R2]));
  const tree = assembleTree(kept);
  expect(tree.rows.get(R2)).toMatchObject({ parent: ANSWER, state: "withdrawn" });
  expect(tree.rows.get(ANSWER)?.children).toEqual([rowIdOf("comment", IDS.reply1), R1, R2]);
  expect(tree.order).toEqual(assembleTree(previous).order);
  expect(keepStanding(previous, kept, new Set([R2]))).toBe(previous);
  const rejected = withState(previous, IDS.r2, { state: "rejected" });
  const again = keepStanding(read, rejected, new Set([R2]));
  expect(assembleTree(again).rows.get(R2)?.state).toBe("rejected");
});

test("a question the reader asked never waits on the reader and is not where she is; to another reader it waits", () => {
  const elsewhere = treeNode({
    id: "a-elsewhere",
    kind: "ask",
    made_at: "2026-12-19T10:00:00Z",
    text: "Which name does the store take?",
  });
  const post = treeNode({
    id: "c-own-post",
    kind: "comment",
    text: "A store that keeps its order.",
  });
  const own = treeNode(
    {
      author: [READER],
      id: "a-own",
      kind: "ask",
      made_at: "2026-12-20T11:00:00Z",
      text: "Does the order hold after a restart?",
    },
    post
  );
  const tree = assembleTree([elsewhere, post, own]);
  const row = tree.rows.get(rowIdOf("ask", "a-own"));
  if (row === undefined) throw new Error("the tree holds no question");
  const other = rowIdOf("ask", "a-elsewhere");
  expect(askedBy(row, READER.id)).toBe(true);
  expect(waitsOnReader(row, true, READER.id)).toBe(false);
  expect(waitsOnReader(row, true, "someone-else")).toBe(true);
  expect(hereOf(tree, READER.id, true)).toBe(other);
  const waiting = (reader: string) =>
    treeMap(tree, true, reader)
      .filter((entry) => entry.waiting)
      .map((entry) => entry.id);
  expect(waiting(READER.id)).toEqual([other]);
  expect(waiting("someone-else")).toEqual([other, rowIdOf("comment", "c-own-post"), row.id]);
});

test("the map lists a question nested under a post, with no requirement under it, and marks it while it waits", () => {
  const post = treeNode({ id: "c-top", kind: "comment", text: "A first thought." });
  const nested = treeNode({ id: "a-nested", kind: "ask", text: "Which store first?" }, post);
  const map = treeMap(assembleTree([post, nested]), true, READER.id);
  expect(map.map((entry) => [entry.id, entry.sub, entry.waiting])).toEqual([
    [rowIdOf("comment", "c-top"), false, true],
    [rowIdOf("ask", "a-nested"), true, true],
  ]);
});

test("a node's kind gives its row's kind: an ask is a question, a comment or a kind the page does not know is a post", () => {
  expect(
    ["ask", "comment", "constraint", "requirement", "check", "a-kind-from-later"].map(rowKindOf)
  ).toEqual(["question", "post", "constraint", "requirement", "check", "post"]);
  const tree = assembleTree(sampleNodes());
  expect([tree.rows.get(POST)?.kind, tree.rows.get(Q1)?.kind, tree.rows.get(ANSWER)?.kind]).toEqual(
    ["post", "question", "answer"]
  );
});

test("only a requirement or a check has an address: the tree finds no post, question or answer by one", () => {
  const tree = assembleTree(sampleNodes());
  expect([...tree.byAddress.values()]).toEqual([R1, C1, R2, R3, C2]);
  expect([tree.rows.get(POST)?.address, tree.rows.get(Q1)?.address]).toEqual([
    undefined,
    undefined,
  ]);
  expect(tree.rows.get(R1)?.address).toBe(`dispatch://requirement/${IDS.r1}`);
});

test("each entry of the map stands one step in from the entry above it; a post that is no entry adds no step", () => {
  const post = treeNode({ id: "c-top", kind: "comment", text: "A first thought." });
  const first = treeNode({ id: "a-first", kind: "ask", text: "Which store first?" }, post);
  const reply = treeNode({ id: "c-reply", kind: "comment", text: "The log, I think." }, first);
  const second = treeNode({ id: "a-second", kind: "ask", text: "Which log?" }, reply);
  const third = treeNode({ id: "a-third", kind: "ask", text: "Kept where?" }, second);
  const beside = treeNode({ id: "a-beside", kind: "ask", text: "And the order?" }, post);
  const other = treeNode({ id: "c-other", kind: "comment", text: "Another thought." });
  const map = treeMap(
    assembleTree([post, first, reply, second, third, beside, other]),
    true,
    READER.id
  );
  expect(Object.fromEntries(map.map((entry) => [entry.id, entry.depth]))).toEqual({
    [rowIdOf("ask", "a-beside")]: 1,
    [rowIdOf("ask", "a-first")]: 1,
    [rowIdOf("ask", "a-second")]: 2,
    [rowIdOf("ask", "a-third")]: 3,
    [rowIdOf("comment", "c-other")]: 0,
    [rowIdOf("comment", "c-top")]: 0,
  });
});

test("the answer row of a live question is live, and the answer row of a question that is gone or deleted is removed with it", () => {
  expect(assembleTree(sampleNodes()).rows.get(ANSWER)?.state).toBe("live");
  for (const state of ["gone", "deleted"] as const) {
    expect(assembleTree(withState(sampleNodes(), IDS.q1, { state })).rows.get(ANSWER)?.state).toBe(
      state
    );
  }
});

test("a node with no time, or one made at the instant of the answer, stands as its kind says: a proposal under the answer, a post with no time above it", () => {
  const ask = answered(treeNode({ id: IDS.q1, kind: "ask", text: "Which order?" }), {
    at: "2026-12-20T11:00:00Z",
  });
  const timeless = treeNode(
    { id: IDS.r1, kind: "requirement", made_at: null, state: "proposed", text: "Keep the order." },
    ask
  );
  const timelessPost = treeNode(
    { id: IDS.reply1, kind: "comment", made_at: null, text: "A post with no time." },
    ask
  );
  const sameInstant = treeNode(
    { id: IDS.reply2, kind: "comment", made_at: "2026-12-20T11:00:00Z", text: "At once." },
    ask
  );
  const tree = assembleTree([ask, timeless, timelessPost, sameInstant]);
  expect(tree.rows.get(Q1)?.children).toEqual([rowIdOf("comment", IDS.reply1), ANSWER]);
  expect(tree.rows.get(ANSWER)?.children).toEqual([R1, rowIdOf("comment", IDS.reply2)]);
});

test("a node the read lists twice stands once, with its children once", () => {
  const nodes = sampleNodes();
  const r1 = nodes.find((node) => node.id === IDS.r1);
  const c1 = nodes.find((node) => node.id === IDS.c1);
  if (r1 === undefined || c1 === undefined) throw new Error("the fixture holds no r1 or c1");
  const twice = assembleTree([...nodes, r1, c1]);
  expect(twice.order).toEqual(assembleTree(nodes).order);
  expect(twice.rows.get(ANSWER)?.children).toEqual([rowIdOf("comment", IDS.reply1), R1, R2]);
  expect(twice.rows.get(R1)?.children).toEqual([C1]);
});

test("a check that is itself gone is not among the checks that serve only a requirement", () => {
  const tree = assembleTree(withState(sampleNodes(), IDS.c1, { state: "gone" }));
  expect(checksServingOnly(tree, R1)).toEqual([]);
});

test("a dropped node that stood between two siblings stays in its own place, not at the end", () => {
  const previous = sampleNodes();
  const read = previous.filter((node) => node.id !== IDS.r1);
  const tree = assembleTree(keepStanding(read, previous, new Set([R1])));
  expect(tree.rows.get(ANSWER)?.children).toEqual([rowIdOf("comment", IDS.reply1), R1, R2]);
  expect(tree.rows.get(R1)).toMatchObject({ children: [C1], state: "withdrawn" });
});

test("a row's first line is its first sentence in the first block of its words, else its chosen answers, without the marks of Markdown and cut to the room", () => {
  const tree = assembleTree([]);
  for (const [text, line] of [
    ["\n  \n## A heading line\nthe second line", "A heading line"],
    ["- **bold** and `code`", "bold and code"],
    ["1. Step one", "Step one"],
    ["> quoted words", "quoted words"],
    ["One line\nbroken in two. Then more.", "One line broken in two."],
    ["x".repeat(80), "x".repeat(80)],
    ["x".repeat(81), `${"x".repeat(79)}…`],
  ] as const) {
    expect(firstLineIn(tree, worded(text)), text).toBe(line);
    expect(firstLineIn(tree, { ...worded(text), tree: undefined }), `${text}, no tree yet`).toBe(
      line
    );
  }
  expect(firstLineIn(tree, worded("x".repeat(61)), 60)).toBe(`${"x".repeat(59)}…`);
  expect(firstLineIn(tree, worded(`${"x".repeat(58)}😀yy`), 60)).toBe(`${"x".repeat(58)}…`);
  const chosen = ["**Write** order", "`Read` order"];
  for (const chosenTrees of [undefined, chosen.flatMap((label) => displayTree(label) ?? [])]) {
    expect(firstLineIn(tree, { ...worded(""), chosen, chosenTrees })).toBe(
      "Write order, Read order"
    );
  }
  expect(firstLineIn(tree, { ...worded("Typed just now. More."), tree: undefined })).toBe(
    "Typed just now."
  );
});

test("a first line longer than its room is cut at a word, with an ellipsis and no mark before it", () => {
  const tree = assembleTree([]);
  expect(
    firstLineIn(
      tree,
      worded(
        "Each note of the release names the issue it closes, and the notes ship on the release day."
      )
    )
  ).toBe("Each note of the release names the issue it closes, and the notes ship on the…");
  expect(
    firstLineIn(
      tree,
      worded(
        "Each note of the release names the issue it closes, and every note ships on the release day."
      ),
      60
    )
  ).toBe("Each note of the release names the issue it closes, and…");
});

test("a first line with one short word before a long run without spaces keeps the start of that run", () => {
  const line = `更新 ${"数据库迁移完成以后所有的读取都会经过新的索引".repeat(6)}`;
  expect(firstLineIn(assembleTree([]), worded(line))).toBe(`${line.slice(0, 79)}…`);
});

test("the map's words are a root's first sentence to 80 characters and a sub entry's to 60; an answer with no words reads as the options it chose", () => {
  const words = (tree: ReturnType<typeof assembleTree>) =>
    new Map(treeMap(tree, true, READER.id).map((entry) => [entry.id, entry.words]));
  const full = words(assembleTree(sampleNodes()));
  expect(full.get(Q1)).toBe(
    "Where should a requirement stand in the tree: under the answer that caused it…"
  );
  expect(full.get(ANSWER)).toBe("Under the answer.");
  for (const text of ["", null]) {
    const nodes = sampleNodes().map((node) =>
      node.id === IDS.q1 ? answered(node, { selected: ["Under the answer", "Both"], text }) : node
    );
    const tree = assembleTree(nodes);
    expect(words(tree).get(ANSWER)).toBe("Under the answer, Both");
    expect(tree.rows.get(ANSWER)?.text, `an answer whose text is ${text}`).toBe("");
  }
});

function branches(withNearer: boolean): ConversationNode[] {
  const top = treeNode({
    id: IDS.post,
    kind: "comment",
    made_at: "2026-12-20T10:00:00Z",
    text: "A queue.",
  });
  const asked = treeNode(
    { id: IDS.q1, kind: "ask", made_at: "2026-12-20T10:01:00Z", text: "Which end first?" },
    top
  );
  const reply = treeNode(
    { id: IDS.reply1, kind: "comment", made_at: "2026-12-20T10:02:00Z", text: "Either." },
    top
  );
  const mine = treeNode(
    {
      author: [READER],
      id: IDS.reply2,
      kind: "comment",
      made_at: "2026-12-20T10:03:00Z",
      text: "The front.",
    },
    top
  );
  const nearer = treeNode(
    { id: IDS.r1, kind: "ask", made_at: "2026-12-20T10:04:00Z", text: "And when it is full?" },
    top
  );
  const elsewhere = treeNode({
    id: IDS.q2,
    kind: "ask",
    made_at: "2026-12-20T10:05:00Z",
    text: "A question in another branch.",
  });
  return withNearer
    ? [top, asked, reply, mine, nearer, elsewhere]
    : [top, asked, reply, mine, elsewhere];
}

test("you are here: in the reader's own branch the waiting row nearest her last row, and never a nearer one in another branch", () => {
  expect(hereOf(assembleTree(branches(true)), READER.id, true)).toBe(rowIdOf("ask", IDS.r1));
  expect(hereOf(assembleTree(branches(false)), READER.id, true)).toBe(rowIdOf("ask", IDS.q1));
});

test("the map and a row's first line read a link to another row of the tree as that row's words, and leave an address of no row as it is", () => {
  const postText = `As [the rule](dispatch://requirement/${IDS.r2}) says, and dispatch://requirement/${IDS.r1} too.`;
  const answerText = `[See](dispatch://requirement/${IDS.r3}) the map.`;
  const nodes = sampleNodes().map((node) => {
    if (node.id === IDS.post) {
      return {
        ...node,
        text: postText,
        text_tree: displayTree(postText),
      };
    }
    return node.id === IDS.q1
      ? answered(node, { text: answerText, text_tree: displayTree(answerText) })
      : node;
  });
  const tree = assembleTree(nodes);
  const words = treeMap(tree, true, READER.id).find((entry) => entry.id === POST)?.words ?? "";
  expect(words).toStartWith("As the rule says, and Each requirement stands under the answer");
  expect(words).not.toContain("dispatch://");
  expect(treeMap(tree, true, READER.id).find((entry) => entry.id === ANSWER)?.words).toBe(
    "See the map."
  );
  expect(firstLineIn(tree, worded(postText), 200)).toBe(
    "As the rule says, and Each requirement stands under the answer or post that caused it. too."
  );
  const cited = `Per [ ](dispatch://requirement/${IDS.r2}).`;
  for (const text of [cited, `${cited} It follows [the rule](dispatch://requirement/${IDS.r2}).`]) {
    expect(firstLineIn(tree, worded(text), 200), text).toBe(
      "Per A rejected requirement stays drawn in its place until the page is loaded again.."
    );
  }
  for (const [text, line] of [
    [`[**Use** *this*](dispatch://requirement/${IDS.r2}) first.`, "Use this first."],
    ["[`a` `b`](https://example.com/a) first.", "a b first."],
    ["[a\\\n*b*](https://example.com/a) first.", "a b first."],
    ["See [` ` ` `](https://example.com/a).", "See https://example.com/a."],
    [
      "See [ ](https://example.com/a). More at [the page](https://example.com/a).",
      "See https://example.com/a.",
    ],
    [
      "[ ](https://example.com/a) blocks A, and [ ](https://example.com/a) blocks B.",
      "https://example.com/a blocks A, and https://example.com/a blocks B.",
    ],
    ["[Start ![a](a) ![b](b) end](https://example.com/a) first.", "Start end first."],
  ] as const) {
    expect(firstLineIn(tree, worded(text)), text).toBe(line);
  }
  expect(
    firstLineIn(tree, worded("See dispatch://requirement/0d1e2f3a-4b5c-4d6e-8f70-81920a3b4c5d."))
  ).toBe("See dispatch://requirement/0d1e2f3a-4b5c-4d6e-8f70-81920a3b4c5d.");
});

test("the map and a row's first line write an issue their words cite by its key alone, not by its address", () => {
  const postText = "dispatch://OTHER-12 sets the release day: do the notes ship on that day too?";
  const nodes = sampleNodes().map((node) =>
    node.id === IDS.post ? { ...node, text: postText, text_tree: displayTree(postText) } : node
  );
  const tree = assembleTree(nodes);
  expect(treeMap(tree, true, READER.id).find((entry) => entry.id === POST)?.words).toBe(
    "OTHER-12 sets the release day: do the notes ship on that day too?"
  );
  expect(firstLineIn(tree, worded("Per [ ](dispatch://OTHER-12), the notes ship."))).toBe(
    "Per OTHER-12, the notes ship."
  );
});

test("a row that cites a very long row very often has a name of its room", () => {
  const long = "x".repeat(1_000_000);
  const often = `dispatch://requirement/${IDS.r2} `.repeat(2_200);
  const nodes = sampleNodes().map((node) =>
    node.id === IDS.r2 ? { ...node, text: long, text_tree: displayTree(long) } : node
  );
  const tree = assembleTree(nodes);
  expect(firstLineIn(tree, worded(often))).toBe(`${"x".repeat(79)}…`);
  expect(firstLineIn(tree, worded(`At ${often}`), 40)).toBe(`At ${"x".repeat(36)}…`);
});

test("times that differ below a millisecond keep their order: a post made just before the answer stands above it", () => {
  const ask = answered(treeNode({ id: IDS.q1, kind: "ask", text: "Which order?" }), {
    at: "2026-12-20T11:00:00.123789Z",
  });
  const post = (id: string, made_at: string) =>
    treeNode({ author: [READER], id, kind: "comment", made_at, text: "A note." }, ask);
  const tree = assembleTree([
    ask,
    post(IDS.reply1, "2026-12-20T11:00:00.123456Z"),
    post(IDS.reply2, "2026-12-20T11:00:00.1238Z"),
  ]);
  expect(tree.rows.get(Q1)?.children).toEqual([rowIdOf("comment", IDS.reply1), ANSWER]);
  expect(tree.rows.get(ANSWER)?.children).toEqual([rowIdOf("comment", IDS.reply2)]);
});

test("you are here reads times below a millisecond, whatever number of digits each has", () => {
  const post = (id: string, made_at: string, author = AGENT) =>
    treeNode({ author: [author], id, kind: "comment", made_at, text: "A note." });
  const ask = (id: string, made_at: string) =>
    treeNode({ id, kind: "ask", made_at, text: "A question?" });
  const later = "2026-12-20T11:00:00.123789Z";
  const earlier = "2026-12-20T11:00:00.123Z";
  const newest = assembleTree([post(IDS.reply1, later), post(IDS.reply2, earlier)]);
  expect(hereOf(newest, READER.id, true)).toBe(rowIdOf("comment", IDS.reply1));
  const waiting = assembleTree([ask(IDS.q1, later), ask(IDS.q2, earlier)]);
  expect(hereOf(waiting, READER.id, true)).toBe(Q1);
  const mine = assembleTree([
    post(IDS.reply1, later, READER),
    treeNode({ id: IDS.q1, kind: "ask", text: "Under the later." }, post(IDS.reply1, later)),
    post(IDS.reply2, earlier, READER),
    treeNode({ id: IDS.q2, kind: "ask", text: "Under the earlier." }, post(IDS.reply2, earlier)),
  ]);
  expect(hereOf(mine, READER.id, true)).toBe(Q1);
});

test("a changed answer keeps the rows written under it after the first answer: they are placed by the first answer's time, not the change's", () => {
  const question = treeNode({
    id: IDS.q1,
    kind: "ask",
    made_at: "2026-12-20T10:00:00Z",
    text: "Which order?",
  });
  const rule = (asked: ConversationNode) =>
    treeNode(
      {
        id: IDS.r1,
        kind: "requirement",
        made_at: "2026-12-20T11:30:00Z",
        state: "settled",
        text: "Writes keep their order.",
      },
      asked
    );
  const changed = answered(question, {
    at: "2026-12-20T12:00:00Z",
    first_at: "2026-12-20T11:00:00Z",
  });
  const kept = assembleTree([changed, rule(changed)]);
  expect(kept.order).toEqual([Q1, ANSWER, R1]);
  expect(kept.rows.get(R1)).toMatchObject({ depth: 2, parent: ANSWER });
  const firstLate = answered(question, { at: "2026-12-20T12:00:00Z" });
  const late = assembleTree([firstLate, rule(firstLate)]);
  expect(
    late.rows.get(R1),
    "an answer first given after the requirement was made leaves it under the question"
  ).toMatchObject({
    depth: 1,
    parent: Q1,
  });
});

test("a first answer's time that is not a time leaves the rows placed by the answer's own time", () => {
  const question = treeNode({
    id: IDS.q1,
    kind: "ask",
    made_at: "2026-12-20T10:00:00Z",
    text: "Which order?",
  });
  for (const first_at of ["", "soon"]) {
    const asked = answered(question, { at: "2026-12-20T12:00:00Z", first_at });
    const before = treeNode(
      {
        id: IDS.r1,
        kind: "requirement",
        made_at: "2026-12-20T11:30:00Z",
        state: "settled",
        text: "Writes keep their order.",
      },
      asked
    );
    const after = treeNode(
      { id: IDS.reply2, kind: "comment", made_at: "2026-12-20T12:30:00Z", text: "Agreed." },
      asked
    );
    const tree = assembleTree([asked, before, after]);
    expect(tree.rows.get(R1)?.parent, `first_at "${first_at}": the row made before`).toBe(Q1);
    expect(
      tree.rows.get(rowIdOf("comment", IDS.reply2))?.parent,
      `first_at "${first_at}": the row made after`
    ).toBe(ANSWER);
  }
});

test("a rejected or withdrawn row stands in its place with what is under it, and no longer counts or waits", () => {
  const before = assembleTree(sampleNodes());
  const nodes = withState(
    withState(sampleNodes(), IDS.r1, {
      rejected_at: "2026-12-22T09:00:00Z",
      rejected_by: READER,
      state: "rejected",
    }),
    IDS.r3,
    { state: "withdrawn", withdrawn_at: "2026-12-22T09:05:00Z", withdrawn_by: AGENT }
  );
  const tree = assembleTree(nodes);
  expect(tree.order).toEqual(before.order);
  expect(tree.rows.get(R1)).toMatchObject({ parent: ANSWER, state: "rejected" });
  expect(tree.rows.get(R1)?.node.rejected_by).toEqual(READER);
  expect(tree.rows.get(C1)?.parent).toBe(R1);
  expect(tree.rows.get(R3)).toMatchObject({ parent: POST, state: "withdrawn" });
  expect(tree.rows.get(C2)?.parent).toBe(R3);
  expect([
    isRemoved("rejected"),
    isRemoved("withdrawn"),
    isRemoved("gone"),
    isRemoved("proposed"),
  ]).toEqual([true, true, true, false]);
  const map = treeMap(tree, true, READER.id);
  expect(map.find((entry) => entry.id === ANSWER)?.requirements).toBe(1);
  expect(map.find((entry) => entry.id === POST)?.requirements).toBe(0);
  const r3 = tree.rows.get(R3);
  if (r3 === undefined) throw new Error("the tree holds no withdrawn row");
  expect(waitsOnReader(r3, true, READER.id)).toBe(false);
});

test("a question closed with no answer, or a deleted post, no longer waits on the reader", () => {
  const open = treeNode({ id: IDS.q2, kind: "ask", text: "A question nobody answered." });
  const closed: ConversationNode = {
    ...open,
    resolution: { at: "2026-12-22T10:00:00Z", by: READER, kind: "declined", reason: "" },
  };
  const rowOf = (node: ConversationNode) => {
    const row = assembleTree([node]).rows.get(rowIdOf("ask", IDS.q2));
    if (row === undefined) throw new Error("the tree holds no question");
    return row;
  };
  expect(waitsOnReader(rowOf(open), true, READER.id)).toBe(true);
  expect(waitsOnReader(rowOf(closed), true, READER.id)).toBe(false);
  expect(isRemoved("deleted")).toBe(true);
});
