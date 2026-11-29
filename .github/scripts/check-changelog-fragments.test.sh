#!/usr/bin/env bash
# From the repository root: .github/scripts/check-changelog-fragments.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=fragment-test GIT_AUTHOR_EMAIL=fragment-test@example.invalid
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
cd "$work"
git init -q -b main

# Construct the deployment key only at runtime.
project=IN""FRA
fragments=packages/daemon/.changes/unreleased
mkdir -p "$fragments"

fragment() {
  local path=$1 issue=$2 body=$3
  printf 'kind: Fixed\nbody: %s\ntime: 2026-01-02T03:04:05Z\ncustom:\n    Issue: %s\n' "$body" "$issue" > "$path"
}

old="$fragments/$project-99-Fixed-20260102-030405.yaml"
fragment "$old" "$project-99" 'Existing fragment.'
git add .
git commit -qm 'Base fragment'
git branch feature
base_only="$fragments/$project-98-Fixed-20260102-030405.yaml"
fragment "$base_only" "$project-98" 'Only on main.'
git add .
git commit -qm 'Advance main'
git switch -q feature

bad_name="$fragments/$project-101-Fixed-20260102-030405.yaml"
bad_body="$fragments/pr102-Fixed-20260102-030405.yaml"
good_pr="$fragments/pr103-Fixed-20260102-030405.yaml"
good_legion="$fragments/pr104-Fixed-20260102-030405.yaml"
fragment "$bad_name" pr101 'Fix the filename.'
fragment "$bad_body" pr102 "Fix the warning ($project-102)."
fragment "$good_pr" pr103 'Fix the display.'
fragment "$good_legion" pr104 'Fix LEGION-104.'
fragment "$old" "$project-99" 'Modified on the pull request, not added.'
git add .
git commit -qm 'Add four fragments and edit an existing one'

status=0
out=$(python3 "$script_dir/check-changelog-fragments.py" "$(git merge-base main HEAD)" HEAD 2>&1) || status=$?
printf '%s\n' "$out"
check 'the check exits 0' "$(is "$status" 0)"
warnings=$(grep -c '^::warning ' <<<"$out" || true)
check 'exactly two warning annotations' "$(is "$warnings" 2)"
check 'filename warning names the fragment, key and README form' \
  "$(contains "$out" "^::warning file=$bad_name::.*filename uses $project-101.*--custom Issue=pr<number>")"
check 'body warning names the fragment, key and README form' \
  "$(contains "$out" "^::warning file=$bad_body::.*body or custom fields.*$project-102.*--custom Issue=pr<number>")"
check 'the pull request number alone does not warn' "$(is "$(contains "$out" "^::warning file=$good_pr::")" false)"
check 'a Legion key in the body does not warn' "$(is "$(contains "$out" "^::warning file=$good_legion::")" false)"
check 'a modified fragment from main does not warn' "$(is "$(contains "$out" "^::warning file=$old::")" false)"
check 'a fragment only on main does not warn' "$(is "$(contains "$out" "^::warning file=$base_only::")" false)"
summary 'added changelog fragments'
