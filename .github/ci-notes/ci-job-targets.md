# Notes for the targets job

The `targets` job of `.github/workflows/ci.yaml` validates the route, selects tests from the Bazel graph and uploads `ci-targets` for the test legs and the verdict.
It does not choose jobs through outputs: each job reads the event and dispatch inputs directly in its `if:`.
A refusal fails `targets`, so jobs that need it cannot start and `ci-ok` fails.
The validator exposes its already-written route as a step output for `targets`' own graph-check condition; no job admission condition reads it.

## The intermediate job layout

The workflow has nine job definitions and an 18-job leg-level aggregate-verdict path, plus the independent `private-names` check.
This is an intermediate layout, not the final layout of at most ten jobs.
The graph-selected test jobs are `test-arm64` (three legs), `test-x86_64` (two) and `test-browser` (two).
The native callers `envoy-go-legs` and `envoy-go-race-docs` remain temporarily: five unit legs and three document-service race legs, with only race-docs leg 3 admitted on a pull request.
The other jobs are `targets`, `pr-title`, `private-names` and `ci-ok`.
`pr-title` holds the pull-request quality report as well as the text check; `targets` neither produces nor waits for that report.
The two native calls are not evidence that the native-to-Bazel port is complete.

A new test joins CI through its Bazel target and declared inputs, not a job catalog, configuration manifest, path filter or label.
The [test guide](../../docs/solutions/github/join-a-job-to-the-ci-router.md) gives the required declarations.

## Routes and events

`.github/scripts/ci-route.sh` validates the event, ref, actor and dispatch inputs before any other work.
Its `WORK_JOBS`, `TRAIN_PREFIX` and `TRAIN_ACTORS` declarations define the named jobs and authorized train dispatches.

| Route | Trigger | Selected population |
| --- | --- | --- |
| `pull_request` | Pull request | Impacted tests, except `slow` and `merge-group-placement` |
| `group` | Merge group or authorized train dispatch | Every required test, including `slow` and `merge-group-placement`, except `merge-group-excluded`; the test cache answers the tests the change did not touch |
| `full` | Schedule or unnamed dispatch of main | Every eligible test; a dispatch, unlike the schedule, excludes `merge-group-excluded` |
| `release` | Off-main dispatch naming only `two-builds-previous` | `release-comparison` tests, all in `test-x86_64` |
| `named` | Dispatch naming a work job | That class's whole eligible population, including `slow` and `merge-group-placement`; a native caller selects no Bazel tests |

Every route excludes `native-envoy-go` targets because a retained native caller runs every test they contain.
No route selects `ci-inner` tests directly: their wrappers run them.
The ask-card exclusions use these existing routes; they add no route.
Ask-card runs on a reached pull-request selection, scheduled full and named `test-x86_64`, but not a merge group, train or manual-main full dispatch.

There are no workflow-level path filters: every change starts the workflow and the graph selects its tests.
An edit of a pull request's title or body is checked by pr-title.yaml without rerunning CI.
There is no push trigger because the merge queue tests the tree it merges.
The bypass checker dispatches main with `migration-base` when a push has no passing merge-group verdict.
The daily schedule tests main's tip, including tests no recent change reached, and runs the daily cache comparison.
A schedule uses `ci-schedule-<run id>` as its concurrency group so it cannot replace a pending bypass dispatch at the same commit.

An off-main dispatch must name a work job or `two-builds-previous`, unless it is an authorized train.
`gh workflow run ci.yaml --ref <branch> -f job=test-x86_64 -f fresh=true` runs that complete class with `--nocache_test_results`.
This changes test-cache reuse, not selection or route.
A dispatch that names a job or release comparison has no aggregate `ci-ok` verdict.
Release and named runs are evidence for that workload, not full CI passes; running the graph checks changes neither population.

## Graph selection and partitioning

`.github/scripts/ci-targets/targets.py#select` queries tests in the impacted universe on pull requests, and `//...` on every other route.
A merge group and the train request every required test, and Bazel's test cache answers the tests the change did not touch (root R6), so bazel-diff serves pull requests alone.
The impacted universe comes from bazel-diff over the base and head, each hashed in the current run.
A base with no MODULE.bazel or a different .bazelversion uses `//...` instead.

