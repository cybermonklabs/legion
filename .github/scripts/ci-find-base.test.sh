#!/usr/bin/env bash
# CLI tests for the changes job's base and registry-mode outputs. Local Git checkouts run the
# real base policy and fetch helper; this harness checks the step's output boundary, not every
# history shape already covered by edited-migrations-base.test.sh.
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e | grep -E '^(GIT_|JJ_|GH_|GITHUB_|LEGION_|OMP_SESSION_)')
unset CI_BASE_SHA REPLACES_RUN MERGE_GROUP_BASE SSH_AUTH_SOCK SSH_ASKPASS

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export HOME="$work/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_ALLOW_PROTOCOL=file GIT_CEILING_DIRECTORIES="$work"
mkdir "$HOME" "$work/origin"
origin="$work/origin"
git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }
git_fixture -C "$origin" init -q -b main
git_fixture -C "$origin" config uploadpack.allowReachableSHA1InWant true
git_fixture -C "$origin" commit -q --allow-empty -m root
git_fixture -C "$origin" commit -q --allow-empty -m base
base=$(git -C "$origin" rev-parse HEAD)
git_fixture -C "$origin" tag -a base-release -m 'the pinned base' "$base"
tag=$(git -C "$origin" rev-parse base-release)
git_fixture -C "$origin" commit -q --allow-empty -m main
tip=$(git -C "$origin" rev-parse HEAD)
git_fixture -C "$origin" switch -q -c feature "$base"
git_fixture -C "$origin" commit -q --allow-empty -m feature
git_fixture -C "$origin" switch -q -c queue "$tip"
git_fixture -C "$origin" commit -q --allow-empty -m 'entry ahead'
git_fixture -C "$origin" commit -q --allow-empty -m 'this entry'
blob=$(git -C "$origin" hash-object -w --stdin </dev/null)
git_fixture -C "$origin" tag blob-base "$blob"

checkout() {
  local dir
  dir=$(mktemp -d "$work/checkout.XXXXXX")
  git -C "$work" clone -q --depth=1 --no-tags --single-branch --branch "$1" "file://$origin" "$dir"
  mkdir -p "$dir/.github/scripts"
  cp "$script_dir/ci-find-base.sh" "$script_dir/edited-migrations-base.sh" \
    "$script_dir/fetch-depth-if-shallow.sh" "$dir/.github/scripts/"
  echo "$dir"
}

# Run the executable itself, so missing Bash error flags cannot be supplied by the harness.
pick() {
  local dir=$1 event=$2 ref=$3 migration=$4 sha
  sha=$(git -C "$dir" rev-parse HEAD)
  printf 'before=kept\n' > "$dir/output"
  set +e
  out=$(cd "$dir" && GITHUB_EVENT_NAME=$event GITHUB_REF=$ref GITHUB_SHA=$sha \
    MIGRATION_BASE=$migration GITHUB_OUTPUT="$dir/output" \
    timeout 30 .github/scripts/ci-find-base.sh 2> "$dir/err")
  status=$?
  set -e
  err=$(cat "$dir/err")
  output=$(cat "$dir/output")
}

successful() {
  check "it exits 0" "$(is "$status" 0)"
  check "stdout is empty" "$(is "$out" '')"
  check "it appends the resolved sha and mode, preserving earlier outputs" \
    "$(is "$output" "$(printf 'before=kept\nsha=%s\nregistry_mode=%s' "$1" "$2")")"
  check "the base commit is available to the planner" \
    "$(git -C "$dir" cat-file -e "$1^{commit}" 2>/dev/null && echo true || echo false)"
}

refused() {
  check "it preserves the failure status" "$(is "$status" "$1")"
  check "it writes neither success output" "$(is "$output" 'before=kept')"
  check "stdout is empty" "$(is "$out" '')"
}

echo 'case: a pull request appends its first-parent base and head mode'
dir=$(checkout main)
pick "$dir" pull_request refs/pull/7/merge ''
successful "$base" head

echo 'case: a schedule on main still uses head mode'
dir=$(checkout main)
pick "$dir" schedule refs/heads/main ''
successful "$base" head

echo 'case: a merge group resolves main below every queued entry and uses merged-range'
dir=$(checkout queue)
pick "$dir" merge_group refs/heads/queue ''
successful "$tip" merged-range

echo 'case: a main dispatch peels a pinned annotated tag to its commit'
dir=$(checkout main)
pick "$dir" workflow_dispatch refs/heads/main "$tag"
successful "$base" merged-range

echo 'case: a branch dispatch with a pinned base uses head mode'
dir=$(checkout feature)
pick "$dir" workflow_dispatch refs/heads/feature "$tag"
successful "$base" head

echo 'case: a branch dispatch without a pin uses its merge base and head mode'
dir=$(checkout feature)
pick "$dir" workflow_dispatch refs/heads/feature ''
successful "$base" head

echo 'case: a similarly named ref is not main'
dir=$(checkout feature)
pick "$dir" workflow_dispatch refs/heads/Main "$tag"
successful "$base" head

echo 'case: an admitted replacement keeps its recorded base and uses merged-range after main moves'
dir=$(checkout queue)
REPLACES_RUN=47251097814 MERGE_GROUP_BASE=$base pick "$dir" workflow_dispatch refs/heads/gh-readonly-queue/main/pr-7 ''
successful "$base" merged-range
check "it reports the recorded base rather than finding another" \
  "$(contains "$err" "the base the group of run 47251097814 recorded")"

echo 'case: a replacement with no recorded base refuses before either success output'
dir=$(checkout queue)
REPLACES_RUN=47251097814 MERGE_GROUP_BASE='' pick "$dir" workflow_dispatch refs/heads/gh-readonly-queue/main/pr-7 ''
refused 2
check "it names the missing recorded base" "$(contains "$err" 'MERGE_GROUP_BASE')"

echo 'case: a main dispatch without a base refuses before writing either output'
dir=$(checkout main)
pick "$dir" workflow_dispatch refs/heads/main ''
refused 2
check "it retains the base policy's refusal" "$(contains "$err" 'names no migration-base')"

echo 'case: a missing base helper cannot write success outputs'
dir=$(checkout main)
rm "$dir/.github/scripts/edited-migrations-base.sh"
pick "$dir" pull_request refs/pull/7/merge ''
refused 127

echo 'case: a failing base helper propagates its real invalid-input refusal'
dir=$(checkout main)
CI_BASE_SHA=invalid pick "$dir" pull_request refs/pull/7/merge ''
refused 2
check "it retains the malformed-base diagnostic" "$(contains "$err" 'not a whole commit id')"

echo 'case: an unavailable pinned base propagates the real fetch failure'
dir=$(checkout main)
pick "$dir" workflow_dispatch refs/heads/main 1111111111111111111111111111111111111111
refused 128

echo 'case: a fetched object that is not a commit is refused by the output resolver'
dir=$(checkout main)
pick "$dir" workflow_dispatch refs/heads/main "$blob"
refused 128
check "the helper fetched the non-commit object before resolution failed" \
  "$(git -C "$dir" cat-file -e "$blob" 2>/dev/null && echo true || echo false)"

summary 'ci-find-base CLI: resolved base and registry mode, with failure propagation'
