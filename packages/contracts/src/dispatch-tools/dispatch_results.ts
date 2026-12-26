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
    "Print each check of an issue's Verification document with every result recorded against " +
    "it, newest first. " +
    "Each check's first line lists its branches, if it names any. The output says what " +
    "Dispatch compared its results with. A before_merge check compares with the open and " +
    "merged heads of the pull requests it applies to. " +
    "Its pass must stand at each open head, or at the final head of the last matching pull " +
    "request to merge if none is open. A check that names branches applies to the pull requests " +
    "on those branches, and a check that names none to each pull request on a branch that no " +
    "check names. A check that names a repository in ci_repo is a check of that repository alone: " +
    "it compares only with that repository's heads. Its answer here also decides when the issue " +
    "is done. An after_merge result counts only on the repository's default branch at a commit " +
    "that contains the newest merge of the work into that branch. Work merged into another " +
    "branch counts only after a pull request lands it on the default branch. " +
    "With no eligible merge, an after_merge check compares with nothing and says so. " +
    "A read that failed is not known, never a pass or a fail. The newest branch result decides " +
    "and names its id and commit. A pass and fail at that commit are not known until retraction. " +
    "Production and graph checks count only results recorded for the current deploy of the " +
    "program they read. The output names that deploy and says why an excluded result counts " +
    "for nothing. The check's words must be unchanged and the result unretracted. " +
    "A before_merge check with an open pull request prints `- <id> (before_merge). Compared " +
    "with the heads of <n> open pull requests. A pass stands: <answer>.`, where the answer is " +
    "`yes, from <roles>`; `no, as <k> of <h> heads read yes`; `not known, as <k> of <h> heads " +
    "read yes` where a pass and a fail count at one head; `not known, as a read Dispatch made " +
    "did not answer, so a head may be missing; <k> of the <h> heads Dispatch knows read yes` " +
    "where a read of the heads failed; or `not known` alone where Dispatch " +
    "gives no reason, such as a pass at a commit it could not place. A head is one commit of " +
    "one repository, so pull requests at that commit in that repository are one head, and <h> " +
    "can be less than <n>. A pass stands " +
    "only where each head reads yes. One line for each compared pull request follows, " +
    "`  - #<number> at <commit> (<when Dispatch learned it>): <state>`, the time as `Dispatch read it <time>` " +
    "or `GitHub updated it <time>`, or no time where Dispatch names none, and the state as " +
    "`yes, from <roles>. Pass <id> decides it.`; `no, as fail <id> counts " +
    "there.`; `no, as it holds no result.`; `not known, as pass <id> and fail <id> count at " +
    "this commit.`, which a later pass does not end and a retraction of the wrong one does; " +
    "`not known, as Dispatch could not read CI run <run> there.`. A merged pull request's " +
    "head prints as `#<number> (merged)`, and a pull request of another repository than the " +
    "issue's as `<owner>/<repo>#<number>`. Then `  The <m> merged pull requests decide " +
    "nothing while one is open.`, where an open head and a merged one are both compared with. " +
    "The check's own words print once, under the check. Each result then prints its verdict, " +
    "who recorded it, its whole commit, where that commit stands, whether the " +
    "check's words moved after it was recorded, the time, its id, and the reading. If the " +
    "result names a role and a session, the time is followed by the recording session. " +
    "A result nobody gave a reading says so. A retracted result prints as retracted, with " +
    "the reason and the caller that retracted it. A check with no result says so. " +
    `${CHECK_PROVED_BY_CI}. ` +
    "An agent result for an absent job counts only at the repository and commit Dispatch verified. " +
    "In event mode, Dispatch reads its own CI record at the heads where the check's pass must " +
    "stand, each in that pull request's own repository. Only the CI lane writes that record, " +
    "from GitHub's check_run, check_suite, workflow_run and workflow_job events, Dispatch's " +
    "repairs of them and the backfill. In that mode the read asks GitHub nothing for CI. " +
    "Legacy mode can still list check runs from GitHub. Dispatch reads none at the head of a " +
    "pull request the check does not apply to. Where the issue has no open or merged pull " +
    "request in a check's ci_repo, that check reads no_head. In event mode one selection " +
    "decides each check at each head, as the check-state settler and the merge bot's gate " +
    "decide it from the same record. A run " +
    "Dispatch writes itself proves no check: the merge window's own runs (merge-window, Legion " +
    "merge order and merge-bot), legion-verdict by the verdict App where the server names one, " +
    "and the merge window's approval check, such as Legion verification, by its App where the " +
    "server names both its check and its App. A name whose only runs are those " +
    "reads absent, and the reading says that a run Dispatch writes proves no check. A name that " +
    "a gap of the record touches reads no result with the case read_failed, whatever its runs " +
    "say, and the reading names the gap: two completed states of a run that no read of GitHub " +
    "settled, a delivery the CI lane carried without its body, a run GitHub answered 404 or 410 " +
    "to, a read the CI repair gave up a day after it fell due, a check suite whose completion, workflow run, attempts or runs the record lacks, a " +
    "fact made before the CI lane's latest activation that no backfill read since covered, or no activation " +
    "of the lane, or its suspension, which touches every name. " +
    "A gap of a suite the record knows touches only a name whose CI App is that suite's App. " +
    "Every name at a head that the record holds no row of, or only commit statuses of, reads " +
    "read_failed too, and so does a name the record holds a commit status of and no check run of, " +
    "since a commit status proves no check: a status never decides a check, and no gap a status " +
    "alone holds keeps a check run from deciding one. A failed GitHub CI read in legacy mode " +
    "answers github_unreadable. " +
    "In event mode a run of a name counts only by the CI App of that name: " +
    "the App that the repository's .dispatch/ci-checks.yaml names for the name under apps, else " +
    "the file's app_id, else GitHub Actions (App 15368); a run of that name by any other App " +
    "proves nothing. The run of the check's own name decides where the head holds one; else each " +
    "name that the file's checks member maps the check's name to must pass at that head, and a " +
    "mapped name with no run there reads absent, never not_completed; else the check reads " +
    "absent. The file's version is the one that the newest import of the repository's default " +
    "branch found, and Dispatch keeps each version, so a check resolves the same at a head " +
    "before and after a rename. An entry of checks names only check runs that each prove the old " +
    "name, never a roll-up of other jobs and never a packed leg whose tests move from run to " +
    "run. Of the runs of GitHub Actions, only those that GitHub counts for the pull request " +
    "count: a run of a suite whose workflow event is push, pull_request, pull_request_review, " +
    "pull_request_target, deployment or deployment_status, or is not known. A run of another " +
    "event, such as workflow_dispatch, decides nothing, unless the file's workflows member names " +
    "its workflow file for the name: then only the runs of that workflow count for the name, at " +
    "every head and whatever their event. A skipped run counts for nothing, so it never replaces " +
    "a run of its name. Within one suite, a run whose start, end and conclusion equal those of a " +
    "run of its name with a lower id (GitHub's copy of a job that a partial re-run did not run) " +
    "counts for nothing, where the suite's recorded attempts allow it: c such runs, the first " +
    "in attempt s, are one job's run and its copies only where no other run of the name, " +
    "skipped or not, starts in attempts s+1 to s+c-1, else they are two jobs and none is " +
    "dropped; runs that all concluded alike decide; else, where the suite holds one " +
    "job of the name, its newest recorded attempt decides. Runs of an App other than GitHub " +
    "Actions have no workflow run, so the name's latest counting run across its suites decides " +
    "them. Where the counting runs stand in " +
    "suites of one workflow file, the newest suite by id and the suite of the name's latest run " +
    "that did not conclude skipped, a copy included, are read, and one outcome of the two decides. " +
    "Else the " +
    "check has no result, with the case ambiguous, and the reading names each run and the " +
    "recovery: for runs of two or more workflow files, a workflows entry for the name in a pull " +
    "request of that repository; for two or more runs of the name in one attempt of one suite, " +
    "distinct job names or a new head; where earlier attempts of the suite are not recorded, a " +
    "new head; for two suites of one workflow file that give two outcomes, a re-run of the job in " +
    "the newest workflow run or a new head. The derived result at the open pull request of the highest " +
    "number prints as `- <id> (before_merge): <verdict> at " +
    "<commit> by ci (CI run <name>, <conclusion>), <where that commit stands>. <the check's " +
    "words>`, then the `A pass stands:` line a recorded check prints, then the line of each " +
    "head, each followed by `    Pull request line:` and the line Dispatch wrote for that " +
    "head, then the reading: the " +
    "conclusion, the run's output title and summary, and its URL. With json, a derived " +
    "result's actor is {kind: github_app, id: <the slug of the App that wrote the run>}. A run " +
    "that proves nothing " +
    "prints `- <id> (before_merge): no result:`, the sentence that names why, and the check's " +
    "words, then the `A pass stands:` line, then the line of each head with its `Pull request " +
    "line:`, such as `- Check <id> " +
    "(before_merge): CI run <name> has no result (<case>)`. That is a run that has not " +
    "concluded, one that concluded neutral, skipped or cancelled, one absent at the head, runs " +
    "that read ambiguous, an issue with no pull request head, or a name the CI record cannot " +
    "decide (read_failed). An issue " +
    "with no pull request head prints no `Pull request line:`, since it has no pull request. " +
    "Each other result, a derived one at another head, prints after these " +
    "lines as a recorded result prints, in the order Dispatch serves them. " +
    "A pull-request line writes `CI run <name>` only when it keeps every word of the name, " +
    "and `the CI run the check names` in its place where it drops one: a word the line drops, " +
    "such as an issue key or a word holding `_`. " +
    "A push that moves a pull request's head leaves a result at the commit before it, with " +
    "no write of anyone's: record the check again at the new head. A check CI proves is read " +
    "again at the new head by itself. " +
    "With project and commit, the read prints each result that CI jobs and Dispatch's own " +
    "reads of CI-results runs stored for checks of the project's spec files at that commit, " +
    "newest first in Dispatch's record order, one " +
    "line each: its record number, the check, the verdict, the job, the leg of the matrix, " +
    "the run and its attempt, and the commit. check limits the read to one check, and json " +
    "prints the stored results array as JSON. With reads, it prints instead each read that " +
    "Dispatch recorded of a CI-results run of the project at that commit, newest first, one " +
    "line each: the run and its attempt, the run's workflow file and event, the outcome, " +
    "with the code and the reason of a refusal or the count of results a recorded read " +
    "wrote, and the time of the read; a commit with no recorded read says so, check does not " +
    "go with reads, and json prints the run_reads array as JSON (or the same one-line " +
    "notice when Dispatch answered no run_reads). " +
    ISSUE_REFERENCE,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z
      .string()
      .describe(
        "A project key such as ACME. With commit, the read prints the results that CI jobs and Dispatch's own reads of CI-results runs stored for checks of the project's spec files, or with reads the reads Dispatch recorded of the project's CI-results runs."
      )
      .optional(),
    commit: z
      .string()
      .describe(
        `With project: the commit (${COMMIT_ID_RULE_WORDS}) whose results, or with reads whose CI-results run reads, the read prints.`
      )
      .optional(),
    check: z
      .string()
      .describe(
        "With project: the id of one check of the spec files, whose results alone the read prints. Does not go with reads."
      )
      .optional(),
    reads: z
      .boolean()
      .describe(
        "With project and commit: print each read Dispatch recorded of a CI-results run of the project at that commit in place of the results, newest first. Does not go with check."
      )
      .optional(),
    at: z
      .string()
      .describe(
        `One commit of ${COMMIT_ID_RULE_WORDS}. It becomes the only thing every check is compared with. Where no pull request in scope is open, Dispatch may ask GitHub for missing merge times to order merged heads. In event mode the CI runs come from Dispatch's CI record; legacy mode can list runs from GitHub. Dispatch reads each eligible open pull request head or, with none open, the final head of the newest merged one. It also reads this commit wherever it heads an open or merged pull request of the issue, in ci_repo alone if the check names one. An agent result for an absent job can count only at its verified repository and commit. At a commit that heads none, the check reads not_derived_at and Dispatch reads no check run there. Where the issue holds no eligible head at all, the check reads no_head instead.`
      )
      .optional(),
    brief: z
      .boolean()
      .describe(
        "Cut each reading whose result stands at none of the compared commits to its first 200 characters. Every other reading prints whole."
      )
      .optional(),
    as_of: asOfArgument(
      z,
      "It reads the checks and results that Dispatch recorded by that time. It reads nothing from GitHub, so it leaves out what each check is compared with and where each commit stands. Name no --at with it. It goes with issue alone: Dispatch keeps no history of the results that CI jobs and its own reads of CI-results runs stored for the spec files.",
      { json: true }
    ),
    json: z
      .boolean()
      .describe(
        'Print the full results response as JSON. With issue, this ignores brief and sends the "Left out at <time>:" notice for a historical read to standard error. With project, this prints the results array where each stored result is an in-toto statement, or with reads the run_reads array (or the one-line notice when Dispatch answered no run_reads).'
      )
      .optional(),
  }),
  validation: {
    check: (value) => resultsProblem(value) === undefined,
    message: RESULTS_OWNER_RULE,
    refusal: (value) => resultsProblem(value) ?? RESULTS_OWNER_RULE,
  },
} as const satisfies DispatchToolSpec;
