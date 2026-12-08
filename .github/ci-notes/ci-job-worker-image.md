# Notes for the worker-image job

ci.yaml has no worker-image job: the targets it ran, the image target `//packages/daemon:worker_image` and the job's step files `//.github/ci/jobs:worker-image_steps`, are the pattern set `worker-image/worker-image` of `.github/ci/configurations.json#x86-64-worker-image`, which a `shard` job of `.github/workflows/ci.yaml` runs where the run's plan requests it.
This file holds the derivations and the history of those targets, of steps of `.github/workflows/worker-image.yaml`, and of the `.github/workflows/e2e.yaml#head-worker-image` job, which dispatches that workflow.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its job, step or line rests on.
worker-image.yaml keeps the derivations of its other jobs and steps in its own comments.
A value's own arithmetic stays beside the value.

## Why no pull request's plan requests the image's targets

`bazel-shards plan` leaves the pattern set `worker-image/worker-image` out of the plan of each `pull_request` run and of each trusted `pull_request_review` approval run: the set declares `"full_runs_only": true` in `.github/ci/configurations.json#x86-64-worker-image`, and the plan leaves out each set that declares it (`tools/bazelci/configurations/configurations.go#FullRunsOnly`).
It is no held-back suite: no `lane:` label, no other label and no approval adds it to a pull request's plan.
A merge group, the daily schedule, a `workflow_dispatch` run and a local plan with no event request it with every other configured target; a formal-models-deep dispatch requests no target at all.
The set keeps its configuration's flags in every run that requests it, so its keys do not change with the event.
Where a run already passed the same inputs, the remote cache serves a merge group the targets' results; otherwise the merge group builds the image.
The daily schedule runs them again in audit mode, which reads no result from a cache (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).

The image target runs the build of `packages/daemon/docker/worker.Dockerfile` with no output, and the Dockerfile's last step runs `legion probe-image` on the image it built, so a pass of the target is a probed image.
The probe runs the image's own `legion`, both Oh My Pi plugins and the Claude lane.
A change that breaks any of them fails its merge group instead of merging.
Main's image is `release.yaml`'s: its call of worker-image.yaml builds and probes the image on each push to main whose paths reach the build.

Why the merge group.
The merge group tests the tree that lands: its commit is the one main gets when the group merges.
A pull request's head is not that tree, and a later push replaces it, so a build on each push of a pull request was waste.
The approval run of a large pull request (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head) tests a pull request's head too: it requests every held-back suite, and an image build there would be one more that no merge waits for.

Why a field of the set, and no held-back suite.
A `lane:` label enables a held-back suite on a pull request, and a trusted approval requests every held-back suite.
Neither may add the image's targets, so the set is no entry of `held_back_suites`, and the plan's rule for a `full_runs_only` set reads neither the lanes nor that map; `tools/bazelci/configurations/configurations.go#Read` refuses the field on a set whose source job is a held-back suite.
The rule reads the field and no set's name, so the planner names no configuration or unit for it.
`tools/bazelci/cmd/bazel-shards/policy_test.go#TestPlanRunPolicy` holds the plan of each event to the pairs it requests: no pull request's plan holds a `full_runs_only` set's labels, whatever its labels, lanes or approval, each full run's plan holds them, and a set named `worker-image/worker-image` that does not declare the field is in every plan.

## Why the image target leaves out daemon test files and testdata

The image target `//packages/daemon:worker_image` holds packages/daemon, packages/envoy and packages/pi-legion by their `context_tree` aggregates, and packages/contracts by its `context_files` filegroup.
`bazel/tree-aggregates.sh` writes the aggregates, and the Go macros of `bazel/go/defs.bzl` declare each Go package's `context_files`.
A package's `context_files` is every file of it but its Go test files and its testdata (`CONTEXT_EXCLUDED`: `**/*_test.go`, `**/testdata/**`).
So a change to only daemon Go test files, or only files under a directory named `testdata`, leaves the keys of the set `worker-image/worker-image` as they were: where a run already passed them, the remote cache serves their results, and the merge group builds no image.
The root `.dockerignore` drops the same two kinds of file from the build's context.
Its line `packages/daemon/**/*_test.go` stands beside Envoy's `packages/envoy/**/*_test.go`, and its line `**/testdata/**` drops every testdata directory.
The image target's data then leave out what the context lacks of those two kinds.

