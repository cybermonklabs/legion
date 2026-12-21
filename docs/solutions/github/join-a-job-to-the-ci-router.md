---
title: "Join a Test to CI: Make It a Bazel Test Target"
category: github
tags:
  - github-actions
  - bazel
  - ci
  - merge-queue
date: 2026-10-27
status: active
module: ci
related_issues: []
symptoms:
  - "a new test never runs in CI"
  - "a test runs in CI on the wrong machine"
---

# Join a Test to CI: Make It a Bazel Test Target

`.github/workflows/ci.yaml` (name `CI`) is the one workflow every pull request and every
merge-queue group runs, and the bypass check dispatches. No list in it names a test, and no path
filter picks a job: its `targets` job asks the Bazel graph which tests to run, on a pull request
the tests the change reaches whose timeout is short or moderate and that are not tagged
`external`, and on a merge group every test, which Bazel's test cache answers where the test's
inputs did not change, and splits each machine class across the legs of that class's test job
([graph selection](../../../.github/ci-notes/ci-job-targets.md#graph-selection-and-partitioning)).
So a test joins CI by being a Bazel test target, and by nothing else.

## What a test needs

1. A test target. Gazelle writes the Go targets (`bazel run //:gazelle`); the Bun and shell
   macros (`bazel/bun/defs.bzl`, `bazel/sh/defs.bzl`) write the others. `bazel/test-inventory.sh`,
   which `.github/scripts/graph-checks.sh` runs once in each run that selects tests, fails while a
   tracked test file is in no test target.
2. Its inputs as Bazel inputs: every file it reads in its `srcs`, `data` or `deps`. The graph
   reaches a test only through what its target declares, so a change to a file the test reads but
   does not declare does not run it.
3. Its machine class, as a tag: `x86_64` for a test that needs an x86_64 runner, `browser` for one
   that runs in the browser image; a test with neither runs on arm64. The class picks the job:
   `test-arm64`, `test-x86_64` or `test-browser`.
4. The attributes and tags that change where or when it runs:
   - its `timeout`, or the one its `size` implies, and `external`: a pull request runs a reached
     test only where its timeout is short or moderate and it is not `external` (which
     `requires-network` adds, and `no-sandbox` or `local` without `cacheable`); the merge group,
     the train and the daily run run the others
     ([the pull-request selection](../../../.github/ci-notes/ci-job-targets.md#the-pull-request-selection)).
     A run's `ci-targets` artifact holds `pr-left-out.json`, each reached test the pull request
     left out and why.
   - `merge-group-excluded`: left out of merge groups, authorized trains and full dispatches of main, but retained on pull requests, scheduled full and applicable named dispatches; the Lean deep runs use this tag.
   - `exclusive`: Bazel runs it alone on its runner.
   - `ci-inner`: an inner test, which only its wrapper runs.
   - `release-comparison`: run on the release route, which a release dispatches.
   - `e2e-lane:<l>`, `e2e-shard:<n>` and `e2e-project:<p>`: a browser test's rows, which `ci-ok`'s
     row accounting reads.
5. Its environment through Bazel: a test that reads history declares
   `env_inherit = ["LEGION_BASE_SHA"]`. The job's server addresses reach only an `external` test,
   or a service owner that names the server in `job_services`, through the `env_inherit` its
   macro adds (`bazel/go/services.bzl`, `JOB_URLS`). The leg's runtime.bazelrc
   (`.github/scripts/ci-leg.sh`, its `service` step) keys no job service: a test that reads one
   must be `external`. A container job's own container (test-browser's image and options) keys
   every test of that job.
6. A row in the times table, `.github/ci/test-times.json`, which packs the legs by each test's
   measured time. A test with no row still runs: it is packed at the 90th percentile of the
   measured tests its job selected (or of the whole table's, or at 60 s), and the `targets` job names it in
   a notice ([partitioning and measurements](../../../.github/ci-notes/ci-job-targets.md#graph-selection-and-partitioning)).
   `bazel run //tools/bazelci/cmd/test-times -- table` writes a fresh table from a run's leg
   artifacts and its `ci-targets` manifest, both downloaded into one directory per run
   (`gh run download <run> -p 'bazel-bep-*' -p ci-targets -D <artifacts>/<run>`).
   `bazel run //tools/bazelci/cmd/test-times -- supplement --runs <ids> --artifacts <dir>` folds
   later runs of any event, downloaded the same way, into the committed table: the tests they
   executed get new rows, rows they did not measure keep their old measurement, and
   `supplemental_heads` names those runs. Both commands also read the run's API object in the
   same directory (`gh api repos/{owner}/{repo}/actions/runs/<run> > <artifacts>/<run>/run.json`).
7. Its timeout. A test whose call gives no `timeout` (and no `size`) runs under `short`, 60 s,
   and fails by name as a Bazel TIMEOUT past it (`bazel/timeouts.bzl`). A test that needs more
   gives the shortest category whose seconds, less testwait's 30 s margin, hold twice its longest
   run in CI, with a comment on that line that says why: `timeout = "moderate",  # <why>`
   (`.github/scripts/ci-targets/timeout_regen.py` writes it from CI runs). On a pull request the
   `targets` job fails a test whose timeout rose without such a comment
   ([test timeouts](../../../.github/ci-notes/ci-job-targets.md#test-timeouts)).

## What a test does not need

No edit of `ci.yaml`: no job, no filter and no list. `ci-ok` judges every job's result and the
browser rows ([the verdict](../../../.github/ci-notes/ci-job-targets.md#the-selection-and-the-verdict)).

## Prevention

- Run the test through Bazel before you push: `bazel test --config=ci <label>`.
- Run `bazel/test-inventory.sh`.
