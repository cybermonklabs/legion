#!/usr/bin/env bash
# CLI tests for the shared shard/browser/lint history step. Real shallow file:// checkouts and
# the real stamp/fetch helpers expose which histories become available and which outputs the
# step appends. Git's trace records actual fetches, including the absence of a fetch.
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e | grep -E '^(GIT_|JJ_|GH_|GITHUB_|LEGION_|OMP_SESSION_)')
unset SSH_AUTH_SOCK SSH_ASKPASS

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
git_fixture -C "$origin" config uploadpack.allowFilter true
git_fixture -C "$origin" commit -q --allow-empty -m root
root=$(git -C "$origin" rev-parse HEAD)
api=packages/daemon/internal/api
mkdir -p "$origin/$api"
# Main adds the later id first: a sorted list of filenames would give the wrong stamp.
for id in 20260202000000 20260101000000; do
  printf 'package api\n' > "$origin/$api/contract_${id}_main.go"
  git_fixture -C "$origin" add "$api"
  git_fixture -C "$origin" commit -q -m "main entry $id"
done
main=$(git -C "$origin" rev-parse HEAD)
git_fixture -C "$origin" switch -q -c feature
printf 'package api\n' > "$origin/$api/contract_20260303000000_feature.go"
git_fixture -C "$origin" add "$api"
git_fixture -C "$origin" commit -q -m 'feature entry'
head=$(git -C "$origin" rev-parse HEAD)
expected_stamp='v1:20260202000000,20260101000000,20260303000000'
git_fixture -C "$origin" switch -q -c duplicate
printf 'package api\n' > "$origin/$api/contract_20260303000000_duplicate.go"
git_fixture -C "$origin" add "$api"
git_fixture -C "$origin" commit -q -m 'duplicate id'
git_fixture -C "$origin" switch -q -c base-only "$root"
git_fixture -C "$origin" commit -q --allow-empty -m 'base parent'
base_parent=$(git -C "$origin" rev-parse HEAD)
git_fixture -C "$origin" commit -q --allow-empty -m 'base outside head and main'
base=$(git -C "$origin" rev-parse HEAD)

checkout() {
  local dir branch=$1
  shift
  dir=$(mktemp -d "$work/checkout.XXXXXX")
  git -C "$work" clone -q --no-tags --single-branch --branch "$branch" "$@" "file://$origin" "$dir"
  mkdir -p "$dir/.github/scripts" "$dir/scripts" "$dir/runner/shard-plan"
  cp "$script_dir/ci-entry-history.sh" "$script_dir/fetch-depth-if-shallow.sh" "$dir/.github/scripts/"
  cp "$script_dir/../../scripts/daemon-contract-order.sh" "$dir/scripts/"
  echo "$dir"
}

# Other entries and jobs need a stamp, so selecting them accidentally changes the result. A third
# argument given empty writes an empty ci_base_sha.
write_plan() {
  local dir=$1 groups=$2 plan_base=${3-$base} job=${4:-shard}
  jq -n --arg base "$plan_base" --arg job "$job" --argjson groups "$groups" '
    [{entry: "selected", groups: [{configuration: "stamp-reader", flags: [], git_reads: ["order", "stamp"]}]}] as $image
    | {ci_base_sha: $base, shard: $image, browser: $image, lint: $image}
    | .[$job] = [{entry: "selected", groups: $groups}, {entry: "other", groups: $image[0].groups}]
  ' > "$dir/runner/shard-plan/shard-plan.json"
}

history() {
  local dir=$1 job=${2:-shard} entry=${3:-selected}
  printf 'before=kept\n' > "$dir/output"
  set +e
  out=$(cd "$dir" && JOB=$job ENTRY=$entry RUNNER_TEMP="$dir/runner" \
    GITHUB_OUTPUT="$dir/output" GIT_TRACE2_EVENT="$dir/trace.json" \
    timeout 30 .github/scripts/ci-entry-history.sh 2> "$dir/err")
  status=$?
  set -e
  err=$(cat "$dir/err")
  output=$(cat "$dir/output")
}

