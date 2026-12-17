#!/usr/bin/env bash
# with-legion-base.sh <NAME> <command> [<argument>...]: runs the command, from the repository's
# root, with the environment variable NAME set to the change base, the commit LEGION_BASE_SHA
# names, once the checkout holds that commit.
#
# The Bazel targets of the checks that compare a change with its base run through it: the daemon
# API contract check (NAME DAEMON_API_CONTRACT_BASE) and ShellCheck over the changed shell files
# (NAME BASE), each as the lint job's pooled step handed it its base. The base is the one the
# targets job computes with .github/scripts/edited-migrations-base.sh and writes to base.txt: on a
# pull request the first parent of its merge commit, on a merge group main's commit under the
# group, on a dispatch its migration-base or the merge base with main. The leg passes it to the
# tests that declare env_inherit = ["LEGION_BASE_SHA"]. A test that runs without it fails here,
# naming the variable, rather than comparing with a base of its own choosing.
#
# Where the checkout lacks the commit, as a checkout one commit deep does, this script fetches it
# from origin without blobs, one commit deep in a shallow checkout
# (.github/scripts/fetch-depth-if-shallow.sh), as the lint job's step "Fetch the base commits the
# daemon API contract check, ShellCheck and the quality report read" did. Bazel runs these targets
# beside each other in one checkout, and two fetches with a depth into one .git at once fail on
# .git/shallow.lock, so the fetch holds a lock in the git directory, the one
# .github/scripts/dispatch-boundary.sh holds for the fetch of its mode script.
#
# A run with no base carries the no-base fact CI_COMPARISON_KIND=none in place of LEGION_BASE_SHA
# (edited-migrations-base.sh writes it outside Actions alone, and ci-leg.sh exports it): then this
# script sets no NAME and runs the command as it is, and a checker that reads the fact
# (check-daemon-api-contract.sh among #8626's readers) runs its head-only rules. The fact beside a
# LEGION_BASE_SHA, or a CI_COMPARISON_KIND of another value, is refused: a run has its base or none.
#
# Exits 2 when LEGION_BASE_SHA is unset or empty without the no-base fact, when both are set, or
# when it names no commit even after the fetch; otherwise it is the command.
#
# Run in the checkout: LEGION_BASE_SHA=<commit> .github/scripts/with-legion-base.sh <NAME> <command>...
set -euo pipefail
shopt -s inherit_errexit

usage='usage: with-legion-base.sh <NAME> <command> [<argument>...]'
name=${1:?$usage}
shift
[ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }
[[ $name =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || { echo "with-legion-base.sh: '$name' is no variable name; $usage" >&2; exit 2; }

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.."

base=${LEGION_BASE_SHA:-}
if [ -n "${CI_COMPARISON_KIND+set}" ]; then
  if [ "$CI_COMPARISON_KIND" != none ] || [ -n "$base" ]; then
    echo "::error::CI_COMPARISON_KIND is '$CI_COMPARISON_KIND' and LEGION_BASE_SHA is '$base': a run with no base carries CI_COMPARISON_KIND=none and no LEGION_BASE_SHA, and a run with a base carries no CI_COMPARISON_KIND" >&2
    exit 2
  fi
  echo "with-legion-base.sh: no base (CI_COMPARISON_KIND=none), so $name is not set" >&2
  exec "$@"
fi
if [ -z "$base" ]; then
  echo "::error::LEGION_BASE_SHA is not set, so this check has no base to compare the change with: the targets job writes the base to base.txt and the leg passes it to the tests that declare env_inherit = [\"LEGION_BASE_SHA\"]; outside CI, run bazel test with --test_env=LEGION_BASE_SHA=<commit>" >&2
  exit 2
fi

if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  lock="$(git rev-parse --absolute-git-dir)/legion-base-fetch.lock"
  # The lock is taken before the second look, so a fetch another target finished while this one
  # waited is not made again.
  # shellcheck disable=SC2016 # the locked bash -c expands these, not this shell
  flock "$lock" bash -c 'git cat-file -e "$1^{commit}" 2>/dev/null || "$2" --depth=1 --no-tags --filter=blob:none origin "$1"' \
    with-legion-base "$base" "$script_dir/fetch-depth-if-shallow.sh" >&2 || true
  if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
    echo "::error::LEGION_BASE_SHA ($base) names no commit this checkout holds, and origin's fetch did not bring it" >&2
    exit 2
  fi
fi

resolved=$(git rev-parse --verify --end-of-options "$base^{commit}")
export "$name=$resolved"
exec "$@"
