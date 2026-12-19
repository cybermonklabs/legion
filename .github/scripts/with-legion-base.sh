#!/usr/bin/env bash
# with-legion-base.sh <NAME> <command> [<argument>...]: runs the command, from the repository's
# root, with the environment variable NAME set to the change base, once the repository holds it.
#
# The Bazel targets of the checks that compare a change with its base run through it, in the
# sandbox: the daemon API contract check (NAME DAEMON_API_CONTRACT_BASE) and ShellCheck over the
# changed shell files (NAME BASE). Each is a git_facts_test with a base (bazel/tools/defs.bzl), whose
# copy of its declared files is a git repository made from the facts of bazel/git_facts.bzl
# (bazel/tools/git-facts-checkout.sh): HEAD is the checkout's index, and its parent is the change
# base, the commit LEGION_BASE_SHA names, as a commit of the base's tree whose id is the facts'
# alone. That copy passes the base's state in LEGION_GIT_BASE_STATE and the commit in
# LEGION_GIT_BASE.
#
# The base is the one the targets job computes with .github/scripts/edited-migrations-base.sh and
# writes to base.txt: on a pull request the first parent of its merge commit, on a merge group
# main's commit under the group, on a dispatch its migration-base or the merge base with main. The
# leg exports it to Bazel as LEGION_BASE_SHA, which the facts read. A run whose facts read no base
# (state unset) fails here, naming the variable, rather than comparing with a base of its own
# choosing.
#
# A run with no base carries the no-base fact CI_COMPARISON_KIND=none in place of LEGION_BASE_SHA
# (edited-migrations-base.sh writes it outside Actions alone, and ci-leg.sh exports it), and its
# facts' state is none: then this script sets no NAME and runs the command with
# CI_COMPARISON_KIND=none, and a checker that reads the fact (check-daemon-api-contract.sh among
# #8626's readers) runs its head-only rules. The fact beside a LEGION_BASE_SHA, or a
# CI_COMPARISON_KIND of another value, is refused where the facts are read (bazel/git_facts.bzl).
#
# Exits 2 when the run holds no base facts, when their state is unset or no state it knows, or when
# the repository does not hold the commit they name; otherwise it is the command.
#
# Run in the git_facts copy: .github/scripts/with-legion-base.sh <NAME> <command>...
set -euo pipefail
shopt -s inherit_errexit

usage='usage: with-legion-base.sh <NAME> <command> [<argument>...]'
name=${1:?$usage}
shift
[ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }
[[ $name =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || { echo "with-legion-base.sh: '$name' is no variable name; $usage" >&2; exit 2; }

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.."

case ${LEGION_GIT_BASE_STATE:-} in
  none)
    echo "with-legion-base.sh: no base (CI_COMPARISON_KIND=none), so $name is not set" >&2
    export CI_COMPARISON_KIND=none
    exec "$@"
    ;;
  unset)
    echo "::error::LEGION_BASE_SHA is not set, so this check has no base to compare the change with: the targets job writes the base to base.txt and the leg exports it to Bazel, whose git facts read it (bazel/git_facts.bzl); outside CI, run bazel test with --repo_env=LEGION_BASE_SHA=<commit>" >&2
    exit 2
    ;;
  base) ;;
  '')
    echo "::error::this run holds no git facts of a base (LEGION_GIT_BASE_STATE is unset): run the check as a git_facts_test with a base (bazel/tools/defs.bzl)" >&2
    exit 2
    ;;
  *)
    echo "::error::LEGION_GIT_BASE_STATE is '$LEGION_GIT_BASE_STATE', and a run's base is base, none or unset" >&2
    exit 2
    ;;
esac

base=${LEGION_GIT_BASE:-}
if [ -z "$base" ] || ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  echo "::error::the git facts name the base '$base', which this repository does not hold as a commit" >&2
  exit 2
fi
export "$name=$base"
exec "$@"
