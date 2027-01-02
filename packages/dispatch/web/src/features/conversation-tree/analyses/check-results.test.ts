import { expect, test } from "bun:test";
import { COMMIT, check, result } from "../../issue-page/check-fixtures";
import { GLYPH_TOKENS, NODE_STATE_WORDS } from "../../issue-page/page-words";
import type { ConversationNode } from "../conversation-wire";
import { IDS, KEY, nodeId, treeNode } from "../tree-fixtures";
import { analysisOf } from "./analysis-nodes";
import {
  checkIssues,
  checkStandingOf,
  resultState,
  standingState,
  withResults,
} from "./check-results";

const CHECK_ADDRESS = `dispatch://check/${IDS.c1}`;

const requirement = treeNode({ id: IDS.r1, kind: "requirement", text: "Keep each write." });

function ownCheck(partial: Partial<ConversationNode> = {}): ConversationNode {
  return treeNode(
    { id: IDS.c1, kind: "check", text: "Two writes read back.", ...partial },
    requirement
  );
}

const older = result({ created_at: "2026-11-14T00:58:00Z", id: nodeId(401), verdict: "fail" });
const newer = result({ created_at: "2026-11-15T09:00:00Z", id: nodeId(402) });

const block = check({
  block_id: IDS.c1,
  issue_key: KEY,
  ref: CHECK_ADDRESS,
  results: [older, newer],
});

test("an issue with no check reads no results", () => {
  const nodes = [requirement, treeNode({ id: IDS.post, kind: "comment", text: "Hi." })];
  expect(checkIssues(KEY, nodes)).toEqual([]);
  expect(withResults(nodes, [])).toBe(nodes);
  expect(withResults(nodes, [block])).toBe(nodes);
});

test("the results of the page's issue are read for its own checks, and a child issue's for its checks", () => {
  const child = treeNode({ id: nodeId(9), issue: "CORE-2", kind: "check", text: "Child." });
  const block = treeNode({
    id: `${KEY}/verification#b-c2`,
    kind: "block",
    supertag: "check",
    text: "B.",
  });
  expect(checkIssues(KEY, [requirement, ownCheck({ issue: KEY }), child, block])).toEqual([
    KEY,
    "CORE-2",
  ]);
  expect(checkIssues(KEY, [child])).toEqual(["CORE-2"]);
});

test("each result of a check stands under it as a node of its own, newest first, and the check holds its standing", () => {
  const nodes = [requirement, ownCheck()];
  const drawn = withResults(nodes, [block]);
  expect(drawn.slice(0, 2).map((node) => node.id)).toEqual([IDS.r1, IDS.c1]);
  const made = drawn.slice(2);
  expect(made.map((node) => [node.kind, node.id, node.parent?.kind, node.parent?.id])).toEqual([
    ["result", newer.id, "check", IDS.c1],
    ["result", older.id, "check", IDS.c1],
  ]);
  expect(analysisOf(made[0] ?? requirement)).toEqual({ kind: "result", result: newer });
  expect(made[0]?.author).toEqual([newer.actor]);
  expect(made[0]?.made_at).toBe(newer.created_at);
  expect(made[0]?.text).toBe(NODE_STATE_WORDS.check.passed);
  expect(made[1]?.text).toBe(NODE_STATE_WORDS.check.failed);
  expect(checkStandingOf(drawn[1] ?? requirement)).toBe("passed");
  expect(checkStandingOf(requirement)).toBeUndefined();
  expect(checkStandingOf(ownCheck())).toBeUndefined();
});

test("a result the list already holds keeps its place, and a check with no block keeps no standing", () => {
  const held = treeNode({ id: newer.id, kind: "result", text: "Held." });
  const other = treeNode({ id: IDS.c2, kind: "check", text: "Other." }, requirement);
  const drawn = withResults([requirement, ownCheck(), held, other], [block]);
  expect(drawn.filter((node) => node.id === newer.id)).toEqual([held]);
  expect(drawn.at(-1)?.id).toBe(older.id);
  expect(checkStandingOf(drawn[3] ?? requirement)).toBeUndefined();
});

test("a check with no result reads No result, and each verdict reads as a check's state does", () => {
  const none = withResults([ownCheck()], [{ ...block, results: [] }]);
  expect(none.map((node) => node.id)).toEqual([IDS.c1]);
  expect(checkStandingOf(none[0] ?? requirement)).toBe("no-result");
  expect(standingState("passed")).toEqual({
    glyph: GLYPH_TOKENS.states.check.passed,
    tone: "passed",
    value: "passed",
    word: NODE_STATE_WORDS.check.passed,
  });
  expect(standingState("older").tone).toBe("quiet");
  expect(resultState(older)).toMatchObject({ tone: "failed", word: NODE_STATE_WORDS.check.failed });
  expect(
    resultState({
      ...newer,
      retracted: { actor: newer.actor, created_at: "2026-11-16T00:00:00Z", reason: "Wrong run." },
    }).word
  ).toBe(NODE_STATE_WORDS.check.retracted);
  expect(newer.commit_sha).toBe(COMMIT);
});