# Enumerate stored objects: probing a missing object by id can itself fetch from a promisor.
holds() {
  local objects
  objects=$(git -C "$1" cat-file --batch-all-objects --batch-check='%(objectname) %(objecttype)')
  contains "$objects" "^$2 commit$"
}
fetches() {
  if [ -f "$1/trace.json" ]; then
    jq -s '[.[] | select(.event == "start" and any(.argv[]; . == "fetch"))] | length' "$1/trace.json"
  else
    echo 0
  fi
}
no_stamp() { check "it appends no stamp or other output" "$(is "$output" 'before=kept')"; }

no_history='[{"configuration":"x86-64-stamped","flags":["--test_env=CI_BASE_SHA=literal"]}]'
base_history='[{"configuration":"base-reader","flags":["--test_env=CI_BASE_SHA"]}]'
order_history='[{"configuration":"order-reader","flags":["--workspace_status_command=bazel/go/contract-order-status.sh"]}]'
# A group's git_reads, the field its configuration declares, asks for what it names whatever the
# configuration is called; a configuration's name asks for nothing.
order_reads_history='[{"configuration":"order-only","flags":[],"git_reads":["order"]}]'
stamp_history='[{"configuration":"stamp-reader","flags":[],"git_reads":["order","stamp"]}]'
named_history='[{"configuration":"x86-64-worker-image","flags":[]}]'
# A base-reading configuration's group in a plan with no base, as bazel-shards plan --no-base
# writes it: the no-base fact in place of the base flag, and the group marked with it.
marked_history='[{"configuration":"base-reader","flags":["--test_env=CI_COMPARISON_KIND=none"],"comparison":{"kind":"none","commit":null}}]'

# no_base <dir>: makes the plan write_plan wrote a plan with no base, as bazel-shards plan
# --no-base writes it: comparison kind none in place of ci_base_sha.
no_base() {
  local plan=$1/runner/shard-plan/shard-plan.json
  jq '. + {comparison: {kind: "none", commit: null}, no_base_configurations: ["base-reader"]} | del(.ci_base_sha)' \
    "$plan" > "$plan.next"
  mv "$plan.next" "$plan"
}

echo 'case: groups needing no history do not fetch, in any job'
for job in shard browser lint; do
  dir=$(checkout feature --depth=1)
  write_plan "$dir" "$no_history" "$base" "$job"
  git -C "$dir" remote set-url origin "$work/absent-origin"
  history "$dir" "$job"
  check "$job exits 0 despite its unavailable origin" "$(is "$status" 0)"
  check "$job makes no fetch" "$(is "$(fetches "$dir")" 0)"
  check "$job leaves HEAD one commit deep" "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"
  no_stamp
done

echo 'case: an absent entry selects no other entry or job'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$stamp_history"
git -C "$dir" remote set-url origin "$work/absent-origin"
history "$dir" shard absent
check "it exits 0" "$(is "$status" 0)"
check "it makes no fetch" "$(is "$(fetches "$dir")" 0)"
no_stamp

echo 'case: a base flag fetches only the missing base, one commit deep and blobless'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$base_history"
history "$dir"
check "it exits 0" "$(is "$status" 0)"
check "the base is available" "$(holds "$dir" "$base")"
check "the base parent is not fetched" "$(is "$(holds "$dir" "$base_parent")" false)"
check "HEAD still holds only its checked-out commit" "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"
check "it fetched once" "$(is "$(fetches "$dir")" 1)"
check "origin becomes a promisor" "$(is "$(git -C "$dir" config remote.origin.promisor)" true)"
check "its fetch filter excludes blobs" "$(is "$(git -C "$dir" config remote.origin.partialclonefilter)" blob:none)"
check "main was not fetched" "$(is "$(git -C "$dir" for-each-ref --format='%(refname)' refs/remotes/origin/main)" '')"
no_stamp

echo 'case: a base already present needs no fetch'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$base_history" "$head"
git -C "$dir" remote set-url origin "$work/absent-origin"
history "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it makes no fetch" "$(is "$(fetches "$dir")" 0)"
no_stamp

