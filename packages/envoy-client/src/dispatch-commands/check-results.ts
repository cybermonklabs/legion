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

// check-results.ts is what `dispatch results --issue` prints: each check of an issue's
// Verification document, what Dispatch compared its results with, whether a pass of it stands,
// and every result recorded against it (formatCheckResults).

/** How many characters of a reading `--brief` keeps. R2 of the spec sets the number: a reader
 *  who wants the gate alone on an issue holding hundreds of results reads this much of a reading
 *  that stands at none of the compared commits, and the whole of every other one. */
const BRIEF_READING_CHARACTERS = 200;

const NO_PULL_REQUEST_ON_BRANCHES = "no pull request matches the check's branches";

/** Escapes, in one printed line, each character `printable` escapes (`ESCAPED`: the control,
 *  format and separator characters and each lone surrogate): `\n` as `\n`, a point of the basic
 *  plane as `\uXXXX` and one past it as `\u{X…}`; and, as `printable` does, the `[` of every `##[`
 *  as `\x5b`. `formatCheckResults` runs it over each line it assembles and the issue key it names,
 *  and `formatNoVerificationDocument` over the issue key it names, so no stored field starts a
 *  line, emits terminal escapes, reorders how its line shows, holds a control, format or
 *  separator character a reader cannot see, or names a runner's workflow command. */
function escapeLineText(text: string): string {
  return text
    .replace(ESCAPED, (character) => {
      if (character === "\n") return "\\n";
      const point = character.codePointAt(0) ?? 0;
      return point > 0xffff ? `\\u{${point.toString(16)}}` : `\\u${hex(point, 4)}`;
    })
    .replaceAll("##[", "##\\x5b");
}

/** The reasons a check compared its results with nothing or a result's commit cannot be placed,
 *  in words a reader acts on. The check's set types this map and answers both. Each takes the
 *  repository the answer is about where the server names one (`repo`): a result whose commit is
 *  taken to be of a repository the issue links a pull request in is decided by that repository,
 *  and "the repository" would read as the issue's own. Keyed by `compared_nothing`'s reasons, so a
 *  reason the contract adds to that union is a type error until it has words here; one it adds to
 *  the result's `commit_stands.reason` alone is not, and `reasonText` prints it by its code, as it
 *  prints any reason this build has no words for. */
const COMPARISON_REASONS: Readonly<
  Record<NonNullable<CheckBlock["compared_nothing"]>, (repo: string | undefined) => string>
> = {
  no_pull_request_or_branch: () => "the issue has no pull request and no branch to compare with",
  no_pull_request_on_branches: () => NO_PULL_REQUEST_ON_BRANCHES,
  not_yet_due: () =>
    "the check names no branch and a part of the issue is open, so it is not yet due",
  repository_unreadable: (repo = "the repository") => `Dispatch cannot read ${repo}`,
  read_failed: (repo) =>
    repo === undefined
      ? "a read Dispatch made did not answer"
      : `a read Dispatch made of ${repo} did not answer`,
  not_merged: () => "the work has no merge that Dispatch knows",
};

/** Whether a reason the server sent is one this build words. The server gives the reasons its
 *  own build knows, so a later server can send one this build has no words for. */
function isComparisonReason(reason: string): reason is keyof typeof COMPARISON_REASONS {
  return Object.hasOwn(COMPARISON_REASONS, reason);
}

/** `reason` in words, naming `repo` where the server names the repository the answer is about.
 *  A reason this build has no words for is printed as the server gave it, with that repository
 *  beside it in parentheses, so the answer still says which repository it is about. */
function reasonText(reason: string, repo?: string): string {
  if (isComparisonReason(reason)) return COMPARISON_REASONS[reason](repo);
  return repo === undefined ? reason : `${reason} (${repo})`;
}

/** When Dispatch learned a pull request's head, and which time that is: `read_at` is Dispatch's
 *  own read of the pull request, `updated_at` is GitHub's update time as a webhook carried it. */
function learnedText(learned: BasisLearnedAt): string {
  if (learned.kind === "read_at") return `Dispatch read it ${learned.at}`;
  return `GitHub updated it ${learned.at}`;
}

