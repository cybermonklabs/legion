import type { CheckResult } from "../../api/types";

/**
 * The words a result's role reads in, the one part of a result's facts that today's Verification
 * tab draws too (`features/verification/VerificationTab.tsx` imports this file).
 *
 * This file imports no issue-page catalog: today's Verification tab loads its shared role
 * words. The facts a check's and a result's bodies draw live in `check-node-facts.ts`, whose
 * words come from the small `node-words.ts` leaf rather than `page-words.ts`.
 */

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
