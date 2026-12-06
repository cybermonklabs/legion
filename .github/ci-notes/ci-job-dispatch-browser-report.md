# Notes for the report jobs of the browser suite

This note holds the text that stood in `.github/ci-notes/ci.md` on `dispatch-browser-report`,
`dispatch-browser-pr-report` and `dispatch-references-report`, the three report jobs of
`.github/workflows/ci.yaml`, in its own words, where "this file" is that workflow. Those three
jobs and the report job of `.github/workflows/dispatch-browser-nightly.yaml` share this one note.

## The jobs

dispatch-browser-report, dispatch-browser-pr-report and dispatch-references-report: one beside
each call of .github/workflows/dispatch-browser.yaml here, each needing `changes` and its call,
as dispatch-browser-nightly.yaml's dispatch-browser-report needs its own call. Each merges its call's
blob reports and runs the four readings of them through .github/actions/dispatch-browser-report,
given the call's id, and posts no check. No job of the called file joins the legs' reports any
more: each leg checks its own output and compares the shard legs' row ids, and every job of it
ends with the ci-ok report step
(.github/ci-notes/dispatch-browser.md#what-the-report-action-and-its-jobs-report-and-why-no-verdict-waits-for-them).

Outside ci-ok's accounting. CI_OK_EXEMPT names all three, no job ci-ok needs, directly or through
`needs:`, needs any of them, and none carries the ci-ok report step, which check-ci-filters.sh
refuses on an exempt job. The verdict on the browser suite is the calls' results, which ci-ok
judges, and each job of a call posts its own failure on a merge group it decides. A report ci-ok
waited for would hold the verdict for a reading, and a refused download of the blobs, or a merge
that fails, would fail a run whose every row passed. A red report job is a reading for the author
and the reviewer, and blocks nothing.

Their `if:` is the form of Decision 13 of dispatch://INFRA-7843
(dispatch://INFRA-7843/comment/5e85decb-6bcf-4c0d-8a95-cc601d706d3e), four terms. `!cancelled()`
runs the report after the call whatever the call concluded, a failed call most of all, and not
after a cancelled run, for the reason
.github/ci-notes/dispatch-browser.md#what-the-report-action-and-its-jobs-report-and-why-no-verdict-waits-for-them
gives against `always()`. The dispatch term with the job's own id is its start gate on a dispatch:
there it starts only after `changes` succeeded, and on a request only when the request's closure
names the report job, so a request of the call alone runs no report; the caller's flag cannot be
that gate, since a request of the call turns it on. `!cancelled()` is a status function, so with it
alone a job whose need was skipped still runs; `needs.<caller>.result != 'skipped'` keeps a report
off a call that did not run, such as dispatch-browser on an ordinary pull request or
dispatch-browser-pr on a merge group, and off every dispatch whose call was skipped, the release
comparison among them. check-ci-filters.sh's rule 29 refuses each of the three without either
term: a request may name each of their calls. The merge-group attempt term
is the one check-ci-filters.sh's rule 12 holds every job of ci.yaml to. The nightly's report job
carries `!cancelled()` and the skip guard alone, since neither a merge group nor a request runs
that file.

The report is best effort under a cancelled run, as
.github/ci-notes/dispatch-browser.md#what-the-report-action-and-its-jobs-report-and-why-no-verdict-waits-for-them
says (dispatch://INFRA-7837/comment/47266b7b-d57a-40aa-90b9-64407a24b076).

Their permissions are `contents: read`, for the checkout and the pinned tools setup-bun downloads,
and `actions: read`, for the step "Read this run's jobs" alone: the action's download of the
legs' blob reports passes no `github-token`, so it reads them through the runner's artifact
service and not the API (.github/scripts/dispatch-browser-run-reads.sh's head says how).
No `checks: write`: a report job posts no check. They run on arm64, as the job that made the
report before did
(.github/ci-notes/dispatch-browser.md#why-the-report-jobs-run-on-arm64).

Three steps each. The checkout; "Read this run's jobs", which runs
.github/scripts/dispatch-browser-run-reads.sh's jobs mode for the caller and writes
$RUNNER_TEMP/jobs.json, which readings one and three read; and the report action, given the
caller's id. The jobs read is a step of the job and not of the action, so the jobs API lists it
among the job's steps, which do not show the steps inside a composite action. Its
`timeout-minutes` and STEP_TIMEOUT_MINUTES are 4, which
.github/ci-notes/dispatch-browser.md#the-report-jobs-measured-steps-and-their-budget derives. The
action's step carries `if: ${{ !cancelled() }}`: a step with no condition runs on `success()`
alone, so a refused jobs read would skip the whole report, where with it the download, the merge
and the upload still run and readings one and three name that step. Each job's `timeout-minutes`
and JOB_TIMEOUT_MINUTES are 5, which check-workflow-files.sh holds equal:
.github/ci-notes/dispatch-browser.md#the-report-jobs-measured-steps-and-their-budget derives them,
240 + 40 = 280 s at the next whole minute above.

The setup of Bun and the frozen install are the action's first two steps, and not steps of each
job, for the bytes of this file: check-workflow-files.sh holds it to 64,000, and three copies of
two steps here cost what one copy costs in the action, with each job held to one comment line, so
every figure above is written here and not in ci.yaml
(dispatch://INFRA-7837/comment/00b237d4-a933-4356-8eb4-3c6f3a1a4da6). The merge of the blobs
(`bunx playwright merge-reports`), reading one's call of packages/dispatch/e2e/tools/leg-rows.ts
and reading three's per-leg merge need them, so they come before the download, each under
`!cancelled()` as the action's other steps are, so a refused jobs read skips neither. The steps are
an action and not a reusable workflow because a reusable workflow would be one more of the unique
reusable workflows that .github/workflows/large-pr-lanes.yaml reaches through ci.yaml, which
check-workflow-files.sh's rule 5 holds to 46.
