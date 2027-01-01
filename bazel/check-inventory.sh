#!/usr/bin/env bash
set -euo pipefail

base_rules=
if (( $# == 2 )) && [[ $1 == --base-rules && $2 == /* && -s $2 ]]; then
  base_rules=$2
elif (( $# != 0 )); then
  echo 'usage: bazel/check-inventory.sh [--base-rules ABSOLUTE_FILE]' >&2
  exit 2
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
main_push=false
if [[ ${GITHUB_EVENT_NAME:-} == push && ${GITHUB_REF:-} == refs/heads/main && ${LEGION_BASE_KIND:-} == merged-range ]]; then
  main_push=true
fi
# On a push to main the inventory has a base of its own (.github/scripts/main-cache-inventory-base.sh).
if [[ $main_push == true && -n ${LEGION_INVENTORY_BASE_SHA:-} ]]; then
  inventory_base=$(git rev-parse --verify "$LEGION_INVENTORY_BASE_SHA^{commit}")
  if [[ $inventory_base != "$base" ]]; then
    printf 'The inventory is compared with %s; test selection still starts at %s.\n' "$inventory_base" "$base"
    base=$inventory_base
    # The rules that the caller read are those of the other base.
    base_rules=
  fi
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
  # On a push to main the runner is thrown away after this job, so the trees stay: removing them took up to 108 s
  # of this step's time. Their Bazel servers are shut down, since each would hold memory in the later steps. A
  # server can outlive its shutdown, also one that returns zero, and then gets a SIGKILL.
  if [[ $main_push == true ]]; then
    local stop_started=$SECONDS killed=0 process
    for tree in "${own_trees[@]}"; do
      # Bazel names its server's workspace by the path without symbolic links.
      tree=$(cd "$tree" && pwd -P) || continue
      (cd "$tree" && timeout --kill-after=1s 10s "$bazel" shutdown) > /dev/null 2>&1 || true
      # Only a process with exactly this argument. The argument comes on stdin, so grep doesn't find itself.
      while IFS= read -r process; do
        process=${process#/proc/}
        if kill -KILL "${process%/cmdline}" 2> /dev/null; then
          killed=$((killed + 1))
        fi
      done < <(grep -lszxF -f - -- /proc/[0-9]*/cmdline <<< "--workspace_directory=$tree")
    done
    ((${#own_trees[@]} == 0)) || printf 'test inventory: shut down Bazel in %s trees in %s s, servers that needed a SIGKILL: %s\n' "${#own_trees[@]}" "$((SECONDS - stop_started))" "$killed"
    return
  fi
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
    for path in (f"{scratch}/head-tree", f"{scratch}/base-tree", checkout):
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
  local tree=$1 where=$2 name=$3 result_dir=$4 status=0 started=$SECONDS
  shift 4
  local log=$result_dir/$name.log records=$result_dir/$name.jsonl
  local -a timeout_flags=(--kill-after=10s)
  # The warm workflow owns this process group and reaps it on cancellation or failure.
  if [[ -n $base_rules ]]; then timeout_flags+=(--foreground); fi
  (cd "$tree" && TMPDIR=$result_dir LEGION_INVENTORY_FINDINGS=$records PYTHONSAFEPATH=1 PYTHONDONTWRITEBYTECODE=1 \
    timeout "${timeout_flags[@]}" "$time_limit" bash bazel/test-inventory.sh "$@") > "$log" 2>&1 || status=$?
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

capture_graph() {
  local tree=$1 output=$2
  (cd "$tree" && python3 -I - "$scratch/base-graph-reader.py" "$output") <<'PY'
import runpy
import sys

reader = runpy.run_path(sys.argv[1])["RuleGraph"]
if not reader.load(sys.argv[2]).tests():
    raise SystemExit("the rule graph contains no runnable tests")
PY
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

start=$SECONDS
# A push to main is compared with the newest commit whose run passed, whose checker lacks each repair made
# since. The commit before the push holds those repairs, and no change that the push itself makes.
checker=$base
if [[ $main_push == true ]]; then
  checker=$(git rev-parse --verify "$(jq -r .before "$GITHUB_EVENT_PATH")^{commit}") ||
    unknown 'could not read the commit before the push'
  printf 'Second checker: that of %s, the commit before the push. Earlier limits: those of %s.\n' "$checker" "$base"
fi
# Neither replay runs or reads this script, so a change to it alone starts none.
git diff --no-renames --name-only -z "$checker" "$head" -- bazel/ ':(exclude)bazel/check-inventory.sh' |
  checker_paths > "$scratch/changed" ||
  unknown 'could not compare the committed checker paths'
if [[ $main_push == true && -f bazel/test-size-exceptions.tsv && -f bazel/slow-tests.tsv ]]; then
  python3 -IB bazel/ratchet_moves.py "$base" "$head" "$scratch" || unknown 'could not check repeated test moves'
fi
replay=false
if [[ -s $scratch/changed || -s $scratch/intermediates ]]; then
  replay=true
  head_tree=$scratch/head-tree
  graph_for_head=$scratch/candidate.rules
  graph_for_base=$scratch/comparison.rules
  base_tree=$scratch/base-tree
  GIT_LFS_SKIP_SMUDGE=1 git worktree add --quiet --detach "$head_tree" "$head" || unknown 'could not check out the candidate'
  own_trees+=("$head_tree")
  GIT_LFS_SKIP_SMUDGE=1 git worktree add --quiet --detach "$base_tree" "$base" || unknown 'could not check out the comparison base'
  own_trees+=("$base_tree")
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
  git show "$checker:bazel/bazel_patterns.py" > "$scratch/base-graph-reader.py" ||
    unknown "$checker has no graph reader"
  graph_started=$SECONDS
  capture_graph "$head_tree" "$graph_for_head" > "$scratch/candidate-query.log" 2>&1 &
  replay_pids+=("$!")
  BAZEL=$base_bazel capture_graph "$base_tree" "$graph_for_base" > "$scratch/comparison-query.log" 2>&1 &
  replay_pids+=("$!")
  if ! finish_jobs; then
    cat "$scratch/candidate-query.log" "$scratch/comparison-query.log"
    unknown "could not capture the candidate and comparison rule graphs"
  fi
  printf 'test inventory: captured both rule graphs in %s s\n' "$((SECONDS - graph_started))"
  graph_compatible=false
  if [[ -f bazel/bazel_patterns.py ]] && cmp -s bazel/bazel_patterns.py "$scratch/base-graph-reader.py"; then
    graph_compatible=true
  fi
  checker_trees=("$head_tree")
  [[ $checker == "$base" ]] || checker_trees+=("$base_tree")
  for commit in "$checker" "$base" "$head"; do git ls-tree -rz --name-only "$commit" -- bazel/ || exit 1; done |
    checker_paths | LC_ALL=C sort -zu > "$scratch/checkers" || unknown 'could not enumerate checker paths'
  for tree in "${checker_trees[@]}"; do
    while IFS= read -r -d '' path; do
      parent=$tree/${path%/*}
      while [[ $parent != "$tree" ]]; do
        [[ ! -L $parent ]] || unknown "the replay checker path $path has a symlink parent"
        parent=${parent%/*}
      done
      rm -f -- "$tree/$path"
      mode=$(git --literal-pathspecs ls-tree "$checker" -- "$path" | cut -d' ' -f1)
      [[ -n $mode ]] || continue
      [[ $mode == 100644 || $mode == 100755 ]] || unknown "the base checker path $path is not a regular file"
      mkdir -p "$tree/${path%/*}"
      git show "$checker:$path" > "$tree/$path" || unknown "could not read $path at $checker"
      [[ $mode != 100755 ]] || chmod +x "$tree/$path"
    done < "$scratch/checkers"
  done
  base_blob=$(git rev-parse --verify "$checker:bazel/test-inventory.sh") ||
    unknown "the inventory of $checker has no committed script"
  git cat-file blob "$base_blob" > "$scratch/base-inventory" || unknown "could not read the inventory of $checker"
  grep -qxF "echo \"$COMPLETE\"" "$scratch/base-inventory" ||
    unknown "the inventory of $checker has no trusted completion marker"
  grep -qF 'LEGION_INVENTORY_FINDINGS' "$scratch/base-inventory" ||
    unknown "the inventory of $checker writes no finding records"
fi
readonly replay

candidate_tree=$PWD
if [[ -s $scratch/intermediates ]]; then
  python3 -IB bazel/ratchet_moves.py --verify "$scratch" || unknown 'could not verify intermediate tests'
  candidate_tree=$scratch/candidate-tree
  GIT_LFS_SKIP_SMUDGE=1 git worktree add --quiet --detach "$candidate_tree" "$head" || unknown 'could not copy the candidate for repeated moves'
  own_trees+=("$candidate_tree")
  for tree in "$candidate_tree" "$head_tree"; do
    [[ ! -L $tree/bazel ]] || unknown 'the inventory directory is a symlink'
    cp --remove-destination "$scratch/"{test-size-exceptions,slow-tests}.tsv "$tree/bazel/"
  done
fi

new_findings=
if [[ $replay == true ]]; then
  replay_base=()
  if grep -qF -- '--base-rules)' "$scratch/base-inventory"; then
    replay_base=(--base-rules "$graph_for_base")
  fi
  run_inventory "$head_tree" 'the candidate tree using the base checker' base-checker-tree "$scratch" \
    --rules "$graph_for_head" "${replay_base[@]}" > "$scratch/base-checker-tree.output" 2>&1 &
  replay_pids+=("$!")
  BAZEL=$base_bazel run_inventory "$base_tree" 'the comparison tree using the base checker' base-checker-base "$scratch" \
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
  local extra
  [[ $(git rev-parse --verify HEAD) == "$head" ]] &&
    git ls-files -v | LC_ALL=C awk '!/^H / { exit 1 }' &&
    git ls-files -z | git check-attr -z --stdin --all | LC_ALL=C awk -v RS='\0' 'NR % 3 == 2 && $0 == "filter" { exit 1 }' &&
    git -c core.fsmonitor=false -c core.checkStat=default -c core.trustctime=true diff --quiet "$head" -- &&
    extra=$(git ls-files --others --exclude=node_modules/ --exclude=/.jj/ --exclude=/.worktrees/) &&
    [[ -z $extra ]]
}

candidate_scratch=$(mktemp -d)
head_arguments=()
if [[ $replay == true && $graph_compatible == true ]] && candidate_matches_head; then
  mv -- "$graph_for_head" "$graph_for_base" "$candidate_scratch/"
  head_arguments=(--rules "$candidate_scratch/candidate.rules" --base-rules "$candidate_scratch/comparison.rules")
elif [[ $replay == false && -n $base_rules ]]; then
  head_arguments=(--base-rules "$base_rules")
fi
if [[ $candidate_tree != "$PWD" ]] && ! candidate_matches_head; then
  unknown 'the candidate changed before checking repeated moves'
fi
run_inventory "$candidate_tree" 'the candidate tree' head "$candidate_scratch" "${head_arguments[@]}"
if [[ ${head_arguments[0]:-} == --rules || $candidate_tree != "$PWD" ]] && ! candidate_matches_head; then
  echo '::error::The candidate changed during inventory. Run the check again.' >&2
  exit 1
fi
head_status=$inventory_status
if [[ $replay == false ]]; then
  printf 'test inventory: the checker is unchanged; elapsed %s s\n' "$((SECONDS - start))"
  exit "$head_status"
fi

if [[ -n $new_findings ]]; then
  jq -r --arg base "$base" --arg checker "$checker" '
    "The checker of \($checker) finds in this tree, compared with \($base): "
    + (if .file == "" then "" else "\(.file): " end) + .message
    | "::error::" + (gsub("%"; "%25") | gsub("\r"; "%0D") | gsub("\n"; "%0A"))
  ' <<< "$new_findings"
  head_status=1
fi
printf 'test inventory: elapsed %s s with both checkers\n' "$((SECONDS - start))"
exit "$head_status"
