#!/usr/bin/env bash
# The step of `.github/workflows/ci.yaml#changelog-fragments`: it runs edited-migrations-base.sh
# for the first parent of the pull request's merge commit, and check-changelog-fragments.py over
# the fragments the merge adds relative to it, which warns and never fails a merge
# (.github/ci-notes/ci.md#the-jobs-outside-ci-oks-accounting, .github/ci-notes/ci.md#changelog-base).
#
# It takes no argument. MIGRATION_BASE is the step's, which edited-migrations-base.sh reads.
#
# Run from the repository's root: .github/scripts/changelog-fragments.sh
# CI runs it in ci.yaml's changelog-fragments job at the step "Warn about added changelog
# fragments", after the job's checkout of the .github cone.
set -euo pipefail

base=$(.github/scripts/edited-migrations-base.sh)
.github/scripts/check-changelog-fragments.py "$base" HEAD
