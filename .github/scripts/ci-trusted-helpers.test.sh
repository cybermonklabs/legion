#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
workflow="$script_dir/../workflows/ci.yaml"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.com
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.com

origin="$work/origin"
git init -q -b main "$origin"
git -C "$origin" config uploadpack.allowFilter true
git -C "$origin" config uploadpack.allowAnySHA1InWant true

commit() {
  git -C "$origin" add -A
  git -C "$origin" commit -q -m "$1"
  git -C "$origin" rev-parse HEAD
}

merge_of() {
  local base=$1 head=$2 number=$3 merge
  git -C "$origin" checkout -q --detach "$base"
  git -C "$origin" checkout -q "$head" -- proposed.txt bazel
  merge=$(git -C "$origin" commit-tree "$(git -C "$origin" write-tree)" -p "$base" -p "$head" -m merge)
  git -C "$origin" update-ref "refs/pull/$number/merge" "$merge"
  git -C "$origin" reset -q --hard
  git -C "$origin" checkout -q main
  printf '%s\n' "$merge"
}

mkdir -p "$origin/bazel"
printf '1.0.0\n' > "$origin/.bazelversion"
printf 'package()\n' > "$origin/bazel/BUILD.bazel"
old_base=$(commit 'before the inventory helper')

git -C "$origin" checkout -q -b proposal
printf 'proposed source\n' > "$origin/proposed.txt"
printf 'echo "the proposed helper ran"\n' > "$origin/bazel/check-inventory.sh"
printf 'proposed module\n' > "$origin/bazel/size_ratchet.py"
head=$(commit 'the pull request')

git -C "$origin" checkout -q main
printf '2.0.0\n' > "$origin/.bazelversion"
cat > "$origin/bazel/check-inventory.sh" <<'SH'
echo "the trusted helper ran with the $(cat bazel/size_ratchet.py) on the $(cat proposed.txt)"
SH
printf 'trusted module\n' > "$origin/bazel/size_ratchet.py"
new_base=$(commit 'the inventory helper')

git -C "$origin" checkout -q -b elsewhere "$old_base"
printf 'echo "a helper from outside the target ran"\n' > "$origin/bazel/check-inventory.sh"
outside=$(commit 'never on the target branch')
git -C "$origin" checkout -q main

merge=$(merge_of "$new_base" "$head" 7)
outside_merge=$(merge_of "$outside" "$head" 8)

step_script() {
  python3 -B - "$workflow" "$1" <<'PY'
import sys

import yaml

steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["ci"]["steps"]
found = [step["run"] for step in steps if step.get("name") == sys.argv[2]]
if len(found) != 1:
    sys.exit(f"ci.yaml has {len(found)} steps named {sys.argv[2]!r}, not 1")
print(found[0])
PY
}

checkout() {
  local directory=$1 want=$2
  git init -q "$directory"
  git -C "$directory" remote add origin "file://$origin"
  git -C "$directory" fetch -q --no-tags --depth=1 --filter=blob:none origin "$want"
  git -C "$directory" checkout -q --detach FETCH_HEAD
}

run_job() {
  local case=$1 number=$2 event_base=$3 tested=$4 root="$work/$1/root" name line status=0
  mkdir -p "$work/$case/temp"
  checkout "$root" "$event_base"
  checkout "$root/source" "refs/pull/$number/merge"
  : > "$work/$case/env"
  for name in 'Find the comparison base' 'Verify CI helper paths' 'Check test inventory against the comparison base'; do
    step_script "$name" > "$work/$case/step.sh"
    (
      export GITHUB_EVENT_NAME=pull_request GITHUB_REF="refs/pull/$number/merge" GITHUB_SHA="$tested"
      export GITHUB_BASE_REF=main GITHUB_WORKSPACE="$root" GITHUB_ENV="$work/$case/env"
      export RUNNER_TEMP="$work/$case/temp" BAZEL=/bin/false LEGION_TARGET_BAZEL=/bin/false
      export PR_HEAD="$head" PR_NUMBER="$number" PR_BASE_REF=main PR_BASE="$event_base" PUSH_HEAD=
      while IFS= read -r line; do export "${line?}"; done < "$work/$case/env"
      cd "$root/source"
      exec bash -e "$work/$case/step.sh"
    ) >> "$work/$case/output" 2>&1 || status=$?
    [[ "$status" == 0 ]] || break
  done
  printf '%s\n' "$status" > "$work/$case/status"
  printf '%s\n' "$name" > "$work/$case/last-step"
}

root_commit() { git -C "$work/$1/root" rev-parse HEAD; }
ran='the trusted helper ran with the trusted module on the proposed source'

echo "case: the event names a base from before the helper"
run_job stale 7 "$old_base" "$merge"
check "the job passes" "$(is "$(<"$work/stale/status")" 0)"
check "the tested base's helpers run on the proposed source" "$(contains "$(<"$work/stale/output")" "$ran")"
check "the root holds the tested base" "$(is "$(root_commit stale)" "$new_base")"
check "Bazel's version is the tested base's" "$(is "$(grep '^USE_BAZEL_VERSION=' "$work/stale/env")" USE_BAZEL_VERSION=2.0.0)"
check "source/ still holds the merge commit" "$(is "$(git -C "$work/stale/root/source" rev-parse HEAD)" "$merge")"

echo "case: the event names the tested base"
run_job current 7 "$new_base" "$merge"
check "the job passes" "$(is "$(<"$work/current/status")" 0)"
check "the tested base's helpers run on the proposed source" "$(contains "$(<"$work/current/output")" "$ran")"
check "the root holds the tested base" "$(is "$(root_commit current)" "$new_base")"

echo "case: the merge commit's first parent is outside the target branch"
run_job outside 8 "$new_base" "$outside_merge"
check "the job fails" "$(is "$([[ "$(<"$work/outside/status")" != 0 ]] && echo failed)" failed)"
check "it stops before the inventory check" "$(is "$(<"$work/outside/last-step")" 'Verify CI helper paths')"
check "it says why" "$(contains "$(<"$work/outside/output")" 'outside the history of the pull request target')"
check "the root keeps the event's base" "$(is "$(root_commit outside)" "$new_base")"

for case in stale current outside; do
  check "no helper from outside the target ran ($case)" \
    "$(is "$(grep -c -E 'the proposed helper ran|a helper from outside the target ran' "$work/$case/output" || true)" 0)"
done

if (( FAIL > 0 )); then
  for case in stale current outside; do
    printf -- '--- output of %s\n' "$case"
    cat "$work/$case/output"
  done
fi
summary "the ci job's trusted helpers"
