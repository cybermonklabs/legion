#!/usr/bin/env bash
# The two refusals of `.github/workflows/ci.yaml#ci-ok`, each run by a step of its own whose `if:`
# holds exactly where the job must fail: `draft` on a draft pull request, and `re-run` on a re-run
# attempt of a merge-group run. Each prints its reason as an error annotation and exits 1, so the
# job's check run, the verdict main's ruleset requires, concludes failure rather than the pass a
# skipped job's check run would read as. Why each is a step and not a term of the job's `if:`:
# .github/ci-notes/ci.md#why-a-draft-pull-request-is-refused-in-a-step and
# .github/ci-notes/ci.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step.
#
# Who runs it, and what it takes:
#
#   .github/scripts/ci-ok-refuse.sh draft
#   RUN_ATTEMPT=<the run's attempt> .github/scripts/ci-ok-refuse.sh re-run
#
# RUN_ATTEMPT is the step's `${{ github.run_attempt }}`, which the re-run refusal names. Any other
# argument is a usage error, exit 2. pr-title refuses a re-run attempt with its own text, inline,
# since its refusal comes before its checkout
# (.github/ci-notes/ci.md#why-pr-title-refuses-a-re-run-attempt-in-a-step-of-its-own).
#
# Run from anywhere: .github/scripts/ci-ok-refuse.sh <draft|re-run>
# CI runs it in ci.yaml's ci-ok job at the steps "Refuse a draft pull request" and "Refuse a re-run
# attempt of a merge-group run", after the job's checkout of the .github cone.
set -euo pipefail

case ${1-} in
  draft)
    echo "::error::ci-ok is failure because this pull request is a draft: the jobs required by ci-ok did not run. Mark the pull request ready for review: that starts a run which selects by the same diff and concludes a real verdict over it."
    ;;
  re-run)
    echo "::error::ci-ok is failure on attempt ${RUN_ATTEMPT:?RUN_ATTEMPT must hold this run attempt} of this merge-group run, whatever the jobs of it did: a merge group is tested once, the queue builds a new group rather than re-running one, and this attempt judges a tree the queue is no longer waiting on."
    ;;
  *)
    echo "usage: .github/scripts/ci-ok-refuse.sh <draft|re-run>, not '${1-}'" >&2
    exit 2
    ;;
esac
exit 1
