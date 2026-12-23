#!/usr/bin/env bash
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

run() {
  status=0
  out=$(env -u LEGION_BASE_SHA -u CI_COMPARISON_KIND "$@" "$repo/.github/scripts/with-legion-base.sh" THE_BASE "$work/show" 2> "$work/err") || status=$?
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
  "$(contains "$err" "LEGION_BASE_SHA ($absent) names no commit this checkout holds: the job's step that runs .github/scripts/fetch-main-history.sh")"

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

summary "with-legion-base.sh hands the command the base, or runs it with the no-base fact alone"