A change to a file that a run of ci.yaml executes also selects `//...` on a pull request.
Those files are not inputs of the individual tests, so ordinary graph reach cannot select from them.
`bazel run //tools/bazelci/cmd/ci-executed` prints them from `tools/bazelci/repositoryinputs/executed.go#ExecutedByCI`: ci.yaml's local calls and the scripts those steps execute, transitively, the files those steps read, and the Bazel tools they run; comments, messages and step names do not count.
`.github/scripts/ci-targets/targets.py#execution_inputs` adds the source and BUILD files of those tools, from the deps of their labels.
Another workflow, action or script selects only tests whose inputs declare it.
Bazel's test cache still decides whether a selected test executes.

Tags choose machine classes: `browser` first, then `x86_64` without `browser`, otherwise arm64.
Class selection precedes partitioning, which changes where a test runs, never whether it runs.
With `.github/ci/test-times.json`, longest-processing-time packing uses each test's `pack_s`.
A selected test with no row still runs: its estimate is the selected job's nearest-rank 90th percentile, or the whole table's where the job has no measured test, or 60 seconds where the table has no measurements.
The `targets` job names every such test in a notice.
Without the table, sorted labels are dealt to the fixed legs in turn, each estimated at 60 seconds and named in a notice.
The table records the runs its measurements came from; `bazel run //tools/bazelci/cmd/test-times -- table` writes it from leg artifacts. It is committed deliberately; there is no scheduled writer.
Each test leg logs its predicted serial test work, its actual uncached test-attempt work from the build-event file, and the ordinary Bazel command's wall time separately. Cached attempts contribute no executed work, and tests may run in parallel, so neither number is a prediction of wall time.

The selector writes `parts/<job>-<leg>.txt`, `selection.json`, `browser-expected.json` and `base.txt` into `ci-targets`.
The manifest records the run, attempt, head, route, completeness and each leg's exact labels.
The browser file records each selected browser target's lane and shard or project identity.
Per-leg preparation facts describe the required Bun checkout, Playwright data, user namespaces and `daily-compare` set.
The sole job output, `timeouts`, is read only by each leg's `timeout-minutes`, never by a condition.
A measured family limit includes setup, and a longer target deadline plus setup raises that leg's limit within GitHub's cap.

## Slow tests and placements

Pull requests run the fast checks and merge groups run the slow ones.
A test whose pull-request 90th percentile is above 600 seconds is `slow`: it runs in merge groups, not on pull requests.
That is its placement, not a stopgap: `slow` names no fix issue and does not expire.
Its table row must carry `slow: true` with the readings it was measured at while it still ran on pull requests: a `pr_p90_s` above 600 seconds, the source `pr_runs` and `pr_samples`, which the row keeps as evidence.
`.github/scripts/ci-targets/targets.py#check_slow` refuses a `slow` tag whose row is not slow, a slow row whose test lacks the tag, a slow row missing that evidence, and a `pull_request` row read above 600 seconds that is not slow.

A row may become slow at any time from its pull-request readings: the change that marks it adds the tag and sets the row's `slow` together.
`bazel run //tools/bazelci/cmd/test-times -- table` marks every `pull_request` row read above 600 seconds slow, in the first table and in every later one, and keeps each slow row of the table it follows with its readings, since a slow test runs on no pull request and gets no new sample.
Making a slow test fast moves it back: that change brings readings at or under 600 seconds, sets the row's `slow` to false and removes the tag together.
A `pre-cut` row has no pull-request readings of its own: its `pr_p90_s` is its work's owners' reading from before the cut.
It is slow only when every prior owner was kept off pull requests at a qualifying reading and the target's own uncached `pack_s` exceeds 600 seconds.
Before the first table, no test may carry `slow`; reached tests run on the draft and supply measurements.
A pull-request sample must come from a completed success or failure leg in the current job form, not a cancellation, timeout or skipped job.

`merge-group-placement` is not a measured slow placement and needs no table row evidence.
It preserves the placement of the two-build work and the worker image build.
The real-cluster sandbox rigs that need a head-built image also keep their merge-group and daily placement.
Nine targets have that placement; `slow` and `merge-group-placement` together are refused.
The worker image is not a pull-request build; other image targets keep their own graph reach and any slow rows.

