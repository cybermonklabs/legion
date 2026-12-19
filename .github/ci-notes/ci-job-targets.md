# Notes for the targets job

The `targets` job of `.github/workflows/ci.yaml` validates the route, selects tests from the Bazel graph and uploads `ci-targets` for the test legs and the verdict.
It does not choose jobs through outputs: each job reads the event and dispatch inputs directly in its `if:`.
A refusal fails `targets`, so jobs that need it cannot start and `ci-ok` fails.
The validator exposes its already-written route as a step output for `targets`' own graph-check condition; no job admission condition reads it.

## What a run tests, and where

What a run tests, and where, is the Bazel graph's. `targets` validates the run's route (`.github/scripts/ci-route.sh`), finds the commit the change is measured against, and, on every route but a pull request's, selects the tests of `//...` that the route keeps, finds each test's machine class, and splits each class across the legs of its test job (`.github/scripts/ci-targets/targets.py`), which writes each job's leg numbers: as many as its selection needs, at least one, so each test job builds its matrix from that output.
Each leg runs `bazel test` over its part (`.github/scripts/ci-leg.sh`), and ci-ok is the verdict over every job.
Every job's `if:` reads the event alone (the event, the ref, the actor and the dispatch's inputs), never a job's output; `ci-route.test.sh` holds those conditions to the routes `ci-route.sh` admits.
ALL stands for the condition below, which each job writes out in full: every run but a dispatch that names a job or a release.
The test jobs write it behind `github.event_name != 'pull_request' &&`, since a pull request's run starts no test job ([the gate](#the-pull-request-gate)).

```
github.event_name != 'workflow_dispatch'
|| (github.ref == 'refs/heads/main' && inputs.job == '' && inputs.two-builds-previous == '')
|| (startsWith(github.ref, 'refs/heads/force-march/')
    && (github.triggering_actor == 'sjawhar' || github.triggering_actor == 'sjawhar-agent[bot]'))
```

The graph checks run once on each admitted route but a pull request's: last in `test-arm64` leg 1 wherever that job runs; otherwise in `targets`, on release and named non-arm64 routes ([the graph checks](#the-graph-checks)).
The latter placement reads the validator's route step output, not another event selector, and changes no population.
A pull request's run runs none, as it starts no test job.

## The job layout

