import { expect, test } from "bun:test";
import { treeCounts } from "../../issue/tree-counts";
import {
  type AssembledTree,
  assembleTree,
  checksServingOnly,
  firstLineIn,
  rowWaits,
  type TreeRow,
} from "../assemble";
import type { ConversationNode, IssueTreeServingCheck } from "../conversation-wire";
import { rowIdOf } from "../row-id";
import { servedRowsOf } from "../steady-rows";
import { AGENT, IDS, KEY, nodeId, sampleNodes, treeNode } from "../tree-fixtures";
import { kindsUnder, placeAmong } from "../tree-lines";
import { documentReference } from "../tree-reference";
import { verificationEntries } from "../views/tree-views";
import { CHILD_CHECK, CHILD_KEY, lensRead, servingCheck } from "./analysis-fixtures";
import { analysisRowId, withAnalyses } from "./analysis-nodes";
import { descendantOf, withDescendantChecks } from "./descendant-checks";
import { lensTargetOf } from "./LensMenu";

const R1 = `dispatch://requirement/${IDS.r1}`;
const R3 = `dispatch://requirement/${IDS.r3}`;
const ABOVE = `dispatch://requirement/${nodeId(401)}`;
const R1_ROW = rowIdOf("requirement", IDS.r1);
const R3_ROW = rowIdOf("requirement", IDS.r3);
const C1_ROW = rowIdOf("check", IDS.c1);
const C2_ROW = rowIdOf("check", IDS.c2);
const BOTH = [R1, R3, ABOVE];

function nodesWith(served: {
  readonly r1?: readonly IssueTreeServingCheck[];
  readonly r3?: readonly IssueTreeServingCheck[];
}): ConversationNode[] {
  return sampleNodes().map((node) => {
    const listed = node.id === IDS.r1 ? served.r1 : node.id === IDS.r3 ? served.r3 : undefined;
    return listed === undefined ? node : { ...node, served_by_descendants: listed };
  });
}

const both = (partial: Partial<IssueTreeServingCheck> = {}) =>
  nodesWith({ r1: [servingCheck(BOTH, partial)], r3: [servingCheck(BOTH, partial)] });

const drawn = (nodes: readonly ConversationNode[]) => assembleTree(withAnalyses(nodes));

const placed = (tree: AssembledTree): readonly string[] =>
  tree.order.filter((id) => tree.rows.get(id)?.address === CHILD_CHECK);

function rowOf(tree: AssembledTree, id: string | undefined): TreeRow {
  const row = id === undefined ? undefined : tree.rows.get(id);
  if (row === undefined) throw new Error(`the tree holds no row ${id}`);
  return row;
}

test("a child issue's check that serves two statements stands under each of them, as the check's one node marked with its issue", () => {
  const tree = drawn(both());
  const ids = placed(tree);
  expect(ids).toHaveLength(2);
  expect(new Set(ids).size, "two places of the check share a row id").toBe(2);
  expect(ids.map((id) => rowOf(tree, id).parent)).toEqual([R1_ROW, R3_ROW]);
  expect(rowOf(tree, R1_ROW).children).toEqual([C1_ROW, ids[0]]);
  expect(rowOf(tree, R3_ROW).children).toEqual([C2_ROW, ids[1]]);
  const given = servingCheck(BOTH);
  for (const id of ids) {
    const row = rowOf(tree, id);
    expect(row).toMatchObject({
      address: CHILD_CHECK,
      at: given.made_at,
      by: AGENT,
      kind: "check",
      state: "settled",
      text: given.text,
    });
    expect(row.node.id, "the node is not named by the check's graph node").toBe(nodeId(400));
    expect(row.node.issue).toBe(CHILD_KEY);
    expect(row.node.attributes).toEqual(given.attributes);
    expect(descendantOf(row.node)?.issue).toBe(CHILD_KEY);
  }
  expect(descendantOf(rowOf(tree, C1_ROW).node), "a check of this issue").toBeUndefined();
});

test("each place serves only the statement it stands under, and names the check's other parents: a drawn statement by its row, another by its address", () => {
  const tree = drawn(both());
  const [first, second] = placed(tree);
  expect(rowOf(tree, first).node.serves).toEqual([R1]);
  expect(rowOf(tree, second).node.serves).toEqual([R3]);
  const named = servedRowsOf(tree);
  const words = (id: string) => firstLineIn(tree, rowOf(tree, id), 60);
  expect(named.get(first ?? "")).toEqual([
    { id: R3_ROW, words: words(R3_ROW) },
    { address: ABOVE, words: ABOVE },
  ]);
  expect(named.get(second ?? "")).toEqual([
    { id: R1_ROW, words: words(R1_ROW) },
    { address: ABOVE, words: ABOVE },
  ]);
  expect(named.get(C1_ROW), "a check of this issue names what it did").toEqual([]);
});

