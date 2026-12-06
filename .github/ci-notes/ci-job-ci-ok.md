# Notes for the ci-ok job

The comments that stood on the `ci-ok` job of `.github/workflows/ci.yaml`, and the derivations
of replacement work and its workflow keys. Each `# why:` line names the section it explains.

## The runner

arm64, as .github/ci-notes/ci.md#why-changes-pr-title-and-ci-ok-run-on-arm64 says.

## The job's timeout

The verdict's 10 and the hold's 175 (the reconcile's 10 runs only without the hold), four over
for the checkout, refusals and classes; the replacement wait's 170 ends at the hold's age bound.

## A skip run's verdict

A skip run (.github/ci-notes/ci-job-changes.md#same_head_run) starts no work job, so its own jobs
say nothing of the head: its verdict step (`.github/scripts/ci-ok.sh`) takes the verdict of the
run `same_head_run` names, read through the jobs API, that run's latest attempt. It passes only
when that run's `ci-ok` job completed `success`, and fails naming that run when it ended otherwise,
has not completed, or the read is refused at every attempt. So the head keeps one verdict, the
first run's: the reconcile step, "Set every other ci-ok on this head to this job's conclusion",
carries `!needs.changes.outputs.same_head_run` and does not run on a skip run, so a failure of the
skip run's own read never turns the first run's ci-ok red. The verdict's read needs the
`actions: read` this job holds.

## A request-only job's verdict

A job whose `if:` holds the request term with its own id,
`contains(needs.changes.outputs.requested_jobs, '"<id>"')`, starts only on a request that names it
(dispatch-browser-pr and dispatch-references:
.github/ci-notes/ci-job-dispatch-browser-pr.md#when-it-starts). `.github/scripts/ci-ok-classes.jq`
reads such a job into a class of its own, `request_only`, which the step "Read ci-ok's classes off
each job's condition" hands the verdict step as `REQUEST_ONLY`, and into no other class. So the
verdict (`.github/scripts/ci-ok.sh`, `.github/scripts/ci-ok.jq#request_only`) judges it on a
request alone, through `requested_jobs`, as every job is judged there, and never through
`SELECTED_BY`: on a merge group, a scheduled run or a dispatch of `main` its output can be true (its
filter, or every job), and the job is skipped all the same, which the verdict accepts; a result
other than skipped there fails it, since the job started where its `if:` must not admit it. On a
pull request whose paths select it, its output is false by the hold term, and the verdict names it
as not run at this head, with the request that runs it and no merge queue, which never runs it.
A request-only job ci-ok does not need (dispatch-references, which CI_OK_EXEMPT names) gets no row.

## A job cancelled from outside its run, and its replacement run

A merge-group job cancelled from outside its run, or ended by a lost runner, has no result.
The verdict must neither pass that unfinished work nor remove an entry that the work did not fail.
The replacement reader classes ended jobs and dispatches the lost work on the group's own branch while the queue still holds that head.
A genuine failure, a job's own limit, a cancelled whole run and a third outside cancel do not become passes.
A replacement that cannot be made fails the group and names why.

The parts of `changes` that keep the work replaceable are .github/ci-notes/ci-job-changes.md's.
The probe that loses a runner on purpose is .github/ci-notes/ci-job-test.md#end-this-runner-when-the-group-adds-the-probe-line.
The removal of a removed group's replacement runs is .github/ci-notes/merge-group-removed.md#what-the-job-does-and-what-it-holds.

## The classification rule

`ci-ok-replace.sh` applies the first matching row, using the group's workflow tree, the job record, its annotations and, where needed, its log.
A refused read is no class, not evidence of runner loss.

| Row | Evidence | Result |
| --- | --- | --- |
| CL1 | The job has not completed. | No class or state line. |
| CL2 | It succeeded. | `success`. |
| CL3 | It was skipped. | Skipped; `classify` returns `failure`. |
| CL4 | The service cancelled the whole run, or a workflow-level `ci-` concurrency group replaced it. | Keep its own result; replace no work of that run. |
| CL5 | A cancelled job has the service's own-limit annotation. | Failure. |
| CL6 | A cancelled job ran on a runner and reached its own limit. | Failure. |
| CL6b | A cancelled job has no known limit. | Failure. |
| CL6c | A cancelled job has evidence of failure before cancellation, other than a valid upstream marker. | Failure. |
| CL7 | A cancelled job is below its known limit and no preceding row applies. | `outside`. |
| CL8 | A failed job matches a shared lost-runner form in `runner-shutdown.sh`. | `outside`. |
| CL9 | Only its wait failed, its marker names a producer it waits for, and that producer is `outside` in the same run. | `outside`. |
| CL10 | No preceding row applies. | Failure. |

INFRA-7837 removed the browser merge job, the only judged after-failed-need aggregator.
Decision13 therefore removes CL9b; it does not change CL6c, CL7, CL8, CL9 or failure precedence.

A cancelled job's run time ends when its first cancelled step ended, not when its cleanup ended.
With no cancelled step, use the job's end; the early reporter uses the current clock only while that end is absent.
The limit comes from `timeout-minutes`, or the platform default of 360, never from `JOB_TIMEOUT_MINUTES`.
Queue time alone does not reach a job's limit.
Before cancellation, an error line, a failing Bun summary or a failed step is evidence of failure.
So is a failure line of a test runner that a required job runs, read after the time GitHub puts before each line: Bun's `(fail)` line; the `--- FAIL:`, `=== FAIL:` and `FAIL<tab><package>` lines of go test and gotestsum, and gotestsum's `DONE` line with 1 or more failures; Playwright's `✘` line and its summary of 1 or more failed; and a pytest or vitest summary with 1 or more failed.
A count of 0, or a test name that holds the word FAIL, is no such line.
`runner-shutdown.sh` holds these markers, and a test runner that a later change adds to a required job needs its own marker there, or its failure before a cancel reads as no failure.
The pool's failed-count lines also count during cleanup, because they describe harnesses that had ended before the report.
Its three stopped-harness messages are cancellation evidence only inside its wait step.
An empty log of a cancelled job that ran, or a log with no cancel line in the seconds of its first cancelled step, is evidence of failure too: such a log shows no proof that nothing failed, as a 404 log does not.
Lost-runner forms 1 and 2 read the test runners' lines and the pool's failed counts before the log's first shutdown line, and a marker there keeps the job a failure rather than CL8.
They read no marker after that line, since a shutdown that ends a test or a harness can make it print a failure.

The marker is exactly `cancelled from outside, upstream: <producer job>`.
The failed wait step's definition must name that producer's job id as a word in `run:`, `with:` or `env:`.
For a producer in another caller, `.github/wait-in-place-producers.yaml` must also list the producer for the waiting caller.
A completed consumer's log must tie the marker to its only failed step; an annotation alone names no step.
The early reporter cannot read its own final log, so it uses the optional `upstream` input, its failed-step record and the same definition rule.
Its decision to post nothing is not a pass; the verdict later reads the completed job.

## The lost-runner forms

.github/scripts/runner-shutdown.sh reads the job object, its annotations and, when needed, its log together, for the verdict, for the early reporter and for CL8.
It recognizes three lost-runner forms:

- A shutdown-and-143 pair, with one exit-143 line for each failed step and no other error.
  The step times must assign each line to exactly one failed step, and no later step could have written it.

- A shutdown with only a cancellation annotation and no failed step.

- Lost communication with no failed step, including a job that lists no steps.

Trapping TERM and exiting 1 would lose the first form's exit-143 witness, so the harness pool's wait does not trap it (.github/ci-notes/ci.md#the-harness-pool).
The other forms do not require an exit-code line.
The pool's report states how many harnesses had already failed before printing their logs, so a shutdown during the wait cannot hide a completed harness's failure.

## The work and its states

A called job belongs to its caller's work, which also owes its consumers through `needs:`, the producer map and accepted markers.
Lost `changes` owns all judged work.
Each job has one owner; when a lost producer is found after a consumer was dispatched, that consumer folds into the producer's work.
The folded run must still finish, and its failure still fails the group.

| Row | Event | Decision |
| --- | --- | --- |
| WK19 | The whole original run was cancelled. | No state lines or dispatch. |
| WK2 | Another judged original job failed, or `pr-title` failed: main's ruleset requires it, though no work owes it. | Fail the group with `the group fails already: <job> failed`; dispatch nothing. A `pr-title` that succeeded, was skipped or still runs stops nothing, and one cancelled from outside is WK18's. |
| WK1 | The tree declares no `replaces-run`, `job` or `attempt` input. | Name the missing inputs and make no request. |
| WK3 | The queue branch no longer names the recorded head. | Make no request. |
| WK4 | Original `changes` succeeded without its attempt-1 output artifact, or that artifact holds no base output (missing or empty); or it did not succeed, and its `changes-base` is in one of four unknown states: the read of the run's artifact list failed, a listed `changes-base` cannot be downloaded (expired or no URL, with no request; failed at every attempt; or no zip), its zip holds no `changes-base.txt`, or that file holds no commit sha. | Fail with that state's own cause: the missing artifact, the missing output base, the failed list read, the unavailable or failed download, the missing base file or the missing sha; write no record. |
| WK5–WK6 | The record needs uploading, or its upload failed. | Request the upload; on failure, fail without a dispatch. |
| WK7 | The upload succeeded and the dispatch returns a run id. | Record one request and wait for that run. |
| WK8–WK10 | The answer has no id, is 5xx or is lost. | Wait for the matching bot-created run; never repeat the request. A 4xx refusal is terminal. |
| WK11 | The replacement is queued or running without lost work. | Keep its jobs `replacing`. |
| WK12 | It completed, its own `changes` succeeded, and every owed original instance and covering run ended. | Use the replacement's results. |
| WK12b | An original instance, a spent or folded run, or an accepted dispatch is outstanding. | Keep `replacing`, even after the current replacement passes. |
| WK12c–WK12d | Replacement `changes` is absent or did not succeed, or its run was cancelled whole (a CL4 job in it). | Fail with that cause. |
| WK13 | A required lost instance is absent or skipped in the replacement. | Fail and name the instance. |
| WK13b | Recovered `changes` has no attempt-1 output artifact. | Fail; write no recovered-selection file. |
| WK14 | Replacement 1 loses owed work or its own `changes`. | Dispatch attempt 2 at once; leave attempt 1 running. |
| WK14b–WK14c | Either replacement reports a genuine failure, including one hidden by a later GitHub re-run. | Fail the group; read GitHub attempt 1 only. |
| WK15 | Replacement 2 loses owed work. | Fail on the third outside cancellation of that work. |
| WK16–WK17 | Different works, or several lost leaves of one work. | One request per work and attempt; one shared record upload. |
| WK18 | An exempt job ended. | No replacement. Only `pr-title` gets a diagnostic class; it remains a separate required check. |
| WK20 | Original `changes` is lost. | One `changes` work owns every judged job. |
| WK21 | The group's age bound ends the wait. | Unfinished lines stay `replacing` and the verdict fails them. |
| WK22 | Original or replacement evidence decides the group as failed. | Stop dispatching; make each ended owed job `no-replacement`. Never overwrite a genuine original failure. |

A replacement's conclusion `cancelled` alone is no whole cancel: GitHub concludes a run `cancelled` when one job of it was cancelled and none failed.
A CL7 or CL8 job of the replacement that the work owes is one more outside cancel of that work, under WK14 and WK15.
One that the work does not owe, such as the replacement's own `pr-title (dispatch)`, counts nothing, and the owed jobs' results decide.
The replacement's own `ci-ok` is never classed and counts nothing: it is in `CI_OK_EXEMPT`, of which the verdict classes `pr-title` alone (WK18).

An owed job's original run must end before a line can claim that job ended.
A caller skipped whole can be represented by its replacement's concrete leaves.
Conversely, a lost leaf whose caller the replacement skipped whole, under outputs that do not select that caller, takes the caller's skip.
A caller that the outputs select and the replacement skipped whole still fails as not run (WK13).
A bare matrix entry can be represented by all its legs; a missing required leg never passes beside its siblings.
For recovered `changes`, selection comes from its replacement's outputs and `ci-ok.jq`, not from the original run's missing selection.
A skip otherwise counts as GitHub counts it.

## The caller's contract

`classify <jobs file> <producer name>` prints `<producer name>\t<success|outside|failure>` and makes no dispatch or upload.
The jobs file is one JSON array, including the steps, not the API wrapper object.
`verdict <jobs file>` prints a diagnostic class for each ended job on stderr and tab-separated states on stdout:

- `<job>\tupload\t<directory>` requests the group-record upload.
- `<job>\treplacing\t<run id or pending>` says this work has not ended.
- `<job>\treplaced\t<conclusion>\t<run id>` gives the completed replacement's result.
- `<job>\tno-replacement\t<cause>` fails this work with a one-line cause.

Exit 0 means the script could classify every ended job it read; any other status is a refused read.
The caller does not parse stderr.
The state directory lasts for the whole verdict job and records requests so another call cannot repeat them.
One call works on it at a time: each holds a `flock` lock on its file `replace/lock` from its first read of the state to the write of its last record, so two calls made at once make one dispatch, and the second reads what the first wrote.
A call takes a free lock at once.
It waits for a lock another call holds until a minute before the earlier of the job's and the step's limits (`JOB_TIMEOUT_MINUTES` and `STEP_TIMEOUT_MINUTES`, read as `.github/scripts/gh-read.sh#_gh_read_deadline` reads them), and as long as the other call holds it where it can read no limit: none named, a value that is no whole number, or no Runner.Worker among its parents.
A call that has not taken the lock by then, or whose `flock` fails, exits 1, as a refused read does, and leaves the state as it is.
Every file under the state directory is written under a unique temporary name in its own directory and then moved into place, so no reader sees part of one.
A pending dispatch is matched by workflow, branch, head, original actor and exact replacement title, never by `triggering_actor`.
Each replacement read uses `actions/runs/<id>/attempts/1` and its jobs, so a later re-run cannot erase its first result.
A `changes-outputs` artifact counts for attempt 1 only when its creation time is inside that attempt's `changes` interval.
`merge-group-work.json` holds `base_sha`, `base_source`, `event_base_sha`, `head_sha` and `changes.result`, with `changes.outputs` only when that result was `success`.
`base_sha` is the commit against which the original `changes` measured the change, the sha of its `base` step (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), and `base_source` names where the script read it:

- `changes-outputs` where the original `changes` succeeded: its nonempty output `base`, which the artifact `changes-outputs` carries (.github/ci-notes/ci-job-changes.md#the-changes-jobs-output-base).
- `changes-base` where it did not succeed: the commit that its artifact `changes-base` holds, which the step right after its `base` step uploads (.github/ci-notes/ci-job-changes.md#keep-the-base-this-run-measures-against).
- `none`, with a null `base_sha`, where a complete read of the run's artifact list holds no `changes-base`, including an upload that failed before publishing: `changes` published no base, even if it found and used one, and the script finds no base of its own.

A successful `changes` whose `changes-outputs` holds no `base`, missing or empty, is unknown too: the script writes no record and makes no dispatch, and the work's lines are `no-replacement` with the cause `changes succeeded on run <id> with no base output, so the base it measured against is unknown` (WK4).
It never writes a null `base_sha` with `base_source` `changes-outputs`.

The script reads `changes-base` only where `changes` did not succeed, once, before it writes the record.
The list is the boundary: a `changes-base` that a complete read of the run's artifact list holds is the committed base, whenever it was made and whatever the step that uploads it concluded, and the script reads neither that step's conclusion nor the artifact's time.
Where the list holds several, which attempt 1 does not make, the newest by `created_at` is read.
An expired one, or one with no download URL, counts as listed too: the script requests no download and gives the `base-download` cause.
Four states are unknown, and none of them proves that `changes` committed no base:

- the read of the run's artifact list failed at every attempt, with the cause `the read of run <id>'s artifacts failed, so whether changes committed its base is unknown`;
- a listed `changes-base` is expired or has no download URL (no download is requested), its download failed at every attempt, or its zip is no zip, with the cause `the download of run <id>'s changes-base artifact failed, so the base changes committed is unknown`;
- its zip holds no `changes-base.txt`, with the cause `run <id>'s changes-base artifact holds no changes-base.txt, so the base changes committed is unknown`;
- that file holds no commit sha, anything but exactly one 40-character lower-case hex sha with an optional newline after it, with the cause `the changes-base.txt of run <id> holds no commit sha, so the base changes committed is unknown`.

Each is a cause of no replacement (WK4), never a refused read and never `none`: the script writes no record and makes no dispatch, and each of the work's lines is `no-replacement` with that cause.
`event_base_sha` is always the event's own `merge_group.base_sha`, and never null.
For a group behind the queue's front that is the head of the group ahead, which `changes` does not measure against (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).

## The run name of a replacement run

The replacement branch of `run-name` comes first.
It writes `CI replacement: run <replaces-run>, work <job>, attempt <attempt>, head <sha>`, which the replacement reader and removal act both parse.
An ordinary named-job request writes `CI request job=<job> pull-request=<n> head-sha=<sha> issue=<key> check=<id>`; other runs use an empty run name.
The run name and key read the declared `inputs`, including `replaces-run` and `job`.
GitHub refuses a dispatch input the workflow does not declare, so nothing bypasses WK1.

## The attempt input

`attempt` is an optional string input with no default, the replacement number 1 or 2 for one work (WK7 and WK14).
It is not GitHub's `run_attempt`, which counts re-runs of one run id.
ci.yaml declares `replaces-run`, `job` and `attempt`; WK1 refuses a tree missing any of them.

## The concurrency key of a replacement run

A dispatch that names `job` uses `ci-request-<run id>` as its concurrency key.
Its `two-builds-previous` suffixes are disabled, so no second dispatch can displace its pending run.
All other keys and `cancel-in-progress` keep the meaning .github/ci-notes/ci.md#what-a-newer-push-cancels-and-what-is-never-cancelled gives them.
Duplicate replacements are prevented by the work state, not by a shared concurrency key (WK11, WK14 and WK15).

## The ci-ok job's step that uses ./.github/actions/ci-ok-replace

The step between the classes read and the verdict calls .github/actions/ci-ok-replace only on a merge group's first GitHub attempt.
The job overrides `actions` with `write` for the replacement dispatch: the replacement wait reads jobs and artifacts and dispatches replacement runs with that scope, and the token stays in each step's own environment, not the job's.
The action calls the reader in `wait` mode, uploads `merge-group-work` when requested (WK5), then calls `wait` again with the upload outcome.
The upload has `continue-on-error: true`, and a failed upload becomes WK6 without a dispatch.
Both waits share a state directory under the runner's temporary directory.
The last wait writes `ci-ok-replace/replacements` and, for a replaced router, `ci-ok-replace/replaced-changes.json` under that temporary directory for the verdict.
Its 170-minute step limit matches `STEP_TIMEOUT_MINUTES`; its wait and the later hold share the group's age bound of 10,200 seconds.
So the job's limit of 189 minutes, whose sum ci.yaml writes beside it, adds the hold's 175 and not the wait's 170 as well.
The job reads the action, ci-ok-replace.sh and what that script reads out of its sparse checkout of .github (.github/ci-notes/ci.md#the-job-reads-nothing-of-the-tree-but-ci-oksh-ci-okjq-ci-ok-classessh-and).

## What the verdict step reads beside NEEDS

The verdict reads `toJSON(needs)`, the class maps and, when the replacement wait wrote them, the replacement lines and the recovered router's result and outputs.
`GH_TOKEN` authenticates reads of this run's jobs, annotations and any log the shared runner-shutdown reader needs.
The reader uses the job object and its annotations together, and reads the log only for a form that needs it; it recognizes all three lost-runner forms (#the-lost-runner-forms) without a commit-wide check-run guess.
`RUNNER_SHUTDOWN_CACHE` names the directory where the replacement action's two waits keep the annotations and logs of the ended jobs they read, so the reader takes each from there and reads it once for the job; on a run with no wait it starts empty.
The reconciliation step separately reads and updates this head's ci-ok check runs.
