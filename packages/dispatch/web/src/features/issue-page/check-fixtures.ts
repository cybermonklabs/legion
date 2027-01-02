import type { CheckBlock, CheckResult } from "@legion/contracts";

export const ISSUE_KEY = "CORE-1";

export const COMMIT = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";

export const OTHER_COMMIT = "99887766554433221100ffeeddccbbaa99887766";

export const VERIFICATION_SLUG = "verification-md";

export function check(partial: Partial<CheckBlock> & { block_id: string }): CheckBlock {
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
