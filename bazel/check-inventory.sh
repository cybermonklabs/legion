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
  # of this step's time. Only their Bazel servers are asked to shut down, since each holds memory.
  if [[ $main_push == true ]]; then
    local stop_started=$SECONDS failed=0
    for tree in "${own_trees[@]}"; do
      (cd "$tree" && timeout --kill-after=1s 10s "$bazel" shutdown) > /dev/null 2>&1 || failed=$((failed + 1))
    done
    ((${#own_trees[@]} == 0)) || printf 'test inventory: ran bazel shutdown in %s trees in %s s; failed or cut after 10 s: %s\n' "${#own_trees[@]}" "$((SECONDS - stop_started))" "$failed"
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

capture_base_graph() {
  local recovery_helper=$PWD/bazel/bazel_patterns.py
  capture_graph "$base_tree" "$graph_for_base" && return
  (cd "$base_tree" && python3 -I "$recovery_helper" empty-unloaded "$head_tree") > "$scratch/unloaded" || return
  capture_graph "$base_tree" "$graph_for_base" emptied || return
  jq -Rc '{type: "UNLOADED", package: .}' "$scratch/unloaded" >> "$graph_for_base"
}

replace_checkers() {
  local tree=$1 path parent mode entry
  local -A modes=()
  while IFS= read -r -d '' entry; do
    modes[${entry#*$'\t'}]=${entry%% *}
  done < "$scratch/checker-entries"
  while IFS= read -r -d '' path; do
    parent=$tree/${path%/*}
    while [[ $parent != "$tree" ]]; do
      [[ ! -L $parent ]] || unknown "the replay checker path $path has a symlink parent"
      parent=${parent%/*}
    done
    rm -f -- "$tree/$path"
    mode=${modes[$path]:-}
    [[ -n $mode ]] || continue
    [[ $mode == 100644 || $mode == 100755 ]] || unknown "the base checker path $path is not a regular file"
    [[ -d $tree/${path%/*} ]] || mkdir -p "$tree/${path%/*}"
    git show "$checker:$path" > "$tree/$path" || unknown "could not read $path at $checker"
    [[ $mode != 100755 ]] || chmod +x "$tree/$path"
  done < "$scratch/checkers"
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

candidate_index_is_plain() {
  [[ $(git rev-parse --verify HEAD) == "$head" ]] &&
    git ls-files -v | LC_ALL=C awk '!/^H / { exit 1 }' &&
    git ls-files -z | git check-attr -z --stdin --all | LC_ALL=C awk -v RS='\0' 'NR % 3 == 2 && $0 == "filter" { exit 1 }'
}

candidate_is_head() {
  local extra
  git -c core.fsmonitor=false -c core.checkStat=default -c core.trustctime=true diff --quiet "$head" -- &&
    extra=$(git ls-files --others --exclude=node_modules/ --exclude=/.jj/ --exclude=/.worktrees/) &&
    [[ -z $extra ]]
}

candidate_matches_head() {
  candidate_index_is_plain && candidate_is_head
}

holds_checker_files() {
  local tree=$1 entry path parent file quoted
  local -A modes=() blobs=() replayed=()
  local -a files=() expected=()
  added_checker_files=
  while IFS= read -r -d '' entry; do
    path=${entry#*$'\t'}
    entry=${entry%%$'\t'*}
    modes[$path]=${entry%% *}
    blobs[$path]=${entry##* }
  done < "$scratch/checker-entries"
  while IFS= read -r -d '' path; do
    replayed[$path]=1
    parent=$tree/${path%/*}
    while [[ $parent != "$tree" ]]; do
      [[ ! -L $parent ]] || return 1
      parent=${parent%/*}
    done
    file=$tree/$path
    case ${modes[$path]:-} in
      '') [[ ! -e $file && ! -L $file ]] || return 1; continue ;;
      100644) [[ -f $file && ! -L $file && ! -x $file ]] || return 1 ;;
      100755) [[ -f $file && ! -L $file && -x $file ]] || return 1 ;;
      *) return 1 ;;
    esac
    files+=("$file")
    expected+=("${blobs[$path]}")
  done < "$scratch/checkers"
  (cd "$tree" && find -L bazel ! -type d -print0 2> /dev/null) | checker_paths | LC_ALL=C sort -z > "$scratch/tree-checkers" || return 2
  while IFS= read -r -d '' path; do
    if [[ -z ${replayed[$path]:-} ]]; then
      printf -v quoted ' %q' "$path"
      added_checker_files+=$quoted
    fi
  done < "$scratch/tree-checkers"
  [[ -z $added_checker_files ]] || return 1
  ((${#files[@]} == 0)) || [[ $(git hash-object --no-filters -- "${files[@]}") == "$(printf '%s\n' "${expected[@]}")" ]]
}

candidate_is_head_tree() {
  local path
  local -A replayed=()
  {
    git -c core.fsmonitor=false -c core.checkStat=default -c core.trustctime=true \
      diff --no-renames --name-only -z "$head" -- &&
      git ls-files -z --others --exclude=node_modules/ --exclude=/.jj/ --exclude=/.worktrees/
  } > "$scratch/candidate-paths" || return 1
  while IFS= read -r -d '' path; do
    replayed[$path]=1
  done < "$scratch/checkers"
  while IFS= read -r -d '' path; do
    [[ -n ${replayed[$path]:-} ]] || return 1
  done < "$scratch/candidate-paths"
  holds_checker_files "$PWD"
}

candidate_matches_head_tree() {
  candidate_index_is_plain && candidate_is_head_tree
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
graph_rule=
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
  graph_compatible=false
  if [[ -f bazel/bazel_patterns.py ]] && cmp -s bazel/bazel_patterns.py "$scratch/base-graph-reader.py"; then
    graph_compatible=true
  fi
  for commit in "$checker" "$base" "$head"; do git ls-tree -rz --name-only "$commit" -- bazel/ || exit 1; done |
    checker_paths | LC_ALL=C sort -zu > "$scratch/checkers" || unknown 'could not enumerate checker paths'
  mapfile -d '' -t replayed_paths < "$scratch/checkers"
  git --literal-pathspecs ls-tree -tz "$checker" -- "${replayed_paths[@]}" > "$scratch/checker-entries" ||
    unknown "could not list the checker paths of $checker"
  if [[ $graph_compatible == true ]] && candidate_index_is_plain; then
    if candidate_is_head; then
      graph_rule=candidate_matches_head
    elif [[ ! -s $scratch/intermediates ]] && candidate_is_head_tree; then
      graph_rule=candidate_matches_head_tree
      replace_checkers "$head_tree"
    fi
  fi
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
  if [[ $graph_rule != candidate_matches_head_tree ]]; then
    replace_checkers "$head_tree"
  fi
  holds_checker_files "$head_tree" || case $? in
    2) unknown 'could not list the files under bazel/ in the candidate tree' ;;
    *) unknown "the query of the candidate tree changed its checker files${added_checker_files:+ (it added$added_checker_files)}" ;;
  esac
  if [[ $checker != "$base" ]]; then
    replace_checkers "$base_tree"
  fi
  base_blob=$(git rev-parse --verify "$checker:bazel/test-inventory.sh") ||
    unknown "the inventory of $checker has no committed script"
  git cat-file blob "$base_blob" > "$scratch/base-inventory" || unknown "could not read the inventory of $checker"
  grep -qxF "echo \"$COMPLETE\"" "$scratch/base-inventory" ||
    unknown "the inventory of $checker has no trusted completion marker"
  grep -qF 'LEGION_INVENTORY_FINDINGS' "$scratch/base-inventory" ||
    unknown "the inventory of $checker writes no finding records"
fi
readonly replay graph_rule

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

candidate_scratch=$(mktemp -d)
head_arguments=()
candidate_rule=candidate_matches_head
graph_case=
if [[ -n $graph_rule ]] && "$graph_rule"; then
  candidate_rule=$graph_rule
  if [[ $graph_rule == candidate_matches_head ]]; then
    graph_case="the checkout is $head"
  else
    graph_case="its checker files are $checker's"
  fi
fi
if [[ -n $graph_case ]]; then
  printf 'test inventory: the candidate run reuses the captured rule graphs (%s)\n' "$graph_case"
  mv -- "$graph_for_head" "$graph_for_base" "$candidate_scratch/"
  head_arguments=(--rules "$candidate_scratch/candidate.rules" --base-rules "$candidate_scratch/comparison.rules")
elif [[ -n $graph_rule ]]; then
  printf 'test inventory: the candidate run queries the rule graphs again (the checkout changed during the replay)\n'
elif [[ $replay == true && $graph_compatible == true ]]; then
  printf 'test inventory: the candidate run queries the rule graphs again (the checkout is not %s, with or without the checker files of %s)\n' "$head" "$checker"
elif [[ $replay == true ]]; then
  printf 'test inventory: the candidate run queries the rule graphs again (its bazel/bazel_patterns.py is not that of %s)\n' "$checker"
elif [[ -n $base_rules ]]; then
  head_arguments=(--base-rules "$base_rules")
fi
if [[ $candidate_tree != "$PWD" ]] && ! candidate_matches_head; then
  unknown 'the candidate changed before checking repeated moves'
fi
run_inventory "$candidate_tree" 'the candidate tree' head "$candidate_scratch" "${head_arguments[@]}"
if [[ ${head_arguments[0]:-} == --rules || $candidate_tree != "$PWD" ]] && ! "$candidate_rule"; then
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
