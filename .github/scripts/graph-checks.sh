#!/usr/bin/env bash
set -uo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1

bazel=${BAZEL:-bazel}
execution=""
case "${1:-}" in
  --execution)
    [ $# -eq 2 ] || { echo "usage: graph-checks.sh [--execution FILE]" >&2; exit 2; }
    execution=$2 ;;
  "") ;;
  *) echo "usage: graph-checks.sh [--execution FILE]" >&2; exit 2 ;;
esac
COMPLETE="test inventory: complete"
LEGACY_INVENTORY=1a6cc7f95d18d1afc543820a2b5284c86caba3cd
scratch=$(mktemp -d)
owned_trees=()
remove_owned_trees() {
  local tree
  for tree in "${owned_trees[@]}"; do
    (cd "$tree" && "$bazel" clean --expunge) > /dev/null 2>&1
    git worktree remove --force "$tree" > /dev/null 2>&1 || echo "::warning::graph-checks could not remove its worktree $tree"
  done
  owned_trees=()
}
trap 'remove_owned_trees; rm -rf "$scratch"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
rules=$scratch/rules.jsonl
inventory_log=$scratch/inventory.log
if [ -z "$execution" ]; then
  execution=$scratch/ci-executed.json
  if ! "$bazel" run //tools/bazelci/cmd/ci-executed -- --workspace "$PWD" > "$execution"; then
    echo "::error::bazel run //tools/bazelci/cmd/ci-executed failed, so the graph-input audit has no list of what CI executes" >&2
    exit 1
  fi
fi

failed=0
check() {
  local name=$1 seconds=$2 start=$SECONDS status=0
  shift 2
  timeout --kill-after=10s "$seconds" "$@" || status=$?
  local took=$((SECONDS - start))
  if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
    echo "::error::$name ran past its $seconds s ceiling and was stopped after $took s, so it is incomplete, not passed"
    failed=1
  elif [ "$status" -ne 0 ]; then
    echo "::error::$name failed (exit $status) after $took s"
    failed=1
  else
    echo "graph-checks: $name passed in $took s (ceiling $seconds s)"
  fi
  return "$status"
}

checker_files() {
  grep -E '^bazel/((casecap/)?[^/]+\.(py|pyc|so)|[^/]+/__init__\.[^/]+|([^/]+/)?__pycache__/[^/]+|test-inventory\.sh|change-base\.sh|casecap/[^/]+\.cjs|casecap/census/[^/]+\.go)$' |
    grep -v '_test\.py$' | LC_ALL=C sort -u
}

