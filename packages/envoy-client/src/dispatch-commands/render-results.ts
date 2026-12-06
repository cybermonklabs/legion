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
import { actorText } from "../actor-text";
import { ESCAPED, hex } from "../runner-log";
import { leftOutAt, orLeftOut } from "./as-of";
import { lengthOfFirst } from "./observed-text";

/** How many characters of a reading `--brief` keeps. R2 of the spec sets the number: a reader
 *  who wants the gate alone on an issue holding hundreds of results reads this much of a reading
 *  that stands at none of the compared commits, and the whole of every other one. */
const BRIEF_READING_CHARACTERS = 200;

const NO_PULL_REQUEST_ON_BRANCHES = "no pull request matches the check's branches";

/** Escapes, in one printed line, each character `printable` escapes (`ESCAPED`: the control,
 *  format and separator characters and each lone surrogate): `\n` as `\n`, a point of the basic
 *  plane as `\uXXXX` and one past it as `\u{X…}`. `formatCheckResults` runs it over each line it
 *  assembles and the issue key it names, and `formatNoVerificationDocument` over the issue key it
 *  names, so no stored field starts a line, emits terminal escapes, reorders how its line shows,
 *  or holds a control, format or separator character a reader cannot see. */
function escapeLineText(text: string): string {
  return text.replace(ESCAPED, (character) => {
    if (character === "\n") return "\\n";
    const point = character.codePointAt(0) ?? 0;
    return point > 0xffff ? `\\u{${point.toString(16)}}` : `\\u${hex(point, 4)}`;
  });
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
    const pullRequest =
      basis.pull_request === undefined
        ? "pull request "
        : `${pullRequestName(basis, basis.pull_request)} `;
    return `the head of ${pullRequest}at ${basis.commit ?? "an unnamed commit"}${learned}`;
  }
  if (basis.kind === "branch") {
    if (basis.merge_commit === undefined) return `branch ${branchName(basis)}${learned}`;
    const repository = basis.repo === undefined ? "" : `in ${basis.repo} `;
    const merged = `, merged at ${basis.merge_commit}`;
    return `${repository}branch ${basis.branch ?? "unnamed"}${merged}${learned}`;
  }
  return `the commit you named, ${basis.commit ?? ""}${learned}`;
}

/** Where a result's commit stands, as the basis it matched names that place. The head line has
 *  already printed each basis whole, so this names it short. */
