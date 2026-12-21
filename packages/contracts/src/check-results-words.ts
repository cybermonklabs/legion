import type {
  CheckBasis,
  CheckBlock,
  CheckCI,
  CheckPassStands,
  CheckResult,
  PassStandsSubject,
} from "./dispatch-api";
import { goTrimSpace } from "./go-blank";

// check-results-words.ts holds the words of the state at each head of a check, which
// `dispatch results` prints on the line of each head and the Verification tab shows in the row of
// each head, so the two say one thing in one way; and the one rule that picks, among the results
// of a check CI proves, the one its CI run derived, by which `dispatch results`, the Verification
// tab and the issue page each decide whether that run derived a result.

/** What the id of a result Dispatch derives from a check's CI run begins with, before that check
 *  run's own id (`ciResultIDPrefix` in packages/envoy/internal/dispatch/api/results_ci.go). The
 *  id of a result a role recorded against the check never begins with it. */
export const CI_RESULT_ID_PREFIX = "ci-run:";

/**
 * The result the read `ci` derived, among a check's results, or undefined where that read derived
 * none. Dispatch names the head `ci` read (`commit`, and `repo`) and the result that read derived
 * (`result`, absent where the run decided nothing), so the result is the one of that id: a result
 * derived at another head and a role's are never it, however alike their words are. A server
 * that names no head of `ci` read one head alone, the newest, so the result derived from a run is
 * that read's, wherever the API serves it.
 */
export function derivedResult(
  ci: CheckCI,
  results: readonly CheckResult[]
): CheckResult | undefined {
  if (ci.commit === undefined) {
    return results.find((result) => result.id.startsWith(CI_RESULT_ID_PREFIX));
  }
  return ci.result === undefined ? undefined : results.find((result) => result.id === ci.result);
}

/** A target check's selectors and evidence in words, and apart from them the page of the job that
 *  reported the deciding result, which each reader links or prints after the words itself. */
export interface CITargetSource {
  words: string;
  jobUrl?: string;
}

/**
 * A target check's selectors and evidence, which `dispatch results`, the Verification tab and the
 * issue page name in place of a CI job: the target and its case from the read, the configuration
 * from the check, since the read names none, the effective records' execution kinds, and the job
 * that reported the deciding result, never its conclusion. A blank selector adds no words. A check
 * whose read names no target is a job's, and gets undefined.
 */
export function ciTargetSource(check: CheckBlock): CITargetSource | undefined {
  const ci = check.ci;
  if (ci?.target === undefined) return undefined;
  const parts = [`${ci.target}${ci.test === undefined ? "" : ` case ${JSON.stringify(ci.test)}`}`];
  const configuration = check.ci_config === undefined ? "" : goTrimSpace(check.ci_config);
  if (configuration) parts.push(`configuration ${configuration}`);
  if (ci.execution?.length) parts.push(ci.execution.join(", "));
  if (ci.job_name !== undefined) parts.push(`job ${ci.job_name}`);
  const words = parts.join("; ");
  return ci.job_url === undefined ? { words } : { jobUrl: ci.job_url, words };
}

/**
 * A head's place, as its line names it: `#<number>` for an open pull request's head, and
 * `#<number> (merged)` for a merged one's final head. A pull request in another repository than
 * the issue's, whose basis names that repository, is `<owner>/<repo>#<number>`, since a number
 * alone does not say which repository holds it.
 */
export function subjectPlace(basis: CheckBasis): string {
  const number =
    basis.pull_request === undefined
      ? "a pull request"
      : `${basis.repo ?? ""}#${basis.pull_request}`;
  return basis.merged === true ? `${number} (merged)` : number;
}

/**
 * Whom a pass that stands came from, as the words after `from` name them: each role, then a
 * session with no role of the issue where the server says the pass of one stands (`no_role`),
 * which the server never names among the roles. It is empty where the answer names neither, and
 * it carries no punctuation of its own: each reader adds what its sentence needs. `A pass stands:
 * yes` of `dispatch results`, the line of each head, and the Verification tab's check line and
 * head rows all name them from this one list.
 */
export function passFromWords(pass: Pick<CheckPassStands, "no_role" | "roles">): string {
  const roles = pass.roles ?? [];
  const named = [
    ...(roles.length === 0 ? [] : [roles.join(", ")]),
    ...(pass.no_role === true ? ["a session with no role of the issue"] : []),
  ];
  return named.length === 0 ? "" : `from ${named.join(" and from ")}`;
}

/**
 * The state at one head, its roles and the ids of the results that decide it, as the words after
 * `<place> at <commit>: `. A pass of a session that held no role of its recording issue is named
 * in words where the server says one counts there (`no_role`), never as a blank role, as
 * `dispatch results` names it on the check's own line. A pass and a fail at the head name both,
 * and what ends that state; a head whose CI run Dispatch could not read names the run. A target
 * the pull request's run did not select reads yes at its head with no result, since the merge
 * group's run decides it, so its words say it is not due there rather than that a pass stands.
 */
export function subjectStateWords(subject: PassStandsSubject): string {
  const ids = subject.results ?? [];
  if (subject.ci?.case === "target_not_selected") {
    return `not due: the pull request's run did not select Bazel target ${subject.ci.target}; the merge group's run decides it.`;
  }
  if (subject.answer === "yes") {
    const named = passFromWords(subject);
    const from = named === "" ? "yes." : `yes, ${named}.`;
    if (ids.length === 0) return from;
    return ids.length === 1
      ? `${from} Pass ${ids[0]} decides it.`
      : `${from} Passes ${ids.join(", ")} decide it.`;
  }
  if (subject.answer === "no") {
    if (subject.reason !== "fail") return "no, as it holds no result.";
    return ids.length === 0 ? "no, as a fail counts there." : `no, as fail ${ids[0]} counts there.`;
  }
  if (subject.reason === "pass_and_fail") {
    // Dispatch names the newest pass, then the newest fail, at the head (PassStandsSubject). An
    // answer that names neither says what holds without them, as the yes and no paths do.
    const [pass, fail] = ids;
    const both =
      pass === undefined || fail === undefined
        ? "a pass and a fail count"
        : `pass ${pass} and fail ${fail} count`;
    return `not known, as ${both} at this commit. A later pass does not end this. A retraction of the wrong one ends it, and so does a change of the check's words. A new head of the pull request gets a state of its own.`;
  }
  if (subject.reason === "read_failed") {
    return `not known, as Dispatch could not read CI run ${subject.ci?.run ?? "of the check"} there.`;
  }
  return "not known.";
}

/**
 * The line that counts the merged pull requests a check compared with, which decide nothing
 * while an open one's head is a subject of it; undefined where no open head is a subject or no
 * merged pull request is compared with. A merged pull request gets no line of its own then.
 */
export function mergedPullRequestsWords(check: CheckBlock): string | undefined {
  const open = (check.pass_stands?.subjects ?? []).some(
    (subject) => subject.basis.kind === "pull_request" && subject.basis.merged !== true
  );
  const merged = (check.compared_with ?? []).filter(
    (basis) => basis.kind === "pull_request" && basis.merged === true
  ).length;
  if (!open || merged === 0) return undefined;
  return merged === 1
    ? "The 1 merged pull request decides nothing while one is open."
    : `The ${merged} merged pull requests decide nothing while one is open.`;
}