`graph-audit` marks a graph audit that `.github/scripts/graph-checks.sh` runs itself; no route puts it in a test population, so no leg's part holds one.
The repository-cache fill still fetches it, and no target carries it yet.

## The graph checks

Every admitted route runs `.github/scripts/graph-checks.sh` exactly once, using the same command and arguments.
The last step of `test-arm64` leg 3 runs it on `pull_request`, `group` and `full` routes, plus a dispatch naming `test-arm64`.
That placement runs after the leg's tests, beside the other legs, so the graph checks do not hold every leg back.
On `release` and dispatches naming `test-x86_64`, `test-browser`, `envoy-go-legs` or `envoy-go-race-docs`, no arm64 leg is admitted, so `targets` runs the command after selection and the slow-tag check instead.
The `targets` step reads the validator's route output and `inputs.job`, not another event selector.
Refused routes invoke no graph check.
A local caller runs the same command with no list of its own.
Both workflow placements read `ci-executed.json`, which `targets` wrote before its selection and keeps in the `ci-targets` artifact.
`.github/scripts/ci-route.test.sh` reuses every route and refusal fixture and the shared workflow-expression evaluator to check job admission, actual matrix rows and exactly one invocation in the correct job and leg.
Its controls remove or duplicate either placement, remove job and leg gates, omit merge-group admission, and duplicate the `targets` gate only on release; each changes the observed invocation list.
The command runs three checks, each to its end and each under its own ceiling, and fails when any fails:

- the image trigger check, `.github/scripts/check-image-trigger-paths.sh`, 600 seconds;
- the test inventory, `bazel/test-inventory.sh`, 120 seconds: every test file in a target, each wrapper's inner, and the lock inputs of the Bun tests;
- the graph-input audit, 600 seconds for `.github/scripts/graph_inputs.py` and then `.github/scripts/go_name_lists.py`.

`graph_inputs.py` reads what CI executes from `bazel run //tools/bazelci/cmd/ci-executed`, the same list the selection widens on, never from a catalog.
Its cases: every executed or read file is read by a test target; each test that reads a directory whole holds every file there; no ignored directory holds a tracked file; Bazel's version pin and rc file are inputs of every test and Bun's version pin of every Bun test, each pin an executed file names is an input of some test, and bazel-diff's go.work answer names its tests; and the tree aggregates are whole.
No CI step names a `.bazelrc` configuration other than `ci`, so no case holds the tag configurations to a reader.
A ceiling is a bound, not a measured time: a check past it is stopped and fails as incomplete, never given more time, and the command prints each check's seconds.

## The comparison base

The base is the commit the change merges onto, not an older branch-point commit and not the group ahead's head.
`targets` writes `.github/scripts/edited-migrations-base.sh`'s answer to `base.txt`: the checked-out merge commit's first parent on a pull request, main's merge base under a group, or the dispatch's `migration-base` or merge base with main.
The quality report's `pr-title` job runs that same writer independently over the same pull-request merge commit and reads its own `base.txt`.
It needs no selection artifact or job output; the report does not delay selection or the legs.
A main dispatch must supply `migration-base`.
The clone gate reads `inputs.migration-base` from the event payload as well, so a bypass run compares the pushed change's baseline with the commit before the push.
Each leg exports the result as `LEGION_BASE_SHA` and points origin/main there for tests that read that ref.
A group must check all entries from main through its head because the queue can merge preceding entries on that group's passing verdict.
The priority check and pr-title's payload reader use that same range through .github/scripts/merge-group-entries.sh.

`CI_COMPARISON_KIND=none` explicitly means there is no base.
`.github/scripts/edited-migrations-base.sh` alone writes it, in place of a commit, for a run outside GitHub Actions that names no event; `.github/scripts/ci-leg.sh` exports it in place of `LEGION_BASE_SHA` and refuses it in Actions, since a run of ci.yaml always has its base.
A run with a base carries no `CI_COMPARISON_KIND`.
`.github/scripts/with-legion-base.sh` runs its checker with the fact and no base variable, so the daemon API contract target, which inherits the fact, runs its head-only rules.
Supporting checkers run their head-only rules, report that they compared no base and do not fetch one.
They refuse any other value, or that fact together with an explicit base.

