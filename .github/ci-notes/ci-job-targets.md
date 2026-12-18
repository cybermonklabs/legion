# Notes for the targets job

The `targets` job of `.github/workflows/ci.yaml` validates the route, selects tests from the Bazel graph and uploads `ci-targets` for the test legs and the verdict.
It does not choose jobs through outputs: each job reads the event and dispatch inputs directly in its `if:`.
A refusal fails `targets`, so jobs that need it cannot start and `ci-ok` fails.
The validator exposes its already-written route as a step output for `targets`' own graph-check condition; no job admission condition reads it.

## What a run tests, and where

What a run tests, and where, is the Bazel graph's. `targets` validates the run's route (`.github/scripts/ci-route.sh`), finds the commit the change is measured against, the tests the change reaches and each test's machine class, and splits each class across the legs of its test job (`.github/scripts/ci-targets/targets.py`), which writes each job's leg numbers: as many as its selection needs, at least one, so each test job builds its matrix from that output.
Each leg runs `bazel test` over its part (`.github/scripts/ci-leg.sh`), and ci-ok is the verdict over every job.
Every job's `if:` reads the event alone (the event, the ref, the actor and the dispatch's inputs), never a job's output; `ci-route.test.sh` holds those conditions to the routes `ci-route.sh` admits.
ALL stands for the condition below, which each job writes out in full: every run but a dispatch that names a job or a release.

```
github.event_name != 'workflow_dispatch'
|| (github.ref == 'refs/heads/main' && inputs.job == '' && inputs.two-builds-previous == '')
|| (startsWith(github.ref, 'refs/heads/force-march/')
    && (github.triggering_actor == 'sjawhar' || github.triggering_actor == 'sjawhar-agent[bot]'))
|| ((inputs.merge-bot-staging || inputs.merge-bot-intent != '') && inputs.job == ''
    && inputs.two-builds-previous == ''
    && (startsWith(github.ref, 'refs/heads/automation/merge-bot/')
        || startsWith(github.ref, 'refs/heads/gh-readonly-queue/main/')))
```

