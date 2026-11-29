// What `dispatch results` prints of an issue's checks and their results (formatCheckResults), and
// the time format the attribution counts share (minuteUTC). The commands that fetch them are in
// issues.ts and session.ts; this module only renders what the server answered.
import type {
  BasisLearnedAt,
  CheckBasis,
  CheckBlock,
  CheckCI,
  CheckPassStands,
  CheckResult,
  HeadNotRead,
  IssueCheckResults,
  PassStandsSubject,
} from "@legion/contracts";
import { newestResultsText } from "@legion/contracts";
import { actorText } from "../actor-text";
import { leftOutAt, orLeftOut } from "./as-of";

/** How many characters of a reading `--brief` keeps. R2 of the spec sets the number: a reader
 *  who wants the gate alone on an issue holding hundreds of results reads this much of a reading
 *  that stands at none of the compared commits, and the whole of every other one. */
const BRIEF_READING_CHARACTERS = 200;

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
  repository_unreadable: (repo = "the repository") => `Dispatch cannot read ${repo}`,
  read_failed: (repo) =>
    repo === undefined
      ? "a read Dispatch made did not answer"
      : `a read Dispatch made of ${repo} did not answer`,
  head_not_read: () => "Dispatch has not read the head of a pull request of this issue yet",
  issue_not_known: () =>
    "Dispatch does not know yet whether a pull request it read is this issue's",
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

/** Why GitHub refuses the read that is owed for a head, by the word the server gives. */
const REFUSAL_WORDS: Readonly<Record<NonNullable<HeadNotRead["refused_as"]>, string>> = {
  app_not_installed: "the GitHub App is not installed on the repository",
  repository_unreadable: "the GitHub App cannot read the repository",
  pull_request_not_found: "GitHub has no such pull request",
};

/** A time the server gives (RFC 3339), in UTC to the minute: `2026-11-17 08:09 UTC`. The minute
 *  is cut, not rounded. A value that is not a time prints as the server gave it. */
export function minuteUTC(at: string): string {
  const time = Date.parse(at);
  if (Number.isNaN(time)) return at;
  const iso = new Date(time).toISOString();
  return `${iso.slice(0, 10)} ${iso.slice(11, 16)} UTC`;
}

/** The line of one head that Dispatch has not read, and the line of GitHub's refusal of its read
 *  directly after it, where GitHub refuses that read. */
