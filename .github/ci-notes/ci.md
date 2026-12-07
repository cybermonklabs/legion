# Notes for the CI router

The derivations and the history of the CI router, `.github/workflows/ci.yaml`, and of how its
`changes` job plans the required targets for each run into the jobs that the configurations of `.github/ci/configurations.json` name in their `job` field. Each `# why:` line of ci.yaml names the notes
section (in this file, or in another note of .github/ci-notes/) that holds the derivation or the
record its step, its job or its key rests on. In ci.yaml a
comment block of at most two lines stays where it is, beside the step or key it is about, until
ci.yaml stands at the byte limit `.github/scripts/check-workflow-files.sh#LIMIT`: then a
derivation of two lines moves here too, or to the note of the one job or unit it explains, as that check's refusal says, and its place keeps a
`# why:` line. A value's own arithmetic stays, and so does a comment inside a `run:` body, which
is shell and stays with its command.
In the text moved here, "this file" and "this workflow" refer to `.github/workflows/ci.yaml`,
where every one of these comments first stood.

## What the changes job does: the image copy and the shard plan

The shard plan's JSON envelope (.github/ci-notes/ci-job-changes.md#what-the-changes-job-does-the-image-copy-and-the-shard-plan) includes versioned `dispatch_admission` metadata for release readers.
It records the full configured compatibility suite from the existing `dispatch-two-builds/` source metadata, including labels held back from a pull request.
It does not add a target to the run or select work from changed paths.

The planner queries Bazel's source-file dependency closure and `buildfiles()` for those labels.
The root module definition and lock join that query because they define the closure's external repositories, rather than appearing as `deps()` edges.
The resulting repository paths are the input reach for a release reader's unchanged-input rule, not a maintained path list.

These plans always record the effective `two_builds_previous`, either the dispatch override or the checkout's previous-build pin.
The existing plan artifact transports all this metadata without a new job, step or artifact.
The strict plan readers in `bazel-shards` and `bazel-replay` accept it.
Older plans remain readable.

A plan records which tests need proof, not a passing verdict.
A release reader must match each required configuration and label to the plan's actual groups and their label files.
It then reads those invocations' native BEP and manifests from `bazel-results-<job>-<attempt>`.
The manifest binds the run, head, attempt, job and invocation.
The native command options bind the configured flags and tagged filter.

Completed targets, test results and summaries must agree on Bazel's configuration id and show a complete pass.
Bazel's cached `PASSED` results count.
Whole-run success or a requested label alone does not prove that the compatibility suite passed.

## A lane label turns on one slow suite on a pull request

