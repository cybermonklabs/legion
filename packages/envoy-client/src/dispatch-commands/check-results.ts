import type {
  BasisLearnedAt,
  CheckBasis,
  CheckBlock,
  CheckCI,
  CheckPassStands,
  CheckResult,
  IssueCheckResults,
  PassStandsSubject,
} from "@legion/contracts";
import {
  derivedResult,
  mergedPullRequestsWords,
  passFromWords,
  subjectPlace,
  subjectStateWords,
} from "@legion/contracts";
import {
  TEST_REPORT_HISTORY_WORDS,
  TEST_REPORT_MISSING_TESTS_WORDS,
  TEST_REPORT_NO_BINDINGS_WORDS,
  testReportObservationWords,
  testReportRunWords,
  testReportTestWords,
} from "@legion/contracts/check-results-words";
import { actorText } from "../actor-text";
import { ESCAPED, hex } from "../runner-log";
import { leftOutAt, orLeftOut } from "./as-of";
import { lengthOfFirst } from "./observed-text";

const BRIEF_READING_CHARACTERS = 200;

const NO_PULL_REQUEST_ON_BRANCHES =
  "no pull request of the issue is on a branch the check applies to";

function escapeLineText(text: string): string {
  return text
    .replace(ESCAPED, (character) => {
      if (character === "\n") return "\\n";
      const point = character.codePointAt(0) ?? 0;
      return point > 0xffff ? `\\u{${point.toString(16)}}` : `\\u${hex(point, 4)}`;
    })
    .replaceAll("##[", "##\\x5b");
}

const COMPARISON_REASONS: Readonly<
  Record<NonNullable<CheckBlock["compared_nothing"]>, (repo: string | undefined) => string>
> = {
  no_pull_request_or_branch: () => "the issue has no pull request and no branch to compare with",
  no_pull_request_on_branches: () => NO_PULL_REQUEST_ON_BRANCHES,
  repository_unreadable: (repo = "the repository") => `Dispatch cannot read ${repo}`,
  read_failed: (repo) =>
    repo === undefined
      ? "a read Dispatch made did not answer"
      : `a read Dispatch made of ${repo} did not answer`,
  not_merged: () => "Dispatch knows of no merge into a default branch",
};

function isComparisonReason(reason: string): reason is keyof typeof COMPARISON_REASONS {
  return Object.hasOwn(COMPARISON_REASONS, reason);
}

function reasonText(reason: string, repo?: string): string {
  if (isComparisonReason(reason)) return COMPARISON_REASONS[reason](repo);
  return repo === undefined ? reason : `${reason} (${repo})`;
}

function learnedText(learned: BasisLearnedAt): string {
  if (learned.kind === "read_at") return `Dispatch read it ${learned.at}`;
  return `GitHub updated it ${learned.at}`;
}

function pullRequestName(basis: CheckBasis, number: number): string {
  return basis.repo === undefined ? `pull request #${number}` : `${basis.repo}#${number}`;
}

function branchName(basis: CheckBasis): string {
  const branch = basis.branch ?? "unnamed";
  return basis.repo === undefined ? branch : `${branch} of ${basis.repo}`;
}

function basisText(basis: CheckBasis): string {
  const learned = basis.learned_at === undefined ? "" : ` (${learnedText(basis.learned_at)})`;
  if (basis.kind === "pull_request") {
    return `${basisPlace(basis)} at ${basis.commit ?? "an unnamed commit"}${learned}`;
  }
  if (basis.kind === "branch") {
    if (basis.merge_commit === undefined) return `branch ${branchName(basis)}${learned}`;
    const repository = basis.repo === undefined ? "" : `in ${basis.repo} `;
    return `${repository}branch ${basis.branch ?? "unnamed"}, merged at ${basis.merge_commit}${learned}`;
  }
  return `the commit you named, ${basis.commit ?? ""}${learned}`;
}

