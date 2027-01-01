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
  # The merge holds the workflow, so it holds the script that the workflow's merge checkout runs.
  cp "$script_dir/ci-merge-checkout.sh" "$origin/.github/scripts/"
  git -C "$origin" add .github/scripts/ci-merge-checkout.sh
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
cp "$script_dir/ci-merge.py" "$origin/.github/scripts/"
cp "$script_dir/inventory-priority.sh" "$origin/.github/scripts/"
printf '1.0.0\n' > "$origin/.bazelversion"
printf 'package()\n' > "$origin/bazel/BUILD.bazel"
old_base=$(commit 'before the inventory helper')

git -C "$origin" checkout -q -b proposal
printf 'proposed source\n' > "$origin/proposed.txt"
helperless_head=$(commit 'the proposed source')
printf 'echo "the proposed helper ran"\n' > "$origin/bazel/check-inventory.sh"
printf 'proposed module\n' > "$origin/bazel/size_ratchet.py"
head=$(commit 'the proposed inventory helper')

git -C "$origin" checkout -q main
printf '2.0.0\n' > "$origin/.bazelversion"
cat > "$origin/bazel/check-inventory.sh" <<'SH'
echo "the trusted helper ran with the $(cat bazel/size_ratchet.py) on the $(cat proposed.txt)"
SH
printf 'trusted module\n' > "$origin/bazel/size_ratchet.py"
mkdir -p "$origin/.worktrees/source"
cp "$script_dir/ci-merge-checkout.sh" "$origin/.github/scripts/"
printf 'tracked file\n' > "$origin/.worktrees/source/proposed.txt"
source_base=$(commit 'the inventory helper and a tracked checkout path')
rm -r "$origin/.worktrees"
new_base=$(commit 'no tracked checkout path')

git -C "$origin" checkout -q -b elsewhere "$old_base"
printf 'echo "a helper from outside the target ran"\n' > "$origin/bazel/check-inventory.sh"
outside=$(commit 'never on the target branch')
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

job_steps=('Find the comparison base' 'Verify CI helper paths' 'Check test inventory against the comparison base'
  'Check test inventory beside Build and test')
python3 -B - "$workflow" "$script_dir/../../REPO.bazel" "$work" "${job_steps[@]}" <<'PY'
import ast
from pathlib import Path
import re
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
helper = workflow.parent.parent / "scripts/ci-merge-checkout.sh"
if (checkout.get("working-directory") != "." or checkout["if"] != "github.event_name == 'pull_request'" or
        ".github/scripts/ci-merge-checkout.sh" not in checkout["run"] or
        "\nmkdir -- .worktrees\n" not in helper.read_text()):
    sys.exit("Reserve the PR checkout in the workspace root before checking out the merge")
path = ".worktrees/source"
if (f"\nsource={path}\n" not in helper.read_text() or
        job["defaults"]["run"]["working-directory"] != "${{ github.event_name == 'pull_request' && '.worktrees/source' || '.' }}"):
    sys.exit("Keep the proposed checkout under .worktrees so base queries do not scan it")
ignored = [ast.literal_eval(call.args[0]) for call in ast.walk(ast.parse(repo.read_text()))
           if isinstance(call, ast.Call) and isinstance(call.func, ast.Name) and call.func.id == "ignore_directories"]
if len(ignored) != 1 or Path(path).parts[0] not in ignored[0]:
    sys.exit("REPO.bazel must list the merge checkout's parent in ignore_directories")

(work / "merge-checkout.sh").write_text(checkout["run"])
for index, name in enumerate(sys.argv[4:]):
    (work / f"step-{index}.sh").write_text(named_step(name)["run"])

# The background inventory is the foreground step's pull request inventory without the comparison:
# each of its lines is one of the foreground step's, in that order, and each line of the foreground
# step's pull request checkout, checker swap and inventory is one of its lines.
foreground = [line.strip() for line in named_step("Check test inventory against the comparison base")["run"].splitlines()]
beside_step = named_step("Check test inventory beside Build and test")
beside = [line.strip() for line in beside_step["run"].splitlines()]
early_exit = beside.index('if [[ ${LEGION_INVENTORY_BESIDE_BUILD:-} != "$TESTED_SHA" ]]; then')
commands = [line for line in beside[beside.index("fi", early_exit) + 1:] if line and not line.startswith("#")]
remaining = iter(foreground)
extra = [line for line in commands if line not in remaining]
if extra:
    sys.exit(f"The background inventory runs a line that the foreground step does not, or out of its order: {extra[0]!r}")
