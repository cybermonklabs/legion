#!/usr/bin/env bash
# The step of `.github/workflows/ci.yaml#bazel-disk-superseded`: deletes this pull request's Bazel
# disk cache entries that its newer saves supersede. It reads each job's disk base off
# bazel/cache-fill.sh's matrix, as `bazel-disk-<os>-<arch>-[<job>]`, and hands those bases to
# .github/scripts/cache-superseded.sh's commit-batch mode under the prefix `bazel-disk-`, which keeps
# each base's `-$SHA` entry and deletes REF's older ones
# (.github/ci-notes/ci-caches.md#what-bazel-disk-superseded-deletes).
#
# It takes no argument. GH_TOKEN, GH_REPO, SHA and REF are the step's, which cache-superseded.sh
# reads: the run's token, the repository, the pull request's merge commit and its merge ref.
#
# Run from the repository's root: .github/scripts/bazel-disk-superseded.sh
# CI runs it in ci.yaml's bazel-disk-superseded job, at the step "Delete this pull request's Bazel
# disk entries that its new ones supersede", after the job's checkout of the .github and bazel
# cones.
set -euo pipefail

bazel/cache-fill.sh matrix | jq -r '.[] | "bazel-disk-\(.os)-\(.arch)-[\(.job)]"' |
  .github/scripts/cache-superseded.sh commit-batch bazel-disk-