test("Verification lists it under each statement it serves, and each statement counts it once, as a check of this issue", () => {
  for (const nodes of [
    both(),
    nodesWith({
      r1: [servingCheck(BOTH), servingCheck(BOTH)],
      r3: [servingCheck(BOTH)],
    }),
  ]) {
    const tree = drawn(nodes);
    const [first, second] = placed(tree);
    expect(placed(tree)).toHaveLength(2);
    const checks = new Map(verificationEntries(tree).map((entry) => [entry.requirement, entry]));
    expect(checks.get(R1_ROW)?.checks).toEqual([C1_ROW, first]);
    expect(checks.get(R3_ROW)?.checks).toEqual([C2_ROW, second]);
    expect(checks.get(rowIdOf("requirement", IDS.r2))?.checks).toEqual([]);
  }
});

test("a node with no served_by_descendants, with none in it, or with only a gone or malformed one keeps the read as it is", () => {
  const plain = sampleNodes();
  expect(withDescendantChecks(plain)).toBe(plain);
  expect(withAnalyses(plain)).toBe(plain);
  const empty = nodesWith({ r1: [], r3: [] });
  expect(withDescendantChecks(empty)).toBe(empty);
  expect(withAnalyses(empty)).toBe(empty);
  const malformed = [
    servingCheck(BOTH, { state: "gone" as IssueTreeServingCheck["state"] }),
    servingCheck(BOTH, { address: R3 }),
    servingCheck(BOTH, { address: `dispatch://check/` }),
    servingCheck(BOTH, { issue: "" }),
    { ...servingCheck(BOTH), text: 7 },
    null,
  ] as unknown as IssueTreeServingCheck[];
  const wrong = nodesWith({ r1: malformed });
  expect(withDescendantChecks(wrong)).toBe(wrong);
  const notListed = sampleNodes().map((node) =>
    node.id === IDS.r1
      ? ({ ...node, served_by_descendants: {} } as unknown as ConversationNode)
      : node
  );
  expect(withDescendantChecks(notListed)).toBe(notListed);
  const onAPost = sampleNodes().map((node) =>
    node.id === IDS.post ? { ...node, served_by_descendants: [servingCheck(BOTH)] } : node
  );
  expect(withDescendantChecks(onAPost)).toBe(onAPost);
  expect(assembleTree(withAnalyses(plain)).order).toEqual(assembleTree(plain).order);
});

test("a field of the wrong shape costs only that field, and the check keeps its place", () => {
  const given = {
    ...servingCheck(BOTH),
    attributes: { run: "bun test", when: 1 },
    author: null,
    made_at: 5,
    serves: [7, R3],
  } as unknown as IssueTreeServingCheck;
  const tree = drawn(nodesWith({ r1: [given] }));
  const [only] = placed(tree);
  expect(rowOf(tree, only)).toMatchObject({ at: null, by: undefined, parent: R1_ROW });
  expect(rowOf(tree, only).node.attributes).toEqual({ run: "bun test" });
  expect(servedRowsOf(tree).get(only ?? "")).toEqual([
    { id: R3_ROW, words: firstLineIn(tree, rowOf(tree, R3_ROW), 60) },
  ]);
});

test("it is no row under the child issue's own row", () => {
  const child = treeNode({ id: CHILD_KEY, kind: "issue", text: "The child issue." });
  const tree = drawn([...both(), child]);
  const childRow = rowIdOf("issue", CHILD_KEY);
  expect(rowOf(tree, childRow).children).toEqual([]);
  expect(placed(tree).map((id) => rowOf(tree, id).parent)).toEqual([R1_ROW, R3_ROW]);
});

test("the check's address lands on its first place", () => {
  const tree = drawn(both());
  const [first, second] = placed(tree);
  expect(first).not.toBe(second);
  expect(tree.byAddress.get(CHILD_CHECK)).toBe(first ?? "");
});

test("a node under the check, as a result or a lens is, stands under the place its address lands on, once", () => {
  const under = treeNode({
    id: nodeId(402),
    kind: "comment",
    parent: { first_line: "", id: nodeId(400), kind: "check", supertag: "check" },
    text: "A result of the child issue's check.",
  });
  for (const nodes of [
    [...both(), under],
    [under, ...both()],
    [...both()].reverse().concat(under),
  ]) {
    const tree = drawn(nodes);
    const landing = tree.byAddress.get(CHILD_CHECK);
    const others = placed(tree).filter((id) => id !== landing);
    const row = rowOf(tree, rowIdOf("comment", nodeId(402)));
    expect(row.parent).toBe(landing ?? "");
    expect(rowOf(tree, landing).children).toContain(row.id);
    expect(others).toHaveLength(1);
    expect(others.flatMap((id) => rowOf(tree, id).children)).toEqual([]);
    expect(tree.roots).not.toContain(row.id);
  }
});

test("a line written after a child issue's check is placed after this issue's own row above it, or first under the statement", () => {
  const tree = drawn(both());
  const [first] = placed(tree);
  expect(placeAmong(KEY, tree, R1_ROW, first ?? null)).toEqual({
    after: `dispatch://check/${IDS.c1}`,
    under: R1,
  });
  const alone = drawn(nodesWith({ r1: [servingCheck([R1])] }).filter((node) => node.id !== IDS.c1));
  expect(placeAmong(KEY, alone, R1_ROW, placed(alone)[0] ?? null)).toEqual({
    after: R1,
    under: R1,
  });
});

