import { expect, test } from "bun:test";
import { answerRowId, assembleTree } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { rowIdOf } from "../row-id";
import { answered, IDS, KEY, READER, sampleNodes, treeNode } from "../tree-fixtures";
import { findingRead, lensAddress, lensRead, readingOf, riskRead } from "./analysis-fixtures";
import { analysisRowId, holdIssueLenses } from "./analysis-rows";

const POST = `comment/${IDS.post}`;
const POST_ADDRESS = `dispatch://${KEY}/comment/${IDS.post}`;
const lensRow = (made: number) => analysisRowId("lens", lensAddress(made));
const findingRow = (made: number, block: string) =>
  analysisRowId("finding", findingRead(made, block, "").address);
const riskRow = (made: number) => analysisRowId("risk", riskRead(made, "").address);

function postWith(partial: Partial<ConversationNode>): ConversationNode[] {
  const post = treeNode({
    id: IDS.post,
    kind: "comment",
    text: "Ship the canary first.",
    ...partial,
  });
  const reply = treeNode(
    { id: IDS.reply1, kind: "comment", made_at: "2026-12-20T12:00:00Z", text: "Agreed." },
    post
  );
  return [post, reply];
}

const childrenOf = (nodes: readonly ConversationNode[], id: string) =>
  assembleTree(nodes).rows.get(id)?.children;

test("an issue with no lens and no reading assembles the rows it did before, in the same order", () => {
  const plain = assembleTree(sampleNodes());
  const empty = assembleTree(sampleNodes().map((node) => ({ ...node, lenses: [], readings: [] })));
  expect(empty.order).toEqual(plain.order);
  expect([...empty.byAddress]).toEqual([...plain.byAddress]);
  expect([...empty.rows.values()].some((row) => row.analysis !== undefined)).toBe(false);
});

test("a node's lenses stand under it after its own children, in the order they were invoked", () => {
  const nodes = postWith({
    lenses: [lensRead(1, POST_ADDRESS), lensRead(2, POST_ADDRESS), lensRead(3, POST_ADDRESS)],
  });
  expect(childrenOf(nodes, POST)).toEqual([
    `comment/${IDS.reply1}`,
    lensRow(1),
    lensRow(2),
    lensRow(3),
  ]);
  expect(assembleTree(nodes).rows.get(lensRow(2))?.depth).toBe(1);
});

test("a lens's findings and then its risks stand under it, and a lens on a lens, a finding or a risk stands under that row", () => {
  const nodes = postWith({
    lenses: [
      lensRead(1, POST_ADDRESS, {
        findings: [findingRead(1, "f1", "The rollback was never tried.")],
        risks: [riskRead(1, "The canary hides a slow leak.")],
      }),
      lensRead(2, POST_ADDRESS),
      lensRead(3, lensAddress(1)),
      lensRead(4, findingRead(1, "f1", "").address),
      lensRead(5, riskRead(1, "").address),
    ],
  });
  const tree = assembleTree(nodes);
  expect(tree.rows.get(lensRow(1))?.children).toEqual([
    findingRow(1, "f1"),
    riskRow(1),
    lensRow(3),
  ]);
  expect(tree.rows.get(findingRow(1, "f1"))?.children).toEqual([lensRow(4)]);
  expect(tree.rows.get(riskRow(1))?.children).toEqual([lensRow(5)]);
  expect(tree.order).toEqual([
    POST,
    `comment/${IDS.reply1}`,
    lensRow(1),
    findingRow(1, "f1"),
    lensRow(4),
    riskRow(1),
    lensRow(5),
    lensRow(3),
    lensRow(2),
  ]);
  expect(tree.rows.get(lensRow(4))?.depth).toBe(3);
  expect(tree.rows.get(findingRow(1, "f1"))?.text).toBe("The rollback was never tried.");
  expect(tree.rows.get(riskRow(1))?.text).toBe("The canary hides a slow leak.");
});