function basisPlace(basis: CheckBasis): string {
  if (basis.kind === "pull_request") {
    const head = basis.merged === true ? "the final head of" : "the head of";
    const merged = basis.merged === true ? "merged " : "";
    return basis.pull_request === undefined
      ? `${head} a ${merged}pull request`
      : `${head} ${merged}${pullRequestName(basis, basis.pull_request)}`;
  }
  if (basis.kind === "branch") return `on branch ${branchName(basis)}`;
  return "the commit you named";
}

function commitStandsText(stands: CheckResult["commit_stands"], asOf: string | undefined): string {
  if (stands === undefined) {
    return asOf === undefined
      ? "Where that commit stands is not known: this Dispatch server does not say"
      : `Where that commit stands is ${leftOutAt(asOf)}`;
  }
  if (stands.answer === "at_basis") {
    return stands.basis === undefined
      ? "That commit is one of the compared commits"
      : `That commit is ${basisPlace(stands.basis)}`;
  }
  if (stands.answer === "other_commit") {
    return stands.repo === undefined
      ? "That commit is none of the compared commits"
      : `That commit, of ${stands.repo}, is none of the compared commits`;
  }
  if (stands.reason === undefined) {
    return stands.repo === undefined
      ? "Where that commit stands is not known"
      : `Where that commit of ${stands.repo} stands is not known`;
  }
  return `Where that commit stands is not known: ${reasonText(stands.reason, stands.repo)}`;
}

function checkWordsText(check: CheckBlock, result: CheckResult, asOf: string | undefined): string {
  const version: number | undefined = check.version;
  const versions = `result version ${result.check_version}, check version ${orLeftOut(version, asOf)}`;
  if (result.check_words_moved === undefined) {
    return asOf === undefined
      ? `Whether the check's words moved is not known (${versions})`
      : `Whether the check's words moved is ${leftOutAt(asOf)} (${versions})`;
  }
  return result.check_words_moved
    ? `The check's words moved after this result (${versions})`
    : `The check's words did not move after this result (${versions})`;
}

function headsCounted(subjects: readonly PassStandsSubject[]): { yes: number; heads: number } {
  const heads = new Map<string, boolean>();
  subjects.forEach((subject, index) => {
    const { commit, repo } = subject.basis;
    const head = commit === undefined ? `subject ${index}` : `${repo ?? ""} ${commit}`;
    heads.set(head, (heads.get(head) ?? true) && subject.answer === "yes");
  });
  return { heads: heads.size, yes: [...heads.values()].filter((reads) => reads).length };
}

function comparedWithBranch(check: CheckBlock): boolean {
  return (
    (check.when === "after_merge" || check.when === "default_branch") &&
    !(check.compared_with ?? []).some((basis) => basis.kind === "named")
  );
}

function branchPassStandsText(
  check: CheckBlock,
  pass: CheckPassStands,
  yes: string,
  repository: string | undefined
): string | undefined {
  const results = check.results ?? [];
  const deciding = pass.results ?? [];
  const passed = results.find(
    (result) => result.verdict === "pass" && deciding.includes(result.id)
  );
  const failed = results.find(
    (result) => result.verdict === "fail" && deciding.includes(result.id)
  );
  const result = results.find((result) => deciding.includes(result.id));
  const repo = repository ?? check.compared_with?.[0]?.repo ?? "the repository";
  const deploy = pass.deploy;
  const program = deploy?.program ?? check.program ?? "the program";
  if (pass.answer === "yes" && passed !== undefined) {
    return `${yes}, as the newest result is pass ${passed.id} at ${pass.commit ?? passed.commit_sha}`;
  }
  switch (pass.reason) {
    case "fail":
      return failed === undefined
        ? undefined
        : `A pass stands: no, as the newest result is fail ${failed.id} at ${pass.commit ?? failed.commit_sha}`;
    case "no_result":
      return "A pass stands: no, as no result counts at a commit that holds the merge";
    case "pass_and_fail":
      return passed === undefined || failed === undefined
        ? undefined
        : `A pass stands: not known, as pass ${passed.id} and fail ${failed.id} both count at ${pass.commit ?? passed.commit_sha}. A retraction of the wrong one ends it`;
    case "not_placed":
      return result === undefined
        ? undefined
        : `A pass stands: not known, as Dispatch could not place ${result.verdict} ${result.id} at ${pass.commit ?? result.commit_sha}`;
    case "program_not_named":
      return `A pass stands: not known, as ${repo} runs more than one program and this check names none`;
    case "no_deploy":
      return `A pass stands: not known, as Dispatch holds no deploy of ${program} in ${repo}`;
    case "deploy_not_merged":
      return deploy === undefined
        ? undefined
        : `A pass stands: not known, as ${program} runs ${deploy.commit} since ${deploy.deployed_at}, which does not hold the merge`;
    case "no_result_from_deploy":
      return deploy === undefined
        ? undefined
        : `A pass stands: not known, as no result counts for ${program} at ${deploy.commit}, deployed ${deploy.deployed_at}`;
    default:
      return undefined;
  }
}

