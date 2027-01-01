import { COMMIT_ID_RULE_WORDS } from "../dispatch-tools-constants";
import {
  asOfArgument,
  CHECK_PROVED_BY_CI,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  RESULTS_OWNER_RULE,
  resultsProblem,
} from "./shared";

export function dispatch_results() {
  return {
    name: "dispatch_results",
    order: 3700,
    example: { issue: "DSP-1" },
    description:
      "Read an issue's Verification checks or a project's spec-file results. " +
      "Use --issue for the checks and their results. Read `A pass stands:` for the verification verdict. " +
      "Dispatch shows what it compared, which results count, and any failed reads. " +
      "Stored results appear newest first with their recorder, commit, time, ID and evidence. A retraction names its writer and reason. " +
      "The leading CI-derived result is selected by head. Use --json for its completion time. " +
      "A result counts only if its check's words still match and no one retracted it. " +
      "\n\nA before_merge check needs a pass at every applicable open pull request head. " +
      "If none is open, only the final head of the last applicable pull request to merge decides. " +
      "When a pull request is open, merged heads can appear in the report but do not decide the verdict. " +
      "Dispatch counts the same repository and commit as one head, even when several pull requests share it. " +
      "The check's branches select its pull requests. A check without branches covers branches no check names in scope. " +
      "A check with ci_repo uses only that repository. " +
      "A pass and a fail at the same deciding commit remain unknown until one stops counting. " +
      "Retract the wrong result rather than adding another pass. A failed read that could change the verdict leaves it unknown. " +
      "After a push changes the head, record an ordinary check again there if its pass no longer stands. " +
      "\n\nAn after_merge result counts only on the repository's default branch. Its commit must contain the newest merge of the work into that branch. " +
      "Work merged to another branch needs a pull request that brings it to the default branch. " +
      "Without an eligible merge, the check has no commit to compare. " +
      "A default_branch check uses the default branch alone. Once the work merges, the result must contain that merge. " +
      "For ordinary branch checks, the newest result that counts selects the deciding commit. " +
      "The verdict is unknown if both pass and fail count there. A newer result Dispatch cannot place can also leave it unknown. " +
      "For a production or graph check of the current deployment, the newest qualifying result decides, even at the same commit. " +
      "Only results for that build recorded at or after its deployment count. " +
      "The report names the deployment and explains why an excluded result does not count. " +
      "\n\nCI can prove a before_merge check only when it has a negative control and no run command. " +
      `${CHECK_PROVED_BY_CI}. Dispatch reads the named check run at each required head. ` +
      "A result you record for such a check counts only at the repository and commit you tested, and only where Dispatch's settled CI record shows that the job did not run there. " +
      "One selection rule serves the results, the stored check states and the merge gate in both event mode and legacy mode. " +
      "In event mode, Dispatch uses its CI record of GitHub events, repairs and backfills. It does not query GitHub for CI. " +
      "A GitHub commit status proves no check. In event mode, neither does a run that Dispatch writes itself. " +
      "In legacy mode, this read takes check runs from GitHub. The stored check states and the merge gate take them from the listener's CI record. " +
      "Each GitHub Actions suite's workflow file, event and attempts also come from that record. " +
      "\n\nIn both modes, only the selected GitHub App's runs count. " +
      "In .dispatch/ci-checks.yaml, an entry in apps overrides app_id. The default is GitHub Actions (App 15368). " +
      "Dispatch uses the version of .dispatch/ci-checks.yaml from the newest import of the repository's default branch, not the pull request's copy. It keeps each version, so a check resolves the same at a head before and after a rename. " +
      "The named run takes precedence over the checks map. If Dispatch uses the map, every mapped run must pass, and a missing mapped run reads absent. " +
      "An entry in checks names only check runs that each prove the old name, never a roll-up of other jobs and never a packed leg whose tests move from run to run. " +
      "\n\nOf GitHub Actions runs, only those that GitHub counts for the pull request count: push, pull_request, pull_request_review, pull_request_target, deployment, deployment_status or an unknown event. " +
      "A run of another event, such as workflow_dispatch, proves nothing unless workflows names its workflow file for that name. " +
      "With a workflows entry, only runs of that workflow count for the name at every head, whatever their event. " +
      "A skipped run never replaces a run of its name. " +
      "Within one suite, Dispatch ignores copies of jobs that a partial rerun did not run when recorded attempts allow it. " +
      "Runs of one suite that all concluded alike decide. Otherwise, where a suite holds one job of the name, its newest recorded attempt decides. " +
      "Runs of an App other than GitHub Actions have no workflow file, so the name's latest counting run decides. " +
      "\n\nAmong suites of one workflow file, the newest suite and the suite of the name's latest non-skipped run decide when they give one outcome. " +
      "Otherwise ambiguous lists each run and its recovery. " +
      "For runs of two or more workflow files, add a workflows entry for the name. " +
      "For two or more runs of the name in one attempt of one suite, use distinct job names or push a new head. " +
      "When earlier attempts of a suite are not recorded, push a new head. " +
      "For two suites of one workflow file with two outcomes, rerun the job in the newest workflow run or push a new head. " +
      "A gap in the record or missing suite facts that affect the run name return read_failed, even if the record contains a run. " +
      "\n\nDispatch reads again when a push changes the head. " +
      "Read each head's `Pull request line:` and the run's conclusion, output and URL when available. " +
      "The line keeps the complete CI run name, or says `the CI run the check names` if the name holds a detected credential or cannot be scanned in full. " +
      "An unfinished, neutral, skipped, cancelled or missing run supplies no result. A failed GitHub CI read in legacy mode is github_unreadable. " +
      "With no eligible head, the check reports no_head and prints no pull request line. " +
      "\n\nUse --project and --commit for stored CI results from jobs or Dispatch's reads of their runs. " +
      "Each line shows the record number, check, verdict, job, matrix leg, run, attempt and commit in newest-first order. " +
      "Use --reads instead to see Dispatch's attempts to read those runs.",
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z
        .string()
        .describe(
          "Project key, for example ACME. Use with commit for spec-file results or CI run reads."
        )
        .optional(),
      commit: z
        .string()
        .describe(
          `With project, select the commit whose results or run reads to list: ${COMMIT_ID_RULE_WORDS}.`
        )
        .optional(),
      check: z
        .string()
        .describe("With project, select one spec-file check by ID. Omit when using reads.")
        .optional(),
      reads: z
        .boolean()
        .describe(
          "With project and commit, list CI run reads newest first. Each shows the run, attempt, workflow, event and read time. The outcome lists a refusal or the number of results stored."
        )
        .optional(),
      at: z
        .string()
        .describe(
          `Compare against this commit alone: ${COMMIT_ID_RULE_WORDS}. This ignores branch filters and current deployments. ` +
            "For CI checks, Dispatch reads open heads or the latest merged head. It also reads the named commit if it is an open or merged head for the issue. " +
            "A check with ci_repo reads only that repository. Only runs at the named commit count. " +
            "In event mode, runs come from Dispatch's CI record. In legacy mode, Dispatch can list runs from GitHub. " +
            "When no eligible pull request is open, Dispatch can ask GitHub for missing merge times to order merged heads. " +
            "A result you record for a check with ci_check counts only at the repository and commit you tested, and only where Dispatch's settled CI record shows that the job did not run there. " +
            "At the named commit, no_head means no eligible pull request head exists. not_derived_at means no eligible head matches the commit."
        )
        .optional(),
      brief: z
        .boolean()
        .describe(
          "Limit each reading to 200 characters if its result matches no compared commit. Show other readings in full."
        )
        .optional(),
      as_of: asOfArgument(
        z,
        "Read the issue's checks and results as recorded by that time. Dispatch omits commit comparisons and makes no GitHub reads. Use with issue and omit --at.",
        { json: true }
      ),
      json: z
        .boolean()
        .describe(
          "With issue, print the full response and ignore brief. Each check carries repo for its own issue's resolved repository, omitted when unresolved or with --as-of. A CI-derived result has actor.kind github_app and the App slug in actor.id. " +
            "Historical-read notices go to standard error. With project, print result records with their in-toto statements in `.[].attestation`. " +
            "With reads, print the run_reads array or a notice if the server omits it."
        )
        .optional(),
    }),
    validation: {
      check: (value) => resultsProblem(value) === undefined,
      message: RESULTS_OWNER_RULE,
      refusal: (value) => resultsProblem(value) ?? RESULTS_OWNER_RULE,
    },
  } as const satisfies DispatchToolSpec;
}