/** A pull request as a reader tells it apart: `owner/repo#7`, GitHub's own name for it, for one
 *  of a repository the issue links a pull request in and does not resolve to, which the server
 *  names in `repo`, and `pull request #7` for one of the issue's own repository. */
function pullRequestName(basis: CheckBasis, number: number): string {
  return basis.repo === undefined ? `pull request #${number}` : `${basis.repo}#${number}`;
}

/** A branch as a reader tells it apart: `main of owner/repo` for a branch of a linked repository,
 *  and `main` for one of the issue's own repository. */
function branchName(basis: CheckBasis): string {
  const branch = basis.branch ?? "unnamed";
  return basis.repo === undefined ? branch : `${branch} of ${basis.repo}`;
}

/** One thing a check compared its results with, as the head line names it. */
function basisText(basis: CheckBasis): string {
  const learned = basis.learned_at === undefined ? "" : ` (${learnedText(basis.learned_at)})`;
  if (basis.kind === "pull_request") {
    return `${basisPlace(basis)} at ${basis.commit ?? "an unnamed commit"}${learned}`;
  }
  if (basis.kind === "branch") {
    // A branch an after_merge check reads at its work's merge names that merge, and the repository
    // it was read in where the server names one.
    if (basis.merge_commit === undefined) return `branch ${branchName(basis)}${learned}`;
    const repository = basis.repo === undefined ? "" : `in ${basis.repo} `;
    return `${repository}branch ${basis.branch ?? "unnamed"}, merged at ${basis.merge_commit}${learned}`;
  }
  return `the commit you named, ${basis.commit ?? ""}${learned}`;
}

/** Where a result's commit stands, as the basis it matched names that place. The head line has
 *  already printed each basis whole, so this names it short. A merged pull request's head is named
 *  as its final head. */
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

/** The first of R4's two facts: where one result's commit stands against what its check compared
 *  with. A Dispatch server that does not answer it says so rather than reading as another
 *  commit. An answer a linked repository decided names it (`repo`). At a cut (`asOf`) it is left
 *  out: it is read from GitHub now. */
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
  // The reason is the server's to give and may be absent, so the answer stands on its own
  // where there is none.
  if (stands.reason === undefined) {
    return stands.repo === undefined
      ? "Where that commit stands is not known"
      : `Where that commit of ${stands.repo} stands is not known`;
  }
  return `Where that commit stands is not known: ${reasonText(stands.reason, stands.repo)}`;
}

/** R4's other fact: whether the check's words moved after the result was recorded. Both versions
 *  are named either way, because they are the handles a reader reads the two wordings with. At
 *  every cut (`asOf`) the server leaves out the fact, the check's version and its digest. */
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

/** How many heads the subjects of a check name, and how many of them read yes. A head is a
 *  commit of one repository, and its state belongs to that commit, so pull requests whose heads
 *  are one commit are one head however many of them there are, and one commit in two repositories
 *  is two heads: the basis names its repository where it is another than the issue's. A head reads
 *  yes where each subject at it does. A subject that names no commit is a head of its own, since
 *  nothing else can be said to be at it. */
function headsCounted(subjects: readonly PassStandsSubject[]): { yes: number; heads: number } {
  const heads = new Map<string, boolean>();
  subjects.forEach((subject, index) => {
    const { commit, repo } = subject.basis;
    const head = commit === undefined ? `subject ${index}` : `${repo ?? ""} ${commit}`;
    heads.set(head, (heads.get(head) ?? true) && subject.answer === "yes");
  });
  return { heads: heads.size, yes: [...heads.values()].filter((reads) => reads).length };
}

/** Whether `check` is compared with a branch: an after_merge or default_branch check read with no
 *  commit named (`at`), whose answer names the fact that decides it (`branchPassStandsText`). */
function comparedWithBranch(check: CheckBlock): boolean {
  return (
    (check.when === "after_merge" || check.when === "default_branch") &&
    !(check.compared_with ?? []).some((basis) => basis.kind === "named")
  );
}

