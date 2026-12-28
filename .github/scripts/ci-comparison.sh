#!/usr/bin/env bash

ci_comparison_matches() {
  local origin trusted_origin
  [[ ${GITHUB_EVENT_NAME:-} == pull_request && ${LEGION_BASE_KIND:-} == pull-request &&
     -z ${LEGION_SELECT_ALL:-} && -n ${LEGION_TARGET_BAZEL:-} &&
     ${BAZEL:-} == "$LEGION_TARGET_BAZEL" && -x $LEGION_TARGET_BAZEL ]] || return 1
  [[ $(git rev-parse --verify HEAD) == "$TESTED_SHA" &&
     $(git rev-parse --verify "$TESTED_SHA^1") == "$LEGION_BASE_SHA" &&
     $(git -C "$GITHUB_WORKSPACE" rev-parse --verify HEAD) == "$LEGION_BASE_SHA" ]] || return 1
  origin=$(git remote get-url origin) || return 1
  trusted_origin=$(git -C "$GITHUB_WORKSPACE" remote get-url origin) || return 1
  [[ ${origin%.git} == "https://github.com/$GITHUB_REPOSITORY" && ${trusted_origin%.git} == "${origin%.git}" ]]
}

ci_comparison_paths() {
  local dir=${LEGION_CI_COMPARISON:-}
  [[ $dir == "$RUNNER_TEMP"/ci-comparison.* && ${dir#"$RUNNER_TEMP/"} != */* && -d $dir && ! -L $dir ]] || return 1
  comparison_tree=$dir/base
  comparison_output=$dir/output
}

ci_comparison_clean() {
  local actual changes git_dir trusted_git_dir
  actual=$(git -C "$comparison_tree" rev-parse --verify HEAD) || return 1
  changes=$(git -C "$comparison_tree" status --porcelain=v1 --untracked-files=all --ignored=matching) || return 1
  git_dir=$(git -C "$comparison_tree" rev-parse --path-format=absolute --git-common-dir) || return 1
  trusted_git_dir=$(git -C "$GITHUB_WORKSPACE" rev-parse --path-format=absolute --git-common-dir) || return 1
  [[ $actual == "$LEGION_BASE_SHA" && $git_dir == "$trusted_git_dir" && -z $changes ]]
}

ci_comparison_stop_client() {
  [[ -n ${comparison_client:-} ]] || return 0
  kill -KILL -- "-$comparison_client" 2>/dev/null || true
  wait "$comparison_client" 2>/dev/null || true
  comparison_client=
}

ci_comparison_run() {
  local status=0
  setsid "$@" &
  comparison_client=$!
  wait "$comparison_client" || { status=$?; ci_comparison_stop_client; }
  comparison_client=
  return "$status"
}

ci_comparison_capture() {
  local capture='
import json
import os
import runpy
import subprocess
import sys
from pathlib import Path

reader, output, directory = sys.argv[1:]
tools = runpy.run_path(reader)
graph_type = tools["RuleGraph"]
events = Path(directory, "events")
query = Path(directory, "query")
query.write_text(graph_type.QUERY + "\n")
rules = Path(directory, "rules")
with rules.open("w") as stream:
    result = subprocess.run(
        [os.environ["BAZEL"], f"--output_base={output}", "query", "--output=streamed_jsonproto",
         *graph_type.FLAGS, f"--build_event_json_file={events}", f"--query_file={query}"],
        stdout=stream, stderr=subprocess.PIPE, text=True,
    )
if result.returncode:
    rules.unlink()
    print(result.stderr or f"Bazel query exited {result.returncode}", file=sys.stderr)
    if result.returncode == 7 and events.is_file():
        records = [json.loads(line) for line in events.read_text().splitlines()]
        finished = [event.get("finished", {}).get("exitCode", {}).get("code")
                    for event in records if "buildFinished" in event["id"]]
        external = any("aborted" in event and
                       event["id"].get("unconfiguredLabel", {}).get("label", "").startswith("//external:")
                       for event in records)
        if records and records[-1].get("lastMessage") is True and finished == [7] and not external:
            raise SystemExit(7)
    code = result.returncode
    raise SystemExit(1 if code == 7 else (128 - code if code < 0 else code))
with rules.open() as stream:
    if not graph_type(line for line in stream if line.strip()).tests():
        raise SystemExit("the rule graph contains no runnable tests")
'
  LEGION_CI_COMPARISON=$(mktemp -d "$RUNNER_TEMP/ci-comparison.XXXXXXXX") || return
  printf 'LEGION_CI_COMPARISON=%s\n' "$LEGION_CI_COMPARISON" >> "$GITHUB_ENV" || return
  ci_comparison_paths || return
  git -C "$GITHUB_WORKSPACE" worktree add --quiet --detach "$comparison_tree" "$LEGION_BASE_SHA" || return 1
  ci_comparison_clean || return 75
  ci_comparison_run bash -c 'cd -- "$1" && shift && exec "$@"' comparison "$comparison_tree" \
    python3 -I -c "$capture" "$GITHUB_WORKSPACE/bazel/bazel_patterns.py" "$comparison_output" "$LEGION_CI_COMPARISON" || return
  ci_comparison_clean || return 75
}

ci_comparison_close() {
  ci_comparison_stop_client
  ci_comparison_paths || return 0
  [[ -d $comparison_tree ]] || return 0
  if [[ -d $comparison_output ]]; then
    (cd "$comparison_tree" && timeout --kill-after=1s 6s "$LEGION_TARGET_BAZEL" "--output_base=$comparison_output" shutdown) || return
  fi
  git -C "$GITHUB_WORKSPACE" worktree remove --force "$comparison_tree"
}

ci_comparison_hash() {
  local arg status=0 close_status=0
  local -a args=()
  [[ ${1:-} == generate-hashes && ${2:-} == --workspacePath && ${3:-} == "$comparison_tree" ]] || exit 1
  for arg in "$@"; do
    case $arg in
      --bazelStartupOptions=--batch) ;;
      --bazelStartupOptions=--output_base=*) args+=("--bazelStartupOptions=--output_base=$comparison_output") ;;
      *) args+=("$arg") ;;
    esac
  done
  ci_comparison_run bazel-diff "${args[@]}" || status=$?
  ci_comparison_close || close_status=$?
  if (( status != 0 )); then exit "$status"; fi
  if (( close_status != 0 )); then exit "$close_status"; fi
  unset -f bazel-diff
}

ci_comparison_on_exit() {
  local status=$?
  trap - EXIT INT TERM
  if [[ ${keep_comparison:-false} != true || $status != 0 ]]; then
    ci_comparison_close || { if (( status == 0 )); then status=1; fi; }
  fi
  if [[ -n ${comparison_inventory_tree:-} ]]; then
    git worktree remove --force "$comparison_inventory_tree" || { if (( status == 0 )); then status=1; fi; }
  fi
  exit "$status"
}

ci_comparison_traps() {
  trap ci_comparison_on_exit EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
}
