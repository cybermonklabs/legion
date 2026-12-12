# Notes for the main CI workflow

The derivations and the history of the main CI workflow, `.github/workflows/ci.yaml`, and of how
its `targets` job reads what a run tests from the Bazel graph. Each `# why:` line of ci.yaml names
the notes section (in this file, or in .github/ci-notes/ci-caches.md) that holds the derivation or
the record its step, its job or its key rests on. In ci.yaml a comment block of at most two lines
stays where it is, beside the step or key it is about, until ci.yaml stands at the byte limit
`.github/scripts/check-workflow-files.sh#LIMIT`: then a derivation of two lines moves here too, as
that check's refusal says, and its place keeps a `# why:` line. A value's own arithmetic stays,
and so does a comment inside a `run:` body, which is shell and stays with its command.
In the text moved here, "this file" and "this workflow" refer to `.github/workflows/ci.yaml`,
where every one of these comments first stood.

## The jobs: every check a pull request or the merge queue runs

What a run tests, and where, is the Bazel graph's. No path filter, label, list of jobs or catalog
of configurations decides it, and no job's `if:` reads another job's output. ci.yaml holds nine
jobs, within the bound of ten a run may start:

- `targets` (ubuntu-24.04-arm) is the run's first job, and every work job needs it. Its first
  step, .github/scripts/ci-route.sh, names the run's route and refuses a run no route admits
  ([the routes](#the-routes-and-the-condition-every-job-carries)), so a refused run fails
  `targets` and starts no work job. It then finds the commit the change is measured against
  ([the base](#the-commit-a-change-is-measured-against)), selects the tests the change reaches
  and splits each machine class across the legs of its test job
  ([the selection](#how-targets-selects-each-legs-tests-from-the-graph)), uploads that selection
  as the artifact `ci-targets`, and runs the checks that ask Bazel about the whole tree
  ([below](#the-checks-targets-runs-over-the-whole-graph)). On a merge group it also runs the
  queue's cancel act ([the cancel act](#the-merge-queues-cancel-act-mains-queue-builds-each-group-on-top)),
  on every run the check against the priority pull requests
  ([why](#why-a-change-that-conflicts-with-a-priority-pull-request-fails)), and on a pull request
  the changelog fragment warnings ([Changelog base](#changelog-base)) and the quality report
  ([the quality report](#the-quality-report)).
- `pr-title` checks a pull request's text and posts nothing
  ([pr-title](#the-pr-title-job-what-it-checks-and-why-it-posts-nothing)).
- `test-arm64` (three legs, ubuntu-24.04-arm), `test-x86_64` (two legs, ubuntu-24.04) and
  `test-browser` (two legs, ubuntu-24.04 in the browser image's container) each run their part of
  one machine class's selected tests with `bazel test`, through the steps of
  .github/scripts/ci-leg.sh ([what a leg runs](#what-a-leg-runs-and-the-evidence-it-keeps)).
- `envoy-go-legs` and `envoy-go-race-docs` call .github/workflows/ci-job-envoy-go.yaml and
  .github/workflows/ci-job-envoy-go-race-docs.yaml: Envoy's five native unit legs and the
  document service's three native race legs, kept native until their port to Bazel targets lands
  ([what they run](#what-the-envoy-go-job-runs)).
- `private-names` runs on a merge group's first attempt and on the daily run, and posts the
  `private-names` check a merge group gets from no other run
  ([the private-names job](#the-private-names-job-on-a-merge-group)).
- `ci-ok` is the verdict over every other job but `private-names`
  ([the verdict](#the-verdict-ci-ok)).

Main's ruleset requires ci-ok and pr-title, and private-names once an administrator adds it after
.github/workflows/private-names.yaml reports it (.github/ci-notes/private-names.md); ci.yaml posts
private-names on a merge group alone, and runs that job on the daily run under the name
`private-names (schedule)`. The private-name check of a change's tree with the public rules is
also a Bazel test, `//.github/scripts:check_private_names`, which a test leg runs where the
change reaches it. The docs site's build on a push to main, and its GitHub Pages deploy, are
docs-pages.yaml's, a workflow of its own with no `on.push.paths` filter so the site builds on each
push to main.

What a workflow file of this repository holds, and where its longer shell bodies and prose go
instead, is the rule .github/ci-notes/README.md writes down. A new test joins CI by being a Bazel
test target beside its code: its tags say its machine class (`x86_64` or `browser`, else arm64),
and bazel-diff selects it on every change that reaches it. No list beside the jobs names it.
`bazel/test-inventory.sh`, which `targets` runs, holds every test file to a Bazel test target.

Caches. The test legs restore what their tests read before any step can write it
([why the order](#a-cache-restore-comes-before-every-step-that-can-write-a-path-it-names)):
every `test-arm64` leg restores go-daemon, for the tests that run the host go, and the elan home;
every `test-x86_64` leg restores the three earlier Dispatch builds the two-build tests read
([below](#the-earlier-dispatch-builds-the-two-build-tests-read)). Every leg sets Bazel up through
.github/actions/setup-bazel, which starts the remote cache and restores the shared repository
cache (.github/ci-notes/ci-caches.md#the-bazel-caches). No job of ci.yaml saves a Go family:
.github/workflows/ci-caches.yaml fills each on a push to main. setup-go caches nothing here
(`cache: false` on every step). setup-bun reads and writes its cache only on main
(.github/actions/setup-bun).

Runners: a job of this workflow, or of a workflow it calls, runs on ubuntu-24.04-arm unless it
needs an x86_64 machine, and runs on ubuntu-24.04 then. The two pools queue apart, and both
queue. On 2026-11-16 a job of this repository waited 456 s for an ubuntu-24.04 runner at the
median and 678 s at the 90th percentile; on the run that first moved jobs to arm64 (run
44069656523, 2026-11-17) the arm64 jobs that start a run or end it started in 7 to 23 s. So
`targets`, `pr-title`, `ci-ok` and the arm64 class run there
([why](#why-targets-pr-title-and-ci-ok-run-on-arm64)). A test needs an x86_64 machine, and
carries the `x86_64` tag, for a reason of its machine and not of its code: a tool with no arm64
row in .github/ci-tools.yaml (the Pulumi CLI, its docker plugin and uv), the pinned Oh My Pi
build, which .omp-pin names and whose release ships linux-x64 alone, Playwright on the runner's
own libraries, or an image of this repository built for linux/amd64. The `browser` class runs in
the browser image, which is built for linux/amd64 alone. Every Go cache family carries the
runner's architecture in its key, so a test moved from one class to the other reads a cold entry
until .github/workflows/ci-caches.yaml fills its family on the runner it moved to.

## Why CI runs on these events and no others

No `paths:`: every change starts this workflow, and `targets` selects what runs. No `branches:`
on pull_request: a pull request on any base is tested. No `edited`: a title or body edit starts
no run (pr-title.yaml checks those). A draft pull request runs every job, and
`ready_for_review` starts a run of the head it was marked ready at. No `closed`:
tests-closed.yaml cancels a closed pull request's run
([what a newer push cancels](#what-a-newer-push-cancels-and-what-is-never-cancelled)).
merge_group runs this workflow on the merge queue's commit of each queued group: `targets`
selects what the group's change reaches from main's commit under the group
([the base](#the-commit-a-change-is-measured-against)), and ci-ok reports there, so the required
checks pass on the merged tree before anything lands. No `push`: the queue tests every change on
the tree it lands as, so a run on a push to main would only test that tree again, and
.github/workflows/ci-caches.yaml fills the Go caches on that push instead.
workflow_dispatch of main is the bypass check's (.github/workflows/main-bypass-check.yaml): it
starts a run at main's tip when a commit reached main without a passing merge-group ci-ok, and
that run takes every test ([the full route](#the-routes-and-the-condition-every-job-carries)).
A dispatch of any other ref names one job, or names `two-builds-previous`, or is the train
([what a dispatch selects](#what-a-dispatched-run-of-a-branch-selects-and-when-to-name-a-job)),
and reports under names of its own
([why](#why-a-dispatched-run-off-main-reports-under-names-of-its-own)).
release-envoy-listener.yaml's release_publish dispatches it at each legion-envoy-v* tag it pushes,
naming the release before that one, and that run is the release comparison
([the release route](#a-dispatch-that-names-a-previous-build-runs-the-release-comparison)).
`schedule` starts one run a day at main's tip that takes every test
([the daily run](#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip)).
The `job`, `fresh`, `migration-base`, `two-builds-previous` and `round-trips` inputs belong to a
dispatch.

## The routes, and the condition every job carries

.github/scripts/ci-route.sh, the first step of `targets`, reads the event, the ref, the actor who
started the run and the dispatch's inputs, prints the run's route and refuses the runs no route
admits; its header lists both. The routes:

| Route | When | What `targets` selects | Jobs started |
| --- | --- | --- | --- |
| pull_request | a `pull_request` event | the tests bazel-diff finds impacted against the base, without those tagged `slow` or `merge-group-placement` | every job |
| group | a `merge_group` event; or a `workflow_dispatch` of a `refs/heads/force-march/` ref that sjawhar or sjawhar-agent[bot] started (the train) | the impacted tests, `slow` included, without those tagged `merge-group-excluded` | every job |
| full | a `schedule` event; or a `workflow_dispatch` of `refs/heads/main` naming neither `job` nor `two-builds-previous` | every test | every job |
| release | a `workflow_dispatch` off main naming `two-builds-previous` and no `job` | the tests tagged `release-comparison`, all of them `x86_64` | `targets` and `test-x86_64` |
| named | a `workflow_dispatch` naming one work job | that job's whole class, `slow` and `merge-group-placement` included | `targets` and that job |

Every route also leaves out the tests tagged `native-envoy-go`, every test of which a retained
native leg job runs ([what the envoy-go job runs](#what-the-envoy-go-job-runs)).

ci-route.sh decides nothing any other job reads: every job of ci.yaml reads the same event fields
directly in its `if:`, and no `needs` output. With ALL standing for

    github.event_name != 'workflow_dispatch'
    || (github.ref == 'refs/heads/main' && inputs.job == '' && inputs.two-builds-previous == '')
    || (startsWith(github.ref, 'refs/heads/force-march/')
        && (github.triggering_actor == 'sjawhar' || github.triggering_actor == 'sjawhar-agent[bot]'))

each test job and each retained leg job carries `ALL || inputs.job == '<its id>'`, `test-x86_64`
also `|| (inputs.two-builds-previous != '' && inputs.job == '')`, and `ci-ok` carries
`always() && (ALL)`; `pr-title` keeps its draft condition. Each job writes ALL out in full, so a
reader of one job's `if:` reads the whole of it. On a refused route `targets` fails, so whatever
these conditions say, every work job, which needs `targets`, is skipped.

.github/scripts/ci-route.test.sh holds the two in agreement: one case per route and per refusal,
each an event fixture (event, ref, actor, inputs), run through ci-route.sh and through every job's
`if:` with the shared expression evaluator, .github/scripts/workflow_expressions.py, so the jobs
the conditions start are exactly the route's jobs and a refusal fails the script. It also holds
that no condition reads a job's output, that `targets`' `timeouts` output is read by
`timeout-minutes` alone, that each test job's matrix is literal, that ci-ok needs every other job
and that no job of ci.yaml holds `checks: write`.

The ref and the actor are compared exactly in ci-route.sh, where GitHub's expressions ignore case:
a dispatch of refs/heads/Main is refused there although a job's `if:` reads it as main. Such a run
starts no work job, and ci-ok, whose `if:` reads it as a dispatch of main, concludes failure under
the plain name `ci-ok` on that branch's head.

## How targets selects each leg's tests from the graph

`.github/scripts/ci-targets/targets.py#select` runs after the route and the base, in the step
"Select each leg's tests from the graph":

1. The population: `tests(<universe>)` without the tests tagged `ci-inner`, the inner tests of
   the wrappers, which only their wrapper runs. On the pull_request and group routes the universe
   is what .github/scripts/ci-targets/impacted.sh wrote: bazel-diff between the base and HEAD,
   each commit hashed in this run (the base in a worktree of its own), or the one pattern `//...`
   where the base holds no MODULE.bazel or names another Bazel version in .bazelversion. On every
   other route it is `//...`. The one widening rule: on the pull_request and group routes, a
   change between the base and HEAD to a file a run of ci.yaml executes makes the universe
   `//...`, and Bazel's test cache decides what then executes. Those files are no test's input,
   so the graph cannot reach a test from them: ci.yaml, the workflows and local actions it calls,
   and the scripts their steps run and those scripts run in turn, which
   `.github/scripts/ci-targets/targets.py#executed_files` derives from their code (comments,
   docstrings, messages and step names excluded). Any other workflow, action or script reaches
   only the targets that declare it in `data` or `srcs`.
2. The classes, from the tags in the BUILD files: `browser`; `x86_64` without `browser`; arm64,
   the rest. Each class is one test job (`.github/scripts/ci-targets/targets.py#JOBS` holds each
   job's class and its number of legs, which must equal the job's literal matrix).
3. What the route leaves out or keeps: every route leaves out the tests tagged `native-envoy-go`,
   which a retained native leg job runs ([what the envoy-go job runs](#what-the-envoy-go-job-runs));
   pull_request leaves out the tests tagged `slow` or `merge-group-placement`
   ([holds and placements](#what-a-pull-request-leaves-out-holds-and-placements)); group leaves
   out those tagged `merge-group-excluded`; full keeps every other test; release keeps only the
   tests tagged `release-comparison`; named keeps the named job's class alone, `slow` and
   `merge-group-placement` included.
4. The partition of each class across its job's legs, which decides only where a test runs, never
   whether: with the times table, .github/ci/test-times.json, longest-processing-time packing over
   each test's `pack_s`, and a test the table holds no row for refuses the partition by name;
   without the table (the bootstrap), the sorted labels dealt to the legs in turn.
5. For each leg, its labels and what its preparation needs: `bun_checkout`, where a test of it
   reaches @bun_checkout's install through its data; `playwright`, where one reaches
   //packages/dispatch:e2e_data; `machine_watch`, where it holds a test that needs unprivileged
   user namespaces (`.github/scripts/ci-targets/targets.py#USERNS_TESTS`); and `daily`, its tests
   tagged `daily-compare`.
6. Each leg's time limit: its family's measured limit from the table, or the default while that
   is pending; where the leg holds a test whose own deadline plus the family's setup is longer,
   that. The step writes them to the job's one output, `timeouts`, which each leg's
   `timeout-minutes` reads and no `if:` does.

It writes, into the `ci-targets` artifact: `parts/<job>-<leg>.txt` for every leg of every test job,
one label a line and empty for a leg that takes none; `selection.json`, the manifest each leg
validates before it runs (run id, attempt, head, route, `complete: true` and every leg's labels);
`browser-expected.json`, each selected browser test's lane and shard, or its project, read from
its `e2e-lane`, `e2e-shard` and `e2e-project` tags, which ci-ok's row accounting reads; and
`base.txt`, the change base.

The times table is committed, with the ids of the runs it was read from;
`bazel run //tools/bazelci/cmd/test-times -- table` writes it from those runs' leg artifacts, and a
change that moves a test or makes a leg drift updates it in its own pull request.

## What a pull request leaves out: holds and placements

A pull request runs every test its change reaches, however long it takes, except the tests of two
tags, which every other route runs where it reaches them: a merge group, the daily run and a
dispatch.

`slow` is a hold: the test is held off pull requests while an open issue, which is recorded
outside this repository, makes it fast. The hold's record is the test's row in the times table,
.github/ci/test-times.json, whose `slow` is true, beside the evidence the hold was read from before
it began. The step "Check the slow tags agree with the times table"
(`.github/scripts/ci-targets/targets.py#check_slow`) holds the tag and the record together both
ways: a test tagged `slow` whose row holds no hold refuses, and so does a held row whose test
lacks the tag. A held row without its evidence refuses too: it must carry the pull-request 90th
percentile it was read at before the hold, above 600 seconds, with the runs it was read from and
its number of samples (the row's pr_p90_s, pr_runs and pr_samples). A row placed by pull-request
samples reads them from the pull-request runs it names; a row placed by its work before the graph
chose CI's work also needs every owner of that work held off pull requests, and carries the
reading of those holds before the hold. A row measured above 600 seconds whose `slow` is false or
absent passes, and its test runs on pull requests. Without the table no test may carry the tag.

- A hold starts in a change of its own: the test's pull-request 90th percentile, read from
  pull-request runs before the hold, is above 600 seconds, and an open issue to make it fast is
  recorded outside the repository. The change tags the test `slow` and sets its row's `slow` to
  true, with that evidence in the row.
- A hold ends in the pull request that makes the test fast: it takes the tag off and sets the
  row's `slow` to false, in the same change. A test still above 600 seconds then runs on pull
  requests until a new open issue holds it again.
- After the first table, measurement never starts a hold or ends one. The first table, written
  with no table before it, took its holds from the evidence: a row placed by pull-request samples
  above 600 seconds, or a row placed by its work before the graph chose CI's work whose every
  owner was held, whose holds were read above 600 seconds on pull requests before the hold, and
  whose own uncached time in the measurement (`pack_s`) is above 600 seconds: a hold is a test's,
  not that of the job it came from.
  Nothing measures that reading again: `test-times table --pre-hold-readings <file>` copies each
  hold's p90, runs and samples from readings made outside the repository, and where
  .github/ci/pull-request-held-back.json at the commit the cut started from carries a hold's
  reading in seconds, that p90 is the hold's and a file that disagrees refuses. A row takes, of
  its owners' holds, the reading with the least p90. A hold with no reading, or with one of 600
  seconds or less, is not carried over, and a standing hold is not carried over to a test whose
  own `pack_s` is 600 seconds or less: those tests run on pull requests, and `test-times` prints
  `test-times: carried hold <hold> left unheld (<why>): <tests>` for them. Each later table keeps
  every hold of the table it follows, with that evidence unchanged,
  because a held test runs on no pull request and so gets no new sample; however long a test's
  new samples are, it starts no hold.

A pull-request p90 counts only the legs that ran to their end in the job's current form: a sample
comes from a test leg whose job concluded success or failure (not cancelled, skipped, timed_out,
neutral or action_required), and whose job's definition at the run's head (its block of ci.yaml,
with its anchors resolved, and .github/scripts/ci-leg.sh) equals the definition at the table's
head. A row those samples place names in its `pr_since` the first head of that form it read from.

Where the holds live at each stage:

- Before the change that makes the graph choose CI's work (#9174) merges: in main's
  .github/ci/pull-request-held-back.json.
- On that change's draft heads, before the first table: nowhere. Every test a change reaches runs
  on the pull request, and those runs are the measurement the first table reads.
- After the first table: the rows of .github/ci/test-times.json whose `slow` is true, with the
  matching `slow` tags in the BUILD files.

`merge-group-placement` is a placement, not a hold: it needs no hold in the table and no issue. It
marks the tests that ran only in the merge group and the daily run before the graph chose CI's
work, and keep that place: what the two dispatch-two-builds jobs ran (the two-build scenarios of
//packages/envoy/cmd/dispatch, the browser cross-build pair of //packages/dispatch and the two
builders of //packages/envoy/scripts), and //packages/daemon:worker_image, the image job of the
suite whose tests need an image built at the head (the sandbox runtime's real-cluster tests),
whose rig legs keep the same merge-group and daily placement. Nine tests carry the tag. A test
tagged both `slow` and `merge-group-placement` refuses the same step.

The holds at a head, from the graph and from the table, which name the same tests:

    bazel query 'attr(tags, "\bslow\b", tests(//...))'
    jq -r '.targets | to_entries[] | select(.value.slow == true) | .key' .github/ci/test-times.json

The placed tests:

    bazel query 'attr(tags, "\bmerge-group-placement\b", tests(//...))'

## The checks targets runs over the whole graph

Each of these asks Bazel about every target, so it is a step of `targets`, which already holds a
Bazel server and the repository cache, rather than a test target of its own:

- "Check the slow tags agree with the times table" (above).
- "Check the Go test name lists against the graph", .github/scripts/go_name_lists.py: every
  `-test.run` and `-test.skip` pair of a Go test's parts, every `//go:build !race` and
  `raceEnabled` test held by a plain target, and each wrapper read as its inner test under its
  public label.
- "Check image triggers cover every image input", .github/scripts/check-image-trigger-paths.sh.
- "Check every test file is in a Bazel test target", `bazel/test-inventory.sh`, which also holds
  each `ci-inner` test to its wrapper, the lock inputs, the pins, the ignored directories and the
  tree aggregates to the graph.

## What a leg runs, and the evidence it keeps

Every leg of the three test jobs runs the same steps, which the jobs share through YAML anchors,
and each step calls one subcommand of .github/scripts/ci-leg.sh, whose header says what each does:

1. `validate`: reads the run's selection.json, the leg's part and base.txt, and fails, naming the
   reason, on a missing, malformed or incomplete manifest, one of another run or another head, or
   one of a later attempt, no entry for this job and leg, or an entry that differs from the part
   file. A manifest of an earlier attempt of the same run and head is the leg's: GitHub's "re-run
   failed jobs" runs the failed legs again and not `targets`, so they read the `ci-targets` that
   `targets` uploaded on the attempt that ran it. It points the
   checkout's origin/main at the base, through edited-migrations-base.sh --require-ancestor, for
   the tests that read history. An entry with no label is a validated empty part: the leg runs no
   test and passes. `bazel-cache verdict` refuses an empty requested set, so the proof that an
   empty leg is legitimate is the selection's, never that reader's.
2. `prepare`: what the part's tests need before any test runs, and only where they need it (the
   user-namespace sysctl, the checkout's node_modules, the tools modules, a second Postgres that
   preloads pg_stat_statements, the envoy smoke images, and on the x86_64 and browser legs
   .github/scripts/dispatch-e2e-prepare.sh for the Playwright tests). No step condition reads the
   part: the script decides, so every condition of ci.yaml reads only the event.
3. `service`: writes $RUNNER_TEMP/runtime.bazelrc once, after the services started, as
   `test:ci --test_env=NAME=value` lines: the services' images and settings, the runtime identity
   (`LEGION_TEST_RUNTIME_ID`, one SHA-256 over ci.yaml, .github/ci-images.yaml and
   .github/ci-tools.yaml) and, on an arm64 leg, `GOCACHE` at the path the go-daemon restore
   fills. It makes the file read-only and records its SHA-256.
4. `ordinary`: `bazel --bazelrc=$RUNNER_TEMP/runtime.bazelrc test --config=ci` over the part, its
   build events in leg/ordinary/bep.json and its test outputs unzipped; with `fresh: true` on a
   dispatch it adds `--nocache_test_results`. It records Bazel's exit status and succeeds: the
   verdict judges the run.
5. `evidence` (`if: always()`): .github/scripts/leg-evidence.sh copies each result's test.log,
   test.xml and test.outputs beside the BEP and writes test-results.jsonl with each result's
   provenance (executed, or reused from the local or the remote cache), before a later run can
   overwrite bazel-testlogs.
6. `daily`, on a scheduled run of main only: the fresh run of the leg's `daily-compare` tests with
   every cache read off, and one call of the comparator, `bazel-cache daily`, over the ordinary and
   the fresh BEP. It refuses to start when runtime.bazelrc's SHA-256 has changed, and a leg with no
   such test writes leg/daily/empty and runs neither.
7. The upload (`if: always()`): the leg's whole leg/ directory as the artifact
   `bazel-bep-<job>-<leg>`, which holds ordinary/bep.json, its testlogs/ and test-results.jsonl,
   and on the daily run fresh/ and daily/ beside them. A leg that a re-run runs again uploads under
   the same name with `overwrite: true`, which first deletes the artifact an earlier attempt left
   (upload-artifact refuses a name the run already holds), so a reader of the run's artifacts finds
   one a leg: the newest attempt's, and for a leg the re-run did not run, that of the attempt that
   ran it. A re-run leg whose validate failed before it wrote leg/ uploads nothing, and the earlier
   artifact stays; that leg's failure fails ci-ok all the same, since ci-ok judges each job's
   newest result.
8. `verdict` (`if: always()`): `bazel-cache verdict --command test --requested <part>` over the
   ordinary BEP, whose JSON it reads, never its exit status alone (it exits 0 for PASS, FAIL and
   INCOMPLETE alike): the leg passes only on PASS, complete for every label of its part, so a
   FLAKY result or any failed attempt fails it. Where a daily pair is owed it judges the fresh BEP
   the same way and requires the comparator's status 0.

`test-x86_64` and `test-browser` run one more step after the ordinary run, "Check the Playwright
consumers left the shared store as they found it", which dispatch-e2e-prepare.sh judges over the
part with its `--check-store` option.

`LEGION_RUN_FUZZ_ITERS` and `LEGION_KEPT_PROPERTY_RUNS` reach the tests that declare them from the
test steps' own environment, which sets them from the event alone (2000 and 8 on a pull request,
empty otherwise), and no line of runtime.bazelrc may name them.

## The daily run: every job a merge group can run, at main's tip

The `schedule` trigger starts this workflow once a day. GitHub starts a scheduled run on the
latest commit of the default branch, main, with main's copy of this file: a schedule starts from
the default branch alone (GitHub's "Events that trigger workflows", `schedule`), so a change to
the trigger, or to what a scheduled run selects, takes effect once it is on main, and no pull
request's run shows it. The trigger is this file's, and no workflow of its own calls this one: the
deployment reads the scheduled runs by workflow file and event.

What it runs, and why. A pull request runs the tests Bazel reaches from its base that are not
tagged `slow` or `merge-group-placement`. A merge group runs every test its change reaches, those
included. The scheduled run is the full route: every test of the graph at main's own tip, so a
change that landed through a merge group is tested again on main's commit within a day, and a test
no change reached for a while runs anyway. Its legs also run the daily pair of the tests tagged
`daily-compare`
([what a leg runs](#what-a-leg-runs-and-the-evidence-it-keeps)), which runs on no other route. It
runs no cancel act, which cancels the runs of the groups the queue replaced, while a scheduled run
replaces none.

Its hour, 16:37 UTC, and the reading it rests on: 2,564 merge-group runs of ci.yaml were created in
one week before this trigger was added (`gh api
repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=merge_group&created=…`, one query
per half day, since the API returns at most 1,000 runs for a query). Per UTC hour of creation:
00 126, 01 76, 02 86, 03 60, 04 100, 05 124, 06 115, 07 140, 08 161, 09 162, 10 124, 11 136,
12 171, 13 111, 14 83, 15 68, 16 61, 17 102, 18 111, 19 78, 20 98, 21 105, 22 94, 23 72. Hour 03
has one run fewer, but lies between dispatch-browser-nightly.yaml's full lane and e2e.yaml's
nightly; hour 16 is clear of every other schedule of the repository. Minute 37 is off the hour:
GitHub's documentation of `schedule` says "High load times include the start of every hour"
(https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#schedule).
.github/workflows/tool-fallback.yaml runs an hour before it, so a broken install fallback is red
before this run reads the same copies.

Its group. The workflow's group of a scheduled run is `ci-schedule-<run id>`, and its
cancel-in-progress is false, so no run cancels it and it cancels none
([what a newer push cancels](#what-a-newer-push-cancels-and-what-is-never-cancelled)). Keyed on
github.sha, a scheduled run would be the group of the bypass check's dispatch of main at the same
commit, and GitHub cancels a pending run of a group when another is queued in it, whatever
cancel-in-progress says (GitHub's "Control the concurrency of workflows and jobs": "When a new job
or workflow run is queued, any existing pending job or workflow run in the same group is
canceled"). It is keyed on the run id, not the commit, because main can stay at one commit for a
day and a re-run of an older scheduled run keeps that run's id, so no two scheduled runs share a
group either. No run of another event can have such a group: a pull request keys on its number, a
merge group and a dispatch of main on a commit, and a dispatch of any other ref on that ref.

Its verdict, on main's tip. ci-ok runs and is named `ci-ok`: the verdict stands on main's tip,
which is no pull request's head. pr-title checks nothing on a scheduled run, which carries no pull
request: find-pr-payload.sh, which reads one for a merge group alone, would hand check-pr-text.sh
the schedule's own payload, and that script would fail on it. So the job is named
`pr-title (schedule)`, which no ruleset reads: a pr-title that checks nothing never carries the
plain name ([names](#why-a-dispatched-run-off-main-reports-under-names-of-its-own)).

What a scheduled run ran is the list `bazel/coverage-list.py --compare` holds the Bazel targets
to: `bazel/coverage-list.py` lists every test a run ran, every test the head's targets hold, and
each test of the first that none of them holds. A run uploads `bazel-bep-<job>-<leg>` for each
leg; `--from-bep` reads them and lists the tests the legs ran in the head list's form, each held
by `test-<class>/<class>`, its test job and class:

```bash
# The scheduled run to read, by its id:
gh run list -R cybermonklabs/legion -w ci.yaml -e schedule --json databaseId,createdAt,status,conclusion
run=<its databaseId>
dir=$(mktemp -d)
gh run download "$run" -R cybermonklabs/legion -D "$dir" -p 'bazel-bep-*'
bazel/coverage-list.py --from-bep "$dir" > "$dir/run.list"
bazel/coverage-list.py --from-graph > "$dir/head.list"
bazel/coverage-list.py --compare "$dir/run.list" "$dir/head.list"
```

`--compare` prints each test of the run as `held` (with the unit and target that hold it, or the
job whose own steps run it), `deleted` (the head has no such file, package or test, with the
reason) or `MISSING` (with the reason), and exits 1 on any `MISSING`. `--from-graph` also lists,
as `target` lines under `no-unit`, each test target that no class holds, which therefore runs in no
job. `--from-run` reads a run of the jobs before Bazel chose their work (its header lists the five
shapes), for a comparison of such a run with the head.

## What a dispatched run of a branch selects, and when to name a job

A dispatch of a ref other than main names what it runs, since no change of a pull request or a
merge group selects for it:

- `gh workflow run ci.yaml --ref <branch> -f job=<job>` runs `targets` and that one job, over its
  machine class's whole population, `slow` included: `test-arm64`, `test-x86_64`,
  `test-browser`, `envoy-go-legs` or `envoy-go-race-docs`
  (`.github/scripts/ci-route.sh#WORK_JOBS`). With `-f fresh=true` each leg's `bazel test` adds
  `--nocache_test_results`, so every selected test executes; nothing else changes. That is how the
  times table's packing measurements are taken.
- `-f two-builds-previous=<commit or tag>` runs the release comparison
  ([below](#a-dispatch-that-names-a-previous-build-runs-the-release-comparison)).
- A dispatch of a `refs/heads/force-march/` ref by sjawhar or sjawhar-agent[bot] is the train, the
  group route: it runs every job over the tests its change reaches from main.

ci-route.sh refuses a dispatch off main that names neither a job nor `two-builds-previous`, so a
run of a whole branch is a run of each job named in turn. A dispatch of a branch is for a result
no run of the pull request or of the merge group gives: a measurement that sets an input only a
dispatch takes, such as `fresh` or the `round-trips` choice; a run of one class's whole population
on the branch's tree, as a check that a test still passes after a change outside its declared
reads (the missing read in that test's target is the fix to make in the same change, after which
the change's own runs select it); or the release comparison beside a previous build.

The bypass check's run at main and release_publish's run at a release's tag are dispatches their
workflows start. A person starts one of them by hand in place of a run its workflow could not give:
release_publish's step names the command when its dispatch is refused
(.github/ci-notes/release-envoy-listener.md#why-release_publish-dispatches-the-release-comparison-at-the-tag-it-pushed).

The `round-trips` choice sets how the native envoy-go legs
[measure their Postgres round trips](#the-round-trips-of-each-envoy-go-jobs-postgres) and
defaults to `default`. It changes the legs' measurement, not what runs.

## The actual event and shared workflow expressions

A dispatch keeps its `workflow_dispatch` event throughout: the route, the selection and every job's
`if:` read the event as GitHub gives it, and no job writes an event of its own.

The shared expression and matrix evaluator lives in `.github/scripts/workflow_expressions.py`
(tested by `.github/scripts/workflow-expressions.test.sh`), and ci-route.test.sh evaluates every
job's `if:` with it, so there is one reading of GitHub's expressions, not two.
`interpolate` reads step environments, concurrency keys and matrix values, keeping native types for
whole expressions. `resolved_matrix` expands the product, removes matching exclusions, then applies
includes without replacing original axis values.
Strings compare without regard to case; mismatched primitive types convert to numbers, with null,
false and the empty string becoming zero, true becoming one, and invalid numeric strings becoming
NaN. `startsWith` is GitHub's: case-insensitive, both arguments cast to strings. An expression
compares arrays and objects only by identity, rather than comparing their contents.
The leaf matching follows [`MatrixFilter` in the runner](https://github.com/actions/runner/blob/b5b7986cd65e33d3e15cc8c36ea1a72b0638ef0e/src/Sdk/WorkflowParser/Conversion/MatrixBuilder.cs).

A runtime-only matrix dimension remains unknown, not an empty axis.
An exclusion that depends on it cannot prove that a potential cache user disappears.
Other finite axes and known exclusions still apply, so an unrelated dynamic dimension cannot
prevent checking a known cache family's paths.
An unknown runner, cache input or build configuration that the reader needs is refused by name; a
malformed relevant matrix is refused too.
A restore whose family is wholly runtime-selected remains unread when no literal family or known
matrix value identifies it.
The cache rules use expanded restores and saves for the family census, key comparison and path
comparison alike, without evaluating event gates.

## A dispatch that names a previous build runs the release comparison

`gh workflow run ci.yaml --ref <tag or branch> -f two-builds-previous=<commit or tag>` is the
release route: `targets` selects the tests tagged `release-comparison`, the two-build tests that
pair this tree's Dispatch with an earlier build's (the previous-release, base-release and
first-rollout-gate scenarios, the browser cross-build pair and the two builders), all of them
`x86_64`, so only `targets` and `test-x86_64` start, and ci-ok is skipped. `test-x86_64` hands the
input to those tests as `TWO_BUILDS_PREVIOUS`, which they inherit, so the commit it names is
their previous build in place of the newest legion-envoy-v* release in main's history. The
same-build scenario, `dispatch_twobuild_same_test`, carries no such tag, so the release comparison
leaves it out; like the others, it is tagged `merge-group-placement`, so a merge group runs it
where a change reaches it, and a pull request does not
([holds and placements](#what-a-pull-request-leaves-out-holds-and-placements)).
ci-route.sh refuses the input on main, beside `job`, and on the train.

release-envoy-listener.yaml's release_publish dispatches it at each legion-envoy-v* tag it pushes,
naming the release before that one
(.github/ci-notes/release-envoy-listener.md#why-release_publish-dispatches-the-release-comparison-at-the-tag-it-pushed),
so every release commit carries a run that paired it with the release before it. The deployment
repository's move of Dispatch from one release to the next reads that run.

Without it no run held that proof for most releases. Of the 20 legion-envoy-v* releases from
v35.39.0 to v35.54.0, read 2026-11-28 23:19Z, the merge group's two-build tests were not run at 9
release commits, and at 3 more they passed beside an older release than the one before (the group's
base predated that release's tag): legion-envoy-v35.50.0 beside v35.48.1, v35.51.0 beside
v35.49.0, v35.42.0 beside v35.41.0. A dispatch at a release's commit without the input cannot pair
it either: once the release is tagged it is the newest release in its own history, so the resolve
without the input names the release itself (workflow_dispatch run 46190613120 at
legion-envoy-v35.53.0's commit 66566668d5 named 66566668d5).

## The earlier Dispatch builds the two-build tests read

The two-build tests run an earlier Dispatch build beside this tree's. Each `test-x86_64` leg first
fetches main's history and the release tags with none of their files
(.github/scripts/fetch-main-history.sh), resolves the three earlier builds (previous,
first-rollout and base) with packages/envoy/scripts/dispatch-build-prepare.sh, and restores each
from its own cache entry, keyed on the commit and on the hash of
packages/envoy/scripts/build-dispatch-build.sh, the script that built it. It saves none:
.github/workflows/ci-caches.yaml's dispatch-builds job builds them on a push to main, and again
when release-envoy-listener.yaml has tagged a release, and saves them in main's scope, which every
pull request and merge group reads (.github/ci-notes/ci-caches.md#the-two-dispatch-builds).
`DISPATCH_BUILD_CACHE` names the three directories, and each wrapper copies a verified entry into
its own test directory instead of building, so no test writes a shared directory and the
consumers can run in any order. The restores carry no condition on the part, so a leg whose part
holds none of these tests pays them too.

## The commit a change is measured against

`targets` runs `.github/scripts/edited-migrations-base.sh` and writes the commit it prints to
base.txt: the commit the run's change lands onto. On a merge group, main's commit under the group
(the merge base of the group's head with main); on a pull request, the first parent of the merge
commit the run checked out; on a dispatch, `migration-base` or the merge base with main. bazel-diff
measures the change from it, and every leg exports it as `LEGION_BASE_SHA` to every Bazel command,
so the tests that compare a change with its base take it through
`env_inherit = ["LEGION_BASE_SHA"]`, as .github/scripts/with-legion-base.sh hands it the daemon
API contract check and ShellCheck. Each leg's validate step points origin/main at it too, for the
tests that read origin/main and the merge base (`tools/moves/registry/registry_test.go#TestRegistryMoves`).

The `pull_request` event's own `base.sha` is not that commit. It is the commit the branch was cut
from, older than the merge commit's first parent whenever main has moved since. Measured against
it, the diff to the merge commit includes main's own commits since then, selecting tests the pull
request never touched.

A merge group's own `merge_group.base_sha` is not that commit either. The queue builds each group
on the head of the group ahead of it, so for every group behind the queue's front that base is the
group ahead's head, and a diff from it holds the group's own entry alone. With the queue's "Only
merge non-failing pull requests" setting off (`HEADGREEN` grouping), the queue merges the entries
ahead of a passing group although their own groups failed, so a check that read the group's own
entry alone would let an entry land on the pass of a group that never checked it. Measured from
main's commit under the group, a group runs the tests and checks every entry ahead of it reaches
too, so a group that passes has checked every entry it lands. Once a preceding group merges,
main's tip advances to its head and that comparison base moves with it.

Two checks of `targets` and `pr-title` read the range from that base to the group's head rather
than a diff: priority-conflicts.sh, which holds every pull request of the range to the approved and
queued priority pull requests
([why](#why-a-change-that-conflicts-with-a-priority-pull-request-fails)), and find-pr-payload.sh,
which hands check-pr-text.sh every pull request of the range
([pr-title](#the-pr-title-job-what-it-checks-and-why-it-posts-nothing)); both list it through
.github/scripts/merge-group-entries.sh, which finds the base itself.

The no-base fact, `CI_COMPARISON_KIND=none`, says that a run has no base to compare its change with,
such as a contributor's run of a checker before a push.
A run with a base sets no `CI_COMPARISON_KIND`, and with the variable unset each checker below finds
its base, or the event it reads its base from, as its own header says.
Each of them refuses `CI_COMPARISON_KIND` of any other value, the empty value and `NONE` among them,
and names the value it refuses.
Each that takes an explicit base also refuses the fact beside it: the daemon API contract check
beside a `DAEMON_API_CONTRACT_BASE` that names a base, and the edited-migrations check, the clone
gate and the pmdoc differential beside a `--base`, even an empty one.
Under the fact no checker reads an event, a merge ref or a base, or fetches.
Each still runs what it can judge from the head alone, and says that it compared nothing with a base.
These checkers honour the fact, and each one's header says which of its rules run with no base:

- the daemon API contract check, `.github/scripts/check-daemon-api-contract.sh`;
- the edited-migrations check, `packages/envoy/internal/pgmigrate/cmd/edited-migrations/main.go`;
- the choice of `check` or `check --exact` for the check "Dispatch reaches Envoy through public packages", `.github/scripts/dispatch-modules-mode.sh`;
- dispatch-ui's clone gate, `packages/dispatch/web/scripts/clone-gate.ts`;
- the pmdoc differential, `packages/envoy/internal/dispatch/pmdoc/gen/differential.sh`;
- the moves registry test, `tools/moves/registry/registry_test.go#TestRegistryMoves`.

## The commit main pointed at before the push the bypass check read

The commit main pointed at before the push the bypass check read. It has two readers, and a
change to the input's name or to what the bypass check passes changes both.

- .github/scripts/edited-migrations-base.sh, in `targets` and in each leg's validate step, takes
  it as the run's base, so every check of the change base (the edited-migrations check, the move
  registry, the daemon API contract check among them) compares this run's tree with the range the
  push landed. The script refuses a dispatch on main without it, naming the input, since it could
  not tell what the run lands; that fails `targets`. A dispatch on another branch without it
  compares with the branch's merge base with main.
- The clone gate of dispatch-ui (`packages/dispatch/web/scripts/clone-gate.ts#baseCommit`)
  reads `inputs.migration-base` from the event payload at GITHUB_EVENT_PATH, not as an input
  a job passes it, and compares the head's clone baseline with that commit's, so a bypass push
  that grew the baseline fails. A dispatch without it, on main or on a branch, compares the
  head's baseline with itself and passes, printing that the head is its own base: a branch
  reaches main only through a pull request and the merge queue, where the gate reads the real
  base.

## What a newer push cancels, and what is never cancelled

A newer push to a pull request cancels its older run, waiting or running. On pull_request the key
is the pull request's number: tests-closed.yaml joins this same group when the pull request
closes, cancelling what still waits or runs, and a merged pull request's closed event carries
github.ref = the base branch, so the number is the only key that names the pull request on every
event. A reopen within about a minute of the close can race tests-closed.yaml's run:
tests-closed.yaml says what happens and what to do. A merge group is a group of its own per
commit (its head) and is never cancelled: the queue waits for its ci-ok.

A dispatch of a ref other than main keys on that ref (`ci-refs/heads/<branch>`), with the `job`
it names and the `two-builds-previous` it names added, and cancels the older dispatched run of the
same key, waiting or running: the newer dispatch tests the ref's newer state, and the older run's
checks are required by nothing ([names](#why-a-dispatched-run-off-main-reports-under-names-of-its-own)),
so a cancelled one blocks no merge. Two dispatches of one branch that name two jobs are two groups,
and neither cancels the other. A re-run of an older dispatched run of the branch (`gh run rerun`)
joins that same group, so it cancels the branch's newer dispatched run of the same key, waiting or
running, and tests the older commit in its place: re-run only the newest dispatch, or dispatch
again. release_publish's run at a release's tag, which names the release before it, and a run a
person or another workflow starts at that tag beside another release are two groups, and neither
cancels the other: the deployment repository's move of Dispatch can read a run of either kind.
Keyed on the ref alone, the second cancelled the first: on 2026-11-29, run 46273103161 at
legion-envoy-v35.60.2, naming legion-envoy-v35.51.1's commit, cancelled that tag's release_publish
run 46271851086, which named legion-envoy-v35.60.1's.

A dispatch of main keys on its commit and is never cancelled: each bypass check's run answers for
its own push. That one comparison is GitHub's `github.ref != 'refs/heads/main'`, which ignores
case, so a dispatch of a branch spelled refs/heads/Main keys on its commit and is never cancelled
either; it errs toward running, and ci-route.sh refuses that run anyway. GitHub compares
concurrency group names without regard to case too, so two branches whose names differ only in
case share one group, and a dispatch of one cancels the other's.
A scheduled run is a group of its own, keyed on its run id (`ci-schedule-<run id>`), and is never
cancelled; it cancels nothing either, since no run of another event can have that group
([the daily run](#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip)).

## What each job's permissions are for

The workflow's own block is `contents: read`, and every job declares its own. No job of ci.yaml
holds `checks: write`: no job posts a check run, since each required check is a job's own check
run, and the quality report's check is posted by .github/workflows/quality-report-post.yaml, after
the run.

- `targets`: `contents: read` for its checkout; `actions: write` for the cancel act's run list and
  force-cancels; `pull-requests: read` for priority-conflicts.sh's read of the open pull requests
  labelled priority.
- `pr-title`: what check-pr-text.sh and find-pr-payload.sh read
  ([its scopes](#what-the-pr-title-jobs-scopes-are-for)).
- The test jobs: `contents: read`, and `id-token: write` for the token setup-bazel exchanges for
  the remote cache's credentials (.github/ci-notes/ci-caches.md#the-remote-cache).
- `envoy-go-legs` and `envoy-go-race-docs`: `contents: read`; their called files declare no
  permissions, so their jobs run with the caller's.
- `ci-ok`: `contents: read`, and `actions: read` for the browser row accounting's download of this
  run's artifacts.

## Why targets, pr-title and ci-ok run on arm64

targets, pr-title and ci-ok run on arm64: pr-title and ci-ok run JavaScript actions and shell
scripts over the image's own gh, jq, yq, git and coreutils and build or fetch no binary, and
`targets` asks Bazel about the graph, which reads the same on either architecture, so the
architecture reaches nothing they compute; at busy hours the x64 pool queues a job for about 15
minutes where the arm64 pool starts one in seconds. Each run waits on `targets` at its start and on
`ci-ok` at its end, so both waits are on every run's critical path.

## Why a change that conflicts with a priority pull request fails

A pull request labelled `priority` merges first. No other change may land ahead of it a conflict
with it, which would leave the priority pull request, once approved or queued, to resolve a
conflict it did not make. The step "Check this change against every approved or queued priority
pull request" of `targets` runs .github/scripts/priority-conflicts.sh on every run: on a pull
request and a merge group it judges the change, and on any other event it passes and reads
nothing. Its failure fails `targets`, so no work job starts and ci-ok fails with it, and the check
is required without a change to main's ruleset. A person asked for exactly that: a blocking check
that holds every other change to the priority pull requests all the time. The script's header says
what it reads, what counts as a change's conflict, and why a read it could not make fails the
check rather than pass it.

The label is read live on every run, through GraphQL, a page of 100 at a time, and the check makes
no Dispatch call: whoever keeps the label in step with the priorities moves it on the pull
requests, and the next run reads it. Only a priority pull request that is approved or in the merge
queue is held against other changes: one still in review may change much before it lands, and
holding every other pull request to a head that may not merge would block work for nothing. A
change whose every pull request is labelled `priority` is not held to the others; a priority pull
request in a merge group with other pull requests is judged with them. In a merge group the change
is every squash commit from main's commit under the group to its head
([the base](#the-commit-a-change-is-measured-against)), which .github/scripts/merge-group-entries.sh
lists: the group's own pull request and each entry ahead of it, which the queue lands with the
group. So a group behind an entry that conflicts with a priority pull request fails too, and a
priority pull request that is itself an entry of that range is passed over as one of the change's
own, since it lands with the group. Where the group conflicts with a priority pull request, the
script judges each commit of the range on the commit before it, and the failure names the pull
requests whose own commits add the conflict, each to merge main. A priority entry is never one of
them: priority pull requests are not held to each other, so a conflict that only a priority
entry's commit adds fails neither that entry's group nor the groups behind it. Where no one commit
adds the conflict alone, the failure names every pull request of the group that is not labelled
`priority`.

A priority pull request that has fallen behind main does not fail every other change in the
conflicts it already has with main. The plain merge of a change with such a head carries every one
of those conflicts, and on 2026-11-26 the one approved priority pull request, #4156, conflicted
with main in 304 files, so a check of the plain merge would have failed every pull request of the
repository. Where the plain merge conflicts, the script merges the change's base with the
priority pull request too and counts only the conflicts the change's merge adds to that one: a
new conflict anywhere, inside a file the priority pull request already conflicts on or not, fails
the check, and one the base's merge holds alike does not. The script's header says how it tells
them apart.

Both events, because they answer two questions. On a pull request the check tells the author at
once, at the push, and judges the change as the queue will land it, one squash commit on its
base, so a pull request a priority pull request is stacked on gets the verdict its merge group
will get. The merge group is the gate: a pull request that passed before a priority pull request
was approved is checked again when it is queued, against the priority pull requests approved or
queued then. A failure names the priority pull request, its title and the files, and the remedy:
wait for it to merge, then merge main and resolve the conflict.

The script's fetch needs no token: this repository is public, and the script fetches it
anonymously. `.github/scripts/merge-group-entries.sh#base_seconds` bounds its base fetch. It
fetches only when a priority pull request other than the event's own is approved or queued, and
the script's header counts the git merge-tree runs it makes for each.

## A citation names a symbol, never a line

A line number names whatever line a later edit moves there, and nothing reads a citation of a
file the citing change does not touch, so a line-number citation in the CI's own files drifts
with the next merge that edits the cited file. A citation under .github
is therefore one exact token on one line: a backtick, the path of a tracked file from the
repository root as git ls-files prints it, a hash, a name, a backtick, as in
`.github/workflows/ci.yaml#test-browser`. Several names are several tokens, each with its path.

.github/scripts/ci_citations.py reads every tracked text file under .github as plain text, and
claims this much and no more:
- a token whose path is no tracked file fails, and so does a token whose name its file's code
  does not hold. The code is the cited file as its language's own scanner reads it: Python's
  tokenize, the typescript package's parser for TypeScript and JavaScript (one bun run of
  .github/scripts/ci_citations_code.ts), go/scanner for Go (one go run of
  .github/scripts/ci_citations_code.go), and for shell, YAML and the other hash-comment kinds a
  pass that removes a hash comment outside quotes. So a rename fails the change that makes it
  even when a comment keeps the old name. In Python, TypeScript, JavaScript and Go an identifier
  must be one of the file's identifier tokens, so a string or a Python docstring that keeps the
  old name holds nothing either. Any other name, such as a quoted test title, must be text of
  the code whose ends run into no longer word: a letter, a digit, an underscore or a hyphen
  right beside an end that is one of those means a longer word, so setup-go is held by neither
  setup-golang nor setup-go-x;
- a code span that starts with a path word and goes on with a hash, a colon or two colons and a
  name, and is no token, fails: a citation in that span is either a token, which is held, or
  refused, never skipped. A code span is read as CommonMark pairs one, from its backticks to the
  next run of as many, over every line of its paragraph, so a span over three lines is read as
  one over two is. A token wrapped onto another line is refused rather than joined, for a token
  is one line so that a search for it finds every citation of its name, and where a wrap fell,
  at a space or inside a word, and what comment marker it added, is a guess. In a span's line
  break a comment marker is one only where a space or the line's end follows it, so a token
  wrapped just before its hash is refused too. A path word followed by a space alone is a
  command, such as `.github/scripts/release-push.sh release`, and is read as prose;
- a path word followed right away by a hash and a name, outside a token, fails: a token with its
  backticks left off, or one inside a code span that other text starts. A Markdown file's path,
  a hash and a heading's anchor, as this note's links are written, is a link and passes. Inside
  a code span that the path does not start, a colon after it is a command's or an annotation's,
  such as ::error file=ci.yaml::x, and is read as prose, as a space before a hash is;
- a line number written beside a path word fails, in each spelling its docstring lists, a line
  that wraps between the path and the number included. A spelling it does not list passes: a
  colon and a space before the number, an @ before it, "ln" or "around line" are none of them.
  The rule is the listed spellings, not every way to write a line;
- a backticked text that is no token fails only where it stands beside a path word: right after
  it (after nothing, a possessive, a comma, a colon or an opening parenthesis, on the path's line
  or wrapped onto the next), or followed by in, of or from and the path word, because either is
  the shape of a name written beside its path, which no check could hold. A citation is
  rewritten as a token, and a text that is no citation is reworded so that it does not stand
  beside the path. Any other backticked text is read as prose and is not checked, so a citation
  written further from its path, as in "ci.yaml holds, among others, the `x` output", is
  neither held nor refused.
  That is the stated limit of this rule.

A path word is the path of a tracked file, the end of one that holds a slash or a dot, or a
capitalised file name such as CODEOWNERS. A backticked text with a hash in it that is no citation
reads as a token whose path names no file, so it is written without the backticks or reworded.
A name is chosen so that the rename of what the citation means fails it, and so is text the
cited code holds once: a word every such file holds, such as a YAML key like if: or a shell
case's command word, is no such name, and nor is text that another part of the same file holds
too, which the rename of the part the citation means leaves standing. The release command of
release-push.sh is cited by its case arm, `.github/scripts/release-push.sh#release)`: that file
holds the arm's text once, so the rename of the arm alone fails the citation, which a citation
of its usage line would not.

No file outside .github is read for its citations.
The check is the Bazel test `//.github/scripts:ci_citations`, which reads the whole tree
(`//:tree`), so every change reaches it and a test leg runs it, since a rename can be in any file
of the repository. It runs with the leg's go and the node_modules its preparation writes into the
checkout, which its scanners need.
The TypeScript scanner's bun run resolves typescript from this repository, where the scanner
stands: in CI from the node_modules that the leg's bun install --frozen-lockfile fills from
bun.lock. A local run with no node_modules does not fail on that: Bun installs typescript itself
into its own cache, at the version the root package.json and bun.lock give.

## The census of file classes and the ShellCheck error gate

The root .gitattributes gives every tracked path one value of the attribute `quality-class`: its
class. Git, not a program of this repository, decides a path's class: `git check-attr` and the
pathspec `:(attr:quality-class=NAME)` read the file, and the last line of it that matches a path
sets that path's value, so each path has exactly one. tools/quality/internal/census/classes.go
holds the table of classes: for each, the tools of the quality report that read its files, or the
reason no tool reads them.

Four fallback lines class a file by its directory: a file in a `bin/` directory or under
packages/daemon/docker/ is `shell`, a file under packages/dispatch/e2e/ is `text`, and one under
bazel/ is `config`. Every line of a file kind comes after them, so a file whose kind a line names
takes that kind's class. A file of a kind no line names, under one of those directories, keeps the
fallback's class: under packages/daemon/docker/ that is `shell`, which ShellCheck then reads. So a
new kind of file there needs its own line.

The test `//.github/scripts:quality_class_census` (.github/scripts/quality-class-census.sh)
refuses a path with no class value and names it: `git ls-files ':(attr:!quality-class)'
':(attr:-quality-class)' ':(attr:quality-class)'` lists each path whose attribute is unspecified,
unset (a line `x -quality-class`) or set with no value (a bare `quality-class`). The ShellCheck
gate below reads the `shell` class, and a shell file with no class is one it would never read. It
also refuses a tracked .gitattributes outside the root: one could move files into or out of
`shell` where the gate cannot see it. A value the table does not hold passes that test, since the
path has a value, and fails the quality report's check instead
(`tools/quality/internal/census/census.go#Check` counts it, `set` and `unset` among them, as
unknown). To add a class, add its line to .gitattributes and its row to classes.go: the census
package's tests TestRootGitattributesUsesOnlyKnownClassesAndEveryClass and
TestRootGitattributesSetsEveryClassByValue hold the two to each other.

The test `//.github/scripts:shellcheck_changed` (.github/scripts/shellcheck-changed.sh, through
.github/scripts/with-legion-base.sh, which hands it the change base as BASE) runs ShellCheck 0.11.0,
the one the actionlint image of .github/ci-images.yaml carries, with `--norc --severity=error` over
the `shell`-class files the change adds or edits: `git diff --no-renames --diff-filter=d` from the
base to the checked-out commit, through the pathspec `:(attr:quality-class=shell)`. When the change
edits .gitattributes, the check's own script or the ShellCheck image pin
(`tools/quality/internal/tools/shellcheck.go#ShellCheckImage`), it reads every `shell`-class file
instead, because a reclassified file or a new ShellCheck then reaches files the diff does not list.
`--norc` and no
`-x` make the result for each file depend on that file alone, so once main holds no error, the
changed files are the whole set that can hold a new one. On a merge group the base is main's commit
under the group ([the base](#the-commit-a-change-is-measured-against)), so the check includes
every entry ahead of it. When the `shell` class lists no tracked file, ShellCheck prints UNKNOWN
and fails: an edit of .gitattributes that leaves the class empty passes the census, since every
path still has a value, and would leave this check nothing to read and a pass. A typo in one
pattern that leaves the class non-empty is the quality report's to show, as an unknown class value.

Each container runs one ShellCheck process per file, with `--` before the file's name, and 1 CPU.
One ShellCheck process holds the memory of every file it read, so a process over many files grows
past what the runner holds and is killed with no finding printed. A process per file holds only
that file, but the largest shell files still need more than a share of the runner: each of the
two largest takes gigabytes alone, one of them more than 4 GiB. So a file of 400 KiB or more runs
alone, one after another, capped at the runner's available memory less 1 GiB (4 GiB at least),
and every other file runs 32 to a container, capped at 4 GiB with no swap, as many at once as the
available memory holds in 4 GiB parts, at least one and no more than the CPUs. The caps keep one
file that grows past them from taking the runner's memory: the kernel kills that file's
ShellCheck alone, and the loop prints an error naming the file and the status. A file with a
finding prints it in gcc form, and its status 1 needs no other line. A container that ends
non-zero makes xargs exit 123, as does a `docker run` that cannot start its container (status
125); xargs exits 125 when a run is killed and 127 when it cannot start docker at all; each fails
the check. With no changed `shell` file, xargs runs nothing and the check passes.

## The quality report

`targets` runs the quality report on a pull request, beside its other steps, and nothing the report
does reaches that job's result: its steps carry `continue-on-error`, and it runs in a harness pool
of its own (`$RUNNER_TEMP/harness-pool/quality`, bounded by `--minutes 15` beside the report's own
deadline of 14 minutes), started before Bazel is set up and judged by the step "Wait for the quality
report and judge it" after the graph checks. The repository variable `QUALITY_REPORT=off`
(Settings, Secrets and variables, Actions, Variables) turns the build and the report off at once,
without a commit; deleting the variable turns them on again.

The steps build tools/quality/cmd/quality and run `quality report`: for each of eight standard
linters (golangci-lint, tsc, dependency-cruiser, Knip, ShellCheck, sqruff, ryl and markdownlint),
the findings the change adds, removes and keeps, read on the merge commit's first parent (the base,
base.txt) and on a worktree of the merge commit (the head, `quality-head`), with the head's tool
versions and the base's configuration files. A tool runs only when the change touches a file of a
class it reads (tools/quality/internal/census/classes.go), so with no such file the report
installs nothing. The job summary holds the table and the findings. The step "Record the run,
attempt and head the quality report is of" writes provenance.json, and the artifact
`quality-report` holds report.json, the conclusion, check-summary.md and provenance.json for 30
days. .github/workflows/quality-report-post.yaml, on the CI run's completion and from main, posts
the check run `quality-report` on the pull request's head, after refusing an artifact whose
provenance names another run, attempt or head (.github/scripts/quality-report-post.sh). A
pull request from a fork gets no check: the publisher takes only this repository's pull requests,
and its job summary still holds the report.
The report writes summary.md, the job summary, within 1,000,000 bytes, and check-summary.md within
65,000 bytes: GitHub refuses a check run's summary longer than 65,535 characters.
Both come from `tools/quality/internal/report/report.go#Summaries`: one past its budget stops at a
whole line, closes an open details block, and after a blank line, outside the table, says that it
stops there and how many rows of the tool table and findings it left out; report.json keeps every
row and finding.
.github/scripts/post-check-run.sh cuts any summary it posts at 65,000 characters, a cut that
changes nothing for check-summary.md, which the report keeps within 65,000 bytes.

The report passes `--job-timeout` the job's own limit (`JOB_TIMEOUT_MINUTES`), and ends earlier
where that limit, counted from the job's start, leaves less than 3 minutes for the upload and the
job's end; the summary names such a deadline, and with no time left each selected tool's row is
FAILED, naming the job's limit.
The narrowed deadline also cancels later uncached Git reads for classes and configuration files;
already memoized answers need no Git process.
If a class read during selection or finding filtering, or a configuration read, fails after that
context ends, its FAILED row names the report context's cause rather than Git's wrapper error.
Other failures of those reads keep their original error text.

On Linux, each context-bounded adapter, Git and artifact-reader command starts in its own session.
SIGINT and SIGTERM cancel the CLI's root context, run the same command cleanup and make the CLI
exit non-zero; Unix also handles SIGHUP unless it was already ignored, preserving nohup behavior.
Plan 9 uses its native interrupt note instead of numbered signals.
SIGKILL cannot invoke graceful cleanup.
On Linux, cancellation reads `/proc` and sends SIGKILL to every live member of that command's
session, including descendants in other process groups, without signalling sibling tool sessions.
It rescans at 10 ms intervals for up to 3 seconds, ending only after a scan finds no live member or
the bound expires.
Zombies and dead tasks have already exited; their parents, not the quality command, own reaping
them.
An unreadable session or a session not observed empty within the bound is a cleanup error, never
successful complete output.
The command helper logs incomplete cleanup before returning, so a row that names the report
context's cause does not discard that diagnostic.
Other Unix platforms start commands in isolated process groups and kill and check those groups
instead; this fallback cannot reach a descendant in another group or distinguish unreaped zombies
from live members.
Non-Unix platforms retain direct-child cancellation without session or process-group isolation;
descendants are not cleaned up there.
Adapters keep regular-file stdout and stderr capture.
Git and artifact reads keep pipes, with a one-second `os/exec` pipe-copy limit so a descendant that
left the session cannot hold the read open indefinitely.
The 3-second cleanup bound allows a large session to exit after SIGKILL; together with the pipe
limit it stays below the tool runner's 10-second abandonment grace.
Each ShellCheck and sqruff container runs under a random name of its own, and after cancellation
the adapter removes only that container and its anonymous volumes by that name with
`docker rm -f -v`, since killing the Docker client alone cannot stop a daemon-owned container; a
create the daemon handles after that request leaves a created container that never started.
Cancellation first joins the original Docker client's command cleanup; the removal request then
uses the time remaining until five seconds after cancellation is observed, not a fresh five seconds
after client cleanup.
The removal client's existing three-second session cleanup and one-second pipe wait bring the
configured waits to nine seconds, below the ten-second abandonment grace; this accounting does not
prove daemon completion, and an expired removal request remains an error.
Removal failures are joined with the original cancellation error and logged separately from the
row's cancellation cause.

Outside CI, normal deferred Git worktree removals can finish beyond 3 seconds while the report's
context remains live.
The report's 14-minute deadline, any earlier job deadline or root cancellation (including SIGINT,
SIGTERM and non-ignored Unix SIGHUP) starts one shared 3-second removal grace; teardown that starts
after cancellation gets that same grace.
At its end, an unfinished removal uses the existing 3-second session cleanup and one-second
pipe-copy wait, for a 7-second external-cleanup budget counted from cancellation (or teardown's
start if already cancelled).
Later removals reuse the same context rather than starting another grace.
Removal failures are logged and the remaining local cleanup continues.

The job's start is the `started_at` of the record the queue read reads; when that read fails, the
report looks for a Runner.Worker process among its parents in /proc, as
`.github/scripts/gh-read.sh#_gh_read_deadline` does
(`tools/quality/internal/busy/busy.go#WorkerStart`), which finds none once the queuing step has
ended and the pooled process is no longer a child of that step's shell. With neither, nothing
keeps the report inside the job's limit, so it sheds the whole-tree tools, as the busy limit below
does, and says why. The token the step passes reaches the queue read alone: the report takes
`GH_TOKEN` out of its environment before it starts a tool, git or docker. On a runner
(`GITHUB_ACTIONS=true`) the report leaves its worktrees and files for GitHub to discard, except for
the tsc twins described below, which the adapter removes before returning.
The report's verdict is the check run `quality-report`, which no ruleset requires. It is failure
when a tool could not read its input, ran past its deadline or was not at its pin (a FAILED row),
or when a path has no class or one the table does not hold.
The FAILED row of a side that a deadline ended names the report's deadline once the report's
deadline has passed, and the side's own (`did not end within 6m0s`) otherwise.
Where a deadline stopped a command, the row names that command and its directory
(`tools/quality/internal/tools/exec.go#ended`) when the tool returns within the wait that follows
the deadline: up to 75 s after a side's own deadline, and up to 10 s after the report's.
The row retains the last 20 lines available from standard error and, when non-empty, standard
output.
A failed check is read by Legion's daemon, which wakes the pull request's roles on "`<head>`
failed quality-report", so a role sees a tool that could not read the change as it sees any failed
check. It is neutral when a row is PARTIAL and none is FAILED: the tool ran, and the change holds
files it did not read (a TypeScript or JavaScript file in no tsc program, a Go file that the
default build tags leave out); the row keeps the counts of what it read, and the summary names
each file it did not, so the row is neither clean nor failed. golangci-lint loads packages under
the default build tags, so the report first asks go list which packages of the change those tags
load (`tools/quality/internal/tools/golangci.go#golangciInventory`), and runs go list and the
linter alike with the caller's `GOFLAGS` cleared. The linter exits 7 on a package whose every Go
file a build constraint leaves out, so the report leaves such a package out of the linter's
packages and names its changed files with the rest, also where a changed go.mod, go.sum, go.work
or go.work.sum selects the whole module. A side left with no package to lint while it holds
changed files is FAILED, and so is one with a package or a dependency that go list cannot load, or
one the linter cannot type-check. GitHub and the daemon count neutral as passed. Otherwise it is
success. A new finding never fails it. The report writes the conclusion into `conclusion` beside
check-summary.md, and the publisher posts failure when the file is missing, as it is when the
15-minute bound ended the report.
Before reading the change, the report writes "The report did not finish." into both summary files,
so an early failure or unfinished report still supplies the check summary.

The quality report reads the guide checker and its tests through
`scripts/tsconfig.guide-layout.json`.

The tools module's unit tests are Bazel targets and block like any test; the ones that need a real
linter skip there (no target sets QUALITY_REQUIRE_TOOLS), since the report's own run on every pull
request reads the real tools.

The TypeScript adapter (`tools/quality/internal/tools/tsc.go#Run`) checks each side again at a
fresh sibling root with the same head compiler.
The snapshot (`tools/quality/internal/tools/tsc_identity.go#tscSnapshot`) copies the prepared
filesystem, including dirty, untracked and generated inputs and relative workspace links, but
omits `.git` and `.jj` administration.
It reuses the installed dependencies without another install.
The copy is a POSIX `cp -R -P -p`, which copies each symbolic link as a link with its text and
keeps mode and times; it makes no hard link that compiler writes could follow back into the
original.
Both roots run the same clean, declaration build and checks within the side's six-minute bound,
without increasing its four-process limit.
Their final cleans and twin removal share one independent minute
(`tools/quality/internal/tools/tsc.go#tscCleanTimeout`).
The declaration clean deletes files and compiles nothing, which takes seconds, so one minute is
ample.
The checks report their reached files with `--listFiles`, and the row compares their paths and
SHA-256 digests before pairing diagnostics and deduplicating them.
Only a root that changes to the corresponding twin root in that same-side output becomes
relative; literal and property values that contain the original root stay verbatim.
The compiler's own string escaping supplies the candidate path forms, and `--noErrorTruncation`
prevents ordinary type-message shortening from depending on root length.
A snapshot failure, changed input or unexplained diagnostic difference fails the row with its
cause rather than dropping a diagnostic or guessing its identity.

The report sheds the four tools that read a whole tree (golangci-lint, tsc, dependency-cruiser and
Knip) when its job waited more than 5 minutes for its runner, which it reads from its own job's
record, and says so in their rows.

## Dispatch reaches Envoy through public packages

The test `//.github/scripts:dispatch_boundary` (.github/scripts/dispatch-boundary.sh) runs from
`packages/envoy` with the configuration `packages/envoy/.golangci-boundaries.yml`.
Its fixed `dispatch-reaches-envoy-through-public-packages` depguard rule refuses an import of a
package under `packages/envoy/internal` in Dispatch's server (`internal/dispatch` and
`cmd/dispatch`, not `cmd/dispatch-seed`) that is neither Dispatch's own nor on the file's allow
list.
Its `forbidigo` rule refuses a use of the bus client's raw NATS handles there: the methods `JS` and
`Connection` and the field `Conn` of `bus.Client`, which return the connection or the JetStream
context, and its methods `AddReconnectHook` and `ConfirmMarkedBy`, which hand the connection to the
callback they take.
Generated `dispatch-module-order-*` depguard rules refuse imports that violate the module order
declared by the notes under `.dispatch/architecture/`.
The configuration checks generated Go files too (`linters.exclusions.generated: disable`), because
modules hold generated files such as `dispatchwire/events`.
No rule reads a test file.
A new denied import or raw handle fails the test, and with it its leg and `ci-ok`, on the pull
request and in the merge group.
For the fixed Envoy-boundary rules, a file that still has a denied import or handle is excluded by
its path and by a `text:` that names only the packages it imports or the handles it uses, one rule
per linter, with a comment naming the issue that removes them: a new denied import or a new raw
handle in that file still fails the test, and the pull request that removes one takes it out of
that text and deletes the exclusion with the last one.
For the module-order rules, exclusions are generated from `cmd/dispatch-modules/baseline.txt`.
The root `.golangci.yml` stays the quality report's, which blocks nothing
([the quality report](#the-quality-report)), so the boundary check changes none of the report's
counts.

Each rule names its own files in the configuration, not through the check's package patterns
alone, so a rule keeps to its files whatever the check loads.
`dispatch-reaches-envoy-through-public-packages` has a `files` list: the files under
`internal/dispatch` and `cmd/dispatch`, less `$test`.
Each generated module-order rule names its module's claimed paths, less any more specific claim of
another module, and less `$test`.
`forbidigo` has no list of files, so two exclusion rules, each matching that rule's own message,
set its files: one drops its findings outside `internal/dispatch/` and `cmd/dispatch/`
(`path-except`), and the other drops those in a `_test.go` file (`path`).
Another `forbidigo` rule, with a message of its own, keeps its own files.
The configuration sets `run.tests` to false, which keeps the check from loading and type-checking
the test files while no rule reads them; a rule set that reads test files turns it on, and these
rules leave the test files out by their own file lists either way.
While `run.tests` is false, the `path` scope rule matches no finding (and `path-except` matches
none where no package outside Dispatch's server uses a forbidden handle), so golangci-lint's
warning that such a scope rule is unused names no stale exclusion.

The check reads golangci-lint's release from
`tools/quality/internal/tools/golangci.go#GolangciVersion`, the same pin the quality report
installs, so the repository keeps one pin, and fails with an `::error` on that file when the pin is
absent.
It reads `go env GOVERSION` in a private staging directory outside the repository, with `GOBIN`
set there, `GOWORK=off` and `GOFLAGS=`, installs golangci-lint with the Go the leg set up, in module
mode outside the workspace, so it reads no file of this repository, and uses the report's release
and Go toolchain key (`tools/quality/internal/tools/golangci.go#golangciInstall`).

Next, it runs `../../.github/scripts/dispatch-modules-mode.sh`, which prints the check it chooses
and why, and then three commands from `packages/envoy`: `go run ./cmd/dispatch-modules check` or
`check --exact`, `go run ./cmd/dispatch-modules prove --golangci-lint "$golangci"`, and the
installed `golangci-lint` with `-c .golangci-boundaries.yml` over the patterns that
`go run ./cmd/dispatch-modules patterns` prints.
It records each of those commands' statuses and fails at its end when any failed, so one run shows
every failure; where `patterns` fails or prints nothing, it prints an `::error` and does not run the
lint.
A failure of the version read, the install or the mode script fails the check before those
commands run.

Each Dispatch Go package belongs to one module note, `.dispatch/architecture/dispatch-<module>.md`:
the most specific claim of the note's `paths`, or of a note under it, holds the package, and the
note's `depends_on` names the modules that its packages may import, directly or through their own
`depends_on`.
`go run ./cmd/dispatch-modules write` writes the module-order rules and an exclusion for each line
of `cmd/dispatch-modules/baseline.txt` between the markers of `.golangci-boundaries.yml`, writes
`internal/dispatch/tables/lint-packages.txt` whole, and rewrites the baseline with its lines
sorted.
`check` writes nothing.
It fails on the notes' order problems, on a Go file that does not parse, on a Go file under
`internal/dispatch`, a `cmd/dispatch*` or `dispatchwire` that no module holds, where the committed
list and `write`'s cover different packages that the lint must load, where the committed sections
decide a file otherwise than `write`'s rules and exclusions, and on a refused import that no line of
the baseline holds.
It warns, and its status stays, on what a move leaves and the next `write` drops: a pattern of the
list that covers no package that the lint must load, and a line of the baseline that no import
needs.
`check --exact` also fails where a byte of a generated section, of the list or of the sorted
baseline differs from `write`'s.
`prove` plants the proof's rows, each a fixture package of one import (an import for each ordered
pair of modules, each nest of claims and each fixed rule among them), in two scratch trees copied
from the notes and the tracked files of `packages/envoy`, makes each tree's rules with `write`'s
code, checks with `go list` that each planted file loads, runs the given `golangci-lint` over the
fixture packages, and fails where a reported refusal differs from the one its row expects.
It refuses a `golangci-lint` of another release than `GolangciVersion`, and takes both the stock
version string and a custom-gcl build's, so the proof runs the linter that the lint runs.
The lint runs over the patterns of the list that cover a package: for a pattern whose directory a
move left absent, `go list` gives an error package, which golangci-lint would report as a load
error.

The mode script chooses the check by the event and by the diff from the first parent of the commit
the run checked out, which on a pull request is GitHub's merge commit, whose first parent is the
base:

| Event | The change | The check |
| --- | --- | --- |
| `pull_request` | a move: it adds a file `tools/moves/registry/<id>/manifest.json`, and the head holds `tools/moves/registry/registry_test.go` | `check` |
| `pull_request` | no move, and it changes `packages/envoy/.golangci-boundaries.yml` or `packages/envoy/internal/dispatch/tables/lint-packages.txt` | `check --exact` |
| `pull_request` | no move, and it changes neither | `check` |
| `merge_group` and every other event | any | `check` |

A move's map renames the generated entries and runs no `write`, so a move's head is held to the
decisions, and a head that changes an output is held to the bytes.
A manifest's name alone makes no move: `tools/moves/registry/registry_test.go#TestRegistryMoves`
holds each registry directory that a head adds to its map applied to the merge base, and without
that test an ordinary pull request could add a manifest to skip `check --exact`.
On a pull request the script fetches the first parent with
`.github/scripts/fetch-depth-if-shallow.sh --depth=2`, as `.github/scripts/edited-migrations-base.sh`
does, and fails with an `::error` when it cannot read that commit, rather than fall back to `check`.
`.github/scripts/dispatch-modules-mode.test.sh`, the target
`//.github/scripts:dispatch_modules_mode_test`, holds each row in fixture repositories cloned one
commit deep, as `actions/checkout` leaves a run's tree.

To change a module note or the baseline, edit it, run `go run ./cmd/dispatch-modules write` from
`packages/envoy`, and commit each file it changed, rather than edit the generated sections of
`.golangci-boundaries.yml` or the list by hand.
A pull request that adds a Dispatch package or any `*test` package anywhere in `packages/envoy`, or
renames one outside a move's map, runs `write` too, since `check` names the package, with `write` as
the remedy, until it does: the test-support rule denies each package of test support in
`packages/envoy`, whether a module holds it or not.
Where a change keeps an import that a rule refuses, it adds a line for the import to
`cmd/dispatch-modules/baseline.txt` and runs `write`: the line is
`<importing package> <imported package> <rule> <issue key>`, with the importing package as its path
under `packages/envoy`, the imported package as its path under `packages/envoy` where it is a
package of this Go module and as its import path where it is not (such as
`github.com/jackc/pgx/v5`, which `lib`'s order rule refuses), and the key of the issue that removes
the import.
The change that removes the import deletes its line and runs `write` again.

A move's pull request holds one move map and the tree that its carry makes from it
(`tools/moves/README.md`), and runs no `write`.
A `file_rename` of a package's directory needs no preparation where its map lists the module notes
and the three outputs in `non_go_targets` and the package's path under `packages/envoy` in
`symbols` (`tools/moves/README.md`, "The map"): each entry of the outputs is one exact entry, which
the rename substitutes with the package.
Where a claim of a directory above the package holds it and the destination is outside that
directory, a preparation pull request, which is no move, first adds to the module's note a claim of
the package's own path at the base and runs `write`, so the list holds the package's own pattern for
the rename to substitute.
A `go_decl_extract` into a new package needs a preparation that makes the package, one file with
its package clause under a path that its module claims, adds a baseline line for each import that
the carry adds and a rule refuses, and runs `write`.
A move puts each package under a path that its own module claims, or that no module claims, and
keeps the set of rules that apply to it; `check` names each rule that differs.
The one exception is a rename inside the claim of another module that already held the package's
directory at the base, which carries the package's own claim.
Where a map left bytes other than `write`'s, the next pull request that changes an output runs
`write` and commits each file it changed, the baseline among them, and a pull request that changes
neither output runs `check` and passes.

The target's `data` is the one list of what the check reads: each input of its commands that can
change a refusal or a check's result, so a change to any of them reaches it. `check` reads every
non-test Go file of the `packages/envoy` module, whatever its build constraint, so the target holds
the `go_files` of the module's packages (`//packages/envoy:go_tree`, which `bazel/tree-aggregates.sh`
writes), not the sources of its Go libraries: `bazel/go/defs.bzl` says why the two differ.
`bazel/test-inventory.sh` holds each aggregate to the packages under its directory, so a package
added there fails that check until the script writes it in, and then reaches the target: a package
added anywhere in the module changes what `check` decides, since the test-support rule denies each
package of test support there. The target holds no move map: a map changes no refusal, the mode
script reads one only to choose `check` over `check --exact` for a change to an output, which the
target holds, and a move's Go files are in the target.

## Why every Biome step prints every warning and error

Every step that runs Biome over a tree links here, and each but the whole-tree check carries
`--diagnostic-level=warn --max-diagnostics=none`. Biome prints 20 diagnostics by default, and
infos count among the 20, so the error that fails a step can be one it does not print. #5195's
lint run
(https://github.com/cybermonklabs/legion/actions/runs/45179104499/job/137708378563) printed 20
infos, then `Diagnostics not shown: 17.` and `Found 1 error.`: the error, a formatting error in
packages/envoy/internal/dispatch/api/testdata/visual-shot-reads.json, was among the 17, and the
log did not name it.

`--max-diagnostics=none` removes the limit. `--diagnostic-level=warn` leaves out the infos, and
an info fails no step: of Biome's flags, only `--error-on-warnings` makes a diagnostic below an
error fail, and it makes warnings fail, not infos. The level must not go above `warn`. Biome
counts only the diagnostics the level keeps, so with `--diagnostic-level=error
--error-on-warnings` a tree whose one fault is a warning exits 0, where the step without the
level exits 1.

The whole-tree check, the test `//.github/scripts:check_biome_tree`, runs
.github/scripts/check-biome-tree.sh, which passes `--max-diagnostics=none` and no
`--error-on-warnings`. Biome does not read a file of its `files.maxSize` or more and says so in
one diagnostic, a warning from Biome 2.4.12 (an info before), while it exits 0; the script fails
naming each such file from that diagnostic, whatever its severity mark. `--files-max-size` would
not stand in for it: it does not change the limit of a nested biome.json that sets none
(packages/claude-envoy's), which stays at Biome's default of 1 MiB. With the mark read as one
exact letter, the pinned Biome's `!` made the script blind to every skipped file:
.github/scripts/check-biome-tree.test.sh's size cases are what failed.

## Why Biome is pinned

Every package.json that names `@biomejs/biome` names it as `2.5.15` exactly, so bun.lock holds one
Biome and no install moves it. These facts set the pin, and a move of it reads each again.

- 2.4.x has a race in the workspace's file sources (biomejs/biome#10268, fixed by #10774 in
  2.5.2). `insert_source` takes a file source's index from `boxcar::Vec::iter().position()`, which
  skips slots other threads are still writing and so counts a wrong index; the lookup that follows
  finds nothing. A scan that indexes the three biome.json files at once then fails with "The file
  …/biome.json does not exist in the workspace" and "the configuration resulted in errors": 1 of
  3,841 Biome steps in 1,000 CI runs (run 45831764910), and 33 of 1,339,721 runs of that step's
  command on a tree of only the configs at 2.4.11, against 0 of 1,339,711 at 2.5.15.
  The same miss on any other file the scanner indexes is a warning the scanner drops unless
  `--verbose`, so that file leaves the module graph for the run, and `noImportCycles` and
  `noFloatingPromises` read less than the tree: two tsconfig.json files did so in one of 336,000
  runs with `--verbose`.
- 2.5.2 to 2.5.4 can deadlock when a type-aware rule is on (#10931, fixed in 2.5.5), and
  `noFloatingPromises` is one.
- From 2.5.14 Biome stops type inference at 200,000 types and says so in an internal warning.
  packages/contracts/src/dispatch-api.generated.ts, which `bun install`'s postinstall writes, is
  past it. The file is in .gitignore, but Biome still reads it as a module the checked files
  import, so biome.json leaves it out with `!!`; the whole tree's diagnostics are the same with
  and without it, less that warning.
- 2.5.15 panics ("path is expected to be under the root") on a file symlink that points outside
  the project while `vcs.useIgnoreFile` is on (biomejs/biome#12984, fixed in 2.6.9). No tracked
  file is such a link, so the panic is loud where it can happen: a change that adds one fails
  every Biome step until it goes or the pin moves to 2.6.9. For this reason
  .github/scripts/check-biome-tree.test.sh copies the script into its fixtures rather than linking
  it. 2.6.9 is not the pin yet: on this tree it checks 6,740 files in place of 3,155 and reports
  2,787 errors.
- 2.5.15's launcher, the `bin/biome` script that `bunx biome` runs and that starts the native
  binary, exits 0 when a signal kills that binary: it takes its exit code from the child's exit
  status, which is null then, so a crash reads as a pass (biomejs/biome#12233, fixed by #12251 in
  2.6.0, though Biome's changelog lists it under 2.6.2). The repository patches the launcher with
  that fix (`patches/@biomejs%2Fbiome@2.5.15.patch`) until the pin moves; a move to 2.6.0 or later
  deletes the patch.
- From 2.4.12 the diagnostic for a file over `files.maxSize` is a warning (`!`), not an info
  (`i`) (biomejs/biome#9980), which .github/scripts/check-biome-tree.sh reads
  ([why every step prints every diagnostic](#why-every-biome-step-prints-every-warning-and-error)).

A change of the pin runs `biome migrate --write` and `biome format --write .` over the tree, and
names the open pull requests whose own lines the new formatter rewrites.

## The harness pool

.github/scripts/harness-pool.sh runs a job's independent commands beside each other. A job's steps
run one after another, and a check that mostly waits - on a fetch, a build, a container - keeps
the runner's other cores idle while it runs as a step of its own. Each command makes its own
temporary directory (mktemp); the pool gives it none. The `targets` job of ci.yaml queues the quality
report this way, in a pool of its own beside the job's other steps
([the quality report](#the-quality-report)); the checks and harnesses of every test job are Bazel
targets, which Bazel runs beside each other
(docs/testing/which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran).

A pooled step keeps its name, its `if:` and its working directory, and runs
`harness-pool.sh start <name> <command>`, which queues the command and returns: the step's
result says only that its command was queued. The commands start in the order queued, no more
at once than the runner has processors (nproc), each in a session of its own with its standard
input from /dev/null, its output in a log of its own, SIGINT and SIGQUIT at their defaults (a
command started with `&` by a shell without job control starts with both ignored, which would
make a harness's own INT traps do nothing), and the runner's per-step files (GITHUB_STEP_SUMMARY,
GITHUB_OUTPUT, GITHUB_ENV, GITHUB_PATH, GITHUB_STATE) pointed at files of its own entry, since
the step that queued it has ended. A later wait step waits for the last of them and is their
verdict: it prints each one's log in a group of its own headed by its exit status, wall seconds,
CPU seconds and seconds waiting for a slot, fails with an `::error` naming each that failed, and
writes the same table to the job summary. `--allow-none` makes a wait that judged nothing pass,
for a pool whose every command has an `if:` of its own, as the quality report's has. A cancel or
the job's timeout during the wait signals it: the step `exec`s it, and the runner signals a
running step only when its condition no longer holds (on a cancel or the job's timeout); on its
own shutdown and on a step's own timeout, whatever its condition. The runner sends an INT first
when it cancels a step, when the step times out and when the runner itself shuts down
(actions/runner's ProcessInvoker, CancelAndKillProcessTree). An INT stops the wait: it names each
command still running with its log so far and exits 1. A TERM that reaches the wait while it
still waits ends it at once, with status 143 and no report, as a TERM ends the shell of a plain
step; once the report has begun, the wait ignores INT and TERM. A recorder killed before its
command ended is a failure, and the pool ends that command's session before its slot goes to
another. `start --minutes <n>` bounds one command as a step's timeout-minutes did and hands it
HARNESS_POOL_DEADLINE_MS. The runner ends a step's leftover processes only at the job's end, so a
command outlives the step that queued it and the job's timeout-minutes still bounds it.

A command belongs in the pool when nothing else in the job writes what it reads and it reads
nothing of its parents. One that needs an earlier step is queued after it, and a step that
writes GITHUB_OUTPUT for a later step, or runs Bazel, stays a plain step.

The pool keeps a record of when each line of each command's log was written: GitHub stamps a
job's log by the line, and a pooled command's log reaches GitHub only when the wait prints it at
the end. The pool starts .github/scripts/harness_line_times.py beside each command, on that
command's log, and it writes `<epoch seconds with microseconds>\t<the line's bytes>` per line to
the entry's `.lines`. A line's time is after its write and normally within one poll of it, 50 ms.
The record decides nothing: the stamper reads the log and never the command, and a stamper that
fails leaves an incomplete record. .github/scripts/harness_case_times.py reads one pool's cases
out of such a record (docs/testing/when-each-shell-harness-ran-its-cases.md#when-each-shell-harness-ran-its-cases).
The one thing the pool changes for a command is PYTHONUNBUFFERED=1, so that a Python program's
lines reach the log when it prints them rather than when it ends and carry their own times.

.github/scripts/harness-pool.test.sh and harness_case_times.test.sh, the Bazel targets
`//.github/scripts:harness_pool_test` and `//.github/scripts:harness_case_times_test`, hold the
pool and the reader to this.

## Shared source packages

The shared test-fixtures package has no build: nothing imports it at run time, and its consumers
read its sources through the workspace.
The secrets broker's TypeScript client likewise has no build because its consumers read its
sources through the workspace.
`packages/envoy-client` imports that client's broker credential.

## The reusable-workflow call limit, and the two files ci.yaml calls

`.github/scripts/check-workflow-files.sh#CALL_LIMIT` holds each workflow to 45 unique reusable
workflows, including indirect calls, five below GitHub's limit of 50. ci.yaml calls two files of
its own: `envoy-go-legs` calls .github/workflows/ci-job-envoy-go.yaml, and `envoy-go-race-docs`
calls .github/workflows/ci-job-envoy-go-race-docs.yaml. Every other test runs as a Bazel target in
a leg of a test job, which calls no file, so a new test adds no call.

A called file's jobs report under the caller's name (`<caller> / <job>`), and ci-ok reads them
through the caller's one result
([below](#a-job-split-into-legs-is-judged-through-its-caller)). The race-docs file holds two jobs
over the same steps, `envoy-go-race-docs-leg-3` and `envoy-go-race-docs-legs`, since a job's `if:`
cannot read its matrix: leg 3 runs on every admitted call, and legs 1 and 2, whose `if:` reads the
event alone, leave out a pull request.

## What the envoy-go job runs

`envoy-go-legs`: Envoy's five native unit legs, the unit tests of the envoy module's packages
against the leg's Postgres, each leg reading its complete package list from .github/go-legs.yaml
through .github/scripts/go_legs.py ([why legs](#why-envoys-go-tests-run-in-legs)). Every other
Envoy test, the race lane but the document service, the container-backed NATS matrix, the
integration suite, the timing-sensitive rows and the plain runs the race build cannot make, is a
Bazel target that a test leg runs where the graph places it. The legs stay native until their port
to Bazel targets lands. Every admitted call runs all five. The job's display name is `envoy-go`, so
its check runs keep the names `envoy-go / envoy-go (leg N)` that Verification checks read; a
dispatch names the job by its id, `envoy-go-legs`.

The Bazel targets whose every test these legs, or the document service's race legs, already run
carry the tag `native-envoy-go`, and `targets` selects none of them on any route, so a test runs
once in a run. A target that also runs a test the legs skip (the unit step's `-skip`, or what the
race build cannot run) carries no tag and stays selected, and its other tests run twice until its
port lands; so does a target that runs its tests in another build than the leg's, under the race
detector or compiled with `-l`. The change that moves a native job's tests to Bazel targets takes
the tag off its targets with the job.

    bazel query 'attr(tags, "\bnative-envoy-go\b", tests(//...))'

No leg installs Bun. pmdoc's Go tests read the browser editor's answers from
testdata/engine-answers.json, which the target `//packages/envoy/internal/dispatch/pmdoc/gen:check`
holds current.

## Why envoy-go leg 5 installs Quint

Leg 5 runs `modelreplay`, which checks that a Go counter agrees with traces from the pinned Quint
and its Rust evaluator. The install step runs only in leg 5 and does not install Java. The
`modelreplay/fixturelock` test is a Bazel target of its own, which installs its own tools.

## Why envoy's Go tests run in legs

A go test step lasts as long as its longest package, or as its packages' sum over the runner's
four cores when that is longer. envoy-go's unit step ran the module's 211 plain packages in one go
test: about 4,050 s of package time over four slots, 1,113 s at the median of ten green merge
groups on 2026-11-25 (14:00Z-17:15Z), after the job's other steps had spent about 8 minutes, so
envoy-go took 28.4-31.6 minutes there. So the unit step runs in five legs, each on a runner of its
own, each reading its complete package list from .github/go-legs.yaml through `go_legs.py` and
running `database-skips.sh --count-table`, so skip accounting stays in the same native process that
runs the tests. The document-service race job likewise keeps its three static native legs.

Measured with these legs on their own ubuntu-24.04-arm runners, each with its job's setup
(throwaway run 45676312472): the unit legs took 607, 532, 398, 413 and 233 s as jobs, setup 76-90 s
each.

The Dispatch store and delivery then shared a leg, and the store set the job's time: in the 12
green merge groups of 2026-11-27 10:48Z-16:49Z that leg was the longest of the five every time,
639-715 s as a job, the store's package 583-654 s and delivery's 511-537 s beside it. Both
packages spend most of that in their serial tests, which wait rather than compute: in throwaway
run 46045787549 (main 45c293ad, vmstat every 2 s and each test process's CPU time) the store's
serial tests took 362 s of its 630 s with its process using 0.38 of a core, and delivery's 459 s
of its 530 s at 0.09 of a core. Serial tests of one package cannot run beside each other, so
delivery moved beside the NATS auth service, whose leg was idle as well.

Two rules the native legs keep:

- **The NATS auth service runs in both the unit legs and its race target.** Its hold rows read the
  broker's hold row from Postgres and skip without it, and the unit legs count their database
  skips, so its native plain leg includes it beside its race run.
- **Every package of the skip counter's table is covered by the native unit legs.**
  Each leg counts skips through `database-skips.sh --count-table` over its complete package list.
  A leg with no table package prints `database_skips=NONE`.

What it costs: each leg repeats its setup, about 80 s for a unit leg, so the legs use more runner
minutes than one runner per suite would. Standard runners on this public repository bill no
money; the cost is runner concurrency.

## A job split into legs is judged through its caller

ci-ok needs the ci.yaml job that calls a legs file (`envoy-go-legs`, `envoy-go-race-docs`), and
GitHub makes that caller's result out of every job of the called file: a job that failed fails it,
and a cancelled one fails it too. A job that its own `if:` skipped fails nothing, so race-docs legs
1 and 2, which a pull request leaves out, leave the call passing there. The legs carry no condition
of their own beyond that event term and always run their literal matrices.

No job of those files waits for the legs only to restate their result: no ruleset requires a
check-run name of the legs' callers (main's requires `ci-ok` and `pr-title`), and such a job would
wait for a runner of its own on the run's critical path.

## The round trips of each envoy-go job's Postgres

"Time round trips to the idle service and start the round-trip probe" builds the probe and measures
each Postgres service before the tests start.
It measures the published `localhost` port the tests use and the direct container address, so their
difference can show the cost of the published port's proxy.
It then starts one sampler per service, with a round trip on each path every 200 ms.
"Report the round trips" runs even if a test failed, stops the samplers, and prints their summaries
and the file row counts.
The leg uploads the measurements in `pg/roundtrips-<service>.tsv` in its go-test-events artifact.
The reader, `.github/scripts/go_cpu_record.py roundtrips`, matches each CPU row to an invocation: an
events file holds a row of its package whose start is in its time window.
Where two such windows of one package overlap, the row goes to the file whose events ran at least
one of the tests the row's `-test.run` names and no other top-level test.
A row still ambiguous or unmatched makes the reader exit 1.
`pg/mode.txt` records the mode because the run API does not return dispatch inputs.

The `round-trips` choice defaults to `default`, the mode used on pull requests, merge groups and the
daily run.
`plain`, `delay-0.5ms`, `delay-1ms` and `sample-alone` add a mixed SQL and wall-time control to the
idle measurements.
The delay modes add 0.5 ms or 1 ms of delay after the first idle measurement and repeat it with the
delay in place.
They put the delay on the host end of each Postgres container's virtual Ethernet link: both the
published port and the direct address reach the container over that link, so the tests and the
probe take the same delay without any URL changes.
`sample-alone` adds the same control as `plain`.

## The CPU time of each envoy-go test binary

Each leg of `.github/workflows/ci-job-envoy-go.yaml` records, for each test binary it runs, the
package, the wall seconds and the user and system CPU seconds, so that a leg's time can be split by
package and compared across the runners of one label, whose CPUs differ.

The legs run native `go test`, whose `GOFLAGS=-exec=...` sends each test binary through
.github/scripts/go-cpu-exec.py. The rows go to `$RUNNER_TEMP/go-test-events/cpu/` through
`GO_CPU_DIR`, and "Upload the go test events" carries them beside the `*.jsonl` events.
A Bazel test that runs `go test` itself gets no `GOFLAGS` from the leg, so the binaries it runs
write no nested row. `.github/scripts/go-cpu.test.sh` holds the wrapper to passing arguments and
exit status unchanged.
Two steps around each leg's tests print what the rows add up to:

- "Record the runner's facts and start its CPU sample" (`.github/actions/go-cpu-start`), right after
  the cache restore, runs `go-cpu-runner.py start`. It prints one `go-cpu runner:` line (the CPU
  parts and their counts, the CPUs the job may use, the memory, the kernel, a fixed SHA-256 probe on
  one CPU and on all of them, the Go build cache's entries, GOFLAGS and the CPU model) and the raw
  lscpu and /proc/cpuinfo in a collapsed group, keeps the same under
  `$RUNNER_TEMP/go-test-events/cpu/runner/` with /proc/stat as the job's start, and leaves a sampler
  appending /proc/stat's cpu line there every 2 s.
- "Report the CPU time of each test binary" (`.github/actions/go-cpu-report`), the step before the
  leg's "Upload the go test events", runs `go-cpu-runner.py report`. It stops the sampler, keeps
  /proc/stat as the job's end, and prints the `go-cpu job:` line, the rows summed by class, and the
  `go-cpu usage:` line, the CPU the whole machine used between the two steps, with the build cache
  entries the job added and the CPU of the leg's Postgres container. The upload then carries the
  rows and the runner's files in `cpu/` of the artifact `go-test-events-<job id>`, beside the
  `*.jsonl` events, so a reader of the events reads only `*.jsonl` and a reader of the record only
  `cpu/`.

The report only measures: it runs under `if: always()`, so a failed or cancelled leg is measured
too, with `continue-on-error: true`, so it fails no leg, and with `timeout-minutes: 2`. The start's
`timeout-minutes: 1` bounds its probe, which hashes 256 MiB once and once on each CPU, and its
`continue-on-error: true` keeps a start that runs past that minute from failing the leg or its
tests, since no test result may depend on the record. Each leg's `timeout-minutes` and
`JOB_TIMEOUT_MINUTES` include those 3.

## Why the document service runs alone under the race detector

The document service alone, under the race detector, with a deadline of its own. It is by far
the slowest package of the race lane - 1773 s of the 1842 s the first step of the race job then
spent on main at 14d907b6 (job 123461966609) - and sharing a 30-minute step with the other
packages left it no headroom: that step died on go test's own deadline at job 123503246603.
The suite runs whole on every admitted call, in three native `go test -json -race` legs
(.github/ci-notes/ci-job-envoy-go-race-docs.md says how the legs split it). No Bun: no test file
here runs it. It runs under -race because a read that walks a live document without its lock
races the room's peers, which no ordinary run shows
(`packages/envoy/internal/dispatch/docs/live_read_race_test.go#TestReadsOfALiveDocumentRunBesideItsPeers`,
LEGION-499).

The same run is the package's run under Go's cleanup detector: GODEBUG=checkfinalizers=1 makes
the runtime report a cleanup or a finalizer whose closure or argument reaches the object it is
attached to, a cycle that keeps that object alive for the life of the process and so holds this
package's memory. This is the only package of the repository that registers a cleanup, so no
other run needs it. The detector is the runtime's own bookkeeping and runs beside the race
detector in one process, so nothing runs the package again for it.
The package's TestMain count of the services its tests left alive prints here too, since -json
streams the binary's own output (`docs: 1286 services built, 0 still alive` in job
137289139255), and fails the run. What the race build cannot run or runs shrunk (the room-memory
bounds, the upload past the decode cap, the settlement that stamps more blocks than ygo's default
queue, the full-size render-reuse storms and the xid window tests) runs plain, under the cleanup
detector too, as Bazel targets of its own, which .github/scripts/go_name_lists.py holds complete.

## The gorilla/websocket hold

The root go.work is the one list of Go modules (packages/daemon, packages/envoy,
packages/envoy/infra and tools), so every go command of the repository selects versions in one
resolution, and Bazel's go_deps reads the same go.work (its `go_deps.from_file` line in
MODULE.bazel): go and Bazel build with the same version of each module. One module is held below
what the requirements select. github.com/gorilla/websocket stays at
v1.5.4-0.20240701034025-d67f41855da4, the version the
pinned ygo fork requires (packages/envoy/go.mod, the comment above its ygo replace). The daemon's
k8s.io/client-go requires v1.5.4-0.20250319132907-e064f32e3674, which the version selection would
take, and with it ygo's closing handshake ends on a reset (the fork's RELEASE_NOTES.md).

`replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4`
holds it, written where each kind of build reads it:

- The root go.work, for every build in the workspace: CI's Go tests, the issue pods' checks, the
  daemon's release builds, the release builds of envoy-listener and agent-secrets
  (.github/workflows/release-envoy-listener.yaml runs them in packages/envoy, under the root
  go.work), and the worker image's go and go-notices stages (packages/daemon/docker/worker.Dockerfile
  copies go.work). go_deps applies a go.work's replace after its version selection, so Bazel's
  targets build the held version too.
- packages/envoy/go.mod, for the builds with no workspace: the server image
  (packages/envoy/docker/Dockerfile copies packages/envoy and no go.work) and the GOWORK=off builds
  of .github/scripts/build-envoy-command.sh.
- packages/envoy/infra/go.mod, for the heldport wrapper image's build in module mode.
- packages/daemon/go.mod, for a build of the daemon with no workspace, though no shipped one runs so.

A requirement alone would not hold it: `go work sync` writes the version the workspace selects
into each module's go.mod, which a build with no workspace then selects. A replace is not synced.
In every one of those modes `go list -m github.com/gorilla/websocket` prints the held version
after its `=>`. The daemon itself links no package of gorilla/websocket (`go list -deps -test ./...`
in packages/daemon names none), so the hold moves what packages/envoy and packages/envoy/infra
link, not the daemon.

The hold ends with a fix of ygo's closing handshake for the newer gorilla, cut in
cybermonklabs/ygo: then the four replace lines go, and the selection takes the newer version again.
An envoy test that fails at the held version is fixed in envoy or in the fork, never by a second
resolution: a go.work of a module's own would give go a version selection that Bazel's one go_deps
cannot follow.

## The Lean model of the airlock, and why its fuzz run is two minutes

The Lean model of the airlock and the Go code it covers: the model is built, the axioms the
theorems Axioms.lean names rest on are printed and held to the three Lean's own kernel admits, and
FuzzAirlock drives Validate, Decide and Rewrite against the model's program, so a change made
on one side and not on the other fails here rather than in production. The test
`//packages/envoy/internal/cipher/proxyrules:formal_model_airlock` runs the model's leg at depth
`ci` through the models command (`models run airlock`), and a test leg runs it wherever a change
reaches the model, the Go code or the comparison.

The `ci` depth fuzzes for two minutes because that time counts against the model's five-minute
limit, which the leg enforces with `--enforce-limit`. A run at depth deep, which ci-results.yaml's
formal-models job makes on its daily schedule for each model a program check names
([the CI results pair](#why-the-ci-results-workflows-are-a-pair-and-why-their-jobs-hold-no-private-input)),
fuzzes for 1,800 seconds. That job restores the Go fuzz corpus at both depths and saves it only at
deep depth on main. Nothing prunes older corpora:
[the fuzz corpus family](ci-caches.md#the-fuzz-corpus-family) says how GitHub evicts
them.

## The pr-title job: what it checks, and why it posts nothing

pr-title, another check main's ruleset requires, and with `ci-ok` one of the jobs of this file
named for a required check. A pull request's title, body and commit messages reach main's squash
commit, the generated release notes and GitHub's pages, and its comments and reviews are public on
its page, so this job checks them, and that the title is a conventional commit subject, at every
push to a pull request that is not a draft, when a draft is marked ready, and on the merge queue's
group. It holds no secret, so it checks the rules check-private-names.sh spells;
.github/workflows/private-names.yaml checks the same text and the head's files with the
deployment's own list, and reports `private-names` on each same-repository pull request to main
(.github/ci-notes/private-names.md).

It posts nothing: pr-title is this job's own check run, which GitHub puts in this run's own
check suite, where a check run created with POST /repos/.../check-runs under GITHUB_TOKEN
joins the Actions App's first suite at that commit instead, which has left a required check
green in another workflow's suite and the merge queue refusing to enqueue
(.github/scripts/post-check-run.sh's header holds those measurements). So no step here calls
that script, and the job holds no `checks: write`.

A merge group carries no pull request, only the queue branch it runs on, so find-pr-payload.sh
reads every pull request the group lands, the squash commits from main's commit under the group to
its head ([the base](#the-commit-a-change-is-measured-against)), which
.github/scripts/merge-group-entries.sh lists: the one that branch names and each entry ahead of it,
which the queue lands with the group. It writes each in the shape check-pr-text.sh wants;
the check step's .github/scripts/pr-title-check.sh runs check-pr-text.sh over each, names each
whose text fails, and fails when any fails, so a group behind an entry whose title is no
conventional commit subject fails too. pr-title.yaml runs on an edit alone, whose payload carries
the pull request, so a pull request that is opened, reopened or pushed to gets its pr-title from
this job, and a fork's head gets one too: a job's check run costs no token scope, where a POST
needs `checks: write`, which a fork's run's read-only GITHUB_TOKEN does not carry. A dispatched run
and a scheduled run carry neither a pull request nor a group and have no text to check, so there
the checkout and the check are skipped and the job does nothing: it runs on them only so that
GitHub evaluates its name, `pr-title (dispatch)` or `pr-title (schedule)`, which no ruleset reads.
Its `if:` is the draft term alone, since the job runs on every event this workflow runs on. A job
GitHub skips still posts a check run, and a skipped one is a pass; GitHub does not evaluate the
name of a job it skips, so on a draft's run, which skips this one, the check run carries its
`name:` expression's own text and not `pr-title`
([names](#why-a-dispatched-run-off-main-reports-under-names-of-its-own)).

## What the pr-title job's scopes are for

What the two scripts this job runs, find-pr-payload.sh and check-pr-text.sh, read through gh, and
nothing else, through GitHub's GraphQL API, whose budget is apart from the REST one the rest of CI
spends: the pull request's commits, from GitHub's comparison of its base branch with its head, and
the commits of its base branch that touch .github/issue-key-cutoff (`contents: read`; the REST
compare route reads the commits instead when that comparison is short, as it is past 1000
commits), the pull request itself, its reviews and its review comments (`pull-requests: read`,
which find-pr-payload.sh's read of each pull request a merge group lands needs too), and its
issue comments (`issues: read`). The issue-key rule's releases and diffs are REST reads, made
only once that rule is active (`contents: read`, and `pull-requests: read` for the pull request's
files). No `checks: write`, since this job posts no check run.

## Why pr-title refuses a re-run attempt in a step of its own

A merge group is tested once: the queue builds a new group rather than re-running one, so
an attempt above the first checks a tree the queue is no longer waiting on. This job refuses such
an attempt in a step, rather than by a term of its `if:`, because it is named for a check main's
ruleset requires: an `if:` can only take the job away, a skipped job's check run is a passing
required check, and a dead group must get a real failure rather than the check concluded by
nothing. It comes before the checkout because no step after it runs once it has failed.

No other job of ci.yaml reads the attempt but the cancel act's step, which acts on attempt 1
alone. A re-run of failed jobs (`gh run rerun --failed`) leaves out a pr-title that succeeded and
keeps its result, so this refusal binds only where pr-title itself runs again.

## What the pr-title job checks out

The job reads nothing of the tree but pr-title-check.sh, the find-pr-payload.sh and
check-pr-text.sh it runs, the gh-read.sh both of those source, the check-private-names.sh that
check-pr-text.sh runs, and, on a merge group, the merge-group-entries.sh that find-pr-payload.sh
runs, with the edited-migrations-base.sh that one runs and its fetch helper, so the .github cone
is the whole checkout it needs.

## What the pr-title check step maps, and how it runs its scripts

On a merge group, `pr-title-check.sh` checks the entries ahead of the group's own entry too, and the
step fails when any entry fails.

The step maps no secret: a merge group and a pull request's own events run that pull request's
workflow files, which could print one. PRIVATE_NAME_PUBLIC_ONLY=yes runs check-private-names.sh's
rules that the script spells, on every event, and refuses a term list it is handed (that script's
header). The head and text of each same-repository pull request to main are checked with the
deployment's own list by .github/workflows/private-names.yaml, from main's copy of both scripts,
under the check name `private-names` (.github/ci-notes/private-names.md). The step runs
pr-title-check.sh by the checkout's own path, which runs the other two from its own directory, and
check-pr-text.sh runs check-private-names.sh from its own directory.

## The merge queue's cancel act. Main's queue builds each group on top

The merge queue's cancel act. Main's queue builds each group on top of the group below it,
so when a group fails, every group built on it can no longer merge: the queue takes that
pull request out and rebuilds the groups above it. That removal deletes the group's branch, so
.github/workflows/merge-group-removed.yaml force-cancels the removed group's own run, and the
groups built on the failed one keep their runners until the queue rebuilds them.

The step "Cancel the merge-group runs the queue replaced" of `targets` runs on a merge group's
first attempt, and it has one act: it cancels the groups of the same pull request the queue has
replaced, which test a tree that will not land. Its own queue branch names that pull request
(`gh-readonly-queue/<base>/pr-<n>-<parent sha>`), and .github/scripts/merge-group-cancels.sh
decides from it and the run list which runs those are: the script makes no GitHub call and prints
one `cancel <run id>` line per run to force-cancel, in the order to act on them; its header says
what it reads and why. The step runs .github/scripts/cancel-started-act.sh, out of the run's own
checkout: a merge-group run checks out the queued tree, so the script it runs is the queued
change's copy, which that change's review has read. It is a step of `targets` and not a job of its
own, so it costs no runner of its own, and it starts as soon as `targets` has checked the route.

Each cancel is `POST /repos/{owner}/{repo}/actions/runs/{id}/force-cancel`, acted on in that
order. A force-cancel bypasses `if: always()` — the step of a running job is left skipped,
not run, measured on a probe run of this repository — so a force-cancelled run's ci-ok, which
waits for every job of the run, is left unstarted or cancelled rather than concluding. That is
what this act wants: a failing ci-ok on a group the queue still holds could take an innocent pull
request out of the queue. A failing verdict reaches the queue at the end of its run, when ci-ok
concludes, whether the group is the front or behind it.

The step follows these rules:
  * it runs only on `merge_group` and only on attempt 1: a re-run attempt replaces nothing;
  * it decides nothing this run tests, so it carries `continue-on-error`, and its failure fails
    no check: a force-cancel that fails leaves a warning, since the run it names may have
    completed between the list and the call, and an act that reclaims nothing is no failure of the
    run it runs in;
  * `actions: write`, which `targets` holds for it, is what `gh run list` and the force-cancel
    need (a scope granted `write` grants its read);
  * its step's token is ${{ github.token }}.

The act reads its run list through .github/scripts/gh-read.sh's gh_read, with up to three
attempts for transient failures. A known permanent answer stops before a rate probe or retry.
The removal act of .github/workflows/merge-group-removed.yaml uses the same helper and ends
UNKNOWN with no cancel when a read fails.

The sourced helper returns 0 for success, 77 for a known permanent refusal, 75 for a terminal
rate/deadline failure, and 1 for unknown failure or an exhausted transient ladder.
Only a failed complete command with the final gh marker returns 77.
A handled internal gh failure keeps the wrapped command's success 0.
The helper classifies HTTP response evidence. Caller loops consume 77 at their retry boundary,
not by parsing HTTP text again. Terminal-only callers keep their existing failing, warning or
UNKNOWN outcomes.

Both api and run-list commands are traced under gh_read. Single-response metadata and a
validated final response from a failed multi-request trace can establish a permanent answer.
The reused inline SDK parser needs Python 3.9 or later on that failed multi-request path.
Only a validated empty intermediate redirect can lead to another frame.
Outgoing headers and bodies are not response evidence, including under `--silent`.
Paginated and traced run-list calls keep their original unread-budget representation
for rate decisions. A permanent marker takes precedence before that representation can probe.
`GH_READ_PERMANENT` is a private per-call pathname holding an empty file or the word `permanent`.
gh_read creates it, supplies it only to its wrapped command and deletes it when that call ends.
The marker applies throughout the wrapped command, including a nested wait if used.
Completed gh calls, including untraced calls, clear it and can set it sequentially.
The last completed gh decides the marker, but a successful wrapped command still returns 0.
Run-list stderr is buffered until gh ends, then gh's own lines are forwarded without the trace.

The multi-request parser, `.github/scripts/gh-read.sh#_gh_read_json_pages`, consumes prior
successful frames line by line and replaces current page and header state. At the first non-2xx,
nonredirect failure, `stream.read().splitlines()` materializes the remaining completed trace tail.
An offsets list and joined evidence add linear storage. Memory is O(failed tail + current GraphQL
page body + headers/longest line), with no local constant byte bound and no fixed bound on one
input line. A timeout bounds time, not bytes. SDK per-body omission does not bound the total
trace. The committed family's 16 members total 16,391 bytes, with a maximum member of 1,952 bytes.
Those static sizes do not bound production traces. No demonstrated exploit or measured
parser-memory failure was established, and this description adds no byte cap, defensive gate or
instrumented telemetry. It claims no SDK-wide cap or measured memory compliance.

Under the marker, paginated API and run-list calls produce a temporary on-disk trace and an awk
scan even when the complete command succeeds. The Python multi-request parser runs only for a
completed failure needing classification. No latency or heap measurement of this cost is
claimed, and no result cache skips it.

## The verdict: ci-ok

ci-ok, one of the checks main's ruleset requires, is the `ci-ok` job's own check run, which GitHub
puts in this run's own check suite, where a check run created with POST /repos/.../check-runs under
GITHUB_TOKEN joins the Actions App's first suite at that commit instead, which is another
workflow's as often as not (.github/scripts/post-check-run.sh's header holds that measurement). It
needs every other job of ci.yaml but `private-names`, whose own check run is the required check
(#the-private-names-job-on-a-merge-group), and its step "Judge every job of this run" succeeds only where
each of them succeeded, or was skipped while `targets` succeeded, so that its skip came from its
own `if:`, which reads the event alone. Where `targets` failed (a refused route, a failed
selection, a failed check of the graph, a priority conflict), every work job is skipped behind it,
and the verdict fails, naming `targets`. ci-route.test.sh holds that rule over every route and
failure.

Its first step, "Account for every browser target's rows", runs .github/scripts/ci-ok-browser-rows.sh:
it downloads this run's `ci-targets` artifact and every `bazel-bep-test-browser-<leg>` artifact,
holds browser-expected.json's labels to the test-browser legs' label lists in selection.json, and
hands both to packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts, which maps each expected
label to its record and fails by name on an expected label with no record, a label with more than
one, a record of a label nobody expected, or a missing blob or row list a target owes, then holds
each lane's rows to legRowFaults. The verdict step runs after it under `always()`, so a failure of
the row accounting is named beside the jobs' results, and either fails the job.

Its `if:` is `always() && (ALL)`, so it runs on every route that starts every job, and on no
dispatch that names a job or a release, where it is skipped and its check run carries its name
expression's text, never `ci-ok`. Under `always()` it runs after a failed or skipped job, and on a
run cancelled whole too, where the cancelled jobs' results fail the verdict. A draft pull request
runs every job but pr-title, whose own `if:` skips it, so a draft gets a verdict of its own; no
step refuses a draft.

`contents: read` is its checkout's, and `actions: read` the row accounting's download of this run's
artifacts. A job of its own waits for a runner, and that wait is the cost of this shape: it is
created with the run but starts only once the last of its needs has ended. It runs on
ubuntu-24.04-arm, whose pool queues apart from the x86_64 one
([why](#why-targets-pr-title-and-ci-ok-run-on-arm64)). The shape is kept because a late verdict is
right while one in another workflow's suite blocks the head until a person re-runs it.

## The private-names job on a merge group

.github/workflows/private-names.yaml reports `private-names` on each same-repository pull
request's head, from a `pull_request_target` run that checks the head and its text with the
deployment's own list (.github/ci-notes/private-names.md). No `pull_request_target` run comes on
a merge group, so once main's ruleset requires `private-names`, the queue needs that check from
this job, and the merge bot reads it on its staging run. It runs on the group's first attempt,
holds no secret, since a merge group runs a pull request's own workflow files, which could print
one, and runs the rules check-private-names.sh spells over the group's tree
(PRIVATE_NAME_PUBLIC_ONLY=yes). A secret does not go into a Bazel test either, whose environment
joins the action and the shared cache, so the job is not a test target. Its name is an expression
that is `private-names` only where a group's first attempt runs it. On the daily run it runs as
`private-names (schedule)`, over main's tip with main's copy of this file, which no ruleset reads,
and a failure of it shows in the run's conclusion. On every other run GitHub skips it and its
check run carries the expression's text, never `private-names`: a skipped job's check run is a
pass, and a pull request's head must get `private-names` from the list's run and nothing else.

It needs no job, and ci-ok does not need it: its result is the group's `private-names` check run,
so the verdict waits for nothing of it. Rule 13 of check-workflow-files.sh
(`.github/scripts/ci_workflow_rules.py#check_merge_group_jobs`) holds that shape: the job of that
id, its name `.github/scripts/workflow_paths.py#merge_group_check_name` and its `if:`
`.github/scripts/workflow_paths.py#MERGE_GROUP_CHECK_JOB_IF`, no needs, no secret, and no need of
it in ci-ok. Rule 9 lets no other job carry the name. ci-route.test.sh holds where it starts.

## Why a dispatched run off main reports under names of its own

A workflow_dispatch run of a ref other than main tests that ref's own tree, while a pull
request's run tests the merge of the branch with its base. Both put their check runs on the
same commit, the branch's head, which is the pull request's head, so under the plain names that
commit carried two ci-ok check runs with two verdicts over two trees, and a pr-title that the
dispatched run skips. Pull request #3513 at a368687e is the case, read on 2026-11-21: its
pull_request run 44860489650, over the merge with main, failed, and its ci-ok check run
136722779787 concluded failure at 03:58:53Z; workflow_dispatch run 44860519340 of the branch
passed, and its ci-ok check run 136723497213 concluded success at 04:02:35Z; the same run posted
pr-title check run 136712596880, skipped. GitHub's own reading of the pull request did not take the
dispatched run's: the commit's statusCheckRollup held 74 contexts, 73 check runs of pull_request
runs and one of CodeQL, and no check run of the dispatched run, ci-ok failure among them. That is
GitHub's documented rule (docs.github.com, "Troubleshooting required status checks", "Checks from
some workflow jobs are not evaluated": the checks of a workflow_dispatch run's jobs do not appear in
a pull request's checks and satisfy no required check). A reader that takes the commit's check runs
by name did: `commits/<sha>/check-runs?check_name=ci-ok` lists both, the dispatched run's first,
and a record that keeps one check run per name and lets the higher id replace the lower, as
packages/envoy/internal/cistore's does (cistore.go's check-run update), would hold the dispatched
run's success as the head's ci-ok, and its skipped pr-title as the head's pr-title.

So a dispatch off main never carries the plain names. ci-ok runs on a dispatch off main only on the
train, and is named `ci-ok (dispatch)` there; on a dispatch that names a job or a release it is
skipped, and GitHub, which evaluates a job's name only when the job runs, leaves its check run the
text of its name expression. ci-ok is named `ci-ok` on every other run, the bypass check's dispatch
of main included. pr-title runs on every run but a draft's. It is named `pr-title (dispatch)` on a
dispatch, main's included, `pr-title (schedule)` on a scheduled run
([the daily run](#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip)), and pr-title on
every other run. A draft's run skips it, leaves its name unevaluated, and its check run carries the
text of the expression, `github.event_name == 'workflow_dispatch' && … || 'pr-title'`, with the
conclusion skipped (check run 136755360755 of draft scratch run 44874260916, read 2026-11-21). A
check run named by an expression's literal text reads as a defect on the head, so the job's `if:`
admits workflow_dispatch and its steps check nothing there. Either way it is not named pr-title, so
a draft's head carries no pr-title from this file, and marking the pull request ready starts the
run that checks it. (pr-title.yaml, which runs on an edit of a pull request, draft or not, still
posts its own.) pr-title needs no job, so its name can read nothing but the event, and what keeps a
skipped pr-title from posting a pass named pr-title is that its name is an expression at all.

ci-ok's name reads `github.ref != 'refs/heads/main'`, GitHub's comparison, which ignores case. So
does ALL in its `if:`: a dispatch of refs/heads/Main, which ci-route.sh refuses, starts ci-ok under
the plain name, and its verdict fails, since `targets` failed. The dispatched run still reaches its
verdict and shows it on the head under its own name, so a reader by name finds one ci-ok and one
pr-title on a pull request's head, and they are the pull request's own. A pull request's run, a
merge group's run and the daily run or the bypass check's dispatch on main report ci-ok. Pull
request and merge-group runs report pr-title. Runs on main post their verdict on main's tip, which
is no pull request's head. No job reads whether another run exists to decide these names.
check-workflow-files.sh rule 9 holds every job that can carry a required check's name to the
condition of that name.

## A cache restore comes before every step that can write a path it names

In a job that restores a cache entry (actions/cache/restore, or the restore half of actions/cache),
the restore runs before every step that can write a path the restore names. For the Go module
cache, `~/go/pkg/mod`, that is every step that can run a go command: a `go` line of the step's own,
a script that runs one, or a test that starts one. A lookup (`lookup-only: true`) extracts nothing
and is not held to it.

Each restore step carries a `# why:` line naming this section: those of ci.yaml and the files it
calls, ci-caches.yaml, codeql.yaml, dispatch-browser.yaml, docs-site.yaml,
dispatch-browser-nightly.yaml and release.yaml, and those of the architecture-note and spec-file
actions. The restores of release-envoy-infra.yaml and release-envoy-listener.yaml (one restore step
and four setup-go caches) follow the rule and carry no line, since each of those files names itself
in its `on.push.paths`, so an edit of either starts that release workflow on main. In ci.yaml's
test legs the go-daemon restore comes before setup-bazel and every module download, and the leg's
runtime.bazelrc passes the cache to the tests at the one fixed path it fills.

Go leaves a module it extracts read-only: its files 0444, its directories 0555. The restore's tar
(`/usr/bin/tar -xf <entry> -P -C $GITHUB_WORKSPACE --use-compress-program unzstd`, GNU tar 1.35)
can neither replace nor add a file in such a directory. It logs `Cannot open: File exists` for each
file the earlier step left, extracts every other file of the entry, and exits 2, and
actions/cache/restore v6.1.0 then reports the whole restore as failed (`Failed to restore:
"/usr/bin/tar" failed with error: The process '/usr/bin/tar' failed with exit code 2`) and as a miss
(`Cache not found for input keys`). Lint's job 138186405808 (run 45317043698, a dispatch of
72001eaa368, with the restore after a test that ran go) logged 1,139 such lines, 744 of them as
`##[error]` lines, over the five modules the test's build had extracted:
github.com/klauspost/compress@v1.20.1 471, golang.org/x/crypto@v0.58.0 388,
github.com/nats-io/nats.go@v1.55.0 241, nkeys@v0.4.16 30 and nuid@v1.0.1 9. The rest of the entry
did land, so the step after it was not cold: 92 s there, against 102 s on a clean restore with the
restore first (job 138246432797, run 45335461923). What the order cost was a restore that read as a
miss, a log of errors that were no fault, and the earlier build, which compiled with no cache at
all: the test took 12.02 s in the first job and 8.02 s in the second. `~/.cache/go-build` is
writable, so tar replaces what an earlier step wrote there without a line in the log: that order is
a cost to the earlier step only, and nothing shows it.

So the instrument is the restore's own log: a `Cannot open: File exists` line in a job's restore
means a step before it wrote the module cache.
No job restores `~/.bun/install/cache` or `node_modules`.
The root `postinstall` runs `packages/contracts/scripts/gen-api.ts`, which assembles the two OpenAPI
JSON documents under `packages/contracts/schemas/` and writes the two Dispatch API type modules
under `packages/contracts/src/`, starting no Go command.
Those outputs are not restored cache paths, so a `bun install` writes no restored path.

No check of the workflow text holds this rule. The go command the lint restore met was inside a
test file a `bun test` step loaded, which no reading of the step's `run:` sees. A rule that refuses
a `go` line before a restore of the module cache passes that case and refused the envoy fill below;
one that also refuses `bun install` and `bun test` steps refuses steps that write no restored path.
A check at run time is exact: right before an extracting restore, fail when a path it names
already holds anything, and when it cannot read one. That is the next step if a job breaks this
rule again; until then the rule is this note and the line above each restore.

The envoy fill had the second instance: ci-caches.yaml's envoy job filled go-envoy and
go-envoy-test in one job, so the go-envoy-test restore unpacked over the go-envoy restore and
build, and a step before it made the module cache writable (`chmod -R u+w ~/go/pkg/mod`) so tar
could replace those files (no such line in job 138205905583, run 45323050174). go-envoy-test now
fills in a job of its own, envoy-test, which restores first and then builds the listener and
natsd as the envoy job does and the test binaries, so its entry still holds go-envoy's objects,
built on its own entry, and the chmod step is gone. A run-time check would pass both jobs.

## Why the CI results workflows are a pair, and why their jobs hold no private input

.github/workflows/ci-results.yaml runs the program checks of .dispatch/spec that name one of its
jobs, and each job uploads its report as one artifact of the run, named
spec-report--<job id>--${{ github.run_attempt }} and kept 7 days. GitHub lists a run's artifacts
for the run, not for an attempt, so naming the artifact for the attempt keeps a rerun that uploads
nothing from leaving an earlier attempt's report to be read for it. Dispatch reads the run and the
attempt's artifact by that name with its own GitHub App and writes each result itself: when the
run completes, and, for a run the event missed, in its reconcile pass within those 7 days. It
takes a run only of main's copy of the workflow: a push run of
.github/workflows/ci-results-push.yaml whose referenced workflows name ci-results.yaml at
refs/heads/main, or a scheduled run of ci-results.yaml on refs/heads/main. A branch's own copy is
a file anyone who can push the branch can edit, so a run of it gives no result. That is why a push
has a caller of its own: its one job calls
cybermonklabs/legion/.github/workflows/ci-results.yaml@main, so the steps that run the tests and
upload the report are main's, run on the pushed commit. A local path would run the branch's own
copy, and a call pinned to a commit SHA would name that SHA and not main. A pusher can still edit
the caller on the branch, so Dispatch reads the caller at the run's commit and takes the run only
where its one job has the permission `contents: read`, the call and at most
`with: {depth: ci | deep}`, with no `secrets:`, `name:`, `if:` or other key. Rule 19 (p) of
`.github/scripts/check-workflow-files.sh` (via `.github/scripts/ci_workflow_rules.py`) holds main's
own caller to that shape with no `with:`, so main's caller runs at the depth ci, and a branch's
caller can ask for the depth deep. ci-results.yaml has no push trigger of its own, since a push
run of it would run the branch's copy, and its schedule runs main's newest commit once a day.

ci-results.yaml's job formal-models runs the checks of model properties: the model each program
check that names it gives as the first word of its selector, run with the models command
(tools/models/cmd/models) and --enforce-limit at the run's depth, ci on a push and deep on the
daily schedule, so the schedule runs it at deep. It runs on ubuntu-24.04-arm, the runner
ci-caches.yaml fills the elan home for and the runner of ci.yaml's arm64 test legs, which run each
model's leg at depth ci as a Bazel target, and where each model's limit was measured. Its select
step asks the models command for the legs of those models before step checks, since rule 19 (j)
puts no step between checks, tests and upload, and the job installs what a leg needs from that
answer: the elan home for a Lean model, restored and then installed by .github/actions/install-elan,
and Java, which the models command installs with Apalache when MODELS_JAVA is 1. It refuses a model
that needs Postgres or Bun, naming it: the job holds no Postgres service, and
.github/actions/setup-bun saves Bun to the Actions cache on a run of main, while rule 19 (c) admits
one save in the file, the fuzz corpus. It refuses too a check that names it with a runner other
than models, naming the check and its runner, since such a check gives it no model to run. The job
restores the newest Go fuzz corpus of the family models-fuzz-corpus- at both depths, where a model
fuzzes, and saves it once, at the depth deep, after the report is uploaded: the schedule's save is
main's, and a branch's deep call saves to that branch's cache scope, which no run of main reads. No
job deletes an entry: each goes after 7 days unread, by GitHub's eviction. Each attempt of a deep
run saves at most one entry: the deep probe's run saved one entry of 53,399 bytes.
Its timeout is one number per depth, twice the time the job took on a probe run of the workflow's
own copy, rounded up to the next 10 minutes and at most 360 minutes, GitHub's cap: 70 minutes
at deep (32 min 21 s) and 10 at ci (4 min 5 s), the
runs named in the comment above it. The last line of its step summary names the minutes and
seconds the job had run, its timeout and the depth, so each run shows how near its limit it came.

No job of the pair holds a private input: with Dispatch reading the run, the private input stays on
Dispatch's side, where no branch's code reaches, and the jobs need no secret, no ID token, no
tailnet and no broker.
A push run runs the pushed branch's workflow files and code, and the log of a run of this public
repository is public, so each stored secret lives in an Environment that admits main alone, which a
push run of a branch cannot read.
Rule 19 (q) refuses in either file a read of the secrets context, a grant of id-token: write, and a
step of the Tailscale action or of the results action.

What stays the same: a branch's test code still runs in the job that writes the report, and can
still print a false verdict, as it could when the job wrote its results through the broker. The
commit, the job and the check of each result are read from GitHub's record of the run and from
the files at its commit, never from the job.

## Changelog base

`targets`' step "Warn about added changelog fragments" runs on a pull request and warns its author;
it never gates a merge (`continue-on-error`). It checks only the fragments added since the run's
base, base.txt ([the base](#the-commit-a-change-is-measured-against)), which on a pull request is
the first parent of the merge commit the run checked out. Use `--custom Issue=pr<number>` for the
filename's issue part and the `Issue` field. The checker finds deployment project prefixes in the
repository's `legion/<KEY>-<number>` branches. In other fields and the body, it warns only for keys
with one of those prefixes, apart from `LEGION` and the placeholder `ACME`. The step log lists every
finding, including findings past GitHub's annotation limit.
