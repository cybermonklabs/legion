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
# A job with package tests checks the inventory only when the planner says this job checks it.
printf 'import sys\nsys.exit(0 if sys.argv[1:] == ["inventory"] else 1)\n' > "$origin/.github/scripts/ci-package-parts.py"
cp "$script_dir/ci-merge.py" "$origin/.github/scripts/ci-merge.py"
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
if [[ ${FIXTURE_FAILING_CHECK:-} == "$mode" ]]; then
  printf 'the trusted %s consumer failed\n' "$mode"
  exit 1
fi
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
  'Check test inventory beside Build and test'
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
    if mode in ("source", "action"):
        if env.get("BUN_INVENTORY_BINDING") != "${{ steps.bun-inventory-capture.outputs.binding }}":
            sys.exit(f"{name} must use the capture step's artifact binding")
    # A value that GitHub computes comes from run_job; the step's literal values are its own.
    prefix = "".join(f"export {key}={quote(str(value))}\n" for key, value in env.items() if "${{" not in str(value))
    (work / f"step-{index}.sh").write_text(prefix + step["run"])

# The three inventory steps run one script; only their variables differ.
inventory_names = ("Capture Bun registrations against the comparison base", "Check test inventory against the comparison base",
                   "Check Bun action budgets against the comparison base")
if len({named_step(name)["run"] for name in inventory_names}) != 1:
    sys.exit("The three inventory steps must run the same script")
# The inventory overlaps Build and test only between the background step and the wait right after it.
names = [step.get("name") or step.get("wait") for step in steps]
build = names.index("Build and test")
if not names.index("Check test inventory beside Build and test") < build or names[build + 1] != "inventory-beside-build":
    sys.exit("The background inventory must start before Build and test, and its wait must follow Build and test")
switch = "LEGION_INVENTORY_OWN_OUTPUT_BASES"
if (named_step("Check test inventory beside Build and test").get("env", {}).get(switch) != "true" or
        any(switch in named_step(name).get("env", {}) for name in inventory_names)):
    sys.exit(f"Only the background inventory sets {switch}")
