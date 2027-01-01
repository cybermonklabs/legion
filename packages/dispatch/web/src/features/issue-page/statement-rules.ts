import type {
  CheckBlock,
  CheckReport,
  CheckResult,
  DisplayTree,
  IssueCoverage,
  IssueDetails,
} from "@legion/contracts";
import { primarySpec } from "../../api/issue-cache";
import { newestTimeFirst } from "../../lib/timestamps";
import { parseNodeReference } from "../refs/routes";
import type { CheckState, StatementState } from "./page-words";

export function blockNodeId(slug: string, blockId: string): string {
  return `${slug}#b-${blockId}`;
}

export function nodeIdOf(
  issue: Pick<IssueDetails, "artifacts" | "key" | "primary_artifact_id">
): (reference: string) => string | undefined {
  const key = issue.key;
  const specSlug = primarySpec(issue)?.slug ?? "";
  return (reference: string): string | undefined => {
    const route = parseNodeReference(reference);
    if (route === undefined || !("key" in route) || route.key !== key) return undefined;
    const block = "block" in route ? route.block : undefined;
    if (route.kind === "spec") {
      return block === undefined ? specSlug : blockNodeId(specSlug, block.id);
    }
    if (route.kind === "artifact") {
      return block === undefined ? route.slug : blockNodeId(route.slug, block.id);
    }
    if (route.kind === "ask" || route.kind === "comment" || route.kind === "message") {
      return route.id;
    }
    return route.kind === "issue" ? key : undefined;
  };
}

export function coverageStatements(
  issue: Pick<IssueDetails, "artifacts" | "key" | "primary_artifact_id">,
  coverage: IssueCoverage | undefined
): (reference: string) => boolean {
  const specSlug = primarySpec(issue)?.slug ?? "";
  const statements = new Set(
    (coverage?.requirements ?? []).map((requirement) => blockNodeId(specSlug, requirement.block_id))
  );
  const nodeIdOfReference = nodeIdOf(issue);
  return (reference: string): boolean => {
    const id = nodeIdOfReference(reference);
    return id !== undefined && statements.has(id);
  };
}

function couldNotRead({ ci_unread, pass_stands }: CheckStateReads): boolean {
  return (
    pass_stands?.answer === "unknown" &&
    pass_stands.reason !== "pass_and_fail" &&
    (ci_unread === true || pass_stands.reason === "read_failed")
  );
}

function checkState(check: CheckStateReads, standing: readonly CheckResult[]): CheckState {
  if (!(check.results ?? []).some(countsForSomething)) return "no-result";
  if (check.pass_stands === undefined) return "unreadable";
  if (check.pass_stands.answer === "yes") return "passed";
  if (check.pass_stands.answer === "unknown") return "unmarked";
  const newest = standing[0];
  if (newest === undefined) {
    return (check.results ?? []).some(standsAsEvidence) ? "no-result" : "retracted";
  }
  if (newest.check_words_moved === true) return "older";
  return newest.commit_stands?.answer === "other_commit" ? "older" : "failed";
}

export type CheckStateReads = Pick<CheckBlock, "ci_unread" | "results" | "when"> & {
  readonly pass_stands?: CheckBlock["pass_stands"];
  readonly report?: CheckBlock["report"];
  readonly subject?: CheckBlock["subject"];
};

/** What a check reads: its state, the result it stands on, and for a check CI's test reports
 *  decide, the report that decided it (`CheckBlock.report`), whose commit places it. */
export interface CheckStanding {
  readonly report?: CheckReport;
  readonly state: CheckState;
  readonly stands?: CheckResult;
}

export function checkStanding(check: CheckStateReads): CheckStanding {
  if (couldNotRead(check)) return { state: "unreadable" };
  if (readsTheLiveDeploy(check) && check.pass_stands?.reason !== "no_result") {
    return liveStanding(check);
  }
  const standing = newestFirst(standingResults(check));
  const here = decidingResult(check, standing.filter(standsAtBasis));
  const report = check.report;
  if (report !== undefined && (here === undefined || here.verdict === "pass")) {
    return { report, state: reportState(check.pass_stands) };
  }
  if (here !== undefined) {
    return { stands: here, state: here.verdict === "pass" ? "passed" : "failed" };
  }
  const state = checkState(check, standing);
  const stands = state === "passed" ? undefined : standing[0];
  return { state, ...(stands === undefined ? {} : { stands }) };
}

/** The state of a check whose test reports decide it and that no result counts for: the
 *  server's answer alone. A `no` is Failed where a declaring test failed, at the named commit
 *  (`reason`) or at a head (a subject's `reason`), and No result where the report is missing,
 *  stale or incomplete. */
