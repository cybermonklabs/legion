import type { CheckBlock, CheckResult } from "../../api/types";

/**
 * The check and result words that the new issue page and today's Verification tab share
 * (`features/verification/VerificationTab.tsx` imports this file).
 *
 * This file imports nothing of the new page's word list (`page-words.ts`): what today's page
 * imports from here is bundled into the chunks it loads, so a word of the new page imported here
 * would ship in today's page. The facts a check's and a result's bodies draw, which read that
 * list, are in `check-node-facts.ts`.
 */

/** The standing pill in today's Verification tab and the check state on the new issue page. */
export const NOT_YET_DUE_LABEL = "Not yet due";

/** The standing pill in today's Verification tab and the check state on the new issue page for a
 *  Bazel target the pull request's run did not select: the merge group's run decides it. */
export const NOT_DUE_LABEL = "Not due at this head";

/** Whether a check reads `NOT_DUE_LABEL`: its pass stands only because the pull request's run did
 *  not select its Bazel target at each head the server read, so no run tested it there. A head
 *  with no result, or with a pass, decides the standing instead. */
export function notDueAtEveryHead(check: {
  readonly ci?: CheckBlock["ci"];
  readonly pass_stands?: CheckBlock["pass_stands"];
}): boolean {
  if (check.pass_stands?.answer !== "yes") return false;
  const subjects = check.pass_stands.subjects ?? [];
  if (subjects.length === 0) return check.ci?.case === "target_not_selected";
  return subjects.every((subject) => subject.ci?.case === "target_not_selected");
}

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
