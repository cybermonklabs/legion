#!/usr/bin/env bash
# fetch-main-history.sh: fetches main and the legion-envoy-v* release tags into a checkout of one
# commit, with the history that joins them to HEAD but none of their files (--filter=blob:none),
# then prints how many commits the history of HEAD holds and how many release tags there are.
#
# packages/envoy/scripts/build-dispatch-build.sh resolves the previous build from origin/main, the
# legion-envoy-v* tags and the history that joins them to HEAD, and builds the commit it resolves
# from git archive, which fetches that commit's files only when it reads them: a restored build
# reads none. The jobs that build it check out their own commit alone, since a checkout of every
# branch and tag of the repository ran out its budget, and fetch the rest here; the numbers are at
# .github/ci-notes/ci-job-dispatch-two-builds.md#why-the-two-builds-jobs-check-out-one-commit-and-check-out-again-only-after-a-cut.
# The repository is public, so the fetch needs no token, and the checkout keeps none.
#
# The fetch goes through gh-read.sh's gh_read, beside this script: a fault of the network is
# fetched again until gh_read's 2-minute window is spent, and an answer a retry cannot change (a
# ref or a repository the remote does not serve) ends the script at once. A step cut at its limit
# can leave its git running, and a git killed while it wrote refs or config can leave a lock, so
# each attempt first ends every git process on the runner, which runs this one job, and deletes
# every lock under .git; it asks for --unshallow only while .git/shallow is there (an attempt cut
# after git deepened the tree leaves none). gh_read cuts each attempt at its bound for a read,
# `.github/scripts/gh-read.sh#GH_READ_BOUND`, and kills it 5 s later, which is more than 1.5 times
# the longest fetch measured (.github/ci-notes/step-limits.md#the-attempt-bound-of-each-read). An
# attempt is this script run again by its own path with --attempt first, not a shell function:
# gh_read bounds an attempt only where its command is a file, and runs a function unbounded.
#
# The step's limit bounds the whole fetch. The step passes its own timeout-minutes as
# STEP_TIMEOUT_MINUTES (the two-builds jobs pass theirs as JOB_TIMEOUT_MINUTES too), and gh_read
# takes the earlier limit it is given, less GH_WAIT_MARGIN, as its deadline: it starts no wait that
# would end past it and no attempt after it, and cuts any attempt at the seconds left, so a fetch
# that never succeeds fails by this script's own ::error:: line within the step's limit, not at
# it. It then exits 1.
#
# Run from the root of the checkout: .github/scripts/fetch-main-history.sh
# CI runs it at the step "Fetch main's history and the release tags, without their files" of
# ci-job-dispatch-two-builds.yaml's dispatch-two-builds and dispatch-two-builds-same jobs and of
# dispatch-browser.yaml's multiprocess job.
set -euo pipefail
shopt -s inherit_errexit

if [ "${1:-}" = --attempt ]; then
  shift
  pkill -KILL -x git || true
  pkill -KILL -f git-remote-http || true
  while pgrep -x git > /dev/null || pgrep -f git-remote-http > /dev/null; do sleep 1; done
  find .git -name '*.lock' -delete
  if [ -f .git/shallow ]; then set -- --unshallow "$@"; fi
  exec git fetch "$@"
fi

# shellcheck source=.github/scripts/gh-read.sh
source "$(dirname "${BASH_SOURCE[0]}")/gh-read.sh"

gh_read "${BASH_SOURCE[0]}" --attempt --no-tags --filter=blob:none origin "$(git rev-parse HEAD)" \
  '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*' ||
  { echo "::error::main's history and the release tags were not fetched: the read met a permanent answer or ran out of the step's limit."; exit 1; }
echo "$(git rev-list --count HEAD) commits in the history of HEAD, $(git tag --list 'legion-envoy-v*' | wc -l) release tags"
