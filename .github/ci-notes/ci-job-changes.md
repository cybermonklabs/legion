# Notes for the changes job

Derivations of `.github/workflows/ci.yaml#changes`.
A value's own arithmetic stays beside the value.

[Source context for “What the changes job does: the image copy and the shard plan” copied from ci.md](ci.md#what-the-changes-job-does-the-image-copy-and-the-shard-plan)
[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)
[Source context for “A dispatch that names a previous build” copied from ci.md](ci.md#a-dispatch-that-names-a-previous-build)
[Source context for “Why a dispatched run off main reports under names of its own” copied from ci.md](ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own)
[Source context for “The plan places each shard label by its cold seconds” copied from ci.md](ci.md#what-the-changes-job-does-the-image-copy-and-the-shard-plan)

## What the changes job does: the image copy and the shard plan

`changes` is the run's first job, on arm64, and every shard, browser and lint job needs it.
It copies every row of `.github/ci-images.yaml` that ghcr.io/cybermonklabs/legion/ci does not hold, and every tool asset of `.github/ci-tools.yaml` (#what-the-changes-job-copies-and-why-the-order-is-the-point).
A fork's run skips the copy, since GitHub gives it no `packages: write`.
Then it runs `bazel run //tools/bazelci/cmd/bazel-shards -- plan` over `.github/ci/configurations.json`, with 6 x86-64 and 5 arm64 shard entries (#the-plan-places-each-shard-label-by-its-cold-seconds says why five), and writes `$RUNNER_TEMP/shard-plan.json` and its label files.
`changes` copies images and runs Bazel's queries, so the architecture reaches nothing it computes, and it runs on arm64 (.github/ci-notes/ci.md#why-a-job-runs-on-arm64-when-nothing-it-runs-depends-on-the-architecture).

The configuration file holds one configuration for each distinct set of flags: its runner architecture, its job (shard, browser or lint), its command (`test`, or `build` for targets that only compile), its startup flags and flags, and the target patterns of the units it was made from.
The package doc of `tools/bazelci/cmd/bazel-shards` says what each field is.
`tools/bazelci/configurations` is the one reader and schema for both `bazel-shards` and `bazel-tags`.
`plan` queries each nonempty configuration and places each architecture's shard labels over that architecture's shard entries by their cold seconds, longest first (#the-plan-places-each-shard-label-by-its-cold-seconds); each browser configuration goes whole to its browser job, and the lint configurations to the lint job.
No step reads what the change touched.
Merge groups, full dispatches and schedules request every required target, while ordinary pull requests omit the sixteen held-back slow suites unless a lane enables one, and no pull request's plan, an approved one's included, requests the worker image's targets (.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).
`--event-name` and `--event-path` carry only that membership policy; each requested target keeps its configuration's flags, tagged filter and environment in every event, so its cache key does not change with the policy.
The base script runs first, and its answer reaches the plan as `--base` (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
The changes job also classifies the move-registry check as `merged-range` for a merge group and for a dispatch of main, and `head` for every other run, and passes that normalized value as `--registry-mode`.
Only the registry check's dedicated configuration forwards REGISTRY_MODE and REGISTRY_HEAD_SHA, so this classification changes no other target's key.
A dispatch's `two-builds-previous` reaches the plan as the flag of the same name (#a-dispatch-that-names-a-previous-build).

`changes` uploads the plan and its label files as the artifact `shard-plan`, kept 30 days, which every job of the plan downloads, and writes each matrix's entries (`entry`, `architecture`, `runs_on`) as its outputs `shard`, `browser` and `lint`.

The plan prints the time each query took and their sum.
The earlier 49-configuration plan took 156 s on two shared CPUs, 2 to 5 s per query, with the registry's varying inputs confined to its own query.
The step keeps its 15-minute bound.
The job's 35 minutes hold the copy's 25, which the job that made the copy before held for it, and the plan.

## The plan places each shard label by its cold seconds

`plan --cold-seconds .github/ci/cold-seconds.tsv` reads the cold Bazel seconds of each (configuration, label): the seconds the label adds to its entry's Bazel commands in a run that reads no cache.
It places each architecture's shard labels over that architecture's entries longest processing time first: it takes the (configuration, label) items by their seconds, the most first, then by label, then by configuration, and gives each to the entry with the fewest seconds so far, the lowest-numbered one where several tie.
A label with no row costs its configuration's median row, or its architecture's where the configuration has none, and the plan prints how many labels have no row.
It prints each entry's predicted cold Bazel seconds, its labels' seconds summed, in its log and, through `--summary "$GITHUB_STEP_SUMMARY"`, in the changes job's summary.
The plan file holds none of these seconds, since `tools/bazelci/cmd/bazel-replay` reads it with no unknown field allowed.
The configurations, the manual rule, the browser and lint entries, the label files and the counts are as before.
The package doc of `tools/bazelci/cmd/bazel-shards` gives the file's shape and what the plan refuses in it.

The contiguous split it replaces gave each entry one stretch of the sorted labels, whatever they cost.
In run 47736009707, which read no cache (#7520's head `4e46160e`), `shard (arm64-3)` was cancelled at 65.00 minutes and `shard (x86-64-4)` at 60.78, past the 60 minutes of a shard job (ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries), while `shard (x86-64-3)` took 18.15 and `shard (arm64-1)` 13.95.
Longest processing time first keeps the largest entry within 4/3 - 1/(3m) of the best placement over m entries (Graham's bound), and `tools/bazelci/cmd/bazel-shards/plan_test.go#TestPlaceIsWithinTheLPTBound` holds the plan to it.

The file was read from recorded runs alone, with no run started for it: the job logs of run 47736009707, and #6877's runs 47738906071 and 47651077500 for what that run did not time.
That run's `shard-plan` artifact is gone, so its labels were rebuilt from the configurations and BUILD files at `4e46160e`: 835 (configuration, label) pairs, whose count in each configuration and each entry, and whose groups in each entry, are the ones the run's `changes` log printed.
Each configuration group of a job is one Bazel command, and its `Elapsed time` is the group's cold seconds:
- A group's Elapsed time is shared over its labels in proportion to their test seconds, the `in <s>s` of each test summary row.
  A build group's labels, which have no row, and a row of 0.0 s each take an equal share, the Elapsed time over the number of labels sharing it, and the rest goes by test seconds.
- A label with no time in run 47736009707 (its job's log is gone, or its group failed analysis) takes its #6877 test seconds times its configuration's ratio.
- A FAILED or TIMEOUT row of run 47736009707 with a passing #6877 time takes that passing time times its configuration's ratio, and leaves its group's Elapsed time to the group's other rows; one with no passing time keeps its own row.
- A configuration's ratio is the Elapsed times of its groups in run 47736009707 that kept every label's own row, over those groups' test seconds, where those test seconds reach 60; else its architecture's, pooled the same way over every such group of the architecture's configurations.
  Below 60 test seconds a command's own few seconds outweigh its tests: arm64-timeout-600's two groups ran 0.3 test seconds in 10.8 s of Elapsed time, a ratio of 36.
  Three configurations that needed a ratio had their own: arm64-envoy 0.973 (172.8 s over 177.7 s), arm64-timeout-360 1.068 (112.1 over 105.0) and x86-64-timeout-600 0.469 (111.6 over 238.0).
  The others took their architecture's: x86-64 0.798 (8,903.3 over 11,161.0) and arm64 0.720 (2,146.7 over 2,980.7).
- A label with no time in either run has no row.

That gave 819 rows: 377 shares of a group's Elapsed time by test seconds, 17 equal shares of the three `x86-64-build` groups, 392 #6877 times of labels the run did not time, and 33 passing #6877 times of rows that failed in the run.
Six of those labels are gone since: `//.github/scripts:check_workflow_secrets`, `//bazel:bazel_select_test` (11.7 s, with the path-filter selector), and the four airlock targets that the `arm64-formal-models` configuration replaced (`proxyrules_airlock_test`, `proxyrules_fuzz_test`, `airlock_model` and `airlock-lean_steps`, 99.8 s in all), so their rows are gone.
The five targets of `arm64-formal-models` take the times of the steps they replace in main's run 47727114855 (#7284's formal-models jobs): `airlock_ci_test` 157.0 s, `fixture_ci_test` 17.0, `fixture_sim_test` 3.0 and `validate_test` 1.0, the step times' resolution; `formal-models_steps` takes 0.4, the median of the other 48 steps targets' rows.
So the file holds 818 rows, and the arm64 labels cost 66.9 s more than in the prediction below, which was read before the formal models became targets and the selector test left: about 13 s more on each of five arm64 entries.
The 16 labels with no time in either run cost their configuration's median: eight of the `arm64` group that failed analysis in `shard (arm64-1)`, which #6877's head did not define (`//.github/actions/setup-bazel:remote_cache_test`, `//.github/ci/jobs:proof_sdk_offline_test`, `//.github/ci/jobs:tool_fallback_arm_test`, `//.github/scripts:check_workflow_secrets_test`, gone since with the checker, `//.github/scripts:dispatch_browser_report_test`, `//.github/scripts:dispatch_browser_target_test`, `//bazel/bun:tool_row_test`, `//bazel/dispatch:source_digest_mismatch_test`), `//packages/envoy/infra:provider_schema_test` of arm64-race-1800, also new since #6877, and seven of arm64-envoy that no #6877 summary read lists (`proxyrulestest_test`, `backends_listing_test` and `secretstoretest_test` under `packages/envoy/internal/cipher`; `seed-issue-shape_test`, `githubapptest_test`, `independent_test` and `specgraphtest_test` under `packages/envoy/internal/dispatch`).
Thirteen groups, 1,735.5 s of Elapsed time, gave it to no label: the browser groups of `alone`, `multiprocess` and `visual`, `x86-64-browser-full`, `x86-64-two-builds-browser`, `x86-64-heldport-image`, `x86-64-smoke` and `x86-64-smoke-image`, and arm64-4's `arm64-envoy-stacks` and arm64-1's `arm64-base`, each of whose rows failed and passed in #6877; and the three that failed analysis, arm64-1's `arm64` and `arm64-timeout-900` and arm64-4's `arm64-forced-order`.
A label added later costs its configuration's median until a cold run's logs give it a row, by the same method.

What it predicts for a run with no cache, with the plan's own placement over this commit's configurations and the run's labels (the 835, less `//.github/scripts:check_workflow_secrets` and its test, which are gone, and with `//scripts:typecheck_guide_layout`, which the `arm64` configuration now names: 834 labels, 16 with no row), each entry taking 2.5 minutes before its first group (1.49 to 2.53 in run 47736009707) and then its Bazel seconds:

| Entries | Bazel seconds of each | Predicted minutes of each |
| --- | ---: | ---: |
| 6 x86-64 | 2,450.6 to 2,450.7 | 43.3 |
| 4 arm64 | 3,490.4 | 60.7 |
| 5 arm64, as ci.yaml plans | 2,792.3 to 2,792.4 | 49.0 |
| `alone`, `multiprocess`, `embedder`, `visual` | 125.2, 109.8, 427.7, 98.4 | 4.6, 4.3, 9.6, 4.1 |
| `lint` (45-minute limit) | 1,253.8 | 23.4 |

The `lint` row counts `//.github/scripts:go_release_notices` at 521.0 s, its share of a group in which it timed out at 900 s; with `-trimpath` and no build cache it can hit, it took 1,095.4 s in run 47846105895, whose lint job took 28 minutes 18 seconds (ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries).

Four arm64 entries do not fit: the arm64 labels' cold seconds sum to 13,961.6, and four entries of 57.5 minutes of Bazel hold 13,800.
So ci.yaml plans five, the architect's decision (dispatch://INFRA-7803/comment/46fe27c6-5662-4320-8c9d-6db773883851); a seventh x86-64 entry would make a merge-group run 24 jobs, R9's whole limit.
With five, a pull-request run gives at most 22 jobs a runner (`changes`, 11 shards, 4 browser, `lint`, `browser-report`, `priority-conflicts`, `changelog-fragments`, `pr-title` and `ci-ok`), and a merge-group run at most 23 (no `changelog-fragments`; `private-names` and `cancel-started`), as each job's `if:` gives.
The cache upload after Bazel is not in the prediction, and `timeout-minutes` counts it: in run 47736009707 it took 0.57 to 21.28 minutes for 0.45 to 9.43 GB, under the old placement.
With the upload its entry had in that run added, `x86-64-1` (21.28) and `x86-64-5` (19.21) would pass 60 minutes, at 64.6 and 62.6; the 34.6 GB the six x86-64 entries uploaded, spread evenly, is about 13 minutes each.
At five arm64 entries, `arm64-1` with its 2.64 ends at 51.7 and `arm64-4` with its 7.31 at 56.4; the logs of arm64-2 and arm64-3 are gone and no arm64-5 ran, so their uploads are not known.
`c-bucket-down`'s second run reads each entry's whole job time, upload included, against this prediction.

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
other. The job hands it on as `ref_is_main`.
