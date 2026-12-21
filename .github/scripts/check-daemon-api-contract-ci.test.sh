#!/usr/bin/env bash
# Harness for check-daemon-api-contract-ci.sh: the target's runner of the daemon API contract check
# against the change-base repository @daemon_api_contract_base. Each case lays out what Bazel hands
# the target, the copy of its declared files and the change-base repository, which
# bazel/change-base.sh writes from a scratch repository's base commit and which the run reads, as
# runfiles, through links; it runs the wrapper there:
# - a head that holds the base's files passes, compared with the base;
# - renumbered entries, missing or unmatched fixtures, committed manifest numbers, fragments above
#   L, and fixture or frozen-record edits without a correction are refused, naming the file;
#   a fixture edit with a correction and a fragment unchanged from the base pass;
# - a compared file below no path the repository reads, and a repository that holds no file of its
#   paths, each fail the run, naming why;
# - the no-base fact runs the head-only rules, and no base at all fails, naming LEGION_BASE_SHA.
#
# Run from the repository's root: bash .github/scripts/check-daemon-api-contract-ci.test.sh
set -euo pipefail

root=$(pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$root/.github/scripts/test-lib.sh"
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/contract-ci.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}" CI_COMPARISON_KIND DAEMON_API_CONTRACT_BASE GITHUB_EVENT_NAME
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_CEILING_DIRECTORIES=$work

api=packages/daemon/internal/api
fixtures=packages/contracts/fixtures/daemon-api
fragments=packages/daemon/.changes/unreleased
entry=$api/contract_20261201000000_first-entry.go
fixture=$fixtures/contracts/20261201000000_first-entry.json
listed=("$fixtures/contracts/" "packages/daemon/.changes/")
read=("$fixtures/released-contracts.json" "$fixtures/answers.json" "$api/version.go" "$api/contract_*")

# The scratch repository whose last commit is the base.
origin=$work/origin
mkdir -p "$origin/$api" "$origin/$fixtures/contracts" "$origin/$fragments"
printf '[1, 2]\n' > "$origin/$fixtures/released-contracts.json"
printf '[{"id": "a", "since": 1, "typedSettings": []}]\n' > "$origin/$fixtures/answers.json"
printf 'package api\n\n// 1: the first numbered entry.\n//\n// 2: the second numbered entry.\nconst x = 1\n' > "$origin/$api/version.go"
printf 'package api\n\n// 20261201000000 first-entry: the first entry.\nconst y = 1\n' > "$origin/$entry"
printf 'package api\n' > "$origin/$api/handler.go"
printf '# A Bazel package boundary, not a contract input.\n' > "$origin/$api/BUILD.bazel"
printf '{"shape": 1}\n' > "$origin/$fixture"
printf 'kind: Added\nbody: A change beside daemon API contract 2.\n' > "$origin/$fragments/one.yaml"
printf '{"name": "root"}\n' > "$origin/package.json"
git -C "$origin" init -q
# commit_base <message>: commits the scratch repository's files as the base.
commit_base() {
  git -C "$origin" add -A
  git -C "$origin" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m "$1"
  base=$(git -C "$origin" rev-parse HEAD)
}
commit_base base

# repository <state>: the change-base repository, as change_base.bzl lays it out in that state, and
# as the target's runfiles hold it: a tree of links to the repository's files.
srcdir=$work/runfiles
repo=$srcdir/repo
repository() {
  local real=$work/repository args=() path
  rm -rf -- "$repo" "$real"
  mkdir -p "$real"
  printf '%s\n' "$1" > "$real/state"
  printf '%s\n' "${read[@]}" > "$real/paths"
  printf '%s\n' "${listed[@]}" > "$real/listed"
  if [ "$1" = base ]; then
    for path in "${listed[@]}"; do args+=(--list "$path"); done
    bash "$root/bazel/change-base.sh" --exclude-prefix-suffix _test.go "${args[@]}" "$origin" "$base" "$real" "${read[@]}"
  else
    : > "$real/listing"
  fi
  mkdir -p "$repo"
  cp -rs "$real/." "$repo/"
}

# copy: the target's copy of its declared files, holding the base's files the check reads at the
# head (no handler beside the entries) and the two scripts, as harness.sh copies them.
copy=$srcdir/_main
copy() {
  rm -rf -- "$copy"
  mkdir -p "$copy/.github/scripts"
  git -C "$origin" archive HEAD -- "$api/version.go" "$entry" "$fixtures" "$fragments" package.json | tar -x -C "$copy"
  cp "$root/.github/scripts/check-daemon-api-contract.sh" "$root/.github/scripts/check-daemon-api-contract-ci.sh" \
    "$copy/.github/scripts/"
}

# run: the list tree_files writes of the compared files the copy holds, then the wrapper from the
# copy, as harness.sh runs it; its status in $status, its output in $out.
run() {
  (cd "$copy" && find packages -type f \( -path '*/.changes/*' -o -path "$fixtures/contracts/*" -o \
    -path "$fixtures/released-contracts.json" -o -path "$fixtures/answers.json" -o -path "$api/contract_*" -o \
    -path "$api/version.go" \) | sort) > "$srcdir/compared.paths"
  status=0
  mkdir -p "$work/tmp"
  out=$(cd "$copy" && TEST_SRCDIR=$srcdir TEST_TMPDIR=$work/tmp CHANGE_BASE_STATE=repo/state \
    COMPARED_PATHS=compared.paths bash .github/scripts/check-daemon-api-contract-ci.sh 2>&1) || status=$?
  rm -rf -- "$work/tmp"
}

