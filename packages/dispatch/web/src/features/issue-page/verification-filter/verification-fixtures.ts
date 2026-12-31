import type { CheckBlock as StandingCheckBlock } from "@legion/contracts";
import type { CheckBlock, CheckResult } from "../../../api/types";
import { checkFacts, resultFacts } from "../check-node-facts";
import type { TreeNode } from "../issue-tree";
import type { NodeType } from "../page-words";
import { type PresetView, presetView } from "../presets";
import { blockNodeId, checkStanding } from "../statement-rules";

export const ISSUE_KEY = "CORE-1";

export const COMMIT = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";

export const OTHER_COMMIT = "99887766554433221100ffeeddccbbaa99887766";

export const VERIFICATION_SLUG = "verification-md";
export const SPEC_SLUG = "spec";

export function node(partial: Partial<TreeNode> & { id: string; type: NodeType }): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    question: false,
    replaced: false,
    text: partial.id,
    transcluded: false,
    waiting: false,
    ...partial,
  };
}

export function check(
  partial: Partial<StandingCheckBlock> & { block_id: string }
): StandingCheckBlock {
  const blockId = partial.block_id;
  return {
    artifact_id: "artifact-verification",
    compared_with: [{ commit: COMMIT, kind: "named" }],
    issue_key: ISSUE_KEY,
    negative_control: "Break the row and the run fails.",
    pass_stands: { answer: "yes" },
    ref: `dispatch://${ISSUE_KEY}/artifact/${VERIFICATION_SLUG}#b-${blockId}`,
    results: [],
    run: "bun test web/src",
    sha256: "sum",
    surface: "browser",
    text: `The page draws ${blockId}.`,
    version: 1,
    when: "before_merge",
    ...partial,
  };
}

export function result(partial: Partial<CheckResult> & { id: string }): CheckResult {
  return {
    actor: { id: "tester", kind: "session", origin: { session_title: "the tester" } },
    check_artifact_id: "artifact-verification",
    check_block_id: "c-one",
    check_issue_key: ISSUE_KEY,
    check_sha256: "sum",
    check_version: 1,
    check_words_moved: false,
    commit_sha: COMMIT,
    commit_stands: { answer: "at_basis" },
    created_at: "2026-11-14T00:58:00Z",
    excluded: 0,
    failed: 0,
    issue_key: ISSUE_KEY,
    negative_control: "Break the row and the run fails.",
    observed: "41 passed",
    role: "tester",
    run: "bun test web/src",
    screenshots: [],
    session: "session-1",
    skipped: 0,
    surface: "browser",
    verdict: "pass",
    ...partial,
  };
}

export function checkNode(block: CheckBlock): TreeNode {
  return node({
    children: (block.results ?? []).map((recorded) =>
      node({
        at: recorded.created_at,
        author: recorded.actor,
        facts: resultFacts(recorded),
        id: recorded.id,
        text: recorded.observed,
        type: "result",
      })
    ),
    facts: checkFacts(block),
    id: blockNodeId(VERIFICATION_SLUG, block.block_id),
    reference: block.ref,
    state: checkStanding(block).state,
    text: block.text,
    type: "check",
  });
}

export function statementNode(
  blockId: string,
  text: string,
  checks: readonly TreeNode[] = []
): TreeNode {
  return node({
    children: checks,
    id: blockNodeId(SPEC_SLUG, blockId),
    reference: `dispatch://${ISSUE_KEY}/${SPEC_SLUG}#b-${blockId}`,
    statement: true,
    text,
    type: "requirement",
  });
}

export function verificationPreset(
  under: readonly TreeNode[],
  named: readonly string[] = []
): PresetView {
  const issue = node({ children: under, id: ISSUE_KEY, text: "An issue", type: "issue" });
  return presetView(issue, "verification", "", new Set(named));
}

export function verificationView(
  under: readonly TreeNode[],
  named: readonly string[] = []
): TreeNode {
  return verificationPreset(under, named).root;
}
