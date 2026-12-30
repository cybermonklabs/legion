#!/usr/bin/env bash

ci_comparison_verify_bazel() {
  local digest=${BAZELISK_VERIFY_SHA256:-} checksum
  if [[ $digest =~ ^[0-9a-f]{64}$ &&
        ${BAZELISK_HOME:-} == "$RUNNER_TEMP/bazelisk" &&
        ${BAZEL:-} == "$BAZELISK_HOME/downloads/sha256/$digest/bin/bazel" &&
        $BAZEL == "${LEGION_TARGET_BAZEL:-}" && -x $BAZEL ]] &&
     checksum=$(sha256sum -- "$BAZEL") && [[ ${checksum%% *} == "$digest" ]]; then
    return 0
  fi
  printf '::error::Cannot verify the installed Bazel executable for Main cache.\n' >&2
  return 1
}

ci_comparison_matches() {
  local origin trusted_origin range first
  [[ -z ${LEGION_SELECT_ALL:-} && -n ${LEGION_TARGET_BAZEL:-} &&
     ${BAZEL:-} == "$LEGION_TARGET_BAZEL" && -x $LEGION_TARGET_BAZEL &&
     $(git rev-parse --verify HEAD) == "$TESTED_SHA" ]] || return 1
  case "${GITHUB_EVENT_NAME:-}:${LEGION_BASE_KIND:-}" in
    pull_request:pull-request)
      [[ $(git rev-parse --verify "$TESTED_SHA^1") == "$LEGION_BASE_SHA" &&
         $(git -C "$GITHUB_WORKSPACE" rev-parse --verify HEAD) == "$LEGION_BASE_SHA" ]] || return 1
      ;;
    push:merged-range)
      [[ ${LEGION_MAIN_COMPARISON:-} == true && ${GITHUB_REF_PROTECTED:-} == true &&
         ${GITHUB_REF:-} == refs/heads/main && ${GITHUB_SHA:-} == "$TESTED_SHA" &&
         ${GITHUB_WORKFLOW_SHA:-} == "$TESTED_SHA" &&
         ${GITHUB_WORKFLOW_REF:-} == "$GITHUB_REPOSITORY/.github/workflows/main-cache.yaml@refs/heads/main" &&
         $(git rev-parse --verify refs/remotes/origin/main) == "$TESTED_SHA" &&
         $(git -C "$GITHUB_WORKSPACE" rev-parse --verify HEAD) == "$TESTED_SHA" &&
         $LEGION_BASE_SHA =~ ^[0-9a-f]{40}$ ]] || return 1
      range=$(git rev-list --first-parent --parents --reverse "$LEGION_BASE_SHA..$TESTED_SHA") || return 1
      read -r _ first _ <<< "$range"
      [[ $first == "$LEGION_BASE_SHA" ]] || return 1
      ;;
    *) return 1 ;;
  esac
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
  [[ -d $comparison_tree ]] || return 1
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
  # Bazel writes its client's environment into the event files it writes (the capture's events), so none
  # of these commands gets the job's Actions identity request.
  setsid env -u ACTIONS_ID_TOKEN_REQUEST_TOKEN -u ACTIONS_ID_TOKEN_REQUEST_URL "$@" &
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
    # Exit 75 belongs to a refused reuse, not a failed Bazel command.
    if code == 75:
        print("Bazel query exited 75", file=sys.stderr)
    raise SystemExit(1 if code in (7, 75) else (128 - code if code < 0 else code))

def checked_rules(stream):
    for line in stream:
        if not line.strip():
            continue
        record = json.loads(line)
        if record.get("type") == "RULE":
            rule = record["rule"]
            for field in ("ruleInput", "ruleOutput"):
                labels = rule.get(field, [])
                if not isinstance(labels, list) or any(not isinstance(label, str) for label in labels):
                    raise ValueError(f"{field} must be an array of labels")
        yield line

try:
    with rules.open() as stream:
        if not graph_type(checked_rules(stream)).tests():
            raise ValueError("the rule graph contains no runnable tests")
except (ValueError, AttributeError, KeyError, TypeError) as error:
    rules.unlink()
    print(f"Cannot reuse the captured rule graph: {error}; run cold inventory.", file=sys.stderr)
    raise SystemExit(75)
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

