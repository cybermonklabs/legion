import { expect, test } from "bun:test";
import { treeCounts } from "../../issue/tree-counts";
import { assembleTree, type TreeRow } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { IDS, KEY, treeNode } from "../tree-fixtures";
import { createRequest, kindsUnder, type Line, storedFrom, underAddress } from "../tree-lines";
import { stateWord, TREE_WORDS } from "../tree-words";
import { specGroups } from "../views/tree-views";
import { criterionLabel, takesCriterion } from "./criteria";

const PERSON = { id: "alice@example.com", kind: "user" } as const;
const CRITERION = "0b5c7a52-1c0e-4d8e-9a1f-3f0c6d2b7e41";
const UNDER = "7d1f0c3e-5a2b-4c6d-8e9f-0a1b2c3d4e5f";
const CRITERION_ROW = `criterion/${CRITERION}`;
const POST_ROW = `comment/${IDS.post}`;

function post(partial: Partial<ConversationNode> = {}): ConversationNode {
  return treeNode({
    author: [PERSON],
    id: IDS.post,
    kind: "comment",
    text: "Ship it.",
    ...partial,
  });
}

function criterion(partial: Partial<ConversationNode> = {}): ConversationNode {
  return treeNode(
    { author: [PERSON], id: CRITERION, kind: "criterion", text: "It ships by Friday.", ...partial },
    post()
  );
}

function requirementUnder(): ConversationNode {
  return treeNode(
    { id: UNDER, kind: "requirement", state: "settled", text: "The canary goes first." },
    criterion()
  );
}

function rowOf(nodes: readonly ConversationNode[], id: string): TreeRow {
  const row = assembleTree(nodes).rows.get(id);
  if (row === undefined) throw new Error(`no row ${id}`);
  return row;
}

test("a criterion stands under its comment, and a statement written under it stands under it", () => {
  const tree = assembleTree([post(), criterion(), requirementUnder()]);
  const row = tree.rows.get(CRITERION_ROW);
  expect(row?.kind).toBe("criterion");
  expect(row?.parent).toBe(POST_ROW);
  expect(row?.address).toBe(`dispatch://criterion/${CRITERION}`);
  expect(row?.text).toBe("It ships by Friday.");
  expect(row?.by).toEqual(PERSON);
  expect(tree.rows.get(`requirement/${UNDER}`)?.parent).toBe(CRITERION_ROW);
  expect(TREE_WORDS.kinds.criterion).toBe("criterion");
});

test("a gone criterion reads rejected, as a requirement does", () => {
  expect(stateWord("criterion", "gone")).toBe(TREE_WORDS.rejected);
});

test("Write under it on a criterion writes a requirement under the criterion", () => {
  const nodes = [post(), criterion()];
  const tree = assembleTree(nodes);
  expect(kindsUnder(rowOf(nodes, CRITERION_ROW))).toEqual(["requirement"]);
  expect(underAddress(KEY, CRITERION_ROW, tree)).toBe(`dispatch://criterion/${CRITERION}`);
});

test("a criterion line sends one typed-node creation under its node", () => {
  const line: Line = {
    after: null,
    key: "line:1",
    kind: "criterion",
    parent: POST_ROW,
    text: " By Friday. ",
  };
  const under = `dispatch://${KEY}/comment/${IDS.post}`;
  expect(createRequest(KEY, line, under, under)).toEqual({
    body: { ops: [{ after: under, kind: "criterion", op: "create", text: "By Friday.", under }] },
    method: "POST",
    path: `/api/v2/issues/${KEY}/node-operations`,
  });
  expect(
    storedFrom("criterion", {
      nodes: [{ address: `dispatch://criterion/${CRITERION}`, revision: "1", state: "live" }],
    })
  ).toEqual({ id: CRITERION, kind: "criterion", revision: "1" });
});

test("Spec draws a criterion with the statements and counts it", () => {
  const nodes = [post(), criterion(), requirementUnder()];
  const groups = specGroups(assembleTree(nodes));
  expect(groups.flatMap((group) => group.requirements)).toEqual([
    CRITERION_ROW,
    `requirement/${UNDER}`,
  ]);
  expect(groups[0]?.beside).toEqual([POST_ROW]);
  expect(treeCounts(nodes).spec).toBe(2);
  expect(treeCounts([post()]).spec).toBe(0);
});

test("Write a criterion stands only on a live ask, comment or message of this issue, for a writer the read lets write criteria", () => {
  const gate = { issueKey: KEY, mayWrite: true, mayWriteCriteria: true };
  const comment = rowOf([post()], POST_ROW);
  expect(takesCriterion(comment, gate)).toBe(true);
  expect(takesCriterion(comment, { ...gate, mayWriteCriteria: false })).toBe(false);
  expect(takesCriterion(comment, { ...gate, mayWrite: false })).toBe(false);
  expect(takesCriterion(rowOf([post({ issue: "INFRA-1" })], POST_ROW), gate)).toBe(false);
  expect(takesCriterion(rowOf([post({ issue: KEY })], POST_ROW), gate)).toBe(true);
  expect(takesCriterion(rowOf([post({ state: "deleted" })], POST_ROW), gate)).toBe(false);
  const ask = treeNode({ id: IDS.q1, kind: "ask", text: "Which region?" });
  expect(takesCriterion(rowOf([ask], `ask/${IDS.q1}`), gate)).toBe(true);
  const message = treeNode({ id: "m-1", kind: "message", text: "From the thread." });
  expect(takesCriterion(rowOf([message], "message/m-1"), gate)).toBe(true);
  const nodes = [post(), criterion(), requirementUnder()];
  expect(takesCriterion(rowOf(nodes, CRITERION_ROW), gate)).toBe(false);
  expect(takesCriterion(rowOf(nodes, `requirement/${UNDER}`), gate)).toBe(false);
});

test("the criterion box names the node's author and kind, not its words", () => {
  const label = criterionLabel(rowOf([post()], POST_ROW));
  expect(label.startsWith("Criterion under the post by ")).toBe(true);
  expect(label).not.toContain("Ship it.");
});