function reportState(answer: CheckStateReads["pass_stands"]): CheckState {
  if (answer === undefined) return "unreadable";
  if (answer.answer === "yes") return "passed";
  if (answer.answer === "unknown") return "unmarked";
  const failed =
    answer.reason === "fail" ||
    (answer.subjects ?? []).some((head) => head.answer === "no" && head.reason === "fail");
  return failed ? "failed" : "no-result";
}

function newestAtEachCommit(newestFirstResults: readonly CheckResult[]): readonly CheckResult[] {
  const newest = new Map<string, CheckResult>();
  for (const result of newestFirstResults) {
    if (!newest.has(result.commit_sha)) newest.set(result.commit_sha, result);
  }
  return [...newest.values()];
}

function decidingResult(
  check: CheckStateReads,
  newestFirstResults: readonly CheckResult[]
): CheckResult | undefined {
  if (check.pass_stands === undefined) return undefined;
  const newest = newestFirstResults[0];
  if (check.when !== "before_merge") return newest;
  const atHeads = newestAtEachCommit(newestFirstResults);
  const failed = atHeads.find(
    (result) => result.verdict !== "pass" && result.commit_stands?.basis?.merged !== true
  );
  const passed =
    check.pass_stands.answer === "yes"
      ? atHeads.find((result) => result.verdict === "pass")
      : undefined;
  return failed ?? passed ?? newest;
}

function readsTheLiveDeploy(check: CheckStateReads): boolean {
  return (
    (check.subject === "production" || check.subject === "graph") &&
    (check.when === "after_merge" || check.when === "default_branch")
  );
}

function liveStanding(check: CheckStateReads): CheckStanding {
  const answer = check.pass_stands;
  if (answer === undefined) return { state: "unreadable" };
  if (answer.answer === "unknown") return { state: "unmarked" };
  const named = answer.results?.[0];
  const stands = (check.results ?? []).find((result) => result.id === named);
  const state = answer.answer === "yes" ? "passed" : "failed";
  return { state, ...(stands === undefined ? {} : { stands }) };
}

export function speaksForTheCheckNow(result: CheckResult): boolean {
  return countsForSomething(result) && result.check_words_moved !== true;
}

export function standsAtBasis(result: CheckResult): boolean {
  return speaksForTheCheckNow(result) && result.commit_stands?.answer === "at_basis";
}

export function countsForSomething(result: CheckResult): boolean {
  return (result.not_counted ?? "") === "";
}

export function standsAsEvidence(result: CheckResult): boolean {
  return result.retracted === undefined && countsForSomething(result);
}

export function standingResults(check: CheckStateReads): readonly CheckResult[] {
  const answer = check.pass_stands;
  return (check.results ?? []).filter((result) => {
    if (!standsAsEvidence(result)) return false;
    if (check.when !== "after_merge" || answer === undefined) return true;
    if (answer.results?.length && !answer.results.includes(result.id)) return false;
    if (answer.reason === "no_result") {
      return !speaksForTheCheckNow(result) || result.commit_stands?.answer === "other_commit";
    }
    if (!standsAtBasis(result)) return true;
    if (answer.answer === "unknown" && answer.reason !== "pass_and_fail") return false;
    return true;
  });
}

export function newestFirst(results: readonly CheckResult[]): readonly CheckResult[] {
  return [...results].sort((first, second) => newestTimeFirst(first.created_at, second.created_at));
}

export function namedCommit(checks: readonly CheckStateReads[]): string | undefined {
  const named = checks.flatMap((check) =>
    standingResults(check).filter(
      (result) => result.commit_sha !== "" && speaksForTheCheckNow(result)
    )
  );
  return newestFirst(named)[0]?.commit_sha;
}

export function stateAtCommit(standing: CheckStanding, commit: string | undefined): CheckState {
  if (commit === undefined) return standing.state;
  if (standing.state !== "passed" && standing.state !== "failed") return standing.state;
  const at = standing.stands?.commit_sha ?? standing.report?.commit;
  return at === commit ? standing.state : "older";
}

export function statementState(
  checks: readonly { readonly atCommit?: CheckState }[]
): StatementState {
  if (checks.length === 0) return "unknown";
  if (checks.every((check) => check.atCommit === "passed")) return "met";
  if (checks.some((check) => check.atCommit === "failed")) return "not_met";
  return "unknown";
}

export function titleReading(title: string): DisplayTree {
  return {
    content: [{ content: [{ text: title, type: "text" }], type: "paragraph" }],
    type: "doc",
  };
}