pull_request_only = {'if [[ "$GITHUB_EVENT_NAME" == pull_request ]]; then', "inventory_checkout=$tree"}
checkout_and_swap = foreground[foreground.index("checker_paths() {"):foreground.index('chmod +x "$inventory_bazel"') + 1]
missing = [line for line in checkout_and_swap if line and not line.startswith("#") and line not in pull_request_only
           and line not in commands]
if missing:
    sys.exit(f"The background inventory lacks the foreground step's pull request line {missing[0]!r}")
if commands[-6] != "(" or commands[-6:] != foreground[-6:]:
    sys.exit("The background inventory must end as the foreground step does, in the subshell that runs the inventory")
# Build and test gets the processors first: before its inventory starts, the background step runs
# inventory-priority.sh, which lowers the step's priority and gives normal priority back while at least
# half of the inventory's time limit remains. The foreground step runs alone and keeps its priority.
lowers = [m for line in beside[:early_exit]
          if (m := re.fullmatch(r'bash "\$GITHUB_WORKSPACE/\.github/scripts/inventory-priority\.sh" \$\$ (\d+) \|\| echo \'.*\'', line))]
# 150 s: in the probes of pull request 19757 a longer window made the inventory the job's last step.
if len(lowers) != 1 or lowers[0][1] != "150" or 2 * int(lowers[0][1]) > int(beside_step["env"]["LEGION_INVENTORY_TIME_LIMIT"]):
    sys.exit("Before its inventory, the background step must run the target's inventory-priority.sh for 150 s, at most half of its time limit")
if any("inventory-priority" in line or "renice" in line for line in foreground):
    sys.exit("Only the background inventory lowers its priority")
# The inventory overlaps Build and test only between the background step and the wait right after it.
names = [step.get("name") or step.get("wait") for step in steps]
build = names.index("Build and test")
if not names.index("Check test inventory beside Build and test") < build or names[build + 1] != "inventory-beside-build":
    sys.exit("The background inventory must start before Build and test, and its wait must follow Build and test")
# Both steps write one Bazel wrapper; only the background step gives each of its servers an output
# base of its own, so the foreground inventory starts Bazel as before.
wrapper_texts = []
for name in ("Check test inventory against the comparison base", "Check test inventory beside Build and test"):
    lines = named_step(name)["run"].splitlines()
    start = next(i for i, line in enumerate(lines) if line.strip() == """cat > "$scratch/inventory-bazel" <<'SH'""")
    wrapper_texts.append("\n".join(lines[start + 1:lines.index("SH", start)]) + "\n")
if wrapper_texts[0] != wrapper_texts[1]:
    sys.exit("Both inventory steps must write the same Bazel wrapper")
(work / "inventory-wrapper.sh").write_text(wrapper_texts[1])
switch = "LEGION_INVENTORY_OWN_OUTPUT_BASES"
if (named_step("Check test inventory beside Build and test").get("env", {}).get(switch) != "true" or
        switch in named_step("Check test inventory against the comparison base").get("env", {})):
    sys.exit(f"Only the background inventory sets {switch}")
PY

checkout() {
  local directory=$1 want=$2
  rm -rf "$directory"
  git init -q "$directory"
  git -C "$directory" remote add origin "file://$origin"
  git -C "$directory" fetch -q --no-tags --depth=1 --filter=blob:none origin "$want"
  git -C "$directory" checkout -q --detach FETCH_HEAD
}

# Stand-ins for sudo, renice and ionice, so that no case changes a real priority. By default the runner
# has no sudo; in the sudo directory each stand-in reports its call and whether it names the step's shell,
# ionice -p reads normal disk priority, and ps reads nice 0 for the step shell, whatever the test runs at.
mkdir -p "$work/priority/no-sudo" "$work/priority/sudo"
printf '#!/usr/bin/env bash\nexit 1\n' > "$work/priority/no-sudo/sudo"
for tool in sudo renice ionice; do
  cat > "$work/priority/sudo/$tool" <<'STUB'