function passStandsText(check: CheckBlock, pass: CheckPassStands, repository?: string): string {
  if (
    check.when === "before_merge" &&
    pass.answer === "no" &&
    pass.reason === "no_pull_request_on_branches"
  ) {
    return `A pass stands: no, as ${NO_PULL_REQUEST_ON_BRANCHES}`;
  }
  const from = passFromWords(pass);
  const yes = `A pass stands: yes${from === "" ? "" : `, ${from}`}`;
  const subjects = pass.subjects ?? [];
  if (subjects.length > 0) {
    if (pass.answer === "yes") return yes;
    const counted = headsCounted(subjects);
    const read = `${counted.yes} of ${counted.heads} heads read yes`;
    if (pass.answer === "no") return `A pass stands: no, as ${read}`;
    if (pass.reason === "read_failed") {
      return `A pass stands: not known, as ${reasonText("read_failed")}, so a head may be missing; ${counted.yes} of the ${counted.heads} heads Dispatch knows read yes`;
    }
    if ((pass.reason ?? "") !== "") return `A pass stands: not known, as ${read}`;
  }
  if (comparedWithBranch(check)) {
    const branch = branchPassStandsText(check, pass, yes, repository);
    if (branch !== undefined) return branch;
  }
  const decidedID = pass.results?.[0];
  const decided = (check.results ?? []).find((result) => result.id === decidedID);
  if (decided !== undefined && pass.reason !== "pass_and_fail") {
    const named = `${decided.verdict} ${decided.id} at ${pass.commit ?? decided.commit_sha}`;
    if (pass.answer === "unknown") {
      return `A pass stands: not known, as Dispatch could not place ${named}`;
    }
    return `${pass.answer === "yes" ? yes : "A pass stands: no"}, as the newest result is ${named}`;
  }
  if (pass.answer === "yes") return yes;
  if (pass.answer === "no") return "A pass stands: no";
  switch (pass.reason) {
    case "pass_and_fail":
      return "A pass stands: not known, as a pass and a fail count at one commit";
    case "read_failed":
      return `A pass stands: not known, as ${reasonText("read_failed")}`;
    default:
      return "A pass stands: not known";
  }
}

function subjectLines(check: CheckBlock): string[] {
  const lines = (check.pass_stands?.subjects ?? []).flatMap((subject) => {
    const { basis } = subject;
    const learned = basis.learned_at === undefined ? "" : ` (${learnedText(basis.learned_at)})`;
    return [
      `  - ${subjectPlace(basis)} at ${basis.commit ?? "an unnamed commit"}${learned}: ${subjectStateWords(subject)}`,
      ...(subject.ci === undefined ? [] : [`    Pull request line: ${subject.ci.line}`]),
    ];
  });
  const merged = mergedPullRequestsWords(check);
  return merged === undefined ? lines : [...lines, `  ${merged}`];
}

