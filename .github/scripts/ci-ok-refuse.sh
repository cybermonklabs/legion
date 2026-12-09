#!/usr/bin/env bash
# The two refusals of `.github/workflows/ci.yaml#ci-ok`, each the body of a step of its own that
# runs before the verdict: `draft` for a draft pull request, and `rerun` for an attempt above the
# first of a merge-group run, whose number RUN_ATTEMPT names. Each prints its reason as an error
# annotation and exits 1, which fails the job. Why each is a step and not a term of the job's
# `if:` is in .github/ci-notes/ci.md, "Why a draft pull request is refused in a step" and "Why a
# re-run attempt of a merge-group run is refused in a step".
set -euo pipefail

case "${1-}" in
  draft)
    echo "::error::ci-ok is failure because this pull request is a draft: the jobs required by ci-ok did not run. Mark the pull request ready for review: that starts a run which selects by the same diff and concludes a real verdict over it."
    ;;
  rerun)
    echo "::error::ci-ok is failure on attempt $RUN_ATTEMPT of this merge-group run, whatever the jobs of it did: a merge group is tested once, the queue builds a new group rather than re-running one, and this attempt judges a tree the queue is no longer waiting on."
    ;;
  *)
    echo "::error::ci-ok-refuse.sh takes the refusal it makes, draft or rerun, and was given '${1-}'" >&2
    ;;
esac
exit 1
