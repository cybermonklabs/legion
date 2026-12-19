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
  - "a slow test holds up every pull request"
---

# Join a Test to CI: Make It a Bazel Test Target

`.github/workflows/ci.yaml` (name `CI`) is the one workflow every pull request and every
merge-queue group runs, and the bypass check dispatches. No list in it names a test, and no path
filter picks a job: its `targets` job asks the Bazel graph which tests to run, the tests the change
reaches on a pull request and every test on a merge group, and splits each machine class across
the legs of that class's test job
([graph selection](../../../.github/ci-notes/ci-job-targets.md#graph-selection-and-partitioning)). So a test joins
CI by being a Bazel test target, and by nothing else.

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
4. The tags that change where or when it runs:
   - `slow`: left out of pull requests, and run on merge groups, the daily run and dispatches.
     A test carries it only when it runs longer than 600 s uncached, as measured, for example, by
     its row's `uncached_seconds` in the times table, `.github/ci/test-times.json`. No step holds
     the tag to the table, and the table places no test. The placement is not tied to a fix issue
     or an issue's state.
   - `merge-group-placement`: left out of pull requests, and run on merge groups, the daily run and
     dispatches, whatever its measured time: work that ran only in the merge group before the
     graph chose CI's work and keeps that place, such as the full browser shards, the
     dispatch-two-builds tests and the worker image's build. A test that carries it needs no
     `slow`.
   - `merge-group-excluded`: left out of merge groups, authorized trains and full dispatches of main, but retained on pull requests, scheduled full and applicable named dispatches; ask-card uses this tag.
   - `exclusive`: Bazel runs it alone on its runner.
   - `ci-inner`: an inner test, which only its wrapper runs.
   - `release-comparison`: run on the release route, which a release dispatches.
   - `e2e-lane:<l>`, `e2e-shard:<n>` and `e2e-project:<p>`: a browser test's rows, which `ci-ok`'s
     row accounting reads.
5. Its environment through Bazel: a test that reads history declares
   `env_inherit = ["LEGION_CHANGE_RANGE_FILE"]` and reads the change base from that file when it
   runs (`bazel/sh/checkout.sh` does it for a step or a harness in the checkout), since a per-run
   value in the environment would be in its action key. The job's server addresses reach only an
   `external` test, or a service owner that names the server in `job_services`, through the
   `env_inherit` its macro adds (`bazel/go/services.bzl`, `JOB_URLS`). The leg's runtime.bazelrc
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
7. Its timeout. A test whose call gives no `timeout` (and no `size`) runs under `short`, 60 s,
   and fails by name as a Bazel TIMEOUT past it (`bazel/timeouts.bzl`). A test that needs more
   gives the shortest category that holds twice its longest passing run, with a comment on that
   line that says why: `timeout = "moderate",  # <why>`. On a pull request the `targets` job
   fails a test whose timeout rose without such a comment
   ([test timeouts](../../../.github/ci-notes/ci-job-targets.md#test-timeouts)).

## Listing the slow tests at a head

The tests tagged `slow`, then the tests the table measures above 600 s, the only ones that may
carry the tag ([slow tests and placements](../../../.github/ci-notes/ci-job-targets.md#slow-tests-and-placements)):

    bazel query 'attr(tags, "\bslow\b", tests(//...))'
    jq -r '.targets | to_entries[] | select(.value.uncached_seconds > 600) | .key' .github/ci/test-times.json

## What a test does not need

No edit of `ci.yaml`: no job, no filter and no list. `ci-ok` judges every job's result and the
browser rows ([the verdict](../../../.github/ci-notes/ci-job-targets.md#the-selection-and-the-verdict)).

## Prevention

- Run the test through Bazel before you push: `bazel test --config=ci <label>`.
- Run `bazel/test-inventory.sh`.
