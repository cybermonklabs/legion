#!/usr/bin/env bash
set -euo pipefail

legacy_only=false
if [[ ${1:-} == --legacy ]]; then
  legacy_only=true
  shift
fi
if (( $# != 0 )); then
  echo 'usage: bazel/check-inventory.sh [--legacy]' >&2
  exit 2
fi

cd "$(dirname "${BASH_SOURCE[0]}")/.."
readonly COMPLETE='test inventory: complete'
readonly LEGACY_INVENTORY=1a6cc7f95d18d1afc543820a2b5284c86caba3cd
base=$(git rev-parse --verify "${LEGION_BASE_SHA:?Missing CI comparison base}^{commit}")
head=$(git rev-parse --verify 'HEAD^{commit}')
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
  local checker='^(bazel/(.*\.(py|pyc|so)|(.*/)?__init__\.[^/]+|(.*/)?__pycache__/[^/]+|(check|test)-inventory\.sh|change-base\.sh|casecap/[^/]+\.cjs|casecap/census/[^/]+\.go)|tools/(tagged-tests|test-selectors)/[^/]+\.go)$'
  while IFS= read -r -d '' path; do
    if [[ $path =~ $checker && $path != *_test.@(py|go) ]]; then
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

record_format, status, log, records, scratch, checkout, bazel = sys.argv[1:]
annotation = re.compile(r"::error(?: file=(.+?))?::(.*)")


def unique_fields(pairs):
    fields = dict(pairs)
    if len(fields) != len(pairs):
        raise ValueError("duplicate finding field")
    return fields


def read_findings():
    if record_format == "legacy":
        with Path(log).open(encoding="utf-8") as stream:
            for line in stream:
                if line.startswith(("::error::", "::error ")):
                    match = annotation.fullmatch(line.rstrip("\n"))
                    if match is None:
                        raise ValueError("malformed legacy error annotation")
                    file, message = match.groups()
                    message = re.sub(
                        r"^(\d+) of \d+ (test files are in no Bazel test target "
                        r"\(Go \d+, Bun \d+, shell \d+, Python \d+\)); \d+ more are excluded with a reason$",
                        r"\1 \2",
                        message,
                    )
                    yield {"file": file or "", "message": message}
        return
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
  local tree=$1 where=$2 name=$3 format=$4 result_dir=$5 status=0 started=$SECONDS
  shift 5
  local log=$result_dir/$name.log records=$result_dir/$name.jsonl
  (cd "$tree" && TMPDIR=$result_dir LEGION_INVENTORY_FINDINGS=$records PYTHONSAFEPATH=1 \
    timeout --kill-after=10s 360 bash bazel/test-inventory.sh "$@") > "$log" 2>&1 || status=$?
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
  if ! inventory_findings "$format" "$status" "$log" "$records" > "$result_dir/$name-errors"; then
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
git diff --no-renames --name-only -z "$base" "$head" -- bazel/ tools/tagged-tests/ tools/test-selectors/ | checker_paths > "$scratch/changed" ||
  unknown 'could not compare the committed checker paths'
checker_changed=false
if [[ $legacy_only == true || -s $scratch/changed ]]; then
  checker_changed=true
  head_tree=$scratch/head-tree
  graph_for_head=$scratch/candidate.rules
  graph_for_base=$scratch/comparison.rules
  base_tree=$scratch/base-tree
  git worktree add --quiet --detach "$head_tree" "$head" || unknown 'could not check out the candidate'
  own_trees+=("$head_tree")
  git worktree add --quiet --detach "$base_tree" "$base" || unknown 'could not check out the comparison base'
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
  git show "$base:bazel/bazel_patterns.py" > "$scratch/base-graph-reader.py" ||
    unknown "the comparison base has no graph reader"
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
  { git ls-tree -rz --name-only "$base" -- bazel/ tools/tagged-tests/ tools/test-selectors/ &&
    git ls-tree -rz --name-only "$head" -- bazel/ tools/tagged-tests/ tools/test-selectors/; } |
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
  base_blob=$(git rev-parse --verify "$base:bazel/test-inventory.sh") ||
    unknown "the inventory of $base has no committed script"
  git cat-file blob "$base_blob" > "$scratch/base-inventory" || unknown "could not read the inventory of $base"
  base_format=legacy
  if [[ $base_blob == "$LEGACY_INVENTORY" ]]; then
    [[ "$(grep -cxF 'exit "$failed"' "$scratch/base-inventory")" == 1 &&
      "$(tail -n 1 "$scratch/base-inventory")" == 'exit "$failed"' ]] ||
      unknown "the audited legacy inventory of $base has no final status"
    for tree in "$head_tree" "$base_tree"; do
      [[ "$(git hash-object "$tree/bazel/test-inventory.sh")" == "$base_blob" ]] ||
        unknown "the replay does not contain the audited legacy inventory of $base"
      sed -i "\$s/^exit \"\\\$failed\"\$/echo \"$COMPLETE\"\\nexit \"\$failed\"/" "$tree/bazel/test-inventory.sh"
    done
  else
    grep -qxF "echo \"$COMPLETE\"" "$scratch/base-inventory" ||
      unknown "the inventory of $base has no trusted completion marker"
    if grep -qF 'LEGION_INVENTORY_FINDINGS' "$scratch/base-inventory"; then
      base_format=json
    fi
  fi
fi
readonly checker_changed

new_findings=
if [[ $checker_changed == true ]]; then
  replay_base=()
  if grep -qF -- '--base-rules)' "$scratch/base-inventory"; then
    replay_base=(--base-rules "$graph_for_base")
  fi
  run_inventory "$head_tree" 'the candidate tree using the base checker' base-checker-tree "$base_format" "$scratch" \
    --rules "$graph_for_head" "${replay_base[@]}" > "$scratch/base-checker-tree.output" 2>&1 &
  replay_pids+=("$!")
  BAZEL=$base_bazel run_inventory "$base_tree" 'the comparison tree using the base checker' base-checker-base "$base_format" "$scratch" \
    --rules "$graph_for_base" "${replay_base[@]}" > "$scratch/base-checker-base.output" 2>&1 &
  replay_pids+=("$!")
  replay_failed=0
  finish_jobs || replay_failed=1
  cat "$scratch/base-checker-tree.output" "$scratch/base-checker-base.output"
  ((replay_failed == 0)) || exit 1
  new_findings=$(LC_ALL=C comm -23 "$scratch/base-checker-tree-errors" "$scratch/base-checker-base-errors")
fi
readonly new_findings
head_status=0
if [[ $legacy_only == false ]]; then
  candidate_scratch=$(mktemp -d)
  head_arguments=()
  if [[ $checker_changed == true && $graph_compatible == true ]]; then
    mv -- "$graph_for_head" "$graph_for_base" "$candidate_scratch/"
    head_arguments=(--rules "$candidate_scratch/candidate.rules" --base-rules "$candidate_scratch/comparison.rules")
  fi
  run_inventory "$PWD" 'the candidate tree' head json "$candidate_scratch" "${head_arguments[@]}"
  head_status=$inventory_status
  if [[ $checker_changed == false ]]; then
    printf 'test inventory: the checker is unchanged; elapsed %s s\n' "$((SECONDS - start))"
    exit "$head_status"
  fi
else
  printf 'test inventory: used the historical checker for both trees\n'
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
