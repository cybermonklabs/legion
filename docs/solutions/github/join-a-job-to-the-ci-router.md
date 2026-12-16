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
   - `merge-group-placement`: left out of pull requests, and run on merge groups, the daily run and
     dispatches, whatever its measured time: work that ran only in the merge group before the
     graph chose CI's work and keeps that place, such as the full browser shards, the
     dispatch-two-builds tests and the worker image's build.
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
   `env_inherit = ["LEGION_BASE_SHA"]`. The job's server addresses reach only an `external` test,
   or a service owner that names the server in `job_services`, through the `env_inherit` its
   macro adds (`bazel/go/services.bzl`, `JOB_URLS`); the leg's runtime.bazelrc
   (`.github/scripts/ci-leg.sh`, its `service` step) gives every test the services' identities.
6. A row in the times table, the `test-times` artifact, which packs the legs by each test's
   measured time and leaves a test measured above 600 s uncached out of pull requests, unless it
   is tagged `merge-group-excluded`, which no merge group runs; merge
   groups, the daily run and dispatches still run it. A test with no row still runs, on pull
   requests too: it is packed at the 90th percentile of the measured tests its job selected (or of
   the whole table's, or at 60 s), and the `targets` job names it in a notice
   ([test times](../../../.github/ci-notes/ci-job-targets.md#test-times)).
   `.github/workflows/test-times.yaml` writes the artifact on each push to `main`: it reads the
   leg artifacts of the group runs that the artifact has not read (successful merge groups and
   train runs, and main's scheduled runs whatever their result, of which it counts only the tests
   that passed), and merges them into it with the writer `tools/bazelci/cmd/test-times`, which the
   job builds with `go build`. No pull request writes timing data.

## Listing the tests a pull request leaves out for their time

The tests the newest `test-times` artifact measures above 600 s uncached, less those tagged
`merge-group-excluded`, which stay on the pull request whatever their time
([slow tests and placements](../../../.github/ci-notes/ci-job-targets.md#slow-tests-and-placements)):

    id=$(gh run list -R cybermonklabs/legion -w test-times.yaml -b main -s success -L 1 --json databaseId --jq '.[0].databaseId')
    dir=$(mktemp -d)
    gh run download "$id" -R cybermonklabs/legion -n test-times -D "$dir"
    bazel query 'attr(tags, "\bmerge-group-excluded\b", tests(//...))' > "$dir/excluded.txt"
    jq -r --rawfile excluded "$dir/excluded.txt" '($excluded | split("\n")) as $x
      | .targets | to_entries[] | select(.value.uncached_seconds > 600) | .key
      | select(. as $label | $x | index($label) | not)' "$dir/test-times.json"

## What a test does not need

No edit of `ci.yaml`: no job, no filter and no list. `ci-ok` judges every job's result and the
browser rows ([the verdict](../../../.github/ci-notes/ci-job-targets.md#the-selection-and-the-verdict)).

## Prevention

- Run the test through Bazel before you push: `bazel test --config=ci <label>`.
- Run `bazel/test-inventory.sh`.
