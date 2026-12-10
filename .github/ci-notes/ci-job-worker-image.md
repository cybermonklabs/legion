# Notes for the worker-image job

The derivations and the history of the `.github/workflows/ci.yaml#worker-image` job, of
`.github/workflows/worker-image.yaml`, and of the `.github/workflows/e2e.yaml#head-worker-image`
job, which dispatches that workflow, each of which points into this file. Each `# why:` line of
those names the section below that holds the derivation or the record its job or step rests on.
A value's own arithmetic stays beside the value.

## Why the job runs on merge groups only

The job builds `packages/daemon/docker/worker.Dockerfile` on the first attempt of a merge group
whose change reaches its Bazel unit, on the scheduled daily run, and on a manual dispatch that
explicitly asks for a full run with `every-job: true` or `audit: true`.
Of the runs that select jobs by what changed, merge groups alone build it: a pull request, an
approval run and a dispatch that asks for no full run skip it.
The Dockerfile's final step runs `legion probe-image`, so a successful build has probed the image.
The job needs `changes` alone and no work job waits for it; only `ci-ok` needs its result.

The `worker_image` output holds that event policy in one place: true on a merge group whose change
reaches the unit, on the daily schedule, and on a manual run with `every-job: true` or
`audit: true`.
The two-build and formal-model dispatches, which each run one job alone, leave it false.
The job's `if:` reads that output and the re-run guard every job carries,
`(github.event_name != 'merge_group' || github.run_attempt == '1')`, and holds no event term of
its own.
So ci-ok reads the job as selected by that output alone (its `selected_by` class), and requires
the job's success on every run that selects it, the schedule and the manual audit among them.