test("a lens, a finding or a risk that is gone draws no row", () => {
  const nodes = postWith({
    lenses: [
      lensRead(1, POST_ADDRESS, {
        findings: [findingRead(1, "f1", "Kept."), findingRead(1, "f2", "Gone.", { state: "gone" })],
        risks: [riskRead(1, "Gone too.", { state: "gone" })],
      }),
      lensRead(2, POST_ADDRESS, { state: "gone" }),
    ],
  });
  const tree = assembleTree(nodes);
  expect(tree.rows.get(lensRow(1))?.children).toEqual([findingRow(1, "f1")]);
  expect(tree.rows.has(lensRow(2))).toBe(false);
});

test("a lens row holds its verdict as its words, its author, its time and its address", () => {
  const nodes = postWith({
    lenses: [
      lensRead(1, POST_ADDRESS),
      lensRead(2, POST_ADDRESS, { author: { id: READER.id, kind: "person" }, verdict: null }),
    ],
  });
  const tree = assembleTree(nodes);
  const agent = tree.rows.get(lensRow(1));
  expect(agent?.kind).toBe("lens");
  expect(agent?.text).toBe("Verdict 1.");
  expect(agent?.by).toEqual({ id: lensRead(1, "").author?.id ?? "", kind: "session" });
  expect(agent?.person).toBe(false);
  expect(agent?.at).toBe("2026-12-21T01:00:00Z");
  expect(agent?.address).toBe(lensAddress(1));
  expect(tree.byAddress.get(lensAddress(1))).toBe(lensRow(1));
  const person = tree.rows.get(lensRow(2));
  expect(person?.text).toBe("");
  expect(person?.person).toBe(true);
  expect(person?.by).toEqual(READER);
});

test("readings stand first under an answered ask's answer, in the order they were made; an open ask draws none", () => {
  const ask = answered(
    treeNode({
      id: IDS.q1,
      kind: "ask",
      readings: [readingOf(1, "Reads it as a yes."), readingOf(2, "Reads it as urgent.")],
      text: "Ship on Monday?",
    }),
    { at: "2026-12-20T11:00:00Z", text: "Yes." }
  );
  const after = treeNode(
    { id: IDS.reply1, kind: "comment", made_at: "2026-12-20T12:00:00Z", text: "Noted." },
    ask
  );
  const open = treeNode({
    id: IDS.q2,
    kind: "ask",
    readings: [readingOf(3, "Never drawn.")],
    text: "Which day?",
  });
  const tree = assembleTree([ask, after, open]);
  const answer = answerRowId(rowIdOf("ask", IDS.q1));
  const first = analysisRowId("reading", readingOf(1, "").address);
  expect(tree.rows.get(answer)?.children).toEqual([
    first,
    analysisRowId("reading", readingOf(2, "").address),
    `comment/${IDS.reply1}`,
  ]);
  expect(tree.rows.get(first)?.kind).toBe("reading");
  expect(tree.rows.get(first)?.text).toBe("Reads it as a yes.");
  expect(tree.rows.get(first)?.person).toBe(false);
  expect(tree.rows.has(analysisRowId("reading", readingOf(3, "").address))).toBe(false);
});

test("lenses on the issue stand among the top rows by the time each was made, so a new one comes last", () => {
  const early = treeNode({
    id: IDS.c1,
    kind: "comment",
    made_at: "2026-12-21T00:30:00Z",
    text: "A.",
  });
  const late = treeNode({
    id: IDS.c2,
    kind: "comment",
    made_at: "2026-12-21T02:30:00Z",
    text: "B.",
  });
  const issue = `dispatch://${KEY}`;
  const lenses = [lensRead(1, issue), lensRead(3, issue), lensRead(4, lensAddress(1))];
  const tree = assembleTree(holdIssueLenses([early, late], lenses));
  expect(tree.roots).toEqual([`comment/${IDS.c1}`, lensRow(1), `comment/${IDS.c2}`, lensRow(3)]);
  expect(tree.rows.get(lensRow(1))?.children).toEqual([lensRow(4)]);
  expect(tree.rows.get(lensRow(3))?.depth).toBe(0);
  expect(assembleTree([early, late]).roots).toEqual([`comment/${IDS.c1}`, `comment/${IDS.c2}`]);
});