The reads below found no image build from the root context that reads either kind of file.
The worker Dockerfile's go stage builds `./cmd/legion` and Envoy's `./cmd/cipher`, its go-notices stage runs go-licenses over the same two, and no stage runs `go test` or `go vet`.
`go build` compiles no `_test.go` file into a binary.
On 2026-12-05 `go list -deps` read the closure of each Go binary an image of the root context builds, and listed no package that embeds a testdata path and no `packages/envoy/internal/testnats`, the test-helper package whose `packages/envoy/internal/testnats/grant.go` embeds two testdata files.
The closures were 1,462 packages for the worker image's `./cmd/legion`, 646 for `./cmd/cipher`, which the worker and Envoy images both build, 1,079 for the Envoy image's `./cmd/listener`, `./cmd/dispatch` and `./cmd/cipherd` together, and 207 for the merge-window image's `./cmd/merge-window`.
That read covers the embed patterns and the imports of those closures; it is no survey of every file of the repository.
`.github/scripts/check-image-build-inputs.sh`, which the lint job runs on every change, fails a Bun build of an image stage that imports a file the root `.dockerignore` drops, the worker image's plugin stage and the Envoy image's web stage among them; it does not read a file a build opens by path at run time.
The Envoy and merge-window builds share the root `.dockerignore`, so the `**/testdata/**` line narrows their context too.
Every merge group requests `//packages/envoy:smoke_image` and `//packages/envoy:merge_window_image` with every other configured target, so it builds both on the tree that lands where its change reaches their inputs.

## The inline stop-commands block

The `contract_order` and `pins` steps of `.github/workflows/worker-image.yaml#build` each define `ci_log_guard_stderr` inline.
The first runs a `git fetch` of this repository, whose stderr carries the server's `remote:` lines and its error reply, and the second a `go run`, which prints a module proxy's reply on stderr where the module cache misses.
Neither may source `.github/scripts/ci-log-guard.sh`.
A caller can run this workflow from a newer revision than the commit the job checks out, so the checkout can be a head from before that file existed, as `.github/scripts/worker-image-contract-order.test.sh` runs the step.
And `.github/scripts/check-image-trigger-paths.sh` pins each step's text as the build's own plumbing, so a file the step read would join the inputs the image's trigger owes.
The inline copy writes the same block as that library: a fresh token from /dev/urandom, both markers on stderr, and the end marker on a line of its own after the command exits.
`.github/scripts/ci-log-guard.test.sh` reads each inline definition out of the workflow and drives it with the forms a server can plant.

## Why the contract-order step keeps its pre-cutover branch

The stamp records the built commit's contract entries in main's merge order.
The Dockerfile's Go stage links it into `legion` (`scripts/daemon-contract-order.sh`).
The Docker build cannot read it because `.dockerignore` leaves out `.git`, so the workflow reads it before the build.
The checkout is one commit deep.
The order needs the built commit's history back to main's first-parent line and main's own history.
The step fetches both without blobs because the script reads commits and trees alone.

On main, the stamp is the order every later build of main extends.
A branch's commit is stamped as the branch holds it, and no production project runs such an image.
A commit after the cutover declares no `const DaemonAPIVersion = <n>` line.
Its build refuses an empty stamp rather than link an unstamped `legion`.