The schedule and the manual audit build the worker target because its actions can be read from
the remote cache, as other CI targets' can.
The audit cleans synchronously before each Bazel invocation, reads no cached result, and compares
its collected test results in the job (.github/ci-notes/ci-caches.md#the-daily-audit-run).
Every CI call passes `ci-ok-changes`, which keeps the build from pushing, recording a digest or
attesting, on the schedule and the full manual runs as on a merge group
([below](#why-a-merge-group-pushes-and-attests-nothing)).
A dispatch of worker-image.yaml and release.yaml's calls publish.

The image target is `//packages/daemon:worker_image`, with the job's step inputs in
`//.github/ci/jobs:worker-image_steps`.
`.github/scripts/check-image-trigger-paths.sh` holds its input list to the build.
`.github/scripts/ci-router-outputs.test.sh` holds the output, the job's `if:` and ci-ok's verdict
on each run: a reached merge group, the schedule and a full manual run build it and ci-ok
requires its success; a pull request, an approval run and a plain dispatch skip it, and so does a
merge group's second attempt.

## Why the image target leaves out daemon test files and testdata

The image target `//packages/daemon:worker_image` holds packages/daemon, packages/envoy and packages/pi-legion by their `context_tree` aggregates, and packages/contracts by its `context_files` filegroup.
`bazel/tree-aggregates.sh` writes the aggregates, and the Go macros of `bazel/go/defs.bzl` declare each Go package's `context_files`.
A package's `context_files` is every file of it but its Go test files and its testdata (`CONTEXT_EXCLUDED`: `**/*_test.go`, `**/testdata/**`).
So a change to only daemon Go test files, or only files under a directory named `testdata`, reaches no target of the job's unit, and its merge group runs no worker-image job.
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
The merge group runs `envoy-smoke` and `merge-window-image` whenever a change selects them, and so builds both on the tree that lands.

`.github/scripts/check-image-trigger-paths.sh` holds the image target's data to the context.
Its forward check refuses data that miss a file the context keeps: with the daemon test line gone from the `.dockerignore`, the data would leave out test files the build copies, and the check names one.
Its rule 6 refuses data that hold a file no build reads, for a merge-group trigger the changes job's Bazel answer selects as for a pull request, outside a directory a COPY reads.
It passes the worker-image job over, since the job runs its image target with Bazel beside its build and so does more than build an image; nothing but `CONTEXT_EXCLUDED` keeps a test file out of the data.
`.github/scripts/check-image-trigger-paths.test.sh` holds both refusals on a miniature of the router's merge-group call, and the data that leave out a test file and a testdata file pass there.

## Why the workflow has build-only and attest-only calls

`release.yaml` calls this workflow twice in one run.
Its build-only call sets `skip_attest`, builds the image and pushes its `sha-` tag.
Its attest-only call sets `attest_digest` to that digest and skips the build.
It attests after the caller's own publish job.
The attest-only call also sets `skip_attest` to its plugin-pair gate, so it attests nothing when the pair did not publish.

`ci.yaml`'s calls and a `workflow_dispatch` run leave both inputs unset and build in one run.
A dispatch pushes and attests too, while a CI call pushes and attests nothing.
The build job runs when `attest_digest` is empty, including `release.yaml`'s build-only call.
`.github/scripts/check-image-trigger-paths.sh` admits this call-mode term.

## Why the workflow declares these permissions

This workflow has no `pull_request` or `merge_group` trigger of its own.
No pull request calls it. `ci.yaml` calls it on a merge group, on its daily run and on an explicit full dispatch, and each of those calls gets this same token.
The legion version tag and the release note run in `release.yaml`'s own `worker_image_release` job.
The release note needs `contents: write`.
The build job's read-only cache reader signs in with `id-token: write` (.github/ci-notes/ci-caches.md#the-remote-cache-reader), and the `attest` job's attestation needs it too; `attestations: write` is the `attest` job's alone, and every CI call skips that job.

A merge group whose change drops that `if:` gets those scopes too.
Its attestation is still refused because its certificate names the queue's branch (`refs/heads/gh-readonly-queue/main/…`), never `refs/heads/main`.
`docs/kubernetes.md`, "Pin by digest, never by tag", gives the verification command.

`actions: read` and `checks: write` are the scopes of the build's ci-ok report for `ci.yaml` calls.
`release.yaml`'s calls grant them too, since GitHub refuses a caller that grants less than this block declares.

## Why a merge group pushes and attests nothing

Every CI call builds its commit and stops without publishing the image.
The build step's `push:`, the Record digest step and the `attest` job each skip on a merge group
and wherever `ci-ok-changes` is set, which only `ci.yaml`'s calls pass.
So the schedule and the full manual CI calls publish no tag, ref or attestation either, and a CI
call's `ref`, `image` and `digest` outputs are empty; the CI caller reads none of them.

Direct calls of worker-image.yaml and release.yaml's calls pass no `ci-ok-changes`, so they push
and attest, release.yaml's build-only and attest-only calls among them.
The workflow keeps `packages: write` for those callers, and GitHub requires its CI caller to
grant the scopes the called workflow declares too.

## Why the build is grouped by commit and never cancelled

Concurrency is job-level rather than workflow-level because this file is a called workflow.
Job-level concurrency behaves identically for its two triggers, `workflow_call` and `workflow_dispatch`.
`BUILT_SHA` is `github.sha`, the commit the build uses and the `sha-` tag names.
That is the commit the CI run tests for `ci.yaml`'s call (a merge group's commit, or main's tip on the daily run) and the triggering commit for `release.yaml`'s call and `workflow_dispatch`.

The build of a call that passes no `ci-ok-changes`, which can publish, runs in the group
`worker-image-<commit>` with `cancel-in-progress: false`: one group per built commit. A run of one
commit shares no group with another commit's, so a pending run of one commit never drops
another's, and no run cancels a build that has started.

A CI call's build, which publishes nothing, runs in a group of its own run and attempt,
`worker-image-ci-<run id>-<run attempt>`, also with `cancel-in-progress: false`, so it meets no
publishing build and no other CI run's build. GitHub keeps one running and one pending run a
group, and a newer run replaces the pending one whatever cancel-in-progress says. Were the daily
run's build in its commit's group, it could keep release.yaml's build of main's tip pending, and
the next run to arrive would replace one of them: release.yaml's worker_image would fail, or the
daily run's required worker-image job would be cancelled and fail ci-ok.
`.github/scripts/ci-router-outputs.test.sh` evaluates the group for each kind of call.

Two publishing runs of one commit do share a group. A dispatch of worker-image.yaml at a commit
another publishing run is building waits for that build, and a manual
`gh workflow run worker-image.yaml` at main's commit can replace release.yaml's pending build.
release.yaml's worker_image then fails, so worker_image_attest and worker_image_release skip and
nothing names an unattested image: that fails closed. Of a release run's two calls only the
build-only one's build enters the group: the attest-only call's build skips on its `if:`, and a
job its `if:` skips enters no job-level group.

## Why the contract-order step keeps its pre-cutover branch

The stamp records the built commit's contract entries in main's merge order.
The Dockerfile's Go stage links it into `legion` (`scripts/daemon-contract-order.sh`).
The Docker build cannot read it because `.dockerignore` leaves out `.git`, so the workflow reads it before the build.
The checkout is one commit deep.
The order needs the built commit's history back to main's first-parent line and main's own history.
The step fetches both without blobs because the script reads commits and trees alone.

On main, the stamp is the order every later build of main extends.
A merge group's commit is stamped in the order main takes it.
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

This repository's current callers select the copy at the commit they build. ci.yaml's call and
release.yaml's two calls name `./.github/workflows/worker-image.yaml`, which GitHub reads
at the caller's commit, and a dispatch of worker-image.yaml runs the file at the ref whose head it
checks out. Each of those builds a commit from after the cutover, so none of them takes the branch.
worker-image.yaml is a public reusable workflow, though: a workflow of another branch or of a fork
can call `cybermonklabs/legion/.github/workflows/worker-image.yaml@<ref>`, and that build checks out
the calling commit, which can be older than the revision it called. For such a build of a commit
from before the cutover, the branch writes the empty stamp that commit's Dockerfile expects. The
step's lines stay as they are: check-image-trigger-paths.sh pins them in BUILD_PLUMBING_STEPS, and
worker-image-contract-order.test.sh runs them, its first case being that branch, so a change that
removes the branch changes both.
The pinning check reads the script as an input computed into the image build.

## Why the build derives the image repository

`.github/scripts/repo-paths.sh` derives the image repository from `$GITHUB_REPOSITORY` rather than a name written in this workflow.
Moving the repository to another owner or name therefore moves the image with it.
The build tags that image and pushes it on every run but a CI call's.
The `attest` job attests its digest.

The build job derives the name because the `attest` job holds `id-token` and `attestations: write`.
That job runs no script at all (`.github/scripts/check-release-credentials.sh`).
It reads the repository from the build's `image` output, or from the caller's `image` input when the build job skipped.
`$GITHUB_ENV` gives later build steps the same `${IMAGE}` they always read.

## Why the builder skips its teardown

The buildx step sets `cleanup: false`, as `.github/scripts/check-action-pins.sh` requires of every buildx step ([the rule's note](ci-job-lint.md#why-every-buildx-step-skips-the-builders-teardown)).
With the default, `cleanup: true`, the action's Post step removes the builder it made (`docker buildx rm`) on a runner GitHub discards when the job ends.
This build measured that teardown.
[Job 145770431233 of run 47550988866](https://github.com/cybermonklabs/legion/actions/runs/47550988866/job/145770431233), a dispatched build on `ubuntu-24.04` with the default, spent 57 s in it: its Post step's `docker buildx rm` ran from 18:10:20.68Z to 18:11:18.05Z.
With `cleanup: false` the builder goes with the runner.

## Why build metadata omits the event payload

`provenance: false` only stops the attestation attaching to the pushed image.
The build action unconditionally logs buildx's `--metadata-file` content (`##[group]Metadata`).
At its `"min"` default, the `buildx.build.provenance` key still carries this job's full GitHub Actions event context.
That includes the whole event payload, a merge group's head commit message among it.
Run 37187574912 confirmed the metadata logging even with `provenance: false` and `DOCKER_BUILD_SUMMARY` unset.

`BUILDX_METADATA_PROVENANCE=disabled` drops that key from the metadata file entirely.
`DOCKER_BUILD_SUMMARY=false` also drops the separate build-summary artifact and page.

## Why only main writes the layer cache

The layer cache is the GitHub Actions cache under the image's own `worker-image` scope.
The Envoy listener's build (`release-envoy-listener.yaml`, the default scope) therefore never replaces its index.
Every build reads it, but only a build on main writes it.
`release.yaml` calls this workflow on main pushes.
Off main, `cache-to` is empty, which passes no `--cache-to`.

A merge group's or a branch's build reads the entries main wrote and writes none.
GitHub never lets a main run restore another branch's entries, so neither can put a layer into the attested release build.
This keeps trusted and untrusted builds from sharing cache writes (BuildKit advisory GHSA-f2v9-hprr-32q3).
Entries off main take room too.
On 2026-10-27 the Actions cache held 10.80 GB of pull-request-scope buildkit entries.

`mode=min` exports only the final image's layers, not every intermediate stage's.
On 2026-10-28 main alone held 10.44 GB, 5.97 GB of it buildkit blobs, mostly this build's `mode=max` export.
That exceeded the repository's limit, so main evicted its own entries.
The Envoy listener measured 136.8 MB a run with `mode=min` against 1.6 GB with `mode=max`.
`ignore-error=true` keeps a failed cache export from failing the build that pushed the image a release pins, since the cache only saves time.

## Why the job builds its image target with Bazel after the build

The build job declares the unit `worker-image/worker-image` (`BAZEL_UNIT`), whose targets are the image target `//packages/daemon:worker_image` and the job's step files `//.github/ci/jobs:worker-image_steps`.
The changes job sets the `worker_image` output from that unit: true when the change reaches either target ([its section](#why-the-job-runs-on-merge-groups-only)).
The image target runs the same build as the build step (the context, the Dockerfile, the platform, the four build arguments) with no output, and its data hold every file the build copies, so the change that reached it is the one the build step built.
The steps "Set up Bazel" and "Build the image target with Bazel" run where `bazel_units` lists the unit; only CI calls pass those units through `ci-ok-changes`, including schedule and full manual calls.
They run after the build step, on the job's builder (`--test_env=HOME`, where setup-buildx-action left it), so the target reads that build's cache, and the unit hands it the build arguments the build step computed (`--test_env`).
The build step stays the image's build: its provenance, metadata and cache settings guard what a release pins.

## Why the build ends with a ci-ok report

Only CI calls pass `ci-ok-changes`, so the report step runs for those calls and skips direct and release calls.
Where this job's result decides the group, it posts the failing ci-ok at once rather than at the end of the run.
`.github/actions/ci-ok-report` describes how.
The router requires every called workflow's job to end with this step, and rule 16 of `check-workflow-files.sh` holds it there.
The build checked out the run's own commit, whose `.github` holds the action, so no second checkout is needed.

## Why the image has a GitHub attestation

The `attest` job stores a GitHub artifact attestation of the digest the build pushed.
A branch dispatch publishes its commit's `sha-` tag too, and a branch can edit this workflow.
A tag alone therefore cannot say which run published an image.
The attestation's Sigstore certificate carries this workflow file's identity, ref and commit and the calling run's repository, ref and commit.
Those come from the run's OIDC token, which no workflow edit can change.
The `gh attestation verify` command in `docs/kubernetes.md`, "Pin by digest, never by tag", accepts only a digest this repository's main attested.

A branch's attestation names the branch, so that command refuses it.
Consumers name this workflow file in that command, so moving the attestation to another workflow breaks every one of them.
A CI call pushes nothing and skips this job.
The [permissions section](#why-the-workflow-declares-these-permissions) covers a change that removes that `if:`.
This statement is GitHub's, separate from the BuildKit provenance the build job keeps off with `provenance: false`.

The job attests this run's own build or, in an attest-only call, the digest `attest_digest` names, which this call did not build.
A build-only call (`skip_attest`) skips it.
Any repository can call this public reusable workflow with any `attest_digest`.
Such an attestation names the caller's repository as its source and is stored there.
The verification command refuses it through `--repo cybermonklabs/legion`, `--cert-identity …/worker-image.yaml@refs/heads/main` and `--source-ref refs/heads/main`.
`release.yaml`'s own attest-only call attests only the digest its build-only call pushed in the same run.
`!cancelled()` lets it run past the build job an attest-only call skips.

The subject's repository is the build job's `image` output, derived with `.github/scripts/repo-paths.sh`.
The `attest` job holds `id-token` and `attestations: write`, so it runs no script of its own to derive the repository.
In an attest-only call the build job skipped and has no output.
The caller passes the `image` its earlier build call reported, and that value wins here.
The job `.github/workflows/release.yaml#worker_image_attest` passes `needs.worker_image.outputs.image`.

## Why a kind proof dispatches the build of its own head first

Four hosted proofs run the worker image of their checkout's own commit, ghcr.io/cybermonklabs/legion-worker:sha-<12 hex of HEAD>, which `scripts/e2e/lib/kind-sandbox.sh#kind_sandbox_worker_image` reads by digest.
They are shared-clone-kind.sh, cache-remake-kind.sh, issue-pod-start-kind.sh, and issue-pod-start-small-kind.sh, which runs issue-pod-start-kind.sh with --small.
Their rows in .github/e2e-scripts.json carry `"head_worker_image": true`.
The last case of .github/scripts/select-e2e-proofs.test.sh holds that list to what scripts/e2e calls: it fails for a script that calls kind_sandbox_worker_image, or execs one that does, and is not on it.

Pull requests do not build this image.
CI's reached merge groups, its scheduled daily run and its explicit full dispatches build it without publishing ([the policy](#why-the-job-runs-on-merge-groups-only) and [publication boundary](#why-a-merge-group-pushes-and-attests-nothing)).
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
[`scripts/e2e/docs/issue-pod-start-kind.md`](../../scripts/e2e/docs/issue-pod-start-kind.md) therefore dispatches the second proof at a head only once the first e2e run's `head-worker-image` job has printed its build run, which the second then finds and waits on.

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

A publishing build's concurrency group is its built commit ([above](#why-the-build-is-grouped-by-commit-and-never-cancelled)), so a dispatch at a commit that another dispatch or `release.yaml` is building waits for that build.
A kind proof dispatched on main is such a dispatch beside `release.yaml`'s build of main's head, and that section says how the two end.

