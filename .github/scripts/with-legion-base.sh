#!/usr/bin/env bash
# with-legion-base.sh <NAME> <command> [<argument>...]: runs the command, from the repository's
# root, with the environment variable NAME set to the change base, the commit LEGION_BASE_SHA
# names, once the repository holds that commit.
#
# The Bazel targets of the checks that compare a change with its base run through it: the daemon
# API contract check (NAME DAEMON_API_CONTRACT_BASE) and ShellCheck over the changed shell files
# (NAME BASE), in the checkout; the Squawk lint of the added migrations (NAME BASE) and the
# edited-migrations check (NAME EDITED_MIGRATIONS_BASE), in the sandbox. The base is the one the
# targets job computes with .github/scripts/edited-migrations-base.sh and writes to base.txt: on a
# pull request the first parent of its merge commit, on a merge group main's commit under the
# group, on a dispatch its migration-base or the merge base with main.
#
# In the checkout, the leg passes it to the tests that declare env_inherit = ["LEGION_BASE_SHA"]. A
# test that runs without it fails here, naming the variable, rather than comparing with a base of
# its own choosing. The checkout holds that commit already: every job of .github/workflows/ci.yaml
# that reads history runs .github/scripts/fetch-main-history.sh right after actions/checkout, which
# leaves HEAD's whole history in it without the files, and each test leg checks in
# `ci-leg.sh validate` that base.txt's commit is an ancestor of its HEAD. So this script fetches
# nothing and refuses a checkout that lacks the commit, naming it: a fetch with a depth would make a
# developer's whole clone shallow, and one without a depth would hide a job whose history step did
# not run.
#
# In the sandbox, the target is a git_facts_test with a base (bazel/tools/defs.bzl), whose copy of
# its declared files is a git repository made from the facts of bazel/git_facts.bzl
# (bazel/tools/git-facts-checkout.sh), which read LEGION_BASE_SHA before the build: HEAD is the
# checkout's index, and its parent is the change base, as a commit of the base's tree whose id is
# the facts' alone. That copy passes the base's state in LEGION_GIT_BASE_STATE (base, none or unset)
# and the commit in LEGION_GIT_BASE, which this script hands the command in place of
# LEGION_BASE_SHA; facts that read no base (unset) fail here as a missing LEGION_BASE_SHA does.
#
# A run with no base carries the no-base fact CI_COMPARISON_KIND=none in place of LEGION_BASE_SHA
# (edited-migrations-base.sh writes it outside Actions alone, and ci-leg.sh exports it), and its
# facts' state is none: then this script sets no NAME and runs the command with
# CI_COMPARISON_KIND=none, and a checker that reads the fact (check-daemon-api-contract.sh among
# #8626's readers) runs its head-only rules. The fact beside a LEGION_BASE_SHA, or a
# CI_COMPARISON_KIND of another value, is refused: a run has its base or none.
#
# Exits 2 when LEGION_BASE_SHA is unset or empty without the no-base fact, when both are set, when
# the facts' state is unset or no state it knows, or when the base names no commit this repository
# holds; otherwise it is the command.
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

no_base() {
  echo "with-legion-base.sh: no base (CI_COMPARISON_KIND=none), so $name is not set" >&2
  export CI_COMPARISON_KIND=none
  exec "$@"
}

if [ -n "${LEGION_GIT_BASE_STATE+set}" ]; then
  case $LEGION_GIT_BASE_STATE in
    none) no_base "$@" ;;
    unset)
      echo "::error::LEGION_BASE_SHA is not set, so this check has no base to compare the change with: the targets job writes the base to base.txt and the leg exports it to Bazel, whose git facts read it (bazel/git_facts.bzl); outside CI, run bazel test with --repo_env=LEGION_BASE_SHA=<commit>" >&2
      exit 2
      ;;
    base) base=${LEGION_GIT_BASE:-} what="the git facts' base" ;;
    *)
      echo "::error::LEGION_GIT_BASE_STATE is '$LEGION_GIT_BASE_STATE', and a run's base is base, none or unset" >&2
      exit 2
      ;;
  esac
else
  base=${LEGION_BASE_SHA:-} what="LEGION_BASE_SHA"
  if [ -n "${CI_COMPARISON_KIND+set}" ]; then
    if [ "$CI_COMPARISON_KIND" != none ] || [ -n "$base" ]; then
      echo "::error::CI_COMPARISON_KIND is '$CI_COMPARISON_KIND' and LEGION_BASE_SHA is '$base': a run with no base carries CI_COMPARISON_KIND=none and no LEGION_BASE_SHA, and a run with a base carries no CI_COMPARISON_KIND" >&2
      exit 2
    fi
    no_base "$@"
  fi
  if [ -z "$base" ]; then
    echo "::error::LEGION_BASE_SHA is not set, so this check has no base to compare the change with: the targets job writes the base to base.txt and the leg passes it to the tests that declare env_inherit = [\"LEGION_BASE_SHA\"]; outside CI, run bazel test with --test_env=LEGION_BASE_SHA=<commit>" >&2
    exit 2
  fi
fi

# The checkout is a partial clone of origin, where a read of a missing object fetches it, so the
# look is made with lazy fetching off: the answer is what this repository holds, not what origin
# would send.
if [ -z "$base" ] || ! GIT_NO_LAZY_FETCH=1 git cat-file -e "$base^{commit}" 2>/dev/null; then
  echo "::error::$what ($base) names no commit this repository holds: the job's step that runs .github/scripts/fetch-main-history.sh fetches HEAD's and main's whole history, and the base is a commit of it" >&2
  exit 2
fi

resolved=$(git rev-parse --verify --end-of-options "$base^{commit}")
export "$name=$resolved"
exec "$@"