## Concurrency and check names

A newer pull-request push cancels the older run by pull-request number; tests-closed.yaml uses that same key when the pull request closes.
An off-main dispatch keys on its ref, named job and previous-build input and replaces an older dispatch of the same key.
A merge group or main dispatch keys on its commit and is not cancelled; scheduled runs have their own run-id key.
GitHub can still replace a pending run in the same concurrency group even when `cancel-in-progress` is false.

An off-main dispatch names its verdict `ci-ok (dispatch)`.
A dispatch starts no pr-title, since none of its steps checks anything there: a named job, a release comparison or the train starts only its route's jobs (a release comparison's dispatch, `targets` and `test-x86_64`); pr-title's name still gives a dispatch `pr-title (dispatch)`.
A dispatch runs on the branch head that a pull request also uses, so plain names would let a reader that takes check runs by name confuse the branch-tree result with the pull request's merge-tree result.
A main dispatch keeps the plain `ci-ok`: it is the bypass verdict on main's tip.
On a schedule pr-title is named `pr-title (schedule)` and checks no pull-request text.
On a draft pull request `pr-title` runs the quality report but skips text validation; a ready pull request validates its text before starting the report.
A skipped job's check is a pass, so the required-check name must not be attached to an event that checks nothing.
The independent private-names check keeps the [merge-group shape](private-names.md#why-the-job-has-a-check-name-of-its-own-and-skips-a-forks-pull-request) rather than joining the aggregate verdict.

## Reading a scheduled run's coverage

The daily full selection tests main's tip even when no recent change reached a target.
Download that run's `bazel-bep-*` artifacts, then run `bazel/coverage-list.py --from-bep <directory>` and `bazel/coverage-list.py --from-graph` at its head.
`bazel/coverage-list.py --compare <run-list> <head-list>` reports held, deleted and missing tests and fails on `MISSING`.
Its legacy-run reader remains for comparing records made before graph selection.

## Whole-graph checks and other targets steps

The slow-tag check asks about the whole graph, so it runs in `targets`, which already has a Bazel server; the graph checks use the exclusive placements described above.
Ordinary lint and harness checks are test targets instead.
The inventory holds every test file to a target and each `ci-inner` target to its wrapper.

The priority-conflicts step fails `targets` on a new conflict with an approved or queued `priority` pull request.
It does not fail on a conflict already present between that pull request and main.
The merge-group cancellation step reclaims replaced groups on their first attempt; the separate merge-group-removed workflow handles a group leaving without a replacement.
Changelog-fragment warnings remain a nonblocking step of `targets`.
The nonblocking [quality report](ci-job-lint.md#the-quality-report), its native Go-cache restore, Bun install, worktree, harness wait and artifact upload belong to `pr-title`, not selection.
`targets` retains host Go for the graph checks' `go list` on routes where it runs them.

`targets` uses `actions: write` for queue cancellation, `pull-requests: read` for priority conflicts and `contents: read` for checkout.
It uses arm64 because querying the graph does not need x86_64 and the runner pools queue separately.

## The selection and the verdict

The `ci-ok` job needs every other ci.yaml job except `private-names`, whose own check is separate.
It fails when `targets` fails or any needed job fails or is cancelled.
A skipped work job is accepted only with successful `targets`, so the skip came from its event condition rather than a failed selection.
A retained native caller's result aggregates its legs, including any failed or cancelled leg; race-docs legs excluded by their own event condition do not fail the caller.

Before judging job results, ci-ok downloads `ci-targets` and the `bazel-bep-test-browser-<leg>` artifacts.
Its browser row accounting matches `browser-expected.json` to the selected browser labels and requires exactly one record per expected target, with every owed blob and row list.
Missing, duplicate or unexpected records fail by name.
The final verdict runs under `always()` so a row-accounting failure is reported alongside job failures.
`ci-ok` is the job's own check in the correct workflow suite; no job of ci.yaml needs `checks: write`.
`contents: read` permits checkout and `actions: read` permits artifact downloads.