The build job's contract_order step writes an empty stamp, and stops, for a commit whose version.go
still declares `const DaemonAPIVersion = <n>`: a commit from before the cutover to entry files
(dispatch://INFRA-1569), which holds no scripts/daemon-contract-order.sh and whose Dockerfile takes
no stamp. Without the branch, the step would fail there on the missing script. The step runs from
the copy of worker-image.yaml its caller selected, and checks out `BUILT_SHA`, which is
`github.sha`, the commit of the run that calls or dispatches it; the two need not be one revision.
A pull request's build paired them that way: it ran the merge ref's copy of worker-image.yaml and
checked out the pull request's head, so a head from before the cutover met a copy of the step from
after it.

This repository's current callers select the copy at the commit they build. release.yaml's two
calls name `./.github/workflows/worker-image.yaml`, which GitHub reads at the caller's commit, and
a dispatch of worker-image.yaml runs the file at the ref whose head it checks out. Each of those
builds a commit from after the cutover, so none of them takes the branch.
worker-image.yaml is a public reusable workflow, though: a workflow of another branch or of a fork
can call `cybermonklabs/legion/.github/workflows/worker-image.yaml@<ref>`, and that build checks out
the calling commit, which can be older than the revision it called. For such a build of a commit
from before the cutover, the branch writes the empty stamp that commit's Dockerfile expects. The
step's lines stay as they are: check-image-trigger-paths.sh pins them in BUILD_PLUMBING_STEPS, and
worker-image-contract-order.test.sh runs them, its first case being that branch, so a change that
removes the branch changes both.
The pinning check reads the script as an input computed into the image build.

## Where the image target's contract-order stamp comes from

`//packages/daemon:worker_image` passes `--build-arg LEGION_CONTRACT_ORDER` with no value, so docker takes the value from the target's environment.
The Dockerfile's go stage refuses an empty one: its RUN line `test -n "$LEGION_CONTRACT_ORDER"` fails the build before the compile.
The target inherits the variable from the environment of the Bazel command (`env_inherit`), and no flag of a configuration names it.
So the stamp is in the key of that target alone: `//.github/ci/jobs:worker-image_steps`, beside it in the configuration `x86-64-worker-image`, and every other target keep their keys whatever the stamp is.
A configuration's bare `--test_env` passes only a value that is the same on every runner of an architecture (`tools/bazelci/cmd/bazel-shards/main.go`, "The configuration file"), and the stamp changes with the commit's contract entries.

The value is the shard job's (`.github/workflows/ci.yaml#shard`), from its step "Fetch the git history this entry's groups read, and read the contract-order stamp their git_reads ask for".
`x86-64-worker-image` declares `"git_reads": ["order", "stamp"]` (`.github/ci/configurations.json#x86-64-worker-image`), and the plan copies the field into each of its groups.
The checkout is one commit deep, so where the plan's groups of the job's entry have `order` in their `git_reads`, or run `bazel/go/contract-order-status.sh` as their workspace status command (`x86-64-stamped`), the step fetches the checked-out commit's history and main's, with no blob, as worker-image.yaml's contract_order step does (the section above).
`x86-64-stamped` needs that history for its own stamp (.github/ci-notes/ci-job-daemon-go.md#how-the-merge-order-unit-reads-mains-history).
The same step fetches the base that other configurations read (.github/ci-notes/ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries).
Only where the groups have `stamp` in their `git_reads` does the step then run `scripts/daemon-contract-order.sh --stamp` over that commit, refuse an empty stamp and write it; it writes no stamp for any other entry.
`x86-64-stamped` reads the order through its workspace status command, not through this output, so a stamp written for it would reach no target.
The step has no pre-cutover branch: ci.yaml runs from the commit it checks out, and that commit holds the order script.
The job's step "Run this entry's configuration groups" hands the stamp to `bazel-shards run` as LEGION_CONTRACT_ORDER, and `run` passes its environment to the Bazel command of each group.
A merge group's image target is therefore stamped with the order of the commit the group builds.

## Why the build reads and writes no layer cache

The `Build and push` step of `.github/workflows/worker-image.yaml#build` passes neither `cache-from` nor `cache-to`, so each build runs every stage of `packages/daemon/docker/worker.Dockerfile` that the runtime stage reaches.
Until 2026-12-07 every build read the GitHub Actions cache under the scope `worker-image`, and a build on main wrote it with `mode=min`, the final image's layers alone.

A read of that cache could run the job into its limit.
From 2026-11-14 to 2026-12-07, 9 of the 28,083 jobs of this build ended at the job's `timeout-minutes: 30`, and the 8 of them that still have a log were each cut in this step after 29.2 to 29.6 minutes.
In 7 of those 8, BuildKit spent the job's last 10 to 27 minutes reading one 440 to 600 MB layer of the cache at 0.2 to 0.5 MB/s.
In job 144972714333, for one, `#152 [runtime 32/43] COPY --from=notices …` printed `CACHED`, then downloaded the cached layers below it, and printed `DONE` 1687.6 s later.
Each of the six of those runs that was run again passed in 4.7 to 9.9 minutes.
The `timeout` attribute of a `type=gha` cache, 10 minutes by default, bounded none of those reads.

A time bound on the cached build, with a build without the cache after it, does not fit (dispatch://INFRA-8091).
The build runs tests: the tar stage's `make check` and tar checks, the webkit-check, codegraph-text-check and tar-control stages, and the runtime stage's tar gate, tool checks, marker gates and `legion probe-image`.
A second build after a cut would run again a test the cut stopped, a retry of that test, so a bound could cover only the stages that run no test.
Those are intermediate stages, and a `mode=min` cache holds no layer of theirs but runtime-base's, so such a first build would read almost nothing from it.
Sized as a step limit is, 1.5 times the step's longest successful run in the 7 days before the change, the bound would be 34 minutes: from 2026-11-30T11:25Z to 2026-12-07T11:25Z that run was 1337 s (job 143725202614), and 34 minutes is above the job's 30 alone.

A build with no cache fits.
Job 145532322689 (release.yaml on main, 2026-12-05), a build that took no step from the cache with the tar stage in the Dockerfile, ran this step in 646 s, the tar suite among it, and pushed the image 8.7 minutes in; two such builds before the tar stage, jobs 142428056098 and 143203236313, took 700 s and 729 s.
The job's other steps took at most 349 s together in the same 7 days, so a build with no cache ends about 18 minutes into the job's 30 at the most.
The cost is the cache's saving: with the cache the step took 4.5 minutes at the median in those days.
Without a reader, `cache-to` on main would only fill the repository's Actions cache, where its `buildkit-blob` entries grew about 5.5 GB a day (.github/ci-notes/ci-caches.md#the-cache-footprint-on-main-and-the-storage-limit), so it went with `cache-from`.

Leaving the cache out is the least mechanism.
`docker/build-push-action` takes no time bound of its own.
A bound would have needed a second build step whose `if:` reads the first one's outcome, a gate `.github/scripts/check-image-trigger-paths.sh` refuses, or a `run:` step around `docker buildx build`, a build that check refuses as well.

With no cache, each stage that runs a test runs once per job, in the one build, and its failure, or a cut at the job's limit, fails the job.
The forced control of dispatch://INFRA-8091, a harness kept on that issue, runs the step's inputs against a stand-in builder: a stand-in cache that serves one layer at 0.2 MB/s runs the build of the step before this change past the job's limit and leaves this step's build untouched, and a test stage that fails or runs past the limit ends the job after one build.

One cause of slow builds is no cache read and stays: a `bun install` of the plugin-deps stage that waited 600 to 1081 s on the npm registry, in four of the builds of those 7 days whose logs were read, one of them a cut job (144019028318).

## Why a kind proof dispatches the build of its own head first

Four hosted proofs run the worker image of their checkout's own commit, ghcr.io/cybermonklabs/legion-worker:sha-<12 hex of HEAD>, which `scripts/e2e/lib/kind-sandbox.sh#kind_sandbox_worker_image` reads by digest.
They are shared-clone-kind.sh, cache-remake-kind.sh, issue-pod-start-kind.sh, and issue-pod-start-small-kind.sh, which runs issue-pod-start-kind.sh with --small.
Their rows in .github/e2e-scripts.json carry `"head_worker_image": true`.
The last case of .github/scripts/select-e2e-proofs.test.sh holds that list to what scripts/e2e calls: it fails for a script that calls kind_sandbox_worker_image, or execs one that does, and is not on it.

No pull request builds that image now.
No pull request's plan requests the image target ([its section](#why-no-pull-requests-plan-requests-the-images-targets)), and the image target pushes nothing in any run.
A branch commit may have no published `sha-` tag.
The e2e run of a kind proof makes sure a build of its own commit runs, whether or not the tag exists: it waits on a dispatched build of that commit that is queued, in progress or has succeeded, and dispatches one when there is none.
When the select job writes head_worker_image=true, the `.github/workflows/e2e.yaml#head-worker-image` job runs `.github/scripts/dispatch-worker-image.sh`, which reads worker-image.yaml's dispatched runs of the run's commit (`github.sha`), dispatches worker-image.yaml on the run's branch (`github.ref_name`) when none of them can be reused, and waits for the success of the `build` job of the run it took.
That job builds the image, runs `legion probe-image` on it and pushes its tag.
The script does not wait for the run's `attest` job, which gives the proof nothing it reads: the proof reads the `sha-` tag by digest and verifies no attestation.
The proof job's `if:` is `!cancelled() && needs.select.result == 'success' && (needs.head-worker-image.result == 'success' || needs.head-worker-image.result == 'skipped')`.
Every other proof skips that job and runs as it did, and a failure or a cancellation of that job holds the kind proof back, so it never starts on an image that no successful `build` job of its commit built.

Only a row that is `dispatch_only` may carry the key, and the selector refuses it on any other row.
A label run checks out a pull request's merge commit and the nightly main's head, and neither is a branch to dispatch the build on.

Before it dispatches, the script reads worker-image.yaml's runs with `event=workflow_dispatch` and `head_sha=$SHA`, every page (`--paginate`, `per_page=100`), through `.github/scripts/gh-read.sh#gh_read`.
It waits on the first of them that is queued, in progress or completed with success, and dispatches nothing.
A run of `$SHA` that ended any other way is not reused, since the run whose `build` job the proof waits for must also end in success, and the script dispatches a new build once, as below.
It prints which case it took, the reused run's id and URL or the dispatched run's, so the e2e log names the build the proof waited on.
When GitHub refuses every read of that list, the script cannot tell whether a build of `$SHA` already runs, and exits 1 without dispatching.

Only a run of `$SHA` itself can stand in for the build.
A build pushes the `sha-` tag of the commit it checked out, and the proof reads the tag of its own commit, so a run of any other commit, an older head of the branch or main's, builds an image the proof never reads.
The list names `$SHA` as its `head_sha`, and the run's `head_sha` check below holds a reused run to `$SHA` as it holds a dispatched one.

Two proofs at one head dispatched within the same few seconds can both find no run and both dispatch a build.
`scripts/e2e/README.md` therefore dispatches the second proof at a head only once the first e2e run's `head-worker-image` job has printed its build run, which the second then finds and waits on.

The dispatch is one POST to the workflow's dispatches route with `return_run_details=true`.
GitHub answers it with the id of the run it started (GitHub's changelog, "Workflow dispatch API now returns run IDs", 2026-02-19), so after a dispatch the script reads the run it started rather than look for it in a list.
The POST goes through `.github/scripts/gh-read.sh#gh_wait_reset` once, as the dispatch of ci.yaml in `.github/workflows/main-bypass-check.yaml#bypass-check` does.
That helper waits out a spent API budget and never repeats a call GitHub answered.
A retry ladder would send the POST again after a refusal, and a dispatch GitHub took but whose answer was lost would then start a second build.
So when the POST fails, the script cannot confirm the dispatch: GitHub may have taken it and lost its answer.
The script passes gh's error on, says that it cannot confirm the dispatch, and exits 1.
Each read of the run, like each read of the list, goes through `.github/scripts/gh-read.sh#gh_read`, whose ladder reads it again after a refusal such as a 502.

The run's `head_sha` is checked at its first read, the reused run's as the dispatched run's.
The dispatch builds the branch's head at the moment GitHub takes it, and a push to the branch after the e2e run started makes that another commit than the proof checks out (`github.sha`).
The script then fails, naming both commits, and the remedy is a new dispatch of e2e.yaml at the new head.
The dispatched run is left to build the new head.

A dispatch made with a job's GITHUB_TOKEN starts a run, unlike most events that token causes (docs.github.com, "Triggering a workflow from a workflow").
`actions: write` is the scope the dispatch needs, and only this job holds it.
It runs one script of the branch's `.github/scripts` and builds and runs nothing else.
That script reads nothing of the tree outside `.github/scripts`, so a sparse checkout of `.github` is the whole checkout the job needs.
The proof job runs the branch's scripts, the binaries it builds and a kind cluster, so it keeps the workflow's `contents: read`, names no token in any step, and its checkout persists none.

The step's limit is 42 minutes, set while the script waited for the whole run: worker-image.yaml's build job allows 30 and its attest job 10, which left 2 for runners when both jobs ran to their limits.
The script now waits for the build job alone, so the limit leaves 12 for runners.
A reused run was dispatched before the step started, so waiting on it takes no longer than waiting on a run the step dispatches.
The dispatch that captured .github/scripts/testdata/dispatch-worker-image, run 47550988866, had completed when it was read 19 minutes after it was dispatched (17:59Z and 18:18Z on 2026-12-05).
The job's 45 minutes add the checkout's 3.
The job runs on ubuntu-24.04-arm, as the select job does, since it builds nothing and waits on GitHub's API.

The build job's concurrency group is the built commit on a dispatch and on `release.yaml`'s calls (`.github/workflows/worker-image.yaml#concurrency`), so a dispatch at a commit another run is building waits for that build.
A kind proof dispatched on main is such a dispatch beside `release.yaml`'s build of main's head, and the build job's comment says how the two end.