function headNotReadLines(head: HeadNotRead): string[] {
  const line = `  Not read yet: the head of pull request #${head.number}.`;
  if (head.refused_as === undefined) return [line];
  const since = head.refused_since === undefined ? "" : `, since ${minuteUTC(head.refused_since)}`;
  return [
    line,
    `  Not read: GitHub refuses the read of pull request #${head.number} (${REFUSAL_WORDS[head.refused_as]})${since}.`,
  ];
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
    const merged = basis.merge_commit === undefined ? "" : `, merged at ${basis.merge_commit}`;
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

/** R5 for one check: Dispatch's answer to whether a pass of it stands. A check compared with a
 *  branch (after_merge, default_branch) names the fact that decides it. Otherwise the answer
 *  stands alone: a check CI proves names whom its pass stands from after it (ciCheckLines,
 *  passFromText), and a recorded check's head line names the newest result of each role
 *  (recordedPassText). At a cut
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
  if (pass.answer === "yes") return "A pass stands: yes";
  if (pass.answer === "no") return "A pass stands: no";
  return "A pass stands: not known";
}

/** A recorded check's answer for the gate: Dispatch's answer, whether a pass stands, then the
 *  newest result of each role at what the check compared with, pass and fail alike, in the words
 *  the dashboard's Verification tab shows too (newestResultsText). A pass and a fail at one head
 *  leave the answer not known, and the line names both: `A pass stands: not known. Newest at that
 *  commit: implementer: pass (2120a467); tester: fail (9f5fd8c4, newer)`. With no result there,
 *  the answer stands alone. What counts as a pass that stands is Dispatch's answer, which this
 *  does not judge. At a cut (`asOf`) the server leaves out what the check compared with and where
 *  each result's commit stands, so no result stands at a compared commit and the answer stands
 *  alone. */
function recordedPassText(
  check: CheckBlock,
  asOf: string | undefined,
  repository?: string
): string {
  const answer = passStandsText(check.pass_stands, { asOf, check, repository });
  const newest = newestResultsText(check);
  return newest === undefined ? answer : `${answer}. ${newest}`;
}

/** The line breaks a line splitter uses (Python's str.splitlines): `\r\n`, `\n`, `\r`, `\v`, `\f`,
 *  `\x1c` to `\x1e`, U+0085, U+2028 and U+2029. */
// biome-ignore lint/suspicious/noControlCharactersInRegex: \x1c to \x1e are line breaks to str.splitlines
const LINE_BREAKS = /\r\n|[\n\v\f\r\x1c-\x1e\u0085\u2028\u2029]/g;

/** The controls a terminal acts on that a quoted text keeps out of its lines: C0 but a tab and a
 *  line feed, DEL, and C1. The class also holds seven of LINE_BREAKS' characters (`\v`, `\f`,
 *  `\r`, `\x1c` to `\x1e` and U+0085), so `quoted` runs it after LINE_BREAKS has turned each of
 *  those into `\n`: the order of its two replaces matters. */
// biome-ignore lint/suspicious/noControlCharactersInRegex: the controls a terminal acts on, shown as text
const TERMINAL_CONTROLS = /[\x00-\x08\x0b-\x1f\x7f-\x9f]/g;

/** Every control and line break a field printed inside one line can hold: C0 (a tab and a line
 *  feed among them), DEL, C1 (U+0085 among them), U+2028 and U+2029. */
// biome-ignore lint/suspicious/noControlCharactersInRegex: the controls a one-line field is shown without
const ONE_LINE_CONTROLS = /[\x00-\x1f\x7f-\x9f\u2028\u2029]/g;

/** One control as text: `\xNN`, or `\uNNNN` past U+00FF (U+2028 and U+2029). */
function escapedControl(control: string): string {
  const code = control.charCodeAt(0);
  return code > 0xff
    ? `\\u${code.toString(16).padStart(4, "0")}`
    : `\\x${code.toString(16).padStart(2, "0")}`;
}

/** A field the server sent that prints inside one line, as text: every control and line break in
 *  it is written as `\xNN` or `\uNNNN` (escapedControl), so it cannot end its line and start a
 *  forged check line, or move the cursor over the line's start. */
function oneLine(text: string): string {
  return text.replace(ONE_LINE_CONTROLS, escapedControl);
}

/** The texts `quoted` prints on lines of their own, and keeps the controls out of itself, by their
 *  place in the answer (oneLineStrings): each check's words, each result's reading and each
 *  retraction's reason. */
const QUOTED_TEXTS: Readonly<Record<string, true>> = {
  "checks.text": true,
  "checks.results.observed": true,
  "checks.results.retracted.reason": true,
};

/** `value`, a part of the server's answer at `place` (its keys from the answer's root, an array's
 *  index left out), with every string in it written on one line (oneLine), but each text at a
 *  place QUOTED_TEXTS names. A person writes a check's block id and its `ci_check` name, the server
 *  decodes a character reference in either (`&#xA;`), and it writes that name into a CI check's
 *  `run`, `detail` and `line`; a role, an actor, a branch and a link come from outside this command
 *  too. So every string is escaped here, once, before any line is built, and a field the server
 *  adds later is escaped with the rest. */
function oneLineStrings(value: unknown, place: string): unknown {
  if (typeof value === "string") return Object.hasOwn(QUOTED_TEXTS, place) ? value : oneLine(value);
  if (Array.isArray(value)) return value.map((item) => oneLineStrings(item, place));
  if (value === null || typeof value !== "object") return value;
  return Object.fromEntries(
    Object.entries(value).map(([key, item]) => [
      key,
      oneLineStrings(item, place === "" ? key : `${place}.${key}`),
    ])
  );
}

/** Text a role or a person wrote (a reading, a retraction's reason, a check's words) on a line that
 *  starts at `indent`. Each of its lines after the first starts two spaces further in, and four
 *  spaces in at least. A check line starts `- ` and a result line `  - `, and such a text can hold
 *  either, as an e2e run's log quoted whole does: indented, none of its lines reads as one, and a
 *  blank line of it does not end the check's block, which a blank line does. A line ends at every
 *  break a line splitter uses (LINE_BREAKS), not `\n` alone, each written as `\n`. Then every
 *  other control but a tab (TERMINAL_CONTROLS: a backspace, a bell, DEL, a C1 control, and ESC)
 *  is written as `\xNN` (escapedControl). ESC is one code point: it is written as `\x1b`, and the
 *  sequence it starts prints as the text it is (`\x1b[1G`), so a terminal draws each control as
 *  text and none of them moves the cursor back over the indent. */
function quoted(text: string, indent: string): string {
  const continued = `${indent}  `.length < 4 ? "    " : `${indent}  `;
  return text.replace(LINE_BREAKS, `\n${continued}`).replace(TERMINAL_CONTROLS, escapedControl);
}

/** The reading one role recorded, under the line of its result at `indent`. `brief` cuts a reading
 *  whose result stands at none of the compared commits, and leaves every other reading whole: the
 *  reading is the record, and a reader who asked for the gate alone still reads the whole of what
 *  stands. Every line of the reading is indented (`quoted`). */
function readingLines(result: CheckResult, brief: boolean, indent = "    "): string[] {
  const observed = result.observed;
  if (observed === "") return [`${indent}The role recorded no reading.`];
  const cut = brief && result.commit_stands?.answer !== "at_basis";
  if (cut && observed.length > BRIEF_READING_CHARACTERS) {
    return [
      `${indent}Reading: ${quoted(observed.slice(0, BRIEF_READING_CHARACTERS), indent)}… (result ${result.id})`,
    ];
  }
  return [`${indent}Reading: ${quoted(observed, indent)}`];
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
  const lines = [
    `  - ${result.verdict} by ${recorder} at ${result.commit_sha}. ${commitStandsText(result.commit_stands, asOf)}. ${checkWordsText(check, result, asOf)}. Recorded ${result.created_at}. Result ${result.id}.`,
  ];
  const retracted = result.retracted;
  if (retracted !== undefined) {
    lines.push(
      `    Retracted by ${actorText(retracted.actor)} at ${retracted.created_at}. The reason: ${quoted(retracted.reason, "    ")}`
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
 *  where one stands whom its passes came from, `from ci`, and a session with no role of the issue
 *  where the server says the pass of one stands (passFromText); where it does not stand it names
 *  each head that keeps it from standing (headsWithoutPassText): `ci` is the newest head's read
 *  alone, so a check read at two heads can pass at one and not the other. The pull-request body
 *  line Dispatch wrote for the check follows, which the implementer copies, and then the run's
 *  reading: its conclusion, output and URL. */
function ciCheckLines(check: CheckBlock, ci: CheckCI, brief: boolean): string[] {
  const pass = check.pass_stands;
  const from = pass?.answer === "yes" ? passFromText(pass) : "";
  const passStandsLine = `  ${passStandsText(pass)}${from}${headsWithoutPassText(pass)}.`;
  const pullRequestLine = `  Pull request line: ${ci.line}`;
  const derived = check.results?.[0];
  if (derived === undefined) {
    return [
      `- ${check.block_id} (${check.when}): no result: ${ci.detail} ${quoted(check.text, "")}`,
      passStandsLine,
      pullRequestLine,
    ];
  }
  const stands = commitStandsText(derived.commit_stands, undefined);
  const outcome = derivedCase(check, ci, derived);
  const runText = outcome === undefined ? `CI run ${ci.run}` : `CI run ${ci.run}, ${outcome}`;
  return [
    `- ${check.block_id} (${check.when}): ${derived.verdict} at ${derived.commit_sha} by ${derived.role} (${runText}), ${stands.charAt(0).toLowerCase()}${stands.slice(1)}. ${quoted(check.text, "")}`,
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

/** One check: a head line naming what it compared with, whether a pass of it stands and the newest
 *  result of each role at the compared commit (recordedPassText), the deploy a pass must come from
 *  where the check reads a program's deploy, a line for each pull request whose head Dispatch has
 *  not read and each one Dispatch does not know is this issue's, the check's own words once, then
 *  every result recorded against it. A read at a cut (`asOf`) reads nothing from GitHub, so a
 *  check CI proves reads as any other, its derived result left out. */
function checkLines(
  check: CheckBlock,
  brief: boolean,
  asOf: string | undefined,
  repository?: string
): string[] {
  if (check.ci !== undefined) return ciCheckLines(check, check.ci, brief);
  const compared = comparedText(check, asOf);
  const results = check.results ?? [];
  return [
    `- ${check.block_id} (${check.when}). ${compared}. ${recordedPassText(check, asOf, repository)}.`,
    ...(check.pass_stands?.deploy === undefined
      ? []
      : [
          `  Program ${check.pass_stands.deploy.program} runs ${check.pass_stands.deploy.commit} since ${check.pass_stands.deploy.deployed_at}; a pass of this check must come from this deploy.`,
        ]),
    ...(check.heads_not_read ?? []).flatMap(headNotReadLines),
    ...(check.issues_not_known ?? []).map(
      (entry) => `  Not known yet: whether pull request #${entry.number} is this issue's.`
    ),
    `  The check's words: ${quoted(check.text, "  ")}`,
    ...(results.length === 0
      ? ["  No result is recorded for this check."]
      : results.flatMap((result) => resultLines(check, result, brief, asOf))),
  ];
}

/** The links of the issue that Dispatch reads no more (`unreadable_links`), one line each: GitHub
 *  refused the read of each because the GitHub App is not installed on its repository, and Dispatch
 *  reads it again only once the issue links it again, an event of its pull request arrives, or the
 *  App is installed on that repository. No check's answer turns on them. */
function unreadableLinkLines(results: IssueCheckResults): string[] {
  const links = results.unreadable_links ?? [];
  if (links.length === 0) return [];
  return [
    "Links Dispatch reads no more until the issue links them again, an event of the pull request arrives, or the GitHub App is installed on their repository:",
    ...links.map((link) => {
      const since =
        link.refused_since === undefined ? "" : `, since ${minuteUTC(link.refused_since)}`;
      return `- ${link.url}: GitHub refuses its read (${REFUSAL_WORDS.app_not_installed})${since}.`;
    }),
  ];
}

/** What `dispatch results` prints: each check of the issue's Verification document, what Dispatch
 *  compared its results with, whether a pass of it stands, its own words once, and every result
 *  recorded against it in the order the API serves them. A check CI proves prints its derived
 *  result, or why it has none, as one line, then whether a pass of it stands (`ciCheckLines`). A
 *  check with no result says so, and an issue with no Verification document says that instead of
 *  printing an empty list: Dispatch answers `verification_artifact_id` "" for such an issue, never
 *  null, so that is what is compared. The links Dispatch reads no more end the text, whatever the
 *  checks are (`unreadableLinkLines`). Every string of the answer but the texts `quoted` prints is
 *  written on one line first (oneLineStrings), and so is each repository name in `repositories`,
 *  which a branch check's answer prints. At a cut (`asOf`) what GitHub and the deploys say now is
 *  left out. */
export function formatCheckResults(
  answer: IssueCheckResults,
  {
    brief = false,
    repositories,
    asOf,
  }: {
    brief?: boolean;
    repositories?: Readonly<Record<string, string>>;
    asOf?: string | undefined;
  } = {}
): string {
  const results = oneLineStrings(answer, "") as IssueCheckResults;
  const repositoryNames = oneLineStrings(repositories ?? {}, "repositories") as Readonly<
    Record<string, string>
  >;
  const unreadable = unreadableLinkLines(results);
  const withLinks = (text: string): string =>
    unreadable.length === 0 ? text : [text, unreadable.join("\n")].join("\n\n");
  if (results.verification_artifact_id === "") {
    return withLinks(
      `${results.issue} has no Verification document, so it has no checks. Write one (verification.md) with a check block per thing that must be proved.`
    );
  }
  const checks = results.checks ?? [];
  if (checks.length === 0) {
    return withLinks(`${results.issue}'s Verification document holds no check blocks.`);
  }
  const blocks = checks.map((check) =>
    checkLines(check, brief, asOf, repositoryNames[check.issue_key]).join("\n")
  );
  return withLinks([`Checks of ${results.issue}:`, ...blocks].join("\n\n"));
}
