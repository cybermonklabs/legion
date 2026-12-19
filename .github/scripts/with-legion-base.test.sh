#!/usr/bin/env bash
# Harness for .github/scripts/with-legion-base.sh in a scratch git repository holding a copy of the
# script, whose command prints the variable it was handed and the no-base fact, as a git_facts copy
# runs it (bazel/tools/git-facts-checkout.sh). Cases: facts of a base set the variable to the commit
# they name; a commit the repository does not hold is refused; facts of no base (state none) run the
# command with no variable set and CI_COMPARISON_KIND=none in its environment; facts that read no
# base (state unset), a state the script does not know, and no facts at all each exit 2 and run no
# command.
#
# Run from anywhere: bash .github/scripts/with-legion-base.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
repo=$work/repo
mkdir -p "$repo/.github/scripts"
cp "$script_dir/with-legion-base.sh" "$repo/.github/scripts/"
git -C "$repo" init -q
git -C "$repo" -c user.name=T -c user.email=t@example.invalid commit -q --allow-empty -m base
base=$(git -C "$repo" rev-parse HEAD)
printf '#!/usr/bin/env bash\necho "NAME=${THE_BASE-unset} KIND=${CI_COMPARISON_KIND-unset}"\n' > "$work/show"
chmod +x "$work/show"

# run <env assignment>...: runs the script with only those facts, as env -u leaves it.
run() {
  status=0
  out=$(env -u LEGION_GIT_BASE_STATE -u LEGION_GIT_BASE -u CI_COMPARISON_KIND "$@" \
    "$repo/.github/scripts/with-legion-base.sh" THE_BASE "$work/show" 2> "$work/err") || status=$?
  err=$(cat "$work/err")
}

echo "facts of a base"
run LEGION_GIT_BASE_STATE=base LEGION_GIT_BASE="$base"
check "it runs the command" "$(is "$status" 0)"
check "the command reads the base, and no no-base fact" "$(is "$out" "NAME=$base KIND=unset")"

echo "facts of a base the repository does not hold"
absent=0000000000000000000000000000000000000001
run LEGION_GIT_BASE_STATE=base LEGION_GIT_BASE="$absent"
check "it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"
check "it names the base" "$(contains "$err" "the git facts name the base '$absent', which this repository does not hold as a commit")"
run LEGION_GIT_BASE_STATE=base
check "facts of a base that name none: it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"

echo "facts of no base"
run LEGION_GIT_BASE_STATE=none
check "it runs the command" "$(is "$status" 0)"
check "the command reads no base and the fact" "$(is "$out" "NAME=unset KIND=none")"
check "it says why" "$(contains "$err" 'no base (CI_COMPARISON_KIND=none), so THE_BASE is not set')"

echo "facts that read no base"
run LEGION_GIT_BASE_STATE=unset
check "it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"
check "it names LEGION_BASE_SHA" "$(contains "$err" 'LEGION_BASE_SHA is not set')"

echo "a state the script does not know"
run LEGION_GIT_BASE_STATE=none-yet
check "it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"
check "it names the state" "$(contains "$err" "LEGION_GIT_BASE_STATE is 'none-yet'")"

echo "no facts"
run
check "it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"
check "it names the macro" "$(contains "$err" 'run the check as a git_facts_test with a base')"

summary "with-legion-base.sh hands the command the base its git facts name, or runs it with the no-base fact alone"
