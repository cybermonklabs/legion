#!/usr/bin/env bash
set -euo pipefail

base_rules=
if (( $# == 2 )) && [[ $1 == --base-rules && $2 == /* && -s $2 ]]; then
  base_rules=$2
elif (( $# != 0 )); then
  echo 'usage: bazel/check-inventory.sh [--base-rules ABSOLUTE_FILE]' >&2
  exit 2
fi

cd "$(dirname "${BASH_SOURCE[0]}")/.."
readonly COMPLETE='test inventory: complete'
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
  local checker='^bazel/(.*\.(py|pyc|so)|(.*/)?__init__\.[^/]+|(.*/)?__pycache__/[^/]+|(check|test)-inventory\.sh|change-base\.sh|casecap/[^/]+\.cjs|casecap/census/[^/]+\.go)$'
  while IFS= read -r -d '' path; do
    if [[ $path =~ $checker && $path != *_test.py ]]; then
      printf '%s\0' "$path"
    fi
  done
}

inventory_findings() {
  python3 -I - "$@" "$scratch" "$PWD" "$bazel" <<'PY'
from contextlib import redirect_stdout
from io import StringIO
import json
import re
import runpy
import sys
from pathlib import Path

status, records, name, scratch, checkout, bazel = sys.argv[1:]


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


def observed_deadline_findings(rule, reader):
    sys.path.insert(0, str(Path(checkout, "bazel")))
    from size_ratchet import check_deadlines, limits, timeout_caps, workflow_timeout_pins

    base_tree = Path(scratch, "base-tree")
    caps = timeout_caps(limits(base_tree / ".bazelrc", required=False),
                        workflow_timeout_pins(base_tree / ".github/workflows/ci.yaml"))
    problems = []
    with redirect_stdout(StringIO()):
        check_deadlines(reader((rule.line,)), caps, problems)
    return problems


def comparable_findings(findings, graph, reader):
    """The legacy records that the surviving base rules can establish."""
    label_pattern = re.compile(r"""(?<![\w@/])(?:@@)?(//[^:\s]*:[^\s:(),"';]+)""")
    missing_inputs = [label for label in graph.dependents if label.partition(":")[0] in graph.unloaded]
    affected = graph.closure(missing_inputs, graph.dependents)
    for record in findings:
        file, message = record["file"], record["message"]
        if (message.startswith((f"{file} is in the srcs of no go_test target",
                                f"{file} is in no Bazel test target"))
                or "holds it in its data, so nothing runs it" in message):
            continue
        labels = label_pattern.findall(message)
        if any(label.partition(":")[0] in graph.unloaded for label in labels):
            continue
        if affected.intersection(labels):
            if file or len(labels) != 1:
                continue
            label = labels[0]
            if label not in graph.rules or not message.startswith(f"{label}: its deadline of "):
                continue
            if message not in observed_deadline_findings(graph.rules[label], reader):
                continue
        if not any(label in graph.rules for label in labels):
            continue
        yield record


try:
    findings = []
    for record in read_findings():
        if (not isinstance(record, dict) or record.keys() != {"file", "message"}
                or not all(isinstance(value, str) for value in record.values())
                or not record["message"].strip()):
            raise ValueError("expected a finding with a file string and nonempty message")
        findings.append(record)
    if status == "1" and not findings:
        raise ValueError("exit 1 without an error finding")
    if status == "0" and findings:
        raise ValueError("exit 0 with error findings")
    comparison = Path(scratch, "comparison.rules")
    if name == "base-checker-base" and Path(scratch, "unloaded").is_file():
        reader = runpy.run_path(str(Path(checkout, "bazel/bazel_patterns.py")))["RuleGraph"]
        with comparison.open() as rules:
            findings = comparable_findings(findings, reader(rules), reader)
    normalized = {json.dumps({key: normalize(value) for key, value in record.items()}, sort_keys=True)
                  for record in findings}
except (OSError, ValueError) as error:
    sys.exit(str(error))
for finding in sorted(normalized):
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
  (cd "$tree" && TMPDIR=$result_dir LEGION_INVENTORY_FINDINGS=$records PYTHONSAFEPATH=1 \
    timeout "${timeout_flags[@]}" 360 bash bazel/test-inventory.sh "$@") > "$log" 2>&1 || status=$?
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
  if ! inventory_findings "$status" "$records" "$name" > "$result_dir/$name-errors"; then
    printf '::error::Inventory on %s is UNKNOWN: invalid completed result (exit %s).\n' "$where" "$status" >&2
    exit 1
  fi
  inventory_status=$status
}

capture_graph() {
  local tree=$1 output=$2 emptied=${3:-}
  (cd "$tree" && python3 -I - "$scratch/base-graph-reader.py" "$output" "$emptied") <<'PY'
import runpy
import sys

reader = runpy.run_path(sys.argv[1])["RuleGraph"]
if not reader.load(sys.argv[2]).tests() and not sys.argv[3]:
    raise SystemExit("the rule graph contains no runnable tests")
PY
}

# A base that does not load is read without the packages that the change repairs. The graph names
# them, so that each check that reads it says what it did not compare.
capture_base_graph() {
  local recovery_helper=$PWD/bazel/bazel_patterns.py
  capture_graph "$base_tree" "$graph_for_base" && return
  (cd "$base_tree" && python3 -I "$recovery_helper" empty-unloaded "$head_tree") > "$scratch/unloaded" || return
  capture_graph "$base_tree" "$graph_for_base" emptied || return
  jq -Rc '{type: "UNLOADED", package: .}' "$scratch/unloaded" >> "$graph_for_base"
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
git diff --no-renames --name-only -z "$base" "$head" -- bazel/ | checker_paths > "$scratch/changed" ||
  unknown 'could not compare the committed checker paths'
checker_changed=false
if [[ -s $scratch/changed ]]; then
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
  BAZEL=$base_bazel capture_base_graph > "$scratch/comparison-query.log" 2>&1 &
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
  base_blob=$(git rev-parse --verify "$base:bazel/test-inventory.sh") ||
    unknown "the inventory of $base has no committed script"
  git cat-file blob "$base_blob" > "$scratch/base-inventory" || unknown "could not read the inventory of $base"
  grep -qxF "echo \"$COMPLETE\"" "$scratch/base-inventory" ||
    unknown "the inventory of $base has no trusted completion marker"
  grep -qF 'LEGION_INVENTORY_FINDINGS' "$scratch/base-inventory" ||
    unknown "the inventory of $base writes no finding records"
fi
readonly checker_changed

new_findings=
if [[ $checker_changed == true ]]; then
  replay_base=()
  base_replay=()
  if grep -qF -- '--base-rules)' "$scratch/base-inventory"; then
    base_replay=(--base-rules "$graph_for_base")
    replay_base=("${base_replay[@]}")
    if [[ -s $scratch/unloaded ]]; then
      replay_graph=$scratch/replay-comparison.rules
      python3 -I - "$scratch/base-graph-reader.py" "$PWD/bazel" "$graph_for_base" "$base_tree" \
        > "$replay_graph" <<'PY' || unknown "could not prepare the comparison graph for replay"
import runpy
import sys
from pathlib import Path

base_reader, tools, base, base_tree = sys.argv[1:]
if hasattr(runpy.run_path(base_reader)["RuleGraph"](()), "unloaded"):
    sys.stdout.write(Path(base).read_text())
else:
    sys.path.insert(0, tools)
    from bazel_patterns import RuleGraph

    graph = RuleGraph.load(base)
    for rule in graph.rules.values():
        print(rule.line)
    ledger = Path(base_tree, "bazel/test-size-exceptions.tsv")
    if ledger.is_file():
        from size_ratchet import allowance_rule_lines, read_exceptions

        rows = read_exceptions(ledger.read_bytes(), ledger)
        for rule in allowance_rule_lines(rows, graph.unloaded):
            print(rule)
PY
      replay_base=(--base-rules "$replay_graph")
    fi
  fi
  run_inventory "$head_tree" 'the candidate tree using the base checker' base-checker-tree "$scratch" \
    --rules "$graph_for_head" "${replay_base[@]}" > "$scratch/base-checker-tree.output" 2>&1 &
  replay_pids+=("$!")
  if [[ -s $scratch/unloaded ]]; then
    git -C "$base_tree" diff --name-only -z -- ':(glob)**/BUILD' ':(glob)**/BUILD.bazel' > "$scratch/emptied-builds" &&
      git --literal-pathspecs -C "$base_tree" restore --worktree --pathspec-from-file="$scratch/emptied-builds" \
        --pathspec-file-nul || unknown 'could not restore the comparison BUILD files for inventory'
    printf 'test inventory: the comparison base %s does not load %s; compare findings supported by the remaining graph.\n' \
      "$base" "$(paste -sd ' ' "$scratch/unloaded")"
  fi
  BAZEL=$base_bazel run_inventory "$base_tree" 'the comparison tree using the base checker' base-checker-base "$scratch" \
    --rules "$graph_for_base" "${base_replay[@]}" > "$scratch/base-checker-base.output" 2>&1 &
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
    git diff --quiet "$head" -- &&
    extra=$(git ls-files --others --exclude=node_modules --exclude=/.jj --exclude=/.worktrees \
      --exclude='**/__pycache__/*.pyc') && [[ -z $extra ]]
}

candidate_scratch=$(mktemp -d)
head_arguments=()
if [[ $checker_changed == true && $graph_compatible == true ]] && candidate_matches_head; then
  mv -- "$graph_for_head" "$graph_for_base" "$candidate_scratch/"
  head_arguments=(--rules "$candidate_scratch/candidate.rules" --base-rules "$candidate_scratch/comparison.rules")
elif [[ $checker_changed == false && -n $base_rules ]]; then
  head_arguments=(--base-rules "$base_rules")
fi
run_inventory "$PWD" 'the candidate tree' head "$candidate_scratch" "${head_arguments[@]}"
if [[ ${head_arguments[0]:-} == --rules ]] && ! candidate_matches_head; then
  echo '::error::The candidate changed during inventory. Run the check again.' >&2
  exit 1
fi
head_status=$inventory_status
if [[ $checker_changed == false ]]; then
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
