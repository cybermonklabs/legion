#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."
readonly COMPLETE='test inventory: complete'
readonly LEGACY_INVENTORY=1a6cc7f95d18d1afc543820a2b5284c86caba3cd
base=$(git rev-parse --verify "${LEGION_BASE_SHA:?Missing CI comparison base}^{commit}")
export LEGION_BASE_SHA=$base
bazel=${BAZEL:-bazel}
if [[ $bazel == */* && $bazel != /* ]]; then
  bazel=$PWD/$bazel
fi
export BAZEL=$bazel
scratch=$(mktemp -d)
own_trees=()
cleanup() {
  local tree
  for tree in "${own_trees[@]}"; do
    (cd "$tree" && "$bazel" clean --expunge) > /dev/null 2>&1 || true
    git worktree remove --force "$tree" > /dev/null 2>&1 || true
  done
  rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

checker_files() {
  grep -E '^bazel/((casecap/)?[^/]+\.(py|pyc|so)|[^/]+/__init__\.[^/]+|([^/]+/)?__pycache__/[^/]+|(check|test)-inventory\.sh|change-base\.sh|casecap/[^/]+\.cjs|casecap/census/[^/]+\.go)$' |
    grep -v '_test\.py$' | LC_ALL=C sort -u
}

ratchet_lines() {
  local line
  local -a pipe_status=()
  grep -E '^::error::(test size ratchet|test case ratchet|Bun timeout ratchet)' "$1" | while IFS= read -r line; do
    line=${line//"$scratch/head-tree"/<tree>}
    line=${line//"$scratch/base-tree"/<tree>}
    line=${line//"$PWD"/<tree>}
    printf '%s\n' "${line//"$scratch"/<scratch>}"
  done | sed -E "s#[^ '\"]*/tmp\\.[A-Za-z0-9]{10}#<tmp>#g" | LC_ALL=C sort -u || pipe_status=("${PIPESTATUS[@]}")
  ((${#pipe_status[@]} == 0)) ||
    [[ ${pipe_status[0]} == 1 && ${pipe_status[1]} == 0 && ${pipe_status[2]} == 0 && ${pipe_status[3]} == 0 ]]
}

mark_completion() {
  local inventory=$1/bazel/test-inventory.sh
  grep -qxF "echo \"$COMPLETE\"" "$inventory" && return 0
  [[ "$(git hash-object "$inventory")" == "$LEGACY_INVENTORY" &&
    "$(grep -cxF 'exit "$failed"' "$inventory")" == 1 &&
    "$(tail -n 1 "$inventory")" == 'exit "$failed"' ]] &&
    sed -i "\$s/^exit \"\\\$failed\"\$/echo \"$COMPLETE\"\\nexit \"\$failed\"/" "$inventory"
}

checker_ran() {
  local where=$1 status=$2 log=$3 comparison=${4:-false}
  printf '::group::Test inventory on %s, exit %s\n' "$where" "$status"
  if [[ $comparison == true ]]; then
    # The base may report the same violation on both trees. Only their difference is an error.
    sed -E 's/^::(error|warning|notice)::/[base checker] /' "$log"
  else
    cat "$log"
  fi
  echo '::endgroup::'
  if [[ "$(tail -n 1 "$log")" != "$COMPLETE" || ( $status != 0 && $status != 1 ) ]]; then
    printf '::error::Inventory on %s is UNKNOWN: expected "%s" and exit 0 or 1, got exit %s.\n' "$where" "$COMPLETE" "$status" >&2
    return 1
  fi
}

unknown() {
  printf '::error::The checker of the change base: %s; comparison UNKNOWN.\n' "$1" >&2
  exit 1
}

start=$SECONDS
inventory_status=0
PYTHONSAFEPATH=1 timeout --kill-after=10s 360 bash bazel/test-inventory.sh > "$scratch/head.log" 2>&1 || inventory_status=$?
checker_ran 'the candidate tree' "$inventory_status" "$scratch/head.log" || exit 1

base_listing=$(git ls-tree -r --name-only "$base" -- bazel/)
head_listing=$(git ls-files --cached --others --exclude-standard -- bazel/)
paths=$(checker_files <<< "$base_listing"$'\n'"$head_listing") || unknown 'could not enumerate checker paths'
mapfile -t checker_paths <<< "$paths"
present=()
for path in "${checker_paths[@]}"; do
  [[ ! -f $path ]] || present+=("$path")
done
base_records=$(git ls-tree "$base" -- "${checker_paths[@]}" | awk -F'\t' '{ split($1, entry, " "); print $2, entry[3] }' | LC_ALL=C sort)
head_records=''
if ((${#present[@]})); then
  hashes=$(git hash-object -- "${present[@]}")
  head_records=$(paste -d' ' <(printf '%s\n' "${present[@]}") <<< "$hashes" | LC_ALL=C sort)
fi
if [[ $head_records == "$base_records" ]]; then
  printf 'test inventory: the checker is unchanged; elapsed %s s\n' "$((SECONDS - start))"
  exit "$inventory_status"
fi

head_tree=$scratch/head-tree
base_tree=$scratch/base-tree
snapshot=$(git -c user.name=inventory -c user.email=inventory@example.invalid stash create) || unknown 'could not snapshot the candidate'
git worktree add --quiet --detach "$head_tree" "${snapshot:-HEAD}" || unknown 'could not check out the candidate'
own_trees+=("$head_tree")
git ls-files -z --others --exclude-standard | tar --null -T - -cf - | tar -xf - -C "$head_tree" || unknown 'could not copy untracked input files'
for path in "${checker_paths[@]}"; do
  rm -f -- "$head_tree/$path"
  mode=$(git ls-tree "$base" -- "$path" | cut -d' ' -f1)
  [[ -n $mode ]] || continue
  mkdir -p "$head_tree/${path%/*}"
  git show "$base:$path" > "$head_tree/$path" || unknown "could not read $path at $base"
  [[ $mode != 100755 ]] || chmod +x "$head_tree/$path"
done
git worktree add --quiet --detach "$base_tree" "$base" || unknown 'could not check out the comparison base'
own_trees+=("$base_tree")
for tree in "$head_tree" "$base_tree"; do
  mark_completion "$tree" || unknown "the inventory of $base has no trusted completion marker"
done

status=0
(cd "$head_tree" && PYTHONSAFEPATH=1 timeout --kill-after=10s 360 bash bazel/test-inventory.sh) > "$scratch/base-checker-tree.log" 2>&1 || status=$?
checker_ran 'the candidate tree using the base checker' "$status" "$scratch/base-checker-tree.log" true || exit 1
status=0
(cd "$base_tree" && PYTHONSAFEPATH=1 timeout --kill-after=10s 360 bash bazel/test-inventory.sh) > "$scratch/base-checker-base.log" 2>&1 || status=$?
checker_ran 'the comparison tree using the base checker' "$status" "$scratch/base-checker-base.log" true || exit 1
ratchet_lines "$scratch/base-checker-tree.log" > "$scratch/base-checker-tree-errors"
ratchet_lines "$scratch/base-checker-base.log" > "$scratch/base-checker-base-errors"
new_findings=$(LC_ALL=C comm -23 "$scratch/base-checker-tree-errors" "$scratch/base-checker-base-errors")
if [[ -n $new_findings ]]; then
  while IFS= read -r line; do
    printf '::error::The checker of the change base (%s) finds in this tree: %s\n' "$base" "${line#::error::}"
  done <<< "$new_findings"
  inventory_status=1
fi
printf 'test inventory: elapsed %s s with both checkers\n' "$((SECONDS - start))"
exit "$inventory_status"
