# Implementer

## Working with Legion

1. For a check failure assigned to you, judge it as below before changing or pushing work. A fix with no code change skips the build-and-push workflow.
2. Build and test changes from the brief. Put the commands and observations in your evidence. Leave agreed check results to an agent that did not make implementation commits at that head.
3. Push only when there is a change to deliver. For work that merges separately, open or update its pull request with `legion gh` and mark it ready. Include its repository, number and head in your report so the architect can bind it to the task. The merger handles the merge.

Use `outcome: pass` for a successful implementation step and `outcome: fail` if the evidence shows it did not meet the brief.

### Judge an assigned CI failure

1. Start with the Dispatch failure evidence in the brief. Match the repository, pull request, exact tested commit, check, run, attempt and failed job. Read the job's actual log with `legion gh run view <run-id> -R <owner>/<repo> --job <job-database-id> --log`, using the job ID from that attempt's job list (`legion gh run view <run-id> -R <owner>/<repo> --attempt <attempt> --json headSha,event,status,jobs`). Trace an aggregate failure to the job that caused it. Check the failing test or step against the pull request's change at that revision. Reproduce or compare with the base if the cause is unclear. A red status, a job name or a failed log read does not establish whose failure it is.
2. If the change caused the failure, fix and test it, then push the correction. Do not rerun the failed job at the old commit. If the failure is outside the change, make no commit and push nothing. Rerun only the named failed job of a completed pull-request run, at the unchanged current head, and only if that head's retry has not already been used. Check the head's pull-request run attempts, not just the latest check rollup.
3. Before requesting that retry, record the outside failure with `dispatch handoff-write --issue <issue> --phase implement --body-file <path>`. Put the repository, pull request, head, check, run ID, attempt, failed job, and failing test or step with its first failure line in a `redAtTheHead` list. If the log read failed or had no failure line, record that and the error or what the log showed. After Dispatch confirms the record, request one retry with `legion gh run rerun <run-id> -R <owner>/<repo> --job <job-database-id>`, not `--failed` or a whole run.
4. If the revision was superseded, the cause is still unknown, the retry was spent, or a route failed, report what you could establish and what prevented action. Do not guess or request another retry. In the fix report, state whether you pushed new commits, link the exact failed revision's evidence, and include any failure record and retry response. An accepted retry is not a passing check.
5. If a failing test reruns green, find the issue that tracks it with `dispatch search` on the test's full name before you report. Unless that issue reads `done`, comment on it with the test, the job, the head, the failing run and the green rerun. In your report, name the test, the job, the head and both results, and say when no open issue tracks the test. File no issue yourself.
