import { SPEC_CHECK_OBSERVED_MAX, SPEC_CHECK_RESULT_BOUND_MS } from "../dispatch-api-limits";
import { COMMIT_ID_RULE_WORDS } from "../dispatch-tools-constants";
import {
  CHECK_PROVED_BY_CI,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  RESULT_CARRY_REASON,
  RESULT_CARRY_RULE,
  RESULT_RETRACT_RULE,
  RESULT_SHAPE_RULE,
  resultProblem,
} from "./shared";

export const dispatch_result = {
  name: "dispatch_result",
  order: 3200,
  dryRunHelp:
    "Checks the arguments as the call would and prints them as JSON. A record's dry run then asks Dispatch for the result line the record would print, and prints it; Dispatch records nothing. A retraction's dry run sends nothing.",
  example: {
    issue: "DSP-1",
    check: "k1",
    verdict: "pass",
    commit: "1111111111111111111111111111111111111111",
    negative_control: "Removed the guard and the test failed.",
  },
  description:
    "Record one result of one check of an issue's Verification document. You can also carry a " +
    "pass to a new commit or retract a result. A record prints the line Dispatch writes for it " +
    "under `Result line:`, " +
    "then where the pull request body names the results: its one `Checks:` line names " +
    "`dispatch results --issue <KEY>` and the head, and the role that owns the body writes it " +
    "at its handoff, in place of a line per result. The result line carries no link to " +
    "Dispatch and no issue key: Dispatch keeps only words of letters, digits and plain " +
    "punctuation, and of those leaves out every word that holds `://`, a host of Dispatch's " +
    "own, or an issue key of one of its projects. Each run of " +
    "consecutive dropped words leaves one `…` in its place. The record keeps the whole reading. " +
    "--dry-run prints the line the record would print, and records nothing. " +
    "Dispatch records the role that your session holds on the issue. The Legion daemon gives " +
    "each of its sessions that role. A session that holds no role records its result with no " +
    "role, and the command says so. The command sends no role. A call that names role is " +
    "recorded the same way. The command then warns that it did not send the role. " +
    "Name the check by its block id. Where two Verification documents in reach hold that id, " +
    "name it by its canonical reference (dispatch://KEY/artifact/verification-md#b-<id>). " +
    "409 CHECK_AMBIGUOUS names both documents. An id no Verification document of the issue " +
    "or of an issue above it holds is 400 UNKNOWN_CHECK. " +
    "A canonical reference with a version (…#b-<id>@v<N>) returns 400 UNKNOWN_CHECK if that " +
    "version does not hold the check's current words. If the words match but the index still " +
    "cannot stamp them after one retry, Dispatch returns 409 BLOCK_INDEX_OWED and records nothing. " +
    `${CHECK_PROVED_BY_CI}. ` +
    "For a check with a named CI job, Dispatch returns 409 CHECK_PROVED_BY_CI unless it can record an absent-job result. " +
    "A pass that counts a failed, a skipped or an excluded case contradicts itself, and is " +
    "400 RESULT_CONTRADICTS. " +
    "Dispatch asks GitHub whether the repository of the check's issue holds the commit. If " +
    "GitHub does not say that it does, Dispatch reads the external links of the check's issue: " +
    "a link to a GitHub pull request (https://github.com/<owner>/<repo>/pull/<n>) that is open " +
    "or merged, in a repository that Dispatch's GitHub App is installed on and can read, adds " +
    "the repository of that pull request. One record reads at most 10 linked pull requests. A " +
    "commit that none of these repositories holds is 400 RESULT_COMMIT_UNKNOWN, which names the " +
    "commit and each owner/repo that Dispatch asked. It also names, with its reason " +
    "(owner/repo#n (repository_unreadable)), each linked pull request that Dispatch could not " +
    "read, at most 10 and a count of the rest, and every linked pull request in whose " +
    "repository it could not read the commit, since each of those spent one of the record's 10 " +
    "reads, and says to grant Dispatch's GitHub App that repository or to link a readable pull " +
    "request. It says how many linked pull requests it left unread past that bound. Record the " +
    "result after the commit is pushed. A linked repository that the App is not installed on " +
    "or cannot read does " +
    "not count. Where a read of " +
    "a linked pull request or of a linked repository does not answer, and no repository is shown " +
    "to hold the commit, the record is 502 GITHUB_UNREADABLE and nothing is recorded: record the " +
    "result again, after the wait the refusal names for a rate limit. Where the issue has no " +
    "repository, the result is recorded as before. Where Dispatch cannot read the repository " +
    "of the check's issue, the result is recorded as before only when every linked read " +
    "answers and no linked repository holds the commit: a linked read that does not answer " +
    "is 502 GITHUB_UNREADABLE and nothing is recorded. " +
    `${RESULT_CARRY_RULE} Both commits must be heads or former heads of the same open or merged pull request of the issue. ` +
    "Otherwise Dispatch refuses with 409 CARRY_SOURCE_NOT_IN_PULL_REQUEST. A pass must still " +
    "stand at the earlier commit for the current check revision. Otherwise Dispatch refuses " +
    "with 409 CARRY_SOURCE_HAS_NO_PASS. Dispatch refuses live checks with 409 CHECK_CANNOT_BE_CARRIED. " +
    "Dispatch does not compare the commits. It records the earlier commit, copies the run, " +
    "surface and negative control, and records why the pass still holds. " +
    "The result is recorded against the check's own issue, so a child's run of a parent's " +
    "check appears under that check. A closed issue takes a result only for a check whose " +
    "when is after_merge or default_branch, the production check after the merge. It refuses " +
    "every other record with 409 ISSUE_CLOSED. " +
    "A new pass of a before_merge check that does not use --carried-from requires a negative_control " +
    "that breaks the behaviour proved: remove its rule or property, or give an input that rule must refuse. " +
    "Merely wrong, empty or missing input is insufficient. " +
    "For that pass, an absent, empty or whitespace-only negative_control is 400 NEGATIVE_CONTROL_REQUIRED, " +
    "which names the field and the check. A pass of an after_merge or default_branch check and any fail may omit it. " +
    "A check a document version rewords while the result is being written is 409 " +
    "CHECK_CONTENDED, with nothing recorded: run the same command again. " +
    RESULT_RETRACT_RULE +
    " The retraction keeps both records: the result stays readable, and it proves nothing " +
    "from then on. Record a new result where the check still needs one. A retraction is " +
    "taken on a closed issue and for a check of any when. Three callers may retract: the " +
    "session that recorded the result, a session that holds the Dispatch claim of the issue " +
    "the result was recorded on, and a caller whose credential carries a person. Every other " +
    "caller is 403 RETRACTION_FORBIDDEN. A result retracted already is 409 RESULT_RETRACTED. " +
    "With project, a CI job records its own result of one check of the spec files " +
    "(.dispatch/spec) at the commit it tested. The job runs the command under agent-secrets " +
    "result-grant, which gives it the secrets broker's proxy placeholder of its run as " +
    "DISPATCH_RESULTS_TOKEN; the command presents that placeholder alone and trades nothing, " +
    "and the airlock proxy puts the run's results token in its place. Dispatch refuses this form " +
    "from every other credential. The call sends commit, check, verdict and " +
    "observed. Dispatch takes the job, the procedure and the recorder from the token, from " +
    "GitHub and from the spec files at the commit. The recorder is the run, and no person. " +
    "Spec files that the graph logic refuses hold no check: 409 SPEC_FILES_REFUSED names the " +
    `first problem. A result keeps ${SPEC_CHECK_OBSERVED_MAX} characters of observed. The ` +
    "command sends a longer text as its start and its end, with a line between them that says " +
    "the middle was cut, and it sends a NUL as U+FFFD. verdict could_not_run is a test that did " +
    "not finish. The command prints the stored result as JSON, an in-toto statement of the " +
    "run. A write that reached Dispatch with no answer that says whether it stored the result " +
    'prints {"write_outcome_unknown":"<code>"} and exits 1: the result may be stored, and a ' +
    "second run is safe, because Dispatch keeps each result. A refusal of the airlock proxy " +
    "before the write left it, a tunnel it refuses or an answer it gives itself " +
    '(Cipher-Proxy-Forwarded: false), prints {"airlock_refused":{"status":<status>,' +
    '"code":<its Cipher-Proxy-Code; where it names none, null at the CONNECT and ' +
    'HTTP_<status> inside the tunnel>,"said":"<its words>"}}, says nothing reached ' +
    "Dispatch and exits 1, and a 5xx of it is asked again. An answer the " +
    "proxy gives itself after the write may have left it (Cipher-Proxy-Forwarded: unknown) is " +
    "asked again under the same key and, if no answer settles it, prints " +
    '{"write_outcome_unknown":"<code>"} and exits 1. A call that Dispatch\'s check of the ' +
    "run's token (429 " +
    "BROKER_TOKEN_RATE_LIMITED, 503 BROKER_UNAVAILABLE, 503 PROOF_STORE_UNAVAILABLE) turns " +
    "away before anything " +
    "is stored is asked again after the answer's Retry-After, or a second. The whole call has " +
    `one bound, ${SPEC_CHECK_RESULT_BOUND_MS / 1000} s from its start, which every write runs ` +
    "under, and no round starts in its " +
    "last 14 s; a call turned away until then ends with the last answer, its code named, and " +
    "exits 1. It reads DISPATCH_URL and DISPATCH_RESULTS_TOKEN, and no broker variable. " +
    ISSUE_REFERENCE,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z
      .string()
      .describe(
        "A project key such as ACME. With project, the call records a CI job's result of a check of the spec files."
      )
      .optional(),
    check: z
      .string()
      .describe(
        "The check block's id, or its canonical reference dispatch://KEY/artifact/verification-md#b-<id> when the id is not unique among the issue's Verification document and those of the issues above it. With project, the check's id as the spec files hold it."
      )
      .optional(),
    role: z
      .string({ max: 32 })
      .describe(
        "Do not use it. The command does not send it, and warns that it did not. Dispatch records the role that your session holds on the issue. A later release removes this argument."
      )
      .optional(),
    verdict: z
      .enum(["pass", "fail", "could_not_run"])
      .describe(
        "Whether the check passed. could_not_run goes with project alone: the test did not finish."
      )
      .optional(),
    commit: z
      .string()
      .describe(`The commit to record the result at: ${COMMIT_ID_RULE_WORDS}.`)
      .optional(),
    carried_from: z
      .string()
      .describe(
        `The earlier pull request head where the pass still stands: ${COMMIT_ID_RULE_WORDS}. Use reason to say why the pass holds at commit.`
      )
      .optional(),
    surface: z.string().describe("Where a person reaches the change.").optional(),
    run: z.string().describe("The command that proved it.").optional(),
    observed: z.string().describe("What the command printed.").optional(),
    negative_control: z
      .string()
      .describe(
        "How you broke the behaviour proved: remove its rule or property, or give an input the rule must refuse. Merely wrong, empty or missing input is insufficient. Required for a pass on a before_merge check unless it uses carried_from."
      )
      .optional(),
    failed: z
      .number({ int: true, min: 0 })
      .describe("Cases the run failed; 0 by default.")
      .optional(),
    skipped: z
      .number({ int: true, min: 0 })
      .describe("Cases the run skipped; 0 by default.")
      .optional(),
    excluded: z
      .number({ int: true, min: 0 })
      .describe("Cases the run excluded; 0 by default.")
      .optional(),
    screenshots: z
      .array(z.string())
      .describe("dispatch:// references to image documents of this issue or of the check's issue.")
      .optional(),
    retract: z
      .string()
      .describe(
        "The id of a result recorded before. It records that the result is wrong, and it takes reason alone beside it."
      )
      .optional(),
    reason: z
      .string()
      .describe(
        `Why the pass still holds with carried_from, or why the result is wrong with retract. For a carry: ${RESULT_CARRY_REASON}`
      )
      .optional(),
  }),
  validation: {
    check: (value) => resultProblem(value) === undefined,
    message: RESULT_SHAPE_RULE,
    refusal: (value) => resultProblem(value) ?? RESULT_SHAPE_RULE,
  },
} as const satisfies DispatchToolSpec;
