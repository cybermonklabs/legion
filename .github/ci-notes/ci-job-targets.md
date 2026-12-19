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
```

The graph checks run exactly once per admitted route: last in `test-arm64` leg 1 wherever that job runs; otherwise in `targets`, on release and named non-arm64 routes ([the graph checks](#the-graph-checks)).
The latter placement reads the validator's route step output, not another event selector, and changes no population.
A pull request's run whose [gate](#the-pull-request-gate) tests nothing runs none, as it runs no test.

## The job layout

The workflow has ten job definitions.
The graph-selected test jobs are `test-arm64`, `test-x86_64` and `test-browser`, each with the legs its selection needs, at most 12, 15 and 16 ([legs from the selection](#legs-from-the-selection)).
The other jobs are `gate` (a pull request's alone: [the pull-request gate](#the-pull-request-gate)), `targets`, `pr-title`, `quality`, `private-names`, `daily-report` and `ci-ok`.
No job builds the listener image: `test-x86_64`'s image leg builds it for the tests that read it ([the listener image](ci-job-test-x86_64.md#the-listener-image)).
`quality` holds the pull-request quality report, which no job needs; `pr-title` holds the text check alone, and `targets` neither produces nor waits for the report.

A new test joins CI through its Bazel target and declared inputs, not a job catalog, configuration manifest, path filter or label.
The [test guide](../../docs/solutions/github/join-a-job-to-the-ci-router.md) gives the required declarations.

## Routes and events

`.github/scripts/ci-route.sh` validates the event, ref, actor and dispatch inputs before any other work.
Its `WORK_JOBS`, `TRAIN_PREFIX`, `TRAIN_ACTORS` and `MERGE_BOT_PREFIX` declarations define the named jobs, the authorized train dispatches and the branches whose push is the merge bot's.

| Route | Trigger | Selected population |
| --- | --- | --- |
| `pull_request` | Pull request that is not a draft; its tests run only where the [gate](#the-pull-request-gate) lets them | Impacted tests, except `slow` and `merge-group-placement` |
| `group` | Merge group, authorized train dispatch, or the merge bot's staging push | Every required test, including `slow` and `merge-group-placement`, except `merge-group-excluded`; the test cache answers the tests the change did not touch |
| `full` | Schedule or unnamed dispatch of main | Every eligible test; a dispatch, unlike the schedule, excludes `merge-group-excluded` |
| `release` | Off-main dispatch naming only `two-builds-previous` | `release-comparison` tests, all in `test-x86_64` |
| `named` | Dispatch naming a work job | That class's whole eligible population, including `slow` and `merge-group-placement` |

No route selects `ci-inner` tests directly: their wrappers run them.
The ask-card exclusions use these existing routes; they add no route.
Ask-card runs on a reached pull-request selection, scheduled full and named `test-x86_64`, but not a merge group, train or manual-main full dispatch.
The pull-request and references browser shards follow the same exclusion; the full browser shards cover those rows on groups.

There are no workflow-level path filters: every change starts the workflow and the graph selects its tests.
A draft pull request runs `gate`, which cancels its older heads' runs and decides `draft`, and skips `targets` and its dependent test jobs; `ci-ok` posts `ci-ok (not tested: a draft)`, so no draft leaves a check named `ci-ok`.
A pull request that is not a draft runs `gate`, `targets`, `pr-title` and `quality` on each push, and its test jobs only where [the gate](#the-pull-request-gate) lets them: an approving review stands and the merge window does not hold it.
An edit of a pull request's title or body is checked by pr-title.yaml without rerunning CI.
The push trigger names the merge bot's branches alone (below): the merge queue or the bot's staging tests a tree before it merges, so a push to main starts no run.
The bypass checker dispatches main with `migration-base` when a push's head has no passing merge-group verdict, ends no passing train group's landing, is not the squash commit of a pull request whose head carries the merge bot's passing `merge-bot` check, and is not a member's squash whose `Train-Run: <run id>` and `Train-Member: #<pull request> <member head sha>` trailers name a passing group-route run of `ci.yaml` that merged that member head (`.github/scripts/main-bypass-check.sh`).
The daily schedule tests main's tip, including tests no recent change reached, and runs the daily cache comparison.
A schedule uses `ci-schedule-<run id>` as its concurrency group so it cannot replace a pending bypass dispatch at the same commit.

    name: ${{ (github.event_name == 'merge_group' || github.event_name == 'push' && github.run_attempt == '1') && 'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || 'private-names (not run)' }}
    if: ((github.event_name == 'merge_group' || github.event_name == 'push' && github.run_attempt == '1')) || github.event_name == 'schedule'
The queue's own merge group on `gh-readonly-queue/main/` still arrives as a `merge_group` event and routes as before.
`gh workflow run ci.yaml --ref <branch> -f job=test-x86_64 -f fresh=true` runs that complete class with `--nocache_test_results`.
This changes test-cache reuse, not selection or route.
A dispatch that names a job or release comparison has no aggregate `ci-ok` verdict.
Release and named runs are evidence for that workload, not full CI passes; running the graph checks changes neither population.

## The pull-request gate

A pull request's run of ci.yaml runs its test jobs only on a head that asks to merge: one where an approving review stands and the merge window does not hold the pull request.
`gate`, `targets`, `pr-title`, `quality` and `ci-ok` run on every push; entering the merge queue still needs a full green run, and the merge group still runs every required test, so no check the merge relies on is weaker.
It is two gates in one decision: the approval gate of INFRA-6469 (dispatch://INFRA-6469/ask/22e20d53-124b-4d57-930a-a5d3e84e8ab8, measured as 130,491 of the 330,821 runner-minutes a day of pull-request runs from 2026-12-10 to 12-16), and the merge window's hold of dispatch://INFRA-7964/spec#b-r-ci-gate, whose label `merge-window:held` Dispatch writes and whose switch it holds.

The `gate` job runs on each pull_request run, a draft's too, and on no other route, beside `targets`, which does not wait for it (a runner wait of six minutes for the gate would otherwise come before the selection's); the test jobs need both.
It holds the run's only `actions: write`, so `targets` keeps `contents: read` on every route.
Its one step, `.github/scripts/ci-targets/gate.sh`, reads the pull request as GitHub gives it then, not the copy in its event: `pr-state.sh` makes one GraphQL read of its head, labels and review decision, GitHub's reading of the ruleset's required review, which this repository keeps through later pushes (`dismiss_stale_reviews_on_push` is false), so a merge of main into an approved head still tests.
`gate.py decide` then takes the first row that matches, and names the check `ci-ok` posts its verdict under:

| The run | Decision | `ci-ok` posts | What it does |
| --- | --- | --- | --- |
| The pull request was a draft when its event came | `draft` | `ci-ok (not tested: a draft)`, passing | Tests nothing. |
| The state could not be read | `test` | `ci-ok` | Tests as if there were no gate, and cancels nothing: a fact that cannot be read runs CI in full, as INFRA-7964's R13 says. |
| Its head is no longer the pull request's | `stale` | `ci-ok`, failing: a newer head exists | Tests nothing, cancels nothing. |
| `merge-window:held` stands, over a head whose `ci-ok` passed | `held` | `ci-ok`, failing, naming that pass | Tests nothing, cancels the head's older runs. |
| `merge-window:held` stands, over a head another of whose runs could still post a plain pass | `held` | `ci-ok`, failing, naming that run | Tests nothing, cancels the head's older runs: that run's pass could still come, before or despite its cancel. Such a run is one that has not ended and decided `test` or `tested-before`, or whose decision is unknown, at any review state: a run can still decide `test` on an unapproved head, since this gate tests where it cannot read the pull request's state, before it reads the approval, and the hold's end decides `tested-before` before it reads the approval; and the approval's workflow starts no re-run under a hold. A run that decided `draft`, `unapproved`, `held`, `stale` or `testing-now` posts no plain pass, so a failing `ci-ok` for it would only stay the head's verdict after the hold ends wherever the hold's end posts under a name of its own, as `ci-ok (not tested: needs an approving review at this head)` on an unapproved head; with an approving review the hold's end tests the head or re-posts its standing pass, and that `ci-ok` replaces the failure. A failure the hold does post is no red job for a Legion role, whether or not the hold still stands. Its check run's `output.title` is empty, so the judge starts its error message with the title too: the failed job's log and its annotation both read "Not tested: the merge window holds this pull request. ci-ok fails, gate decision held: …"; `reviewer.md`, `implementer.md`, `core/implementer.md` and `pod.md` read it as a hold, not a test failure, so it holds no review, pass or handoff; an approval given under the hold starts the head's tests when the hold ends, and that test's `ci-ok` replaces it. |
| `merge-window:held` stands, over a head whose verdicts could not be read | `held` | `ci-ok`, failing | Tests nothing, cancels the head's older runs: a pass it could not read may stand. |
| `merge-window:held` stands, over a head with no pass | `held` | `ci-ok (not tested: the merge window holds this pull request)`, passing | Tests nothing, cancels the head's older runs. |
| A run of that label's event, at a head whose standing verdict passed | `tested-before` | `ci-ok`, judging its jobs | Tests nothing, re-posts the pass. |
| A run of that label's event, at a head another run tests now | `testing-now` | `ci-ok (run <id> tests this head)`, passing | Tests nothing; that run's `ci-ok` is the head's. |
| GitHub does not read the required review as approved | `unapproved` | `ci-ok (not tested: needs an approving review at this head)`, passing | Tests nothing. |
| Any other | `test` | `ci-ok` | Tests as the selection chose. |

A run that tested nothing never passes a plain `ci-ok`: it posts one only to fail it, for an older head and for a hold over a pass, so that pass does not admit the head to the queue while held.
Every other untested head has no `ci-ok` rather than a failed one, because it did not fail: main's ruleset and the merge queue read a missing required check as no pass ("Expected"), while a failed `ci-ok` would read as a failure where a failure is read: a Legion reviewer holds its approval on a red required check, while the approval is what starts the tests.
Dispatch derives no result for a Verification check from a `ci-ok` run that started at or after 2026-12-19T02:00:00Z (`CIOKEvidenceEnd` in `packages/envoy/internal/contracts/ci_ok.go`), since a pull request's run tests nothing from then; the newest `ci-ok` run from before then still decides such a check.
GitHub keeps the newest run of each check name, workflow and event on a head ([the evidence](../../docs/solutions/github/a-head-is-green-by-the-newest-run-of-each-check-name-workflow-and-event-INFRA-256.md)), so a draft's run, a hold lifted from an unapproved head, or a run cancelled before its gate would otherwise leave a failed `ci-ok` that no later untested run replaces; a run whose gate gave no decision (cancelled before it, or failed) posts `ci-ok (not decided: the gate gave no decision)`.

A head's standing verdict is the newest plain `ci-ok` of this pull request's runs at the head, one for each run, the newest attempt's (`filter=latest`), leaving out each one the gate failed itself (`held`, `stale`); a test run older than the head's newest `held` run counts as cancelled, since that hold cancelled it, so `testing-now` never names it.

A decision that tests nothing starts no test job: each test job needs `gate` and `targets` and its `if:` reads the gate's `tests` output, `none` for such a decision, so the run starts `gate`, `targets`, `pr-title`, `quality` and `ci-ok` alone, no leg, no Postgres or NATS service and no graph check.
Off a pull request the gate is skipped, and GitHub's implicit `success()` reads every job up the needs chain, so each test job's `if:` begins with `!cancelled() && needs.targets.result == 'success'`, its own status function.
The selection in `ci-targets` stays the graph's, since `targets` selects beside the gate, not after it; `ci-ok`'s browser accounting skips a run that tests nothing, which ran no browser leg, and `ci-ok` accepts a test job its own `if:` skipped while `targets` succeeded, and judges the decision instead.
The record of what such a run tested is `gate.json`'s decision and the skipped test jobs: the shared readers of a run's legs (`.github/scripts/leg_selection.py`, which `bazel/coverage-list.py` uses, and `tools/bazelci/cmd/test-times`) read the newest attempt's `gate.json` beside `selection.json`, so such a run reads as starting no test job, not as a partial run with every leg missing.
Both hold the log reader's contract: a record of another run, of another attempt than its artifact, or of a decision outside the closed set the gate writes is unread, never a decision, so no such record suppresses a leg a run owes; no record at all is a different answer, and the run then owes its selection's legs.

Each attempt's record is one line of its `gate` job's log, `gate-record: <json>`, printed before any step that can fail: the whole record, so no reader joins it with anything else. It lives as long as the run's logs, which is the repository's artifact and log retention setting: 90 days (the organization's setting, its maximum allowed, read 2026-12-17; the repository's own endpoint answers 403 to the tokens agents hold, and an artifact asked for 90 days there expires after 90). The same record is `gate.json` in the attempt's `ci-gate-<attempt>` artifact, which holds the newest attempt's alone: when a job is re-run, GitHub deletes that job's artifacts of the attempt before (run 50068089689 kept `ci-gate-2` and lost `ci-gate-1` at the approval's re-run), and `pr-state.sh` reads a run's current attempt's. INFRA-7964's `ci-gate` checker reads attempt N's record from that attempt's `gate` job log. Its fields: `decision` (one of `test`, `draft`, `stale`, `held`, `tested-before`, `testing-now` and `unapproved`), `check` (the name `ci-ok` posts under), `kind` (`push` or `held-label`), `head` (the pull request's head as read, or the event's where the read failed or the run is a draft's), `event_head`, `run` (the run that `held`, `tested-before` or `testing-now` names, else null), `read` (whether the state was read), `why`, `run_id` and `run_attempt`.
Each attempt's gate log holds exactly one such line, naming its own `run_id` and `run_attempt`; `gate.py record --log <file> --run-id <id> --run-attempt <n>` reads it back and answers UNREAD, never a decision, for a log with none, more than one, one that is no gate record, or one of another run or attempt, which is how INFRA-7964's `c-ci-gate-live` reads it.
The decision and why are also in the step summary.