/** Whether a pass stands for a check compared with a branch, by the reason Dispatch gives: the
 *  newest result that counts at a commit holding the work's merge decides, and the words name it
 *  and its commit, or the pass and the fail that both count there, the result Dispatch could not
 *  place, or, for a check of a running program, the deploy it reads. A failed read names no
 *  result, and `passStandsText` words it as it words any check's. `repository` is the check
 *  owner's repository, which a basis omits. Undefined where the answer gives no reason this build
 *  words, or names no result the reason needs, so `passStandsText` words it as it words any other
 *  check. */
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

/** Whether a pass of one check stands, and from which roles. A check with subjects, the heads a
 *  pass must stand at, says how many of the heads read yes (`headsCounted`) where the answer is
 *  no, or not known for a reason the server names; each subject's own line follows
 *  (`subjectLines`). Not known for `read_failed` there is a discovery of the check's heads that
 *  did not answer, which may have missed a head, so the words name that cause first and count the
 *  heads Dispatch knows. An unknown the server gives no reason for, such as a pass held up only by
 *  a commit Dispatch could not place, is no matter of how many heads read yes, so it keeps the
 *  words any check's unknown gets. A check compared with a branch names the fact that decides it
 *  (`branchPassStandsText`). Any other answer that names the result that decided it, such as a
 *  branch check read at a commit you named, names that result, or the one Dispatch could not
 *  place, at its commit. A check whose answer names no `pass_stands` gets no such words at all
 *  (`checkLines`). */
function passStandsText(check: CheckBlock, pass: CheckPassStands, repository?: string): string {
  if (check.when === "before_merge" && pass.answer === "no") {
    if (pass.reason === "not_yet_due") return "A pass stands: no, as the check is not yet due";
    if (pass.reason === "no_pull_request_on_branches")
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
      // Every read_failed answer with no line for each head: a check compared with a branch, a
      // read that names a commit, a `before_merge` check whose merged pull requests Dispatch
      // cannot order. For a check CI proves its own `ci` is the read that did not answer, and its
      // head line names that read and why; a check with no `ci` names no read here.
      return `A pass stands: not known, as ${reasonText("read_failed")}`;
    default:
      return "A pass stands: not known";
  }
}

/** Under a check's head line: the line of each head a pass of the check must stand at,
 *  `  - <place> at <commit> (<when Dispatch learned it>): <state>` in the words the Verification
 *  tab shows too (`subjectStateWords`), the time as the head line names a basis's
 *  (`learnedText`), each followed, on a check CI proves, by the pull request line of that
 *  head; then, where an open pull request's head is one, the line that counts the merged pull
 *  requests the check compared with, which decide nothing while one is open and get no line of
 *  their own. */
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

/** The line of the reading one role recorded, under the line of its result at `indent`. The
 *  reading is one line however many it holds: its line breaks are written as `\n`, as every string
 *  of the answer is (`formatCheckResults`), so no line of a reading, such as a test's output,
 *  reads as a line of this command's own. `brief` cuts a reading whose result stands at none of
 *  the compared commits, and leaves every other reading whole: the reading is the record, and a
 *  reader who asked for the gate alone still reads the whole of what stands. */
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

/** Who recorded a result, with no punctuation of its own: the role its session holds on the issue
 *  it was recorded on, or, where the result stores no role, that session or person and that it
 *  was recorded with no role of the issue. "With no role" is true whether the session holds no
 *  role there or its credential did not prove it on a project that records proven sessions, and
 *  for a person. `dispatch results` and the answer of `dispatch result` both name the recorder
 *  with it, each with its own punctuation. */
export function recorderPhrase(result: CheckResult): string {
  if (result.role !== "") return result.role;
  return result.session === ""
    ? `${actorText(result.actor)}, with no role of ${result.issue_key}`
    : `session ${result.session}, with no role of ${result.issue_key}`;
}

/** One result, in the order the API served it: the verdict, who recorded it (`recorderPhrase`),
 *  the whole commit, R4's two facts, the time, the id, the retraction that stands against it, and
 *  the reading; then, for a result that counts for nothing, the reason Dispatch served in
 *  `not_counted`. At a cut (`asOf`) R4's two facts are left out. */