ratchet_lines() {
  local line
  grep -E '^::error::(test size ratchet|test case ratchet|Bun timeout ratchet)' "$1" | while IFS= read -r line; do
    line=${line//"$scratch/head-tree"/<tree>}
    line=${line//"$scratch/base-tree"/<tree>}
    line=${line//"$PWD"/<tree>}
    printf '%s\n' "${line//"$scratch"/<scratch>}"
  done | sed -E "s#[^ '\"]*/tmp\\.[A-Za-z0-9]{10}#<tmp>#g" | LC_ALL=C sort -u
}

mark_completion() {
  local inventory=$1/bazel/test-inventory.sh
  grep -qxF "echo \"$COMPLETE\"" "$inventory" && return 0
  [ "$(git hash-object "$inventory")" = "$LEGACY_INVENTORY" ] &&
    [ "$(grep -cxF 'exit "$failed"' "$inventory")" = 1 ] &&
    [ "$(tail -n 1 "$inventory")" = 'exit "$failed"' ] &&
    sed -i "\$s/^exit \"\\\$failed\"\$/echo \"$COMPLETE\"\\nexit \"\$failed\"/" "$inventory"
}

checker_ran() {
  local where=$1 status=$2 log=$3 took=$4
  echo "::group::the checker of the change base on $where, exit $status"
  cat "$log"
  echo "::endgroup::"
  if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
    echo "::error::the checker of the change base on $where ran past its 360 s ceiling and was stopped after $took s, so it is incomplete, not passed"
  elif [ "$(tail -n 1 "$log")" != "$COMPLETE" ] || { [ "$status" -ne 0 ] && [ "$status" -ne 1 ]; }; then
    echo "::error::the checker of the change base on $where did not end with \"$COMPLETE\" and the exit of a finished inventory (exit $status), so what it finds there is UNKNOWN"
  else
    return 0
  fi
  failed=1
  return 1
}

unknown() {
  echo "::error::the checker of the change base: $1"
  failed=1
}

change_base_commit() {
  local base=${LEGION_BASE_SHA:-}
  if [ -z "$base" ] && [ "${GITHUB_ACTIONS:-}" = true ]; then
    base=$(cat "${RUNNER_TEMP:-}/ci-targets/base.txt" 2> /dev/null) || return 1
  fi
  [ -n "$base" ] && git rev-parse --verify --quiet "$base^{commit}"
}

base_checker() {
  local base path mode start=$SECONDS status=0 present=() checker_paths=() snapshot dropped
  local head_tree=$scratch/head-tree base_tree=$scratch/base-tree
  if ! base=$(change_base_commit); then
    unknown "no change base was read (LEGION_BASE_SHA, or the run's ci-targets/base.txt in Actions), so whether this tree's checker drops a finding the base's checker makes is UNKNOWN"
    return
  fi
  mapfile -t checker_paths < <({
    git ls-tree -r --name-only "$base" -- bazel/
    git ls-files --cached --others --exclude-standard -- bazel/
  } | checker_files)
  for path in "${checker_paths[@]}"; do
    [ ! -f "$path" ] || present+=("$path")
  done
  if [ "$(git ls-tree "$base" -- "${checker_paths[@]}" | awk -F'\t' '{ split($1, entry, " "); print $2, entry[3] }' | LC_ALL=C sort)" = \
    "$([ "${#present[@]}" -eq 0 ] || paste -d' ' <(printf '%s\n' "${present[@]}") <(git hash-object -- "${present[@]}") | LC_ALL=C sort)" ]; then
    echo "graph-checks: the test inventory's checker files are those of the change base ($base), so its checker finds what this tree's finds"
    return
  fi
  if ! snapshot=$(git -c user.name=graph-checks -c user.email=graph-checks@example.invalid stash create) ||
    ! git worktree add --quiet --detach "$head_tree" "${snapshot:-HEAD}"; then
    unknown "could not copy this tree into a worktree of its own, so what the base's checker finds in it is UNKNOWN"
    return
  fi
  owned_trees+=("$head_tree")
  if ! git ls-files -z --others --exclude-standard | tar --null -T - -cf - | tar -xf - -C "$head_tree"; then
    unknown "could not copy this tree's untracked files into its worktree, so what the base's checker finds in it is UNKNOWN"
    return
  fi
  for path in "${checker_paths[@]}"; do
    rm -f "$head_tree/$path"
    mode=$(git ls-tree "$base" -- "$path" | cut -d' ' -f1)
    [ -n "$mode" ] || continue
    mkdir -p "$head_tree/${path%/*}"
    if ! git show "$base:$path" > "$head_tree/$path"; then
      unknown "could not read $path at $base, so what the base's checker finds is UNKNOWN"
      return
    fi
    [ "$mode" != 100755 ] || chmod +x "$head_tree/$path"
  done
  if ! mark_completion "$head_tree"; then
    unknown "the inventory of $base prints no \"$COMPLETE\" line and is not the earlier inventory $LEGACY_INVENTORY, so whether its run ends with all its findings is UNKNOWN"
    return
  fi
  (cd "$head_tree" && LEGION_BASE_SHA=$base PYTHONSAFEPATH=1 timeout --kill-after=10s 360 bazel/test-inventory.sh --rules "$scratch/base-checker-tree-rules.jsonl") > "$scratch/base-checker-tree.log" 2>&1 || status=$?
  checker_ran "this tree" "$status" "$scratch/base-checker-tree.log" "$((SECONDS - start))" || return
  if ! git worktree add --quiet --detach "$base_tree" "$base"; then
    unknown "could not check out the change base ($base), so which findings its tree already has is UNKNOWN"
    return
  fi
  owned_trees+=("$base_tree")
  mark_completion "$base_tree" || {
    unknown "the inventory of $base prints no \"$COMPLETE\" line and is not the earlier inventory $LEGACY_INVENTORY, so whether its run ends with all its findings is UNKNOWN"
    return
  }
  status=0
  (cd "$base_tree" && LEGION_BASE_SHA=$base PYTHONSAFEPATH=1 timeout --kill-after=10s 360 bazel/test-inventory.sh) > "$scratch/base-checker-base.log" 2>&1 || status=$?
  checker_ran "the change base's tree" "$status" "$scratch/base-checker-base.log" "$((SECONDS - start))" || return
  dropped=$(LC_ALL=C comm -23 \
    <(LC_ALL=C comm -23 <(ratchet_lines "$scratch/base-checker-tree.log") <(ratchet_lines "$scratch/base-checker-base.log")) \
    <(if [ "$inventory_status" -ne 0 ]; then ratchet_lines "$inventory_log"; fi))
  if [ -n "$dropped" ]; then
    while IFS= read -r line; do
      echo "::error::the checker of the change base ($base) finds in this tree what it does not find in the base's tree, and this tree's checker does not report it: ${line#::error::}"
    done <<< "$dropped"
    failed=1
  else
    echo "graph-checks: the checker of the change base ($base) finds nothing new in this tree that this tree's checker drops, in $((SECONDS - start)) s"
  fi
}

export BAZEL=$bazel
check "the image trigger check" 600 .github/scripts/check-image-trigger-paths.sh
inventory_status=0
check "the test inventory" 360 bash -o pipefail -c 'bazel/test-inventory.sh --rules "$1" 2>&1 | tee "$2"' test-inventory "$rules" "$inventory_log" || inventory_status=$?
base_checker
remove_owned_trees
check "the graph-input audit" 600 bash -c 'python3 .github/scripts/graph_inputs.py --execution "$1" --rules "$2" && python3 .github/scripts/go_name_lists.py --rules "$2"' graph-input-audit "$execution" "$rules"
check "the deadline timeouts" 360 python3 .github/scripts/deadline_timeouts.py --rules "$rules"
check "the planted file modes" 60 .github/scripts/check-planted-modes.sh
check "the failed-target graph query" 120 .github/scripts/ci-leg.test.sh --failed-targets-graph
check "the remote configuration" 120 bash -c 'out=$("$BAZEL" test --config=remote //bazel/remote:all_files 2>&1); status=$?; [ "$status" -eq 4 ] && exit 0; printf "%s\n" "$out" >&2; echo "::error::bazel test --config=remote exited $status where a run that takes every option of the remote lines and finds no test exits 4: its ERROR line above names what it refused" >&2; exit 1'
exit "$failed"
