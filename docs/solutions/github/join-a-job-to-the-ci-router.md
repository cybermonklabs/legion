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
  - "the targets job refuses the partition, naming a test the times table holds no row for"
---

# Join a Test to CI: Make It a Bazel Test Target

`.github/workflows/ci.yaml` (name `CI`) is the one workflow every pull request and every
merge-queue group runs, and the bypass check dispatches. No list in it names a test, and no path
filter picks a job: its `targets` job asks the Bazel graph which tests the change reaches and
splits each machine class across the legs of that class's test job
([graph selection](../../../.github/ci-notes/ci-job-targets.md#graph-selection-and-partitioning)). So a test joins
CI by being a Bazel test target, and by nothing else.

This page held the guide to the earlier router: the `changes` job's path filters, its job classes
and each job's gate. That job is gone, and every place the guide listed went with it.

## What a test needs

1. A test target. Gazelle writes the Go targets (`bazel run //:gazelle`); the Bun and shell
   macros (`bazel/bun/defs.bzl`, `bazel/sh/defs.bzl`) write the others. `bazel/test-inventory.sh`,
   which the `targets` job runs, fails while a tracked test file is in no test target.
2. Its inputs as Bazel inputs: every file it reads in its `srcs`, `data` or `deps`. The graph
   reaches a test only through what its target declares, so a change to a file the test reads but
   does not declare does not run it.
3. Its machine class, as a tag: `x86_64` for a test that needs an x86_64 runner, `browser` for one
   that runs in the browser image; a test with neither runs on arm64. The class picks the job:
   `test-arm64`, `test-x86_64` or `test-browser`.
4. The tags that change where or when it runs:
   - `slow`: a measured slow test runs on merge groups, the daily run and dispatches, not pull
     requests. Its pull-request p90, read from pull-request runs before that placement, is above
     600 s. The placement is not tied to a fix issue or an issue's state. The change that adds
     the tag sets its row's `slow` to true in the times table, with that evidence. A change to the
     placement removes the tag and sets `slow` to false together. After the first table,
     `test-times` preserves each placement and its evidence; measurement does not change it.
     A step of `targets` refuses a tag without its table placement, a table placement without its
     tag, and a placement without its evidence.
   - `merge-group-placement`: left out of pull requests, and run on merge groups, the daily run and
     dispatches, with no measured slow placement in the table: the work that ran only in the
     merge group before the graph chose CI's work, which keeps that place (the two
     dispatch-two-builds jobs' tests and the worker image's build). It is no hold, and a test
     carries it or `slow`, never both.
   - `native-envoy-go`: left out of every run, because the retained native `envoy-go-legs` or
     `envoy-go-race-docs` job runs every test of the target; the change that moves that job's
     tests to Bazel takes the tag off with the job.
   - `merge-group-excluded`: left out of merge groups, authorized trains and full dispatches of main, but retained on pull requests, scheduled full and applicable named dispatches; ask-card uses this tag.
   - `exclusive`: Bazel runs it alone on its runner.
   - `ci-inner`: an inner test, which only its wrapper runs.
   - `release-comparison`: run on the release route, which a release dispatches.
   - `daily-compare`: run a second time on the daily run with every cache read off, and compared.
   - `e2e-lane:<l>`, `e2e-shard:<n>` and `e2e-project:<p>`: a browser test's rows, which `ci-ok`'s
     row accounting reads.
5. Its environment through Bazel: a test that reads history declares
   `env_inherit = ["LEGION_BASE_SHA"]`, and the services' addresses reach a test through the leg's
   runtime.bazelrc (`.github/scripts/ci-leg.sh`, its `service` step).
6. A row in the times table, `.github/ci/test-times.json`, once that table is committed: the
   partition then refuses, by name, a test the table holds no row for. Until it is, the legs take
   the sorted labels in turn ([partitioning and measurements](../../../.github/ci-notes/ci-job-targets.md#graph-selection-and-partitioning)).

## Listing the holds at a head

The graph's holds and the table's name the same tests ([holds and placements](../../../.github/ci-notes/ci-job-targets.md#holds-and-placements)):

    bazel query 'attr(tags, "\bslow\b", tests(//...))'
    jq -r '.targets | to_entries[] | select(.value.slow == true) | .key' .github/ci/test-times.json

## What a test does not need

No edit of `ci.yaml`: no job, no filter and no list. `ci-ok` judges every job's result and the
browser rows ([the verdict](../../../.github/ci-notes/ci-job-targets.md#the-selection-and-the-verdict)).

## Prevention

- Run the test through Bazel before you push: `bazel test --config=ci <label>`.
- Run `bazel/test-inventory.sh`.