function basisPlace(basis: CheckBasis): string {
  if (basis.kind === "pull_request") {
    return basis.pull_request === undefined
      ? "the head of a pull request"
      : `the head of ${pullRequestName(basis, basis.pull_request)}`;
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

/** Whom a pass that stands came from, as `A pass stands: yes` names them: each role, then a
 *  session with no role of the issue where the server says the pass of one stands (`no_role`).
 *  The server never names that session among the roles. Empty where it names neither. */
function passFromText(pass: CheckPassStands): string {
  const roles = pass.roles ?? [];
  const from = [
    ...(roles.length === 0 ? [] : [roles.join(", ")]),
    ...(pass.no_role === true ? ["a session with no role of the issue"] : []),
  ];
  return from.length === 0 ? "" : `, from ${from.join(" and from ")}`;
}

/** Head checks and CI keep their wording; branch checks name the fact that decides them. At a cut
 *  (`asOf`) whether a pass stands is left out: it is read from GitHub and the deploys now. */
function passStandsText(
  pass: CheckPassStands | undefined,
  {
    asOf,
    check,
    repository,
  }: { asOf?: string | undefined; check?: CheckBlock; repository?: string | undefined } = {}
): string {
  if (pass === undefined) {
    return asOf === undefined
      ? "Whether a pass stands is not known: this Dispatch server does not say"
      : `Whether a pass stands is ${leftOutAt(asOf)}`;
  }
  if (check?.when === "before_merge" && pass.answer === "no") {
    if (pass.reason === "not_yet_due") return "A pass stands: no, as the check is not yet due";
    if (pass.reason === "no_pull_request_on_branches")
      return `A pass stands: no, as ${NO_PULL_REQUEST_ON_BRANCHES}`;
  }
  const branch =
    check !== undefined &&
    (check.when === "after_merge" || check.when === "default_branch") &&
    !(check.compared_with ?? []).some((basis) => basis.kind === "named");
  if (branch && check !== undefined) {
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
    if (pass.answer === "yes" && passed !== undefined)
      return `A pass stands: yes${passFromText(pass)}, as the newest result is pass ${passed.id} at ${pass.commit ?? passed.commit_sha}`;
    switch (pass.reason) {
      case "fail":
        if (failed !== undefined)
          return `A pass stands: no, as the newest result is fail ${failed.id} at ${pass.commit ?? failed.commit_sha}`;
        break;
      case "no_result":
        return "A pass stands: no, as no result counts at a commit that holds the merge";
      case "pass_and_fail":
        if (passed !== undefined && failed !== undefined)
          return `A pass stands: not known, as pass ${passed.id} and fail ${failed.id} both count at ${pass.commit ?? passed.commit_sha}. A retraction of the wrong one ends it`;
        break;
      case "not_placed":
        if (result !== undefined)
          return `A pass stands: not known, as Dispatch could not place ${result.verdict} ${result.id} at ${pass.commit ?? result.commit_sha}`;
        break;
      case "read_failed":
        return "A pass stands: not known, as a read Dispatch made did not answer";
      case "program_not_named":
        return `A pass stands: not known, as ${repo} runs more than one program and this check names none`;
      case "no_deploy":
        return `A pass stands: not known, as Dispatch holds no deploy of ${program} in ${repo}`;
      case "deploy_not_merged":
        if (deploy !== undefined)
          return `A pass stands: not known, as ${program} runs ${deploy.commit} since ${deploy.deployed_at}, which does not hold the merge`;
        break;
      case "no_result_from_deploy":
        if (deploy !== undefined)
          return `A pass stands: not known, as no result counts for ${program} at ${deploy.commit}, deployed ${deploy.deployed_at}`;
        break;
    }
  }
  if (pass.answer === "yes") return `A pass stands: yes${passFromText(pass)}`;
  if (pass.answer === "no") return "A pass stands: no";
  return "A pass stands: not known";
}

/** The reading one role recorded, under the line of its result at `indent`. `brief` cuts a reading
 *  whose result stands at none of the compared commits, and leaves every other reading whole: the
 *  reading is the record, and a reader who asked for the gate alone still reads the whole of what
 *  stands. */
function readingLines(result: CheckResult, brief: boolean, indent = "    "): string[] {
  const observed = result.observed;
  if (observed === "") return [`${indent}The role recorded no reading.`];
  const cut = brief && result.commit_stands?.answer !== "at_basis";
  const end = cut ? lengthOfFirst(observed, BRIEF_READING_CHARACTERS) : undefined;
  if (end !== undefined) {
    return [`${indent}Reading: ${observed.slice(0, end)}… (result ${result.id})`];
  }
  return [`${indent}Reading: ${observed}`];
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

/** One result, in the order the API served it: the verdict, who recorded it, the whole commit,
 *  R4's two facts, the time, the id, the retraction that stands against it, and the reading. */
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
  if (result.not_counted !== undefined && result.not_counted !== "")
    lines.push(`    It counts for nothing: ${result.not_counted}.`);
  return [...lines, ...readingLines(result, brief)];
}

/** A head a check CI proves was read at, as GitHub names its pull request (`owner/repo#8`) where
 *  Dispatch names the repository of the read, and as a result's line names the place otherwise. */
function headName(subject: PassStandsSubject): string {
  const { basis, ci } = subject;
  if (basis.kind !== "pull_request" || basis.pull_request === undefined) return basisPlace(basis);
  return ci?.repo === undefined
    ? pullRequestName(basis, basis.pull_request)
    : `${ci.repo}#${basis.pull_request}`;
}

/** One compared head of a check CI proves, as its run's case there, its own commit and its pull
 *  request (`absent at <sha> (owner/repo#8)`). A head that holds a pass and a fail is named by
 *  that reason, since its run's case is the one result of the two that the run derived. */
function headOutcome(subject: PassStandsSubject): string {
  const outcome =
    subject.reason === "pass_and_fail"
      ? subject.reason
      : (subject.ci?.case ?? subject.reason ?? "no result");
  const commit = subject.ci?.commit ?? subject.basis.commit ?? "an unnamed commit";
  return `${outcome} at ${commit} (${headName(subject)})`;
}

/** Why a pass of a check CI proves does not stand, from the state of each compared head
 *  (headOutcome): the heads that read no hold no pass, and the heads that read unknown are not
 *  known, each group in words of its own, joined by `and`. It is "" where a pass stands or a
 *  server sends no `subjects`. ciCheckLines appends it to passStandsText's answer, which, read
 *  with no check, names no reason of its own, so the line holds one `as`. */
function headsWithoutPassText(pass: CheckPassStands | undefined): string {
  if (pass === undefined || pass.answer === "yes") return "";
  const subjects = pass.subjects ?? [];
  const no = subjects.filter((subject) => subject.answer === "no").map(headOutcome);
  const unknown = subjects.filter((subject) => subject.answer === "unknown").map(headOutcome);
  const clauses = [
    ...(no.length === 0
      ? []
      : [`${no.length === 1 ? "this head has" : "these heads have"} no pass: ${no.join(", ")}`]),
    ...(unknown.length === 0
      ? []
      : [
          `${unknown.length === 1 ? "this head is" : "these heads are"} not known: ${unknown.join(", ")}`,
        ]),
  ];
  return clauses.length === 0 ? "" : `, as ${clauses.join(", and ")}`;
}

/** The case of the run that derived `result`, read at the result's own head. `ci` is the read at
 *  the newest head alone, and pass_stands carries the read at each head, each naming the result it
 *  derived. A server that names no commit in `ci` read one head, so its case is the result's. */
function derivedCase(check: CheckBlock, ci: CheckCI, result: CheckResult): string | undefined {
  const reads = [ci, ...(check.pass_stands?.subjects ?? []).map((subject) => subject.ci)];
  const own = reads.find((read) => read?.result === result.id);
  if (own !== undefined) return own.case;
  return ci.commit === undefined || ci.commit === result.commit_sha ? ci.case : undefined;
}

/** A check CI proves, which Dispatch marks with `ci`: no role records its result, so the check and
 *  its one result read as one line. A derived result names its verdict, its commit, the producer
 *  `ci`, the run and its conclusion at that commit, and where that commit stands, as a recorded
 *  result's line says it; a check the run did not decide says why, in the sentence Dispatch wrote.
 *  The check's words end the line. Whether a pass stands follows, from the same `pass_stands` and
 *  in the same words as a recorded check's head line, so the gate reads both kinds alike, and
 *  where it does not stand it names each head that keeps it from standing (headsWithoutPassText):
 *  without a named commit, `ci` is the first selected head's read alone, so a check read at two
 *  heads can pass at one and not the other. In a read at a commit (`at`), the line is the result
 *  that `ci` derived there (`ci.result`), or that read's reason for none. A result derived at
 *  another head is never the line's answer at that commit. The pull-request body line follows,
 *  and then the run's conclusion, output and URL. */
function ciCheckLines(
  check: CheckBlock,
  ci: CheckCI,
  brief: boolean,
  at: string | undefined
): string[] {
  const head = checkHeading(check);
  const headsWithoutPass = headsWithoutPassText(check.pass_stands);
  const pass = passStandsText(check.pass_stands, headsWithoutPass === "" ? { check } : {});
  const passStandsLine = `  ${pass}${headsWithoutPass}.`;
  const pullRequestLine = `  Pull request line: ${ci.line}`;
  const derived =
    at === undefined
      ? check.results?.[0]
      : ci.result === undefined
        ? undefined
        : check.results?.find((result) => result.id === ci.result);
  if (derived === undefined) {
    return [`${head}: no result: ${ci.detail} ${check.text}`, passStandsLine, pullRequestLine];
  }
  const stands = commitStandsText(derived.commit_stands, undefined);
  const outcome = derivedCase(check, ci, derived);
  const runText = outcome === undefined ? `CI run ${ci.run}` : `CI run ${ci.run}, ${outcome}`;
  return [
    `${head}: ${derived.verdict} at ${derived.commit_sha} by ${derived.role} (${runText}), ${stands.charAt(0).toLowerCase()}${stands.slice(1)}. ${check.text}`,
    passStandsLine,
    pullRequestLine,
    ...readingLines(derived, brief, "  "),
  ];
}

/** What a check's head line says it compared its results with: each basis, or why it compared
 *  them with nothing. At a cut (`asOf`) both are left out: they are read from GitHub now. */
function comparedText(check: CheckBlock, asOf: string | undefined): string {
  const bases = check.compared_with ?? [];
  if (bases.length > 0) return `Compared with ${bases.map(basisText).join(", ")}`;
  const reason = check.compared_nothing;
  if (asOf !== undefined && check.compared_with === undefined && reason === undefined) {
    return `What it is compared with is ${leftOutAt(asOf)}`;
  }
  if (reason === undefined)
    return "Compared with nothing, and this Dispatch server does not say why";
  return `Compared with nothing: ${reasonText(reason)}`;
}

function checkHeading(check: CheckBlock): string {
  const branches = (check.branches ?? []).join(" ");
  return `- ${check.block_id} (${check.when}${branches === "" ? "" : `, branches ${branches}`})`;
}

/** One check: a head line naming what it compared with and whether a pass of it stands, the
 *  check's own words once, then every result recorded against it. A read at a cut (`asOf`)
 *  reads nothing from GitHub, so a check CI proves reads as any other, its derived result left
 *  out. `at` is the commit a read at a commit names (`--at`). */
function checkLines(
  check: CheckBlock,
  brief: boolean,
  asOf: string | undefined,
  at: string | undefined,
  repository?: string
): string[] {
  if (check.ci !== undefined) return ciCheckLines(check, check.ci, brief, at);
  const compared = comparedText(check, asOf);
  const results = check.results ?? [];
  return [
    `${checkHeading(check)}. ${compared}. ${passStandsText(check.pass_stands, { asOf, check, repository })}.`,
    ...(check.pass_stands?.deploy === undefined
      ? []
      : [
          `  Program ${check.pass_stands.deploy.program} runs ${check.pass_stands.deploy.commit} since ${check.pass_stands.deploy.deployed_at}; a pass of this check must come from this deploy.`,
        ]),
    `  The check's words: ${check.text}`,
    ...(results.length === 0
      ? ["  No result is recorded for this check."]
      : results.flatMap((result) => resultLines(check, result, brief, asOf))),
  ];
}

/** What `dispatch results` prints: each check of the issue's Verification document, what Dispatch
 *  compared its results with, whether a pass of it stands, its own words once, and every result
 *  recorded against it in the order the API serves them. A check CI proves prints its derived
 *  result, or why it has none, as one line, then whether a pass of it stands (`ciCheckLines`). A
 *  check with no result says so, and an issue with no Verification document says that instead of
 *  printing an empty list: Dispatch answers `verification_artifact_id` "" for such an issue, never
 *  null, so that is what is compared. At a cut (`asOf`) what GitHub and the deploys say now is
 *  left out. `at` is the commit the read named (`--at`), at which a check CI proves is read. */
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
