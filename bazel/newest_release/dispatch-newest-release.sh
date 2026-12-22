#!/usr/bin/env bash
# dispatch-newest-release.sh <checkout> <scratch>: prints the full sha of the newest release, the
# earlier build of dispatch_twobuild_newest_release_test, for @dispatch_build_pins
# (bazel/dispatch_pins.bzl). It is the commit `packages/envoy/scripts/dispatch-build-prepare.sh
# resolve previous` gives for the checkout's HEAD: the release TWO_BUILDS_PREVIOUS names where it is
# set, else the newest legion-envoy-v* release in the history of the merge base of HEAD and main.
# It refuses a commit that main does not hold, naming TWO_BUILDS_PREVIOUS where that named it,
# since the release's source is fetched from main (dispatch_release_source).
#
# Main is the checkout's origin/main. CI's history step fetches it, and each test leg points it at
# the run's change base (.github/scripts/ci-leg.sh's point_origin_main), in a pull request's run and
# in a group run alike, so both runs read main one way, and two reads at one head read one main.
# Only a checkout that holds no origin/main reads origin's main in its place; where that read
# fails too, the script fails naming it, and prints no release.
#
# It writes nothing of the checkout's. The reader runs on <scratch>, a repository this script
# makes, which must be absent or empty: it borrows the checkout's objects (its alternates), holds its
# HEAD, its shallow list and its partial-clone settings, and the reader fetches into it what the
# checkout lacks of main's history and origin's release tags. The caller deletes <scratch> after.
#
# Exit codes: 0 printed, 1 a read or a refusal (its reason on stderr), 2 a usage error.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: dispatch-newest-release.sh <checkout> <scratch>" >&2
  exit 2
fi
checkout=$1 scratch=$2

fail() {
  echo "dispatch-newest-release.sh: $*" >&2
  exit 1
}

# A variable that points git at another store, work tree or index would read another repository.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
# A fetch that needs a credential fails by name rather than waiting on a prompt no one answers.
export GIT_TERMINAL_PROMPT=0 LC_ALL=C

reader=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/packages/envoy/scripts/dispatch-build-prepare.sh
[ -f "$reader" ] || fail "$reader, the reader of the release history, is missing"

common=$(git -C "$checkout" rev-parse --path-format=absolute --git-common-dir) ||
  fail "$checkout is not a git checkout, and the newest release is read from its history"
head=$(git -C "$checkout" rev-parse --verify --quiet 'HEAD^{commit}') ||
  fail "the checkout $checkout has no HEAD commit"
origin=$(git -C "$checkout" remote get-url origin) ||
  fail "the checkout names no origin, and the newest release is read from origin's main and release tags"
# An origin that is a path names it from the checkout's directory; the reader runs elsewhere.
if [[ $origin != *://* && -d "$checkout/$origin" ]]; then
  origin=$(cd "$checkout/$origin" && pwd)
elif [[ $origin != *://* && -d "$origin" ]]; then
  origin=$(cd "$origin" && pwd)
fi

if [ -e "$scratch" ] && [ -n "$(ls -A -- "$scratch")" ]; then
  fail "$scratch is not empty. Give an absent or empty directory."
fi
mkdir -p "$scratch"
scratch=$(cd "$scratch" && pwd)
store=(git --git-dir="$scratch")
git init -q --bare "$scratch"
printf '%s\n' "$common/objects" > "$scratch/objects/info/alternates"
# The checkout's shallow list goes with the objects it borrows: without it, git would take a
# shallow clone's oldest commits as whole histories.
[ ! -f "$common/shallow" ] || cp -- "$common/shallow" "$scratch/shallow"
"${store[@]}" remote add origin "$origin"
if [ "$(git -C "$checkout" config --bool --get remote.origin.promisor || true)" = true ]; then
  # A partial clone's objects lack files; the scratch is one too, so a read never takes a missing
  # file as a broken store.
  "${store[@]}" config core.repositoryformatversion 1
  "${store[@]}" config extensions.partialclone origin
  "${store[@]}" config remote.origin.promisor true
  filter=$(git -C "$checkout" config --get remote.origin.partialclonefilter || true)
  [ -z "$filter" ] || "${store[@]}" config remote.origin.partialclonefilter "$filter"
fi
"${store[@]}" update-ref --no-deref HEAD "$head"

if main=$(git -C "$checkout" rev-parse --verify --quiet 'refs/remotes/origin/main^{commit}'); then
  if [ "$("${store[@]}" rev-parse --is-shallow-repository)" = true ]; then
    # Below a shallow cut git takes a cut commit for a root, and the merge base can lie there: the
    # scratch takes the whole history, without its files.
    "${store[@]}" fetch --quiet --no-tags --refmap= --unshallow --filter=blob:none origin \
      '+refs/heads/main:refs/dispatch-build/history' ||
      fail "the checkout is shallow, and the history that holds the merge base of HEAD and its origin/main could not be fetched from origin"
  fi
  base=$("${store[@]}" merge-base "$head" "$main") ||
    fail "HEAD $head and the checkout's origin/main $main have no merge base"
  # As CI's change base: the reader reads origin's release tags alone, against this base.
  commit=$(GIT_DIR=$scratch LEGION_BASE_SHA=$base bash "$reader" resolve previous) ||
    fail "dispatch-build-prepare.sh resolve previous failed against $base, the merge base of HEAD and the checkout's origin/main (its reason is above)"
  held=$main named="the checkout's origin/main ($main)"
else
  # Without LEGION_BASE_SHA the reader reads origin's main, which it fetches as
  # refs/dispatch-build/main.
  commit=$(GIT_DIR=$scratch LEGION_BASE_SHA='' bash "$reader" resolve previous) ||
    fail "the checkout holds no origin/main, so the newest release is read against origin's main, and dispatch-build-prepare.sh resolve previous could not read it (its reason is above)"
  held=refs/dispatch-build/main named="origin's main"
fi
[[ $commit =~ ^[0-9a-f]{40}$ ]] ||
  fail "dispatch-build-prepare.sh resolve previous printed \"$commit\", not the full sha of a commit"
if ! "${store[@]}" merge-base --is-ancestor "$commit" "$held"; then
  if [ -n "${TWO_BUILDS_PREVIOUS:-}" ]; then
    fail "TWO_BUILDS_PREVIOUS names $TWO_BUILDS_PREVIOUS ($commit), which $named does not hold: name a release of main"
  fi
  fail "the newest release $commit is no commit of $named"
fi
printf '%s\n' "$commit"
