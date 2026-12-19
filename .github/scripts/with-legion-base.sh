#!/usr/bin/env bash
# with-legion-base.sh <NAME> <command> [<argument>...]: runs the command, from the repository's
# root, with the environment variable NAME set to the change base, the commit LEGION_BASE_SHA
# names, once the checkout holds that commit.
#
# The Bazel targets of the checks that compare a change with its base run through it: the daemon
# API contract check (NAME DAEMON_API_CONTRACT_BASE), ShellCheck over the changed shell files
# (NAME BASE) and the sleep rule of the Go tests (NAME TEST_SLEEPS_BASE). The base is the one the
# targets job computes with
# .github/scripts/edited-migrations-base.sh and writes to base.txt: on a
# pull request the first parent of its merge commit, on a merge group main's commit under the
# group, on a dispatch its migration-base or the merge base with main. The leg writes it to its
# change-range file, which the tests that declare env_inherit = ["LEGION_CHANGE_RANGE_FILE"] read
# through checkout.sh when they run, so the base, which changes whenever main moves, is in no
# action key. A test that runs without it fails here, naming the variable, rather than comparing
# with a base of its own choosing.
#
# The checkout holds that commit already: every job of .github/workflows/ci.yaml that reads
# history runs .github/scripts/fetch-main-history.sh right after actions/checkout, which leaves
# HEAD's whole history in it without the files, and each test leg checks in `ci-leg.sh validate`
# that base.txt's commit is an ancestor of its HEAD. So this script fetches nothing and refuses a
# checkout that lacks the commit, naming it: a fetch with a depth would make a developer's whole
# clone shallow, and one without a depth would hide a job whose history step did not run.
#
# A run with no base carries the no-base fact CI_COMPARISON_KIND=none in place of LEGION_BASE_SHA
# (edited-migrations-base.sh writes it outside Actions alone, and ci-leg.sh exports it): then this
# script sets no NAME and runs the command as it is, and a checker that reads the fact
# (check-daemon-api-contract.sh among #8626's readers) runs its head-only rules. The fact beside a
# LEGION_BASE_SHA, or a CI_COMPARISON_KIND of another value, is refused: a run has its base or none.
#
# Exits 2 when LEGION_BASE_SHA is unset or empty without the no-base fact, when both are set, or
# when it names no commit this checkout holds; otherwise it is the command.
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
  echo "::error::LEGION_BASE_SHA is not set, so this check has no base to compare the change with: the targets job writes the base to base.txt and the leg to its change-range file, which a test that declares env_inherit = [\"LEGION_CHANGE_RANGE_FILE\"] reads through bazel/sh/checkout.sh; outside CI, run bazel test with --test_env=LEGION_BASE_SHA=<commit>" >&2
  exit 2
fi

# The checkout is a partial clone of origin, where a read of a missing object fetches it, so the
# look is made with lazy fetching off: the answer is what this checkout holds, not what origin
# would send.
if ! GIT_NO_LAZY_FETCH=1 git cat-file -e "$base^{commit}" 2>/dev/null; then
  echo "::error::LEGION_BASE_SHA ($base) names no commit this checkout holds: the job's step that runs .github/scripts/fetch-main-history.sh fetches HEAD's and main's whole history, and the base is a commit of it" >&2
  exit 2
fi

resolved=$(git rev-parse --verify --end-of-options "$base^{commit}")
export "$name=$resolved"
exec "$@"