# The comparison base's helper writes the inventory's Bazel wrapper.
lines = (repo.parent / "bazel/workflow-inventory.sh").read_text().splitlines()
start = lines.index("""cat > "$scratch/inventory-bazel" <<'SH'""")
(work / "inventory-wrapper.sh").write_text("\n".join(lines[start + 1:lines.index("SH", start)]) + "\n")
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
  local binding='' step_output given=("${@:5}")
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
      export GITHUB_ACTIONS=true
      export GITHUB_OUTPUT="$step_output" BUN_INVENTORY_BINDING="$binding"
      export PR_HEAD="$proposed" PR_NUMBER="$number" PR_BASE_REF=main PR_BASE="$event_base" PUSH_HEAD=
      while IFS= read -r line; do export "${line?}"; done < "$work/$case/env"
      if (( ${#given[@]} > 0 )); then export "${given[@]}"; fi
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
adopted_source='the trusted source consumer read the artifact'
# The source check: the base's own step before adoption, the trusted consumer after it.
inventories() { grep -cxF -e "$ran" -e "$adopted_source" "$work/$1/output" || true; }
in_foreground() {
  check "the inventory runs once ($1)" "$(is "$(inventories "$1")" 1)"
  check "the background step leaves it to the foreground steps ($1)" \
    "$(contains "$(<"$work/$1/output")" 'The steps before Build and test checked the test inventory.')"
}

echo "case: the event names a base from before the helper"
run_job stale 7 "$old_base" "$merge"
check "the job passes" "$(is "$(<"$work/stale/status")" 0)"
check "the tested base's helpers run on the proposed source" "$(contains "$(<"$work/stale/output")" "$ran")"
check "the root holds the tested base" "$(is "$(root_commit stale)" "$new_base")"
check "Bazel's version is the tested base's" "$(is "$(grep '^USE_BAZEL_VERSION=' "$work/stale/env")" USE_BAZEL_VERSION=2.0.0)"
tested_tree_kept stale
in_foreground stale

echo "case: the required pull request uses the source check before adoption"
run_job current 7 "$new_base" "$merge" LEGION_PACKAGE_TESTS=required
check "the job passes" "$(is "$(<"$work/current/status")" 0)"
check "the tested base's helpers run on the proposed source" "$(contains "$(<"$work/current/output")" "$ran")"
check "an entirely pre-adoption base leaves no workflow artifact" \
  "$(is "$([[ -e "$work/current/temp/bun-inventory-artifact" ]] && echo present || echo absent)" absent)"
check "the root holds the tested base" "$(is "$(root_commit current)" "$new_base")"
in_foreground current

beside_given=(LEGION_PACKAGE_TESTS=required LEGION_BUILD_SERVICE=true ACTIONS_ID_TOKEN_REQUEST_URL=https://token.invalid)
echo "case: Build and test runs on the build service"
run_job beside 15 "$adopted_base" "$adopted_merge" "${beside_given[@]}"
check "the job passes" "$(is "$(<"$work/beside/status")" 0)"
check "the foreground steps leave the inventory to the background step" \
  "$(contains "$(<"$work/beside/output")" 'so the step beside it checks the test inventory.')"
for result in 'the trusted capture ran' "$adopted_source" 'the trusted action consumer read the artifact'; do
  check "$result exactly once" "$(is "$(grep -Fxc "$result" "$work/beside/output" || true)" 1)"
done
check "the capture runs before both checks" \
  "$(is "$(grep -Fx -e 'the trusted capture ran' -e "$adopted_source" -e 'the trusted action consumer read the artifact' \
    "$work/beside/output" | head -n 1)" 'the trusted capture ran')"
check "the background step runs it last" "$(is "$(<"$work/beside/last-step")" 'Check test inventory beside Build and test')"
check "the background step removes its checkouts" \
  "$(is "$(git -C "$work/beside/root/.worktrees/source" worktree list --porcelain | grep -c '^worktree ')" 1)"
tested_tree_kept beside

echo "case: beside Build and test, the source check fails"
run_job beside-source-fails 15 "$adopted_base" "$adopted_merge" "${beside_given[@]}" FIXTURE_FAILING_CHECK=source
check "the background step fails" "$(is "$(<"$work/beside-source-fails/status")" 1)"
check "the background step is the one that fails" \
  "$(is "$(<"$work/beside-source-fails/last-step")" 'Check test inventory beside Build and test')"
check "the source check ran and failed" \
  "$(is "$(grep -Fxc 'the trusted source consumer failed' "$work/beside-source-fails/output" || true)" 1)"
check "the action check still runs after it" \
  "$(is "$(grep -Fxc 'the trusted action consumer read the artifact' "$work/beside-source-fails/output" || true)" 1)"

echo "case: a comparison base without the dispatcher keeps the inventory before Build and test"
run_job beside-before-adoption 7 "$new_base" "$merge" "${beside_given[@]}"
check "the job passes" "$(is "$(<"$work/beside-before-adoption/status")" 0)"
in_foreground beside-before-adoption

for given in LEGION_BUILD_SERVICE=true LEGION_BUILD_SERVICE=false; do
  echo "case: a pull request with package tests, an OIDC token for false only, and $given"
  run_job "package-${given#*=}" 15 "$adopted_base" "$adopted_merge" LEGION_PACKAGE_TESTS=required "$given" \
    "ACTIONS_ID_TOKEN_REQUEST_URL=$([[ $given == *false ]] && echo https://token.invalid)"
  check "the job passes" "$(is "$(<"$work/package-${given#*=}/status")" 0)"
  in_foreground "package-${given#*=}"
done

echo "case: beside Build and test, the inventory's Bazel wrapper gives each of its servers an output base of its own"
wrapper_dir=$(mktemp -d "$work/wrapper.XXXXXXXX")
cp "$work/inventory-wrapper.sh" "$wrapper_dir/inventory-bazel"
chmod +x "$wrapper_dir/inventory-bazel"
mkdir -p "$work/wrapper-tree-a" "$work/wrapper-tree-b" "$work/wrapper-workspace"
tree_a=$(cd "$work/wrapper-tree-a" && pwd -P)
tree_b=$(cd "$work/wrapper-tree-b" && pwd -P)
wrapper_workspace=$(cd "$work/wrapper-workspace" && pwd -P)
for kind in inventory target; do
  cat > "$work/stub-$kind-bazel" <<STUB
#!/usr/bin/env bash
printf '%s|%s|%s\n' $kind "\$(pwd -P)" "\$*" >> "\$WRAPPER_CALLS"
STUB
  chmod +x "$work/stub-$kind-bazel"
done
call_wrapper() {
  local dir=$1 switch=$2
  shift 2
  (cd "$dir" && LEGION_INVENTORY_OWN_OUTPUT_BASES=$switch LEGION_INVENTORY_BAZEL="$work/stub-inventory-bazel" \
    LEGION_TARGET_BAZEL="$work/stub-target-bazel" LEGION_INVENTORY_TRUSTED_TREE="$wrapper_workspace" \
    WRAPPER_CALLS="$work/wrapper-calls" "$wrapper_dir/inventory-bazel" "$@")
  tail -n 1 "$work/wrapper-calls"
}
output_base_of() { sed -n 's/^[a-z]*|[^|]*|--output_base=\([^ ]*\) .*/\1/p' <<< "$1"; }
check "without the switch it passes each call on unchanged" \
  "$(is "$(call_wrapper "$tree_a" '' query //...)" "inventory|$tree_a|query //...")"
check "the compiler build goes unchanged to the trusted workspace" \
  "$(is "$(call_wrapper "$tree_a" '' build //bazel/bun:typescript)" "target|$wrapper_workspace|build //bazel/bun:typescript")"
first=$(call_wrapper "$tree_a" true query //...)
base_a=$(output_base_of "$first")
check "with the switch a query gets an output base before its command" \
  "$(is "$first" "inventory|$tree_a|--output_base=$base_a query //...")"
check "that output base is in the wrapper's own directory" "$(is "${base_a%/*}" "$wrapper_dir/output-bases")"
check "a second call in the same tree reaches the same server" "$(is "$(call_wrapper "$tree_a" true query //...)" "$first")"
base_b=$(output_base_of "$(call_wrapper "$tree_b" true query //...)")
check "another tree gets another output base in the same directory" \
  "$(is "$([[ -n $base_b && $base_b != "$base_a" && ${base_b%/*} == "$wrapper_dir/output-bases" ]] && echo own)" own)"
compiler=$(call_wrapper "$tree_a" true build //bazel/bun:typescript)
base_compiler=$(output_base_of "$compiler")
check "the compiler build in the trusted workspace gets an output base of its own" \
  "$(is "$compiler" "target|$wrapper_workspace|--output_base=$base_compiler build //bazel/bun:typescript")"
check "that output base is neither tree's" \
  "$(is "$([[ ${base_compiler%/*} == "$wrapper_dir/output-bases" && $base_compiler != "$base_a" && $base_compiler != "$base_b" ]] && echo own)" own)"
check "the compiler's bazel-bin comes from the server that built it" \
  "$(is "$(call_wrapper "$tree_b" true info bazel-bin)" "target|$wrapper_workspace|--output_base=$base_compiler info bazel-bin")"
check "a caller that names an output base keeps it" \
  "$(is "$(call_wrapper "$tree_a" true --batch --output_base=/own query //...)" "inventory|$tree_a|--batch --output_base=/own query //...")"

echo "case: the proposed dispatcher cannot replace the pre-adoption bootstrap"
run_job untrusted-bootstrap 16 "$new_base" "$untrusted_bootstrap_merge" LEGION_PACKAGE_TESTS=required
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
run_job adopted 15 "$adopted_base" "$adopted_merge" LEGION_PACKAGE_TESTS=required
check "the job passes" "$(is "$(<"$work/adopted/status")" 0)"
for result in 'the trusted capture ran' 'the trusted source consumer read the artifact' 'the trusted action consumer read the artifact'; do
  check "$result exactly once" "$(is "$(grep -Fxc "$result" "$work/adopted/output" || true)" 1)"
done
tested_tree_kept adopted

echo "case: the artifact disappears between the consumers"
run_job missing-artifact 15 "$adopted_base" "$adopted_merge" LEGION_PACKAGE_TESTS=required
check "the action step fails" "$(is "$(<"$work/missing-artifact/status")" 1)"
check "the job reaches the required action step" \
  "$(is "$(<"$work/missing-artifact/last-step")" 'Check Bun action budgets against the comparison base')"
check "the action step refuses the missing artifact" \
  "$(contains "$(<"$work/missing-artifact/output")" 'The required workflow capture artifact is missing')"

echo "case: the trusted comparison base has only part of the protocol"
run_job partial-protocol 14 "$partial_base" "$partial_merge" LEGION_PACKAGE_TESTS=required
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