function resultLines(
  check: CheckBlock,
  result: CheckResult,
  brief: boolean,
  asOf: string | undefined
): string[] {
  // A recorder phrase that names an issue is closed by a comma, so the commit after it reads apart
  // from the issue.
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

/** A check CI proves, which Dispatch marks with `ci`: no role records its result. The result
 *  derived from the read `ci` names (`derivedResult`) reads as one line with the check: its
 *  verdict, its commit, the producer `ci`, the run and the conclusion that decided it, and where
 *  that commit stands, as a recorded result's line says it; a check the run did not decide says
 *  why, in the sentence Dispatch wrote. The check's words end the line. Whether a pass stands
 *  follows, from the same `pass_stands` and in the same words as a recorded check's head line, so
 *  the gate reads both kinds alike, then the line of each head (`subjectLines`), each with the
 *  pull request line Dispatch wrote for that head. A server that names no read at each head
 *  gets the one pull request line of `ci` under the pass line instead, but for an issue with no
 *  pull request head (`no_head`), which has no pull request. Then the run's reading: its conclusion,
 *  output and URL. The results derived at the other heads follow, in the order the API serves
 *  them, as a recorded result prints (`resultLines`). In a read at a commit (`at`), `ci` is the
 *  read at that commit, and the line is the result that read derived (`ci.result`), or that
 *  read's reason for none: a result derived at another head is never the line's answer at that
 *  commit. */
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

/** One check: a head line naming what it compared with and whether a pass of it stands, the line
 *  of the deploy a check of a running program reads, which a pass must come from, the line of each
 *  head a pass must stand at (`subjectLines`), the check's own words once, then every result
 *  recorded against it. Where an open pull request's head is a subject, the head line counts the
 *  open pull requests in place of naming each basis, since each head has its own line and the
 *  merged ones have a line of count. `repository` is the check owner's repository, which the
 *  answer about a branch check's program names (`branchPassStandsText`).
 *
 *  An answer that names no `pass_stands` says nothing of whether a pass stands, and this prints
 *  nothing of it either: no state on the head line, no line for each head, and no line of a CI
 *  read, which the server leaves out with it. The head line ends at what the check compared with,
 *  counting the open pull requests among its bases, and the words and every result follow, so a
 *  reader judges the results themselves. A server that predates the answer answers so. A read at
 *  a cut (`asOf`) reads nothing from GitHub, so it leaves out what each check is compared with and
 *  whether a pass of it stands, and the head line says both are left out; a check CI proves reads
 *  as any other, its derived result left out. `at` is the commit a read at a commit names
 *  (`--at`). */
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

/** What `dispatch results` prints: each check of the issue's Verification document, what Dispatch
 *  compared its results with, whether a pass of it stands, its own words once, and every result
 *  recorded against it in the order the API serves them. A check CI proves prints its derived
 *  result, or why it has none, as one line, then whether a pass of it stands, then the line of
 *  each head and the results derived at the other heads (`ciCheckLines`). A check with no result
 *  says so, and an issue with no Verification document says that instead of printing an empty
 *  list: Dispatch answers `verification_artifact_id` "" for such an issue, never null, so that is
 *  what is compared.
 *  `repositories` names each check owner's repository, by issue key, where a check's answer names
 *  it and its bases do not (`resultsCommand`, result-commands.ts). At a cut (`asOf`) what GitHub
 *  and the deploys say now is left out. `at` is the commit the read named (`--at`), at which a
 *  check CI proves is read.
 *
 *  Every string of the answer is text this command did not write: a CI run's output, a role's
 *  reading, a check's words, a reason. Each line this prints is escaped whole (`escapeLineText`),
 *  so such text prints inside a line of this command's own, its line breaks as `\n`, and no line
 *  it prints holds a "##[": no text from outside starts a line, and none reads as a line this
 *  command wrote, such as a check's head line or its `A pass stands:` line. */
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

/** What `dispatch results` prints for an issue with no Verification document: that it has no
 *  checks, and the document that would hold them. */
function formatNoVerificationDocument(issue: string): string {
  return `${escapeLineText(issue)} has no Verification document, so it has no checks. Write one (verification.md) with a check block per thing that must be proved.`;
}
