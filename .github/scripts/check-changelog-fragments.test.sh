#!/usr/bin/env bash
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

project=WIDGET
fragments=packages/daemon/.changes/unreleased
mkdir -p "$fragments"

fragment() {
  local path=$1 issue=$2 body=$3
  printf 'kind: Fixed\nbody: %s\ntime: 2026-01-02T03:04:05Z\ncustom:\n    Issue: %s\n' "$body" "$issue" > "$path"
}

old="$fragments/$project-99-Fixed-20260102-030405.yaml"
fragment "$old" "$project-99" 'Existing fragment.'
shared="$fragments/pr100-Fixed-20260102-030405.yaml"
git add .
git commit -qm 'Base fragment'
git branch feature
base_only="$fragments/$project-98-Fixed-20260102-030405.yaml"
fragment "$base_only" "$project-98" 'Only on main.'
fragment "$shared" "$project-100" 'Added independently on both branches.'
mkdir -p .github/scripts
cp "$script_dir"/{check-changelog-fragments.py,ci_log_command.py,ci-log-command,edited-migrations-base.sh} .github/scripts/
git add .
git commit -qm 'Advance main'
git switch -q feature

bad_name="$fragments/$project-101-Fixed-20260102-030405.yaml"
bad_body="$fragments/pr102-Fixed-20260102-030405.yaml"
good_pr="$fragments/pr103-Fixed-20260102-030405.yaml"
good_legion="$fragments/pr104-Fixed-20260102-030405.yaml"
bad_custom="$fragments/pr105-Fixed-20260102-030405.yaml"
bad_other_custom="$fragments/pr106-Fixed-20260102-030405.yaml"
bad_suffix="$fragments/pr107-$project-107.yaml"
technical_terms=('UTF-8' 'SHA-256' 'GPT-6' 'ACME-1' 'DNS-1035' 'Z0-9' 'CORE-12')
fragment "$bad_name" pr101 'Fix the filename.'
fragment "$bad_body" pr102 "Fix the warning ($project-102)."
fragment "$good_pr" pr103 'Fix the display.'
fragment "$good_legion" pr104 'Fix LEGION-104.'
fragment "$bad_custom" "$project-105" 'Fix a custom field.'
fragment "$bad_other_custom" pr106 'Fix another custom field.'
printf '    Reference: %s-106\n' "$project" >> "$bad_other_custom"
fragment "$bad_suffix" pr107 'Fix the filename suffix.'
fragment "$shared" "$project-100" 'Added independently on both branches.'
for i in "${!technical_terms[@]}"; do
  number=$((110 + i))
  fragment "$fragments/pr$number-Fixed-20260102-030405.yaml" "pr$number" "Mention ${technical_terms[i]}."
done
fragment "$old" "$project-99" 'Modified on the pull request, not added.'
git add .
git commit -qm 'Add fragments to the feature branch'
check 'the feature branch predates the check' "$(is "$(test -e .github/scripts/check-changelog-fragments.py && echo present || echo absent)" absent)"
git switch -q main
git merge -q --no-ff feature
git branch "legion/$project-1" feature
git branch legion/LEGION-1 main
git branch legion/ACME-1 main
git branch legion/UTF-8-example main
# A whole clone, as a developer's is: edited-migrations-base.sh reads the base from the history
# the repository holds and fetches nothing, and it refuses a shallow one.
git clone -q --no-tags "file://$work" "$work/checkout"
cd "$work/checkout"
export GITHUB_EVENT_NAME=pull_request GITHUB_SHA
GITHUB_SHA=$(git rev-parse HEAD)
base=$(.github/scripts/edited-migrations-base.sh)

status=0
out=$(.github/scripts/check-changelog-fragments.py "$base" HEAD 2>&1) || status=$?
printf '%s\n' "$out" | sed 's/^/  | /'
check 'the check exits 0' "$(is "$status" 0)"
warnings=$(grep -c '^::warning ' <<<"$out" || true)
check 'exactly five warning annotations' "$(is "$warnings" 5)"
check 'filename warning names the fragment, key and README form' \
  "$(contains "$out" "^::warning file=$bad_name::.*filename uses $project-101.*--custom Issue=pr<number>")"
check 'body warning names the fragment, key and README form' \
  "$(contains "$out" "^::warning file=$bad_body::.*body or custom fields.*$project-102.*--custom Issue=pr<number>")"
check 'custom field warning names the fragment, key and README form' \
  "$(contains "$out" "^::warning file=$bad_custom::.*custom Issue.*$project-105.*--custom Issue=pr<number>")"
check 'a different custom field names a deployment key' \
  "$(contains "$out" "^::warning file=$bad_other_custom::.*body or custom fields.*$project-106")"
check 'a filename suffix names a deployment key' \
  "$(contains "$out" "^::warning file=$bad_suffix::.*filename names $project-107")"
for i in "${!technical_terms[@]}"; do
  number=$((110 + i))
  check "${technical_terms[i]} is not a deployment key" \
    "$(is "$(contains "$out" "^::warning file=$fragments/pr$number-")" false)"
done
check 'the pull request number alone does not warn' "$(is "$(contains "$out" "^::warning file=$good_pr::")" false)"
check 'a Legion key in the body does not warn' "$(is "$(contains "$out" "^::warning file=$good_legion::")" false)"
check 'a modified fragment from main does not warn' "$(is "$(contains "$out" "^::warning file=$old::")" false)"
check 'a fragment only on main does not warn' "$(is "$(contains "$out" "^::warning file=$base_only::")" false)"
check 'a fragment added independently to main and the pull request does not warn' \
  "$(is "$(contains "$out" "^::warning file=$shared::")" false)"

for i in {1..11}; do
  fragment "$fragments/pr$((200 + i))-Fixed-20260102-030405.yaml" X 'Overflow fixture.'
done
git add .
git commit -qm 'Add eleven findings'
status=0
out=$(.github/scripts/check-changelog-fragments.py HEAD^1 HEAD 2>&1) || status=$?
check 'eleven findings do not fail the check' "$(is "$status" 0)"
check 'the check emits only ten annotations' "$(is "$(grep -c '^::warning ' <<<"$out" || true)" 10)"
check 'the tenth annotation points to the full list' "$(contains "$out" '^::warning .*11 findings in total')"
check 'all eleven findings are in the log' "$(is "$(grep -c '^Changelog: ' <<<"$out" || true)" 11)"
summary 'added changelog fragments'
