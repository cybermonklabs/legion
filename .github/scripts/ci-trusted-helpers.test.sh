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
driver=bazel/casecap/capture_bun_registrations.py
inventory_helper=bazel/workflow-inventory.sh
inventory_dispatcher=.github/scripts/ci-bun-inventory.sh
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
  git -C "$origin" checkout -q "$head" -- proposed.txt bazel "$inventory_dispatcher"
  merge=$(git -C "$origin" commit-tree "$(git -C "$origin" write-tree)" -p "$base" -p "$head" -m merge)
  git -C "$origin" update-ref "refs/pull/$number/merge" "$merge"
  git -C "$origin" reset -q --hard
  git -C "$origin" checkout -q main
  printf '%s\n' "$merge"
}

for helper in .github/actions/setup-bazel/action.yml .github/actions/remote-cache-drain/action.yml \
  bazel/stage-change-base.py bazel/test-inventory.sh .github/scripts/ci-selection-inputs.py \
  .github/scripts/ci-required.py .github/scripts/ci-package-parts.py .github/scripts/ci-oom-kills.sh bazel/tools/test-docker.sh; do
  mkdir -p "$origin/${helper%/*}"
  printf 'trusted helper\n' > "$origin/$helper"
done
chmod +x "$origin/.github/scripts/ci-oom-kills.sh"
printf '1.0.0\n' > "$origin/.bazelversion"
printf 'package()\n' > "$origin/bazel/BUILD.bazel"
mkdir -p "$origin/.github/workflows"
cat > "$origin/.github/workflows/ci.yaml" <<'YAML'
jobs:
  ci:
    steps:
      - name: Check test inventory against the comparison base
        run: |
          set -euo pipefail
          if [[ -n ${LEGION_PACKAGE_TESTS:-} ]]; then exit 0; fi
          scratch=$(mktemp -d "$RUNNER_TEMP/legacy.XXXXXXXX")
          tree=$scratch/source
          git worktree add --quiet --detach "$tree" "$TESTED_SHA"
          trap 'git worktree remove --force "$tree"' EXIT
          cp -- "$GITHUB_WORKSPACE/bazel/"{check-inventory.sh,size_ratchet.py} "$tree/bazel/"
          (cd "$tree" && exec bash bazel/check-inventory.sh)
YAML
old_base=$(commit 'before the inventory helper')

git -C "$origin" checkout -q -b proposal
printf 'proposed source\n' > "$origin/proposed.txt"
cp -- "$script_dir/../../$inventory_dispatcher" "$origin/$inventory_dispatcher"
helperless_head=$(commit 'the proposed source')
printf 'echo "the proposed helper ran"\n' > "$origin/bazel/check-inventory.sh"
printf 'proposed module\n' > "$origin/bazel/size_ratchet.py"
mkdir -p "$origin/bazel/casecap"
printf 'print("the proposed capture ran", flush=True)\nraise SystemExit(1)\n' > "$origin/$driver"
printf 'echo "the proposed workflow helper ran"\nexit 1\n' > "$origin/$inventory_helper"
head=$(commit 'the proposed inventory helper')
printf 'echo "the proposed inventory dispatcher ran"\nexit 0\n' > "$origin/$inventory_dispatcher"
untrusted_bootstrap_head=$(commit 'replace only the proposed pre-adoption dispatcher')