echo "case: a head that holds the base's files"
repository base
copy
run
check "it exits 0" "$(is "$status" 0)"
check "the check compares with the change base" "$(contains "$out" "passes, compared with the base, DAEMON_API_CONTRACT_BASE (change-base)")"
check "it reads the entries and version.go, not BUILD.bazel or the handler" \
  "$(contains "$out" "4 read and 2 listed paths (4 files by their bytes, 2 by their ids)")"

for state in base none; do
  echo "case: a committed manifest pins the contract number ($state)"
  repository "$state"
  copy
  printf '{"name":"root","legion":{"daemonApiVersion":3}}\n' > "$copy/package.json"
  run
  check "$state: it exits 1" "$(is "$status" 1)"
  check "$state: it names the forbidden manifest field" "$(contains "$out" "package.json commits legion.daemonApiVersion")"
done
repository base

echo "case: a numbered entry renumbered"
copy
sed -i 's|^// 2: the second|// 3: the second|' "$copy/$api/version.go"
run
check "it exits 1" "$(is "$status" 1)"
check "the check refuses the number the base does not hold" "$(contains "$out" "$api/version.go:5: .// 3:. is a numbered entry that the base")"

echo "case: a fragment the base holds, edited to name a number above L"
copy
printf 'kind: Added\nbody: The plugin declares daemon API contract 7.\n' > "$copy/$fragments/one.yaml"
run
check "it exits 1" "$(is "$status" 1)"
check "the check refuses the edited fragment, whose base it holds by id" "$(contains "$out" "$fragments/one.yaml:2: names daemon API contract 7, above L = 2")"

echo "case: a fragment the change leaves as the base holds it"
printf 'kind: Added\nbody: The plugin declares daemon API contract 7.\n' > "$origin/$fragments/one.yaml"
commit_base "a base whose fragment names 7"
repository base
copy
run
check "it exits 0: the check judges no fragment the change does not touch" "$(is "$status" 0)"

echo "case: a frozen record edited with no correction"
copy
printf '[{"id": "a", "since": 2, "typedSettings": []}]\n' > "$copy/$fixtures/answers.json"
run
check "it exits 1" "$(is "$status" 1)"
check "the check reads the base's record and refuses the edit" "$(contains "$out" "$fixtures/answers.json: this change edits the records of contract 1")"

echo "case: an entry fixture deleted"
copy
rm "$copy/$fixture"
run
check "it exits 1" "$(is "$status" 1)"
check "the check refuses the deletion" "$(contains "$out" "$fixture: this change deletes or renames an entry fixture")"

echo "case: a fixture without its entry, in an explicit no-base run"
repository none
copy
rm "$copy/$entry"
run
check "it exits 1" "$(is "$status" 1)"
check "the check refuses the unmatched fixture without comparing to a base" \
  "$(contains "$out" "$fixture: this fixture names no entry")"
repository base

echo "case: an entry fixture edited with no correction"
copy
printf '{"shape": 2}\n' > "$copy/$fixture"
run
check "it exits 1" "$(is "$status" 1)"
check "the check refuses the edit" "$(contains "$out" "$fixture: this change edits the fixture of entry 20261201000000")"

echo "case: the same fixture edit with a correction"
copy
printf '{"shape": 2}\n' > "$copy/$fixture"
printf 'package api\n\n// 20261201000000 first-entry: the first entry.\n//\n// Correction: record the missing shape.\nconst y = 1\n' > "$copy/$entry"
run
check "it exits 0" "$(is "$status" 0)"

echo "case: a compared file below no path the repository reads"
copy
mkdir -p "$copy/packages/newpkg/.changes/unreleased"
printf 'kind: Added\nbody: new.\n' > "$copy/packages/newpkg/.changes/unreleased/new.yaml"
run
check "it exits 2" "$(is "$status" 2)"
check "it names the file and the repository" "$(contains "$out" "packages/newpkg/.changes/unreleased/new.yaml. Name each one's directory in that repository's listed")"

echo "case: a repository that holds no file of the paths it reads"
copy
rm -rf -- "$repo/files"
run
check "it exits 2" "$(is "$status" 2)"
check "it says the base was read wrong" "$(contains "$out" "holds no file of the paths it reads")"
repository base

echo "case: a package boundary hides the API files but leaves the frozen records"
copy
rm "$repo/files/$api/version.go" "$repo/files/$entry"
run
check "it exits 2 on an incomplete base" "$(is "$status" 2)"
check "it names the missing version.go, not a contract violation" "$(contains "$out" "is missing the required base file $api/version.go")"
repository base

echo "case: the no-base fact"
repository none
copy
printf 'kind: Added\nbody: The plugin declares daemon API contract 9.\n' > "$copy/$fragments/two.yaml"
run
check "it exits 0" "$(is "$status" 0)"
check "the check runs its head-only rules" "$(contains "$out" "has no base (CI_COMPARISON_KIND=none)")"

echo "case: no base at all"
repository unset
copy
run
check "it exits 2" "$(is "$status" 2)"
check "it names LEGION_BASE_SHA" "$(contains "$out" "no change base: LEGION_BASE_SHA is unset in Bazel's environment")"

summary "check-daemon-api-contract-ci.sh runs the check against the change-base repository, and fails closed without one"
