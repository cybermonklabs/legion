# Notes for the targets job

The `targets` job of `.github/workflows/ci.yaml` validates the route, selects tests from the Bazel graph and uploads `ci-targets` for the test legs and the verdict.
It does not choose jobs through outputs: each job reads the event and dispatch inputs directly in its `if:`.
A refusal fails `targets`, so jobs that need it cannot start and `ci-ok` fails.
The validator exposes its already-written route as a step output for `targets`' own graph-check condition; no job admission condition reads it.

## The intermediate job layout

The workflow has nine job definitions. The graph-selected test jobs are `test-arm64`, `test-x86_64` and `test-browser`, each with the legs its selection needs, at most 12, 15 and 7 ([legs from the selection](#legs-from-the-selection)).
The native callers `envoy-go-legs` and `envoy-go-race-docs` remain temporarily: five unit legs and three document-service race legs, with only race-docs leg 3 admitted on a pull request.
The other jobs are `targets`, `pr-title`, `private-names` and `ci-ok`.
No job builds the listener image: `test-x86_64`'s image leg builds it for the tests that read it ([the listener image](ci-job-test-x86_64.md#the-listener-image)).
`pr-title` holds the pull-request quality report as well as the text check; `targets` neither produces nor waits for that report.
The two native calls are not evidence that the native-to-Bazel port is complete.

A new test joins CI through its Bazel target and declared inputs, not a job catalog, configuration manifest, path filter or label.
The [test guide](../../docs/solutions/github/join-a-job-to-the-ci-router.md) gives the required declarations.

## Routes and events

`.github/scripts/ci-route.sh` validates the event, ref, actor and dispatch inputs before any other work.
Its `WORK_JOBS`, `TRAIN_PREFIX`, `TRAIN_ACTORS` and `MERGE_BOT_PREFIXES` declarations define the named jobs, the authorized train dispatches and the refs the merge bot dispatches.

| Route | Trigger | Selected population |
| --- | --- | --- |
| `pull_request` | Ready pull request | Impacted tests, except those the test times measure above 600 s (unless tagged `merge-group-excluded`) and `merge-group-placement` |
| `group` | Merge group, authorized train dispatch, or the merge bot's dispatch | Every required test, including those measured above 600 s and `merge-group-placement`, except `merge-group-excluded`; the test cache answers the tests the change did not touch |
| `full` | Schedule or unnamed dispatch of main | Every eligible test; a dispatch, unlike the schedule, excludes `merge-group-excluded` |
| `release` | Off-main dispatch naming only `two-builds-previous` | `release-comparison` tests, all in `test-x86_64` |
| `named` | Dispatch naming a work job | That class's whole eligible population, including those measured above 600 s and `merge-group-placement`; a native caller selects no Bazel tests |

Every route excludes `native-envoy-go` targets because a retained native caller runs every test they contain.
No route selects `ci-inner` tests directly: their wrappers run them.
The ask-card exclusions use these existing routes; they add no route.
Ask-card runs on a reached pull-request selection, scheduled full and named `test-x86_64`, but not a merge group, train or manual-main full dispatch.
The pull-request and references browser shards follow the same exclusion; the full browser shards cover those rows on groups.

There are no workflow-level path filters: every change starts the workflow and the graph selects its tests.
A draft pull request skips `targets` and its dependent test jobs; `ci-ok` runs and fails rather than passing an untested draft.
An edit of a pull request's title or body is checked by pr-title.yaml without rerunning CI.
There is no push trigger because the merge queue tests the tree it merges.
The bypass checker dispatches main with `migration-base` when a push has no passing merge-group verdict.
The daily schedule tests main's tip, including tests no recent change reached, and runs the daily cache comparison.
A schedule uses `ci-schedule-<run id>` as its concurrency group so it cannot replace a pending bypass dispatch at the same commit.

An off-main dispatch must name a work job or `two-builds-previous`, unless it is an authorized train or the merge bot's dispatch.
The merge bot dispatches ci.yaml with `migration-base` and `merge-bot-intent` (a UUID), naming no job, on `refs/heads/automation/merge-bot/<UUIDv7>/<n>` (a staging) or on a merge group's `refs/heads/gh-readonly-queue/main/` branch (a final tree no staging tested).
ci-route.sh routes it as `group` on those refs alone, and refuses either input beside a job or `two-builds-previous`, or on any other ref.
A merge-bot dispatch that carries `merge-bot-intent` must also carry `merge-bot-staging: true`; ci-route.sh refuses one that does not.
The run's title is `merge-bot check <intent>`, which the bot binds its run by; every other run's `run-name` evaluates to nothing, so GitHub gives it the event's own title.
The run is a merge group of the bot's: `private-names (dispatch)` runs on its first attempt, ci-ok refuses its re-run attempts, its legs check the merged registry range, and its concurrency group is its own, never cancelled.
The queue's own merge group on `gh-readonly-queue/main/` still arrives as a `merge_group` event and routes as before.
`gh workflow run ci.yaml --ref <branch> -f job=test-x86_64 -f fresh=true` runs that complete class with `--nocache_test_results`.
This changes test-cache reuse, not selection or route.
A dispatch that names a job or release comparison has no aggregate `ci-ok` verdict.
Release and named runs are evidence for that workload, not full CI passes; running the graph checks changes neither population.

## Graph selection and partitioning

`.github/scripts/ci-targets/targets.py#select` queries tests in the impacted universe on pull requests, and `//...` on every other route.
A merge group, the train and the merge bot's dispatch request every required test, and Bazel's test cache answers the tests the change did not touch (root R6), so bazel-diff serves pull requests alone.
The impacted universe comes from bazel-diff over the base and head, each hashed in the current run.
A base with no MODULE.bazel or a different .bazelversion uses `//...` instead.
On a pull request an empty answer is UNKNOWN, not green: every tracked file is data of a `//:tree` check, so a change always reaches a test.
The selector refuses an impacted file whose lines name no target of this repository, and a change between the base and the head whose impacted targets hold no test; a pull request with no change selects nothing and passes.

A change to a file that a run of ci.yaml executes also selects `//...` on a pull request.
Those files are not inputs of the individual tests, so ordinary graph reach cannot select from them.
`bazel run //tools/bazelci/cmd/ci-executed` prints them from `tools/bazelci/repositoryinputs/executed.go#ExecutedByCI`: ci.yaml's local calls and the scripts those steps execute, transitively, the files those steps read, and the Bazel tools they run; comments, messages and step names do not count.
`.github/scripts/ci-targets/targets.py#execution_inputs` adds the source and BUILD files of those tools, from the deps of their labels.
Another workflow, action or script selects only tests whose inputs declare it.
Bazel's test cache still decides whether a selected test executes.

Tags choose machine classes: `browser` first, then `x86_64` without `browser`, otherwise arm64.
Class selection precedes partitioning, which changes where a test runs, never whether it runs.
One placement precedes the packing: where the selection holds a reader of the listener image, every reader goes to `test-x86_64`'s last leg, the image leg, which builds the image for them, and the class's other tests pack into the legs before it; with no reader there is no image leg ([the listener image](ci-job-test-x86_64.md#the-listener-image)).
With the [test times](#test-times), longest-processing-time packing uses each test's `uncached_seconds`, the median of its recent executed test-attempt times.
A selected test with no row still runs: its estimate is the selected job's nearest-rank 90th percentile, or the whole table's where the job has no measured test, or 60 seconds where the table has no measurements.
The `targets` job names every such test in a notice.
Without test times, each test is estimated at its `deadline:` tag's seconds, or at 60 where it has none, and named in a notice: tests that each need a leg, as the exclusive browser shards do, are packed apart, and tests of equal estimates are dealt to the legs in turn.
Each test leg logs its predicted serial test work, its actual uncached test-attempt work from the build-event file, and the ordinary Bazel command's wall time separately. Cached attempts contribute no executed work, and tests may run in parallel, so neither number is a prediction of wall time.

## Test times

The test times are no file of the tree, so no pull request writes them: they are the artifact `test-times`, one file `test-times.json`, of the newest successful run of `.github/workflows/test-times.yaml` whose commit is on main and whose artifact has not expired (90 days).
Each push to main runs it once, one at a time: `.github/scripts/test-times.sh write` downloads that table and merges into it the group runs of ci.yaml it has not read, with the writer `tools/bazelci/cmd/test-times` (`test-times table`), which the job builds with `go build`; it runs no test.
A group run is a successful run of a merge group or of the train (a dispatch of a `force-march/` branch by an account ci.yaml runs the train for, its rule `ALL`), or a scheduled run of main whatever its conclusion: the daily run is the only run of main that runs the tests tagged `merge-group-excluded`, and most days one of its tests fails.
In a run that did not conclude success, the writer counts a test only where its own summary in that leg passed (`PASSED`, or `FLAKY`: it passed on a retry); a failed test's time is its failure's, and a cancelled one's is cut short.
A write reads the 5 newest group runs that the table's `runs.read` does not hold and that started no more than 12 hours before the newest run it holds (`LOOKBACK_SECONDS` in `test-times.sh`; a re-run counts from its own start), whatever order they ended in: a run that ends after a newer one was read is still read, as no run of ci.yaml runs for 12 hours, and a write never works back through older runs whose samples the table no longer needs.
`runs.read` keeps the 500 newest runs the writes read, far more than start within 12 hours, and a run read twice all the same changes no row, as its sample replaces its own.
From each it reads the legs' `bazel-bep-*` artifacts: their `ordinary/bep.json`, on a scheduled run also `fresh/bep.json`, and, from before #9174, the `bep.json` at the artifact's root.
A run whose artifacts kept no `bep.json` (they expired, or it ran no leg) is recorded as read, in `runs.unmeasured`, and measures nothing.
A run's sample of a test is the sum of its executed attempts across shards, from the run's leg with the largest sum.
A test the runs executed adds their samples to its row's, which keeps its 5 newest by run, whatever order the runs were read in (a run read late enters only where it is among them), and its `uncached_seconds` is their median, not the largest: a sample more than 1.5 times above or below the median is left out and named, so one slow runner does not set the row, and where none lies within 1.5 times of it the row keeps them all and the writer names it.
A test the runs did not execute keeps its row as it was: the cache answered it in every run, so it has not changed since it was measured.
A row's `lead_seconds` is the median, over the kept group runs, of the seconds from the leg's Bazel command start to the test's earliest executed attempt; an `exclusive` or `exclusive-if-local` test, which Bazel runs after all other tests and build work, has none.
The packing reads only `uncached_seconds`.
`uncached_runs` names the row's kept runs and `samples` its 5 newest; `runs` names the runs a write read, and each family's limits the runs that bound them.
The pair limits, the leg limits of main's scheduled run, which runs the daily pair, are bound by the newest completed scheduled run of main newer than the runs that bound them, and by each run of main a dispatch of `test-times.yaml` names in its input `pair-runs`; a pair run not of main, or whose commit is not on main, fails the write.
A successful leg bounds its family's pair limit at 1.5 times its time, and so does a leg cancelled or timed out at the pair limit it ran under, so a limit that cuts the daily run's legs rises with them; a family no such leg bounds keeps its limit.
Where there is no earlier table, or every listed run's artifact has expired, the first starts from main's last committed table, each row one sample of its last run: a test the first group runs did not execute keeps main's measurement rather than falling to the estimate, and the pair limits keep main's.
That table is `.github/ci/test-times.json` at the last commit on main that touched it, or, once a commit has deleted it, at that commit's parent: `seed_table` in `test-times.sh` finds the commit, so the pull requests that edit the file before the deletion lands are kept.
A table the write cannot read fails the write, so the next push reads those runs, rather than starting over and dropping every row the new runs did not measure; with no new group run the table is kept as it was.

Before it selects, `targets` runs `.github/scripts/test-times.sh fetch`, which downloads that newest table with the job's token, passing over a run whose commit is not on main (a tag named `main` has the head branch `main` too) and a run whose artifact expired, and passes it to `targets.py select --times`; `selection.json` records the run of that artifact as `times_run`.
Where it cannot (`test-times.yaml` is not on main yet, or no run, artifact or table can be read), the step prints a notice saying why and writes main's last committed table in its place, with `times_run` `seed-<commit>`, so the legs are packed as that table packed them.
Only where that table cannot be read either is each selected test estimated, as above; the step fails no run.
To read the table a run used: `gh run download <times_run> -R cybermonklabs/legion -n test-times`, or, for `seed-<commit>`, `.github/ci/test-times.json` at that commit.

The selector writes `parts/<job>-<leg>.txt`, `selection.json`, `browser-expected.json` and `base.txt` into `ci-targets`.
The manifest records the run, attempt, head, route, completeness and each leg's exact labels.
The browser file records each selected browser target's lane and shard or project identity.
Per-leg preparation facts describe the required Bun checkout, Playwright data, the host browser preparations a target declares by tag (`leg-prepare:dispatch-host`, `leg-prepare:docs-chromium`), user namespaces, earlier Dispatch builds and `daily-compare` set; the leg reads these facts, never its labels ([Playwright preparation](ci-job-test-x86_64.md)).
Only a `test-x86_64` or `test-browser` leg makes a `leg-prepare` preparation, so the selector refuses, by name, an arm64 test that carries such a tag.
`targets` has two job outputs, `legs` and `timeouts`; each test job's `strategy.matrix` reads `legs` and each leg's `timeout-minutes` reads `timeouts`, and no condition reads either.
A measured family limit includes setup, and a longer target deadline plus setup raises that leg's limit within GitHub's cap.

## Legs from the selection

Each test job's matrix is the leg numbers `targets` writes for it, 1 to the count its selection needs, so a run starts no leg beyond what its tests fill.
A class takes one leg for each 600 seconds of estimated work (`LEG_SECONDS`, developing-ci's ten-minute bar), or for each of its longest test's where that is longer, since no leg ends before its longest test.
It takes at least one leg, no more legs than tests, and no more than its job's maximum, 12, 15 and 7, the fixed counts every run took before.
A class that selected nothing still takes one leg: GitHub fails a job whose matrix has no row ("Matrix vector 'leg' does not contain any values", `actions/runner`'s `WorkflowTemplateConverter.cs`), and no job's `if:` may read a selection, so the job cannot skip itself.
That leg's part is empty: `ci-leg.sh restores`, its first step after the download, writes `empty=true`, and every restore, install and setup step of the leg skips on that step output, so the leg runs only its checkout, its download, `ci-leg.sh`'s validate and verdict, which pass a validated empty part, and its upload.
On an empty `test-arm64` leg 1 two steps set up Go and Bazel for the graph checks, which run there.
A tiny pull request starts 12 jobs: `targets`, `pr-title`, one leg a class, five envoy-go legs, race-docs leg 3 and `ci-ok`.
`.github/scripts/ci-route.test.sh` holds each route's count with every test job at its maximum (43 on a pull request, 46 on a merge group's first attempt), so a change that starts more jobs is seen.

## Slow tests and placements

A pull request leaves out every test the test times measure above 600 seconds uncached (`SLOW_SECONDS`, developing-ci's ten-minute bar for a pull-request job); the merge group, the daily run and dispatches still select it, and the `targets` log names each one it left out.
A test tagged `merge-group-excluded` is the exception: no merge group runs it, so the pull request is the one route that blocks a merge on it, and it stays on the pull request whatever its time; the `targets` log names each such test it kept.
A test the test times hold no measurement of runs on pull requests until a group run measures it: a merge group, a train run or the daily run; only the daily run measures a test tagged `merge-group-excluded`, which no merge group or train runs. No tag moves a test off pull requests for its time.

The `merge-group-placement` tag keeps the full browser shards, the two-build work, the worker image build, and the real-cluster sandbox rigs that need a head-built image on the merge group and daily run rather than on pull requests.
The pull-request and references browser shards are selected by graph reach on ready pull requests and included in the scheduled full run, but excluded from groups, trains and manual-main full dispatches.

`graph-audit` marks a graph audit that `.github/scripts/graph-checks.sh` runs itself; no route puts it in a test population, so no leg's part holds one.
The repository-cache fill still fetches it, and no target carries it yet.

## The graph checks

Every admitted route runs `.github/scripts/graph-checks.sh` exactly once, using the same command and arguments.
The last step of `test-arm64` leg 1 runs it on `pull_request`, `group` and `full` routes, plus a dispatch naming `test-arm64`; every such route starts leg 1, since each class takes at least one leg, and an empty leg 1 sets up Go and Bazel for the checks first.
That placement runs after the leg's tests, beside the other legs, so the graph checks do not hold every leg back.
On `release` and dispatches naming `test-x86_64`, `test-browser`, `envoy-go-legs` or `envoy-go-race-docs`, no arm64 leg is admitted, so `targets` runs the command after selection instead.
The `targets` step reads the validator's route output and `inputs.job`, not another event selector.
Refused routes invoke no graph check.
A local caller runs the same command with no list of its own.
Both workflow placements read `ci-executed.json`, which `targets` wrote before its selection and keeps in the `ci-targets` artifact.
`.github/scripts/ci-route.test.sh` reuses every route and refusal fixture and the shared workflow-expression evaluator to check job admission, actual matrix rows and exactly one invocation in the correct job and leg.
Its controls remove or duplicate either placement, remove job and leg gates, omit merge-group admission, duplicate the `targets` gate only on release, and gate the checks on a leg a one-leg selection does not start; each changes the observed invocation list.
The command runs three checks, each to its end and each under its own ceiling, and fails when any fails:

- the image trigger check, `.github/scripts/check-image-trigger-paths.sh`, 600 seconds;
- the test inventory, `bazel/test-inventory.sh`, 360 seconds: every test file in a target, each wrapper's inner, and the lock inputs of the Bun tests;
- the graph-input audit, 600 seconds for `.github/scripts/graph_inputs.py` and then `.github/scripts/go_name_lists.py`.

`graph_inputs.py` reads what CI executes from `bazel run //tools/bazelci/cmd/ci-executed`, the same list the selection widens on, never from a catalog.
Its cases: every executed or read file is read by a test target; each test that reads a directory whole holds every file there; no ignored directory holds a tracked file; Bazel's version pin and rc file are inputs of every test and Bun's version pin of every Bun test, each pin an executed file names is an input of some test, and bazel-diff's go.work answer names its tests; and the tree aggregates are whole.
No CI step names a `.bazelrc` configuration other than `ci`, so no case holds the tag configurations to a reader.
A ceiling is a bound, not a measured time: a check past it is stopped and fails as incomplete, never given more time, and the command prints each check's seconds.

The inventory's 360 seconds are three times its slowest run seen, rounded up to a minute.
Most of its time is not its own work: its queries are the first in the job to load the packages of every test's dependencies, which the graph-input audit's `rdeps(tests(//...), ...)` queries would load if it did not.
In the targets job of run 49568906214 its two queries that load them took 25 s and 37 s; the same inventory run again on that runner took 18 s in all.
On 22 of the 23 targets jobs of this layout run from 2026-12-14 to 2026-12-15 it took 55 to 113 s, median 74 s, and on the 56 `test-arm64` leg jobs 22 to 99 s, median 40 s.
The 23rd, job 152612172345, stopped it at its old 120 s on a runner slow throughout: its graph-input audit took 79 s there, against 43 s on other runners.
At that runner's 1.8 times the median, the inventory takes about 136 s, and 118 s without the 9.6 s (times 1.8) that its exclusion loop no longer spends; three times 118 s, rounded up to a minute, is 360 s.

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
A merge group or main dispatch keys on its commit and is not cancelled; scheduled runs have their own run-id key, and so does the merge bot's dispatch (`ci-merge-bot-<run id>`), which is never cancelled, so a later copy of the bot's dispatch cannot cancel the run the bot bound.
GitHub can still replace a pending run in the same concurrency group even when `cancel-in-progress` is false.

An off-main dispatch names its verdict `ci-ok (dispatch)`.
A dispatch starts no pr-title, since none of its steps checks anything there: a named job, a release comparison or the train starts only its route's jobs (a release comparison's dispatch, `targets` and `test-x86_64`); pr-title's name still gives a dispatch `pr-title (dispatch)`.
A dispatch runs on the branch head that a pull request also uses, so plain names would let a reader that takes check runs by name confuse the branch-tree result with the pull request's merge-tree result.
A main dispatch keeps the plain `ci-ok`: it is the bypass verdict on main's tip.
On a schedule pr-title is named `pr-title (schedule)` and checks no pull-request text.
On a draft pull request `pr-title` runs the quality report but skips text validation; a ready pull request validates its text before starting the report.
A skipped job's check is a pass, so the required-check name must not be attached to an event that checks nothing.
The independent private-names check keeps the [merge-group shape](private-names.md#why-the-job-has-a-check-name-of-its-own-and-skips-a-forks-pull-request) rather than joining the aggregate verdict; on the merge bot's dispatch it runs as `private-names (dispatch)`, on the first attempt alone.

## Reading a scheduled run's coverage

The daily full selection tests main's tip even when no recent change reached a target.
Download that run's `bazel-bep-*` artifacts, then run `bazel/coverage-list.py --from-bep <directory>` and `bazel/coverage-list.py --from-graph` at its head.
`bazel/coverage-list.py --compare <run-list> <head-list>` reports held, deleted and missing tests and fails on `MISSING`.
Its legacy-run reader remains for comparing records made before graph selection.

## Whole-graph checks and other targets steps

The graph checks use the exclusive placements described above.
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
It fails when `targets` fails or is skipped, or any needed job fails or is cancelled.
A skipped work job is accepted only with successful `targets`, so the skip came from its event condition rather than a failed selection.
Its first step fails it on any attempt but the first of a merge group, the queue's or the merge bot's: a failed-only re-run keeps the jobs attempt 1 passed, and the queue and the bot read attempt 1.
A retained native caller's result aggregates its legs, including any failed or cancelled leg; race-docs legs excluded by their own event condition do not fail the caller.

Except on drafts, before judging job results, ci-ok downloads `ci-targets` and the `bazel-bep-test-browser-<leg>` artifacts.
Its browser row accounting matches `browser-expected.json` to the selected browser labels and requires exactly one record per expected target, with every owed blob and row list.
Missing, duplicate or unexpected records fail by name.
The final verdict runs under `always()` so a row-accounting failure is reported alongside job failures.
`ci-ok` is the job's own check in the correct workflow suite; no job of ci.yaml needs `checks: write`.
`contents: read` permits checkout and `actions: read` permits artifact downloads.
