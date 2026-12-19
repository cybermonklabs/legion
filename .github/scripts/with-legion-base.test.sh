#!/usr/bin/env bash
# Harness for .github/scripts/with-legion-base.sh in a scratch git repository holding a copy of the
# script, whose command prints the variable it was handed and the no-base fact. In the checkout:
# a base sets the variable to the resolved commit; a base the repository does not hold is refused,
# since the script fetches nothing and the job's history step puts the base in the checkout; the
# no-base fact CI_COMPARISON_KIND=none runs the command with no variable set and the fact in its
# environment; the fact beside a base, a CI_COMPARISON_KIND of another value, and neither a base nor
# the fact each exit 2 and run no command. In a git_facts copy (bazel/tools/git-facts-checkout.sh):
# facts of a base set the variable to the commit they name, and win over a LEGION_BASE_SHA; a commit
# the repository does not hold is refused; facts of no base run the command with no variable and
# the fact; facts that read no base, and a state the script does not know, each exit 2.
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
git -C "$repo" -c user.name=T -c user.email=t@example.invalid commit -q --allow-empty -m other
other=$(git -C "$repo" rev-parse HEAD)
printf '#!/usr/bin/env bash\necho "NAME=${THE_BASE-unset} KIND=${CI_COMPARISON_KIND-unset}"\n' > "$work/show"
chmod +x "$work/show"

# run <env assignment>...: runs the script with only those base variables, as env -u leaves it.
run() {
  status=0
  out=$(env -u LEGION_BASE_SHA -u CI_COMPARISON_KIND -u LEGION_GIT_BASE_STATE -u LEGION_GIT_BASE "$@" \
    "$repo/.github/scripts/with-legion-base.sh" THE_BASE "$work/show" 2> "$work/err") || status=$?
  err=$(cat "$work/err")
}

echo "a base"
run LEGION_BASE_SHA="$base"
check "it runs the command" "$(is "$status" 0)"
check "the command reads the base, and no no-base fact" "$(is "$out" "NAME=$base KIND=unset")"

echo "a base the repository does not hold"
absent=0000000000000000000000000000000000000001
run LEGION_BASE_SHA="$absent"
check "it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"
check "it names the base and the history step" \
  "$(contains "$err" "LEGION_BASE_SHA ($absent) names no commit this repository holds: the job's step that runs .github/scripts/fetch-main-history.sh")"

echo "the no-base fact"
run CI_COMPARISON_KIND=none
check "it runs the command" "$(is "$status" 0)"
check "the command reads no base and the fact" "$(is "$out" "NAME=unset KIND=none")"
check "it says why" "$(contains "$err" 'no base (CI_COMPARISON_KIND=none), so THE_BASE is not set')"

echo "the fact beside a base"
run LEGION_BASE_SHA="$base" CI_COMPARISON_KIND=none
check "it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"
check "it names both" "$(contains "$err" "CI_COMPARISON_KIND is 'none' and LEGION_BASE_SHA is '$base'")"

echo "another CI_COMPARISON_KIND"
run CI_COMPARISON_KIND=none-yet
check "it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"

echo "neither a base nor the fact"
run
check "it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"
check "it names LEGION_BASE_SHA" "$(contains "$err" 'LEGION_BASE_SHA is not set')"

echo "facts of a base"
run LEGION_GIT_BASE_STATE=base LEGION_GIT_BASE="$base" LEGION_BASE_SHA="$other"
check "it runs the command" "$(is "$status" 0)"
check "the command reads the facts' base, not LEGION_BASE_SHA's" "$(is "$out" "NAME=$base KIND=unset")"
run LEGION_GIT_BASE_STATE=base LEGION_GIT_BASE="$absent"
check "facts of a base the repository does not hold: it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"
check "it names the facts' base" "$(contains "$err" "the git facts' base ($absent) names no commit this repository holds")"
run LEGION_GIT_BASE_STATE=base
check "facts of a base that name none: it exits 2" "$(is "$status" 2)"

echo "facts of no base"
run LEGION_GIT_BASE_STATE=none
check "it runs the command" "$(is "$status" 0)"
check "the command reads no base and the fact" "$(is "$out" "NAME=unset KIND=none")"

echo "facts that read no base, and a state it does not know"
run LEGION_GIT_BASE_STATE=unset
check "it exits 2" "$(is "$status" 2)"
check "it runs no command" "$(is "$out" "")"
check "it names LEGION_BASE_SHA" "$(contains "$err" 'LEGION_BASE_SHA is not set')"
run LEGION_GIT_BASE_STATE=none-yet
check "a state it does not know: it exits 2" "$(is "$status" 2)"
check "it names the state" "$(contains "$err" "LEGION_GIT_BASE_STATE is 'none-yet'")"

summary "with-legion-base.sh hands the command the base, or runs it with the no-base fact alone"
