#!/usr/bin/env bash
# The step of `.github/workflows/ci.yaml#changes` that finds the commit this run's change is
# measured against: it runs edited-migrations-base.sh, which fetches that commit into the checkout
# and prints its sha, and writes the sha as the step's output `sha`, which the plan step hands
# bazel/bazel-select.sh plan as BASE
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). A failure of
# edited-migrations-base.sh fails the step, and nothing is written.
#
# It takes no argument. MIGRATION_BASE and BAZEL_COMPARISON_FILE are the step's, which
# edited-migrations-base.sh reads, and GITHUB_OUTPUT the runner's.
#
# Run from the repository's root: .github/scripts/changes-base.sh
# CI runs it in ci.yaml's changes job at the step "Find the commit this run's change is measured
# against", after the job's checkout.
set -euo pipefail

sha=$(.github/scripts/edited-migrations-base.sh)
echo "sha=$sha" >> "$GITHUB_OUTPUT"