An ordinary `pull_request` run requests all configured targets except the held-back suites below and the worker image's pattern set.
`.github/ci/configurations.json` maps each source job (the part before `/` in a pattern set's `from`) to its existing lane suffix.
The plan leaves that job's pattern sets out before querying unless the event carries its `lane:<suffix>` label.
Shared labels still requested by a fast pattern set remain in the plan, once per configuration.
So `browser-embedder` keeps `e2e_embedder` and the `dispatch-browser-pr` step target from the fast `dispatch-browser-pr/embedder` set on every pull request, and adds the full lane's step target where `lane:dispatch_browser` or a full run requests it.

Each held-back source job's lane suffix is the `held_back` field of its pattern sets in `.github/ci/configurations.json`, and its lane label is `lane:` followed by that suffix.

A lane adds exactly its suite's held-back labels, not the other suites.
Labels are read without regard to case from the run's event, at the next push or reopen; adding a label alone starts no run.
An unknown label, `full-ci` included, enables nothing.
The target planner uses neither changed paths nor prior workflow verdicts.
Merge groups, `workflow_dispatch` runs (including the full scratch cache drills) and main's scheduled audit request all configured targets; a formal-models-deep dispatch requests none (#a-dispatch-can-run-the-formal-models-at-deep-depth).
A pull request's matrices have the same entries as every other run's: six x86-64 shards, five arm64 shards, four browser entries and one lint entry.
`dispatch-browser-pr` is no held-back suite, so an ordinary pull request's browser matrix holds the `embedder` entry.

The issue-check request integration belongs at `bazel-shards`' `runPolicy.lanes`, before `plan` filters pattern sets by `held_back`.
This checkout has no head-pinned request consumer or request inputs in `ci.yaml`; it does not invent an unpinned suite input.
The separate request-route change must retain its existing validation of the requested pull request and head, translate only the accepted suite to this map, and keep base/previous-build flags and group commands unchanged.
Removing lane labels or restricting a manual branch run to one requested job is outside this router's current contract.

## A large pull request runs its slow suites once, at the approved head

`large-pr-label.yaml` labels a same-repository pull request with at least 100 changed files or 10,000 changed lines, and removes the label when it shrinks.
The label is size metadata, not a lane: an ordinary push carrying `large-pr` still holds back the sixteen suites.
`large-pr-lanes.yaml` runs only for an approval of a non-draft `large-pr` by an OWNER, MEMBER, COLLABORATOR or installed review App (`user.type == 'Bot'`).
Its `lead` job follows the earliest open or passing approval run at that head, or calls `ci.yaml` when none exists.
The called workflow keeps the `pull_request_review` event, which `bazel-shards` validates against the same trust gate before requesting every configured target but the worker image's (#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).
The approval caller passes only LEGION_CACHE_BUCKET, LEGION_CACHE_REGION and LEGION_CACHE_READER_ROLE explicitly, with `id-token: write`; it inherits no secrets and passes no writer role.
No ordinary review, untrusted approval or manual approval flag enables that policy.
The independent job named `ci-ok` holds the queue from run creation and concludes as `approval / ci-ok`, or as the earlier run it follows; `.github/scripts/large-pr-lanes.sh` retains the head-specific lead/hold protocol.
The two extra runner jobs, `lead` and the hold, keep an approval run within the 24-job bound.

## The shard, browser and lint jobs run the plan's entries

Each of the three jobs is a matrix over its entries of the plan: at most 6 x86-64 and 5 arm64 shard entries, a browser job for each configuration of `.github/ci/configurations.json` whose `job` is `browser` and the lint job.
An entry's runner is the plan's `runs_on`: ubuntu-24.04 for x86-64, ubuntu-24.04-arm for arm64.
Each job checks out, runs `.github/actions/setup-bazel`, downloads the plan, fetches the git objects its entry's groups read, and runs `bazel run //tools/bazelci/cmd/bazel-shards -- run` for its entry.
The checkout is one commit deep, so the step "Fetch the git history this entry's configurations read, and read the worker image's stamp" reads the entry's groups off the plan and fetches, with no blob and before Bazel runs, what they read:
- for a group whose flags pass `--test_env=CI_BASE_SHA`, the plan's `ci_base_sha`, one commit deep, where the checkout lacks it (#the-commit-a-change-is-measured-against);
- for one that runs `bazel/go/contract-order-status.sh` as its workspace status command (`x86-64-stamped`), or that holds `x86-64-worker-image`, the checked-out commit's history and main's, which the contract entries' merge order reads (.github/ci-notes/ci-job-daemon-go.md#how-the-merge-order-unit-reads-mains-history).

ci.yaml writes the step once, in the shard job, as the anchor `.github/workflows/ci.yaml#git_history`, and the browser and lint jobs repeat it by its alias.
The flags decide the base's fetch, so a configuration that passes the base gets it in whichever job runs it.
The fetch with no blob makes origin the checkout's promisor remote: git fetches a blob a target reads when it reads it, and a test's own fetch from origin takes no blob either.
`//packages/envoy/internal/dispatch/pmdoc/gen:differential` reads the base with `git archive` and fetches nothing itself: in run 47789266992, whose step fetched for the merge order alone, it failed with `fatal: not a tree object` on the base.
The other base-reading checks fetch the base themselves where the checkout lacks it, as in a run outside CI, and in CI find it fetched.
The move registry's test (`arm64-registry`) also fetches the commits from the base to the checked-out commit itself, with `.github/scripts/edited-migrations-base.sh --require-ancestor`, so a base that is no ancestor of that commit fails that test alone.
An entry that holds `x86-64-worker-image` then reads that commit's contract-order stamp, and its run step passes the stamp as LEGION_CONTRACT_ORDER, which only `//packages/daemon:worker_image` inherits (.github/ci-notes/ci-job-worker-image.md#where-the-image-targets-contract-order-stamp-comes-from).
`run` runs each configuration group of the entry, one after another, as `bazel <startup flags> <test|build> --config=ci <flags> --target_pattern_file=<label file>`, with CI_BASE_SHA in each command's environment, after it writes a dispatched previous build into `packages/envoy/scripts/dispatch-previous-build-commit.txt`; its package doc says the rest.
A group whose command fails leaves the others to run, so one entry reports every target it holds, and the job fails at the end naming each failed group.
Each invocation is collected with `bep.Bundle` before the next group runs, after a failure too.
The job uploads two artifacts, `bazel-results-<job>-<attempt>` and `bazel-cache-<job>-<attempt>`, with hidden files: the results artifact is kept 90 days, and the cache artifact 30 days.
Each contains one invocation-token subdirectory per invocation, with the existing single-invocation layout and UUID pairing.
A collection error fails the job but leaves later configuration groups to run.
In an audit-mode run (the `schedule` event, or a dispatch whose `audit` input is true) every command adds `--config=audit` (#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).

Each job ends with the ci-ok-report step (#ci-oks-classes-are-read-off-each-jobs-if).

Ubuntu 24.04 restricts unprivileged user namespaces through AppArmor, so `.github/actions/setup-bazel` sets `kernel.apparmor_restrict_unprivileged_userns=0` on its disposable GitHub runner.
The `sysctl` command keeps `|| true` because a runner image without that key has no such restriction.
The following `unshare --user --map-root-user --mount --pid --fork --mount-proc true` is the verdict: a failure fails the step.

Shard and browser jobs end within 60 minutes, the reader role's one-hour session.
The plan places the shard labels by their cold seconds so that a run with no cache ends within it, and says where its prediction does not (ci-job-changes.md#the-plan-places-each-shard-label-by-its-cold-seconds).

Each shard configuration states a `--test_timeout`, each of whose values is under the job's 3600 seconds, so Bazel's own deadline ends a hung test, and names it, before the runner cancels the job: with none stated, an eternal test takes Bazel's default of 3600 seconds, the job's own end.
`bazel-shards plan` refuses a shard configuration that states none and one with a value of 3600 or more (`tools/bazelci/configurations/configurations.go#shardJobSeconds`); the browser and lint configurations are not held to it.
arm64-race-3000 gives the API's race tests 3000 seconds, about twice the 1,517.6 s that the longest of them, api_test, took in #6877's run 47738906071, and arm64-race-docs and arm64-memory give 1800, against 555.9 s for docs_test and 356.8 s for dispatch_test in that run (dispatch://INFRA-7803/comment/54d5d73e-10ca-4264-8d73-75b3c85300e5).
The shard configurations that stated none take `--test_timeout=60,300,900,1800`: Bazel's own 60, 300 and 900 seconds for a short, moderate and long test, and 1800 for an eternal one, against 1,017 s for the longest test the cold-seconds file records of them, e2e_full_shard_5 of x86-64-browser-full (dispatch://INFRA-7803/comment/081ac675-0c1a-49e1-aea1-94faf39a33cc).
The issue's replay measures what each entry takes cold and warm (dispatch://INFRA-7803/spec, R10).

## Why every buildx step skips the builder's teardown

`.github/scripts/check-action-pins.sh`, the lint configuration's `//.github/scripts:check_action_pins`, holds every `docker/setup-buildx-action` step of the repository to `cleanup: false` under `with:`; the browser image's, the worker image's and the Envoy release's buildx steps carry it today, and their `# why:` lines point here.
With the default, `cleanup: true`, the action's Post step removes the builder it made (`docker buildx rm`) once every other step of the job has run.
Every job of this repository runs on a GitHub-hosted runner, which GitHub discards when the job ends, so that teardown spends time on a machine GitHub deletes.
With `cleanup: false` the builder goes with the runner.
The worker image's build measured the teardown: [job 145770431233 of run 47550988866](https://github.com/cybermonklabs/legion/actions/runs/47550988866/job/145770431233), a dispatched build on `ubuntu-24.04` with the default, spent 57 s in it, its Post step's `docker buildx rm` running from 18:10:20.68Z to 18:11:18.05Z.
The check holds every buildx step, so a new image build does not bring the teardown back.

The action reads the input with `core.getBooleanInput('cleanup')` ([its source at the pinned commit](https://github.com/docker/setup-buildx-action/blob/f87e5991a6d7451dcb8d9637bfbc97413f497069/src/context.ts)).
The check uses YAML 1.2 boolean literals.
The Actions runner's [YAML reader](https://github.com/actions/runner/blob/59540b3eb0fc69115cf94026fb3e68786b49af02/src/Sdk/DTPipelines/Pipelines/ObjectTemplating/YamlObjectReader.cs) also resolves plain scalars with that schema.
`getBooleanInput` accepts the strings `false`, `False` and `FALSE`, with surrounding whitespace trimmed.
The check accepts those quoted strings and their plain YAML 1.2 boolean forms.
It refuses missing `cleanup`, which takes the action's default `true`, and all other values.
In particular, `no` and `off` must not become accepted false values through PyYAML's YAML 1.1 resolver.

A refusal in a workflow names the job.
A step anchored in one job (`&name`) runs again in each job that aliases it (`*name`), so the check reads it once in each.
`.github/workflows/release-envoy-listener.yaml` runs its one builder step so, in the Envoy image's job and again in the merge-window image's job.

## The services every shard job starts

Only the `x86-64` and `x86-64-pi-legion` configurations name the NATS service, each with the same fixed flag `--test_env=LEGION_TEST_NATS_URL=nats://127.0.0.1:4222`, as `arm64-pg-stat` names the 5433 Postgres.
They hold the targets of the pi-envoy and pi-legion jobs, which set this client URL alone, and no daemon Go target.
The pi-legion targets have a configuration of their own because the two Bun suites conflict on one server.
pi-envoy's `card-delivery-omp.test.ts` calls `deleteRelayCapturingStreams` (`packages/pi-shared/test/omp-harness.ts`), which deletes each stream that captures a relay subject and fails if a second list still finds one.
pi-legion's `controller-start-omp.test.ts` adds such streams on purpose, and one of its cases makes a stream again while that delete runs.
In one configuration, Bazel can run both targets at the same time against the one service, so a pi-legion stream can fail a pi-envoy case.
`bazel-shards run` runs the configurations of one entry one after another, and each entry is a job with services of its own.
So the two targets never use one server at the same time, as under their old jobs, which each had a NATS server of their own.

The browser targets' own values, the Postgres image of the legs that start one among them, are fixed `--test_env` values of their configurations (.github/ci-notes/dispatch-browser.md#the-values-a-browser-target-reads-fixed-in-its-configuration).
Each value is the same string in every run of an architecture, so a variable that `.bazelrc`'s ci configuration or a configuration's bare `--test_env` passes keeps each target's key.

## The router: every check a pull request or the merge queue runs

The router starts each job of `ci.yaml` but formal-models-deep, which a formal-models-deep dispatch alone starts (#a-dispatch-can-run-the-formal-models-at-deep-depth), subject to the plan's membership policy, and no target is selected by what the change touched; each job's note, `.github/ci-notes/ci-job-<job>.md`, gives its jobs started, its runner and what it does.

So a pull request's run gives a runner to at most 22 jobs and a merge group's to at most 23, within the 24 of R9 of dispatch://INFRA-7803/spec, which counts a job that GitHub gave a runner; `formal-models-deep` runs in neither.
Run 47789266992, a pull request's run with one browser entry, gave a runner to 19.

Main's ruleset requires ci-ok and pr-title, and private-names once an administrator adds it after
.github/workflows/private-names.yaml reports it; this file posts private-names on a merge group
alone, and runs that job on the daily run under the name `private-names (schedule)`
(.github/ci-notes/ci-job-private-names.md#the-private-names-job-on-a-merge-group). ci-ok is the `ci-ok` job
at the end of this file, which needs every job of it but itself and those CI_OK_EXEMPT names,
and fails when .github/scripts/ci-ok.sh's verdict over their results is failure, so the
verdict rides on that job's own check run — a job's check run is in its run's own check suite,
where a check run posted with POST /repos/.../check-runs joins the Actions App's first suite
at that commit, which is another workflow's as often as not (.github/scripts/post-check-run.sh's
header holds the measurement). Every job but `changes` and those CI_OK_EXEMPT names still
ends with the ci-ok-report step (.github/actions/ci-ok-report), which posts a failing ci-ok
at once when that job's own result decides a merge-group run of the queue's front group, so
the queue drops a doomed group at the first failure rather than at the end of the run; a group
behind the front posts nothing early, since the queue cannot drop it before the groups in front
of it end (.github/scripts/ci-ok-report.sh's header says what that costs), and the ci-ok job
holds a failing verdict of such a group until the group is the front
(.github/scripts/ci-ok-hold.sh), so the queue builds nothing on a failed entry; on every other
run the ci-ok job's last step then
sets every ci-ok check run on the head that is not its own to its own conclusion, so one
verdict stands at the end of every attempt.

The docs site's build on a push to main, and its GitHub Pages deploy, are docs-pages.yaml's, a
workflow of its own with no `on.push.paths` filter so the site builds on each push to main.

What a workflow file of this repository holds, and where its longer shell bodies and prose go
instead, is the rule .github/ci-notes/README.md writes down.

A new test or check joins the run as a Bazel target in the `BUILD.bazel` beside its code that a pattern of a configuration of `.github/ci/configurations.json` matches, and no workflow changes for it.
A target that needs flags no configuration has gets a configuration of its own: its architecture, its job, its command, its flags and its patterns.
A flag is a fixed string, the same in every run, so a target has one key in each kind of run; `bazel-shards plan` refuses a flag that takes its value from the workflow (`${{ ... }}`).
`bazel/test-inventory.sh` holds every test file to a Bazel test target.
check-workflow-files.sh (rules 12 to 19 in `.github/scripts/ci_workflow_rules.py`) refuses a job whose `if:` tests an output of `changes`, and holds the report step to every job, the ci-ok job's `needs:` to every job of the file but the exempt ones, and the re-run term to every job but `ci-ok` and `pr-title`: each of those two is named for a check main's ruleset requires, where a skip is a passing required check, so each refuses such an attempt in a step of its own instead.

Caches: no step of this workflow saves an Actions cache entry.
Its jobs restore only `setup-bazel`'s families: `bazel-repository` (the repository and repository contents caches), `go-modules` and `bun-cache`, which `.github/workflows/ci-caches.yaml` fills on a push to main (.github/ci-notes/ci-caches.md#the-bazel-caches), and main's newest `go-notices` entry, which that workflow's `notices` job fills: the lint job restores it on every run, with no end condition, and every other job only while main holds no `go-modules` entry, in its place (.github/ci-notes/ci-caches.md#mains-go-notices-entry-in-lint-and-in-place-of-a-go-modules-entry).
The other Go families that ci-caches.yaml fills, go-envoy and go-envoy-test, serve the release and results workflows and the nightly's re-record job, which restore them, and no job of this workflow.
A build or test result comes from the remote cache (#the-remote-cache-each-bazel-job-reads).

Runners: a job of this workflow runs on ubuntu-24.04-arm unless it needs an x86_64 machine, and runs on ubuntu-24.04 then. The two pools queue apart, and both
queue. On 2026-11-16 a job of this repository waited 456 s for an ubuntu-24.04 runner at the
median and 678 s at the 90th percentile, and the jobs every run waits on twice (`changes` at
the start, and `ci-ok` after the last job ends) paid that x86_64 wait both times. On the run
that first moved jobs here (run 44069656523, 2026-11-17), the 24 arm64 jobs waited 217 s at the
median and 542 s at most, the 19 x86_64 ones 890 s and 1428 s: an arm64 job that starts with
twenty others still waits for its turn, but the gating jobs started in 7 to 23 s (`lint` 7 s,
`ci-ok` 14 s, `changes` 17 s, `pr-title` 23 s).
A configuration's architecture is the runner of the job it was made from, each kept on ubuntu-24.04 for a reason of its machine: a tool with no arm64 row in .github/ci-tools.yaml, the pinned Oh My Pi build, whose release ships linux-x64 alone, a browser, an image of this repository built for linux/amd64, or the release's own listener archives, which only an x86_64 runner builds with Go's default cgo.

## Why the router runs on these events and no others

No `paths:`: every change starts this workflow, and run policy alone holds back the sixteen slow suites on ordinary pull requests and leaves the worker image's targets out of every pull request's plan. No `branches:`
on pull_request: a pull request on any base is tested. No `edited`: a title or body edit starts
no run (pr-title.yaml checks those). No `ready_for_review`: a draft's run already runs every job
at its head, and marking the draft ready changes no input of that run. No
`closed`: tests-closed.yaml cancels a closed pull request's run
(.github/ci-notes/ci.md#what-a-newer-push-cancels-and-what-is-never-cancelled).
merge_group runs the router on the merge queue's commit of each queued group, the entries ahead
of it included, and ci-ok reports there, so the required checks pass on the merged tree before
anything lands; a target whose inputs a pull request's run already passed is served from the
remote cache there. No `push`: the queue tests every change on the tree it lands as, so a run on
a push to main would only test that tree again, and .github/workflows/ci-caches.yaml fills the
caches on that push instead.
workflow_dispatch is the bypass check's (.github/workflows/main-bypass-check.yaml): it starts a
run at main's tip when a commit reached main without a passing merge-group ci-ok, naming in
`migration-base` the commit main pointed at before the push.
A dispatch of any other ref runs every job on that ref's own tree, and it reports under names of its own
(.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own).
No one starts such a run on a branch by hand for a result that a pull request's run or the merge queue gives.
The few results that only such a run gives, and who decides on each, are in a section of their own
(.github/ci-notes/ci.md#no-one-starts-a-run-of-a-branch-by-hand-for-a-result-its-pull-request-or-the-merge-queue-gives).
release-envoy-listener.yaml's release_publish dispatches it at each legion-envoy-v* tag it pushes,
naming the release before that one as the two-build tests' previous build
(.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build).
`schedule` starts one run a day at main's tip in the daily audit mode
(.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), and a
dispatch whose `audit` input is true runs in that mode too.
`large-pr-lanes.yaml` calls this file at a trusted approval of a large pull request, preserving its `pull_request_review` event and requesting every configured target but the worker image's (#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).
Its three inputs, `migration-base`, `two-builds-previous` and `audit`, remain dispatch inputs.

## The daily run: every job a merge group can run, at main's tip

The `schedule` trigger starts this workflow once a day. GitHub starts a scheduled run on the
latest commit of the default branch, main, with main's copy of this file: a schedule starts from
the default branch alone (GitHub's "Events that trigger workflows", `schedule`), so a change to
the trigger, or to what a scheduled run selects, takes effect once it is on main, and no pull
request's run shows it. The trigger is this file's: the deployment reads the scheduled runs by workflow file and event.

What it runs, and why. The scheduled run runs every job with `--config=ci --config=audit`:
In the audit configuration, which `.bazelrc` defines, `build:audit --noremote_accept_cached` and `test:audit --nocache_test_results` make
every action run again and read no result from a cache, so a test whose cached pass rests on an
input its key does not hold runs again within a day of the change that broke it. A dispatch whose
`audit` input is true runs the same mode on its ref.
After their invocations, every entry of the plan runs `bazel-cache daily` against its results root, including after a failed group or collection.
This comparison does not depend on whether setup-bazel enabled the remote reader.
Of the job's own steps, the daily step alone holds the bucket and region secrets and setup-bazel's three credential outputs in its `env:`, as setup-bazel's reader start holds the same values in its own, and the reader role reaches no daily step (#the-remote-cache-each-bazel-job-reads).
ci.yaml writes that step once, in the shard job, as the anchor `.github/workflows/ci.yaml#daily_comparison`, and the browser and lint jobs repeat it by its alias.
An unavailable cache must fail the audit: the daily command's existing required-identifier, credential and bucket-read failures remain failures, not skipped comparisons.
What it does not run: cancel-started, which cancels the runs of the groups the queue replaced,
while a scheduled run replaces none.

Its hour, 16:37 UTC, and the reading it rests on: 2,564 merge-group runs of ci.yaml were created in
one week before this trigger was added (`gh api
repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=merge_group&created=…`, one query
per half day, since the API returns at most 1,000 runs for a query). Per UTC hour of creation:
00 126, 01 76, 02 86, 03 60, 04 100, 05 124, 06 115, 07 140, 08 161, 09 162, 10 124, 11 136,
12 171, 13 111, 14 83, 15 68, 16 61, 17 102, 18 111, 19 78, 20 98, 21 105, 22 94, 23 72. Hour 03
has one run fewer, but lies between dispatch-browser-nightly.yaml's full lane and e2e.yaml's
nightly; hour 16 is clear of every other schedule of the repository. A dispatched every-job run on
main took 45 min (run 46386407029), 56 min (46239011106) and 117 min (44273912999), so a run
started at 16:37 ends well before any other schedule starts. Minute 37 is off the hour: GitHub's
documentation of `schedule` says "High load times include the start of every hour"
(https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#schedule).

Its group. The workflow's group of a scheduled run is `ci-schedule-<run id>`, and its
cancel-in-progress is false, so no run cancels it and it cancels none
(#what-a-newer-push-cancels-and-what-is-never-cancelled). Keyed on github.sha, a scheduled run
would be the group of the bypass check's dispatch of main at the same commit, and GitHub cancels a
pending run of a group when another is queued in it, whatever cancel-in-progress says (GitHub's
"Control the concurrency of workflows and jobs": "When a new job or workflow run is queued, any
existing pending job or workflow run in the same group is canceled"). It is keyed on the run id,
not the commit, because main can stay at one commit for a day and a re-run of an older scheduled
run keeps that run's id, so no two scheduled runs share a group either. No run of another event
can have such a group: a pull request keys on its number, a merge group and a dispatch of main on
a commit, and a dispatch of any other ref on that ref.

The browser image pin is a separate cause of failure: the daily run can fail after a new
recipe merges and before the reviewed pin update merges. See
[the browser image publication and pin procedure](browser-image-publish.md#why-only-main-publishes-the-browser-image).

A scheduled run uploads each job's build events, execution logs and test logs as
`bazel-results-<job>-<attempt>` and `bazel-cache-<job>-<attempt>` (#the-shard-browser-and-lint-jobs-run-the-plans-entries),
and its shard plan as `shard-plan`, which say what each job ran.

## A dispatch that names a previous build

release-envoy-listener.yaml's release_publish dispatches this workflow at each legion-envoy-v* tag it pushes, with `two-builds-previous` naming the release before that one.
The run is a full run of every job at the tag.

Each job writes the effective pin into its checkout's `packages/envoy/scripts/dispatch-previous-build-commit.txt` before Bazel runs.
The previous build's key follows that pin, and every other target keeps the tag's own key.
A dispatch on any ref may name it; its concurrency group adds the input (#what-a-newer-push-cancels-and-what-is-never-cancelled).

## No one starts a run of a branch by hand for a result its pull request or the merge queue gives

No one starts a run of this workflow on a branch by hand (`gh workflow run ci.yaml --ref <branch>`) for a result that a pull request's run or the merge queue gives.
The runs that each push to a pull request starts, and the merge group's run, are the checks of a change.
A branch with no pull request gets those runs by opening one.

A test of the change needs no dispatch: an ordinary pull request's run requests all configured targets except the sixteen held-back suites and the worker image's pattern set, whatever the change touched (#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).
A pull request's run requests a held-back suite under its `lane:<suffix>` label.
A trusted approval of a large pull request requests every held-back suite once, at the approved head (#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).
Every merge group's run requests all configured targets before the change merges.

A dispatched run of a branch that does not set `formal-models-deep` requests all configured targets, the sixteen held-back suites among them (`tools/bazelci/cmd/bazel-shards/policy.go#readRunPolicy`).
Its matrix jobs take the runners that every pull request and merge group waits for.
No input of a dispatch narrows it to one job or one suite but `formal-models-deep`, which runs the formal models alone (#a-dispatch-can-run-the-formal-models-at-deep-depth).
Its checks count for no required check of a pull request (#why-a-dispatched-run-off-main-reports-under-names-of-its-own).

The rule was first written for pull request #7619, on a reading of 2026-12-06 that this note keeps as history.
In the 24 hours to 2026-12-06 18:00Z, `gh run list --workflow ci.yaml --event workflow_dispatch --created 2026-12-05T18:00:00Z..2026-12-06T18:00:00Z` listed 189 runs on 99 branches, 87 of them on 23 `legion/*` branches, beside 16 runs at 12 release tags and one at main.

A run started by hand is the exception, for a result that no run of a pull request or of a merge group gives:

- A full run of a branch to compare against main's.

- A cache drill: a dispatched run of a `scratch/` branch, whose cache reads and uploads stay under the bucket's `scratch/` prefix (#the-remote-cache-each-bazel-job-reads).

- A run that sets an input only a dispatch takes: `audit`, which runs every action again and reads no result from a cache (#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), or `two-builds-previous`, which names a previous build in place of the pinned release (#a-dispatch-that-names-a-previous-build).

- A run of the formal models at the depth deep: `formal-models-deep`, with `formal-models-models` to name the models, which no other run of this workflow gives (#a-dispatch-can-run-the-formal-models-at-deep-depth). ci-results.yaml's header says its schedule runs its job formal-models at deep, and that formal-models runs the properties of the models its program checks name.

The person who owns the change decides each such run.
In a Legion tree, the issue's architect decides it and names the case on the issue before anyone starts the run.

The bypass check's run at main and release_publish's run at a release's tag are dispatches too, which their workflows start and no one chooses.
Neither is a run of a branch, and neither repeats a result of a pull request or a merge group.
The bypass check starts its run when a commit reached main without a passing merge-group ci-ok (#the-commit-main-pointed-at-before-the-push-the-bypass-check-read).
release_publish's run tests the tag it pushed with the release before it as the two-build tests' previous build, where a run that names no previous build takes the checkout's pin (#a-dispatch-that-names-a-previous-build).

## A dispatch can run the formal models at deep depth

Dispatch `ci.yaml` with `formal-models-deep=true`, on main or on any other branch. Set
`formal-models-models` to space-separated model IDs, or leave it empty for every model; the input
is read only with `formal-models-deep`.
Such a run runs the formal models alone, at the depth deep.
`bazel-shards plan` reads the input off the event's payload (`--event-path`) and plans no target
(`tools/bazelci/cmd/bazel-shards/policy.go#readDispatchPolicy`), so the plan's jobs,
whose `if:` holds `!inputs.formal-models-deep`, skip.
Every other job whose `if:` admits a `workflow_dispatch` still runs.
The job `formal-models-deep`, whose `if:` holds `inputs.formal-models-deep`, runs on such a
dispatch alone, and every other run skips it: it calls .github/workflows/ci-job-formal-models.yaml
with the named models (ci-job-formal-models-deep.md#what-formal-models-runs).
It runs no Bazel, so it reads and writes no Bazel cache entry. Its legs restore the fuzz corpus,
and on main save it (.github/ci-notes/ci-caches.md#the-two-fuzz-corpus-families).
ci-ok judges it: ci-ok-classes.jq reads the input off each job's `if:`
(#ci-oks-classes-are-read-off-each-jobs-if), and on such a dispatch ci-ok holds the jobs of the list
`deep_run` to success and the plan's jobs to a skip; on every other
run it holds the plan's jobs to success and formal-models-deep to a skip.
Such a run reports `ci-ok (dispatch)` on every branch, main included, and sets no other `ci-ok`
check (#why-a-dispatched-run-off-main-reports-under-names-of-its-own).
`tools/bazelci/cmd/bazel-shards/policy_test.go#TestPlanRunPolicy` holds the plan of such a dispatch,
and `.github/scripts/ci-ok.test.sh` its verdict.

ci-results.yaml's scheduled run, at 03:23 UTC on main, runs at deep the models a program check
names ([its job formal-models](#why-the-ci-results-workflows-are-a-pair-and-why-their-jobs-hold-no-private-input));
any other model runs at deep only on such a dispatch.
Each deep router dispatch has its own workflow-level group. At deep depth each leg has a
concurrency group keyed by ref and the matrix entry's `id` (the model, or `<model>/<leg>` for a
leg of a depth's `legs`), with `cancel-in-progress: false`. A newer run can replace a pending run
of the same ref and entry, but never a running one.

## The commit a change is measured against

Every base-reading check reads one CI_BASE_SHA: the migration check, the pmdoc differential,
the move registry, the daemon API contract, ShellCheck, the clone gate, browser recipe admission
and the Dispatch boundary target's choice of check.
The changes job runs `.github/scripts/edited-migrations-base.sh`, resolves its answer to a whole
commit, and gives it to `bazel-shards plan --base`; each job exports that commit from the plan.
The script is the only base policy:
- on a pull request and on a schedule, the checked-out commit's first parent;
- on a merge group, the merge base of HEAD with main, under every queued entry ahead of it;
- on a dispatch with a migration-base input, that commit;
- on a dispatch off main without the input, the merge base with main;
- on a dispatch of main without the input, no base: the script keeps its existing exit 2.

A configuration whose tests read the base passes it with `--test_env=CI_BASE_SHA`, so only those
targets' keys follow the base. No target reads an event file or chooses another base.
The same flag makes the entry's job fetch the base, one commit deep and with no blob, before
Bazel runs (#the-shard-browser-and-lint-jobs-run-the-plans-entries).

The `pull_request` event's own `base.sha` is not that commit. It is the commit the branch was cut
from, older than the merge commit's first parent whenever main has moved since. Measured against
it, a base-reading check would read main's own commits since then as the pull request's.

A merge group's event names the head of the group ahead as base_sha, but that is not the base
these checks use. They compare with main under the whole group: otherwise a passing group could
merge an earlier group's unchecked change under the queue's HEADGREEN rule.
A merge group reuses a base-reading check's pull-request result only where main has not moved
between the runs; otherwise the changed CI_BASE_SHA makes the check run again.

The priority-conflicts and pr-title checks instead read every pull request from main's commit
under the group to its head through `.github/scripts/merge-group-entries.sh`.
That script runs `.github/scripts/edited-migrations-base.sh` with a 180-second bound to find
main's commit under the group, so both checks cover the entries ahead that the queue can merge
with a passing group (.github/ci-notes/ci-job-priority-conflicts.md#why-a-change-that-conflicts-with-a-priority-pull-request-fails,
.github/ci-notes/ci-job-pr-title.md#the-pr-title-job-what-it-checks-and-why-it-posts-nothing).

## The commit main pointed at before the push the bypass check read

The commit main pointed at before the push the bypass check read, which main-bypass-check.yaml passes as `migration-base`.
The changes job passes that input to `.github/scripts/edited-migrations-base.sh`, then gives
the script's answer to `bazel-shards plan --base`. Every base-reading check compares the range
the push merged with this run's tree. A full 40-hexadecimal commit is written into the plan.
Without the input, a dispatch off main takes its merge base with main; a dispatch of main has
no base and the script exits 2, as before.

## What a newer push cancels, and what is never cancelled

A newer push to a pull request cancels its older run, waiting or running. On pull_request the key
is the pull request's number: tests-closed.yaml joins this same group when the pull request
closes, cancelling what still waits or runs, and a merged pull request's closed event carries
github.ref = the base branch, so the number is the only key that names the pull request on every
event. A reopen within about a minute of the close can race tests-closed.yaml's run:
tests-closed.yaml says what happens and what to do. A merge group is a group of its own per
commit (its head) and is never cancelled: the queue waits for its ci-ok. A dispatched run of a
ref other than main keys on that ref (`ci-refs/heads/<branch>`) and cancels the ref's older
dispatched run, waiting or running: the newer dispatch tests the ref's newer state, and the
older run's `ci-ok (dispatch)` is required by nothing
(.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own), so a
cancelled one blocks no merge. A re-run of an older dispatched run of the branch (`gh run rerun`)
joins that same group, so it cancels the branch's newer dispatched run, waiting or running, and
tests the older commit in its place: re-run only the newest dispatch of a branch, or dispatch
again. A dispatch that names two-builds-previous
(#a-dispatch-that-names-a-previous-build) adds that input to the key
(`ci-refs/tags/<tag>-<previous>`; on main, `ci-<commit>-<previous>`),
so release_publish's run at a release's tag, which names the release before it, and a run a
person or another workflow starts at that tag beside another release are two groups, and neither
cancels the other: the deployment repository's move of Dispatch can read a run of either kind.
Two dispatches of one ref that name the same previous build share a group, and the newer cancels
the older. Keyed on the ref alone, the second cancelled the first: on 2026-11-29, run 46273103161
at legion-envoy-v35.60.2, naming legion-envoy-v35.51.1's commit, cancelled that tag's
release_publish run 46271851086, which named legion-envoy-v35.60.1's. A dispatch of main keys on
its commit and is never cancelled: each bypass check's run answers for its own push. That one
comparison is GitHub's
`github.ref != 'refs/heads/main'`, which ignores case, so a dispatch of a branch spelled
refs/heads/Main keys on its commit and is never cancelled either; it errs toward running, and
the names read the ref step's exact shell test, not this. GitHub compares concurrency group
names without regard to case too, so two branches whose names differ only in case share one
group, and a dispatch of one cancels the other's.
A scheduled run is a group of its own, keyed on its run id (`ci-schedule-<run id>`), and is never
cancelled; it cancels nothing either, since no run of another event can have that group
(#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).

## Why the router's permissions block is empty

Every job of this file declares a `permissions:` block of its own, so nothing runs under the workflow-level default.
It stays empty rather than becoming an unreviewed grant to a job added later with no block of its own, as release.yaml's does (.github/ci-notes/release.md#why-the-workflow-level-permissions-block-is-empty-and-the-four-stages-a-release-waits-for).
The token also clones and downloads pinned tools, which this public repository serves without more.
Each job's block holds the scopes its own steps use, and the line of each scope in ci.yaml names what uses it:

- each job whose `permissions:` block grants `id-token: write`, `actions: read` and `checks: write`: `id-token: write`, the OIDC token setup-bazel trades for the remote cache's reader role (#the-remote-cache-each-bazel-job-reads), and the two scopes of the ci-ok-report step each of them ends with.
  `actions: read` reads the run's jobs, which that step names in the check it posts, and `checks: write` posts ci-ok.
  lint's quality-report step posts its own check run with that `checks: write` too (.github/ci-notes/ci-job-lint.md#the-quality-report-in-the-lint-job).

- each job whose `permissions:` block grants `packages: write`: the ghcr.io push its copy makes (.github/ci-notes/ci-job-changes.md#why-the-changes-job-holds-packages-write), and setup-bazel's `id-token: write`.

- each job whose `permissions:` block grants `pull-requests: read`, `actions: read` and `checks: write`: its read of the priority pull requests, beside the ci-ok-report step's two scopes (.github/ci-notes/ci-job-priority-conflicts.md#what-the-priority-conflicts-jobs-scopes-are-for).

- each job whose `permissions:` block is `actions: read` and `checks: write` alone: `actions: read` and `checks: write` for its hold, verdict and reconcile steps (.github/ci-notes/ci-job-ci-ok.md#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router).

- each job whose `permissions:` block grants `pull-requests: read` and neither of the ci-ok-report step's two scopes: what check-pr-text.sh and find-pr-payload.sh read, and neither of the ci-ok-report step's two scopes, since it posts nothing (.github/ci-notes/ci-job-pr-title.md#what-the-pr-title-jobs-scopes-are-for).

- each job whose `permissions:` block grants `actions: write`: `actions: write`, the cancel.

- each job whose `permissions:` block is `contents: read` alone: `contents: read` alone.

docs-pages.yaml publishes the site to GitHub Pages.

## ci-ok's classes are read off each job's if

ci-ok holds every job CI_OK_EXEMPT does not name to success, and no list beside the jobs names
them: ci-ok-classes.jq reads each job's own `if:`, and a job whose `if:` tests no output of
`changes` is in its always-run list. No output of `changes` selects a job: `changes` plans the
run's requested targets into the jobs that the configurations name, and the remote cache, not a selection,
decides which targets run again. So a job whose `if:` tests an output of `changes`, for 'true' or
for not, is in no class, and ci-ok.sh fails its result.
One input of the dispatch is read off the `if:`s too: a formal-models-deep dispatch runs the
formal models alone (#a-dispatch-can-run-the-formal-models-at-deep-depth). A job whose `if:` holds
`!inputs.formal-models-deep` (the jobs of the shard plan, which holds no target there) is in the
always-run list and in `not_deep`, held to a skip on such a dispatch; a job whose `if:` holds
`inputs.formal-models-deep` alone (formal-models-deep) is in `deep_run` and `deep_only`, held to
success on such a dispatch and to a skip on every other run. `deep_run` is the list such a
dispatch holds to success: every job of the always-run list but the not_deep ones, and the
deep_only ones.
The ci-ok job's "Read ci-ok's classes off each job's condition" step reads the lists out of this
file (.github/scripts/ci-ok-classes.sh) and hands its verdict, by the input, the list it holds to
success (ALWAYS_RUN: always_run, or deep_run) and the list it holds to a skip (SKIPPED: deep_only,
or not_deep); ci-ok-report.sh, which runs from a composite action this file hands its job's own
inputs alone, reads the always-run list the same way out of this file at the commit the run
checked out, as a merge group is no dispatch.
No reader works a job's class out a second way: rule 16 of check-workflow-files.sh
(`.github/scripts/ci_workflow_rules.py#check_ci_ok`) refuses each job the program leaves in no
class and refuses an env that still binds `CI_OK_SELECTED_BY`, `CI_OK_PULL_REQUEST_ONLY`,
`CI_OK_MERGE_GROUP_ONLY` or `CI_OK_ALWAYS_RUN`, and `ci-ok-report.test.sh` holds the program to
each shape of `if:`.

## The jobs that run on every change

The jobs that run on every change are the list `always_run` that .github/scripts/ci-ok-classes.sh
writes: each job of this file, but those CI_OK_EXEMPT names, whose `if:` tests no output of
`changes` and does not hold `inputs.formal-models-deep` alone
(#ci-oks-classes-are-read-off-each-jobs-if). ci-ok passes only when each of them succeeded — a
skipped, cancelled or absent one fails the verdict, since nothing else says the job ran, and a
matrix job's result is the worst of its entries' — and formal-models-deep skipped. On a
formal-models-deep dispatch it holds the jobs of the list `deep_run` to success and those of the
list `not_deep` to a skip. ci-ok.sh reads these lists rather than knowing the jobs' names.

## The jobs outside ci-ok's accounting

The jobs outside ci-ok's accounting, each for a reason of its own, which its note gives:

- [cancel-started](ci-job-cancel-started.md#the-jobs-outside-ci-oks-accounting)

- [changelog-fragments](ci-job-changelog-fragments.md#the-jobs-outside-ci-oks-accounting)

- [ci-ok](ci-job-ci-ok.md#the-jobs-outside-ci-oks-accounting)

- [pr-title](ci-job-pr-title.md#the-jobs-outside-ci-oks-accounting)

- [private-names](ci-job-private-names.md#the-jobs-outside-ci-oks-accounting)

check-workflow-files.sh rule 16 asks none of the ci-ok rules of a job named in CI_OK_EXEMPT, and refuses
one that carries the ci-ok-report step: ci-ok.sh fails a result for a job in none of its
classes. The list is a JSON array written over lines rather than one long one, and it is the one
list of ci-ok's this file keeps: a job outside the accounting is a decision, which no `if:` says.

## Why a job runs on arm64 when nothing it runs depends on the architecture

A job of this workflow whose block cites this section runs on arm64, because nothing it runs
depends on the architecture: it runs JavaScript actions and shell scripts over the image's own gh,
jq, yq, git and coreutils, and its own note names anything else it runs. At busy hours the x64 pool
queues a job for about 15 minutes where the arm64 pool starts one in seconds (INFRA-4222).

## The quality report in the lint job

The quality report reads the guide checker and its tests through
`scripts/tsconfig.guide-layout.json`.
The guide layout step in `tooling-checks` still runs the tests with Bun.

## Why every Biome step prints every warning and error

Every step that runs Biome over a tree links here, and each but lint's whole-tree check carries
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

## Why Biome is pinned

Every package.json that names `@biomejs/biome` names it as `2.5.15` exactly, so bun.lock holds one
Biome and no install moves it. These facts set the pin, and a move of it reads each again.

- 2.4.x has a race in the workspace's file sources (biomejs/biome#10268, fixed by #10774 in
  2.5.2). `insert_source` takes a file source's index from `boxcar::Vec::iter().position()`, which
  skips slots other threads are still writing and so counts a wrong index; the lookup that follows
  finds nothing. A scan that indexes the three biome.json files at once then fails with "The file
  …/biome.json does not exist in the workspace" and "the configuration resulted in errors": 1 of
  3,841 Biome steps in 1,000 CI runs (tooling-checks, run 45831764910), and 33 of 1,339,721 runs of
  that step's command on a tree of only the configs at 2.4.11, against 0 of 1,339,711 at 2.5.15.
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
  (.github/ci-notes/ci-job-lint.md#why-every-biome-step-prints-every-warning-and-error).

A change of the pin runs `biome migrate --write` and `biome format --write .` over the tree, and
names the open pull requests whose own lines the new formatter rewrites.

## The tool fallback proof: what it drives, what it only reasons about, and how to read it when it is red

The live proof of the second source every tool install of this repository has: it faults the hosts the first sources are on, installs every tool through the source .github/ci-tools.yaml names for it, and then serves eighteen corrupted payloads and reads the refusal of every one of them.
It is two targets, `//.github/ci/jobs:tool_fallback_test` in an x86-64 shard and `:tool_fallback_arm_test` in an arm64 one, each a harness that runs the steps of the jobs it replaced (tool-fallback, and tool-fallback-arm with tool-fallback-arm-bazel) as a runner runs a job's steps, each install action whole (`.github/ci/jobs/steps.sh` and the Go command in `tools/cmd/ci-composite`).
.github/ci-notes/ci-job-tool-fallback.md holds the derivation of each step and case, and says in its first lines where a run of the targets departs from the jobs' steps.

It is permanent rather than a scaffold.
A second source nothing exercises rots — a copy nothing fills, a seam a refactor dropped, a digest nobody reads — and the hour of 504s this work answers is the hour nobody wants to learn that in (dispatch://INFRA-1873).
This repository's own principle is that testing means booting and running it, so what says the fallback works on the day the assets are down is a proof that takes them down and installs anyway.

Once the fault is up, no step of the proof needs a GitHub release host to answer.
Every install that must succeed reads a source the fault does not hold — the ghcr copy, npm, PyPI or get.pulumi.com — or, for the Pulumi CLI, whose primary is get.pulumi.com and whose second source is the release asset, the origin serving that release's own staged bytes; the bytes the corrupted cases serve were staged before the fault; and the one case about a binary a third party installed seeds mise's install directory from that staged payload rather than downloading one inside the fault.
The remote cache keeps the result green on every other day: each target holds .bun-version, the manifest, the helper beside it, the Bazel-built ci-composite binary and the actions it installs with (the x86-64 one every file under .github/actions), and not the worker image's Dockerfile, so a change that reaches none of them is served the result a run already passed, and only a change to what the proof reads runs it again.
Both fetch from the network on purpose: they are members of R13's exception class (bazel/fetch/targets.json), and the cache serves their results whole.
.github/scripts/ci-tools-proof.sh is the rig both harnesses drive, and .github/scripts/ci-tools-proof.test.sh holds its ladder-report verb to logs of its own.
The copies this proof reads are filled by the changes job (.github/ci-notes/ci-job-changes.md#what-the-changes-job-copies-and-why-the-order-is-the-point), which every shard needs, so the copy of a new row lands before either target reads it.

THE JOB TOKEN MISE READS GITHUB'S API WITH.
Five of the six install-jj installs of the two targets give the job token to mise, for its GitHub reads, in their second step, as a runner does: three of the four in the x86-64 harness, and both in the arm64 one.
The sixth, base-jj, the install with nowhere to go, fails in its first step, so its second step never reads `github.token`.
Only two of the five reach GitHub with the token, the x86-64 harness's case 5 and the arm64 harness's first install-jj, which both run before the fault.
The fault refuses the GitHub reads of the other three.
ci-composite reads `github.token` from the file that CI_COMPOSITE_GITHUB_TOKEN_FILE names each time it evaluates the expression, and both targets take one env, `.github/ci/jobs/BUILD.bazel#_TOOL_FALLBACK_ENV`, which names one constant path, /var/tmp/legion-ci/github-token.
So a test's key holds the path and never the token, which is in no argument, environment value, data file or runfile of the test.
The shard job writes the token there in a step of its own, before Bazel runs the entry's tests (setup-bazel has already built its helpers with Bazel by then), and no Bazel command's environment holds it.
GitHub discards the job's runner, and the file with it, at the job's end.
The path is under /var/tmp because a linux-sandbox gives each test an empty /tmp of its own and keeps the rest of the host's files readable; the targets keep their sandbox.
Off CI the file is absent, and mise reads GitHub's API with no token, as it did before.
Under `GITHUB_ACTIONS=true` a token that is not there (no file named, or the file absent, empty or only whitespace) fails the install, so no CI run reads the API without the token in silence.
A file that cannot be read fails the install everywhere, and each failure names the path and never the content.
`tools/cmd/ci-composite/main_test.go#TestCompositeGitHubTokenFileBoundary` holds each case against a local API that reports what the step authenticated with.

WHAT THIS PROOF DRIVES, AND WHAT IT ONLY REASONS ABOUT.
Everything a case is read on is driven here: the fault, the origin that stands in for all four sources, the corrupted payloads, and the removals each case makes before it.
One thing is not: oven-sh/setup-bun, the Node action .github/actions/setup-bun's second step pins, which no Bazel test runs.
The harness runs a stand-in of it in its place, `tools/cmd/ci-composite/setupbun.go#setupBunRelease`, which keeps a Bun of the pinned version already at ~/.bun/bin/bun, as that action does, and otherwise downloads the release asset that action downloads, and which reads no Actions cache at all, so every case is a reading of an install and none of a cache.
So what this proof does not drive is that action's own download code; what it drives is the release asset's bytes, setup-bun's second source, and the digest check after either, which are this repository's.

READING THIS PROOF WHEN IT IS RED.
The target's test.log is the job's log as the jobs' were: each step opens a `::group::` naming its command, each step of an install action prints `composite-action: <action>: <step>`, and a step that fails ends the run with `::error::step: <command> exited <status>, so the job fails here`.
The rig's own refusals are `::error::ci-tools-proof:` lines, and the helper's are `::error::ci-tools:` lines, which name the row and the source that served the bytes.

## The browser suite's targets in this router

Every browser row of the Dispatch suite runs in a Bazel target of `packages/dispatch/BUILD.bazel`; full runs request them all, while ordinary pull requests hold back the full suite unless `lane:dispatch_browser` enables it, and keep `e2e_embedder` through the fast `dispatch-browser-pr/embedder` set.
The x86-64 shard entries hold the full lane's six shard legs (configuration `x86-64-browser-full`), and the `browser` job has one entry for each configuration of `.github/ci/configurations.json` whose `job` is `browser`, each named `browser-<leg>`, and holds the other legs.
No step of those jobs builds, places or starts anything for a leg: each target holds the Go binaries and the dashboard it serves, places them in the checkout, starts its stacks' Postgres and a shard leg's file store from pinned images, and writes its reports under its test outputs, which the job's kept test logs carry (.github/ci-notes/dispatch-browser.md#what-a-browser-target-runs).
The `browser-report` job merges what the targets that ran wrote (.github/ci-notes/ci-job-browser-report.md#the-browser-report-job).

There is one lane in a run: the full lane, which holds every row the pull-request lane and the reference rows held.
Those two lanes have no targets (the plan of dispatch://INFRA-7803, departure 6).
A requested browser target keeps the same configuration and cache key on a pull request and a merge group.
`.github/workflows/dispatch-browser.yaml` is no longer called from here: `dispatch-browser-nightly.yaml` calls it to run the same targets with the same configurations' flags at night, with no cache (.github/ci-notes/dispatch-browser.md#the-nightly-full-lane).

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

- The root go.work, for every build in the workspace: CI's Go jobs, the issue pods' checks, the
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

## What envoy-go-race-impossible runs in its plain run

The API's
mention sender claim model is out of the race build too, and runs in a job of its own,
`envoy-go-claim-model`; the API's source guards, and `one_expression_guard_test.go` beside them,
carry that tag (.github/ci-notes/ci-job-envoy-go.md#what-envoy-go-race-impossible-runs-in-its-plain-run-1) as well and run in `text-checks`. `.github/scripts/go_name_lists.py` (rule 3)
checks that every `//go:build !race` test and every `raceEnabled` test of a package in a race unit
is covered by a plain unit, so a test added to either and missing from a plain target fails CI
naming it.

## The envoy-infra module, its workspace and its live tests

The envoy-infra Pulumi plugin's module (packages/envoy/infra). The root go.work binds it with
packages/daemon, packages/envoy and tools, so every go command of its targets runs
at the one resolution of the repository, as Bazel does
(.github/ci-notes/ci.md#the-gorillawebsocket-hold).

## The checks whose subject is text: each module's internal/textcheck package, the Dispatch

Each pattern set whose patterns subtract the [text-checks targets](ci-job-text-checks.md#the-checks-whose-subject-is-text-each-modules-internaltextcheck-package-the-dispatch)
excludes them from its unit (`.github/scripts/go_name_lists.py` holds the split targets in step).

## The race lane: what it runs, why it is three jobs, and what is not in it

The race lane: delivery (its intake handler reads the routing settings the poll loop
publishes, from NATS's delivery goroutine), the Dispatch store (the pool's one-connection
guard, and the hold mark of its own each concurrent read takes), the bus (two connects on one
SOCKS5 dialer record each dial's error in one record and read it back,
TestConnectsSharingADialerRecordItsLastError), the listener, where the role claim watcher, the
session and interest watchers and the request handlers meet, with the role claim view, its
lock and its epoch in the registry store and the watchers' completeness and rescans in kvwatch
(INFRA-141), the session cache, whose reads take its shared lock beside watcher writes and the
expiry timer's callback as kvwatch's resume point is read while a replaced watcher still
applies, natscred, whose service keeper probes with the connection's options while
internal/bus may be setting its handlers (natscred/probe_race_test.go, which only the race
build compiles, so this lane is its one run), the NATS auth service
(internal/cipher/natscallout), which starts a goroutine per request from nats.go's delivery
callback, counts those waiting for a decision slot and waits them out at Close, the sign-in
code flow (internal/oidc), whose sign-ins and refreshes use one shared x/oauth2 config at the
same time (TestCodeFlowGrantsUseTheDiscoveredConfigWithoutARace checks that use for a data
race), the Dispatch API and the document service - all under the race detector. A read
that walks a live document without its lock races the room's peers, which no ordinary run
shows: envoy-go's unit-test step runs without -race (LEGION-499). The lane sits beside
envoy-go because -race runs these packages several times slower, and each job carries a
package deadline of its own, since go test's ten-minute default is a whole package's.
`envoy-go` runs none of these packages plain except the NATS auth service,
whose skips its unit legs count, and the test NATS servers: its `envoy-go/legs` unit subtracts
every other package of the race lane, and `envoy-go-race-impossible` / `envoy-go-alone` run the
handful of `//go:build !race` and `raceEnabled` targets that the race detector makes impossible or
shrinks, held complete by `.github/scripts/go_name_lists.py` (rule 3).
The lane is three jobs: envoy-go-race (delivery, the Dispatch store, the bus, the listener,
the registry store, the session cache, kvwatch, natscred, the NATS auth service, the sign-in
code flow and the test NATS servers), envoy-go-race-api and envoy-go-race-docs, whose notes,
.github/ci-notes/ci-job-envoy-go-race-docs.md#why-the-document-service-runs-alone-under-the-race-detector,
say why the document service runs alone.

pmdoc is not in this lane: its tests run plain only, in envoy-go's unit-test step
(INFRA-1408). It sat here because LEGION-571's flakes - pmdoc's own under -race and load, not
a race in production code - cost three review rounds when nothing ran the package under -race
before a PR claimed it. Its product code is still race-instrumented wherever a race job
compiles it, since envoy-go-race-docs imports pmdoc; what went is the second, race-built run
of pmdoc's own tests.

No job of this lane installs Bun: the API's TestAReadingIsAChildNodeOfTheDecisionItReads runs this
tree's dispatch command under the pinned Bun, which `api_test` holds as a tool
(bazel/tools/defs.bzl), with @bun_deps' install in the checkout. pmdoc's
Go tests read committed fixtures without Bun; the fixture check and the differential that uses the
browser editor run in envoy-go-build. The delivery, bus, natscred and auth service tests run NATS
in the test process (internal/testnats), so no job here needs a container runtime of its own.

## Why the document service runs alone under the race detector

What the [document service's race
build](ci-job-envoy-go-race-docs.md#why-the-document-service-runs-alone-under-the-race-detector) cannot run or runs shrunk runs plain, under the cleanup detector too: the room-memory bounds,
the upload past the decode cap, the settlement that stamps more blocks than ygo's default queue
and the full-size render-reuse storms in envoy-go-race-impossible's step "Test what the race build
cannot run at all or at full size", and the xid window tests, whose gap bound only a plain build
judges, in envoy-go-alone's step "Test the xid window rows, the API's issue-list
bound and the auth service's storm, alone", on a runner nothing else loads.

## The two-build tests (packages/envoy/cmd/dispatch/twobuild_*_test.go): each row starts

Each of the two pin files, packages/envoy/scripts/dispatch-previous-build-commit.txt and packages/envoy/scripts/dispatch-first-rollout-commit.txt, holds the commit and the sha256 of GitHub's archive of it. Each release is a Bazel
build target, //packages/envoy/scripts:dispatch_previous_build and :dispatch_first_rollout_build:
the repository rule dispatch_release_source (bazel/dispatch/repositories.bzl) downloads the
archive with that sha256, so Bazel's repository cache holds it, and the rule dispatch_build
(bazel/dispatch/defs.bzl) runs build-dispatch-build.sh on it with the Go SDK and the Bun Bazel
fetched, and declares the built directory as its output. Neither build holds the other's pin, so
a new pin runs that build alone; neither carries no-cache, so a served build serves the tests
that hold it. The tests hold their builds in their data: //packages/envoy/cmd/dispatch:dispatch_test
under --config=twobuild both, the browser targets //packages/dispatch:e2e_cross_build_previous
and :e2e_cross_build_first_rollout one each, and the browser target
//packages/dispatch:e2e_multiprocess the previous build, which they read from their runfiles;
nothing reaches them through --test_env. Which commit a pin may name is held where a pin is written:
release-envoy-listener.yaml's release_publish pushes the branch release-pin/<tag>, which writes each
release it tags into the previous pin and whose pull request the deployment's Legion controller opens
(.github/ci-notes/release-envoy-listener.md#why-release_publish-pushes-the-branch-that-pins-the-previous-dispatch-build),
and `bazel-shards plan` checks the commit a dispatch names; each refuses a commit older than
legion-envoy-v30.11.0.

## What formal-models runs

A leg passes `--enforce-limit` at both depths. If a model reaches its limit for that depth, the
command stops its runs, reports the limit, and fails the leg. A run in a pod or on a person's
machine omits the flag, runs each check to its end, and reports each model's time against its
limit.

Every leg runs on the standard `ubuntu-24.04-arm` runner: an arm64 shard at `ci`, and a job of its
own at `deep`. The limit is 25 minutes per leg at `ci`, 25 minutes for the deep select job and 350
minutes per deep leg. Standard runners in this public repository cost $0 in runner charges.

## Why the reusable browser build has no publication scopes

The reusable build and its caller grant only `contents: read`.
The [publisher procedure](browser-image-publish.md#why-only-main-publishes-the-browser-image) defines that ceiling and the separate publication rights.
These rights are separate from the shard's OIDC remote-cache reader permission.

## Why pr-title refuses a re-run attempt in a step of its own

A merge group is tested once: the queue builds a new group rather than re-running one, so
an attempt above the first checks a tree the queue is no longer waiting on. This job
therefore carries no `github.run_attempt == '1'` term, unlike every job of this file but
the verdict, and refuses such an attempt in a step instead. `ci-ok` carries that same step
for the same reason, and the two share the rule because they are the two jobs named for a
check main's ruleset requires: an `if:` can only take the job away, a skipped job's check
run is a passing required check, and a dead group must get a real failure rather than the
check concluded by nothing.

## The merge queue's cancel act. Main's queue builds each group on top

The merge queue's cancel act. Main's queue builds each group on top of the group below it,
so when a group fails, every group built on it can no longer merge: the queue takes that
pull request out and rebuilds the groups above it. That removal deletes the group's branch, so
.github/workflows/merge-group-removed.yaml force-cancels the removed group's own run, and the groups
built on the failed one keep their runners until the queue rebuilds them.

The run of the front group, whose base is the
tip of main, posts that group's failing ci-ok from the job that failed, through the merge-group
branch of .github/scripts/ci-ok-report.sh, so the queue reads the verdict and rebuilds the
groups above it without waiting for the rest of that run. A group behind the front posts
nothing early: the queue takes its pull request out only once the groups in front of it have
ended, and a failing ci-ok makes the queue count the group as no longer building and build
another on it, which built 41 groups in 28 minutes behind one broken entry on 2026-11-22
(.github/scripts/ci-ok-report.sh's header). Its run's ci-ok job reaches its verdict at the end of
the run and holds a failing one until the group is the front, for the same reason
(.github/scripts/ci-ok-hold.sh). The cost: when the group becomes the front before that run
ends, the entry leaves at the run's end, or when a later job of the run fails once the group is
the front, rather than the moment the groups in front end.

The removal act of .github/workflows/merge-group-removed.yaml reads through the same
ladder of .github/scripts/gh-read.sh's gh_read, three attempts, and a read still refused there ends its job red with nothing cancelled.

## The verdict, one of the checks main's ruleset requires of this router

`pr-title`, another job named for a check that ruleset requires,
holds no attempt term for the same reason as ci-ok
(.github/ci-notes/ci-job-ci-ok.md#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router) and refuses such an attempt in a step of its own too;
`private-names` runs on a merge group's first attempt and on the daily run alone, under a name
that is `private-names` on that attempt alone, so a skipped run of it posts no check of that name
(.github/ci-notes/ci-job-private-names.md#the-private-names-job-on-a-merge-group).

## Why a dispatched run off main reports under names of its own

A workflow_dispatch run of a ref other than main tests that ref's own tree, while a pull
request's run tests the merge of the branch with its base. Both put their check runs on the
same commit, the branch's head, which is the pull request's head, so under the plain names that
commit carried two ci-ok check runs with two verdicts over two trees, and a pr-title that the
dispatched run skips. Pull request #3513 at a368687e is the case, read on 2026-11-21: its
pull_request run 44860489650, over the merge with main, failed in dispatch-browser / binaries,
dispatch-ui and docs / build, and its ci-ok check run 136722779787 concluded failure at
03:58:53Z; workflow_dispatch run 44860519340 of the branch passed, and its ci-ok check run
136723497213 concluded success at 04:02:35Z; the same run posted pr-title check run
136712596880, skipped. GitHub's own reading of the pull request did not take the dispatched
run's: the commit's statusCheckRollup held 74 contexts, 73 check runs of pull_request runs and
one of CodeQL, and no check run of the dispatched run, ci-ok failure among them. That is
GitHub's documented rule (docs.github.com, "Troubleshooting
required status checks", "Checks from some workflow jobs are not evaluated": the checks of a
workflow_dispatch run's jobs do not appear in a pull request's checks and satisfy no required
check). A reader that takes the commit's check runs by name did:
`commits/<sha>/check-runs?check_name=ci-ok` lists both, the dispatched run's first, and a
record that keeps one check run per name and lets the higher id replace the lower, as
packages/envoy/internal/cistore's does (cistore.go's check-run update), would hold the
dispatched run's success as the head's ci-ok, and its skipped pr-title as the head's pr-title.

Which dispatch is of main is read by a shell test, not by an expression. GitHub's expression
`==` and `!=` ignore case, so `github.ref != 'refs/heads/main'` is false for the branches
refs/heads/Main and refs/heads/MAIN, which git accepts (`git check-ref-format` passes both),
and `github.ref_name != 'main'` is false for those and for a tag named main too: a dispatch of
any of them would report ci-ok and run the reconcile step.

The name and the reconcile step share one condition,
`github.event_name == 'workflow_dispatch' && (inputs.formal-models-deep ||
needs.changes.outputs.ref_is_main != 'true')`, which `.github/scripts/ci_workflow_rules.py#limited_dispatch`
writes: this file's dispatch takes the input `formal-models-deep`, and such a dispatch runs the
formal models alone, a verdict that is no pull request's on main too.
The name uses the dispatch label when that condition is true. The reconcile step skips when
the condition is true or the hold step runs. The string comparisons are on fixed event names
and on the output of the shell step. A dispatch
whose changes job failed or was cancelled wrote no output, and reads as a dispatch of another
ref: it is named `ci-ok (dispatch)` and skips the reconcile step, main's included. Evaluated with
GitHub's expression library (@actions/expressions 0.3.61) and the step run by bash for each ref
(2026-11-21): the expression form read Main, MAIN and Main with changes failed as main, and the
shell form reads only exactly refs/heads/main as main.

The dispatched run still reaches its verdict and shows it on the head under its own name, so a
reader by name finds one ci-ok and one pr-title on a pull request's head, and they are the pull
request's own. A pull request's run, a merge group's run and the daily run or the bypass check's
dispatch on main report ci-ok. Only the first two report pr-title: they are the runs the ruleset
and queue read. Runs on main post their verdict on main's tip, which is no pull request's head.
No job reads whether another run exists to decide these names. Rule 16 of check-workflow-files.sh
holds the jobs to their names (`.github/scripts/ci_workflow_rules.py#dispatch_name`) and the
reconcile step to its condition (`.github/scripts/ci_workflow_rules.py#reconcile_condition`). It
also holds the changes job to its output and exact step
(`.github/scripts/ci_workflow_rules.py#REF_OUTPUT`,
`.github/scripts/ci_workflow_rules.py#REF_STEP_RUN`). Other jobs cannot use either required check
name.

## A cache restore comes before every step that can write a path it names

In a job that restores a cache entry (actions/cache/restore, or the restore half of actions/cache),
the restore runs before every step that can write a path the restore names. For the Go module
cache, `~/go/pkg/mod`, that is every step that can run a go command: a `go` line of the step's own,
a script that runs one, or a test that starts one. A lookup (`lookup-only: true`) extracts nothing
and is not held to it. The step that broke this was a test: lint's "Check every NATS server a
script starts or installs is one the floor takes" runs `bun test scripts/e2e/lib/nats-image.test.ts`,
and that file runs `go build ./natsversion/cmd/natsfloor` when it loads.

Each restore step carries a `# why:` line naming this section: those of ci.yaml's job workflows,
ci-caches.yaml, codeql.yaml, dispatch-browser.yaml, docs-site.yaml, dispatch-browser-nightly.yaml
and release.yaml, those of the architecture-note and spec-file actions, and setup-bazel's restore
of main's go-notices entry, which comes after its Go SDK step, as ci-caches.yaml's notices job's
restore comes after that job's own Go SDK step: each such step's go reads `GOMODCACHE`,
`GOCACHE` and `GOPATH` under /tmp/legion-bazel, and writes no path the restore names. The restores of
release-envoy-infra.yaml and release-envoy-listener.yaml (one restore step and three setup-go
caches) follow the rule and carry no line, since each of those files names itself in its
`on.push.paths`, so an edit of either starts that release workflow on main.

Go leaves a module it extracts read-only: its files 0444, its directories 0555. The restore's tar
(`/usr/bin/tar -xf <entry> -P -C $GITHUB_WORKSPACE --use-compress-program unzstd`, GNU tar 1.35)
can neither replace nor add a file in such a directory. It logs `Cannot open: File exists` for each
file the earlier step left, extracts every other file of the entry, and exits 2, and
actions/cache/restore v6.1.0 then reports the whole restore as failed (`Failed to restore:
"/usr/bin/tar" failed with error: The process '/usr/bin/tar' failed with exit code 2`) and as a miss
(`Cache not found for input keys`). Lint's job 138186405808 (run 45317043698, a dispatch of
72001eaa368, with the restore after that test) logged 1,139 such lines, 744 of them as `##[error]`
lines, over the five modules the test's build had extracted: github.com/klauspost/compress@v1.20.1
471, golang.org/x/crypto@v0.58.0 388, github.com/nats-io/nats.go@v1.55.0 241, nkeys@v0.4.16 30 and
nuid@v1.0.1 9. The rest of the entry did land, so the notices step after it was not cold: 92 s
there, against 102 s on a clean restore with the restore first (job 138246432797, run
45335461923) and 105 s for the same script in ci-caches.yaml's notices job (job 138205905737).
What the order cost was a restore that read as a miss, a log of errors that were no fault, and the
earlier build, which compiled with no cache at all: the floor test took 12.02 s in the first job and
8.02 s in the second. `~/.cache/go-build` is writable, so tar replaces what an earlier step wrote
there without a line in the log: that order is a cost to the earlier step only, and nothing shows
it.

So the instrument is the restore's own log: a `Cannot open: File exists` line in a job's restore
means a step before it wrote the module cache. Read on 2026-11-24 over the 22 jobs with a restore of
run 45317043698 (ci.yaml dispatched, every job selected) and the jobs of ci-caches.yaml run
45323050174, lint's go-notices restore was the only one with such a line. A reading of every step
before every restore of every workflow file, and of the scripts, actions and test files those steps
run, found one other step that writes a path its restore names, in the envoy fill below. Two
earlier go commands write elsewhere: envoy-go-build runs the architecture-note and spec-file
actions before its restore of the module cache, and their builds keep module and build caches of
their own under `$RUNNER_TEMP` (.github/scripts/build-envoy-command.sh). No job restores
`~/.bun/install/cache` or `node_modules`, and no manifest of the workspace has an install script,
so a `bun install` writes no restored path.

No check of the workflow text holds this rule. The go command lint's restore met was inside a test
file a `bun test` step loads, which no reading of the step's `run:` sees. A rule that refuses a
`go` line before a restore of the module cache passes that case and refused the envoy fill below;
one that also refuses `bun install` and `bun test` steps refuses six steps that write no restored
path. A check at run time is exact: right before an extracting restore, fail when a path it names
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
[the formal models' legs](#what-formal-models-runs) run the same
checks on, where each model's limit was measured. Its select step asks the models command for
the legs of those models before step checks, since rule 19 (j) puts no step between checks,
tests and upload, and the job installs what a leg needs from that answer: elan for a Lean model,
installed on each such run by .github/actions/install-elan, since no workflow fills an elan
cache (.github/ci-notes/ci-caches.md#the-elan-home), and Java, which the
models command installs with Apalache when MODELS_JAVA is 1. It refuses a model that needs
Postgres or Bun, naming it: the job holds no Postgres service, and .github/actions/setup-bun
saves Bun to the Actions cache on a run of main, while rule 19 (c) admits one save in the file,
the fuzz corpus. It refuses too a check that names it with a runner other than models, naming the
check and its runner, since such a check gives it no model to run. The job restores the newest
Go fuzz corpus of the family models-fuzz-corpus- at both depths, where a model fuzzes, and saves
it once, at the depth deep, after the report is uploaded: the schedule's save is main's, and a
branch's deep call saves to that branch's cache scope, which no run of main reads. No job deletes
an entry: each goes after 7 days unread, by GitHub's eviction. Each attempt of a deep run saves
at most one entry: the deep probe's run saved one entry of 53,399 bytes.
Its timeout is one number per depth, twice the time the job took on a probe run of the workflow's
own copy, rounded up to the next 10 minutes and at most 360 minutes, GitHub's cap: 70 minutes
at deep (32 min 21 s) and 10 at ci (4 min 5 s), the
runs named in the comment above it. The last line of its step summary names the minutes and
seconds the job had run, its timeout and the depth, so each run shows how near its limit it came.

No job of the pair holds a private input: with Dispatch reading the run, the private input stays on Dispatch's side, where no branch's code reaches, and the jobs need no secret, no ID token, no tailnet and no broker.
A push run runs the pushed branch's workflow files and code, and the log of a run of this public repository is public, so each stored secret lives in an Environment that admits main alone, which a push run of a branch cannot read.
Rule 19 (q) refuses in either file a read of the secrets context, a grant of id-token: write, and a step of the Tailscale action or of the results action.

What stays the same: a branch's test code still runs in the job that writes the report, and can
still print a false verdict, as it could when the job wrote its results through the broker. The
commit, the job and the check of each result are read from GitHub's record of the run and from
the files at its commit, never from the job.

## Where a job's tools come from, and the steps that became targets

A job that builds, tests or lints prepares its runner with the checkout, `.github/actions/setup-bazel`
and the service containers its tests reach, and no other step installs a tool (R8 of
dispatch://INFRA-7803/spec). Each tool a test runs that the runner image does not carry is in the
data of the target that runs it: a `ci_tool` repository of a `.github/ci-tools.yaml` row
(`bazel/tools/repositories.bzl`), a Debian package that `bazel/deb/packages.lock.json` pins, the
Chromium that `bazel/playwright/browsers.lock.json` pins, or the Go SDK Bazel fetched for
go.work. A target names them in `tools` (`bazel/tools/defs.bzl`), and `.bazelrc`'s run-under
command, `//bazel/tools:with_tools`, puts each one's directory first on PATH, makes its
variables absolute (LEGION_TEST_OMP, LEGION_TEST_CLAUDE, LEGION_TEST_UV, PGBIN,
PLAYWRIGHT_BROWSERS_PATH and the rest), and places `@bun_deps`' install in the checkout for a
target that runs there and holds `bun_checkout`. A configuration whose tests run under a command
of their own (its `run_under`) names that command after `//bazel/tools:with_tools`, since a
second `--run_under` replaces the first. `setup-bazel` puts the
Go SDK on PATH for the host go of the steps and targets that run one, and writes
LEGION_RUNNER_TOOLS, the SHA-256 of the runner image's version lines, which `.bazelrc`'s ci
configuration passes to every test beside LEGION_SERVICE_IMAGES, the workflows' service images,
and LEGION_SERVICE_SETTINGS, the settings the jobs start those services and ci.yaml's port-5433
Postgres with (`.github/scripts/check-ci-images.sh`'s rule 11 holds each string to the workflows).
`setup-bazel` also turns Ubuntu's AppArmor restriction on unprivileged user namespaces off before
Bazel runs a test, since the machine watch's test and the daemon launcher's role-namespace tests
fail under GITHUB_ACTIONS where the kernel refuses one.

The steps that ran a tool a job installed became targets, and stay targets:
`//.github/actions/architecture-check:action_run` and `//.github/actions/spec-check:action_run`
(the composite-action runs and their count checks),
`//packages/envoy/internal/dispatch/pmdoc/gen:differential` (the pmdoc differential, which reads
CI_BASE_SHA), `//packages/envoy/scripts:e2e_local` (the local acceptance run),
`//packages/envoy/infra:provider_schema_test` (the provider schema check),
`//tests/models:airlock_ci_test` and `:fixture_ci_test` (each model's leg at the depth ci, with
Lean, or Quint, Java and Apalache, from ci_tool repositories), and
`//.github/scripts:ci_citations_check`, `:bun_lock_check`, `:biome_tree_check` and
`:image_build_inputs_check`. A manual one runs in the configuration whose
patterns name it, since `bazel-shards plan` keeps a manual target a pattern names: `differential`
in `x86-64-base`, which passes `--test_env=CI_BASE_SHA`. The builds the browser targets read
became build targets they hold, `//packages/dispatch:e2e_binaries` and `:e2e_dashboard`
(.github/ci-notes/dispatch-browser.md#what-a-browser-target-runs).
.github/ci-notes/ci-job-lint.md#what-the-lint-job-runs and the unit sections after it list the lint job's checks.

Beside the skip reports (.github/ci-notes/ci-job-browser-report.md#the-database-skip-reports), R15 also holds a database-backed test whose database is not set to failing, naming it, under GITHUB_ACTIONS (`testdb.SkipOutsideCI`).

## The remote cache each Bazel job reads

`.github/actions/setup-bazel` gives each job that builds or tests a remote cache, so a target whose inputs a run already built or tested is served from the cache and does not run again (R1 of dispatch://INFRA-7803/spec).
The job only reads it: the upload job after the run copies the job's new entries to the bucket.

Which job reads it:

- A job reads it when it builds or tests, its run is not from a fork, all three reader identifiers are set, and the reader role's trust admits the run.

- Each Bazel job of ci.yaml passes the secrets `LEGION_CACHE_BUCKET`, `LEGION_CACHE_REGION` and `LEGION_CACHE_READER_ROLE` to setup-bazel's inputs `cache-bucket`, `cache-region` and `cache-reader-role`, and no workflow or job variable holds them.
  A trusted workflow caller passes only those three secrets explicitly.
  A caller that passes none, as every other workflow that runs setup-bazel, reads no remote cache.

- A fork or a missing identifier prints `setup-bazel: no remote cache: <why>`, starts no reader and writes no remote configuration.
  Outside audit mode, the job runs every requested target and fails no step for that absence.

- A run whose OIDC subject the reader role's trust does not admit makes no sign-in and reads no cache: `decide` prints one `::warning::` that names the event and the ref, and gives `read=false`, so the job runs every requested target (own defect (12), dispatch://INFRA-7803/comment/56884297-e12a-4680-8e21-0cb4fd698378).
  Such a run is a dispatch of ci.yaml on a pull request's own `legion/<key>` branch, whose sign-in the role would refuse.
  `decide` holds the trust's subjects in one list, `ADMITTED_SUBJECTS`: a `pull_request` event, and the refs `refs/heads/gh-readonly-queue/main/*`, `refs/heads/main`, `refs/heads/scratch/*` and `refs/heads/automation/merge-bot/*`, the live reader role's `sub` list, which `deploy/aws/ci-cache/Pulumi.yaml` declares (the merge bot's line from cybermonklabs/legion#7705).
  A change to the role's list changes that one list.
  A pull_request event's subject is `pull_request`, and every other event's is its ref, so a dispatch on a `scratch/` tag reads no cache.

- A sign-in that fails on a run the trust admits fails the job: the sign-in step does not continue on error, since a refusal on `main` or in a merge group is a fault of the cache's setup to fix.
  R20's outage path is another case: the sign-in succeeded and the bucket does not answer, and the job runs on (the table below).

- `.github/actions/setup-bazel/remote-cache.sh decide` makes that choice, and `remote-cache.test.sh` beside it holds each case.

How it reads it:

- setup-bazel fetches bazel-remote from the `bazel-remote` row of `.github/ci-tools.yaml`, or its `bazel-remote-aarch64` row on an arm64 runner, held to the row's digest as bazelisk is, and starts it with `--dir=$RUNNER_TEMP/bazel-remote --max_size=20 --storage_mode=uncompressed --grpc_address=127.0.0.1:9092 --http_address=127.0.0.1:9093 --num_uploaders=0`.

- `--storage_mode=uncompressed` keeps each entry as Bazel sent it, and `--num_uploaders=0` makes the job's bazel-remote write nothing to the bucket.

- The pinned `aws-actions/configure-aws-credentials` action assumes the reader role with the job's OIDC token.
  It takes the role and the region from setup-bazel's inputs and requests a 3600-second session.
  Each reader job grants `id-token: write` and ends within 60 minutes.
  With `output-env-credentials: false` it exports neither the region nor the session's three credentials to the job's environment: the pinned source's `exportRegion` and `exportCredentials` export only where that input is true.
  With `output-credentials: true` it gives the three credentials as its step outputs, each masked.

- setup-bazel builds `bazel-cache` as a Bazel target once per job, before starting the reader.
  It discovers its executable path with `bazel info execution_root` and `bazel cquery --output=files`, before the build.
  It exposes the executable through `$RUNNER_TEMP/bazel-ci-bin` and uses its bundle command to collect that build's native invocation as `helpers-0000`.
  The setup action's `job` input includes the matrix identity so this invocation belongs to the same artifact pair as the job's other invocations.

- bazel-remote uses `--s3.auth_method=access_key`, the region and bucket identifiers, and `--s3.endpoint=s3.us-east-1.amazonaws.com`, and reaches S3 over HTTPS with no proxy between.
  Its S3 client, minio-go v7.0.98 in bazel-remote v2.6.4, sends each request for an Amazon endpoint to the bucket's dual-stack host, `<bucket>.s3.dualstack.us-east-1.amazonaws.com`, and not to the endpoint it is given.
  A local recorder, `bazel-s3proxy`, stood between them before, and it refused every request to that host with a plain-text 403, which minio read as `Access Denied.`: every job's first remote-cache call failed (own defect (11), dispatch://INFRA-7803/comment/cd5377e7-2862-4602-adca-ddd98b22b406).
  So the jobs start no proxy and write no request record, and S3's own server access logs count the bucket's requests (dispatch://INFRA-7803/comment/0ed95db4-fca4-4f4e-8124-1d9a54052d7c).
  The three temporary AWS credentials reach it only as `BAZEL_REMOTE_S3_ACCESS_KEY_ID`, `BAZEL_REMOTE_S3_SECRET_ACCESS_KEY` and `BAZEL_REMOTE_S3_SESSION_TOKEN`.
  A dispatch whose `GITHUB_REF_NAME` starts with `scratch/` uses `--s3.prefix=scratch`.
  Every other run uses the shared prefix, matching the uploader's namespace rule.

- Startup waits up to 30 seconds for bazel-remote's gRPC port.
  A failed start adds no remote configuration and stops the process it started.
  Its log is not printed or uploaded because bazel-remote includes the bucket in its startup log.

- An `always()` step stops bazel-remote after the job's last Bazel command (`remote-cache.sh stop`).
  Cleanup checks the PID's process start time and signals no unrelated process.
  A forced shutdown fails cleanup after it ends the process.
  The daily comparison still records its own bucket requests into `$RUNNER_TEMP/bazel-s3-requests`, as `bazel-cache daily` requires, and no step uploads that directory.

Where each private value goes, and where it never goes:

- Of setup-bazel's steps, the bucket reaches the reader decision and the reader's start, the region those two and the sign-in, and the role the reader decision and the sign-in.
  The shard, browser and lint jobs, the only jobs with a daily comparison, give that step the bucket and the region as well, and never the role.
  Each job that reads the cache gives its upload check the bucket and the role, and never the region (#no-upload-holds-a-value-of-the-caches-identity).
  Each is in a step's own `env:` or the sign-in's input, never in a workflow or job variable.

- The session's three credentials reach the reader's start, the upload check of each job that reads the cache and, in the shard, browser and lint jobs, the daily comparison, as `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and `AWS_SESSION_TOKEN` in each step's own `env:`.
  The reader's start takes them from the sign-in's outputs `aws-access-key-id`, `aws-secret-access-key` and `aws-session-token`, and the upload check and the daily comparison from setup-bazel's outputs of those names, which pass the sign-in's on.
  Where the job did not sign in, each output is empty: the upload check holds no credential, and the daily comparison fails for the missing credentials as it did before.

- No Bazel command's environment holds any of them.
  Bazel writes its client's whole environment into each invocation's build events (`--client_env` in the unstructured command line, as tools/bazelci/testdata/README.md records), and the job uploads those events in its `bazel-results-*` artifact.
  So a variable of the workflow's or the job's `env:`, or one a step exported, would be in every invocation's events.

- A job granted `id-token: write` holds two more such values: the runner sets `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN` in each of its steps, and a process with both can ask for the job's OIDC token.
  Each step that runs a Bazel command unsets both before it: setup-bazel's Go SDK step, whose command starts the job's Bazel server, and its helper build; the changes job's plan; the run of the shard, browser and lint jobs' entries; and browser-report's two runs.
  A step added to such a job that runs Bazel unsets them too.

The lines it adds to `~/.bazelrc`, each `common` so every command that takes it reads it:

| Line | Why |
| --- | --- |
| `--remote_cache=grpc://127.0.0.1:9092` | the job's own bazel-remote |
| `--remote_upload_local_results=false` | the job writes nothing to the cache; the upload job does |
| `--remote_download_minimal` | a served action's outputs stay in the cache unless a later action reads them |
| `--remote_download_regex=.*testlogs/.*` | a served test's log (`test.log`), JUnit report (`test.xml`) and undeclared outputs still reach bazel-testlogs, where the job reads them |
| `--remote_timeout=10s` | a read the bucket does not answer ends within it; Bazel 8.9.0's default is 60 s |
| `--remote_retries=1` | one retry of a read; the default is 5 |
| `--remote_retry_max_delay=1s` | the wait before that retry |
| `--experimental_circuit_breaker_strategy=failure` | past the threshold, Bazel stops reading the cache for the rest of the invocation, so an outage costs seconds and not 10 s an action |
| `--experimental_remote_failure_rate_threshold=10` | the share of failed calls, in percent, that opens the breaker |
| `--experimental_remote_failure_window_interval=60s` | the window that share is counted over |

The last six are R20's values: when the bucket does not answer, a read is a miss and the action runs, so the job takes about as long as a full miss and fails nothing for it.
A step that reads an action's output from `bazel-bin` after its build finds it only where the job built it: `--remote_download_minimal` leaves a served output in the cache, so such a step asks Bazel for it on its own command (`--remote_download_outputs=toplevel`, or a `--remote_download_regex` of its own).

What every job's `~/.bazelrc` holds, whether it reads the remote cache or not:

- `common --disk_cache=$RUNNER_TEMP/bazel-new`: empty at the job's start, it holds what this job's own actions made, the entries the job keeps for the upload job.
  No step restores a disk cache from the Actions cache any more, and `.github/workflows/ci-caches.yaml` saves none (`.github/ci-notes/ci-caches.md#the-bazel-caches`).

- `build:ci --build_event_json_file=$RUNNER_TEMP/bazel-invocation/bep.json` and `build:ci --execution_log_compact_file=$RUNNER_TEMP/bazel-invocation/execution-log.binpb.zst`: each build, test and run invocation under `--config=ci` writes its build events and its compact execution log there, and replaces the last invocation's, so the step that runs an invocation reads the two before the next one starts.
  A `--config=ci` cquery or info reads build lines too and rewrites the two files, which the step has read by then.

- The two lines are setup-bazel's and not `.bazelrc`'s because Bazel 8.9.0 creates neither file's directory: in a pod on 2026-12-06, an invocation whose directory was missing printed `Unable to write to '…/bep.json'. Omitting --build_event_json_file.`, and one whose log's directory was missing failed with `Error initializing execution log: … (No such file or directory)`.
  setup-bazel makes `$RUNNER_TEMP/bazel-invocation` before it names it, and a `--config=ci` command outside CI writes neither file.

- A `--build_event_json_file` or `--execution_log_compact_file` on a command line replaces the rc's: `bazel-shards run` passes both for each invocation, in a directory of its own, so no invocation of a job that runs the plan's entries replaces another's.

What `.bazelrc`'s ci configuration holds for the cache:

- No `--nocache_test_results`: a test whose inputs are those of a run that passed it is served that result.

- The daily audit mode is `--config=audit`, with `--config=ci`: `build:audit --noremote_accept_cached` and `test:audit --nocache_test_results`, so every action runs again and the run compares what it gets with what the cache holds for the same inputs.

- `test:ci --test_env=LEGION_RUN_FUZZ_ITERS=2000` and `test:ci --test_env=LEGION_KEPT_PROPERTY_RUNS=8`: a value that differs by the kind of run gives a target a new key in each kind, so it never hits, and these are the counts a pull request ran with.

Each service a test reaches is at a fixed address, `localhost` and the port its job publishes, such as `postgres://postgres:ci@localhost:5432/postgres?sslmode=disable`, since an address that changes between runs gives each test that reads it a new key in every run.
The cost of the published port was measured before (dispatch://INFRA-5962, scratch run 46055613107, three runs each way): go test's package time for `./cmd/dispatch` had a median of 547.8 s through the published port and 460.6 s at the container's address, with the port's proxy, docker-proxy, at 6.8 to 6.9 % of the machine's CPU.
A run that serves the suite from the cache pays neither, and a run that misses pays the proxy.

## No upload holds a value of the cache's identity

Each job that holds a value of the cache's identity and uploads artifacts runs `.github/scripts/identity-out.sh` as the step just before its first `actions/upload-artifact` (R22; dispatch://INFRA-7803/comment/51f5e8fd-a51b-4ba5-bb63-4ed255d887bb, and the scan for values, dispatch://INFRA-7803/comment/f788298d-bbf2-4e07-92cf-4dcde09aa82c).
Run 47736009707 put the reader role's credentials into its public artifacts: each invocation's `bep.json` held `--client_env=` entries with their values.
Anyone signed in to GitHub can download a public repository's artifacts as soon as they are uploaded, so the check runs before the upload, not on the uploaded artifacts.

- It searches for the values the job holds, never the names: the session's three credentials, the bucket and the role ARNs, each from the step's own `env:`.
  The region is AWS's public name of a region, so it is left out.
  A name with no value is no hit, such as the subtest `a pair named AWS_ACCESS_KEY_ID fills it from its slot` that `//packages/envoy/cmd/cipher:cipher_test` prints in its test log, or a string literal of a compiled binary in the disk cache.

- An empty value is not held, and nothing is searched for it.
  A job that made no sign-in, such as a run the reader role's trust does not admit, holds no credential, so the check searches only for the bucket and the role; a fork's run, which gets no secret, holds no value at all, so the check passes it.

- It searches for each value as it is, and as Bazel's build events write it in `bep.json`, JSON whose `=` is `\u003d`, so a session token that ends in base64 padding is found there too.

- It reads every file under the paths the job's uploads take, as bytes, binaries and the disk cache's blobs included, following a symlink and skipping a broken one as the upload does.
  It reads each `.zst` (the compact execution log among them), `.gz`, `.tgz` and `.zip` decompressed as well, and a file it cannot decompress fails the check.

- The step's `env:` names each upload's paths in `UPLOADS`, one `<key> <path>` line each, and the step writes each key's paths as its output `<key>`, which that upload's `path:` reads, so the check and the upload read one list.

- On a hit it prints the file, the name of the variable and a count of lines, never a value, and fails.
  Each upload of the job runs only where the check's outcome is `success`, so a job with a hit uploads nothing.

- Each value comes from a repository secret, or from the sign-in's outputs, which `aws-actions/configure-aws-credentials` masks, so the job's log shows `***` in place of each with no `::add-mask::` step.
  That the log shows `***` for an echoed dummy is the runner's behavior: the control of the real run shows it, and no harness can.

Every job that uploads an artifact and holds a value of the cache's identity runs the check over the files of each upload before that upload.
A job holds such a value when it passes a cache input to setup-bazel or signs in as a cache role.
`.github/workflows/cache-upload.yaml#upload` is the one job that holds the writer role, with the bucket and the writer's session.
A job that runs the check and holds no value passes it, so the rule names no list of jobs, and no list has to follow the workflows.
In `changes`, the shard plan's upload follows the planner invocation's collection and the check, so the check reads the files of all three uploads, and the plan is still uploaded wherever the plan step passed.

`.github/scripts/identity-out.test.sh` holds the cases, with dummy values, over Bazel's own captured cold invocation of `tools/bazelci/testdata` (its `bep.json` with the `--client_env` entries Bazel writes, its compact execution log, its test logs and its disk cache's blobs).