ci_comparison_force_stop() {
  python3 -I - "$1" "$2" "$3" <<'PY'
import os
import re
import select
import signal
import sys
from pathlib import Path

pid, stamp, output = sys.argv[1:]
if not re.fullmatch(r"[1-9][0-9]*", pid) or int(pid) <= 1 or (stamp and not stamp.isdecimal()):
    sys.exit("Cannot identify the comparison Bazel server")
try:
    # Open a handle to the process before checking its start time so PID reuse
    # between the check and the signal cannot redirect the signal.
    fd = os.pidfd_open(int(pid))
    stat = Path(f"/proc/{pid}/stat").read_text().rsplit(") ", 1)[1].split()
    if stat[0] == "Z" or (stamp and stat[19] != stamp):
        sys.exit(0)
    # The private output base identifies the server, including before Bazel writes the start time.
    arguments = Path(f"/proc/{pid}/cmdline").read_bytes().split(b"\0")
    poller = select.poll()
    poller.register(fd, select.POLLIN)
    # The argv can disappear after the stat read if the server exits on its own.
    if poller.poll(250):
        sys.exit(0)
    if os.fsencode(f"--output_base={output}") not in arguments:
        sys.exit("Cannot verify that the process owns the comparison Bazel output base")
    signal.pidfd_send_signal(fd, signal.SIGKILL)
except (ProcessLookupError, FileNotFoundError):
    sys.exit(0)
if not poller.poll(5000):
    sys.exit(f"Bazel server {pid} did not exit after SIGKILL")
print(f"::error::Bazel shutdown left the comparison server {pid} running; stopped it.", file=sys.stderr)
sys.exit(75)
PY
}

ci_comparison_close() {
  local pid= stamp= status=0 verify_status=0 reap_status=0 remove_status=0
  ci_comparison_stop_client
  ci_comparison_paths || return 0
  [[ -d $comparison_tree ]] || return 0
  if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
    ci_comparison_verify_bazel || verify_status=$?
  fi
  if [[ -d $comparison_output ]]; then
    if [[ -f $comparison_output/server/server.pid.txt ]]; then
      pid=$(<"$comparison_output/server/server.pid.txt") || return
      if [[ -f $comparison_output/server/server.starttime ]]; then
        stamp=$(<"$comparison_output/server/server.starttime") || return
      fi
    fi
    if (( verify_status == 0 )); then
      (cd "$comparison_tree" && timeout --kill-after=1s 6s "$LEGION_TARGET_BAZEL" "--output_base=$comparison_output" shutdown) || status=$?
      if (( status != 0 )); then
        printf '::error::Comparison Bazel shutdown exited %s.\n' "$status" >&2
      fi
    fi
    # Shutdown can return zero when the server is alive but unresponsive.
    if [[ -z $pid && -f $comparison_output/server/server.pid.txt ]]; then
      pid=$(<"$comparison_output/server/server.pid.txt") || return
    fi
    if [[ -n $pid ]]; then
      ci_comparison_force_stop "$pid" "$stamp" "$comparison_output" || reap_status=$?
      case $reap_status in
        0) ;;
        75) if (( status == 0 )); then status=1; fi ;;
        *) return "$(( status != 0 ? status : reap_status ))" ;;
      esac
    elif (( status != 0 )); then
      return "$status"
    fi
  fi
  git -C "$GITHUB_WORKSPACE" worktree remove --force "$comparison_tree" || remove_status=$?
  return "$(( verify_status != 0 ? verify_status : (status != 0 ? status : remove_status) ))"
}

ci_comparison_hash() {
  local arg status=0 close_status=0 validation=0 hashes=${@: -1}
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
  python3 -I - "$hashes" <<'PY' || validation=$?
import json
import re
import sys

try:
    with open(sys.argv[1], encoding="utf-8") as stream:
        document = json.load(stream)
except (FileNotFoundError, ValueError):
    sys.exit(75)
hashes = document.get("hashes") if isinstance(document, dict) else None
# Bazel-diff's generate-hashes writes [kind#]<digest>~<direct digest>.
target_hash = re.compile(r"(?:[^#]+#)?[0-9a-f]{64}~[0-9a-f]{64}")
if not isinstance(hashes, dict) or not hashes or any(
    not isinstance(value, str) or not target_hash.fullmatch(value) for value in hashes.values()
):
    sys.exit(75)
PY
  if (( validation == 0 )); then
    local reader_error
    reader_error=$(bazel-diff get-impacted-targets --startingHashes "$hashes" --finalHashes "$hashes" \
      --excludeExternalTargets=false --output /dev/null 2>&1) || validation=$?
    if [[ -n $reader_error ]]; then printf '%s\n' "$reader_error" >&2; fi
    if (( validation != 0 )); then
      if [[ $validation != 1 || $reader_error != '[Error] invalid hash JSON:'* ]]; then
        return "$validation"
      fi
      validation=75
    fi
  fi
  case $validation in
    0) ;;
    75)
      printf '::warning::Warm comparison wrote no usable base hashes; hash the base in batch mode.\n' >&2
      rm -f -- "$hashes"
      ;;
    *) return "$validation" ;;
  esac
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
