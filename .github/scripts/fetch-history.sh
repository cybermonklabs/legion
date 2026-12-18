#!/usr/bin/env bash
# fetch-history.sh: fetches into the checkout it runs in, after actions/checkout fetched its one
# commit, the whole history of HEAD, without the file versions of older commits
# (`--filter=blob:none`, which makes the clone a partial one that fetches an old file when git
# reads it), each <tag-prefix> tag, and refs/remotes/origin/main: on HEAD (where actions/checkout
# of a run on main leaves it; a checkout of `ref: <sha>` leaves none), or with --main-tip on main's
# tip and its history, for a job that reads main as it is now (the two-build wrappers'
# `git merge-base HEAD origin/main`). No other branch or tag is fetched: a full checkout's 10,000
# branches and 6,500 tags took a release job up to 594 s
# (.github/ci-notes/release-envoy-listener.md, "Why the release jobs fetch only the run's history
# and the release tags"; .github/ci-notes/release.md, "Why each release job fetches only the run's
# history and its own tags"). A tag is taken as origin holds it (`+`), and git's line for each of
# the thousand tags is
# left out (`--quiet`).
#
# Each of three attempts gets 30 s and a 5 s kill grace; one that runs out leaves its git and
# remote helper running and a lock file in .git, so before the next attempt every git and
# git-remote-http process of the runner is killed, waited for at most 30 s, and each lock file
# under .git deleted, and a fetch that fails is tried again 5 s later. It prints the count of
# commits in HEAD's history and of each prefix's tags on the first attempt that completes, and is
# an ::error:: naming the fetch when all three fail. Before anything is fetched, a word after the
# optional --main-tip that starts with '-', or a prefix of more than letters, digits, '.', '_' and
# '-', is an ::error:: naming it.
#
# Two entry points run it, and nothing else should: `release-push.sh history`, which the release
# jobs run because a job that holds a credential runs no script but release-push.sh
# (.github/scripts/check-release-credentials.sh), and fetch-main-history.sh, CI's name for
# `--main-tip legion-envoy-v`. It is a file of its own so that a target that runs either entry
# point takes this file rather than the 1,900 lines of release-push.sh, whose every change would
# otherwise re-run that target.
#
# Usage: fetch-history.sh [--main-tip] [<tag-prefix>]...   (run from the checkout)
set -euo pipefail

# As release-push.sh prints an error, since its `history` command is one of this script's callers.
fail_error() {
  echo "::error::fetch-history.sh: $1" >&2
  exit 1
}

head=$(git rev-parse HEAD) || fail_error "reading HEAD failed"
git_dir=$(git rev-parse --absolute-git-dir) || fail_error "reading the clone's git directory failed"
if [ "${1-}" = --main-tip ]; then
  shift
  refspecs=("$head" '+refs/heads/main:refs/remotes/origin/main')
else
  refspecs=("+$head:refs/remotes/origin/main")
fi
for prefix in "$@"; do
  [[ $prefix != -* ]] ||
    fail_error "$(printf %q "$prefix") is no tag prefix: --main-tip, the one option, comes first; usage: fetch-history.sh [--main-tip] [<tag-prefix>]..."
  # release-push.sh's rule for a tag prefix, as its `version` reads one.
  [[ $prefix =~ ^[A-Za-z0-9._-]+$ ]] ||
    fail_error "tag prefix $(printf %q "$prefix") holds more than letters, digits, '.', '_' and '-'; refusing it"
  refspecs+=("+refs/tags/$prefix*:refs/tags/$prefix*")
done
what="HEAD's history"
[ $# -eq 0 ] || what+=" and the $(printf '%s* ' "$@")tags"
for attempt in 1 2 3; do
  args=(--quiet --no-tags --filter=blob:none)
  [ "$(git rev-parse --is-shallow-repository)" = false ] || args+=(--unshallow)
  status=0
  timeout -k 5 30 git fetch "${args[@]}" origin "${refspecs[@]}" >&2 || status=$?
  if [ "$status" -eq 0 ]; then
    counts="$(git rev-list --count HEAD) commits in the history of HEAD"
    for prefix in "$@"; do
      counts+=", $(git tag --list "$prefix*" | wc -l) $prefix* tags"
    done
    echo "attempt $attempt: $counts"
    exit 0
  fi
  if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
    echo "attempt $attempt: fetching $what did not complete within 30 s" >&2
    pkill -KILL -x git || true
    pkill -KILL -f git-remote-http || true
    waited=0
    while pgrep -x git > /dev/null || pgrep -f git-remote-http > /dev/null; do
      [ "$((waited += 1))" -le 30 ] ||
        fail_error "git or its remote helper still ran 30 s after it was killed, so no fetch is tried again"
      sleep 1
    done
    find "$git_dir" -name '*.lock' -delete
  else
    echo "attempt $attempt: fetching $what failed (exit $status)" >&2
    [ "$attempt" -eq 3 ] || sleep 5
  fi
done
fail_error "three attempts at fetching $what failed or ran past 30 s each"
