#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo 'usage: bazel/check-inventory.sh [--bun-action-budgets] [--base-rules ABSOLUTE_FILE | --bun-artifact DIRECTORY]' >&2
  exit 2
}

base_rules=
artifact=${LEGION_BUN_WORKFLOW_ARTIFACT:-}
action_budgets=false
if [[ ${1:-} == --bun-action-budgets ]]; then
  action_budgets=true
  shift
fi
if (( $# != 0 )); then
  (( $# == 2 )) || usage
  case $1 in
    --base-rules)
      [[ $2 == /* && -f $2 && -s $2 ]] || usage
      base_rules=$2
      artifact=
      ;;
    --bun-artifact)
      [[ -n $2 ]] || usage
      artifact=$2
      ;;
    *) usage ;;
  esac
fi
if [[ -n $artifact && $artifact != /* ]]; then
  artifact=$PWD/$artifact
fi
# Seconds each inventory may run. The inventory beside Build and test (.github/workflows/ci.yaml)
# shares the runner's CPUs with the build, so that step gives a longer limit.
time_limit=${LEGION_INVENTORY_TIME_LIMIT:-360}
if [[ ! $time_limit =~ ^[1-9][0-9]{0,3}$ ]]; then
  printf '::error::LEGION_INVENTORY_TIME_LIMIT must be 1 to 9999 seconds, not %s.\n' "$time_limit" >&2
  exit 2
fi

cd "$(dirname "${BASH_SOURCE[0]}")/.."
readonly COMPLETE='test inventory: complete'
base=$(git rev-parse --verify "${LEGION_BASE_SHA:?Missing CI comparison base}^{commit}")
head=$(git rev-parse --verify 'HEAD^{commit}')
inventory_start=2121ea9672b281b644972373e0ce0eab79e9347c
inventory_checked=d421c85aaeabe0c07d3c52abf135f598853f5961
compatible_reader=
if [[ ${GITHUB_EVENT_NAME:-} == push && ${GITHUB_REF:-} == refs/heads/main &&
      ${LEGION_BASE_KIND:-} == merged-range && $base == "$inventory_start" && $head != "$inventory_checked" ]] &&
  git rev-list --first-parent --parents "$base..$head" |
    awk -v start="$base" -v checked="$inventory_checked" '$1 == checked { seen = 1 } END { exit !(seen && $2 == start) }'; then
  printf 'Main job 163043663584 checked inventory from %s to %s. Check from there; test selection still starts at %s.\n' \
    "$base" "$inventory_checked" "$base"
  compatible_reader=$(git rev-parse --verify "$base:bazel/bazel_patterns.py")
  base=$inventory_checked
  base_rules=
fi
export LEGION_BASE_SHA=$base
bazel=${BAZEL:-bazel}
if [[ $bazel == */* && $bazel != /* ]]; then
  bazel=$PWD/$bazel
fi
export BAZEL=$bazel
scratch=$(mktemp -d)
candidate_scratch=
own_trees=()
replay_pids=()
cleanup() {
  local pid tree
  for pid in "${replay_pids[@]}"; do
    wait "$pid" || true
  done
  for tree in "${own_trees[@]}"; do
    (cd "$tree" && "$bazel" clean --expunge) > /dev/null 2>&1 || true
    git worktree remove --force "$tree" > /dev/null 2>&1 || true
  done
  chmod -R u+w -- "$scratch"
  rm -rf -- "$scratch"
  [[ -z $candidate_scratch ]] || rm -rf -- "$candidate_scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

checker_paths() {
  local path
  local checker='^bazel/(.*\.(py|pyc|so)|(.*/)?__init__\.[^/]+|(.*/)?__pycache__/[^/]+|(check|test)-inventory\.sh|change-base\.sh|casecap/[^/]+\.cjs|casecap/census/[^/]+\.go)$'
  while IFS= read -r -d '' path; do
    if [[ $path =~ $checker && $path != *_test.py ]]; then
      printf '%s\0' "$path"
    fi
  done
}

inventory_findings() {
  python3 -I - "$@" "$scratch" "$PWD" "$bazel" <<'PY'
import json
import re
import sys
from pathlib import Path

status, records, scratch, checkout, bazel = sys.argv[1:]


def unique_fields(pairs):
    fields = dict(pairs)
    if len(fields) != len(pairs):
        raise ValueError("duplicate finding field")
    return fields


def read_findings():
    with Path(records).open(encoding="utf-8") as stream:
        for number, line in enumerate(stream, 1):
            try:
                if not line.endswith("\n"):
                    raise ValueError("missing line terminator")
                yield json.loads(line, object_pairs_hook=unique_fields)
            except ValueError as error:
                raise ValueError(f"invalid finding JSON on line {number}: {error}") from error


def normalize(value):
    value = value.replace(f"{scratch}/base-bazel", bazel)
    for path in (f"{scratch}/candidate-tree", f"{scratch}/head-tree", f"{scratch}/base-tree", checkout):
        value = value.replace(path, "<tree>")
    value = value.replace(scratch, "<scratch>")
    return re.sub(r"""[^ '"\n]*/tmp\.[A-Za-z0-9]{10}""", "<tmp>", value)


try:
    findings = set()
    for record in read_findings():
        if (not isinstance(record, dict) or record.keys() != {"file", "message"}
                or not all(isinstance(value, str) for value in record.values())
                or not record["message"].strip()):
            raise ValueError("expected a finding with a file string and nonempty message")
        findings.add(json.dumps({key: normalize(value) for key, value in record.items()}, sort_keys=True))
    if status == "1" and not findings:
        raise ValueError("exit 1 without an error finding")
    if status == "0" and findings:
        raise ValueError("exit 0 with error findings")
except (OSError, ValueError) as error:
    sys.exit(str(error))
for finding in sorted(findings):
    print(finding)
PY
}

run_inventory() {
  local tree=$1 where=$2 name=$3 result_dir=$4 side=$5 status=0 started=$SECONDS
  shift 5
  local log=$result_dir/$name.log records=$result_dir/$name.jsonl
  local -a receipt_env=() timeout_flags=(--kill-after=10s)
  # The warm workflow owns this process group and reaps it on cancellation or failure.
  if [[ -n $base_rules ]]; then timeout_flags+=(--foreground); fi
  local -a command=(bash bazel/test-inventory.sh)
  if [[ $action_budgets == true ]]; then
    command=(env PYTHONPATH="$tree/bazel" PYTHONDONTWRITEBYTECODE=1 python3 -P -m casecap.bun_action_timeouts)
  fi
  if [[ -n $artifact ]]; then
    receipt_env=("LEGION_BUN_RECEIPTS=$artifact" "LEGION_BUN_RECEIPT_SIDE=$side"
      "LEGION_BUN_RECEIPT_PACKAGES=$artifact/packages.json")
  fi
  # Only the candidate run writes the step summary. The base checker replays feed the comparison alone.
  local -a quiet=()
  [[ $name == head ]] || quiet=(-u GITHUB_STEP_SUMMARY)
  (cd "$tree" && env -u LEGION_BUN_RECEIPTS -u LEGION_BUN_RECEIPT_SIDE -u LEGION_BUN_RECEIPT_PACKAGES "${quiet[@]}" \
    TMPDIR="$result_dir" LEGION_INVENTORY_FINDINGS="$records" PYTHONSAFEPATH=1 PYTHONDONTWRITEBYTECODE=1 "${receipt_env[@]}" \
    timeout "${timeout_flags[@]}" "$time_limit" "${command[@]}" "$@") > "$log" 2>&1 || status=$?
  printf '::group::Test inventory on %s, exit %s, elapsed %s s\n' "$where" "$status" "$((SECONDS - started))"
  if [[ $name == head ]]; then
    cat "$log"
  else
    sed 's/^/[base checker] /' "$log"
  fi
  echo '::endgroup::'
  if [[ "$(tail -n 1 "$log")" != "$COMPLETE" || ( $status != 0 && $status != 1 ) ]]; then
    printf '::error::Inventory on %s is UNKNOWN: expected "%s" and exit 0 or 1, got exit %s.\n' "$where" "$COMPLETE" "$status" >&2
    exit 1
  fi
  if ! inventory_findings "$status" "$records" > "$result_dir/$name-errors"; then
    printf '::error::Inventory on %s is UNKNOWN: invalid completed result (exit %s).\n' "$where" "$status" >&2
    exit 1
  fi
  inventory_status=$status
}

finish_jobs() {
  local failed=0 pid
  for pid in "${replay_pids[@]}"; do
    wait "$pid" || failed=1
  done
  replay_pids=()
  return "$failed"
}

unknown() {
  printf '::error::The checker of the change base: %s; comparison UNKNOWN.\n' "$1" >&2
  exit 1
}

if [[ ( ${LEGION_BUN_REQUIRE_ARTIFACT:-} == 1 || $action_budgets == true ) && -z $artifact ]]; then
  unknown 'the required workflow capture artifact is missing'
fi

start=$SECONDS
git diff --no-renames --name-only -z "$base" "$head" -- bazel/ | checker_paths > "$scratch/changed" ||
  unknown 'could not compare the committed checker paths'
if [[ ${GITHUB_EVENT_NAME:-} == push && ${GITHUB_REF:-} == refs/heads/main && ${LEGION_BASE_KIND:-} == merged-range &&
      -f bazel/test-size-exceptions.tsv && -f bazel/slow-tests.tsv ]]; then
  python3 -IB bazel/ratchet_moves.py "$base" "$head" "$scratch" || unknown 'could not check repeated test moves'
fi
replay=false
if [[ -s $scratch/changed || -s $scratch/intermediates ]]; then
  replay=true
fi
readonly replay

if [[ -z $artifact ]]; then
  printf '%s\n' 'Bun runtime registration comparison did not run. The inventory used source rules alone.'
fi
if [[ -n $base_rules && $replay == false ]]; then
  run_inventory "$PWD" 'the candidate tree' head "$scratch" head --base-rules "$base_rules"
  printf 'test inventory: the checker is unchanged; elapsed %s s\n' "$((SECONDS - start))"
  exit "$inventory_status"
fi

head_tree=$scratch/head-tree
graph_for_head=$scratch/candidate.rules
graph_for_base=$scratch/comparison.rules
base_tree=$scratch/base-tree
base_bazel=$scratch/base-bazel
printf 'common "--repo_contents_cache=%s"\n' "$scratch/base-repo-contents" > "$scratch/base.bazelrc"
{
  printf '#!/usr/bin/env bash\nbazel=%q\nrc=%q\n' "$bazel" "$scratch/base.bazelrc"
  cat <<'SH'
cache=(--bazelrc="$rc")
if [[ -n ${LEGION_TARGET_BAZEL:-} ]]; then
  command=
  for arg in "$@"; do
    [[ $arg == --* ]] && continue
    command=$arg
    break
  done
  [[ $command == query ]] || cache=()
fi
exec "$bazel" "${cache[@]}" "$@"
SH
} > "$base_bazel"
chmod +x "$base_bazel"
git show "$base:bazel/bazel_patterns.py" > "$scratch/base-graph-reader.py" ||
  unknown 'the comparison base has no graph reader'
if [[ -n $base_rules ]]; then
  graph_for_base=$base_rules
else
  driver=bazel/casecap/capture_bun_registrations.py
  driver_revision=$base
  driver_mode=$(git --literal-pathspecs ls-tree "$base" -- "$driver" | cut -d' ' -f1)
  if [[ -z $driver_mode ]]; then
    if [[ -n $artifact && ${GITHUB_ACTIONS:-} == true ]]; then
      unknown 'the comparison base has no trusted workflow capture protocol'
    fi
    driver_revision=$head
    driver_mode=$(git --literal-pathspecs ls-tree "$head" -- "$driver" | cut -d' ' -f1)
  fi
  [[ $driver_mode == 100644 || $driver_mode == 100755 ]] ||
    unknown 'the trusted Bun registration capture driver is missing or is not a regular file'
  git show "$driver_revision:$driver" > "$scratch/capture-bun-registrations.py" ||
    unknown 'could not read the trusted Bun registration capture driver'
  if [[ -n $artifact ]]; then
    [[ -d $artifact ]] || unknown 'the required workflow capture artifact is missing'
    python3 -I "$scratch/capture-bun-registrations.py" --base "$base" --head "$head" \
      --verify-workflow-artifact "$artifact" || unknown 'could not verify the workflow capture artifact'
    graph_for_base=$artifact/base.rules
    graph_for_head=$artifact/head.rules
  else
    graph_started=$SECONDS
    python3 -I "$scratch/capture-bun-registrations.py" --base "$base" --head "$head" --out "$scratch/graphs" \
      --graphs-only --prepare-rules --base-rules "$graph_for_base" --head-rules "$graph_for_head" \
      --base-repo-contents-cache "$scratch/base-repo-contents" || unknown 'could not prepare both full rule graphs'
    printf 'test inventory: prepared both full rule graphs in %s s\n' "$((SECONDS - graph_started))"
  fi
fi
GIT_LFS_SKIP_SMUDGE=1 git worktree add --quiet --detach "$head_tree" "$head" || unknown 'could not check out the candidate'
own_trees+=("$head_tree")
GIT_LFS_SKIP_SMUDGE=1 git worktree add --quiet --detach "$base_tree" "$base" || unknown 'could not check out the comparison base'
own_trees+=("$base_tree")
if [[ -n $base_rules ]]; then
  (cd "$head_tree" && python3 -I - "$scratch/base-graph-reader.py" "$graph_for_head") <<'PY' || unknown 'could not capture the candidate rule graph'
import runpy
import sys

reader = runpy.run_path(sys.argv[1])["RuleGraph"]
if not reader.load(sys.argv[2]).tests():
    raise SystemExit("the rule graph contains no runnable tests")
PY
fi
graph_compatible=false
if [[ -f $head_tree/bazel/bazel_patterns.py ]] && { cmp -s "$head_tree/bazel/bazel_patterns.py" "$scratch/base-graph-reader.py" ||
  [[ -n $compatible_reader && $(git hash-object --no-filters "$head_tree/bazel/bazel_patterns.py") == "$compatible_reader" ]]; }; then
  graph_compatible=true
elif [[ -n $artifact ]]; then
  unknown 'the workflow graph schema differs from the candidate checker'
fi

candidate_tree=$head_tree
if [[ $replay == true ]]; then
  if [[ -n $base_rules ]]; then
    candidate_tree=$PWD
  else
    candidate_tree=$scratch/candidate-tree
    GIT_LFS_SKIP_SMUDGE=1 git worktree add --quiet --detach "$candidate_tree" "$head" || unknown 'could not stage the exact candidate checker'
    own_trees+=("$candidate_tree")
  fi
  { git ls-tree -rz --name-only "$base" -- bazel/ &&
    git ls-tree -rz --name-only "$head" -- bazel/; } |
    checker_paths | LC_ALL=C sort -zu > "$scratch/checkers" || unknown 'could not enumerate checker paths'
  while IFS= read -r -d '' path; do
    parent=$head_tree/${path%/*}
    while [[ $parent != "$head_tree" ]]; do
      [[ ! -L $parent ]] || unknown "the replay checker path $path has a symlink parent"
      parent=${parent%/*}
    done
    rm -f -- "$head_tree/$path"
    mode=$(git --literal-pathspecs ls-tree "$base" -- "$path" | cut -d' ' -f1)
    [[ -n $mode ]] || continue
    [[ $mode == 100644 || $mode == 100755 ]] || unknown "the base checker path $path is not a regular file"
    mkdir -p "$head_tree/${path%/*}"
    git show "$base:$path" > "$head_tree/$path" || unknown "could not read $path at $base"
    [[ $mode != 100755 ]] || chmod +x "$head_tree/$path"
  done < "$scratch/checkers"
  shard_base=2121ea9672b281b644972373e0ce0eab79e9347c
  shard_change=face9e6d26dc98f7212fa80f733cd1439d54cde8
  shard_blob=7851135139275001dbfdd85dc9a451a5468ee48f
  if [[ -n $compatible_reader ]]; then
    shard_base=$inventory_checked
    shard_change=dac2230d587fde04e6ae4fd37dabafde6b841f73
    shard_blob=c3d7f4e6760d78cb624de4b614f1db050414f6e7
  fi
  if [[ $base == "$shard_base" ]]; then
    if git merge-base --is-ancestor "$shard_change" "$head"; then
      git show "$shard_change:bazel/slow_tests.py" > "$scratch/shard-checker" ||
        unknown 'could not read the merged slow-test checker for moved shards'
      [[ $(git hash-object "$scratch/shard-checker") == "$shard_blob" ]] ||
        unknown 'the moved-shard checker does not match its reviewed contents'
      for tree in "$head_tree" "$base_tree"; do
        cp "$scratch/shard-checker" "$tree/bazel/slow_tests.py" || unknown 'could not install the moved-shard checker'
      done
      printf 'test inventory: replay moved shards with bazel/slow_tests.py from %s on both trees; comparison base %s\n' "$shard_change" "$base"
    elif (( $? != 1 )); then
      unknown 'could not check the ancestry of the moved-shard checker'
    fi
  fi
  base_blob=$(git rev-parse --verify "$base:bazel/test-inventory.sh") ||
    unknown "the inventory of $base has no committed script"
  git cat-file blob "$base_blob" > "$scratch/base-inventory" || unknown "could not read the inventory of $base"
  grep -qxF "echo \"$COMPLETE\"" "$scratch/base-inventory" ||
    unknown "the inventory of $base has no trusted completion marker"
  grep -qF 'LEGION_INVENTORY_FINDINGS' "$scratch/base-inventory" ||
    unknown "the inventory of $base writes no finding records"
fi

if [[ -s $scratch/intermediates ]]; then
  python3 -IB bazel/ratchet_moves.py --verify "$scratch" || unknown 'could not verify intermediate tests'
  if [[ $candidate_tree == "$PWD" ]]; then
    candidate_tree=$scratch/candidate-tree
    GIT_LFS_SKIP_SMUDGE=1 git worktree add --quiet --detach "$candidate_tree" "$head" || unknown 'could not copy the candidate for repeated moves'
    own_trees+=("$candidate_tree")
  fi
  for tree in "$candidate_tree" "$head_tree"; do
    [[ ! -L $tree/bazel ]] || unknown 'the inventory directory is a symlink'
    cp --remove-destination "$scratch/"{test-size-exceptions,slow-tests}.tsv "$tree/bazel/"
  done
fi

new_findings=
if [[ $replay == true ]]; then
  replay_base=()
  if [[ $action_budgets == true ]] || grep -qF -- '--base-rules)' "$scratch/base-inventory"; then
    replay_base=(--base-rules "$graph_for_base")
  fi
  run_inventory "$head_tree" 'the candidate tree using the base checker' base-checker-tree "$scratch" head \
    --rules "$graph_for_head" "${replay_base[@]}" > "$scratch/base-checker-tree.output" 2>&1 &
  replay_pids+=("$!")
  BAZEL=$base_bazel run_inventory "$base_tree" 'the comparison tree using the base checker' base-checker-base "$scratch" base \
    --rules "$graph_for_base" "${replay_base[@]}" > "$scratch/base-checker-base.output" 2>&1 &
  replay_pids+=("$!")
  replay_failed=0
  finish_jobs || replay_failed=1
  cat "$scratch/base-checker-tree.output" "$scratch/base-checker-base.output"
  ((replay_failed == 0)) || exit 1
  new_findings=$(LC_ALL=C comm -23 "$scratch/base-checker-tree-errors" "$scratch/base-checker-base-errors")
fi
readonly new_findings

candidate_matches_head() {
  local tree=$1 extra
  local -a paths=()
  # A copy for repeated moves holds the intermediate tables in place of the candidate's.
  if [[ -s $scratch/intermediates && $tree != "$PWD" ]]; then
    paths=(. ':(exclude)bazel/test-size-exceptions.tsv' ':(exclude)bazel/slow-tests.tsv')
    cmp -s "$scratch/test-size-exceptions.tsv" "$tree/bazel/test-size-exceptions.tsv" &&
      cmp -s "$scratch/slow-tests.tsv" "$tree/bazel/slow-tests.tsv" || return 1
  fi
  [[ $(git -C "$tree" rev-parse --verify HEAD) == "$head" ]] &&
    git -C "$tree" ls-files -v | LC_ALL=C awk '!/^H / { exit 1 }' &&
    git -C "$tree" ls-files -z | git -C "$tree" check-attr -z --stdin --all |
      LC_ALL=C awk -v RS='\0' 'NR % 3 == 2 && $0 == "filter" { exit 1 }' &&
    git -C "$tree" -c core.fsmonitor=false -c core.checkStat=default -c core.trustctime=true \
      diff --quiet "$head" -- "${paths[@]}" &&
    extra=$(git -C "$tree" ls-files --others --exclude=node_modules/ --exclude=/.jj/ --exclude=/.worktrees/) &&
    [[ -z $extra ]]
}

candidate_changed() {
  echo '::error::The candidate changed during inventory. Run the check again.' >&2
  exit 1
}

candidate_scratch=$(mktemp -d)
head_arguments=()
if candidate_matches_head "$candidate_tree"; then
  if [[ $graph_compatible == true ]]; then
    head_arguments=(--rules "$graph_for_head" --base-rules "$graph_for_base")
  fi
elif [[ -z $base_rules ]]; then
  candidate_changed
fi
run_inventory "$candidate_tree" 'the candidate tree' head "$candidate_scratch" head "${head_arguments[@]}"
if [[ -z $base_rules || ${head_arguments[0]:-} == --rules ]] && ! candidate_matches_head "$candidate_tree"; then
  candidate_changed
fi
head_status=$inventory_status
if [[ $replay == false ]]; then
  printf 'test inventory: the checker is unchanged; elapsed %s s\n' "$((SECONDS - start))"
  exit "$head_status"
fi
if [[ -n $new_findings ]]; then
  jq -r --arg base "$base" '
    "The checker of the change base (\($base)) finds in this tree: "
    + (if .file == "" then "" else "\(.file): " end) + .message
    | "::error::" + (gsub("%"; "%25") | gsub("\r"; "%0D") | gsub("\n"; "%0A"))
  ' <<< "$new_findings"
  head_status=1
fi
printf 'test inventory: elapsed %s s with both checkers\n' "$((SECONDS - start))"
exit "$head_status"
