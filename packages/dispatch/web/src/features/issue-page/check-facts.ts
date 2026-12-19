import type { CheckResult } from "../../api/types";

/**
 * The check and result words that the new issue page and today's Verification tab share
 * (`features/verification/VerificationTab.tsx` imports this file).
 *
 * This file imports no issue-page catalog: today's Verification tab loads its shared role
 * words. The facts a check's and a result's bodies draw live in `check-node-facts.ts`, whose
 * words come from the small `node-words.ts` leaf rather than `page-words.ts`.
 */

/** The standing pill in today's Verification tab and the check state on the new issue page. */
export const NOT_YET_DUE_LABEL = "Not yet due";

/** Why nothing was compared in today's Verification tab and the new issue page's check body. */
export const NO_PULL_REQUEST_ON_BRANCHES_REASON =
  "No pull request of the issue is on a branch the check names.";

/** Why a deferred check compared nothing, in today's Verification tab and the new issue page's
 *  check body. */
export const NOT_YET_DUE_REASON =
  "The check names no branch and part of the issue is open, so it is not yet due.";

/** The role a result's body and the Verification tab draw for it: the role its recording session
 *  holds on the issue it was recorded on, and, where the result stores no role, "no role of" that
 *  issue, named where it is another issue than the check's: true whether the session holds no role
 *  there or its credential did not prove it on a proven-sessions project, and for a person. Every
 *  reader draws a result with no role in words, never as a blank. */
export function resultRoleWords(result: CheckResult): string {
  if (result.role !== "") return result.role;
  return result.issue_key === result.check_issue_key
    ? "no role of this issue"
    : `no role of ${result.issue_key}`;
}
