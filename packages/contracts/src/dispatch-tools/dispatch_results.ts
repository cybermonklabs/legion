import { COMMIT_ID_RULE_WORDS } from "../dispatch-tools-constants";
import {
  asOfArgument,
  CHECK_PROVED_BY_CI,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  RESULTS_OWNER_RULE,
  resultsProblem,
} from "./shared";

export const dispatch_results = {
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
    "A result you record for an absent job counts only at the repository and commit Dispatch verified. " +
    "In event mode, Dispatch uses its CI record of GitHub events, repairs and backfills. It does not query GitHub for CI. " +
    "The same selection rule serves the results, check state and merge gate. In legacy mode, Dispatch reads CI from GitHub. " +
    "\n\nIn event mode, Dispatch's own runs and GitHub commit statuses prove no check. " +
    "Only the selected GitHub App's runs count. In .dispatch/ci-checks.yaml, an entry in apps overrides app_id. The default is GitHub Actions. " +
    "The named run takes precedence over the checks map. If Dispatch uses the map, every mapped run must pass. " +
    "Use workflows to select one workflow file for a name. Without that entry, a workflow_dispatch run does not count. " +
    "A skipped run never replaces a result. Dispatch ignores copies of jobs that a partial rerun did not run when it can identify them. " +
    "If Dispatch cannot choose among eligible runs, ambiguous lists the runs and explains how to resolve them. " +
    "A gap in the record that affects the run name returns read_failed, even if the record contains a run. " +
    "\n\nDispatch reads again when a push changes the head. " +
    "Read each head's `Pull request line:` and the run's conclusion, output and URL when available. " +
    "The line says `the CI run the check names` if it cannot include the full run name. " +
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
          "A result you record for an absent job counts only at the repository and commit Dispatch verified. " +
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
        "With issue, print the full response and ignore brief. A CI-derived result has actor.kind github_app and the App slug in actor.id. " +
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
