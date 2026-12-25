import type {
  CheckBasis,
  CheckBlock,
  CheckCI,
  CheckPassStands,
  CheckResult,
  PassStandsSubject,
} from "./dispatch-api";

type TestReport = NonNullable<CheckBlock["report"]>;
type TestReportRun = Pick<TestReport, "run_id" | "run_attempt" | "run_kind">;
type TestReportObservation = NonNullable<TestReport["history"]>[number];

export const TEST_REPORT_HISTORY_WORDS = "CI test report history";
export const TEST_REPORT_MISSING_TESTS_WORDS = "Missing CI tests";
export const TEST_REPORT_NO_BINDINGS_WORDS = "No test in this report declares this check.";

const REPORT_RUN_KIND_WORDS: Readonly<Record<string, string>> = {
  group: "merge group",
  main: "main",
  pull_request: "pull request",
};

function reportRunWords(report: TestReportRun): string {
  const kind = REPORT_RUN_KIND_WORDS[report.run_kind] ?? report.run_kind;
  return `CI run ${report.run_id} attempt ${report.run_attempt} (${kind})`;
}

export function testReportRunWords(report: TestReport): string | undefined {
  return report.run_id === 0 ? undefined : reportRunWords(report);
}

export function testReportObservationWords(observation: TestReportObservation): string {
  const labels = [];
  if (observation.tests?.length) {
    labels.push(`tests: ${observation.state.replaceAll("_", " ")}`);
    if (observation.applicable === false) labels.push("not applicable");
  }
  if (observation.attempt_conflict) labels.push("conflicting payload");
  const details = labels.length === 0 ? "" : ` — ${labels.join("; ")}`;
  return `Report ${observation.report_id}: ${reportRunWords(observation)}${details}`;
}

export function testReportTestWords(test: NonNullable<TestReport["tests"]>[number]): string {
  return `${test.test_id}: ${test.outcome === "not_run" ? "not run" : test.outcome} (revision ${test.revision}, ${test.freshness})`;
}

export const CI_RESULT_ID_PREFIX = "ci-run:";

export function derivedResult(
  ci: CheckCI,
  results: readonly CheckResult[]
): CheckResult | undefined {
  if (ci.commit === undefined) {
    return results.find((result) => result.id.startsWith(CI_RESULT_ID_PREFIX));
  }
  return ci.result === undefined ? undefined : results.find((result) => result.id === ci.result);
}

export function subjectPlace(basis: CheckBasis): string {
  const number =
    basis.pull_request === undefined
      ? "a pull request"
      : `${basis.repo ?? ""}#${basis.pull_request}`;
  return basis.merged === true ? `${number} (merged)` : number;
}

export function passFromWords(pass: Pick<CheckPassStands, "no_role" | "roles">): string {
  const roles = pass.roles ?? [];
  const named = [
    ...(roles.length === 0 ? [] : [roles.join(", ")]),
    ...(pass.no_role === true ? ["a session with no role of the issue"] : []),
  ];
  return named.length === 0 ? "" : `from ${named.join(" and from ")}`;
}

export function subjectStateWords(subject: PassStandsSubject): string {
  const ids = subject.results ?? [];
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