echo 'case: the workspace status flag fetches the complete order histories without a stamp'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$order_history"
history "$dir"
check "it exits 0" "$(is "$status" 0)"
check "HEAD's whole history is available" "$(is "$(git -C "$dir" rev-list --count HEAD)" 4)"
check "main's whole history is available" "$(is "$(git -C "$dir" rev-list --count refs/remotes/origin/main)" 3)"
check "main is the origin's main" "$(is "$(git -C "$dir" rev-parse refs/remotes/origin/main)" "$main")"
check "the unrelated base was not fetched" "$(is "$(holds "$dir" "$base")" false)"
check "it fetched once" "$(is "$(fetches "$dir")" 1)"
no_stamp

echo 'case: git_reads order alone fetches the complete order histories without a stamp'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$order_reads_history"
history "$dir"
check "it exits 0" "$(is "$status" 0)"
check "HEAD's whole history is available" "$(is "$(git -C "$dir" rev-list --count HEAD)" 4)"
check "main's whole history is available" "$(is "$(git -C "$dir" rev-list --count refs/remotes/origin/main)" 3)"
check "it fetched once" "$(is "$(fetches "$dir")" 1)"
no_stamp

echo 'case: a group named x86-64-worker-image that declares no git_reads fetches nothing and appends no stamp'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$named_history" "$root"
git -C "$dir" remote set-url origin "$work/absent-origin"
history "$dir"
check "it exits 0 despite its unavailable origin" "$(is "$status" 0)"
check "it makes no fetch" "$(is "$(fetches "$dir")" 0)"
check "it leaves HEAD one commit deep" "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"
no_stamp

echo 'case: order and base requirements from separate groups both run'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$(jq -cn --argjson a "$order_history" --argjson b "$base_history" '$a + $b')"
history "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it fetched each required history" "$(is "$(fetches "$dir")" 2)"
check "the unrelated base is present" "$(holds "$dir" "$base")"
check "HEAD's root is present" "$(holds "$dir" "$root")"
check "the whole checkout stays whole when fetching the base" "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" false)"
no_stamp

echo 'case: git_reads order and stamp, in a group of any configuration name, append the real merge-order stamp in every job'
for job in shard browser lint; do
  dir=$(checkout feature --depth=1)
  write_plan "$dir" "$stamp_history" "$root" "$job"
  history "$dir" "$job"
  check "$job exits 0" "$(is "$status" 0)"
  check "$job appends the nonempty stamp in merge order" "$(is "$output" "$(printf 'before=kept\nstamp=%s' "$expected_stamp")")"
  check "$job fetches order history once" "$(is "$(fetches "$dir")" 1)"
done

echo 'case: order fetching already supplies an ancestral base, so it is not fetched twice'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$(jq -cn --argjson a "$stamp_history" --argjson b "$base_history" '$a + $b')" "$root"
history "$dir"
check "it exits 0" "$(is "$status" 0)"
check "only one fetch is needed" "$(is "$(fetches "$dir")" 1)"
check "it appends the real stamp" "$(is "$output" "$(printf 'before=kept\nstamp=%s' "$expected_stamp")")"

echo 'case: a malformed plan fails before fetching or writing outputs'
dir=$(checkout feature --depth=1)
printf '{broken\n' > "$dir/runner/shard-plan/shard-plan.json"
# jq-compatible implementations can use different nonzero parse-error statuses.
set +e
jq -r . "$dir/runner/shard-plan/shard-plan.json" > "$dir/jq.out" 2> "$dir/jq.err"
jq_status=$?
set -e
history "$dir"
check "the fixture's jq parse fails" "$(is "$(is "$jq_status" 0)" false)"
check "jq's parse failure status propagates" "$(is "$status" "$jq_status")"
check "it makes no fetch" "$(is "$(fetches "$dir")" 0)"
no_stamp

echo 'case: a failed order fetch stops before the stamp'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$stamp_history"
git -C "$dir" remote set-url origin "$work/absent-origin"
history "$dir"
check "git's fetch failure propagates" "$(is "$status" 128)"
no_stamp

echo 'case: a failed base fetch stops before any success output'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$base_history" 1111111111111111111111111111111111111111
history "$dir"
check "the fetch helper's real failure propagates" "$(is "$status" 128)"
no_stamp