When an approving review of a pull request of this repository comes, `.github/workflows/ci-approved.yaml` re-runs the newest run of the pull request's current head whose gate tested nothing for want of an approval or for a hold (`.github/scripts/ci-targets/start-approved-tests.sh`, `gate.py approved`); its new attempt reads the approval and tests the head.
Where that run has not ended, it cancels it first (it tests nothing, so its cancel loses nothing, and a run that has not ended cannot be re-run) and waits for it to end, as long as its own 60 minutes allow, since a measured cancel took 10 minutes 40 seconds; it waits as long for a run of the head that has not decided, whose gate reads the approval; and it does nothing where a run of the head passed, tested or tests now.
Where its job fails, a re-run of that one failed job starts the tests.
Its concurrency is keyed by the pull request and never cancels, so two quick approvals, of one head or two, start one re-run: the second waits and then finds the head under test.
It runs on `submitted` alone, and a dismissal re-runs nothing: a dismissed review removes an approval, and removing one cannot make an untested head testable (INFRA-7964's merge-bot session, 2026-12-17).
Where a dismissed request for changes leaves the required approvals standing, the next approval or push tests the head.
The re-run keeps the event `pull_request`, so its `ci-ok` is the head's `ci-ok` under the same check name, workflow and event; the tests never run in the `pull_request_review` run, whose checks would be keyed apart from the push run's, and whose event the legs and the scripts they run would read through `GITHUB_EVENT_NAME`, which Bazel hands the tests through `env_inherit`.
A fork's `pull_request_review` token cannot hold `actions: write`, so an approval of a fork's pull request re-runs nothing: its maintainer re-runs the head's run.

A pull request's runs are grouped by the head their event carries ([concurrency](#concurrency-and-check-names)), so GitHub cancels no run of another head; `cancel-runs.sh` does, from the `gate` job, beside the selection: a push run, a draft's too, cancels the pull request's older runs of other heads, and a `held` decision the head's older runs too.
It cancels only runs older than its own (a lower run id; run ids rise and a re-run keeps its id), so a newer head's run that GitHub listed between the two reads stays.
It cancels runs of its own pull request alone, as GitHub lists them: GitHub lists in a run's pull requests every open pull request whose head branch or commit matches, so two open pull requests on one head branch share runs, and a hold on one cancels the other's run of that head.
A run of another label's event than `merge-window:held` starts no job, and posts no check named `ci-ok` or `pr-title`: GitHub posts a job its `if:` skipped under the literal text of its `name:` expression.

Its API calls, all with the run's own token: a push run's `gate` makes two reads (the pull request, the branch's runs of ci.yaml) and one cancel for each older run it replaces; a run of the held label's event, and a push run under a hold, make one more read (the head's `ci-ok` check runs) and one artifact download for each other run of the head; a round of `ci-approved.yaml` makes the same three reads and its downloads, at most once a minute, and one re-run, after one cancel where the run has not ended.
Where a read fails, the run tests as with no gate, so a read failure costs runner time and never an untested pass.

## Graph selection and partitioning

`.github/scripts/ci-targets/targets.py#select` queries tests in the impacted universe on pull requests, and `//...` on every other route.
A merge group, the train and the merge bot's staging push request every required test, and Bazel's test cache answers the tests the change did not touch (root R6), so bazel-diff serves pull requests alone.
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
The table records each row's measurement runs; `head` names its original runs and `supplemental_heads` names later runs used for replacement rows. `bazel run //tools/bazelci/cmd/test-times -- table` writes a fresh table from leg artifacts (`gh run download <run> -p 'bazel-bep-*' -p ci-targets -D <artifacts>/<run>`), and refuses a run whose `ci-targets/selection.json` is missing, incomplete or of another run, or that lacks a leg of a job the manifest's `started` names, or that leg's invocation (or, for a leg of no test, its empty-part record): its samples would be partial. It is committed deliberately; there is no scheduled writer.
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

## Legs from the selection

The arm64 class, `test-arm64`, holds every test with neither the x86_64 nor the browser tag.
Each leg's steps run in the order `.github/scripts/ci-leg.sh`'s header gives; its leg steps are shared with the other two test jobs, which name them by their anchors.
Its matrix is the legs `targets` says the selection needs (at most 12, at least one).
Step conditions read the part through `ci-leg.sh restores`, the job's own step: a leg whose part is empty and whose entry says no docker (empty=true, a class that selected nothing) skips every restore, install and setup and runs only the leg's validate and verdict; the go-envoy-test restore runs only in a leg whose part holds readme_guard.
Where a leg's part needs nothing else a step provides, the script decides.

Each test job's matrix is the leg numbers `targets` writes for it, 1 to the count its selection needs, so a run starts no leg beyond what its tests fill.
A class takes the fewest legs the packing finds in which no leg's expected seconds run past 600 (`LEG_SECONDS`, developing-ci's ten-minute bar for a pull-request job), or past the leg's own longest test where that is longer, since no leg ends before its longest test. The packing is greedy, so a count it rejects can have a packing it does not find; it starts at a count none can beat, the exclusive seconds plus the memory-seconds over 8,000 MB spread at the longest allowance a leg.
Each leg pays its setup, about four minutes before its first test, whatever its tests take, so a selection whose tests Bazel runs four at a time takes as few legs as keep it within that bound. Replayed over the selections of the last 50 pull-request runs to finish (runs 49969620380 to 49984002767; 10 of them started no test job), with each new leg's executed tests at their measured times: the median run starts 23.5 test jobs, not 33.5, pays 83 minutes of setup, not 118, and ends in 18.0 minutes, not 20.7 (90th percentile 23.9, not 28.1); a run of about 90 selected tests starts 7 to 10 jobs, not 13 or 14. A 20-minute bound would start 10.5 jobs at the median and 37 minutes of setup, but end a medium run up to 10 minutes later. In a merge group, whose classes' tests outnumber their legs, every class takes its maximum, as it did.
A leg's time limit, where the table names none, is its setup, twice its expected seconds and 15 minutes, so a leg that stalls is cut within about an hour; a leg that holds forty 60 s tests run four at a time is cut at 50 minutes, not the 110 its summed seconds would give.
A class takes at least one leg, no more legs than tests, and no more than its job's maximum: 12 and 15, the fixed counts every run took before, and 16 for `test-browser`, one for each full-lane group of `packages/dispatch`. A group runs four Playwright workers (`cpu:4`, `exclusive`), so Bazel runs one group at a time; at 7 legs a merge group ran three back to back in one leg (test-browser leg 3 of run 49956005393, 1,738 s), the group's slowest. The table measures each group (the largest executed time of runs 49935263740, 49940964109 and 49956005393), and any two groups overrun a leg, so the full lane takes its 16 legs, a group each. It measures the pull-request lane's groups too (runs 49978081621 to 49982676857): 27 to 66 s each but one of 522 s, so a pull request that reaches all twenty browser tests runs them on 3 legs, not 7.
A class that selected nothing still takes one leg: GitHub fails a job whose matrix has no row ("Matrix vector 'leg' does not contain any values", `actions/runner`'s `WorkflowTemplateConverter.cs`), and no job's `if:` may read a selection, so the job cannot skip itself.
That leg's part is empty: `ci-leg.sh restores`, its first step after the download, writes `empty=true`, and every restore, install and setup step of the leg skips on that step output, so the leg runs only its checkout, its download, `ci-leg.sh`'s validate and verdict, which pass a validated empty part, and its upload.
An empty leg whose entry says `docker` is the exception: targets gave it the test Docker's canary, a `ci-step` test in no part, because the route kept the canary and its class selected no requires-docker test, so `restores` writes `empty=false`, and the leg sets up, runs the canary's step, and passes its empty part in validate and verdict.
On an empty `test-arm64` leg 1 two steps set up Go and Bazel for the graph checks, which run there.
group_if="(github.event_name == 'merge_group' || github.event_name == 'push' && github.run_attempt == '1')"
for drift in name if first-attempt push-arm needs secret verdict; do

## Slow tests and placements

The graph's `slow` tag keeps a test out of pull requests; merge groups and the daily run still request it.
A suite leaves pull requests only when it runs longer than ten minutes (developing-ci's bar); its author tags it `slow` from a measurement, such as its `uncached_seconds` row in `.github/ci/test-times.json`.
The table never places a test and no step holds the tag to it: the selector reads the tags alone.
`merge-group-placement` already keeps a test off pull requests, so a test that carries it needs no `slow`.

The `merge-group-placement` tag keeps the full browser shards, the two-build work, the worker image build, and the real-cluster sandbox rigs that need a head-built image on the merge group and daily run rather than on pull requests.
The pull-request and references browser shards are selected by graph reach on pull requests whose [gate](#the-pull-request-gate) lets them test and included in the scheduled full run, but excluded from groups, trains and manual-main full dispatches.

`graph-audit` marks a graph audit that `.github/scripts/graph-checks.sh` runs itself; no route puts it in a test population, so no leg's part holds one.
The repository-cache fill still fetches it, and no target carries it yet.

## Test timeouts

Each test that no tag `manual` takes out of CI carries its Bazel `timeout` in its BUILD call (or the `.bzl` call that declares it), by the rule INFRA-6469's owner session decided: the shortest category that holds twice its longest passing attempt in CI's runs of the last 7 days, so a timeout goes down only where that maximum is at most half the new category; a test those runs never passed keeps main's timeout. A passing attempt the cache served counts, once per stored execution: it reports the time of the CI execution that stored it.
The timeouts of 2026-12-18 come from the build-event files of 292 `ci.yaml` runs of 2026-12-13 to 18 that ran tests (pull requests, merge groups that passed, failed or were cancelled, dispatches and scheduled runs), every such file on the box that measured them. A target written in a loop takes the longest of its group, and its line says so; 18 tests whose cache-served or own-run times reached more than half a shorter category keep main's timeout, as that session decided.
A measurement holds only for the tree it ran on: a test whose package (its directory or one under it) main changed after the window ended, 2026-12-18 01:42:38Z, keeps main's timeout, since no run has passed its current tree; its line says so. That held back 308 of the lowerings, `dispatch_alone_test` among them, whose seven HNSW freeze rows #8940 added after the window and which a 300 s timeout failed in run 50319847239.
A merge group's legs run at a load where a test takes two to three times its quiet time, so every lowered timeout also holds twice the slowest time its target recorded in any CI run in the data, any status, merge-group and pull-request legs included; the one target that fell short, `registry_test` (a failed attempt of 870.2 s in run 49518205898), keeps main's long.
A test whose call gives neither a timeout nor a size runs under `short`, 60 s, not Bazel's `moderate` (`bazel/timeouts.bzl`), so a new test that runs longer fails by name as Bazel's TIMEOUT, as does a test that slows past its timeout.
A `deadline` never raises the timeout: deadline.sh runs the test under the lesser of the two.
`.bazelrc` gives each category the same seconds everywhere: 60, 300, 900 and 4200.

On the `pull_request` route, `targets` runs `.github/scripts/ci-targets/timeout_raises.py` after `impacted.sh`, which writes the base's tests (`bazel query 'tests(//...)'` in the base's worktree, its server loaded by bazel-diff).
It compares each test's timeout at the head (its `timeout`, or the one its `size` implies) with the base's, or with `short` for a test the base does not hold, and fails the job by name for each raise whose line that sets it carries no comment: `timeout = "long",  # <why>`, or a comment on the line above.
It finds that line through the head rule's instantiation stack: the first `timeout =` line, from the BUILD file's call inward, past the macros under `bazel/`, which set no test's timeout.
Where `impacted.sh` wrote no base, the check says UNKNOWN and passes, as the selection then runs every test.
A lowered timeout needs no reason.

## The check-state targets

A check-state target is proved where it ran: a reader finds the target in the run's selection (artifact `ci-targets`) and its result in its leg (artifact `bazel-bep-<job>-<leg>`).
A Verification check names the job that runs it, never `ci-ok`, which Dispatch refuses in a new check and reads as no run from 2026-12-19T02:00:00Z on.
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
On a pull request whose [gate](#the-pull-request-gate) tests nothing, the gate's `tests` output is `none`, no test job starts, and so no graph check runs.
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
`targets` writes `.github/scripts/edited-migrations-base.sh`'s answer to `base.txt`: the checked-out merge commit's first parent on a pull request, main's merge base under a group and on the merge bot's staging push, or the dispatch's `migration-base` or merge base with main.
The quality report's `quality` job runs that same writer independently over the same pull-request merge commit and reads its own `base.txt`.
It needs no selection artifact or job output; the report does not delay selection or the legs.
A main dispatch must supply `migration-base`.
The clone gate reads `inputs.migration-base` from the event payload as well, so a bypass run compares the pushed change's baseline with the commit before the push.
Each leg exports the result as `LEGION_BASE_SHA` to Bazel's client environment, for the change-base repositories below, and points origin/main there for tests that read that ref; `REGISTRY_MODE`, `REGISTRY_HEAD_SHA` and `REGISTRY_BASE_SHA` stay in that environment too, for a repository rule, and no test inherits any of them.
A test reads the base, and the commit the leg tests, from the leg's change-range file (`$RUNNER_TEMP/change-range.env`), whose path it inherits as `LEGION_CHANGE_RANGE_FILE` and which `bazel/sh/checkout.sh` reads when the test runs, never from its own environment: both commits change on every run, a test's environment is in its action key, and a file no target declares is not.
Three checks refuse a test whose environment names `GITHUB_SHA`, `LEGION_BASE_SHA`, `REGISTRY_BASE_SHA` or `REGISTRY_HEAD_SHA`, and a test that reads the file and is not `external`.
The repository's test macros (`bazel/sh/defs.bzl`'s `change_range_error`, called where `deadline_test`, the service tests and the Go test macros decide a test's `env`, `env_inherit` and tags) refuse it when its BUILD file loads.
`timed_service_test` refuses it at analysis, from its service's `env_inherit` and its own tags.
`.github/scripts/run_values.py`, which `graph-checks.sh` runs, holds every test rule of the graph, a manual one and one an upstream rule declares directly too, to the same two rules, by the environment it runs with: its own `env` and `env_inherit` and, through each `test` edge of a `service_test` and `service` edge of a `timed_service_test`, those of what it runs.
Such a reader keeps `external` until it declares as data the base's bytes it compares and, where it judges a merged range commit by commit, that range's history.
A run names its range by the file or by its environment, never both: beside the file, `checkout.sh` and `registry_test` refuse a value of those variables in the environment, so a local run's `--test_env=LEGION_BASE_SHA=<commit>` cannot reach CI, whose every leg passes the file.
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
A sandboxed test reads no older commit's file: those that touch the checkout's git read its index alone (`bazel/bun/runner.sh`, `git_index`).
The x86_64 legs ran this way before the one fetch: their history step made the checkout a blobless partial clone, so validate's fetch of the base brought no file either.
`actions/checkout`'s own `fetch-depth: 0` is not used for this: it fetches every branch and every tag of the repository, 9,736 branches and 6,473 tags on 2026-12-16, and release.yaml's `legion_build`, which checks out that way with `filter: blob:none`, spent 68 to 86 s in its checkout step in runs 49700963666, 49706653580 and 49732607768, where the one fetch of HEAD, main and the release tags took 4.4 s and 33 MB from a development machine against 52.8 s and 403 MB for every ref.

A test that compares files at the base can read them from a change-base repository (`bazel/change_base.bzl`) instead of the checkout's history.
The repository reads `LEGION_BASE_SHA`, or the no-base fact, from Bazel's environment, where the leg exports it, and holds the bytes the base holds at the paths it names, a file's or each file below a directory's, read from the checkout's objects.
The test then reads the base inside the sandbox, and its key holds those bytes rather than the commit id, so a later base that holds the same bytes leaves its result cached.
`//packages/dispatch:check_clones` reads the clone baseline that way, and `//packages/envoy/internal/dispatch/store:store_test` the Dispatch store's migrations, with which its apply-order test pairs the head's.

`CI_COMPARISON_KIND=none` explicitly means there is no base.
`.github/scripts/edited-migrations-base.sh` alone writes it, in place of a commit, for a run outside GitHub Actions that names no event; `.github/scripts/ci-leg.sh` exports it in place of `LEGION_BASE_SHA` and refuses it in Actions, since a run of ci.yaml always has its base.
A run with a base carries no `CI_COMPARISON_KIND`.
`.github/scripts/with-legion-base.sh` runs its checker with the fact and no base variable, so the daemon API contract target, which inherits the fact, runs its head-only rules.
Supporting checkers run their head-only rules, report that they compared no base and do not fetch one.
They refuse any other value, or that fact together with an explicit base.

## Concurrency and check names

A pull request's run keys on the pull request and the head its event carries: a push run on `ci-<number>-<head>`, a run of `merge-window:held`'s labeled or unlabeled event on `ci-<number>-<head>-held`, each cancelling the run before it in its own group, and a run of another label's event on `ci-<number>-label-<run id>`, which cancels nothing.
So a run for one head never cancels a run for another, in whatever order GitHub starts them, and a label run never cancels a push run; the `gate` job cancels the pull request's older runs of other heads ([the gate](#the-pull-request-gate)), and `tests-closed.yaml` joins the closed head's push group when the pull request closes.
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
On a draft pull request `pr-title` skips text validation; a ready pull request validates its text.
A skipped job's check is a pass, so the required-check name must not be attached to an event that checks nothing; GitHub posts a job its `if:` skipped under the literal text of its `name:` expression, so a run of another label's event than `merge-window:held`, which skips every job, posts no check named `ci-ok` or `pr-title`.
On a pull request `ci-ok` posts under the name the gate gives it: a run that tested nothing posts a plain `ci-ok` only to fail it, and its own name otherwise, such as `ci-ok (not tested: needs an approving review at this head)` ([the gate](#the-pull-request-gate)).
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
The nonblocking [quality report](ci-job-lint.md#the-quality-report), its native Go-cache restore, Bun install, worktree, harness wait and artifact upload belong to the `quality` job, not selection.
`targets` retains host Go for the graph checks' `go list` on routes where it runs them.

`targets` uses `contents: read` alone, and no step of it sets GH_TOKEN; the `gate` job, before it on a pull request, holds `pull-requests: read` for its read of the pull request and `actions: write` for `cancel-runs.sh` alone, which cancels runs of its own pull request. The jj pin-change step below verifies attestations committed beside the pin, so it needs no token.
It uses arm64 because querying the graph does not need x86_64 and the runner pools queue separately.

## A jj pin change proves its archive's provenance

`.github/actions/install-jj` fetches the jj that the `jj` and `jj-aarch64` rows of `.github/ci-tools.yaml` pin by its release download address, holds the tarball to the row's `primary_digest` and the binary to its `digest`, and reads no GitHub API.
A digest proves only that CI installs the bytes a person pinned, so `targets`' step "Verify the attestation of each archive a changed jj pin names" proves once, when a pin moves, which build made them.
Its script, `.github/scripts/jj-pin-attestation.sh`, reads both rows at the run's base ([the comparison base](#the-comparison-base)) and at the head.
A row's pin is the release it names, the binary its `digest` holds, and the archive its `primary` and `primary_digest` name: where none of them moved, the step says that the jj pin did not change and reads no archive and no attestation.
Where a pin moved, the row must name `signer_workflow`, the path of the workflow that publishes its repository's releases, and `source_ref`, the ref that workflow publishes from (for `sjawhar/jj`, `.github/workflows/sami-build.yml` and `refs/heads/sami`); a changed row that names either not at all fails before any read.
Then the script fetches the row's archive from its `primary`, held to its `primary_digest`, and verifies it against the attestations committed beside the pin, `.github/ci-tools-attestations/sha256-<archive's sha256>.jsonl`, GitHub's attestations of that archive one bundle a line, and the trusted root the base commit holds beside them, `.github/ci-tools-attestations/trusted-root.jsonl` (what `gh attestation trusted-root` writes), read from the base as the base's manifest is: `gh attestation verify <archive> --bundle <that file> --custom-trusted-root <the base's root> --repo <owner>/<repo> --cert-identity https://github.com/<owner>/<repo>/<signer_workflow>@<source_ref> --source-ref <source_ref> --deny-self-hosted-runners`, as the repository's other verify steps do.
An attestation of the repository alone is one any of its workflows could have made on any ref, and a `workflow_dispatch` of the fork's release workflow on another branch publishes a release too.
`--cert-identity` compares the certificate's whole SubjectAlternativeName, its workflow and the ref of its run, where gh 2.98.0's `--signer-workflow` accepts any workflow whose path begins with the one named, and `--source-ref` is the ref the run was started on.
A bundle is signed data, pinned as the archive's sha256 is: a changed bundle, or one of another archive, does not verify.
gh answers an attestation that another workflow made in the words it answers one that does not verify, so where that verification fails, a second of the same bundle, `--repo <owner>/<repo> --source-ref <source_ref> --deny-self-hosted-runners --format json`, tells them apart.
The step fails on an attestation that does not verify, in gh's own words; on one that a run on another ref made, in gh's words, which name both refs; on one that another workflow made, naming its identity beside the one the row holds it to; and on an archive with no bundle committed, naming the release and the command that writes the bundle, `b=$(gh api repos/<owner>/<repo>/attestations/sha256:<archive's sha256> --jq '.attestations[].bundle | tojson') && printf '%s\n' "$b" > <the bundle's path>`, which writes nothing where gh fails, and saying that where GitHub holds none, a person decides that release; and, before any gh call, on a base commit that holds no trusted root, naming the command that writes it.
So a change that moves a jj pin commits the new archives' bundles beside it; no script moves a jj pin.
Both archives of the pinned release, `v0.46.0-sami.20261209-063922`, carry an attestation that `.github/workflows/sami-build.yml` made on `refs/heads/sami`, and their bundles are committed.
The step reads `signer_workflow` and `source_ref` from the head, so a change that moves a jj pin and rewrites either field proves the build the change itself names: a reviewer checks by hand any change to those two fields. It reads the trusted root from the base commit, not the head: a change that committed its own root, with bundles signed under it, would verify with neither field changed. So a root lands in a change of its own, which moves no pin, and its reviewer checks it with `gh attestation trusted-root | cmp - .github/ci-tools-attestations/trusted-root.jsonl`.
No step sets GH_TOKEN, and gh reads nothing over the network: it holds the committed bundle to the base's trusted root, so neither a GitHub API rate limit nor a Sigstore or GitHub TUF outage can fail a valid pin change. #10104's ci-route test requires that no step of `targets` sets GH_TOKEN. The root holds the keys Sigstore and GitHub published on the day it was written, and changes only when it is written again: a key Sigstore later withdraws stays trusted until then. A release whose attestation was signed under keys the root does not hold fails as one that does not verify; a change of its own writes the root again with `gh attestation trusted-root`, before the change that moves the pin to that release.
Its six minutes cover two archive fetches of at most 124 s each against a host that hangs (`ci_tools_curl`'s ladder) and, for each of the two rows, at most two verifications of about 4 s.
The checkout holds the base's commit (fetch-main-history.sh) and HEAD's files but no file of an older commit, so where the base's manifest or trusted root differs from HEAD's, the script's read of it fetches that blob from origin, and git's and the server's text from each fetch prints inside a stop-commands block.
`.github/scripts/jj-pin-attestation.test.sh`, the target `//.github/scripts:jj_pin_attestation_test`, holds its ten cases with a stand-in gh that answers as gh 2.98.0 does, in what the real `gh attestation verify` answered for each shape: an unchanged pin, a verified attestation, one that does not verify, one another workflow or ref made, a row that names neither, gh's words that carry a carriage return, which the refusal quotes on its own line with each carriage return a space, an archive with no bundle committed, an archive replaced under the same release and binary, which is verified, a base that holds no trusted root while the change commits one, and a change that commits a root of its own, which is held to the base's; it runs under the declared pyyaml tool, since ci-tools.sh reads the manifest with PyYAML; `.github/scripts/testdata/jj-pin-attestation/README.md` gives each command.

## The selection and the verdict

The verdict is success only where every job `ci-ok` needs succeeded, or was skipped while `targets` succeeded, so that its skip came from its own `if:`; `private-names` is judged on the merge bot's staging push alone (below).
It runs on every route that starts every job, and on no dispatch that names a job or a release.
A merge group's failed jobs may be re-run on the same commit, GitHub's standard retry ("Re-run failed jobs", `gh run rerun <run-id> --failed`): its re-run attempt runs `pr-title`, `private-names` and `ci-ok` as attempt 1 does, but for ci-ok's step that accepts failures the group did not cause, which judges attempt 1 alone ([below](#a-failure-the-group-did-not-cause)), and keeps the jobs attempt 1 passed on the same tree, since a group's head does not move. A re-run helps only a group the queue still holds: a failed group stays while a later group that holds it can still pass, and is removed otherwise (CONTRIBUTING.md), and a group the queue no longer holds gets no verdict on any attempt ([the withheld verdict](group-held.md#the-withheld-verdict)). Only the merge bot's staging run refuses its re-run attempts, since the bot reads attempt 1 alone.
On a pull request the gate names it ([the pull-request gate](#the-pull-request-gate)), and it starts only while the run is not cancelled (`!cancelled()`), so a run that a newer head or a hold cancelled posts no `ci-ok`: a job that `always()` starts after the cancel reads `cancelled()` false in its steps, so no step of it could fail such a run. Every other route does the same, except a merge group, which keeps `always()` (below).

The `ci-ok` job needs every other ci.yaml job but `quality`, the advisory quality report, whose check no ruleset requires; `private-names` and `daily-report` are among its needs: `private-names`, so that on a merge group and on the merge bot's staging push `ci-ok` posts only once the scan has ended; `daily-report`, which runs only on a run that owes the daily pair, so the scheduled run's verdict holds the daily comparison's.
Its `CI_OK_EXEMPT` names `quality` for the CI reading (ci-test-results' pinned `ci-reading-v23.py`), whose critical path judges every job but those the list names; a report that ended last would otherwise read as the run's path.
It fails when `targets` fails or is skipped, or any needed job but `private-names` fails or is cancelled, but for a failed test job on a merge group whose failures the group did not cause (below).
On the merge bot's staging push, a push of `refs/heads/automation/merge-bot/`, it also fails unless `private-names` ran and succeeded, since the bot reads `ci-ok` alone; off that push it reads none of the scan's result.
The job itself runs under `!cancelled()`, after a failed or skipped job but on no cancelled run, except on a merge group, where it runs under `always()`.
Main's queue builds one entry at a time and waits up to 180 minutes for `ci-ok`, so a merge group cancelled by hand must still post `ci-ok`'s failure, within minutes; nothing waits behind a merge-group run in its group, so this costs one short job.
The queue's own replacements and removals are force-cancelled by `.github/scripts/cancel-started-act.sh`, which ends `always()` jobs too, and the queue reads no check of those runs.
Under `always()` on every route, as #9174 left it, a cancelled pull-request run started its `ci-ok` on a runner after the cancel, and the run ended only when that verdict did, holding the next run of its group.
Over the day above, 89 cancelled runs ran such a `ci-ok`, 101 billed minutes (each job rounded up to a whole minute), each waiting for a runner 5.4 minutes at the median and 16.6 at most.
The count is every first-attempt `ci-ok` of a cancelled ci.yaml run that started and ended neither `skipped` nor `cancelled`: `ci-ok` needs every other job, so in a run that ended `cancelled` such a `ci-ok` can only have started after the cancel, since one that started before it is cancelled with the run.
A skipped work job is accepted only with successful `targets`, so the skip came from its event condition rather than a failed selection.
          want="job private-names carries \`name: \${{ $group_if && 'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || 'private-names (skipped)' }}\`: give it" ;;
    if) replace "$root/.github/workflows/ci.yaml" "    if: ($group_if) || github.event_name == 'schedule'" \
          "    if: \${{ ($group_if) || github.event_name == 'schedule' || github.event_name == 'workflow_dispatch' }}"
        want="job private-names carries \`if: ($group_if) || github.event_name == 'schedule' || github.event_name == 'workflow_dispatch'\`: give it" ;;
    # The shape before a merge group's failed jobs could be re-run: a re-run could not clear a
    # scan that an infrastructure failure cut.
    first-attempt) replace "$root/.github/workflows/ci.yaml" "    if: ($group_if) || github.event_name == 'schedule'" \
                     "    if: ((github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt == '1') || github.event_name == 'schedule'"
                   want="job private-names carries \`if: ((github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt == '1') || github.event_name == 'schedule'\`: give it" ;;
    # The shape before the merge bot's staging push: no run of the bot's push would post the check.
    push-arm) replace "$root/.github/workflows/ci.yaml" "    if: ($group_if) || github.event_name == 'schedule'" \
                "    if: (github.event_name == 'merge_group') || github.event_name == 'schedule'"
              want="job private-names carries \`if: (github.event_name == 'merge_group') || github.event_name == 'schedule'\`: give it" ;;
Before it judges, a run whose group the queue no longer holds gets no verdict: ci-ok force-cancels the run, so its check run concludes cancelled ([the withheld verdict](group-held.md#the-withheld-verdict)).

Except on drafts, before judging job results, ci-ok downloads `ci-targets` and the `bazel-bep-test-browser-<leg>` artifacts.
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