function readingLine(result: CheckResult, brief: boolean, indent = "    "): string {
  const observed = result.observed;
  if (observed === "") return `${indent}The role recorded no reading.`;
  const cut = brief && result.commit_stands?.answer !== "at_basis";
  const end = cut ? lengthOfFirst(observed, BRIEF_READING_CHARACTERS) : undefined;
  if (end !== undefined) {
    return `${indent}Reading: ${observed.slice(0, end)}… (result ${result.id})`;
  }
  return `${indent}Reading: ${observed}`;
}

export function recorderPhrase(result: CheckResult): string {
  if (result.role !== "") return result.role;
  return result.session === ""
    ? `${actorText(result.actor)}, with no role of ${result.issue_key}`
    : `session ${result.session}, with no role of ${result.issue_key}`;
}

function resultLines(
  check: CheckBlock,
  result: CheckResult,
  brief: boolean,
  asOf: string | undefined
): string[] {
  const recorder = result.role === "" ? `${recorderPhrase(result)},` : recorderPhrase(result);
  const session = result.role !== "" && result.session ? ` by session ${result.session}` : "";
  const lines = [
    `  - ${result.verdict} by ${recorder} at ${result.commit_sha}. ${commitStandsText(result.commit_stands, asOf)}. ${checkWordsText(check, result, asOf)}. Recorded ${result.created_at}${session}. Result ${result.id}.`,
  ];
  const retracted = result.retracted;
  if (retracted !== undefined) {
    lines.push(
      `    Retracted by ${actorText(retracted.actor)} at ${retracted.created_at}. The reason: ${retracted.reason}`
    );
  }
  lines.push(readingLine(result, brief));
  const notCounted = result.not_counted ?? "";
  if (notCounted !== "") lines.push(`    It counts for nothing: ${notCounted}`);
  return lines;
}

function ciCheckLines(
  check: CheckBlock,
  ci: CheckCI,
  pass: CheckPassStands,
  brief: boolean,
  at: string | undefined
): string[] {
  const results = check.results ?? [];
  const subjects = pass.subjects ?? [];
  const derived =
    at === undefined
      ? derivedResult(ci, results)
      : ci.result === undefined
        ? undefined
        : results.find((result) => result.id === ci.result);
  const others = results.filter((result) => result !== derived);
  const recorded = others.flatMap((result) => resultLines(check, result, brief, undefined));
  const passStandsLine = `  ${passStandsText(check, pass)}.`;
  const perHead = subjects.some((subject) => subject.ci !== undefined);
  const pullRequestLine =
    perHead || ci.case === "no_head" ? [] : [`  Pull request line: ${ci.line}`];
  const heads = subjectLines(check);
  if (derived === undefined) {
    return [
      `${checkHeading(check)}: no result: ${ci.detail} ${check.text}`,
      passStandsLine,
      ...heads,
      ...pullRequestLine,
      ...recorded,
    ];
  }
  const stands = commitStandsText(derived.commit_stands, undefined);
  return [
    `${checkHeading(check)}: ${derived.verdict} at ${derived.commit_sha} by ${derived.role} (CI run ${ci.run}, ${ci.case}), ${stands.charAt(0).toLowerCase()}${stands.slice(1)}. ${check.text}`,
    passStandsLine,
    ...heads,
    ...pullRequestLine,
    readingLine(derived, brief, "  "),
    ...recorded,
  ];
}