echo 'case: a plan with no base, whose base-reading group passes the no-base fact, fetches no base'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$marked_history"
no_base "$dir"
git -C "$dir" remote set-url origin "$work/absent-origin"
history "$dir"
check "it exits 0 despite its unavailable origin" "$(is "$status" 0)"
check "it makes no fetch" "$(is "$(fetches "$dir")" 0)"
no_stamp

echo 'case: the no-base fact of the plan or of the group asks for no base, even beside the base flag'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$base_history"
no_base "$dir"
git -C "$dir" remote set-url origin "$work/absent-origin"
history "$dir"
check "a plan with no base: it exits 0" "$(is "$status" 0)"
check "a plan with no base: it makes no fetch" "$(is "$(fetches "$dir")" 0)"
dir=$(checkout feature --depth=1)
write_plan "$dir" '[{"configuration":"base-reader","flags":["--test_env=CI_BASE_SHA"],"comparison":{"kind":"none","commit":null}}]'
git -C "$dir" remote set-url origin "$work/absent-origin"
history "$dir"
check "a group marked with the fact: it exits 0" "$(is "$status" 0)"
check "a group marked with the fact: it makes no fetch" "$(is "$(fetches "$dir")" 0)"
no_stamp

echo 'case: a plan with no base keeps its order fetch and its stamp'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$(jq -cn --argjson a "$stamp_history" --argjson b "$marked_history" '$a + $b')"
no_base "$dir"
history "$dir"
check "it exits 0" "$(is "$status" 0)"
check "it fetched the order histories alone" "$(is "$(fetches "$dir")" 1)"
check "HEAD's whole history is available" "$(is "$(git -C "$dir" rev-list --count HEAD)" 4)"
check "the unrelated base was not fetched" "$(is "$(holds "$dir" "$base")" false)"
check "it appends the real stamp" "$(is "$output" "$(printf 'before=kept\nstamp=%s' "$expected_stamp")")"

echo 'case: a base asked for that is no whole commit fails before any fetch or output'
for plan_base in '' "${base:0:12}"; do
  dir=$(checkout feature --depth=1)
  write_plan "$dir" "$(jq -cn --argjson a "$stamp_history" --argjson b "$base_history" '$a + $b')" "$plan_base"
  history "$dir"
  check "ci_base_sha '$plan_base': it exits 1" "$(is "$status" 1)"
  check "ci_base_sha '$plan_base': it makes no fetch" "$(is "$(fetches "$dir")" 0)"
  no_stamp
done
dir=$(checkout feature --depth=1)
write_plan "$dir" "$base_history"
jq 'del(.ci_base_sha)' "$dir/runner/shard-plan/shard-plan.json" > "$dir/plan.json"
mv "$dir/plan.json" "$dir/runner/shard-plan/shard-plan.json"
history "$dir"
check "no ci_base_sha: it exits 1" "$(is "$status" 1)"
check "no ci_base_sha: it makes no fetch" "$(is "$(fetches "$dir")" 0)"
no_stamp

echo 'case: a missing fetch helper cannot silently satisfy a base requirement'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$base_history"
rm "$dir/.github/scripts/fetch-depth-if-shallow.sh"
history "$dir"
check "the missing executable fails" "$(is "$status" 127)"
no_stamp

echo 'case: a missing stamp helper cannot emit a successful stamp'
dir=$(checkout feature --depth=1)
write_plan "$dir" "$stamp_history"
rm "$dir/scripts/daemon-contract-order.sh"
history "$dir"
check "the missing stamp script fails" "$(is "$status" 127)"
no_stamp

echo 'case: a real stamp refusal propagates without a success output'
dir=$(checkout duplicate --depth=1)
write_plan "$dir" "$stamp_history"
history "$dir"
check "the stamp helper's refusal propagates" "$(is "$status" 1)"
check "it names the duplicate contract id" "$(contains "$err" 'holds two entries of the id 20260303000000')"
no_stamp

echo 'case: an order request in a whole clone retains the unshallow refusal'
dir=$(checkout feature)
write_plan "$dir" "$stamp_history"
history "$dir"
check "git's unshallow refusal propagates" "$(is "$status" 128)"
no_stamp

summary 'ci-entry-history CLI: selected histories, real stamps, no-fetch cases and failures'
