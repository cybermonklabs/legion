#!/usr/bin/env bash
# The refusals of ci.yaml's pr-title and ci-ok jobs, each a step of its own whose `if:` decides
# that it runs: each prints its reason as an error and exits 1. Their texts are here rather than in
# ci.yaml, which check-workflow-files.sh holds to 64,000 bytes.
#   rerun <job>: an attempt above the first of a merge-group run, which RUN_ATTEMPT names
#     (.github/ci-notes/ci.md#why-pr-title-refuses-a-re-run-attempt-in-a-step-of-its-own and
#     .github/ci-notes/ci.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step);
#   draft: a draft pull request (.github/ci-notes/ci.md#why-a-draft-pull-request-is-refused-in-a-step).
# Usage: ci-refuse.sh rerun pr-title|ci-ok, or ci-refuse.sh draft
case "$*" in
  "rerun pr-title")
    echo "::error::pr-title is failure on attempt $RUN_ATTEMPT of this merge-group run, whatever the pull request's text says: a merge group is tested once, the queue builds a new group rather than re-running one, and this attempt checks a tree the queue is no longer waiting on." ;;
  "rerun ci-ok")
    echo "::error::ci-ok is failure on attempt $RUN_ATTEMPT of this merge-group run, whatever the jobs of it did: a merge group is tested once, the queue builds a new group rather than re-running one, and this attempt judges a tree the queue is no longer waiting on." ;;
  draft)
    echo "::error::ci-ok is failure because this pull request is a draft: the jobs required by ci-ok did not run. Mark the pull request ready for review: that starts a run which selects by the same diff and concludes a real verdict over it." ;;
  *)
    echo "::error::ci-refuse.sh names no refusal '$*': give rerun pr-title, rerun ci-ok or draft" >&2
    exit 2 ;;
esac
exit 1
