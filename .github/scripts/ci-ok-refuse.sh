#!/usr/bin/env bash
# Refuse these cases in a step rather than skipping ci-ok: a skipped required job can
# satisfy branch protection without judging the change.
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