#!/usr/bin/env bash
caller=
read -r -a parent < "/proc/$PPID/stat"
if [[ ${!#} == "${parent[3]}" ]]; then caller=' (the step shell)'; fi
printf 'priority: %s %s%s\n' "${0##*/}" "$*" "$caller" >&2
if [[ ${0##*/} == ionice && $# == 2 && $1 == -p ]]; then echo 'none: prio 0'; fi
STUB
done
for dir in no-sudo sudo; do
  cat > "$work/priority/$dir/ps" <<'STUB'
#!/usr/bin/env bash
if [[ $# == 4 && "$1 $2 $3" == '-o ni= -p' ]]; then echo 0; exit; fi
PATH=${PATH#*:} exec ps "$@"
STUB
done
chmod +x "$work"/priority/*/*

# The root as actions/checkout leaves it: the event's base, one commit deep, with every blob.
# root_filter=--filter=blob:none makes a partial root.
root_filter=
checkout_root() {
  local directory=$1 want=$2
  git init -q "$directory"
  git -C "$directory" remote add origin "file://$origin"
  # Git unpacks a small pack into loose objects and drops those it already has. A kept pack
  # shows every object that a fetch sent.
  git -C "$directory" config fetch.unpackLimit 1
  git -C "$directory" fetch -q --no-tags --depth=1 ${root_filter:+"$root_filter"} origin "$want"
  git -C "$directory" checkout -q --detach FETCH_HEAD
}

# object_files <objects directory>: its pack indexes and loose objects, sorted.
object_files() { find "$1" -type f \( -name 'pack-*.idx' -o -path "$1/[0-9a-f][0-9a-f]/*" \) | sort; }
# objects_in <file>...: the objects in these pack indexes (the last fan-out entry of a version 2
# index) and loose object files.
objects_in() {
  local count=0 file
  for file in "$@"; do
    if [[ $file == *.idx ]]; then
      count=$((count + $(od -An -tu4 --endian=big -j 1028 -N 4 -- "$file")))
    else
      count=$((count + 1))
    fi
  done
  echo "$count"
}

# merge_checkout <root> <case directory> <tested> <number>: runs the workflow's merge checkout step.
merge_checkout() {
  (cd "$1" && GITHUB_SHA=$3 GITHUB_REF="refs/pull/$4/merge" bash -e "$work/merge-checkout.sh") >> "$2/output" 2>&1
}

cases=()
run_job() {
  local case=$1 number=$2 event_base=$3 tested=$4 root="$work/$1/root" proposed i name line status=0 added
  local given=("${@:5}")
  cases+=("$case")
  proposed=$(git -C "$origin" rev-parse "$tested^2")
  mkdir -p "$work/$case/temp"
  checkout_root "$root" "$event_base"
  object_files "$root/.git/objects" > "$work/$case/root-objects"
  if ! merge_checkout "$root" "$work/$case" "$tested" "$number"; then
    cat "$work/$case/output"
    exit 1
  fi
  # The object files the merge checkout shares with the root, by hard link.
  find "$root/.worktrees/source/.git/objects" -type f -links +1 | wc -l > "$work/$case/shared"
  # What the step's fetch sent: the objects of the root's new files.
  mapfile -t added < <(comm -13 "$work/$case/root-objects" <(object_files "$root/.git/objects"))
  objects_in "${added[@]}" > "$work/$case/fetched"
  git -C "$root/.worktrees/source" config remote.origin.promisor > "$work/$case/promisor" || true
  sort "$root/.worktrees/source/.git/shallow" > "$work/$case/shallow-before"
  : > "$work/$case/env"
  for i in "${!job_steps[@]}"; do
    name=${job_steps[i]}
    (
      export GITHUB_EVENT_NAME=pull_request GITHUB_REF="refs/pull/$number/merge" GITHUB_SHA="$tested" GITHUB_ACTION="__run_$i"
      export GITHUB_BASE_REF=main GITHUB_WORKSPACE="$root" GITHUB_ENV="$work/$case/env"
      export RUNNER_TEMP="$work/$case/temp" BAZEL=/bin/false LEGION_TARGET_BAZEL=/bin/false
      export PATH="$work/priority/no-sudo:$PATH"
      export PR_HEAD="$proposed" PR_NUMBER="$number" PR_BASE_REF=main PR_BASE="$event_base" PUSH_HEAD=
      while IFS= read -r line; do export "${line?}"; done < "$work/$case/env"
      if (( ${#given[@]} > 0 )); then export "${given[@]}"; fi
      cd "$root/.worktrees/source"
      exec bash -e "$work/step-$i.sh"
    ) >> "$work/$case/output" 2>&1 || status=$?
    [[ "$status" == 0 ]] || break
  done
  git -C "$root/.worktrees/source" rev-parse --is-shallow-repository > "$work/$case/shallow-after"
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
inventories() { grep -cF "$ran" "$work/$1/output" || true; }
in_foreground() {
  check "the inventory runs once ($1)" "$(is "$(inventories "$1")" 1)"
  check "the background step leaves it to the foreground step ($1)" \
    "$(contains "$(<"$work/$1/output")" 'The previous step checked the test inventory.')"
}

echo "case: the event names a base from before the helper"
check "the event's base lacks the merge checkout script" \
  "$(is "$(git -C "$origin" ls-tree "$old_base" -- .github/scripts/ci-merge-checkout.sh)" '')"
run_job stale 7 "$old_base" "$merge"
check "the job passes" "$(is "$(<"$work/stale/status")" 0)"
check "the tested base's helpers run on the proposed source" "$(contains "$(<"$work/stale/output")" "$ran")"
check "the root holds the tested base" "$(is "$(root_commit stale)" "$new_base")"
check "Bazel's version is the tested base's" "$(is "$(grep '^USE_BAZEL_VERSION=' "$work/stale/env")" USE_BAZEL_VERSION=2.0.0)"
tested_tree_kept stale
in_foreground stale

echo "case: the event names the tested base"
run_job current 7 "$new_base" "$merge"
check "the job passes" "$(is "$(<"$work/current/status")" 0)"
check "the tested base's helpers run on the proposed source" "$(contains "$(<"$work/current/output")" "$ran")"
check "the root holds the tested base" "$(is "$(root_commit current)" "$new_base")"
in_foreground current
# A new depth-1 fetch of the merge, as actions/checkout made it, sends every object of the merge.
git init -q "$work/current/fresh"
git -C "$work/current/fresh" fetch -q --no-tags --depth=1 "file://$origin" "$merge"
mapfile -t fresh_files < <(object_files "$work/current/fresh/.git/objects")
fresh=$(objects_in "${fresh_files[@]}")
check "the merge checkout shares the root's objects" "$(is "$(( $(<"$work/current/shared") > 0 ))" 1)"
check "its fetch sends fewer objects than a new depth-1 fetch ($(<"$work/current/fetched") of $fresh)" \
  "$(is "$(( $(<"$work/current/fetched") < fresh ))" 1)"
# actions/checkout left only the merge shallow. This checkout also keeps the root's shallow base,
# and "Find the comparison base" fetches the history behind both.
check "the checkout's shallow commits are the merge and the event's base" \
  "$(is "$(<"$work/current/shallow-before")" "$(printf '%s\n' "$merge" "$new_base" | sort)")"
check "the comparison base step leaves no shallow commit" "$(is "$(<"$work/current/shallow-after")" false)"
tested_tree_kept current

echo "case: the root is a partial checkout"
root_filter=--filter=blob:none run_job partial-root 7 "$new_base" "$merge"
check "the job passes" "$(is "$(<"$work/partial-root/status")" 0)"
check "the merge checkout fetches the blobs the root lacks from its remote" \
  "$(is "$(<"$work/partial-root/promisor")" true)"
tested_tree_kept partial-root

echo "case: the merge checkout's fetch fails once"
retry="$work/retry"
mkdir -p "$retry/bin"
cat > "$retry/bin/git" <<SH
#!/usr/bin/env bash
if [[ " \$* " == *" fetch "* && ! -e "$retry/failed" ]]; then
  : > "$retry/failed"
  echo 'fatal: the remote end hung up unexpectedly' >&2
  exit 128
fi
exec "$(command -v git)" "\$@"
SH
chmod +x "$retry/bin/git"
checkout_root "$retry/root" "$new_base"
retried=passed
(
  # shellcheck disable=SC2329 # the merge checkout step runs it
  sleep() { printf 'slept %s\n' "$*"; }
  export -f sleep
  PATH="$retry/bin:$PATH" merge_checkout "$retry/root" "$retry" "$merge" 7
) || retried=failed
check "the first fetch failed" "$(is "$([[ -e $retry/failed ]] && echo failed)" failed)"
check "the step waits and fetches again" "$(contains "$(<"$retry/output")" '^slept ')"
check "the step passes" "$(is "$retried" passed)"
check "the retried checkout holds the merge commit" "$(is "$(git -C "$retry/root/.worktrees/source" rev-parse HEAD)" "$merge")"
check "the retried checkout has no changes" "$(is "$(git -C "$retry/root/.worktrees/source" status --porcelain --ignored)" '')"

echo "case: every fetch of the merge checkout fails after the objects arrive"
broken="$work/broken"
mkdir -p "$broken/bin"
cat > "$broken/bin/git" <<SH
#!/usr/bin/env bash
if [[ " \$* " == *" fetch "* ]]; then
  "$(command -v git)" "\$@" > /dev/null 2>&1
  echo attempt >> "$broken/attempts"
  echo 'fatal: the remote end hung up unexpectedly' >&2
  exit 128
fi
exec "$(command -v git)" "\$@"
SH
chmod +x "$broken/bin/git"
checkout_root "$broken/root" "$new_base"
gave_up=passed
(
  # shellcheck disable=SC2329 # the merge checkout step runs it
  sleep() { printf 'slept %s\n' "$*"; }
  export -f sleep
  PATH="$broken/bin:$PATH" merge_checkout "$broken/root" "$broken" "$merge" 7
) || gave_up=failed
check "the step fetches three times" "$(is "$(wc -l < "$broken/attempts")" 3)"
check "the step fails" "$(is "$gave_up" failed)"
check "the step makes no checkout" "$(is "$([[ -e $broken/root/.worktrees ]] || echo none)" none)"

echo "case: Build and test runs on the build service"
run_job beside 7 "$new_base" "$merge" LEGION_PACKAGE_TESTS=required LEGION_BUILD_SERVICE=true \
  ACTIONS_ID_TOKEN_REQUEST_URL=https://token.invalid
check "the job passes" "$(is "$(<"$work/beside/status")" 0)"
check "the foreground step leaves the inventory to the background step" \
  "$(contains "$(<"$work/beside/output")" 'the next step checks the test inventory beside it.')"
check "the inventory runs once" "$(is "$(inventories beside)" 1)"
check "the background step runs it last" "$(is "$(<"$work/beside/last-step")" 'Check test inventory beside Build and test')"
check "the background step removes its checkout" \
  "$(is "$(git -C "$work/beside/root/.worktrees/source" worktree list --porcelain | grep -c '^worktree ')" 1)"
tested_tree_kept beside
check "without sudo the background step keeps normal priority" \
  "$(contains "$(<"$work/beside/output")" 'The test inventory keeps normal priority: it needs sudo')"
check "without sudo it changes no priority" "$(is "$(grep -c '^priority: ' "$work/beside/output" || true)" 0)"

echo "case: beside Build and test on a runner with sudo"
run_job beside-sudo 7 "$new_base" "$merge" LEGION_PACKAGE_TESTS=required LEGION_BUILD_SERVICE=true \
  ACTIONS_ID_TOKEN_REQUEST_URL=https://token.invalid "PATH=$work/priority/sudo:$PATH"
check "the job passes" "$(is "$(<"$work/beside-sudo/status")" 0)"
check "the inventory runs once" "$(is "$(inventories beside-sudo)" 1)"
line_of() { grep -n -m 1 -E -- "$2" "$work/$1/output" | cut -d: -f1 || true; }
cpu=$(line_of beside-sudo '^priority: renice --priority 19 -p [0-9]+ \(the step shell\)$')
disk=$(line_of beside-sudo '^priority: ionice -c 2 -n 7 -p [0-9]+ \(the step shell\)$')
inventory=$(line_of beside-sudo "^$ran\$")
check "the step lowers its own CPU and disk priority before its inventory starts" \
  "$(is "$([[ -n $cpu && -n $disk && -n $inventory && $cpu -lt $inventory && $disk -lt $inventory ]] && echo before)" before)"
tested_tree_kept beside-sudo

echo "case: inventory-priority.sh gives back only what it lowered in its step, at the earlier priority, while the step runs"
# Stand-ins that record each call: sudo runs its command; renice and ionice fail for a thread that has
# ended, and ionice -p prints the step's earlier disk priority; ps answers from the case's files, so the
# case does not depend on the priority the test runs at. Real processes carry GITHUB_ACTION, which the
# helper reads from /proc.
export PRIORITY_DIR=$work/priority
mkdir -p "$PRIORITY_DIR/record"
for tool in renice ionice; do
  cat > "$PRIORITY_DIR/record/$tool" << 'EOF'
#!/usr/bin/env bash
printf '%s %s\n' "${0##*/}" "$*" >> "$PRIORITY_DIR/calls"
if [[ $* == "-p "* ]]; then cat "$PRIORITY_DIR/disk"; fi
[[ " $* " != *" ${PRIORITY_GONE:-none} "* ]]
EOF
done
cat > "$PRIORITY_DIR/record/sudo" << 'EOF'
#!/usr/bin/env bash
printf 'sudo %s\n' "$*" >> "$PRIORITY_DIR/calls"
[[ $1 == -n ]] && shift
exec "$@"
EOF
cat > "$PRIORITY_DIR/record/ps" << 'EOF'
#!/usr/bin/env bash
printf 'ps %s\n' "$*" >> "$PRIORITY_DIR/calls"
case "$*" in
  "-o ni= -p "*) cat "$PRIORITY_DIR/nice" ;;
  "-u $UID -o pid=") awk '{ print $1 }' "$PRIORITY_DIR/threads" | sort -u ;;
  "-L -o lwp=,ni= -p "*) awk -v want=",${*: -1}," 'index(want, "," $1 ",") { print $2, $3 }' "$PRIORITY_DIR/threads" ;;
esac
EOF
chmod +x "$PRIORITY_DIR/record/"*
large=$(printf 'line\n%.0s' {1..20000})
priority_case() { # <window> <seconds until the step shell ends, or empty> <the step's nice value>
  : > "$PRIORITY_DIR/calls"
  echo "$3" > "$PRIORITY_DIR/nice"
  echo 'best-effort: prio 4' > "$PRIORITY_DIR/disk"
  GITHUB_ACTION=beside sleep 30 & step=$!
  # A large environment with newlines in its values, and another step's process that holds the step's
  # marker inside a value, not as an entry.
  GITHUB_ACTION=beside LARGE1="$large" LARGE2="$large" LARGE3="$large" LARGE4="$large" LARGE5="$large" LARGE6="$large" \
    sleep 30 & inventory=$!
  GITHUB_ACTION=build NOTE=$'before\nGITHUB_ACTION=beside\nafter' sleep 30 & other=$!
  sleep 0 & gone=$!
  wait "$gone" || true
  # pid, thread, nice: the ended thread comes first, and the ended process has no /proc entry.
  printf '%s %s 19\n' "$step" "$step" "$inventory" "$gone" "$inventory" "$inventory" "$inventory" "${inventory}1" \
    "$other" "$other" "$other" "${other}1" "$gone" "$gone" > "$PRIORITY_DIR/threads"
  echo "$inventory ${inventory}2 0" >> "$PRIORITY_DIR/threads"
  GITHUB_ACTION=beside PRIORITY_GONE=$gone PATH="$PRIORITY_DIR/record:$PATH" \
    bash "$script_dir/inventory-priority.sh" "$step" "$1" > "$PRIORITY_DIR/out"
  if [[ -n $2 ]]; then sleep "$2"; kill "$step"; wait "$step" 2> /dev/null || true; fi
  # The watcher is a copy of the helper's shell; wait until it has ended, at most 30 s.
  for ((waited = 0; waited < 150; waited++)); do
    pgrep -f -- "$script_dir/inventory-priority.sh" > /dev/null || break
    sleep 0.2
  done
  kill "$step" "$inventory" "$other" 2> /dev/null || true
  wait "$step" "$inventory" "$other" 2> /dev/null || true
  restored=$(awk 'found; /^sudo -n bash / { found = 1 }' "$PRIORITY_DIR/calls")
}
priority_case 1 '' 5
check "after its window it gives a lowered worker thread the step's earlier CPU priority" \
  "$(is "$(grep -m 1 -cx -- "renice --priority 5 -p ${inventory}1" <<< "$restored")" 1)"
check "and its earlier disk priority, after a thread that has ended fails first" \
  "$(is "$(grep -m 1 -cx -- "ionice -c 2 -n 4 -p ${inventory}1" <<< "$restored")" 1)"
check "the step shell gets its earlier priority back too" \
  "$(is "$(grep -m 1 -cx -- "renice --priority 5 -p $step" <<< "$restored")" 1)"
check "it leaves alone another step's threads at nice 19 and a thread at normal priority" \
  "$(is "$(grep -cwE -- "$other|${other}1|${inventory}2" <<< "$restored")" 0)"
check "it reads the threads of its step's processes only" \
  "$(is "$(grep -m 1 -cE "^ps -L -o lwp=,ni= -p ($step,$inventory|$inventory,$step)\$" "$PRIORITY_DIR/calls")" 1)"
check "it lowered that step shell first" "$(is "$(grep -cx "renice --priority 19 -p $step" "$PRIORITY_DIR/calls")" 1)"
priority_case 3 1 5
check "after its step shell ends it gives no priority back" "$(is "$restored" '')"
priority_case 1 '' 19
check "a step already at nice 19 keeps its priority" \
  "$(is "$(grep -cE '^(sudo|renice|ionice -c)' "$PRIORITY_DIR/calls")" 0)"
check "and says so" "$(contains "$(< "$PRIORITY_DIR/out")" 'already runs at nice 19')"

for given in LEGION_BUILD_SERVICE=true LEGION_BUILD_SERVICE=false; do
  echo "case: a pull request with package tests, an OIDC token for false only, and $given"
  run_job "package-${given#*=}" 7 "$new_base" "$merge" LEGION_PACKAGE_TESTS=required "$given" \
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
    LEGION_TARGET_BAZEL="$work/stub-target-bazel" GITHUB_WORKSPACE="$wrapper_workspace" \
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
  (cd "$work/$1" && GITHUB_SHA=$merge GITHUB_REF=refs/pull/7/merge bash "$script_dir/ci-merge-checkout.sh") 2>/dev/null ||
    result=refused
  check "$2" "$(is "$result" refused)"
}

echo "case: the event's base already owns the checkout path"
checkout "$work/occupied" "$source_base"
check_reservation_refused occupied "the reservation refuses an existing directory"
check "the tracked file survives" "$(is "$(<"$work/occupied/.worktrees/source/proposed.txt")" 'tracked file')"
check "no repository is made in it" "$(is "$([[ -e $work/occupied/.worktrees/source/.git ]] && echo made)" '')"
# A checkout, so that the script reaches the reservation, whose .worktrees links to another directory.
checkout "$work/linked" "$new_base"
ln -s "$work/occupied" "$work/linked/.worktrees"
check_reservation_refused linked "the reservation refuses a symlink to a directory"
check "no repository is made in the link's target" "$(is "$([[ -e $work/occupied/source ]] && echo made)" '')"

echo "case: the merge checkout script runs outside a repository"
mkdir "$work/no-repository"
GIT_CEILING_DIRECTORIES=$work check_reservation_refused no-repository "the script refuses to run"
check "it makes nothing there" "$(is "$(ls -A "$work/no-repository")" '')"

echo "case: the tested base tracks .worktrees"
run_job source-tested 12 "$old_base" "$removes_source_merge"
refused source-tested "::error::Commit $source_base tracks .worktrees" "$old_base"

echo "case: the pull request adds .worktrees"
run_job source-added 13 "$new_base" "$adds_source_merge"
refused source-added "::error::The pull request's merge tracks .worktrees" "$new_base"

echo "case: the pull request adds .worktrees, and the event names a base from before the helper"
run_job source-added-stale 13 "$old_base" "$adds_source_merge"
refused source-added-stale "::error::The pull request's merge tracks .worktrees" "$new_base"

for case in "${cases[@]}"; do
  check "no helper from outside the target ran ($case)" \
    "$(is "$(grep -c -E 'the proposed helper ran|a helper from outside the target ran' "$work/$case/output" || true)" 0)"
done

if (( FAIL > 0 )); then
  for case in "${cases[@]}"; do
    printf -- '--- output of %s\n' "$case"
    cat "$work/$case/output"
    git -C "$work/$case/root/.worktrees/source" status --short
  done
fi
summary "the ci job's trusted helpers"
