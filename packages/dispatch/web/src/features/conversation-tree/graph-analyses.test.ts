import { expect, test } from "bun:test";
import type { CheckBlock } from "@legion/contracts";
import type { LensRead } from "@legion/contracts/dispatch-api-v2";
import { check, result } from "../issue-page/check-fixtures";
import { findingRead, lensAddress, lensRead, riskRead } from "./analyses/analysis-fixtures";
import { withAnalyses } from "./analyses/analysis-nodes";
import { checkStandingOf, withResults } from "./analyses/check-results";
import { type AssembledTree, assembleTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { GRAPH_LOOK, graphNodes } from "./graph-rows";
import { IDS, KEY, nodeId, treeNode } from "./tree-fixtures";

const ROOT = treeNode({ id: KEY, kind: "issue", text: "" });
const LENS = (made: number) => nodeId(100 + made);
const FINDING = (made: number, block: string) => `lens/${LENS(made)}#b-${block}`;
const CONSTRAINT_ADDRESS = `dispatch://constraint/${IDS.constraint}`;
const REQUIREMENT_ADDRESS = `dispatch://requirement/${IDS.r1}`;

function graph(
  plain: readonly ConversationNode[],
  conversation: readonly ConversationNode[] = [],
  issueLenses: readonly LensRead[] = [],
  blocks: readonly CheckBlock[] = []
): AssembledTree {
  const nodes = withAnalyses(graphNodes(KEY, plain, conversation, undefined), issueLenses);
  return assembleTree(withResults(nodes, blocks), GRAPH_LOOK);
}

const placeOf = (tree: AssembledTree, id: string) => {
  const row = tree.rows.get(id);
  return [row?.kind, row?.parent, row?.analysis?.kind];
};

function constraint(partial: Partial<ConversationNode> = {}): ConversationNode {
  return treeNode(
    {
      attributes: { reference: "RFC 3339, section 5.6", standard: "Dates follow ISO 8601." },
      id: IDS.constraint,
      kind: "constraint",
      text: "",
      ...partial,
    },
    ROOT
  );
}

function bareRequirement(partial: Partial<ConversationNode> = {}): ConversationNode {
  return treeNode({ id: IDS.r1, kind: "requirement", text: "Keep each write.", ...partial }, ROOT);
}

test("Graph draws each lens under its node, also on a constraint and on a requirement with no producer, with its findings and risks though the plain read lists none", () => {
  const onConstraint = lensRead(1, CONSTRAINT_ADDRESS, {
    findings: [findingRead(1, "f1", "The offset is lost.")],
    risks: [riskRead(1, "A reader drops the zone.")],
  });
  const onRequirement = lensRead(2, REQUIREMENT_ADDRESS);
  const tree = graph([
    constraint({ lenses: [onConstraint] }),
    bareRequirement({ lenses: [onRequirement] }),
  ]);
  const constraintRow = `graph/constraint/${IDS.constraint}`;
  const requirementRow = `graph/requirement/${IDS.r1}`;
  expect(tree.roots).toEqual([constraintRow, requirementRow]);
  expect(placeOf(tree, `graph/lens/${LENS(1)}`)).toEqual(["lens", constraintRow, "lens"]);
  expect(placeOf(tree, `graph/finding/${FINDING(1, "f1")}`)).toEqual([
    "finding",
    `graph/lens/${LENS(1)}`,
    "finding",
  ]);
  expect(placeOf(tree, `graph/risk/${nodeId(201)}`)).toEqual([
    "risk",
    `graph/lens/${LENS(1)}`,
    "risk",
  ]);
  expect(placeOf(tree, `graph/lens/${LENS(2)}`)).toEqual(["lens", requirementRow, "lens"]);
});

test("a lens the plain read lists bare keeps its place in Graph, is drawn once and draws whole", () => {
  const lens = lensRead(1, REQUIREMENT_ADDRESS, { verdict: null });
  const requirement = bareRequirement({ lenses: [lens] });
  const bare = treeNode({ id: LENS(1), kind: "lens", text: "" }, requirement);
  const tree = graph([requirement, bare]);
  const lensRows = tree.order.filter((id) => tree.rows.get(id)?.kind === "lens");
  expect(lensRows).toEqual([`graph/lens/${LENS(1)}`]);
  expect(placeOf(tree, `graph/lens/${LENS(1)}`)).toEqual([
    "lens",
    `graph/requirement/${IDS.r1}`,
    "lens",
  ]);
  expect(tree.rows.get(`graph/lens/${LENS(1)}`)?.address).toBe(lensAddress(1));
});

test("each constraint of the issue stands at the top of Graph, where both reads hold it", () => {
  const post = treeNode({ id: IDS.post, kind: "comment", text: "Dates?" }, ROOT);
  const tree = graph([post, constraint()], [post, constraint()]);
  expect(tree.rows.get(`graph/constraint/${IDS.constraint}`)?.parent).toBeNull();
  expect(tree.roots).toContain(`graph/constraint/${IDS.constraint}`);
});

test("the issue's own lenses stand at the top of Graph, a bare one where the plain read puts it", () => {
  const issueLens = lensRead(3, `dispatch://${KEY}`);
  const bare = treeNode({ id: LENS(3), kind: "lens", text: "Verdict 3." }, ROOT);
  const tree = graph([bare], [], [issueLens]);
  expect(tree.order).toEqual([`graph/lens/${LENS(3)}`]);
  expect(placeOf(tree, `graph/lens/${LENS(3)}`)).toEqual(["lens", null, "lens"]);
});

test("each check in Graph holds its standing, and its results stand under it, newest first", () => {
  const requirement = bareRequirement();
  const own = treeNode({ id: IDS.c1, kind: "check", text: "Two writes read back." }, requirement);
  const passed = result({ created_at: "2026-11-15T09:00:00Z", id: nodeId(402) });
  const failed = result({ created_at: "2026-11-14T00:58:00Z", id: nodeId(401), verdict: "fail" });
  const block = check({
    block_id: IDS.c1,
    issue_key: KEY,
    ref: `dispatch://check/${IDS.c1}`,
    results: [failed, passed],
  });
  const tree = graph([requirement, own], [], [], [block]);
  const checkRow = `graph/check/${IDS.c1}`;
  expect(tree.rows.get(checkRow)?.children).toEqual([
    `graph/result/${passed.id}`,
    `graph/result/${failed.id}`,
  ]);
  expect(placeOf(tree, `graph/result/${passed.id}`)).toEqual(["result", checkRow, "result"]);
  expect(tree.rows.get(`graph/result/${passed.id}`)?.address).toBe(
    `dispatch://result/${passed.id}`
  );
  expect(checkStandingOf(tree.rows.get(checkRow)?.node ?? own)).toBe("passed");
});

test("an issue with no lens, no reading and no check draws in Graph as before", () => {
  const post = treeNode({ id: IDS.post, kind: "comment", text: "Hi." }, ROOT);
  const task = treeNode(
    { id: `${KEY}/plan#b-1`, kind: "block", supertag: "plan_task", text: "Do." },
    ROOT
  );
  const plain = graphNodes(KEY, [post, task], [], undefined);
  expect(withResults(withAnalyses(plain, []), [])).toBe(plain);
  expect(graph([post, task])).toEqual(assembleTree(plain, GRAPH_LOOK));
});

test("a node the plain read lists bare of a lens, finding, risk, reading or result kind takes its row kind", () => {
  const kinds = ["lens", "risk", "reading", "result"].map((kind, index) => {
    const node = treeNode({ id: nodeId(500 + index), kind, text: kind }, ROOT);
    return assembleTree([node], GRAPH_LOOK).rows.get(`graph/${kind}/${node.id}`)?.kind;
  });
  expect(kinds).toEqual(["lens", "risk", "reading", "result"]);
  const finding = treeNode({ id: "f", kind: "block", supertag: "finding", text: "F" }, ROOT);
  expect(assembleTree([finding], GRAPH_LOOK).rows.get("graph/block/f")?.kind).toBe("finding");
  const other = treeNode({ id: "k", kind: "block", supertag: "lens_kind", text: "K" }, ROOT);
  expect(assembleTree([other], GRAPH_LOOK).rows.get("graph/block/k")?.kind).toBe("node");
});