test("the Verification count counts a child issue's check once, however many statements it stands under", () => {
  expect(treeCounts(both()).verification).toBe(treeCounts(sampleNodes()).verification + 1);
});

test("the check's lenses stand once, under the place its address lands on, and none stand without a lenses field", () => {
  const lens = lensRead(1, CHILD_CHECK);
  const tree = drawn(both({ lenses: [lens] }));
  const lenses = tree.order.filter((id) => tree.rows.get(id)?.analysis?.kind === "lens");
  expect(lenses).toEqual([analysisRowId("lens", lens.address)]);
  expect(rowOf(tree, lenses[0]).parent).toBe(tree.byAddress.get(CHILD_CHECK) ?? "");
  const bare = drawn(both());
  expect(bare.order.filter((id) => bare.rows.get(id)?.analysis !== undefined)).toEqual([]);
});

test("Lens on a child issue's check posts to that issue, on the check's address, and reads this issue's tree again", () => {
  const tree = drawn(both());
  const [first] = placed(tree);
  const target = lensTargetOf(rowOf(tree, first), KEY, () => {});
  expect({ issueKey: target?.issueKey, on: target?.on, reads: target?.tree }).toEqual({
    issueKey: CHILD_KEY,
    on: CHILD_CHECK,
    reads: KEY,
  });
  const own = lensTargetOf(rowOf(tree, C1_ROW), KEY, () => {});
  expect({ issueKey: own?.issueKey, reads: own?.tree }).toEqual({ issueKey: KEY, reads: KEY });
});

test("a child's Verification-document check stands under each statement it serves, as one row a place, with its document address and no Lens", () => {
  const address = `dispatch://${CHILD_KEY}/artifact/verification-md#b-c-run`;
  const tree = drawn(both({ address, lenses: [lensRead(2, address)], state: "live" }));
  const rows = tree.order.filter((id) => tree.rows.get(id)?.address === address);
  expect(rows.map((id) => rowOf(tree, id).parent)).toEqual([R1_ROW, R3_ROW]);
  expect(tree.byAddress.get(address)).toBe(rows[0] ?? "");
  expect(rows.map((id) => lensTargetOf(rowOf(tree, id), KEY, () => {}))).toEqual([
    undefined,
    undefined,
  ]);
  expect(tree.order.filter((id) => tree.rows.get(id)?.analysis !== undefined)).toEqual([]);
  for (const entry of verificationEntries(tree).filter((each) =>
    [R1_ROW, R3_ROW].includes(each.requirement)
  )) {
    expect(entry.checks.filter((id) => rows.includes(id))).toHaveLength(1);
  }
  expect(placed(drawn(both({ state: "live" })))).toEqual([]);
});

test("a spec requirement block of a document-mode issue takes its child checks, and never names itself as another parent", () => {
  const blockId = `${KEY}/spec#rq-9`;
  const here = documentReference(blockId) ?? "";
  const block = treeNode({
    id: blockId,
    kind: "block",
    supertag: "requirement",
    text: "A spec requirement block.",
  });
  const tree = drawn([
    ...sampleNodes(),
    { ...block, served_by_descendants: [servingCheck([here, R1])] },
  ]);
  const under = placed(tree).filter((id) => rowOf(tree, id).parent === rowIdOf("block", blockId));
  expect(under).toHaveLength(1);
  const row = rowOf(tree, under[0]);
  expect(here).toStartWith(`dispatch://${KEY}/spec#b-`);
  expect(row.node.serves).toEqual([here]);
  expect(descendantOf(row.node)?.others).toEqual([R1]);
  const other = treeNode({
    id: `${KEY}/spec#ct-1`,
    kind: "block",
    supertag: "constraint",
    text: "A constraint.",
  });
  expect(
    withDescendantChecks([{ ...other, served_by_descendants: [servingCheck([here])] }])
  ).toHaveLength(1);
});

test("rejecting a statement takes no child issue's check with it", () => {
  const tree = drawn(nodesWith({ r3: [servingCheck([R3])] }));
  expect(placed(tree)).toHaveLength(1);
  expect(checksServingOnly(tree, R3_ROW)).toEqual([C2_ROW]);
});

test("a child issue's check takes no write here: it waits for no Accept or Reject, and no row is written under it", () => {
  const tree = drawn(both({ state: "proposed" }));
  const [first] = placed(tree);
  const row = rowOf(tree, first);
  expect(row.state).toBe("proposed");
  expect(rowWaits(row, true)).toBe(false);
  expect(rowWaits(rowOf(tree, C1_ROW), true), "a proposed check of this issue").toBe(true);
  expect(kindsUnder(row)).toEqual([]);
  expect(kindsUnder(rowOf(tree, C1_ROW))).toEqual(["post", "question"]);
});