function reportLines(report: CheckBlock["report"]): string[] {
  if (report === undefined) return [];
  const run = testReportRunWords(report);
  const lines = run === undefined ? [] : [`  ${run}`];
  if (run !== undefined && report.run_url) lines.push(`    Run URL: ${report.run_url}`);
  for (const test of report.tests) lines.push(`    ${testReportTestWords(test)}`);
  if (report.missing_tests?.length) {
    lines.push(`  ${TEST_REPORT_MISSING_TESTS_WORDS}: ${report.missing_tests.join(", ")}`);
  }
  if (report.reason !== "") lines.push(`  ${report.reason}`);
  if (report.history?.length) {
    lines.push(`  ${TEST_REPORT_HISTORY_WORDS}:`);
    for (const observation of report.history) {
      lines.push(`    ${testReportObservationWords(observation)}`);
      if (observation.tests.length === 0) lines.push(`      ${TEST_REPORT_NO_BINDINGS_WORDS}`);
      for (const test of observation.tests) lines.push(`      ${testReportTestWords(test)}`);
    }
  }
  return lines;
}

function checkHeading(check: CheckBlock): string {
  const branches = (check.branches ?? []).join(" ");
  return `- ${check.block_id} (${check.when}${branches === "" ? "" : `, branches ${branches}`})`;
}

function checkLines(
  check: CheckBlock,
  brief: boolean,
  asOf: string | undefined,
  at: string | undefined,
  repository?: string
): string[] {
  const pass = check.pass_stands;
  if (pass !== undefined && check.ci !== undefined) {
    return ciCheckLines(check, check.ci, pass, brief, at);
  }
  const bases = check.compared_with ?? [];
  const reason = check.compared_nothing;
  const open = (
    pass === undefined ? bases : (pass.subjects ?? []).map((subject) => subject.basis)
  ).filter((basis) => basis.kind === "pull_request" && basis.merged !== true).length;
  const compared =
    open > 0
      ? `Compared with the heads of ${open} open ${open === 1 ? "pull request" : "pull requests"}`
      : bases.length > 0
        ? `Compared with ${bases.map(basisText).join(", ")}`
        : asOf !== undefined && check.compared_with === undefined && reason === undefined
          ? `What it is compared with is ${leftOutAt(asOf)}`
          : reason === undefined
            ? "Compared with nothing, and this Dispatch server does not say why"
            : `Compared with nothing: ${reasonText(reason)}`;
  const passWords =
    pass !== undefined
      ? ` ${passStandsText(check, pass, repository)}.`
      : asOf !== undefined
        ? ` Whether a pass stands is ${leftOutAt(asOf)}.`
        : "";
  const results = check.results ?? [];
  const deploy = pass?.deploy;
  return [
    `${checkHeading(check)}. ${compared}.${passWords}`,
    ...(deploy === undefined
      ? []
      : [
          `  Program ${deploy.program} runs ${deploy.commit} since ${deploy.deployed_at}; a pass of this check must come from this deploy.`,
        ]),
    ...subjectLines(check),
    ...reportLines(check.report),
    `  The check's words: ${check.text}`,
    ...(results.length === 0
      ? check.report === undefined
        ? ["  No result is recorded for this check."]
        : []
      : results.flatMap((result) => resultLines(check, result, brief, asOf))),
  ];
}

export function formatCheckResults(
  results: IssueCheckResults,
  {
    brief = false,
    repositories,
    asOf,
    at,
  }: {
    brief?: boolean;
    repositories?: Readonly<Record<string, string>>;
    asOf?: string | undefined;
    at?: string | undefined;
  } = {}
): string {
  if (results.verification_artifact_id === "") {
    return formatNoVerificationDocument(results.issue);
  }
  const checks = results.checks ?? [];
  const issue = escapeLineText(results.issue);
  if (checks.length === 0) {
    return `${issue}'s Verification document holds no check blocks.`;
  }
  const blocks = checks.map((check) =>
    checkLines(check, brief, asOf, at, repositories?.[check.issue_key])
      .map(escapeLineText)
      .join("\n")
  );
  return [`Checks of ${issue}:`, ...blocks].join("\n\n");
}

function formatNoVerificationDocument(issue: string): string {
  return `${escapeLineText(issue)} has no Verification document, so it has no checks. Write one (verification.md) with a check block per thing that must be proved.`;
}