The graph checks run exactly once per admitted route: last in `test-arm64` leg 1 wherever that job runs; otherwise in `targets`, on release and named non-arm64 routes ([the graph checks](#the-graph-checks)).
The latter placement reads the validator's route step output, not another event selector, and changes no population.

## The job layout

The workflow has nine job definitions.
The graph-selected test jobs are `test-arm64`, `test-x86_64` and `test-browser`, each with the legs its selection needs, at most 12, 15 and 18 ([legs from the selection](#legs-from-the-selection)).
The other jobs are `targets`, `pr-title`, `quality`, `private-names`, `daily-report` and `ci-ok`.
No job builds the listener image: `test-x86_64`'s image leg builds it for the tests that read it ([the listener image](ci-job-test-x86_64.md#the-listener-image)).
`quality` holds the pull-request quality report, which no job needs; `pr-title` holds the text check alone, and `targets` neither produces nor waits for the report.

A new test joins CI through its Bazel target and declared inputs, not a job catalog, configuration manifest, path filter or label.
The [test guide](../../docs/solutions/github/join-a-job-to-the-ci-router.md) gives the required declarations.

## Routes and events

`.github/scripts/ci-route.sh` validates the event, ref, actor and dispatch inputs before any other work.
Its `WORK_JOBS`, `TRAIN_PREFIX`, `TRAIN_ACTORS` and `MERGE_BOT_PREFIXES` declarations define the named jobs, the authorized train dispatches and the refs the merge bot dispatches.

| Route | Trigger | Selected population |
| --- | --- | --- |
| `pull_request` | Ready pull request | Impacted tests, except `slow` and `merge-group-placement` |
| `group` | Merge group, authorized train dispatch, or the merge bot's dispatch | Every required test, including `slow` and `merge-group-placement`, except `merge-group-excluded`; the test cache answers the tests the change did not touch |
| `full` | Schedule or unnamed dispatch of main | Every eligible test; a dispatch, unlike the schedule, excludes `merge-group-excluded` |
| `release` | Off-main dispatch naming only `two-builds-previous` | `release-comparison` tests, all in `test-x86_64` |
| `named` | Dispatch naming a work job | That class's whole eligible population, including `slow` and `merge-group-placement` |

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

A change to a file that a run of ci.yaml executes reaches, on a pull request, the tests that hold it, as any change does: the harness that checks it and the `//:tree` checks.
Beside them it selects the tests whose run under the change no merge group shows: those tagged `merge-group-excluded`, which no merge group runs, and those that read a value a pull-request leg alone gives them, in their `env_inherit` or that of a rule their data reaches (`PULL_REQUEST_VALUES` in `targets.py`: the fuzz and kept-property counts ci.yaml's test step sets on pull requests alone, the registry check's head mode, and the change base, which `edited-migrations-base.sh` chooses by the event), which a merge group runs with its own values.
The merge group runs every other test under the change's own ci.yaml, with the values a pull request runs it with, so a fault the change makes in how CI runs a test still fails before main.
`.github/scripts/ci-route.test.sh` holds `PULL_REQUEST_VALUES` to every variable a test step of ci.yaml sets apart on a pull request and a merge group; `ci-leg.test.sh` holds ci-leg.sh's registry mode and change base on each event.
`bazel run //tools/bazelci/cmd/ci-executed` prints those files from `tools/bazelci/repositoryinputs/executed.go#ExecutedByCI`: ci.yaml's local calls and the scripts those steps execute, transitively, the files those steps read, and the Bazel tools they run; comments, messages and step names do not count.
`.github/scripts/ci-targets/targets.py#execution_inputs` adds the source and BUILD files of those tools, from the deps of their labels.
The added tests are no answer of bazel-diff's: a change whose impacted targets hold no test is still UNKNOWN and refused.
A change to an option line of `.bazelrc` selects `//...`: such a line can change what any test runs, and no test's data holds the file.
Another workflow, action or script selects only tests whose inputs declare it.
Bazel's test cache still decides whether a selected test executes.

Tags choose machine classes: `browser` first, then `x86_64` without `browser`, otherwise arm64.
Class selection precedes partitioning, which changes where a test runs, never whether it runs.
One placement precedes the packing: where the selection holds a reader of the listener image, every reader goes to `test-x86_64`'s last leg, the image leg, which builds the image for them, and the class's other tests pack into the legs before it; with no reader there is no image leg ([the listener image](ci-job-test-x86_64.md#the-listener-image)).
With `.github/ci/test-times.json`, longest-processing-time packing uses each test's `uncached_seconds`, the measured sum of its uncached test-attempt times.
Each test goes, the longest first, to the leg it would end soonest (`.github/scripts/ci-targets/packing.py`). A leg's expected seconds are Bazel 8.9.0's local resource manager played over its tests: the longest first, each started once each of its resources fits, a resource fitting when the test requests none of it, none of it is in use, or the use plus the request is within what Bazel hands out (the CPUs' request counted at 0.6 against the runner's 4, the memory whole against the 8,000 MB of `build:ci --local_resources=memory=8000`); a test holds `cpu:<n>` or `resources:cpu:<n>` CPUs, else one, and at least the cores its row measured (`cores`, below), and `resources:memory:<MB>`, else its size's memory (20, 100, 300 or 800 MB for small to enormous); its `exclusive` tests run one at a time after every other test of the leg. Over the 192 legs of six merge groups (runs 49934789576 to 49940964109), that play of each leg's executed tests, plus 71 s of builds, came within −13% and +17% of the measured wall at the 10th and 90th percentiles, at a median error of +1%; with the tags alone and no `cores`, within −17% and +11% at a median of 0%.
So tests that cannot run beside each other spread across the legs, and tests that fit fill in beside them. Packing by serial sums put them together: `daemon_group5_test` and `daemon_group1_test` (both `exclusive`), and `api_test` and `api_dispatch_cli_test`, which each then reserved 7,500 MB, so the second waited 750 s for the first (test-arm64 leg 1 of run 49969380027).
A row's `cores` is the cores the latest pack run measured the test holding: the nearest-rank 90th percentile of the 2 s samples its leg's ordinary run keeps in `ordinary/proc-samples.jsonl` (`.github/scripts/proc_sampler.py`, which counts a process to the test whose `TEST_TARGET` it or its nearest ancestor carries), over the shards of it that leg ran, since every shard of a target carries the target's `TEST_TARGET` and the sampler counts them in one group. A test that uses more CPUs than it reserves slows the tests Bazel starts beside it, so the packer counts the larger of its tag and its cores, and the next table corrects the packing without a tag. The latest run's value, not the largest over the runs: a maximum only ever grows, and a test that reserves more than it uses takes a leg from the tests that would have run beside it. The rows of this table took their cores from runs 49979576648 to 50048494335, sampled legs of the packing's verification; `cores` shapes only the packing, while Bazel still starts tests by their tags, so a leg's expected seconds read longer than the order Bazel uses would give.
A leg is played once per test it might take: a test, never longer than the ones before it, joins the end of each leg's order, and the leg's run with it follows from the leg's own unless it would fit at a moment a test before it waited; a leg is tried only while a bound on its seconds could still beat the best so far. The count is searched as if more legs never end later: the ceiling first, then a bisection. The `targets` job logs each class's packing time. A full arm64 selection of 768 tests (run 50068857952) packed in about 10 s in targets job 154358720476, when each leg was played again from the start for each test at each count. With the tags alone it now gives the same legs in 0.2 s, and with the table's measured cores it packs in 0.6 s.
A selected test with no row still runs: its estimate is the selected job's nearest-rank 90th percentile, or the whole table's where the job has no measured test, or 60 seconds where the table has no measurements.
The `targets` job names every such test in a notice.
Without the table, each test is estimated at 60 seconds and named in a notice, so the packing deals the sorted labels to the legs in turn.
The table records each row's measurement runs; `head` names its original runs and `supplemental_heads` names later runs used for replacement rows. `bazel run //tools/bazelci/cmd/test-times -- table` writes a fresh table from leg artifacts (`gh run download <run> -p 'bazel-bep-*' -p ci-targets -D <artifacts>/<run>`), and refuses a run whose `ci-targets/selection.json` is missing, incomplete or of another run, or that lacks a leg of a job the manifest's `started` names, or that leg's invocation (or, for a leg of no test, its empty-part record): its samples would be partial.
`bazel run //tools/bazelci/cmd/test-times -- update --runs <ids> --artifacts <artifacts>` refreshes the committed table's rows from passed merge-group runs at any heads, each downloaded the same way beside its `run.json` (`gh api repos/<owner>/<repo>/actions/runs/<run>`), under the same refusals. A target's measurement is the nearest-rank 90th percentile (`--percentile`) of its per-run executed sums, so a row holds the slow runs a leg must fit rather than the typical one; a row whose seconds differ from it by more than 25% of the row's own seconds (`--tolerance`), above or below, takes it, as does a target with no row, and each run such a row names joins `supplemental_heads`. Every other row, the head, the runs and the limits stay, and a rewritten row keeps its `cores` unless one of its runs sampled some.
A target that none of the runs executed, and that has no row or only one the cache gave, takes its row from the executions that stored the results the runs read from the cache: a cache-served result reports the duration of the CI execution that stored it, and its start as the read's own, so each stored execution, known by its shard, run, attempt and stored duration, counts once however many runs read it. Such a row says `"from_cache": true` and names, for each stored execution, the earliest run that read it (`update` reads its runs oldest first, so the table does not depend on the order `--runs` gives them), and executed samples replace it as soon as a run executes the test. A supplemental head stays while a row or the table's own runs (`runs.pack`, `runs.ordinary`, `runs.pair`) name its run.
`--measured <table>` starts from the committed table and takes, from an earlier table `update` wrote, each row the committed table has none of, or that outranks the committed row: a row from executed attempts outranks one the cache gave, whatever their runs, and of two rows of one kind the one whose latest run is newer wins. A row taken brings the head of each run it names, from the earlier table's `supplemental_heads`, or its `head` where the run is one of its own runs. The committed table's head, runs, limits and other rows stay.
The targets job packs by the newest table `.github/workflows/test-times-refresh.yaml` measured, else by the committed one ([the daily refresh](#the-daily-refresh-of-the-test-times-table)).
Each test leg logs its predicted test time (its expected seconds above), its actual uncached test-attempt work from the build-event file, and the ordinary Bazel command's wall time separately. Cached attempts contribute no executed work, and the predicted time is the leg's time when every one of its tests misses the cache.

The selector writes `parts/<job>-<leg>.txt`, `selection.json`, `browser-expected.json` and `base.txt` into `ci-targets`.
The manifest records the run, attempt, head, route, the test jobs the route starts (`started`), completeness and each leg's exact labels. Every test job keeps a partition entry, an empty leg where the route selected none of its tests, so `started` is what says which legs run and owe their evidence: a named dispatch starts the job it names, the release route `test-x86_64` alone, every other route all three.
The browser file records each selected browser target's lane and shard or project identity.
Per-leg preparation facts describe the required Bun checkout, Playwright data, the host browser preparations a target declares by tag (`leg-prepare:dispatch-host`, `leg-prepare:docs-chromium`), user namespaces, earlier Dispatch builds and the daily set, the labels not tagged `external` and not withheld, with the withheld ones and why ([The daily run with no cache](ci-caches.md#the-daily-run-with-no-cache)); the leg reads these facts, never its labels ([Playwright preparation](ci-job-test-x86_64.md)).
Only a `test-x86_64` or `test-browser` leg makes a `leg-prepare` preparation, so the selector refuses, by name, an arm64 test that carries such a tag.
`targets` has four job outputs, `legs`, `timeouts`, `ordinary-timeouts` and `daily-timeouts`; each test job's `strategy.matrix` reads `legs`, each leg's `timeout-minutes` reads `timeouts`, its step "Run this leg's ordinary bazel test" reads `ordinary-timeouts` and its step "Run the daily pair from nothing and compare it" reads `daily-timeouts` for their own `timeout-minutes`, and no condition reads any of them.
A measured family limit includes setup, and a longer target deadline raises that leg's limit within GitHub's cap to the deadline plus setup, 15 minutes of builds (`LEG_BUILD_MINUTES`) and the 5 after the test step (`LEG_TAIL_MINUTES`).
The test step's own limit is the limit of a run that owes no daily pair, less its setup and `LEG_TAIL_MINUTES`, and `targets` writes it into the leg's `selection.json` entry as `step_minutes` too, refusing one under 2 minutes; ci-leg.sh interrupts the Bazel client 60 s before that limit, on a host leg and in test-browser's job container alike, where the runner's signal at the limit reaches no process of the step, so the server cancels the run, the step ends `failure`, and the evidence, upload and verdict steps after it still run ([the leg notes](ci-job-test-arm64.md#execution-evidence-and-verdict)); a job cut at its own limit is `cancelled` and runs no step under `!cancelled()`.
On a run that owes the daily pair, the daily step runs between the evidence step and the upload, so it has a limit of its own (`daily-timeouts`): the table's `pair_minutes` less the ordinary limit, and at least that run's own estimate, its work twice and `LEG_BUILD_MINUTES`. The leg's limit is the ordinary limit plus the daily step's, within GitHub's cap, and `targets` refuses a daily step under 2 minutes. So a cut test step and a cut daily step still leave the upload and verdict their `LEG_TAIL_MINUTES`; on a run that owes no pair, `daily-timeouts` is empty and the daily step does not run.
A family's setup is the table's `setup_minutes`, which `tools/bazelci/cmd/test-times` measures as all of a leg's time outside its test step in its timing runs (the job's time less the test step's: the steps before it and the steps after it), so a measured family's test step limit leaves the steps after it twice; before the table measures a family, the setup is `DEFAULT_SETUP_MINUTES`, 15, for the steps before the test step.
`LEG_TAIL_MINUTES` comes from 860 legs of 50 runs read on 2026-12-16 (pull-request runs, two scheduled runs): what a leg ran after its test step (the evidence, upload and verdict, leg 1's graph checks, the post steps and the containers' stop) took at most 3.25 minutes, on a leg 1 whose graph checks took 181 s, and 0.75 on the other legs; the remote-cache drain, which may wait 60 s, took a second or less in the slowest legs, so its bound adds about a minute.
Setup before the test step took at most 9.92 minutes against the 15 the limits assume.

## The daily refresh of the test-times table

`.github/workflows/test-times-refresh.yaml` runs `test-times update` every day at 09:23 UTC, and on a dispatch of main, over the 25 latest merge-group runs of ci.yaml that passed (`.github/scripts/test-times-refresh.sh`), so the rows follow what CI runs without a person writing them.
It downloads each run's record and its `ci-targets` and `bazel-bep-*` artifacts and keeps only what `update` reads: the selection and each leg's `ordinary/bep.json`, `proc-samples.jsonl` and empty-part record, about 8 MB of a run's 240 MB. A run whose artifacts are gone, or whose evidence `update` refuses alone, is left out with a warning that names it.
It starts from the committed table with the rows of the table the last refresh kept (`--measured`), so a limit or row edited in the committed table reaches the next table and a row no run measured since keeps its measurement, and keeps the result, with `update`'s report, as its `test-times` artifact for 90 days.
The targets job's step "Select each leg's tests from the graph" (`.github/scripts/ci-targets/select.sh`) first runs `.github/scripts/test-times-latest.sh`, which downloads that artifact from the latest successful refresh on main and prints its path, and names it to the selector in `TEST_TIMES`; the selector packs by its rows and takes its limits from the committed table, and its log names the table it packed by. Where no refresh has succeeded, the download fails or the file holds no table, the script says why in a notice and prints the committed table's path; should the script itself fail, `TEST_TIMES` stays empty and the committed table packs, so the step never fails for want of the artifact.
The table chooses no test: either table gives the same selection. Its rows decide the legs' count, members and predicted seconds, and may raise a leg's limits but never lower them: every committed `ordinary_minutes` may be null, so a leg's job, test step and daily step limits follow its estimate, and `select` takes, for each of the three, the larger of what the measured rows and the committed rows give that leg's tests (within GitHub's 360 minutes, their sum too). So a measured row too low cannot cut a leg the committed table would let finish, and the rows are data a run downloads, not a file a pull request must commit and a merge group must test; a re-run may pack by a newer table than its first attempt. The committed table is the fallback, refreshed by hand when it falls far behind (`update` over newer runs).
Both jobs read with their own Actions token (`actions: read`). A day's reads cost about 940 calls of its hourly budget: 25 run records and, for each run, its artifact list and one call for each artifact; the targets job's fetch costs two.

## Legs from the selection

Each test job's matrix is the leg numbers `targets` writes for it, 1 to the count its selection needs, so a run starts no leg beyond what its tests fill.
A class takes the fewest legs the packing finds in which no leg's expected seconds run past 600 (`LEG_SECONDS`, developing-ci's ten-minute bar for a pull-request job), or past the leg's own longest test where that is longer, since no leg ends before its longest test. The packing is greedy, so a count it rejects can have a packing it does not find; it starts at a count none can beat, the exclusive seconds plus the memory-seconds over 8,000 MB spread at the longest allowance a leg.
Each leg pays its setup, about four minutes before its first test, whatever its tests take, so a selection whose tests Bazel runs four at a time takes as few legs as keep it within that bound. Replayed over the selections of the last 50 pull-request runs to finish (runs 49969620380 to 49984002767; 10 of them started no test job), with each new leg's executed tests at their measured times: the median run starts 23.5 test jobs, not 33.5, pays 83 minutes of setup, not 118, and ends in 18.0 minutes, not 20.7 (90th percentile 23.9, not 28.1); a run of about 90 selected tests starts 7 to 10 jobs, not 13 or 14. A 20-minute bound would start 10.5 jobs at the median and 37 minutes of setup, but end a medium run up to 10 minutes later. In a merge group, whose classes' tests outnumber their legs, every class takes its maximum, as it did.
A leg's time limit, where the table names none, is its setup, twice its expected seconds and 15 minutes, so a leg that stalls is cut within about an hour; a leg that holds forty 60 s tests run four at a time is cut at 50 minutes, not the 110 its summed seconds would give.
A class takes at least one leg, no more legs than tests, and no more than its job's maximum: 12 and 15, the fixed counts every run took before, and 18 for `test-browser`, a leg for each full-lane group of `packages/dispatch` and one more for the four alone and bus targets. A group runs four Playwright workers (`cpu:4`, `exclusive`), so Bazel runs one group at a time; at 7 legs a merge group ran three back to back in one leg (test-browser leg 3 of run 49956005393, 1,738 s), the group's slowest. The table measures each group, and any two groups overrun a leg, so the full lane takes a leg a group. With group 20 split in two (17 groups), a maximum of 16 put two groups on five legs, the slowest `e2e_full_shard_201` and `e2e_full_shard_202` together at 769 s; 18 gives each group a leg, the slowest `e2e_full_shard_11` alone at 566 s (merge group 50224193973's selection, packed with the table's rows and the two halves at 430 or 440 s). It measures the pull-request lane's groups too (runs 49978081621 to 49982676857): 27 to 66 s each but one of 522 s, so a pull request that reaches all twenty browser tests runs them on 3 legs, not 7.
A class that selected nothing still takes one leg: GitHub fails a job whose matrix has no row ("Matrix vector 'leg' does not contain any values", `actions/runner`'s `WorkflowTemplateConverter.cs`), and no job's `if:` may read a selection, so the job cannot skip itself.
That leg's part is empty: `ci-leg.sh restores`, its first step after the download, writes `empty=true`, and every restore, install and setup step of the leg skips on that step output, so the leg runs only its checkout, its download, `ci-leg.sh`'s validate and verdict, which pass a validated empty part, and its upload.
An empty leg whose entry says `docker` is the exception: targets gave it the test Docker's canary, a `ci-step` test in no part, because the route kept the canary and its class selected no requires-docker test, so `restores` writes `empty=false`, and the leg sets up, runs the canary's step, and passes its empty part in validate and verdict.
On an empty `test-arm64` leg 1 two steps set up Go and Bazel for the graph checks, which run there.
A tiny pull request starts 7 jobs: `targets`, `pr-title`, `quality`, one leg a class and `ci-ok`.
`.github/scripts/ci-route.test.sh` holds each route's count with every test job at its maximum (49 on a pull request, 49 on a merge group's first attempt), so a change that starts more jobs is seen.

## The checkout the legs take

A leg checks out the commit `targets` checked out, from `targets`' own repository: `targets` packs its checkout's `.git` after its route check and its group-held stop, so a refused or released run uploads nothing, and before any step fetches into it; it keeps it as the `ci-source` artifact, and each leg downloads it, unpacks it and runs `git reset --hard`.
The pack and the upload took 3 s of `targets` in run 50009761633, and every leg starts after `targets` ends.
The legs once ran `actions/checkout` each, a fetch of the same commit at depth 1 from GitHub, about 150 MB.
That fetch took 4 s or 23 s, about half the legs each, with no pattern in which: 34 legs of merge group run 49982771706 at 05:21Z on 2026-12-17 fetched in 3.3 s to 5.1 s (15 legs) or 18.6 s to 31.7 s (19 legs), and over 15 merge groups the checkout step's median was 24 s on test-arm64 and 26 s on test-x86_64.
An artifact's download comes from GitHub's blob storage, at the rate the leg's cache restores get (about 130 MB/s).
The repository is the same one `actions/checkout` would make: depth 1, no credentials kept, `origin` at this repository, and `HEAD` on the run's ref.

## Slow tests and placements

The graph's `slow` tag keeps a test out of pull requests; merge groups and the daily run still request it.
A suite leaves pull requests only on its pull-request p90 above ten minutes (developing-ci's bar, INFRA-6469 R4): the nearest-rank 90th percentile of its executed time over the pull-request runs that ran it. Its author tags it `slow` from that reading. `.github/ci/test-times.json` holds merge-group times, which pack legs and are no placement evidence: over the 244 pull-request and 40 merge-group runs created from 2026-12-17T20:50Z to 2026-12-18T05:42Z, `docs_test`'s pull-request p90 was 555.7 s against 908.6 s in merge groups, `workflow_test`'s 548.9 s against 640.3 s, and `e2e_multiprocess`'s 702.2 s against 641.8 s.
The table never places a test and no step holds the tag to it: the selector reads the tags alone.
`merge-group-placement` already keeps a test off pull requests, so a test that carries it needs no `slow`.

The `merge-group-placement` tag keeps the full browser shards, the two-build work, the worker image build, and the real-cluster sandbox rigs that need a head-built image on the merge group and daily run rather than on pull requests.
The pull-request and references browser shards are selected by graph reach on ready pull requests and included in the scheduled full run, but excluded from groups, trains and manual-main full dispatches.

`graph-audit` marks a graph audit that `.github/scripts/graph-checks.sh` runs itself; no route puts it in a test population, so no leg's part holds one.
The repository-cache fill still fetches it, and no target carries it yet.

## The check-state targets

A Verification check whose proof is `ci-ok` can require that a check-state target ran: a reader finds the target in the run's selection (artifact `ci-targets`) and its result in its leg (artifact `bazel-bep-<job>-<leg>`).
Dispatch reads the check run, not those artifacts.
Each check-state target holds `//packages/contracts:check_state_contract` in its data, the `check.state_changed` contract: its payload's schema and CI-case lists (`packages/contracts/src/dispatch-api-issues.ts`) and the golden payload (`packages/contracts/fixtures/dispatch-events/check-state-changed.json`).
So a change to the contract reaches each of them through the graph, with no rule of the selector's own.
The targets are `//packages/daemon/internal/record:record_check_states_test`, `//packages/daemon/internal/intake:intake_check_states_test`, `//packages/envoy/cicase:cicase_check_states_test`, `//packages/envoy/internal/dispatch/model:model_check_states_test` and `//packages/envoy/internal/dispatch/mergewindow:mergewindow_check_states_test`.
The daemon parts carry `x86_64`; the intake part runs under `race = "on"`, the record part under a 300 s deadline, and the merge-window part with `DISPATCH_XID_REQUIRE_GAP_JUDGMENT=1`, which its storetest reads; the envoy parts run in the arm64 class.

Each check-state test runs once in a run.
`record_test`, `intake_test`, `model_test`, `mergewindow_test` and `cicase_test` skip the tests their part runs (`-test.skip` of the package's `CHECK_STATES_TESTS`).

## The graph checks

Every admitted route runs `.github/scripts/graph-checks.sh` at most once, using the same command and arguments: exactly once, unless a setup step of the leg that runs it failed.
Leg 1 skips the checks after a failed checkout, a failed selection download, or a failed Bazel setup (both its own and the graph checks' second one), since they would fail for want of them; the leg fails on that setup step instead.
The last step of `test-arm64` leg 1 runs it on `pull_request`, `group` and `full` routes, plus a dispatch naming `test-arm64`; every such route starts leg 1, since each class takes at least one leg, and an empty leg 1 sets up Go and Bazel for the checks first.
That placement runs after the leg's tests, beside the other legs, so the graph checks do not hold every leg back.
On `release` and dispatches naming `test-x86_64` or `test-browser`, no arm64 leg is admitted, so `targets` runs the command after selection instead.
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

`graph_inputs.py` reads what CI executes from `bazel run //tools/bazelci/cmd/ci-executed`, the same list the selection reads, never from a catalog.
Its cases: every executed or read file is read by a test target; each test that reads a directory whole holds every file there; no ignored directory holds a tracked file; Bazel's version pin and rc file are inputs of every test and Bun's version pin of every Bun test, each pin an executed file names is an input of some test, and bazel-diff's go.work answer names its tests; some CI unit runs each test target; and the tree aggregates are whole.
No CI step names a `.bazelrc` configuration other than `ci`, so no case holds the tag configurations to a reader.
A ceiling is a bound, not a measured time: a check past it is stopped and fails as incomplete, never given more time, and the command prints each check's seconds.

The inventory, `graph_inputs.py` and `go_name_lists.py` read one answer of `bazel query //...`, every rule of the main repository with each rule's direct inputs and outputs and the attributes any of them reads (`RuleGraph`, `bazel/bazel_patterns.py`), and answer every graph question from it: the command hands each of them the same new file in its `--rules` option, the first check to read the graph asks Bazel and writes its answer there, and the others read that file; a check run by itself asks Bazel.
No question asks Bazel for the dependencies or reverse dependencies of every test: Bazel answers one by loading the whole transitive closure of the tests first, which fetches every external repository they reach, every Go module and the Bun install, 385 repositories and 8.4 GB in a fresh output base.
A path through another repository's target is no path to these checks, so a target that holds a lock input only that way fails, and none that misses one passes.
The Go name lists blank the comments and strings of each test file in one regular-expression pass (`go_code_only`), not a Python loop over each character, which took five times as long; they look up each plain name of an anchored list in the package's tests, not run its regular expression over every test (`named`); and the tag-set cover of `.github/scripts/go_build_tags.py` lists every directory once per tag set it tries.
Measured in a 6-core build pod, with no load and under twice its cores in busy loops (the merge train runs these checks on a shared dev box):

| Run, in a fresh output base | Before (c88a0f6d) | After |
|---|---|---|
| The test inventory, alone | 239–336 s; stopped at 360 s in one of four runs | 12 s |
| The test inventory, loaded | 866 s run alone; stopped at 360 s inside graph-checks.sh | 33 s |
| graph-checks.sh, alone | 629 s | 233 s |
| graph-checks.sh, loaded | failed: the inventory stopped at 360 s, the audit at 600 s | 622 s, passed |
| The output base | 8.8 GB, 385 external repositories | 959 MB, 74 |

A planted fault for each program (a test file in no target, `bun.lock` out of `//:bun_install_inputs`, a `ci-inner` test neither manual nor held, `.bazelversion` out of `//:bazel_pins`, a group name no test declares) fails both commits with the same error lines; a missing lock input took the inventory 599 s to report before, 8 s after.

The 360 seconds stay a wall-clock bound: a check that hangs is stopped there (SIGTERM, then SIGKILL 10 s later) and fails as incomplete. The loaded runs measured above stay far below it; heavier contention than they had could still reach it.

## The comparison base

The base is the commit the change merges onto, not an older branch-point commit and not the group ahead's head.
`targets` writes `.github/scripts/edited-migrations-base.sh`'s answer to `base.txt`: the checked-out merge commit's first parent on a pull request, main's merge base under a group, or the dispatch's `migration-base` or merge base with main.
The quality report's `quality` job runs that same writer independently over the same pull-request merge commit and reads its own `base.txt`.
It needs no selection artifact or job output; the report does not delay selection or the legs.
A main dispatch must supply `migration-base`.
The clone gate reads `inputs.migration-base` from the event payload as well, so a bypass run compares the pushed change's baseline with the commit before the push.
Each leg exports the result as `LEGION_BASE_SHA` and points origin/main there for tests that read that ref.
A leg chooses no base of its own: `ci-leg.sh validate` checks that `base.txt`'s commit is in the leg's checkout and is an ancestor of the leg's HEAD, and fails the leg by name otherwise.
Main can move between `targets` and a leg, and on a merge group whose group ahead merged in between, main's merge base with the group's head is that group's head: a leg that recomputed the base would compare with a newer commit than the one `targets` selected with, and run 49732616412 failed every leg that way.
A group must check all entries from main through its head because the queue can merge preceding entries on that group's passing verdict.
pr-title's payload reader uses that same range through .github/scripts/merge-group-entries.sh.

Every job that reads history fetches it once, after its checkout and before any step that reads it: `targets`, `pr-title` (on a merge group, for that range), `quality` and each leg of the three test jobs run `.github/scripts/fetch-main-history.sh` as the step "Fetch HEAD's and main's history, without their files".
`actions/checkout` leaves the tree one commit deep with its files; the step adds HEAD's and main's whole history and the `legion-envoy-v*` tags without file contents (`--filter=blob:none`), so the checkout is a partial clone of origin and git fetches a file of an older commit when a reader reads it.
No script fetches the checkout's history after that: `edited-migrations-base.sh` and `ci-leg.sh validate` read git and refuse a shallow checkout by name, so a job that lost the step fails rather than fetching history of its own.
Their reads of commits run with `GIT_NO_LAZY_FETCH=1`, as do the base readers' checks that the checkout holds the base (`with-legion-base.sh`, the daemon API contract check, `postgres-service-settings.sh` and the quality report): in a partial clone git otherwise fetches from origin any commit a read names that the checkout lacks, so a base off HEAD's and main's history would be fetched and used rather than refused.
Git honours that variable from the 2024-04 security releases on (2.39.4, 2.43.4, 2.45.0, and Ubuntu's 2.43.0-1ubuntu7.x among them).
A test that reads a file of the base or of another older commit gets it from origin through git's lazy fetch, so it runs outside Bazel's sandbox, which denies the network: every such reader is tagged `no-sandbox`, and the macros that run a test in the checkout (`step_test`, `harness_test` with `checkout = True`, `bun_test` and `bun_script_test` with `checkout = True`, `dispatch_build_test`) refuse a target without that tag.
A sandboxed test reads no older commit's file: those that touch the checkout's git read its index alone (`bazel/bun/runner.sh`, `git_index = True`).
The x86_64 legs ran this way before the one fetch: their history step made the checkout a blobless partial clone, so validate's fetch of the base brought no file either.
`actions/checkout`'s own `fetch-depth: 0` is not used for this: it fetches every branch and every tag of the repository, 9,736 branches and 6,473 tags on 2026-12-16, and release.yaml's `legion_build`, which checks out that way with `filter: blob:none`, spent 68 to 86 s in its checkout step in runs 49700963666, 49706653580 and 49732607768, where the one fetch of HEAD, main and the release tags took 4.4 s and 33 MB from a development machine against 52.8 s and 403 MB for every ref.

A test that compares files at the base can read them from a change-base repository (`bazel/change_base.bzl`) instead of the checkout's history.
The repository reads `LEGION_BASE_SHA`, or the no-base fact, from Bazel's environment, where the leg exports it, and holds the bytes the base holds at the paths it names, read from the checkout's objects.
The test then reads the base inside the sandbox, and its key holds those bytes rather than the commit id, so a later base that holds the same bytes leaves its result cached.
`//packages/dispatch:check_clones` reads the clone baseline that way.

`CI_COMPARISON_KIND=none` explicitly means there is no base.
`.github/scripts/edited-migrations-base.sh` alone writes it, in place of a commit, for a run outside GitHub Actions that names no event; `.github/scripts/ci-leg.sh` exports it in place of `LEGION_BASE_SHA` and refuses it in Actions, since a run of ci.yaml always has its base.
A run with a base carries no `CI_COMPARISON_KIND`.
`.github/scripts/with-legion-base.sh` runs its checker with the fact and no base variable, so the daemon API contract target, which inherits the fact, runs its head-only rules.
Supporting checkers run their head-only rules, report that they compared no base and do not fetch one.
They refuse any other value, or that fact together with an explicit base.

## Concurrency and check names

A newer pull-request push cancels the older run by pull-request number; tests-closed.yaml uses that same key when the pull request closes.
GitHub creates no job of the newer run until the older run has ended, so a cancelled run must end in about a minute: no job of it starts after the cancel, and a cancelled job skips its steps under `!cancelled()` (`ci-ok` and its judge step, off a merge group, and each test leg's evidence, upload and verdict).
Some work still runs after a cancel: the envoy-go legs' five `always()` steps (`.github/workflows/ci-job-envoy-go.yaml`: the round-trip report, with a 2-minute timeout; the peak-connection report, 1 minute; the CPU report, 2 minutes; the go-test-events check and its upload, with none of their own), the race-docs legs' go-test-events upload (`.github/workflows/ci-job-envoy-go-race-docs.yaml`), and each leg's post step that drains setup-bazel's remote cache for up to 60 s (`drain` in `.github/actions/setup-bazel/remote-cache.sh`).
Over 2026-12-14T20Z to 2026-12-15T20Z, when `ci-ok` ran under `always()`, the wait held 235 of 1,319 pull-request runs, 688 minutes in all, 9.0 at the 90th percentile and 17.6 at most; 75 of those waited for the older run's `ci-ok`.
The envoy-go legs were the last job to end in 34 of those runs, which waited 18 minutes in all (0.8 at the 90th percentile, 2.3 at most).
An off-main dispatch keys on its ref, named job and previous-build input and replaces an older dispatch of the same key.
A merge group or main dispatch keys on its commit and is not cancelled; scheduled runs have their own run-id key, and so does the merge bot's dispatch (`ci-merge-bot-<run id>`), which is never cancelled, so a later copy of the bot's dispatch cannot cancel the run the bot bound.
GitHub can still replace a pending run in the same concurrency group even when `cancel-in-progress` is false.

An off-main dispatch names its verdict `ci-ok (dispatch)`.
A dispatch starts no pr-title, since none of its steps checks anything there: a named job, a release comparison or the train starts only its route's jobs (a release comparison's dispatch, `targets` and `test-x86_64`); pr-title's name still gives a dispatch `pr-title (dispatch)`.
A dispatch runs on the branch head that a pull request also uses, so plain names would let a reader that takes check runs by name confuse the branch-tree result with the pull request's merge-tree result.
A main dispatch keeps the plain `ci-ok`: it is the bypass verdict on main's tip.
On a schedule pr-title is named `pr-title (schedule)` and checks no pull-request text.
On a draft pull request `pr-title` skips text validation; a ready pull request validates its text.
A skipped job's check is a pass, so the required-check name must not be attached to an event that checks nothing.
The independent private-names check keeps the [merge-group shape](private-names.md#why-the-job-has-a-check-name-of-its-own-and-skips-a-forks-pull-request) rather than joining the aggregate verdict; on the merge bot's dispatch it runs as `private-names (dispatch)`, on the first attempt alone.

## Reading a scheduled run's coverage

The daily full selection tests main's tip even when no recent change reached a target.
Download that run's `bazel-bep-*` artifacts and its `ci-targets` (`gh run download <run> -p 'bazel-bep-*' -p ci-targets -D <directory>`), then run `bazel/coverage-list.py --from-bep <directory> --run <run>` and `bazel/coverage-list.py --from-graph` at its head. `--from-bep` refuses, as UNKNOWN, a directory short of a leg of a job the run's `selection.json` says started, or of that leg's invocation, or with no complete manifest of that run: its list would be partial.
`bazel/coverage-list.py --compare <run-list> <head-list>` reports held, deleted and missing tests and fails on `MISSING`.
Its legacy-run reader remains for comparing records made before graph selection.

## Whole-graph checks and other targets steps

The graph checks use the exclusive placements described above.
Ordinary lint and harness checks are test targets instead.
The inventory holds every test file to a target and each `ci-inner` target to its wrapper.

A run whose group the queue no longer holds selects nothing: `targets`' step "Stop when the queue no longer holds this run's group" ends the job before the base and the selection ([the held check](group-held.md#a-group-the-queue-let-go)).
Changelog-fragment warnings remain a nonblocking step of `targets`.
The nonblocking [quality report](ci-job-lint.md#the-quality-report), its native Go-cache restore, Bun install, worktree, harness wait and artifact upload belong to the `quality` job, not selection.
`targets` retains host Go for the graph checks' `go list` on routes where it runs them.
On a train dispatch (a `force-march/` ref), `targets` keeps the dispatch inputs as the `event-fields` artifact: the main bypass check reads them to identify a tested train landing. They keep 90 days, as the selection and each leg's evidence do, so a train group run's evidence stays readable after the week ends.
A re-run of `targets` uploads the selection (`ci-targets`) again in the same run, where an artifact of that name stays from the attempt before; `overwrite: true` deletes it first, as upload-artifact refuses a name the run already holds, so the legs and ci-ok read the one left, this attempt's.

`targets` uses `contents: read` for checkout and `actions: read` for the daily refresh's test-times artifact ([the daily refresh](#the-daily-refresh-of-the-test-times-table)).
It uses arm64 because querying the graph does not need x86_64 and the runner pools queue separately.

## The selection and the verdict

The `ci-ok` job needs every other ci.yaml job but `quality`, the advisory quality report, whose check no ruleset requires.
Its `CI_OK_EXEMPT` names `quality` for the CI reading (ci-test-results' pinned `ci-reading-v23.py`), whose critical path judges every job but those the list names; a report that ended last would otherwise read as the run's path.
Of `private-names` it reads the result only on the merge bot's staging dispatch; `daily-report` runs only on a run that owes the daily pair, so the scheduled run's verdict holds the daily comparison's.
It fails when `targets` fails or is skipped, or any needed job fails or is cancelled, but for a failed test job on a merge group whose failures the group did not cause (below).
The job itself runs under `!cancelled()`, after a failed or skipped job but on no cancelled run, except on a merge group, where it runs under `always()`.
Main's queue builds one entry at a time and waits up to 180 minutes for `ci-ok`, so a merge group cancelled by hand must still post `ci-ok`'s failure, within minutes; nothing waits behind a merge-group run in its group, so this costs one short job.
The queue's own replacements and removals are force-cancelled by `.github/scripts/cancel-started-act.sh`, which ends `always()` jobs too, and the queue reads no check of those runs.
Under `always()` on every route, as #9174 left it, a cancelled pull-request run started its `ci-ok` on a runner after the cancel, and the run ended only when that verdict did, holding the next run of its group.
Over the day above, 89 cancelled runs ran such a `ci-ok`, 101 billed minutes (each job rounded up to a whole minute), each waiting for a runner 5.4 minutes at the median and 16.6 at most.
The count is every first-attempt `ci-ok` of a cancelled ci.yaml run that started and ended neither `skipped` nor `cancelled`: `ci-ok` needs every other job, so in a run that ended `cancelled` such a `ci-ok` can only have started after the cancel, since one that started before it is cancelled with the run.
A skipped work job is accepted only with successful `targets`, so the skip came from its event condition rather than a failed selection.
Its first step fails it on any attempt but the first of a merge group, the queue's or the merge bot's: a failed-only re-run keeps the jobs attempt 1 passed, and the queue and the bot read attempt 1.
Before it judges, a run whose group the queue no longer holds gets no verdict: ci-ok force-cancels the run, so its check run concludes cancelled ([the withheld verdict](group-held.md#the-withheld-verdict)).

Except on drafts, before judging job results, ci-ok downloads `ci-targets` and the `bazel-bep-test-browser-<leg>` artifacts.
Its browser row accounting matches `browser-expected.json` to the selected browser labels and requires exactly one record per expected target, with every owed blob and row list.
Missing, duplicate or unexpected records fail by name.
The final verdict, `.github/scripts/ci-ok-judge.sh`, runs under `!cancelled()` (under `always()` on a merge group, as its job), so a row-accounting failure is reported alongside job failures.
`ci-ok` is the job's own check in the correct workflow suite; no job of ci.yaml needs `checks: write`.
`contents: read` permits checkout, and `actions: write` permits artifact downloads and the force-cancel of the withheld verdict; the held check's reads of the queue branch and of the base's history are git's, of the public repository, with no token.

## A failure the group did not cause

On a merge group, a test that fails while no pull request of the group changes any of its inputs does not hold the group: the group did not cause the failure (root spec INFRA-6469 R14, INFRA-7800 R11's verdict policy).
ci-ok's step `Judge the failed test legs against the group's change` (`.github/actions/untouched-failures`) runs on the first attempt of a merge group, and of the merge bot's staging run, when a test job failed.
Only a merge group lands on its pass: the staging run's `ci-ok (dispatch)` gets the same verdict, but the merge bot still splits a staging group whose run concluded failure (`dispatchFailed` in `packages/envoy/internal/dispatch/mergebot/staging.go`), so a staging group is still held.
It runs `merge-bot-check untouched` through Bazel, which reads the R2 remote cache the legs fill: the run's attempt-1 jobs and their steps, leaving out ci-ok's own, each failed leg's failed-target file ([the failed targets](ci-job-test-arm64.md#the-failed-targets)), and the group's change, `git diff` from `base.txt`'s commit to the tested commit.
It reads the jobs as the merge bot reads a red group (`mergebotgithub.RunFailuresOf`, then `mergebot.FindCause`), and says pass only when every failed job is a test leg whose verdict was its one failed step, every file is complete, no job was cancelled beside them, and the change reaches no failed target: not through an input, a file ci.yaml executes, a global file, or a package whose BUILD file a target reads.
On pass, `ci-ok-judge.sh` accepts the failed test jobs, and only them; on fail or unknown it fails as before.
The legs stay failed, so the run still concludes failure and counts toward the failed-run bound; the step's summary names each failed target and whether the change reaches it, and its reading is kept as the artifact `ci-ok-untouched`.
The summary names no owner: INFRA-7800's record joins each failure to the owner of its fix in private (R10, R12).
A test that a pull request of the group reaches still fails the group, so a new intermittent fault in a changed test blocks, as a test seeded to fail does.