git -C "$origin" checkout -q main
printf '2.0.0\n' > "$origin/.bazelversion"
cat > "$origin/bazel/check-inventory.sh" <<'SH'
[[ $# == 0 ]] || exit 2
echo "the trusted helper ran with the $(cat bazel/size_ratchet.py) on the $(cat proposed.txt)"
SH
printf 'trusted module\n' > "$origin/bazel/size_ratchet.py"
mkdir -p "$origin/.worktrees/source"
printf 'tracked file\n' > "$origin/.worktrees/source/proposed.txt"
source_base=$(commit 'the inventory helper and a tracked checkout path')
rm -r "$origin/.worktrees"
new_base=$(commit 'no tracked checkout path')

git -C "$origin" checkout -q -b elsewhere "$old_base"
printf 'echo "a helper from outside the target ran"\n' > "$origin/bazel/check-inventory.sh"
outside=$(commit 'never on the target branch')
git -C "$origin" checkout -q main

mkdir -p "$origin/bazel/"{bun,casecap}
printf 'print("the partial capture ran", flush=True)\nraise SystemExit(1)\n' > "$origin/$driver"
partial_base=$(commit 'partial trusted Bun protocol')
printf 'trusted recorder\n' > "$origin/bazel/bun/registration-mode.sh"
printf 'trusted recorder\n' > "$origin/bazel/bun/registrations.ts"
cp -- "$script_dir/../../$inventory_helper" "$origin/$inventory_helper"
cp -- "$script_dir/../../$inventory_dispatcher" "$origin/$inventory_dispatcher"
cat > "$origin/$driver" <<'PY'
import os
from pathlib import Path
import sys

base = os.environ["LEGION_BASE_SHA"]
head = os.environ["TESTED_SHA"]
artifact = Path(os.environ["RUNNER_TEMP"]) / "bun-inventory-artifact"
if sys.argv[1:] != ["--base", base, "--head", head, "--workflow-artifact", "--out", str(artifact)]:
    raise SystemExit("capture used the wrong comparison or artifact path")
artifact.mkdir()
(artifact / "workflow.json").write_text(f"{base} {head}\n")
print("the trusted capture ran")
PY
cat > "$origin/bazel/check-inventory.sh" <<'SH'
set -euo pipefail
mode=source
if [[ ${1:-} == --bun-action-budgets ]]; then
  mode=action
  shift
fi
[[ $# == 2 && $1 == --bun-artifact && $2 == /* ]]
[[ $(<"$2/workflow.json") == "$LEGION_BASE_SHA $TESTED_SHA" ]]
[[ $(cat bazel/size_ratchet.py) == 'trusted module' && $(cat proposed.txt) == 'proposed source' ]]
printf 'the trusted %s consumer read the artifact\n' "$mode"
SH
adopted_base=$(commit 'complete trusted Bun protocol')
git -C "$origin" checkout -q --detach "$adopted_base"
git -C "$origin" checkout -q "$head" -- proposed.txt bazel/check-inventory.sh bazel/size_ratchet.py "$driver" "$inventory_helper"
printf 'echo "the proposed inventory dispatcher ran"\nexit 1\n' > "$origin/$inventory_dispatcher"
adopted_head=$(commit 'proposal with replacements for the trusted helpers')
git -C "$origin" checkout -q main

merge=$(merge_of "$new_base" "$head" 7)
outside_merge=$(merge_of "$outside" "$head" 8)
base_lacks_merge=$(merge_of "$old_base" "$head" 9)
both_lack_merge=$(merge_of "$old_base" "$helperless_head" 10)
source_merge=$(merge_of "$source_base" "$head" 11)
removes_source_merge=$(git -C "$origin" commit-tree "$merge^{tree}" -p "$source_base" -p "$head" -m merge)
git -C "$origin" update-ref refs/pull/12/merge "$removes_source_merge"
adds_source_merge=$(git -C "$origin" commit-tree "$source_merge^{tree}" -p "$new_base" -p "$head" -m merge)
git -C "$origin" update-ref refs/pull/13/merge "$adds_source_merge"
partial_merge=$(merge_of "$partial_base" "$head" 14)
adopted_merge=$(merge_of "$adopted_base" "$adopted_head" 15)
untrusted_bootstrap_merge=$(merge_of "$new_base" "$untrusted_bootstrap_head" 16)

job_steps=(
  'Find the comparison base'
  'Verify CI helper paths'
  'Capture Bun registrations against the comparison base'
  'Check test inventory against the comparison base'
  'Check Bun action budgets against the comparison base'
)
python3 -B - "$workflow" "$script_dir/../../REPO.bazel" "$work" "${job_steps[@]}" <<'PY'
import ast
from pathlib import Path
from shlex import quote
import sys

import yaml

workflow, repo, work = map(Path, sys.argv[1:4])
job = yaml.safe_load(workflow.read_text())["jobs"]["ci"]
steps = job["steps"]


def named_step(name):
    found = [step for step in steps if step.get("name") == name]
    if len(found) != 1:
        sys.exit(f"ci.yaml has {len(found)} steps named {name!r}, not 1")
    return found[0]


checkout = named_step("Check out the pull request merge commit")
reserve = named_step("Reserve the merge checkout directory")
if (steps.index(reserve) >= steps.index(checkout) or reserve.get("working-directory") != "." or
        reserve.get("if") != checkout["if"] or checkout["if"] != "github.event_name == 'pull_request'"):
    sys.exit("Reserve the PR checkout in the workspace root before checking out the merge")
path = checkout["with"]["path"]
if (path != ".worktrees/source" or
        job["defaults"]["run"]["working-directory"] != "${{ github.event_name == 'pull_request' && '.worktrees/source' || '.' }}"):
    sys.exit("Keep the proposed checkout under .worktrees so base queries do not scan it")
ignored = [ast.literal_eval(call.args[0]) for call in ast.walk(ast.parse(repo.read_text()))
           if isinstance(call, ast.Call) and isinstance(call.func, ast.Name) and call.func.id == "ignore_directories"]
if len(ignored) != 1 or Path(path).parts[0] not in ignored[0]:
    sys.exit("REPO.bazel must list the merge checkout's parent in ignore_directories")

(work / "reserve.sh").write_text(reserve["run"])
for index, name in enumerate(sys.argv[4:]):
    step = named_step(name)
    env = step.get("env", {})
    mode = env.get("LEGION_INVENTORY_STEP")
    prefix = ""
    if mode is not None:
        prefix = f"export LEGION_INVENTORY_STEP={quote(mode)}\n"
        if mode in ("source", "action"):
            if env.get("BUN_INVENTORY_BINDING") != "${{ steps.bun-inventory-capture.outputs.binding }}":
                sys.exit(f"{name} must use the capture step's artifact binding")
    (work / f"step-{index}.sh").write_text(prefix + step["run"])
PY

checkout() {
  local directory=$1 want=$2
  rm -rf "$directory"
  git init -q "$directory"
  git -C "$directory" remote add origin "file://$origin"
  git -C "$directory" fetch -q --no-tags --depth=1 --filter=blob:none origin "$want"
  git -C "$directory" checkout -q --detach FETCH_HEAD
}

cases=()
run_job() {
  local case=$1 number=$2 event_base=$3 tested=$4 root="$work/$1/root" proposed i name line status=0
  local binding= step_output
  cases+=("$case")
  proposed=$(git -C "$origin" rev-parse "$tested^2")
  mkdir -p "$work/$case/temp"
  checkout "$root" "$event_base"
  (cd "$root" && bash -e "$work/reserve.sh")
  checkout "$root/.worktrees/source" "refs/pull/$number/merge"
  : > "$work/$case/env"
  for i in "${!job_steps[@]}"; do
    name=${job_steps[i]}
    step_output="$work/$case/step-$i.out"
    (
      export GITHUB_EVENT_NAME=pull_request GITHUB_REF="refs/pull/$number/merge" GITHUB_SHA="$tested"
      export GITHUB_WORKFLOW_SHA="$tested"
      export GITHUB_BASE_REF=main GITHUB_WORKSPACE="$root" GITHUB_ENV="$work/$case/env"
      export RUNNER_TEMP="$work/$case/temp" BAZEL=/bin/false LEGION_TARGET_BAZEL=/bin/false
      export GITHUB_ACTIONS=true LEGION_PACKAGE_TESTS="${5:-}"
      export GITHUB_OUTPUT="$step_output" BUN_INVENTORY_BINDING="$binding"
      export PR_HEAD="$proposed" PR_NUMBER="$number" PR_BASE_REF=main PR_BASE="$event_base" PUSH_HEAD=
      while IFS= read -r line; do export "${line?}"; done < "$work/$case/env"
      cd "$root/.worktrees/source"
      exec bash -e "$work/step-$i.sh"
    ) >> "$work/$case/output" 2>&1 || status=$?
    [[ "$status" == 0 ]] || break
    if [[ "$name" == 'Capture Bun registrations against the comparison base' && -s "$step_output" ]]; then
      binding=$(sed -n 's/^binding=//p' "$step_output")
    fi
    if [[ "$case" == missing-artifact && "$name" == 'Check test inventory against the comparison base' ]]; then
      mv -- "$work/$case/temp/bun-inventory-artifact" "$work/$case/withheld-artifact"
    fi
  done
  printf '%s\n' "$tested" > "$work/$case/tested"
  printf '%s\n' "$status" > "$work/$case/status"
  printf '%s\n' "$name" > "$work/$case/last-step"
}

root_commit() { git -C "$work/$1/root" rev-parse HEAD; }
tested_tree_kept() {
  local changes tree="$work/$1/root/.worktrees/source"
  changes=$(git -C "$tree" status --porcelain)
  check "the checkout still holds the merge commit" "$(is "$(git -C "$tree" rev-parse HEAD)" "$(<"$work/$1/tested")")"
  check "the tested tree's files and index match its commit" "$(is "$changes" '')"
  check "the tested tree keeps its own proposed.txt" "$(is "$(<"$tree/proposed.txt")" 'proposed source')"
}
refused() {
  local case=$1 reason=$2 want_root=$3
  check "the job fails" "$(is "$([[ "$(<"$work/$case/status")" != 0 ]] && echo failed)" failed)"
  check "it stops before the inventory check" "$(is "$(<"$work/$case/last-step")" 'Verify CI helper paths')"
  check "it says why" "$(contains "$(<"$work/$case/output")" "$reason")"
  check "the root holds the expected commit" "$(is "$(root_commit "$case")" "$want_root")"
  tested_tree_kept "$case"
}
ran='the trusted helper ran with the trusted module on the proposed source'

echo "case: the event names a base from before the helper"
run_job stale 7 "$old_base" "$merge"
check "the job passes" "$(is "$(<"$work/stale/status")" 0)"
check "the tested base's helpers run on the proposed source" "$(contains "$(<"$work/stale/output")" "$ran")"
check "the root holds the tested base" "$(is "$(root_commit stale)" "$new_base")"
check "Bazel's version is the tested base's" "$(is "$(grep '^USE_BAZEL_VERSION=' "$work/stale/env")" USE_BAZEL_VERSION=2.0.0)"
tested_tree_kept stale

echo "case: the required pull request uses the source check before adoption"
run_job current 7 "$new_base" "$merge" required
check "the job passes" "$(is "$(<"$work/current/status")" 0)"
check "the tested base's helpers run on the proposed source" "$(contains "$(<"$work/current/output")" "$ran")"
check "an entirely pre-adoption base leaves no workflow artifact" \
  "$(is "$([[ -e "$work/current/temp/bun-inventory-artifact" ]] && echo present || echo absent)" absent)"
check "the root holds the tested base" "$(is "$(root_commit current)" "$new_base")"

echo "case: the proposed dispatcher cannot replace the pre-adoption bootstrap"
run_job untrusted-bootstrap 16 "$new_base" "$untrusted_bootstrap_merge" required
check "the job fails before the candidate dispatcher can run" "$(is "$(<"$work/untrusted-bootstrap/status")" 1)"
check "the dispatcher mismatch has its own failure" \
  "$(contains "$(<"$work/untrusted-bootstrap/output")" 'Bun inventory bootstrap dispatcher does not match')"
check "the job stops at capture" \
  "$(is "$(<"$work/untrusted-bootstrap/last-step")" 'Capture Bun registrations against the comparison base')"

echo "case: the merge commit's first parent is outside the target branch"
run_job outside 8 "$new_base" "$outside_merge"
refused outside 'outside the history of the pull request target' "$new_base"

echo "case: the tested base lacks a helper that the pull request adds"
run_job base-lacks 9 "$old_base" "$base_lacks_merge"
refused base-lacks "::error::The tested base $old_base does not have the CI helper bazel/check-inventory.sh" "$old_base"

echo "case: the tested base and the pull request both lack a helper"
run_job both-lack 10 "$old_base" "$both_lack_merge"
refused both-lack "::error::The tested base $old_base does not have the CI helper bazel/check-inventory.sh" "$old_base"

check_reservation_refused() {
  local result=accepted
  (cd "$work/$1" && bash -e "$work/reserve.sh") 2>/dev/null || result=refused
  check "$2" "$(is "$result" refused)"
}

echo "case: the event's base already owns the checkout path"
checkout "$work/occupied" "$source_base"
check_reservation_refused occupied "the reservation refuses an existing directory"
check "the tracked file survives" "$(is "$(<"$work/occupied/.worktrees/source/proposed.txt")" 'tracked file')"
mkdir "$work/linked"
ln -s "$work/occupied" "$work/linked/.worktrees"
check_reservation_refused linked "the reservation refuses a symlink to a directory"

echo "case: the tested base tracks .worktrees"
run_job source-tested 12 "$old_base" "$removes_source_merge"
refused source-tested "::error::Commit $source_base tracks .worktrees" "$old_base"

echo "case: the pull request adds .worktrees"
run_job source-added 13 "$new_base" "$adds_source_merge"
refused source-added "::error::The pull request's merge tracks .worktrees" "$new_base"

echo "case: the pull request adds .worktrees, and the event names a base from before the helper"
run_job source-added-stale 13 "$old_base" "$adds_source_merge"
refused source-added-stale "::error::The pull request's merge tracks .worktrees" "$new_base"

echo "case: the required pull request uses the trusted producer and both consumers"
run_job adopted 15 "$adopted_base" "$adopted_merge" required
check "the job passes" "$(is "$(<"$work/adopted/status")" 0)"
for result in 'the trusted capture ran' 'the trusted source consumer read the artifact' 'the trusted action consumer read the artifact'; do
  check "$result exactly once" "$(is "$(grep -Fxc "$result" "$work/adopted/output" || true)" 1)"
done
tested_tree_kept adopted

echo "case: the artifact disappears between the consumers"
run_job missing-artifact 15 "$adopted_base" "$adopted_merge" required
check "the action step fails" "$(is "$(<"$work/missing-artifact/status")" 1)"
check "the job reaches the required action step" \
  "$(is "$(<"$work/missing-artifact/last-step")" 'Check Bun action budgets against the comparison base')"
check "the action step refuses the missing artifact" \
  "$(contains "$(<"$work/missing-artifact/output")" 'The required workflow capture artifact is missing')"

echo "case: the trusted comparison base has only part of the protocol"
run_job partial-protocol 14 "$partial_base" "$partial_merge" required
check "capture fails" "$(is "$(<"$work/partial-protocol/status")" 1)"
check "the job stops at capture" \
  "$(is "$(<"$work/partial-protocol/last-step")" 'Capture Bun registrations against the comparison base')"
check "capture names the incomplete protocol" \
  "$(contains "$(<"$work/partial-protocol/output")" "Commit $partial_base has an incomplete Bun registration protocol")"
check "the incomplete capture does not run" \
  "$(is "$(grep -Fxc 'the partial capture ran' "$work/partial-protocol/output" || true)" 0)"

for case in "${cases[@]}"; do
  untrusted='the proposed helper ran|the proposed workflow helper ran|the proposed inventory dispatcher ran|a helper from outside the target ran|the proposed capture ran'
  check "no helper from outside the target ran ($case)" \
    "$(is "$(grep -c -E "$untrusted" "$work/$case/output" || true)" 0)"
done

if (( FAIL > 0 )); then
  for case in "${cases[@]}"; do
    printf -- '--- output of %s\n' "$case"
    cat "$work/$case/output"
    git -C "$work/$case/root/.worktrees/source" status --short
  done
fi
summary "the ci job's trusted helpers"
