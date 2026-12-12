#!/usr/bin/env bash
# Fails `.github/workflows/ci.yaml#ci-ok` job before its verdict, saying why, in the two runs it
# refuses: a draft pull request (`draft`,
# .github/ci-notes/ci.md#why-a-draft-pull-request-is-refused-in-a-step) and a re-run attempt of a
# merge-group run (`rerun`,
# .github/ci-notes/ci.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step). Each is
# a step of its own whose `if:` decides the refusal; this script only prints its words and fails.
# The words live here and not in ci.yaml because check-workflow-files.sh holds ci.yaml to 64,000
# bytes, and prose belongs in a file a job reads.
set -u
case ${1:-} in
  draft)
    echo "::error::ci-ok is failure because this pull request is a draft: the jobs required by ci-ok did not run. Mark the pull request ready for review: that starts a run which selects by the same diff and concludes a real verdict over it."
    ;;
  rerun)
    echo "::error::ci-ok is failure on attempt ${GITHUB_RUN_ATTEMPT:-unknown} of this merge-group run, whatever the jobs of it did: a merge group is tested once, the queue builds a new group rather than re-running one, and this attempt judges a tree the queue is no longer waiting on."
    ;;
  *)
    echo "usage: ci-ok-refuse.sh draft|rerun" >&2
    exit 2
    ;;
esac
exit 1