The workflow has nine job definitions.
The graph-selected test jobs are `test-arm64`, `test-x86_64` and `test-browser`, each with the legs its selection needs, at most 12, 15 and 7 ([legs from the selection](#legs-from-the-selection)).
The other jobs are `gate` (a pull request's alone: [the pull-request gate](#the-pull-request-gate)), `targets`, `pr-title`, `private-names`, `daily-report` and `ci-ok`.
No job builds the listener image: `test-x86_64`'s image leg builds it for the tests that read it ([the listener image](ci-job-test-x86_64.md#the-listener-image)).
`pr-title` holds the pull-request quality report as well as the text check; `targets` neither produces nor waits for that report.

A new test joins CI through its Bazel target and declared inputs, not a job catalog, configuration manifest, path filter or label.
The [test guide](../../docs/solutions/github/join-a-job-to-the-ci-router.md) gives the required declarations.

## Routes and events

`.github/scripts/ci-route.sh` validates the event, ref, actor and dispatch inputs before any other work.
Its `WORK_JOBS`, `TRAIN_PREFIX`, `TRAIN_ACTORS` and `MERGE_BOT_PREFIX` declarations define the named jobs, the authorized train dispatches and the branches whose push is the merge bot's.

| Route | Trigger | Selected population |
| --- | --- | --- |
| `pull_request` | Pull request that is not a draft, on every event, a label's too; it starts no test job ([the gate](#the-pull-request-gate)) | None: `targets` checks the route and selects nothing |
| `group` | Merge group, authorized train dispatch, or the merge bot's staging push | Every required test; the test cache answers the tests the change did not touch |
| `full` | Schedule or unnamed dispatch of main | Every eligible test |
| `release` | Off-main dispatch naming only `two-builds-previous` | `release-comparison` tests, all in `test-x86_64` |
| `named` | Dispatch naming a work job | That class's whole eligible population |

No route selects `ci-inner` tests directly: their wrappers run them.

There are no workflow-level path filters: every change starts the workflow and the graph selects its tests.
A draft pull request runs `gate`, which cancels its older heads' runs and decides `draft`, `pr-title`, which runs the quality report alone, and `ci-ok`, and skips `targets`; `ci-ok` posts `ci-ok (not tested: a draft)`, so no draft leaves a check named `ci-ok`. A label added to or removed from a draft starts the same run as a draft's push: one group holds every run of a head, so a label run that skipped its jobs would cancel the push run and post skipped checks that GitHub counts as passes.
A pull request that is not a draft runs `gate`, `targets` and `pr-title` on each push and on each label added or removed, and no test job: the merge queue or a train tests the head ([the gate](#the-pull-request-gate)).
An edit of a pull request's title or body is checked by pr-title.yaml without rerunning CI.
The push trigger names the merge bot's branches alone (below): the merge queue or the bot's staging tests a tree before it merges, so a push to main starts no run.
The bypass checker dispatches main with `migration-base` when a push's head has no passing merge-group verdict, ends no passing train group's landing, and is not the squash commit of a pull request whose head carries the merge bot's passing `merge-bot` check (`.github/scripts/main-bypass-check.sh`).
The daily schedule tests main's tip, including tests no recent change reached, and runs the daily cache comparison.
A schedule uses `ci-schedule-<run id>` as its concurrency group so it cannot replace a pending bypass dispatch at the same commit.

An off-main dispatch must name a work job or `two-builds-previous`, unless it is an authorized train.
The merge bot's CI is ci.yaml's push trigger, which names its branches `automation/merge-bot/**` alone: each staging's `automation/merge-bot/<UUIDv7>/<n>`.
ci-route.sh routes such a push as `group` and refuses a push of any other branch; the bot binds the push run on its own branch, so it starts and cancels no run.
The run follows the group route's rules: `private-names` runs on its first attempt, ci-ok refuses its re-run attempts, its legs check the merged registry range, pr-title does not run, and its concurrency group is its own, never cancelled.
The queue's own merge group on `gh-readonly-queue/main/` still arrives as a `merge_group` event and routes as before.
`gh workflow run ci.yaml --ref <branch> -f job=test-x86_64 -f fresh=true` runs that complete class with `--nocache_test_results`.
This changes test-cache reuse, not selection or route.
A dispatch that names a job or release comparison has no aggregate `ci-ok` verdict.
Release and named runs are evidence for that workload, not full CI passes; running the graph checks changes neither population.

## The pull-request gate

A pull request's run of ci.yaml starts no test job: the merge queue or a train tests the head once, before it merges (dispatch://INFRA-6469/ask/b2cd254b-6b29-4fc0-a624-058720bb4d12).
Its `ci-ok` judges `gate`, `targets` and `pr-title` (which checks the title and also runs the quality report, whose result decides nothing), and the merge window's hold; `private-names` runs on no pull_request run, and `.github/workflows/private-names.yaml` scans a pull request's head instead ([private names](private-names.md#why-the-job-has-a-check-name-of-its-own-and-skips-a-forks-pull-request)).
So a test failure shows in the merge group or the train, not on the pull request.
The merge window's hold is dispatch://INFRA-7964/spec#b-r-ci-gate, whose label `merge-window:held` Dispatch writes and whose switch it holds.

The `gate` job runs on each pull_request run, a draft's too, and on no other route, beside `targets`, which does not wait for it.
It holds the run's only `actions: write`, so `targets` keeps `contents: read` on every route.
Its one step, `.github/scripts/ci-targets/gate.sh`, reads the pull request as GitHub gives it then, not the copy in its event: `pr-state.sh` makes one GraphQL read of its head and labels.
`gate.py decide` then takes the first row that matches, and names the check `ci-ok` posts its verdict under:

| The run | Decision | `ci-ok` posts | What it does |
| --- | --- | --- | --- |
| The pull request was a draft when its event came | `draft` | `ci-ok (not tested: a draft)`, passing | Judges nothing: `targets` skips a draft. |
| The state could not be read | `check` | `ci-ok`, judging its jobs | Checks the head as if there were no gate, and cancels nothing: a fact that cannot be read leaves the run's checks as they would be with no gate, as INFRA-7964's R13 says. |
| Its head is no longer the pull request's | `stale` | `ci-ok`, failing: a newer head exists | Cancels nothing. |
| `merge-window:held` stands, over a head whose `ci-ok` passed | `held` | `ci-ok`, failing, naming that pass | Cancels the head's older runs. |
| `merge-window:held` stands, over a head another of whose runs could still post a plain pass | `held` | `ci-ok`, failing, naming that run | Cancels the head's older runs: that run's pass could still come, before or despite its cancel. Such a run is one that has not ended and decided `check`, or whose decision is unknown: no record yet, one that could not be read, or one an earlier version of this gate wrote, such as `test`. A run that decided `draft`, `held` or `stale` posts no plain pass, so a hold over it needs no failing `ci-ok` of its own. A failure the hold does post is no red job for a Legion role, whether or not the hold still stands. Its check run's `output.title` is empty, so the judge starts its error message with the title too: the failed job's log and its annotation both read "Not tested: the merge window holds this pull request. ci-ok fails, gate decision held: …"; `reviewer.md`, `implementer.md` and `pod.md` read it as a hold, not a test failure, so it holds no review, pass or handoff; the run that the hold's end starts replaces it. |
| `merge-window:held` stands, over a head whose verdicts could not be read | `held` | `ci-ok`, failing | Cancels the head's older runs: a pass it could not read may stand. |
| `merge-window:held` stands, over a head with no pass | `held` | `ci-ok (not tested: the merge window holds this pull request)`, passing | Cancels the head's older runs. |
| Any other, the hold's end among them | `check` | `ci-ok`, judging its jobs | Judges `targets` and `pr-title`. |

No decision starts a test job: each test job needs `targets` alone, and its `if:` leaves out every pull_request run, so a pull request's run starts `gate`, `targets`, `pr-title` and `ci-ok` alone, no leg, no Postgres or NATS service and no graph check.
Off a pull request the gate is skipped, and GitHub's implicit `success()` over a test job's one need starts it once `targets` succeeded; a test job that needed the gate again would start on no route, since the skipped gate fails that `success()`.
`targets` checks the route on a pull request, warns about changelog fragments, and selects nothing: it sets up no Go and no Bazel and keeps no selection, so a pull request's run holds no `ci-targets` artifact for a reader of a run's legs.
`ci-ok`'s browser accounting skips a pull request's run, which ran no browser leg, and `ci-ok` accepts a test job its own `if:` skipped while `targets` succeeded.

A run that does not check its head never passes a plain `ci-ok`: it posts one only to fail it, for an older head and for a hold over a pass, so that pass does not admit the head to the queue while held.
Every other such run posts under a name of its own, which passes, because it did not fail: main's ruleset and the merge queue read a missing required check as no pass ("Expected"), while a failed `ci-ok` would read as a failure everywhere a failure is read, and a Legion reviewer holds its approval on a red required check. R4 (dispatch://INFRA-6469/spec) has Dispatch derive no result from a pull request's `ci-ok` that started at or after its results-read cutover, so a pull request's `ci-ok`, which tests nothing, reads as no passed or failed test there; that Dispatch change deploys before this workflow merges.
GitHub keeps the newest run of each check name, workflow and event on a head ([the evidence](../../docs/solutions/github/a-head-is-green-by-the-newest-run-of-each-check-name-workflow-and-event-INFRA-256.md)), so a draft's run or a run cancelled before its gate would otherwise leave a failed `ci-ok` that no later run replaces; a run whose gate gave no decision (cancelled before it, or failed) posts `ci-ok (not decided: the gate gave no decision)`.

A head's standing verdict is the newest plain `ci-ok` of this pull request's runs at the head, one for each run, the newest attempt's (`filter=latest`), leaving out each one the gate failed itself (`held`, `stale`).

Each attempt's record is one line of its `gate` job's log, `gate-record: <json>`, printed before any step that can fail: the whole record, so no reader joins it with anything else. It lives as long as the run's logs, which is the repository's artifact and log retention setting: 90 days (the organization's setting, its maximum allowed, read 2026-12-17; the repository's own endpoint answers 403 to the tokens agents hold, and an artifact asked for 90 days there expires after 90). The same record is `gate.json` in the attempt's `ci-gate-<attempt>` artifact, which holds the newest attempt's alone: when a job is re-run, GitHub deletes that job's artifacts of the attempt before (run 50068089689 kept `ci-gate-2` and lost `ci-gate-1` at a re-run), and `pr-state.sh` reads a run's current attempt's. INFRA-7964's `ci-gate` checker reads attempt N's record from that attempt's `gate` job log. Its fields: `decision` (one of `check`, `draft`, `stale` and `held`), `check` (the name `ci-ok` posts under), `kind` (`push`, or `label` for a run of any label's labeled or unlabeled event), `head` (the pull request's head as read, or the event's where the read failed or the run is a draft's), `event_head`, `run` (the run that `held` names, else null), `read` (whether the state was read), `why`, `run_id` and `run_attempt`. A record of a decision the gate no longer writes, such as `test`, reads as UNREAD, which passes nothing.
Each attempt's gate log holds exactly one such line, naming its own `run_id` and `run_attempt`; `gate.py record --log <file> --run-id <id> --run-attempt <n>` reads it back and answers UNREAD, never a decision, for a log with none, more than one, one that is no gate record, or one of another run or attempt, which is how INFRA-7964's `c-ci-gate-live` reads it.
The decision and why are also in the step summary.

A pull request's runs are grouped by the head their event carries ([concurrency](#concurrency-and-check-names)), so GitHub cancels no run of another head; `cancel-runs.sh` does, from the `gate` job, beside the selection: a push run, a draft's too, cancels the pull request's older runs of other heads, and a `held` decision the head's older runs too.
It cancels only runs older than its own (a lower run id; run ids rise and a re-run keeps its id), so a newer head's run that GitHub listed between the two reads stays.
It cancels runs of its own pull request alone, as GitHub lists them: GitHub lists in a run's pull requests every open pull request whose head branch or commit matches, so two open pull requests on one head branch share runs, and a hold on one cancels the other's run of that head.
A run of any label's labeled or unlabeled event checks its head again as a push run does, and decides the hold from the labels it reads, so adding and removing a label that means nothing, such as `ci-refresh`, gives a head a new `ci-ok` without a push.

Its API calls, all with the run's own token: a push run's `gate` makes two reads (the pull request, the branch's runs of ci.yaml) and one cancel for each older run it replaces; a run under a hold makes one more read (the head's `ci-ok` check runs) and one artifact download for each other run of the head.
Where the read of the pull request fails, the run checks its head as with no gate and cancels nothing.

## Graph selection and partitioning

`.github/scripts/ci-targets/targets.py#select` queries the tests of `//...` on every route that selects: a pull request's run selects nothing.
A merge group, the train and the merge bot's staging push request every required test, and Bazel's test cache answers the tests the change did not touch (root R6).
Bazel's test cache decides whether a selected test executes.

Tags choose machine classes: `browser` first, then `x86_64` without `browser`, otherwise arm64.
Class selection precedes partitioning, which changes where a test runs, never whether it runs.
One placement precedes the packing: where the selection holds a reader of the listener image, every reader goes to `test-x86_64`'s last leg, the image leg, which builds the image for them, and the class's other tests pack into the legs before it; with no reader there is no image leg ([the listener image](ci-job-test-x86_64.md#the-listener-image)).
With `.github/ci/test-times.json`, longest-processing-time packing uses each test's `uncached_seconds`, the measured sum of its uncached test-attempt times.
A selected test with no row still runs: its estimate is the selected job's nearest-rank 90th percentile, or the whole table's where the job has no measured test, or 60 seconds where the table has no measurements.
The `targets` job names every such test in a notice.
Without the table, each test is estimated at 60 seconds and named in a notice, so the packing deals the sorted labels to the legs in turn.
The table records each row's measurement runs; `head` names its original runs and `supplemental_heads` names later runs used for replacement rows. `bazel run //tools/bazelci/cmd/test-times -- table` writes a fresh table from leg artifacts (`gh run download <run> -p 'bazel-bep-*' -p ci-targets -D <artifacts>/<run>`), and refuses a run whose `ci-targets/selection.json` is missing, incomplete or of another run, or that lacks a leg of a job the manifest's `started` names, or that leg's invocation (or, for a leg of no test, its empty-part record): its samples would be partial. It is committed deliberately; there is no scheduled writer.
Each test leg logs its predicted serial test work, its actual uncached test-attempt work from the build-event file, and the ordinary Bazel command's wall time separately. Cached attempts contribute no executed work, and tests may run in parallel, so neither number is a prediction of wall time.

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

## Legs from the selection

The arm64 class, `test-arm64`, holds every test with neither the x86_64 nor the browser tag.
Each leg's steps run in the order `.github/scripts/ci-leg.sh`'s header gives; its leg steps are shared with the other two test jobs, which name them by their anchors.
Its matrix is the legs `targets` says the selection needs (at most 12, at least one).
Step conditions read the part through `ci-leg.sh restores`, the job's own step: a leg whose part is empty and whose entry says no docker (empty=true, a class that selected nothing) skips every restore, install and setup and runs only the leg's validate and verdict; the go-envoy-infra restore runs only in a leg whose part holds one of that entry's two host-go readers.
Where a leg's part needs nothing else a step provides, the script decides.

Each test job's matrix is the leg numbers `targets` writes for it, 1 to the count its selection needs, so a run starts no leg beyond what its tests fill.
A class takes one leg for each 600 seconds of estimated work (`LEG_SECONDS`, developing-ci's ten-minute bar), or for each of its longest test's where that is longer, since no leg ends before its longest test.
It takes at least one leg, no more legs than tests, and no more than its job's maximum, 12, 15 and 7, the fixed counts every run took before.
A class that selected nothing still takes one leg: GitHub fails a job whose matrix has no row ("Matrix vector 'leg' does not contain any values", `actions/runner`'s `WorkflowTemplateConverter.cs`), and no job's `if:` may read a selection, so the job cannot skip itself.
That leg's part is empty: `ci-leg.sh restores`, its first step after the download, writes `empty=true`, and every restore, install and setup step of the leg skips on that step output, so the leg runs only its checkout, its download, `ci-leg.sh`'s validate and verdict, which pass a validated empty part, and its upload.
An empty leg whose entry says `docker` is the exception: targets gave it the test Docker's canary, a `ci-step` test in no part, because the route kept the canary and its class selected no requires-docker test, so `restores` writes `empty=false`, and the leg sets up, runs the canary's step, and passes its empty part in validate and verdict.
On an empty `test-arm64` leg 1 two steps set up Go and Bazel for the graph checks, which run there.
A pull request's run starts 4 jobs whatever its selection: `gate`, `targets`, `pr-title` and `ci-ok`; a tiny merge group starts 7: `targets`, `pr-title`, `private-names`, one leg a class and `ci-ok`.
`.github/scripts/ci-route.test.sh` holds each route's count with every test job at its maximum (4 on a pull request and 38 on a merge group's first attempt), so a change that starts more jobs is seen.

## Tags and placements

No tag keeps a test off a route that tests: a pull request's run tests nothing, and every merge group, train and daily run requests every required test.
A slow test is made fast at its cause; the merge group still runs it.

`graph-audit` marks a graph audit that `.github/scripts/graph-checks.sh` runs itself; no route puts it in a test population, so no leg's part holds one.
The repository-cache fill still fetches it, and no target carries it yet.

## The check-state targets

A check that needs a check-state target's result runs it with `bazel test` on its label, at the head; in a merge group or train, a reader finds the target in the run's selection (artifact `ci-targets`) and its result in its leg (artifact `bazel-bep-<job>-<leg>`).
Dispatch reads no such artifact.
Each check-state target holds `//packages/contracts:check_state_contract` in its data, the `check.state_changed` contract: its payload's schema and CI-case lists (`packages/contracts/src/dispatch-api-issues.ts`) and the golden payload (`packages/contracts/fixtures/dispatch-events/check-state-changed.json`).
So a change to the contract reaches each of them through the graph, with no rule of the selector's own.
The targets are `//packages/daemon/internal/record:record_check_states_test`, `//packages/daemon/internal/intake:intake_check_states_test`, `//packages/envoy/cicase:cicase_check_states_test`, `//packages/envoy/internal/dispatch/model:model_check_states_test` and `//packages/envoy/internal/dispatch/mergewindow:mergewindow_check_states_test`.
The daemon parts carry `x86_64`; the intake part runs under `race = "on"`, the record part under a 300 s deadline, and the merge-window part with `DISPATCH_XID_REQUIRE_GAP_JUDGMENT=1`, which its storetest reads; the envoy parts run in the arm64 class.

Each check-state test runs once in a run.
`record_test`, `intake_test`, `model_test`, `mergewindow_test` and `cicase_test` skip the tests their part runs (`-test.skip` of the package's `CHECK_STATES_TESTS`).

## The graph checks

Every admitted route runs `.github/scripts/graph-checks.sh` exactly once, using the same command and arguments.
The last step of `test-arm64` leg 1 runs it on `group` and `full` routes, plus a dispatch naming `test-arm64`; every such route starts leg 1, since each class takes at least one leg, and an empty leg 1 sets up Go and Bazel for the checks first.
A pull request's run starts no test job, and so runs no graph check.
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

`graph_inputs.py` reads what CI executes from `bazel run //tools/bazelci/cmd/ci-executed`, never from a catalog.
Its cases: every executed or read file is read by a test target; each test that reads a directory whole holds every file there; no ignored directory holds a tracked file; Bazel's version pin and rc file are inputs of every test and Bun's version pin of every Bun test, and each pin an executed file names is an input of some test; some CI unit runs each test target; and the tree aggregates are whole.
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
`targets` writes `.github/scripts/edited-migrations-base.sh`'s answer to `base.txt`: the checked-out merge commit's first parent on a pull request, main's merge base under a group and on the merge bot's staging push, or the dispatch's `migration-base` or merge base with main.
The quality report's `pr-title` job runs that same writer independently over the same pull-request merge commit and reads its own `base.txt`.
It needs no selection artifact or job output; the report does not delay selection or the legs.
A main dispatch must supply `migration-base`.
The clone gate reads `inputs.migration-base` from the event payload as well, so a bypass run compares the pushed change's baseline with the commit before the push.
Each leg exports the result as `LEGION_BASE_SHA` and points origin/main there for tests that read that ref.
A leg chooses no base of its own: `ci-leg.sh validate` checks that `base.txt`'s commit is in the leg's checkout and is an ancestor of the leg's HEAD, and fails the leg by name otherwise.
Main can move between `targets` and a leg, and on a merge group whose group ahead merged in between, main's merge base with the group's head is that group's head: a leg that recomputed the base would compare with a newer commit than the one `targets` selected with, and run 49732616412 failed every leg that way.
A group must check all entries from main through its head because the queue can merge preceding entries on that group's passing verdict.
pr-title's payload reader uses that same range through .github/scripts/merge-group-entries.sh.

Every job that reads history fetches it once, after its checkout and before any step that reads it: `targets`, `pr-title` and each leg of the three test jobs run `.github/scripts/fetch-main-history.sh` as the step "Fetch HEAD's and main's history, without their files".
`actions/checkout` leaves the tree one commit deep with its files; the step adds HEAD's and main's whole history and the `legion-envoy-v*` tags without file contents (`--filter=blob:none`), so the checkout is a partial clone of origin and git fetches a file of an older commit when a reader reads it.
No script fetches the checkout's history after that: `edited-migrations-base.sh` and `ci-leg.sh validate` read git and refuse a shallow checkout by name, so a job that lost the step fails rather than fetching history of its own.
Their reads of commits run with `GIT_NO_LAZY_FETCH=1`, as do the base readers' checks that the checkout holds the base (`with-legion-base.sh`, the daemon API contract check, `postgres-service-settings.sh` and the quality report): in a partial clone git otherwise fetches from origin any commit a read names that the checkout lacks, so a base off HEAD's and main's history would be fetched and used rather than refused.
Git honours that variable from the 2024-04 security releases on (2.39.4, 2.43.4, 2.45.0, and Ubuntu's 2.43.0-1ubuntu7.x among them).
A test that reads a file of the base or of another older commit gets it from origin through git's lazy fetch, so it runs outside Bazel's sandbox, which denies the network: every such reader is tagged `no-sandbox`, and the macros that run a test in the checkout (`step_test`, `harness_test` with `checkout = True`, `bun_test` and `bun_script_test` with `checkout = True`, `dispatch_build_test`) refuse a target without that tag.
A sandboxed test reads no older commit's file: those that touch the checkout's git read its index alone (`bazel/bun/runner.sh`, `git_index = True`).
The x86_64 legs ran this way before the one fetch: their history step made the checkout a blobless partial clone, so validate's fetch of the base brought no file either.
`actions/checkout`'s own `fetch-depth: 0` is not used for this: it fetches every branch and every tag of the repository, 9,736 branches and 6,473 tags on 2026-12-16, and release.yaml's `legion_build`, which checks out that way with `filter: blob:none`, spent 68 to 86 s in its checkout step in runs 49700963666, 49706653580 and 49732607768, where the one fetch of HEAD, main and the release tags took 4.4 s and 33 MB from a development machine against 52.8 s and 403 MB for every ref.

A test that compares files at the base can read them from a change-base repository (`bazel/change_base.bzl`) instead of the checkout's history.
The repository reads `LEGION_BASE_SHA`, or the no-base fact, from Bazel's environment, where the leg exports it, and holds the bytes the base holds at the paths it names, a file's or each file below a directory's, read from the checkout's objects.
The test then reads the base inside the sandbox, and its key holds those bytes rather than the commit id, so a later base that holds the same bytes leaves its result cached.
`//packages/dispatch:check_clones` reads the clone baseline that way, and `//packages/envoy/internal/dispatch/store:store_test` the Dispatch store's migrations, with which its apply-order test pairs the head's.

`CI_COMPARISON_KIND=none` explicitly means there is no base.
`.github/scripts/edited-migrations-base.sh` alone writes it, in place of a commit, for a run outside GitHub Actions that names no event; `.github/scripts/ci-leg.sh` exports it in place of `LEGION_BASE_SHA` and refuses it in Actions, since a run of ci.yaml always has its base.
A run with a base carries no `CI_COMPARISON_KIND`.
`.github/scripts/with-legion-base.sh` runs its checker with the fact and no base variable, so the daemon API contract target and the Dispatch boundary check (`//.github/scripts:dispatch_boundary`), which inherit the fact, run their head-only rules.
Supporting checkers run their head-only rules, report that they compared no base and do not fetch one.
They refuse any other value, or that fact together with an explicit base.

## Concurrency and check names

A pull request's run keys on the pull request and the head its event carries, `ci-<number>-<head>`, whatever its event: a push, or a label added or removed. A newer run of a head cancels the older one in its group, which did the same work.
So a run for one head never cancels a run for another, in whatever order GitHub starts them; the `gate` job cancels the pull request's older runs of other heads ([the gate](#the-pull-request-gate)), and `tests-closed.yaml` joins the closed head's group when the pull request closes.
A cancelled run ends in about a minute: no job of it starts after the cancel, and a cancelled job skips its steps under `!cancelled()` (`ci-ok` and its judge step, off a merge group, and each test leg's evidence, upload and verdict).
Some work still runs after a cancel: each leg's post step that drains setup-bazel's remote cache for up to 60 s (`drain` in `.github/actions/setup-bazel/remote-cache.sh`).
Before runs keyed on their head, a newer push's run waited in the group of the run it cancelled until that run ended: over 2026-12-14T20Z to 2026-12-15T20Z, when `ci-ok` ran under `always()`, the wait held 235 of 1,319 pull-request runs, 688 minutes in all, 9.0 at the 90th percentile and 17.6 at most; 75 of those waited for the older run's `ci-ok`.
An off-main dispatch keys on its ref, named job and previous-build input and replaces an older dispatch of the same key.
A merge group or main dispatch keys on its commit and is not cancelled; scheduled runs have their own run-id key, and so does the merge bot's staging push (`ci-merge-bot-<run id>`), which is never cancelled, so nothing cancels the run the bot binds.
GitHub can still replace a pending run in the same concurrency group even when `cancel-in-progress` is false.

An off-main dispatch names its verdict `ci-ok (dispatch)`.
A dispatch starts no pr-title, since none of its steps checks anything there: a named job, a release comparison or the train starts only its route's jobs (a release comparison's dispatch, `targets` and `test-x86_64`); pr-title's name still gives a dispatch `pr-title (dispatch)`.
A dispatch runs on the branch head that a pull request also uses, so plain names would let a reader that takes check runs by name confuse the branch-tree result with the pull request's merge-tree result.
A main dispatch keeps the plain `ci-ok`: it is the bypass verdict on main's tip.
On a schedule pr-title is named `pr-title (schedule)` and checks no pull-request text.
On a draft pull request `pr-title` runs the quality report but skips text validation; a ready pull request validates its text before starting the report.
A skipped job's check is a pass, so the required-check name must not be attached to an event that checks nothing; GitHub posts a job its `if:` skipped under the literal text of its `name:` expression. Every pull_request event checks its head, a label's too, so every run of a pull request posts `ci-ok` and `pr-title`.
On a pull request `ci-ok` posts under the name the gate gives it: the plain `ci-ok` where the run checks its head or must fail it, and its own name otherwise, such as `ci-ok (not tested: a draft)` ([the gate](#the-pull-request-gate)).
The independent private-names check keeps the [merge-group shape](private-names.md#why-the-job-has-a-check-name-of-its-own-and-skips-a-forks-pull-request) rather than joining the aggregate verdict; on the merge bot's staging push it runs as `private-names`, on the first attempt alone. ci-ok needs it, and fails the staging push unless it ran and succeeded ([the verdict](#the-selection-and-the-verdict)).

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
The nonblocking [quality report](ci-job-lint.md#the-quality-report), its native Go-cache restore, Bun install, worktree, harness wait and artifact upload belong to `pr-title`, not selection.
`targets` retains host Go for the graph checks' `go list` on routes where it runs them.

`targets` uses `contents: read` alone; the `gate` job, before it on a pull request, holds `pull-requests: read` for its read of the pull request and `actions: write` for `cancel-runs.sh` alone, which cancels runs of its own pull request.
It uses arm64 because querying the graph does not need x86_64 and the runner pools queue separately.

## The selection and the verdict

The verdict is success only where every job `ci-ok` needs succeeded, or was skipped while `targets` succeeded, so that its skip came from its own `if:`; `private-names` is judged on the merge bot's staging push alone (below).
It runs on every route that starts every job, and on no dispatch that names a job or a release.
A re-run attempt of a merge group, the queue's or the merge bot's, fails it: a failed-only re-run keeps the jobs attempt 1 passed, so without the refusal attempt 2 could pass a group the queue already dropped.
On a pull request the gate names it ([the pull-request gate](#the-pull-request-gate)), and it starts only while the run is not cancelled (`!cancelled()`), so a run that a newer head or a hold cancelled posts no `ci-ok`: a job that `always()` starts after the cancel reads `cancelled()` false in its steps, so no step of it could fail such a run. Every other route does the same, except a merge group, which keeps `always()` (below).

The `ci-ok` job needs every other ci.yaml job, `private-names` and `daily-report` included: `private-names`, so that on a merge group and on the merge bot's staging push `ci-ok` posts only once the scan has ended; `daily-report`, which runs only on a run that owes the daily pair, so the scheduled run's verdict holds the daily comparison's.
It fails when `targets` fails or is skipped, or any needed job but `private-names` fails or is cancelled, but for a failed test job on a merge group whose failures the group did not cause (below).
On the merge bot's staging push, a push of `refs/heads/automation/merge-bot/`, it also fails unless `private-names` ran and succeeded, since the bot reads `ci-ok` alone; off that push it reads none of the scan's result.
The job itself runs under `!cancelled()`, after a failed or skipped job but on no cancelled run, except on a merge group, where it runs under `always()`.
Main's queue builds one entry at a time and waits up to 180 minutes for `ci-ok`, so a merge group cancelled by hand must still post `ci-ok`'s failure, within minutes; nothing waits behind a merge-group run in its group, so this costs one short job.
The queue's own replacements and removals are force-cancelled by `.github/scripts/cancel-started-act.sh`, which ends `always()` jobs too, and the queue reads no check of those runs.
Under `always()` on every route, as #9174 left it, a cancelled pull-request run started its `ci-ok` on a runner after the cancel, and the run ended only when that verdict did, holding the next run of its group.
Over the day above, 89 cancelled runs ran such a `ci-ok`, 101 billed minutes (each job rounded up to a whole minute), each waiting for a runner 5.4 minutes at the median and 16.6 at most.
The count is every first-attempt `ci-ok` of a cancelled ci.yaml run that started and ended neither `skipped` nor `cancelled`: `ci-ok` needs every other job, so in a run that ended `cancelled` such a `ci-ok` can only have started after the cancel, since one that started before it is cancelled with the run.
A skipped work job is accepted only with successful `targets`, so the skip came from its event condition rather than a failed selection.
Its first step fails it on any attempt but the first of a merge group, the queue's or the merge bot's staging push: a failed-only re-run keeps the jobs attempt 1 passed, and the queue and the bot read attempt 1.
Before it judges, a run whose group the queue no longer holds gets no verdict: ci-ok force-cancels the run, so its check run concludes cancelled ([the withheld verdict](group-held.md#the-withheld-verdict)).

Off a pull request, before judging job results, ci-ok downloads `ci-targets` and the `bazel-bep-test-browser-<leg>` artifacts; a pull request's run keeps no selection and runs no browser leg.
Its browser row accounting matches `browser-expected.json` to the selected browser labels and requires exactly one record per expected target, with every owed blob and row list.
Missing, duplicate or unexpected records fail by name.
The final verdict, `.github/scripts/ci-ok-judge.sh`, runs under `!cancelled()` (under `always()` on a merge group, as its job), so a row-accounting failure is reported alongside job failures.
`ci-ok` is the job's own check in the correct workflow suite; no job of ci.yaml needs `checks: write`.
`contents: read` permits checkout, and `actions: write` permits artifact downloads and the force-cancel of the withheld verdict; the held check's reads of the queue branch and of the base's history are git's, of the public repository, with no token.

## A failure the group did not cause

On a merge group, a test that fails while no pull request of the group changes any of its inputs does not hold the group: the group did not cause the failure (root spec INFRA-6469 R14, INFRA-7800 R11's verdict policy).
ci-ok's step `Judge the failed test legs against the group's change` (`.github/actions/untouched-failures`) runs on the first attempt of a merge group, and of the merge bot's staging push, when a test job failed.
Only a merge group lands on its pass: the staging push's `ci-ok` gets the same verdict, but the merge bot still splits a staging group whose run concluded failure (`packages/envoy/internal/dispatch/mergebot/staging.go`), so a staging group is still held.
It runs `merge-bot-check untouched` through Bazel, which reads the R2 remote cache the legs fill: the run's attempt-1 jobs and their steps, leaving out ci-ok's own, each failed leg's failed-target file ([the failed targets](ci-job-test-arm64.md#the-failed-targets)), and the group's change, `git diff` from `base.txt`'s commit to the tested commit.
It reads the jobs as the merge bot reads a red group (`mergebotgithub.RunFailuresOf`, then `mergebot.FindCause`), and says pass only when every failed job is a test leg whose verdict was its one failed step, every file is complete, no job was cancelled beside them, and the change reaches no failed target: not through an input, a file ci.yaml executes, a global file, or a package whose BUILD file a target reads.
On pass, `ci-ok-judge.sh` accepts the failed test jobs, and only them; on fail or unknown it fails as before.
The legs stay failed, so the run still concludes failure and counts toward the failed-run bound; the step's summary names each failed target and whether the change reaches it, and its reading is kept as the artifact `ci-ok-untouched`.
The summary names no owner: INFRA-7800's record joins each failure to the owner of its fix in private (R10, R12).
A test that a pull request of the group reaches still fails the group, so a new intermittent fault in a changed test blocks, as a test seeded to fail does.
