# Notes for the changes job

Derivations of `.github/workflows/ci.yaml#changes`.
A value's own arithmetic stays beside the value.

[Source context for “What the changes job does: the image copy and the shard plan” copied from ci.md](ci.md#what-the-changes-job-does-the-image-copy-and-the-shard-plan)
[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)
[Source context for “A dispatch that names a previous build” copied from ci.md](ci.md#a-dispatch-that-names-a-previous-build)
[Source context for “Why a dispatched run off main reports under names of its own” copied from ci.md](ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own)

## What the changes job does: the image copy and the shard plan

`changes` is the run's first job, on arm64, and every shard, browser and lint job needs it.
It copies every row of `.github/ci-images.yaml` that ghcr.io/cybermonklabs/legion/ci does not hold, and every tool asset of `.github/ci-tools.yaml` (#what-the-changes-job-copies-and-why-the-order-is-the-point).
A fork's run skips the copy, since GitHub gives it no `packages: write`.
Then it runs `bazel run //tools/bazelci/cmd/bazel-shards -- plan` over `.github/ci/configurations.json`, with 6 x86-64 and 4 arm64 shard entries, and writes `$RUNNER_TEMP/shard-plan.json` and its label files.
`changes` copies images and runs Bazel's queries, so the architecture reaches nothing it computes, and it runs on arm64 (.github/ci-notes/ci.md#why-a-job-runs-on-arm64-when-nothing-it-runs-depends-on-the-architecture).

The configuration file holds one configuration for each distinct set of flags: its runner architecture, its job (shard, browser or lint), its command (`test`, or `build` for targets that only compile), its startup flags and flags, and the target patterns of the units it was made from.
The package doc of `tools/bazelci/cmd/bazel-shards` says what each field is.
`tools/bazelci/configurations` is the one reader and schema for both `bazel-shards` and `bazel-tags`.
`plan` queries each nonempty configuration, sorts each architecture's labels and splits them over that architecture's shard entries in contiguous runs; each browser configuration goes whole to its browser job, and the lint configurations to the lint job.
No step reads what the change touched.
Merge groups, full dispatches and schedules request every required target, while ordinary pull requests omit the sixteen held-back slow suites unless a lane enables one (.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).
`--event-name` and `--event-path` carry only that membership policy; each requested target keeps its configuration's flags, tagged filter and environment in every event, so its cache key does not change with the policy.
The base script runs first, and its answer reaches the plan as `--base` (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
The changes job also classifies the move-registry check as `merged-range` only for a dispatch of main, and `head` for every other run, merge groups included, and passes that normalized value as `--registry-mode`.
Only the registry check's dedicated configuration forwards REGISTRY_MODE and REGISTRY_HEAD_SHA, so this classification changes no other target's key.
A dispatch's `two-builds-previous` reaches the plan as the flag of the same name (#a-dispatch-that-names-a-previous-build).

`changes` uploads the plan and its label files as the artifact `shard-plan`, kept 30 days, which every job of the plan downloads, and writes each matrix's entries (`entry`, `architecture`, `runs_on`) as its outputs `shard`, `browser` and `lint`.

The plan prints the time each query took and their sum.
The earlier 49-configuration plan took 156 s on two shared CPUs, 2 to 5 s per query, with the registry's varying inputs confined to its own query.
The step keeps its 15-minute bound.
The job's 35 minutes hold the copy's 25, which the job that made the copy before held for it, and the plan.

## The router: every check a pull request or the merge queue runs

Job: `changes`
Jobs started: 1
Runner: arm64
What it does: the image copy and the shard plan (#what-the-changes-job-does-the-image-copy-and-the-shard-plan)

## A dispatch that names a previous build

Its `changes` checkout takes main's history and the release tags (`fetch-depth: 0`), which `bazel-shards plan --two-builds-previous` reads: the plan refuses a name that is no commit of the checkout, a commit outside the history of the checked-out commit and one older than legion-envoy-v30.11.0, the oldest either two-build test can run as the earlier side, then downloads GitHub's archive of the commit once and writes the commit and the archive's SHA-256 into the plan.
Without an override, a plan with `dispatch_admission` records the commit and digest of the checkout's previous-build pin instead.

## What the changes job copies, and why the order is the point

`changes` copies each upstream row .github/ci-images.yaml names that the package does not hold into ghcr.io/cybermonklabs/legion/ci (.github/scripts/mirror-ci-images.sh), and fills the copy of every tool asset of .github/ci-tools.yaml (.github/scripts/mirror-ci-tools.sh), under one login.
The order is the point: every shard, browser and lint job needs `changes`, so the copy for this change lands before any service, test image or tool fetch reads the package, and `//.github/scripts:check_ci_images_package`, a target of an arm64 shard, reads the package after it.
It runs on a pull request, a merge group and a dispatch, which is every event that can bring a new row in, and skips a fork's run, which gets no `packages: write`.

## Why the changes job holds packages write

`packages: write` is the ghcr.io push, which is `crane copy` for an image row and the registry API call .github/scripts/mirror-ci-tools.sh makes for a tool row, and `contents: read` the checkout.

## Why a dispatched run off main reports under names of its own

The changes job's step "Read whether
this run's ref is exactly refs/heads/main" runs `[ "$GITHUB_REF" = refs/heads/main ]`, whose `=`
is case-sensitive, and writes is_main=true for exactly that ref and is_main=false for every
other; the job hands it on as the output `ref_is_main`.
