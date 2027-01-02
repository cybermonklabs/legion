import { SPEC_CHECK_OBSERVED_MAX, SPEC_CHECK_RESULT_BOUND_MS } from "../dispatch-api-limits";
import { COMMIT_ID_RULE_WORDS } from "../dispatch-tools-constants";
import {
  CHECK_PROVED_BY_CI,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  RESULT_CARRY_REASON,
  RESULT_CARRY_RULE,
  RESULT_SHAPE_RULE,
  resultProblem,
} from "./shared";

export function dispatch_result() {
  return {
    name: "dispatch_result",
    order: 3200,
    dryRunHelp:
      "Print the validated arguments as JSON. For an issue result record, also ask Dispatch for the result line. Retractions and project results send nothing. No dry run records anything.",
    example: {
      issue: "DSP-1",
      check: "k1",
      verdict: "pass",
      commit: "1111111111111111111111111111111111111111",
      negative_control: "Removed the guard and the test failed.",
    },
    description:
      "Record a check result, retract a result, or submit a result from a CI job. " +
      "To record an issue result from a run, pass --issue, --check, --verdict and --commit. " +
      "Record against --issue, even when the check belongs to a parent issue. Dispatch uses your role on --issue. " +
      "If the project requires proven sessions, Dispatch needs proof of both your session and the daemon's role assignment. " +
      "The check owner's issue receives the event and lists the result. " +
      "If either issue is closed, only after_merge and default_branch checks accept new results. " +
      "A pass cannot report failed, skipped or excluded cases. " +
      "To state which protected deliveries a pass covers, give --joint-run-file with the approved versioned check reference, tested commit and claimed deliveries. In the Verification check, name each required case in a paragraph of the form `Joint delivery case owner/repo#123 package:Test/Subcase`. The command runs the approved Go cases from a clean checkout at that commit and records a pass only after those cases pass. " +
      "For a pass from a run of a check of any when, give --negative-control. Dispatch returns 400 NEGATIVE_CONTROL_REQUIRED if it is missing, empty or only whitespace. A fail can omit it. " +
      "Use the check's canonical reference if CHECK_AMBIGUOUS lists more than one document. " +
      "A versioned reference (…#b-<id>@v<N>) returns 400 UNKNOWN_CHECK if that version does not contain the check's current words. " +
      "If the words match but the block index still cannot confirm them after one retry, Dispatch returns 409 BLOCK_INDEX_OWED and records nothing. " +
      "A check named without a version gets the same refusal while Dispatch still indexes a large edit that added or changed the check. " +
      "Send it again as a new request. While Dispatch cannot read the newest version of a Verification document in scope, a check named by its block id alone gets that refusal too: name it with its document. " +
      `${CHECK_PROVED_BY_CI}. ` +
      "For a check with ci_check, Dispatch returns 409 CHECK_PROVED_BY_CI unless it can record a result for an absent job. " +
      "Read the run with `dispatch results --issue <check-owner-key>`. " +
      "For CHECK_CONTENDED, retry the same command. Dispatch recorded nothing. " +
      "\n\nTo name the request that the attempt answered, pass --request-id step/<id> or delivery/<id>. " +
      "Dispatch numbers the attempt under that request (attempt_id). " +
      "For an attempt that did not run, pass --no-ran with the verdict fail. " +
      "\n\nPush the tested commit before recording the result. " +
      "Dispatch first checks known pull request heads, then the check issue's repository and other repositories with known heads for that issue. " +
      "It can also check up to 10 pull requests linked from the check's issue. Only open or merged pull requests count. " +
      "For RESULT_COMMIT_UNKNOWN, push the commit or link a readable open or merged pull request in its repository. " +
      "If the refusal names an unreadable link, give the Dispatch GitHub App access or use a readable link. " +
      "When no repository proves the commit and a linked read fails, GITHUB_UNREADABLE means nothing was recorded. " +
      "Repeat the command after any rate-limit wait in the response. " +
      "Dispatch can record without verifying the commit if the issue has no repository. " +
      "It can also record if the check's repository or a repository with an attributed head is unreadable and no linked read fails. " +
      "\n\nThe command prints the result ID and a `Result line:`. " +
      "Dispatch filters the observation in that line but keeps the check ID and role as written. The record keeps the full observation. " +
      "At handoff, the pull request body owner writes one `Checks:` line. " +
      "It names `dispatch results --issue <KEY>` and the head, in place of individual result lines. " +
      `\n\n${RESULT_CARRY_RULE} Both commits must be current or former heads of the same open or merged pull request of the issue. ` +
      "Otherwise Dispatch returns 409 CARRY_SOURCE_NOT_IN_PULL_REQUEST. " +
      "If the current check revision has no standing pass at the earlier commit, Dispatch returns 409 CARRY_SOURCE_HAS_NO_PASS. " +
      "For live checks, Dispatch returns 409 CHECK_CANNOT_BE_CARRIED. " +
      "Dispatch records the earlier commit and your reason, and copies the run, surface and negative control. Dispatch does not compare the commits. " +
      "\n\nTo retract, pass only --retract and --reason. " +
      "The recorder session, the session holding the recording issue's claim, or a caller with a person credential can retract. " +
      "They can retract any check's result, even on a closed issue. If Dispatch returns RESULT_RETRACTED, the result already stopped counting. " +
      "A retracted result stays readable and stops counting. Record a new result if the check still needs one. " +
      "\n\nFor a continuous integration (CI) job, set DISPATCH_URL to the Dispatch HTTPS address allowed by the grant. " +
      "Run `agent-secrets result-grant -- dispatch result` with --project, --check, --verdict and --commit. Add --observed if needed. " +
      "The grant supplies DISPATCH_RESULTS_TOKEN. A session credential cannot submit a project result. " +
      "Dispatch verifies the check against .dispatch/spec at the tested commit and records the run as the author. " +
      "For SPEC_FILES_REFUSED, fix the first spec problem in the response. " +
      "The result JSON contains the in-toto statement in `attestation`. It can include a `write_recipients` field. " +
      "Exit 0 with `landed_without_answer` means Dispatch stored the result but the response was lost. Do not repeat the write. " +
      "If it exits 1 with write_outcome_unknown, the result may be stored. A retry in a new run can leave two results. " +
      "If it exits 1 with airlock_refused, nothing reached Dispatch. Read the object's `status`, `code` and `said`. " +
      "The command retries server errors from the proxy. It reuses the same key when the proxy may have forwarded the request. " +
      "The command also retries when Dispatch reports BROKER_TOKEN_RATE_LIMITED, BROKER_UNAVAILABLE or PROOF_STORE_UNAVAILABLE. " +
      "Those refusals store nothing. It waits for Retry-After or one second. " +
      `After validation, the command has ${SPEC_CHECK_RESULT_BOUND_MS / 1000} seconds for the write. It starts no retry in the last 14 seconds. ` +
      "If every attempt is refused, it exits 1 with the last refusal.",
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z
        .string()
        .describe("Project key for a CI job's result, for example ACME.")
        .optional(),
      check: z
        .string()
        .describe(
          "For an issue, use the check block ID from its Verification document or an ancestor's. Use dispatch://KEY/artifact/verification-md#b-<id> if the ID is ambiguous. For a project, use the check ID from the spec files."
        )
        .optional(),
      role: z
        .string({ max: 32 })
        .describe("Omit this argument. The command ignores it and prints a warning.")
        .optional(),
      verdict: z
        .enum(["pass", "fail", "could_not_run"])
        .describe(
          "Use pass or fail. A project CI job can use could_not_run if the check did not finish."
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
      observed: z
        .string()
        .describe(
          `What the command printed. For a project, the command keeps up to ${SPEC_CHECK_OBSERVED_MAX} characters. It marks any cut between the start and end. It replaces NUL characters with U+FFFD.`
        )
        .optional(),
      joint_run: z
        .string()
        .describe(
          "JSON with check, commit and deliveries. Each delivery has repository, pull_request and merge_commit. Write the file outside the clean checkout from which Dispatch will run the approved Go cases."
        )
        .optional(),
      negative_control: z
        .string()
        .describe(
          "Required with issue for every pass from a run, whatever the check's when. A fail can omit it. " +
            "Omit it with project, and with carried_from, which copies the source pass's control. " +
            "Say what the reading shows: the run of a test that failed before the code existed, or the tests this run named and how many it executed."
        )
        .optional(),
      failed: z
        .number({ int: true, min: 0 })
        .describe("Number of failed cases. Defaults to zero.")
        .optional(),
      skipped: z
        .number({ int: true, min: 0 })
        .describe("Number of skipped cases. Defaults to zero.")
        .optional(),
      excluded: z
        .number({ int: true, min: 0 })
        .describe("Number of excluded cases. Defaults to zero.")
        .optional(),
      screenshots: z
        .array(z.string())
        .describe(
          "dispatch:// references to image documents of this issue or of the check's issue."
        )
        .optional(),
      request_id: z
        .string()
        .describe(
          "The request the attempt answered: step/<Legion step record id> or delivery/<delivery id>, the id 1 to 128 characters of A-Z, a-z, 0-9, ., _, : and -."
        )
        .optional(),
      ran: z
        .boolean()
        .describe(
          "Whether the check ran. false records an attempt that did not run, whose verdict is fail; leave it out where the check ran."
        )
        .optional(),
      retract: z
        .string()
        .describe("ID of the result to retract. Pass only reason with it.")
        .optional(),
      reason: z
        .string()
        .describe(
          `With retract, say why the result is wrong. With carried_from, say why the pass still holds. ${RESULT_CARRY_REASON}`
        )
        .optional(),
    }),
    validation: {
      check: (value) => resultProblem(value) === undefined,
      message: RESULT_SHAPE_RULE,
      refusal: (value) => resultProblem(value) ?? RESULT_SHAPE_RULE,
    },
  } as const satisfies DispatchToolSpec;
}
