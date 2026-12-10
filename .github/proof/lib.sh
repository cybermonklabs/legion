#!/usr/bin/env bash
# The helpers of the INFRA-8352 proof carrier, which platform.sh and isolation.sh source, with the
# observers' judgments, which observer-fixtures.sh also runs over synthetic and retained fixtures.
# Run as a script, it is the two stages of a network-denied command (netns-inner, netns-proof).
#
# Each case appends one JSON line to $RESULTS/results.jsonl: case, command, exit, expected, needle,
# matched, ok, seconds and log (relative to $RESULTS), and a detail object where one helps.
# A case whose expectation fails makes proof_finish fail, but every later case still runs.
# A command that times out or dies by a signal, and a Bazel run that was interrupted (exit 8) or
# ran out of memory (exit 33), is never terminal: it satisfies no expectation, a failing one
# included.
#
# macOS runners start these scripts with /bin/bash 3.2, so no associative array, mapfile or
# case conversion is used.

PROOF_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# The eight native checks of INFRA-8352. The CI catalog decides each one's configuration.
EIGHT_TARGETS=(
  //.github/scripts:quality_class_check
  //.github/scripts:shellcheck_check
  //.github/scripts:biome_tree_check
  //.github/scripts:gofmt_check
  //.github/scripts:dispatch_envoy_boundary
  //.github/scripts:actionlint
  //scripts:bun_test_semantic_line_breaks_guides
  //:check_tool_pins
)

# The four native checkers and the release c-pins requires of each.
CHECKERS="shellcheck actionlint conftest golangci_lint"
checker_version() {
  case $1 in
    shellcheck) echo 0.11.0 ;;
    actionlint) echo 1.7.12 ;;
    conftest) echo 0.71.1 ;;
    golangci_lint) echo 2.15.0 ;;
  esac
}

# The runner's and the cache transport's credential variables. Only their names are recorded.
CREDENTIAL_KEYS="ACTIONS_RUNTIME_TOKEN ACTIONS_RUNTIME_URL ACTIONS_CACHE_URL ACTIONS_RESULTS_URL ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL GITHUB_TOKEN GH_TOKEN AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN LEGION_CACHE_BUCKET LEGION_CACHE_REGION LEGION_CACHE_READER_ROLE"
# The keys whose presence in an action's environment the secret inspection reports.
CREDENTIAL_KEY_PATTERN='^(ACTIONS_(RUNTIME_TOKEN|RUNTIME_URL|CACHE_URL|RESULTS_URL|ID_TOKEN_REQUEST_TOKEN|ID_TOKEN_REQUEST_URL)|GITHUB_TOKEN|GH_TOKEN|AWS_[A-Z0-9_]+|LEGION_CACHE_[A-Z0-9_]+|BAZEL_REMOTE_[A-Z0-9_]+|LEGION_PROOF_CANARY)$'
# The client's own command-line and environment events, which hold what the client was given.
BEP_COMMAND_LINE_EVENTS='["started", "unstructuredCommandLine", "structuredCommandLine", "optionsParsed"]'

# The prefix run_case puts before a measured case's command (measure_under), else empty.
RUN_UNDER=()

# measure_under <file>: RUN_UNDER for one measured case, into <file>: GNU time -v, or where the
# host has no /usr/bin/time, python3 writing the same fields from the same wait4 resource usage.
# Either way the wall clock and the summed user and system CPU are of the whole command and every
# descendant it waited for, and the maximum resident set size is that of the largest single one
# of those processes (Linux ru_maxrss of RUSAGE_CHILDREN), never a sum.
MEASURE_PY='import resource, subprocess, sys, time
start = time.monotonic()
status = subprocess.call(sys.argv[2:])
wall = time.monotonic() - start
status = status if status >= 0 else 128 - status
usage = resource.getrusage(resource.RUSAGE_CHILDREN)
with open(sys.argv[1], "w") as out:
    out.write("\tMeasured by: python3 resource.getrusage(RUSAGE_CHILDREN)\n")
    out.write("\tUser time (seconds): %.2f\n" % usage.ru_utime)
    out.write("\tSystem time (seconds): %.2f\n" % usage.ru_stime)
    out.write("\tElapsed (wall clock) time (h:mm:ss or m:ss): %d:%05.2f\n" % (wall // 60, wall % 60))
    out.write("\tMaximum resident set size (kbytes): %d\n" % usage.ru_maxrss)
    out.write("\tExit status: %d\n" % status)
sys.exit(status)'
measure_under() {
  if [ -x /usr/bin/time ]; then
    RUN_UNDER=(/usr/bin/time -v -o "$1")
  else
    RUN_UNDER=(python3 -c "$MEASURE_PY" "$1")
  fi
}

# time_field <file> <name>: one field of a measure_under file.
time_field() { sed -n "s/^[[:space:]]*$2: //p" "$1" 2> /dev/null | head -n 1; }

proof_init() {
  PROOF_JOB=$1
  RESULTS=$RUNNER_TEMP/proof-results
  WORK=$RUNNER_TEMP/proof-work
  WS=$GITHUB_WORKSPACE
  # The bootstrap's repository caches. bun_install's install cache is fixed at
  # /tmp/legion-bazel/bun-cache (bazel/bun/repositories.bzl).
  RC=/tmp/legion-bazel/repository-cache
  RCC=/tmp/legion-bazel/repo-contents-cache
  DISK=$WORK/disk-cache
  RESULTS_FILE=$RESULTS/results.jsonl
  DENIED=0
  BAZEL_SERVER=0
  mkdir -p "$RESULTS/cases" "$WORK/roots" "$DISK" || exit 1
  touch "$RESULTS_FILE" || exit 1
  cd "$WS" || exit 1
  host_keys
}

# The host's names: its resolution.v1.json platform, its ci_tool rows key, and the suffix of its
# rows in .github/ci-tools.yaml (host_row shellcheck is shellcheck-darwin-aarch64 on Apple silicon).
host_keys() {
  case "$(uname -s)/$(uname -m)" in
    Linux/x86_64) HOST_PLATFORM=linux-amd64 HOST_MACHINE=amd64 HOST_SUFFIX= ;;
    Linux/aarch64 | Linux/arm64) HOST_PLATFORM=linux-arm64 HOST_MACHINE=arm64 HOST_SUFFIX=-aarch64 ;;
    Darwin/x86_64) HOST_PLATFORM=darwin-amd64 HOST_MACHINE=darwin-amd64 HOST_SUFFIX=-darwin ;;
    Darwin/arm64) HOST_PLATFORM=darwin-arm64 HOST_MACHINE=darwin-arm64 HOST_SUFFIX=-darwin-aarch64 ;;
    *) HOST_PLATFORM=unsupported HOST_MACHINE=unsupported HOST_SUFFIX=-unsupported ;;
  esac
}

host_row() { printf '%s%s\n' "$1" "$HOST_SUFFIX"; }

# deny_network and allow_network: whether run_case runs its command network-denied.
# bazel_server on|off: whether an online sequence keeps one Bazel server per output root.
deny_network() { DENIED=1; }
allow_network() { DENIED=0; }
bazel_server() { if [ "$1" = on ]; then BAZEL_SERVER=1; else BAZEL_SERVER=0; fi; }

safe_name() { printf '%s' "$1" | tr -c 'A-Za-z0-9._-' '_'; }

case_dir() {
  local dir
  dir=$RESULTS/cases/$(safe_name "$1")
  mkdir -p "$dir"
  printf '%s\n' "$dir"
}

first_match() {
  local path
  for path in "$@"; do
    if [ -e "$path" ]; then
      printf '%s\n' "$path"
      return 0
    fi
  done
  return 1
}

ere_escape() { printf '%s' "$1" | sed 's#[][\.*^$+?(){}|]#\\&#g'; }

sha256_of() {
  if command -v sha256sum > /dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print $1}'
}

# flip_hex <digest> <first|last>: the digest with that character changed.
flip_hex() {
  local digest=$1 char rest
  if [ "$2" = first ]; then
    char=${digest%"${digest#?}"}
    rest=${digest#?}
    if [ "$char" = 9 ]; then printf '8%s\n' "$rest"; else printf '9%s\n' "$rest"; fi
  else
    char=${digest#"${digest%?}"}
    rest=${digest%?}
    if [ "$char" = 9 ]; then printf '%s8\n' "$rest"; else printf '%s9\n' "$rest"; fi
  fi
}

# row_field <row> <field>: read the manifest with the runner's yq on Linux and macOS.
row_field() {
  ROW=$1 KEY=$2 yq -r '
    (.tools + .pins)[] | select(.name == strenv(ROW)) | .[strenv(KEY)] // ""
  ' .github/ci-tools.yaml
}

# replace_text_once <file> <old> <new>: the one line holding <old> with it replaced by <new>.
# delete_line_once <file> <line>: the one line equal to <line> removed.
replace_text_once() {
  local count
  count=$(OLD=$2 awk 'index($0, ENVIRON["OLD"]) { n++ } END { print n + 0 }' "$1")
  if [ "$count" -ne 1 ]; then
    echo "replace_text_once: $1 has $count lines holding the edited text" >&2
    return 1
  fi
  OLD=$2 NEW=$3 awk '{
    at = index($0, ENVIRON["OLD"])
    if (at) $0 = substr($0, 1, at - 1) ENVIRON["NEW"] substr($0, at + length(ENVIRON["OLD"]))
    print
  }' "$1" > "$1.proof-edit" && mv "$1.proof-edit" "$1"
}

delete_line_once() {
  local count
  count=$(OLD=$2 awk '$0 == ENVIRON["OLD"] { n++ } END { print n + 0 }' "$1")
  if [ "$count" -ne 1 ]; then
    echo "delete_line_once: $1 has $count lines equal to the deleted line" >&2
    return 1
  fi
  OLD=$2 awk '$0 != ENVIRON["OLD"]' "$1" > "$1.proof-edit" && mv "$1.proof-edit" "$1"
}

set_command() { CASE_COMMAND=$(printf '%s\n' "$@" | jq -R . | jq -cs .); }

# emit_case <case> <exit|null> <expected> <needle|-> <matched> <ok> <seconds> <log|-> [<detail>]
emit_case() {
  local log=$8 line
  case $log in
    -) log= ;;
    "$RESULTS"/*) log=${log#"$RESULTS"/} ;;
  esac
  line=$(jq -cn --arg case "$1" --argjson command "${CASE_COMMAND:-[]}" --arg exit "$2" \
    --arg expected "$3" --arg needle "$4" --argjson matched "$5" --argjson ok "$6" \
    --argjson seconds "$7" --arg log "$log" --argjson detail "${9:-null}" '
    {case: $case, command: $command, exit: (if $exit == "null" then null else ($exit | tonumber) end),
     expected: $expected, needle: (if $needle == "-" then null else $needle end),
     matched: $matched, ok: $ok, seconds: $seconds, log: (if $log == "" then null else $log end)}
    + (if $detail == null then {} else {detail: $detail} end)')
  printf '%s\n' "$line" >> "$RESULTS_FILE"
  if [ "$6" = true ]; then
    echo "proof case $1: ok"
  else
    echo "::error::proof case $1 failed: expected $3, exit $2, needle matched $5"
  fi
}

# needle_matches <log> <needle>: each " && "-separated extended regular expression matches a
# line of the log. "-" is no needle.
needle_matches() {
  local log=$1 rest=$2 part
  [ "$rest" = - ] && return 0
  [ -f "$log" ] || return 1
  while [ -n "$rest" ]; do
    case $rest in
      *' && '*)
        part=${rest%%' && '*}
        rest=${rest#*' && '}
        ;;
      *)
        part=$rest
        rest=
        ;;
    esac
    grep -E -q -e "$part" "$log" || return 1
  done
  return 0
}

# proof_watchdog <pid> <limit-seconds> <flag>: TERM, then KILL 20 seconds later, a command that
# outlives its limit, leaving the flag. It checks once a second and ends with the command, so
# it leaves no sleeping child behind.
proof_watchdog() {
  local waited=0
  while kill -0 "$1" 2> /dev/null; do
    if [ "$waited" -ge "$2" ]; then
      : > "$3"
      kill -TERM "$1" 2> /dev/null
      waited=0
      while kill -0 "$1" 2> /dev/null && [ "$waited" -lt 20 ]; do
        sleep 1
        waited=$((waited + 1))
      done
      kill -KILL "$1" 2> /dev/null
      return 0
    fi
    sleep 1
    waited=$((waited + 1))
  done
}

# run_cmd <log> <limit-seconds> <command...>: RUN_EXIT, RUN_SECONDS and RUN_TERMINAL.
run_cmd() {
  local log=$1 limit=$2 started pid dog
  shift 2
  mkdir -p "$(dirname "$log")"
  rm -f "$log.timed-out"
  started=$(date +%s)
  "$@" > "$log" 2>&1 < /dev/null &
  pid=$!
  proof_watchdog "$pid" "$limit" "$log.timed-out" > /dev/null 2>&1 < /dev/null &
  dog=$!
  wait "$pid"
  RUN_EXIT=$?
  wait "$dog" 2> /dev/null
  RUN_SECONDS=$(($(date +%s) - started))
  RUN_TERMINAL=true
  if [ -e "$log.timed-out" ] || [ "$RUN_EXIT" -ge 128 ] || [ "$RUN_EXIT" -eq 8 ] || [ "$RUN_EXIT" -eq 33 ]; then
    RUN_TERMINAL=false
  fi
}

# judge <expected: pass|fail|exit:N> <needle> <log>: MATCHED and OK of the last run_cmd.
judge() {
  MATCHED=false
  OK=false
  if needle_matches "$3" "$2"; then MATCHED=true; fi
  if [ "$RUN_TERMINAL" != true ] || [ "$MATCHED" != true ]; then return 0; fi
  case $1 in
    pass) if [ "$RUN_EXIT" -eq 0 ]; then OK=true; fi ;;
    fail) if [ "$RUN_EXIT" -ne 0 ]; then OK=true; fi ;;
    exit:*) if [ "$RUN_EXIT" -eq "${1#exit:}" ]; then OK=true; fi ;;
  esac
  return 0
}

# run_case <case> <expected> <needle|-> <limit-seconds> <command...>
# After deny_network the command runs in a new user and network namespace that has only loopback
# (netns-inner, netns-proof below); the denial proof of that same namespace is a case of its own,
# written before the command's. RUN_UNDER, empty except while measure_under holds it for one
# measured case, is a prefix of the command.
run_case() {
  local name=$1 expected=$2 needle=$3 limit=$4 dir log proof=
  shift 4
  dir=$(case_dir "$name")
  log=$dir/command.log
  if [ "${#RUN_UNDER[@]}" -gt 0 ]; then set -- "${RUN_UNDER[@]}" "$@"; fi
  if [ "$DENIED" = 1 ]; then
    proof=$dir/denial.log
    rm -f "$proof"
    set -- unshare --user --map-root-user --net -- bash "$PROOF_DIR/lib.sh" netns-inner "$proof" -- "$@"
  fi
  set_command "$@"
  run_cmd "$log" "$limit" "$@"
  if [ -n "$proof" ]; then judge_denial "$name:denial" "$proof"; fi
  set_command "$@"
  judge "$expected" "$needle" "$log"
  emit_case "$name" "$RUN_EXIT" "$expected" "$needle" "$MATCHED" "$OK" "$RUN_SECONDS" "$log" "{\"terminal\":$RUN_TERMINAL}"
  [ "$OK" = true ]
}

judge_denial() {
  local refused=0 reached=0 uid='' ok=false
  if [ -f "$2" ]; then
    refused=$(grep -c -E '^curl .* exit [1-9][0-9]*$' "$2")
    reached=$(grep -c -E '^curl .* exit 0$' "$2")
    uid=$(sed -n 's/^uid=\([0-9]*\) .*/\1/p' "$2")
  fi
  if [ "$refused" -ge 2 ] && [ "$reached" -eq 0 ] && [ "$uid" = "$PROOF_UID" ]; then ok=true; fi
  set_command curl -sS -o /dev/null --max-time 10 https://github.com/ https://1.1.1.1/
  emit_case "$1" null "every curl fails, and the command runs as uid $PROOF_UID" - "$ok" "$ok" 0 "$2" \
    "{\"refused\":$refused,\"reached\":$reached}"
}

# emit_check <case> <ok> <expected> <detail|null> <command...>: a judgement of recorded files.
emit_check() {
  local name=$1 ok=$2 expected=$3 detail=$4
  shift 4
  set_command "$@"
  emit_case "$name" null "$expected" - "$ok" "$ok" 0 - "$detail"
}

# log_case <case> <needle> <file>: the needle holds in a file an earlier case kept.
log_case() {
  local ok=false
  if needle_matches "$3" "$2"; then ok=true; fi
  set_command grep -E "$2" "$3"
  emit_case "$1" null "each part of the needle in the file" "$2" "$ok" "$ok" 0 "$3"
}

# Bazel. A network-denied run is always a fresh --batch process, so no server outlives the
# denial. bazel_server on keeps one server per output root for an online sequence.
# --nohome_rc: setup-bazel's ~/.bazelrc names a compact execution log under --config=ci, and
# Bazel 8.9.0 refuses an invocation that names two execution log formats ("Must specify at most
# one of --execution_log_binary_file, --execution_log_json_file and
# --execution_log_compact_file"); bazel_case names each cache and log that rc file would.
# set_startup <root>: STARTUP, the startup flags of a Bazel command in that output root.
set_startup() {
  if [ "$DENIED" = 1 ] || [ "$BAZEL_SERVER" != 1 ]; then
    STARTUP=(--batch --nohome_rc "--output_user_root=$1")
  else
    STARTUP=(--nohome_rc "--output_user_root=$1")
  fi
}

bazel_shutdown() {
  if [ "$BAZEL_SERVER" = 1 ]; then
    set_startup "$1"
    bazel "${STARTUP[@]}" shutdown > /dev/null 2>&1
  fi
}

output_base() {
  set_startup "$1"
  bazel "${STARTUP[@]}" info output_base 2> /dev/null | tail -n 1
}

# bazel_case <case> <expected> <needle|-> <limit> <root> <disk-cache|""> <command> [argument...]
bazel_case() {
  local name=$1 expected=$2 needle=$3 limit=$4 root=$5 disk=$6 command=$7 dir
  shift 7
  dir=$(case_dir "$name")
  set_startup "$root"
  run_case "$name" "$expected" "$needle" "$limit" bazel "${STARTUP[@]}" "$command" --config=ci \
    "--repository_cache=$RC" "--repo_contents_cache=$RCC" "--disk_cache=$disk" \
    "--build_event_json_file=$dir/bep.json" --nobuild_event_json_file_path_conversion \
    "--execution_log_json_file=$dir/exec.json" "$@"
  bep_fetches "$dir"
}

catalog_flags() {
  jq -r --arg n "$1" '.configurations[] | select(.name == $n) | .flags[]' .github/ci/configurations.json
}

catalog_has() {
  jq -e --arg n "$1" --arg l "$2" \
    'any(.configurations[] | select(.name == $n) | .pattern_sets[].patterns[]; . == $l)' \
    .github/ci/configurations.json > /dev/null
}

catalog_case() {
  local label lint base ok=true mapping='[]'
  for label in "${EIGHT_TARGETS[@]}"; do
    lint=false
    base=false
    if catalog_has lint "$label"; then lint=true; fi
    if catalog_has lint-base "$label"; then base=true; fi
    [ "$lint" != "$base" ] || ok=false
    mapping=$(printf '%s' "$mapping" | jq -c --arg l "$label" --argjson a "$lint" --argjson b "$base" \
      '. + [{label: $l, lint: $a, "lint-base": $b}]')
  done
  emit_check catalog-pairs "$ok" "each of the eight targets in exactly one of the lint and lint-base configurations" \
    "$mapping" jq '.configurations[] | select(.name == "lint" or .name == "lint-base")' .github/ci/configurations.json
}

# check_case <case> <expected> <needle|-> <root> <configuration> <facts> <disk-cache|""> [flag...] -- <label...>
# CI's test command for those labels: the configuration's catalog flags, its bare
# --repo_env=LEGION_LINT_INPUTS_DIR given the facts directory, and CI_BASE_SHA in the environment.
check_case() {
  local name=$1 expected=$2 needle=$3 root=$4 config=$5 facts=$6 disk=$7 flag
  local -a flags
  shift 7
  flags=()
  while IFS= read -r flag; do
    if [ "$flag" = --repo_env=LEGION_LINT_INPUTS_DIR ]; then flag=--repo_env=LEGION_LINT_INPUTS_DIR=$facts; fi
    flags+=("$flag")
  done < <(catalog_flags "$config")
  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
    flags+=("$1")
    shift
  done
  if [ "$#" -gt 0 ]; then shift; fi
  bazel_case "$name" "$expected" "$needle" 2700 "$root" "$disk" test "${flags[@]}" \
    --keep_going --nozip_undeclared_test_outputs --test_output=all "$@"
}

# action_expectations <case> <root> <configuration> <facts> <label...>: before the test command
# it guards, ask Bazel's analysis of H's rules which checker spawns each label registers
# (mnemonic, owner and outputs) into <case>/expected-actions.json. Only command-bearing actions
# count; the receipt test (TestRunner) and Bazel's in-process file and runfiles actions do not.
# The raw action graph and H's rule sources stay beside it.
action_expectations() {
  local name=$1 root=$2 config=$3 facts=$4 dir flag label query='' ok=false
  local -a flags
  shift 4
  dir=$(case_dir "$name")
  flags=()
  while IFS= read -r flag; do
    if [ "$flag" = --repo_env=LEGION_LINT_INPUTS_DIR ]; then flag=--repo_env=LEGION_LINT_INPUTS_DIR=$facts; fi
    flags+=("$flag")
  done < <(catalog_flags "$config")
  for label in "$@"; do query="$query $label"; done
  set_startup "$root"
  run_case "$name-expectations" pass - 1200 bash -c \
    'out=$1; shift; exec "$@" > "$out"' proof-aquery "$dir/aquery.json" \
    bazel "${STARTUP[@]}" aquery --config=ci "--repository_cache=$RC" "--repo_contents_cache=$RCC" \
    --disk_cache= --remote_cache= --noremote_accept_cached "--build_event_json_file=$dir/aquery.bep.json" \
    --nobuild_event_json_file_path_conversion "${flags[@]}" \
    --output=jsonproto --include_commandline --include_artifacts "set($query)"
  if [ -s "$dir/aquery.json" ] && jq -e '
    . as $g
    | INDEX($g.pathFragments[]; .id | tostring) as $paths
    | INDEX($g.artifacts[]; .id | tostring) as $artifacts
    | INDEX($g.targets[]; .id | tostring) as $targets
    | def frag_path($id):
        $paths[$id | tostring] as $p
        | if $p == null then error("missing path fragment")
          elif ($p.parentId // "0" | tostring) == "0" then $p.label
          else frag_path($p.parentId) + "/" + $p.label end;
      [.actions[] | select((.arguments // [] | length) > 0)
       | select(.mnemonic | IN("TestRunner", "FileWrite", "TemplateExpand", "Symlink", "ExecutableSymlink",
           "SymlinkTree", "SourceSymlinkManifest", "RepoMappingManifest") | not)
       | {label: $targets[.targetId | tostring].label, mnemonic,
          outputs: [.outputIds[] | frag_path($artifacts[. | tostring].pathFragmentId)]}]
    | select(length > 0 and all(.[]; .label != null and (.outputs | length) > 0))
  ' "$dir/aquery.json" > "$dir/expected-actions.json" 2> "$dir/expectations-error.log"; then
    ok=true
    for label in "$@"; do
      jq -e --arg l "$label" 'any(.[]; .label == $l)' "$dir/expected-actions.json" > /dev/null || ok=false
    done
  fi
  mkdir -p "$dir/rule-sources"
  cp bazel/quality/defs.bzl "$dir/rule-sources/quality.bzl"
  cp bazel/go/defs.bzl "$dir/rule-sources/go.bzl"
  emit_check "$name-expected-actions" "$ok" "H's pre-execution mnemonic, output and owner expectations for every requested label" \
    "$(jq -cn --arg graph "$dir/aquery.json" '{graph: $graph, source: "configured H rules via aquery"}')" \
    bazel aquery --output=jsonproto "set($query)"
}

# One label's complete native evidence. A receipt printing a previous checker log is
# not a checker execution. Missing, cut, failed and cached-only logs all return ok=false.
native_label_evidence() {
  local dir=$1 label=$2 exec_valid=false events_valid=false log_present=false invocation_ok=false status counts
  local expectations_ok=false
  if [ -s "$dir/exec.json" ] && jq -es 'length > 0 and all(.[]; type == "object" and has("mnemonic"))' \
    "$dir/exec.json" > /dev/null 2>&1; then exec_valid=true; fi
  if [ -s "$dir/bep.json" ] && jq -es '
    any(.[]; .finished.overallSuccess? == true and .finished.exitCode.name? == "SUCCESS")
    and any(.[]; .lastMessage? == true)' "$dir/bep.json" > /dev/null 2>&1; then events_valid=true; fi
  if [ -s "$dir/testlogs/$(safe_name "$label")/test.log" ]; then log_present=true; fi
  if jq -es --arg n "$(basename "$dir")" 'any(.[]; .case == $n and .ok == true and .exit == 0 and .detail.terminal == true)' \
    "$RESULTS_FILE" > /dev/null 2>&1; then invocation_ok=true; fi
  if jq -es --arg n "$(basename "$dir")" '
    any(.[]; .case == ($n + "-expectations") and .ok == true and .exit == 0 and .detail.terminal == true)
    and any(.[]; .case == ($n + "-expected-actions") and .ok == true)
  ' "$RESULTS_FILE" > /dev/null 2>&1; then expectations_ok=true; fi
  status=$(bep_status "$dir/bep.json" "$label" 2> /dev/null)
  counts=$(bep_attempts "$dir/bep.json" "$label" 2> /dev/null)
  if [ -z "$counts" ]; then counts='{}'; fi
  if [ "$exec_valid" != true ] || ! jq -e 'type == "array"' "$dir/expected-actions.json" > /dev/null 2>&1; then
    jq -cn --arg l "$label" --argjson exec "$exec_valid" \
      '{label: $l, ok: false, execution_log_valid: $exec, reason: "missing/invalid execution log or rule expectations"}'
    return
  fi
  jq -cs --arg l "$label" --arg status "$status" --argjson counts "$counts" \
    --argjson events "$events_valid" --argjson log "$log_present" --argjson invocation "$invocation_ok" \
    --argjson expectations "$expectations_ok" \
    --slurpfile expected "$dir/expected-actions.json" '
    def executed:
      .cacheHit == false and (.runner | type == "string" and length > 0)
      and (.runner | test("cache"; "i") | not) and .exitCode == 0 and (.status // "") == "";
    . as $spawns
    | [$expected[0][] | select(.label == $l) | . as $a
       | [$spawns[] | select(.targetLabel == $l and .mnemonic == $a.mnemonic)
          | select(($a.outputs - (.listedOutputs // []) | length) == 0)] as $seen
       | {mnemonic: $a.mnemonic, outputs: $a.outputs, spawns: ($seen | length),
          executed: (($seen | length) > 0 and all($seen[]; executed))}] as $actions
    | [$spawns[] | select(.targetLabel == $l and .mnemonic == "TestRunner")
       | select(any(.listedOutputs[]?; endswith("/test.exited_prematurely")))] as $receipts
    | {label: $l, actions: $actions, receipt_spawns: ($receipts | length),
       invocation_success: $invocation, terminal_events: $events, test_log: $log, rule_expectations_complete: $expectations,
       test_status: $status, test_attempts: $counts,
       ok: ($expectations and $invocation and $events and $log and $status == "PASSED"
         and ($counts.attempts // 0) > 0 and $counts.cached == 0
         and ($actions | length) > 0 and all($actions[]; .executed)
         and ($receipts | length) > 0 and all($receipts[]; executed))}
  ' "$dir/exec.json"
}

native_target_cases() {
  local prefix=$1 dir=$2 label evidence ok
  shift 2
  for label in "$@"; do
    evidence=$(native_label_evidence "$dir" "$label")
    if [ -z "$evidence" ]; then evidence='{"ok":false,"reason":"native evidence could not be parsed"}'; fi
    printf '%s\n' "$evidence" > "$dir/native-$(safe_name "$label").json"
    ok=$(printf '%s' "$evidence" | jq -r '.ok == true')
    emit_check "$prefix-native:$label" "$ok" "successful uncached checker build actions and receipt test, with complete native logs" \
      "$evidence" jq -s "match H rule expectations for $label" "$dir/exec.json"
  done
}

# run_eight <prefix> <PASSED|EXECUTED|SAME:<prefix>> <root> <facts> <disk-cache|""> [flag...]
# Derive action expectations before each test invocation. EXECUTED and SAME also
# require uncached checker build spawns, not only uncached receipt tests.
run_eight() {
  local prefix=$1 expect=$2 root=$3 facts=$4 disk=$5 config label
  local -a labels
  shift 5
  for config in lint lint-base; do
    labels=()
    for label in "${EIGHT_TARGETS[@]}"; do
      if catalog_has "$config" "$label"; then labels+=("$label"); fi
    done
    [ "${#labels[@]}" -gt 0 ] || continue
    action_expectations "$prefix-$config" "$root" "$config" "$facts" "${labels[@]}"
    check_case "$prefix-$config" pass - "$root" "$config" "$facts" "$disk" "$@" -- "${labels[@]}"
    target_cases "$prefix" "$(case_dir "$prefix-$config")" "$expect" "${labels[@]}"
    if [ "$expect" != PASSED ]; then
      native_target_cases "$prefix" "$(case_dir "$prefix-$config")" "${labels[@]}"
    fi
  done
}

bep_status() {
  if [ ! -s "$1" ]; then
    echo NO_BEP
    return
  fi
  jq -rs --arg l "$2" '
    ([.[] | select(.id.testSummary.label? == $l) | .testSummary.overallStatus // "NO_STATUS"] | first)
    // ([.[] | select(.id.targetCompleted.label? == $l)
         | if .aborted then "ABORTED_" + (.aborted.reason // "UNKNOWN")
           elif (.completed.success // false) then "BUILT_NOT_TESTED" else "FAILED_TO_BUILD" end] | first)
    // ([.[] | select(.id.targetConfigured.label? == $l) | select(.aborted)
         | "ABORTED_" + (.aborted.reason // "UNKNOWN")] | first)
    // "NO_EVENT"' "$1"
}

bep_attempts() {
  if [ ! -s "$1" ]; then
    echo '{"attempts":0,"cached":0,"strategies":[]}'
    return
  fi
  jq -cs --arg l "$2" '[.[] | select(.id.testResult.label? == $l) | .testResult]
    | {attempts: length,
       cached: (map(select((.cachedLocally // false) or (.executionInfo.cachedRemotely // false))) | length),
       strategies: (map(.executionInfo.strategy // "") | unique)}' "$1"
}

# bep_fetches <invocation-dir>: each URL Bazel's downloader fetched, and whether it succeeded.
bep_fetches() {
  [ -s "$1/bep.json" ] || return 0
  jq -r 'select(.id.fetch) | [.id.fetch.url, (.fetch.success // false | tostring)] | @tsv' "$1/bep.json" \
    > "$1/fetches.tsv" 2> /dev/null
}

# bep_stream_facts <bep.json>: whether the stream is there and parses, whether it is complete
# (Bazel writes the lastMessage event last), whether the build succeeded (the overallSuccess and
# SUCCESS pair every other reading requires) and its exit code name. A missing, empty, cut or
# unparseable stream is never complete.
bep_stream_facts() {
  local facts present=false
  if [ -s "$1" ] && facts=$(jq -cs '{present: true, parses: true,
      stream_complete: any(.[]; .lastMessage? == true),
      succeeded: any(.[]; .finished.overallSuccess? == true and .finished.exitCode.name? == "SUCCESS"),
      exit_code: ([.[] | .finished.exitCode.name? // empty] | first)}' "$1" 2> /dev/null); then
    printf '%s\n' "$facts"
    return
  fi
  if [ -s "$1" ]; then present=true; fi
  jq -cn --argjson present "$present" \
    '{present: $present, parses: false, stream_complete: false, succeeded: false, exit_code: null}'
}

# fetch_judgment <bep.json> <dir>: FETCH_OK and FETCH_DETAIL of one stream: no successful
# downloader event reached a network address. In Bazel 8.9.0 (bazelbuild/bazel 8.9.0:
# downloader/DownloadManager.java, downloader/HttpDownloader.java, cache/DownloadCacheHitEvent.java,
# buildeventstream/FetchEvent.java) only HttpDownloader posts the BEP fetch event, once per URL it
# tries, file: URLs included; a repository cache hit returns before it and posts
# DownloadCacheHitEvent, which is not a build event. So success=true means bytes came from that
# URL: a local file: copy is accounted for, any other success is an upstream fetch during the
# outage. Registry files read through downloadAndReadOneUrl post no fetch event; under the outage
# a missed one fails the build. Every complete stream of the pinned Bazel keeps its judgment in
# <dir>/unaccounted-successes.json, a failed build's included, and <dir>/stream.json says what the
# stream is; only a successful build with no unaccounted success passes. A missing or cut stream,
# or another Bazel version, is never judged and never passes.
fetch_judgment() {
  local file=$1 dir=$2 version facts judged=false unaccounted=null events=null successes=null
  FETCH_OK=false
  version=$(tr -d '[:space:]' < .bazelversion 2> /dev/null)
  facts=$(bep_stream_facts "$file")
  printf '%s\n' "$facts" > "$dir/stream.json"
  rm -f "$dir/unaccounted-successes.json"
  if [ "$version" = 8.9.0 ] && printf '%s' "$facts" | jq -e '.stream_complete' > /dev/null && jq -s '
    [.[] | select(.id.fetch) | {url: .id.fetch.url, downloader: (.id.fetch.downloader // "UNKNOWN"),
      success: (.fetch.success // false)}
     | select(.success and ((.url | type) != "string" or (.url | test("^file:/([^/]|//)") | not)))]
  ' "$file" > "$dir/unaccounted-successes.json"; then
    judged=true
    unaccounted=$(jq length "$dir/unaccounted-successes.json")
    events=$(jq -s '[.[] | select(.id.fetch)] | length' "$file")
    successes=$(jq -s '[.[] | select(.id.fetch) | select(.fetch.success // false)] | length' "$file")
    if [ "$unaccounted" = 0 ] && printf '%s' "$facts" | jq -e '.succeeded' > /dev/null; then FETCH_OK=true; fi
  else
    rm -f "$dir/unaccounted-successes.json"
  fi
  FETCH_DETAIL=$(jq -cn --arg v "$version" --argjson stream "$facts" --argjson judged "$judged" \
    --argjson unaccounted "$unaccounted" --argjson events "$events" --argjson successes "$successes" '{
      scope: "Bazel 8.9.0 FetchEvent; repository-cache hits emit no such event; file: copies are local",
      bazel_version: $v, stream: $stream, judged: $judged, fetch_events: $events,
      successful_fetch_events: $successes, unaccounted_successes: $unaccounted}')
}

# outage_fetch_case <case> <bep.json>: fetch_judgment of an outage invocation's stream.
outage_fetch_case() {
  local name=$1 file=$2
  fetch_judgment "$file" "$(case_dir "$name")"
  emit_check "$name" "$FETCH_OK" "complete pinned-Bazel fetch evidence of a successful build with no successful non-file downloader event" \
    "$FETCH_DETAIL" jq -s "judge successful fetch events" "$file"
}

# fetch_judgment_controls <prefix>: before the real judgments, fetch_judgment of four synthetic
# streams in the schema of the real Bazel 8.9.0 ones: a successful https fetch in a successful
# build is refused; a successful file: copy in a successful build is accounted for and passes; a
# complete failed build keeps its judgment, its https success counted, and is refused; and a
# successful build's stream without lastMessage is never judged and never passes.
fetch_judgment_controls() {
  local prefix=$1 dir started https copy success failure last
  dir=$(case_dir "$prefix-fetch-controls")
  started='{"id":{"started":{"uuid":"legion-proof-fetch-control"}},"started":{"command":"test"}}'
  https='{"id":{"fetch":{"url":"https://github.com/legion-proof/control/releases/download/v0/asset.tar.gz","downloader":"HTTP"}},"fetch":{"success":true}}'
  copy='{"id":{"fetch":{"url":"file:///tmp/legion-bazel/legion-proof-control/asset.tar.gz","downloader":"HTTP"}},"fetch":{"success":true}}'
  success='{"id":{"buildFinished":{}},"finished":{"overallSuccess":true,"exitCode":{"name":"SUCCESS"}}}'
  failure='{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}'
  last='{"id":{"buildMetrics":{}},"lastMessage":true}'
  printf '%s\n' "$started" "$https" "$success" "$last" > "$dir/https-success.json"
  printf '%s\n' "$started" "$copy" "$success" "$last" > "$dir/file-copy.json"
  printf '%s\n' "$started" "$https" "$failure" "$last" > "$dir/failed-build.json"
  printf '%s\n' "$started" "$success" > "$dir/no-last-message.json"
  fetch_control "$prefix-fetch-control:https-success" "$dir/https-success.json" false true 1
  fetch_control "$prefix-fetch-control:file-copy" "$dir/file-copy.json" true true 0
  fetch_control "$prefix-fetch-control:failed-build" "$dir/failed-build.json" false true 1
  fetch_control "$prefix-fetch-control:no-last-message" "$dir/no-last-message.json" false false null
}

# fetch_control <case> <stream> <passes> <judged> <unaccounted|null>: fetch_judgment's verdict on
# a synthetic stream is the one named, and its judgment file is kept exactly when it judged.
fetch_control() {
  local name=$1 file=$2 dir kept=false ok=false
  dir=$(case_dir "$name")
  fetch_judgment "$file" "$dir"
  if [ -s "$dir/unaccounted-successes.json" ]; then kept=true; fi
  if [ "$FETCH_OK" = "$3" ] && [ "$kept" = "$4" ] && printf '%s' "$FETCH_DETAIL" |
    jq -e --argjson judged "$4" --argjson unaccounted "$5" \
      '.judged == $judged and .unaccounted_successes == $unaccounted' > /dev/null; then ok=true; fi
  emit_check "$name" "$ok" "fetch_judgment of $(basename "$file"): passes $3, judged $4, unaccounted successes $5" \
    "$FETCH_DETAIL" jq -s "judge successful fetch events" "$file"
}

outage_cache_state() {
  local phase=$1 root=$2 dir path fresh=false
  dir=$(case_dir "outage-cache-$phase")
  : > "$dir/paths.txt"
  for path in "$RC" "$RCC" /tmp/legion-bazel/bun-cache; do
    printf '%s\n' "$path" >> "$dir/paths.txt"
    if [ -d "$path" ]; then
      if [ "$(uname -s)" = Linux ]; then
        find "$path" -type f -printf '%p %s %T@\n' > "$dir/$(safe_name "$path").files"
      else
        find "$path" -type f -exec stat -f '%N %z %m' {} + > "$dir/$(safe_name "$path").files"
      fi
    else
      printf 'ABSENT %s\n' "$path" >> "$dir/paths.txt"
    fi
  done
  if [ ! -e "$root" ]; then fresh=true; fi
  printf 'output_user_root=%s absent=%s\npolicy=--disk_cache= --remote_cache= --noremote_accept_cached --nocache_test_results\n' \
    "$root" "$fresh" > "$dir/action-cache-policy.txt"
}

copy_test_logs() {
  local dest uri path
  dest=$1/testlogs/$(safe_name "$2")
  jq -r --arg l "$2" 'select(.id.testResult.label? == $l) | .testResult.testActionOutput[]?
    | select(.name == "test.log" or .name == "test.xml") | .uri' "$1/bep.json" 2> /dev/null |
    while IFS= read -r uri; do
      path=${uri#file://}
      [ -f "$path" ] || continue
      mkdir -p "$dest"
      cp "$path" "$dest/"
    done
}

target_cases() {
  local prefix=$1 dir=$2 expect=$3 label status counts want wanted ok cached
  shift 3
  for label in "$@"; do
    status=$(bep_status "$dir/bep.json" "$label")
    counts=$(bep_attempts "$dir/bep.json" "$label")
    case $expect in
      SAME:*)
        want=$(awk -F '\t' -v l="$label" '$1 == l { print $2 }' "$WORK/status-${expect#SAME:}.tsv" 2> /dev/null)
        wanted="$want, the status of the ${expect#SAME:} run"
        ;;
      EXECUTED)
        want=PASSED
        wanted="PASSED, with no cached attempt"
        ;;
      *)
        want=PASSED
        wanted=PASSED
        ;;
    esac
    ok=false
    if [ -n "$want" ] && [ "$status" = "$want" ]; then ok=true; fi
    cached=$(printf '%s' "$counts" | jq -r .cached)
    if [ "$expect" != PASSED ] && [ "$cached" != 0 ]; then ok=false; fi
    printf '%s\t%s\n' "$label" "$status" >> "$WORK/status-$prefix.tsv"
    copy_test_logs "$dir" "$label"
    set_command jq -s "terminal status of $label" "$dir/bep.json"
    emit_case "$prefix:$label" null "$wanted" - "$ok" "$ok" 0 "$dir/bep.json" \
      "$(printf '%s' "$counts" | jq -c --arg s "$status" '{status: $s} + .')"
  done
}

# collect_case <case> <root> <out> [<event>]: the facts of H against B, as ci-lint-inputs.sh
# collects them for a local event, or for the event named (schedule: the full scope).
collect_case() {
  bazel_case "$1" pass - 1800 "$2" "$DISK" run //tools/bazelci/cmd/lint-inputs -- collect \
    --head "$HEAD_SHA" --base "$BASE_SHA" --event "${4:-local}" \
    --mode-helper "$WS/.github/scripts/dispatch-modules-mode.sh" --out "$3"
}

# producer_path <root>: the lint-inputs entry that root's Bazel built, with its runfiles beside it.
producer_path() {
  local execroot relative
  set_startup "$1"
  execroot=$(bazel "${STARTUP[@]}" info execution_root 2> /dev/null | tail -n 1)
  relative=$(bazel "${STARTUP[@]}" cquery --config=ci "--repository_cache=$RC" "--repo_contents_cache=$RCC" \
    --output=files //tools/bazelci/cmd/lint-inputs 2> /dev/null | tail -n 1)
  if [ -n "$execroot" ] && [ -n "$relative" ] && [ -x "$execroot/$relative" ]; then printf '%s/%s\n' "$execroot" "$relative"; fi
}

# resolution_cases <prefix> <root> <disk-cache|""> [<compare-prefix>]: build the four checkers'
# resolution records, check each against its row and release, run each executable's version
# command and hash it, and, given an earlier prefix, require the same bytes and source.
resolution_cases() {
  local prefix=$1 root=$2 disk=$3 compare=${4:-} ob repo
  bazel_case "$prefix-resolution-build" pass - 1800 "$root" "$disk" build \
    @shellcheck//:resolution.v1.json @actionlint//:resolution.v1.json \
    @conftest//:resolution.v1.json @golangci_lint//:resolution.v1.json
  ob=$(output_base "$root")
  for repo in $CHECKERS; do check_resolution "$prefix" "$ob" "$repo" "$compare"; done
}

check_resolution() {
  local prefix=$1 ob=$2 repo=$3 compare=$4 name dir file version row digest verdict ok exe path recorded sum same saved
  name=$prefix-resolution:$repo
  dir=$(case_dir "$name")
  version=$(checker_version "$repo")
  file=$(first_match "$ob"/external/*+"$repo"/resolution.v1.json)
  if [ -z "$file" ]; then
    emit_check "$name" false "$repo $version for $HOST_PLATFORM" '{"reason":"no resolution.v1.json"}' \
      ls "$ob/external/*+$repo/resolution.v1.json"
    return
  fi
  cp "$file" "$dir/resolution.v1.json"
  echo "$name: $file"
  cat "$file"
  row=$(jq -r --arg m "$HOST_MACHINE" '.declared_platform_rows[$m] // ""' "$file")
  digest=$(row_field "$row" digest)
  verdict=$(jq -c --arg v "$version" --arg p "$HOST_PLATFORM" --arg d "$digest" --arg r "$row" '{
    version: (.version == $v), platform: (.host.platform == $p), row: ($r != "" and .row == $r),
    declared_release_asset: (.source_kind == "declared" and .source_url == .declared_url),
    archive_digest: (.archive_sha256 == $d)}' "$file")
  ok=$(printf '%s' "$verdict" | jq 'all(.[]; .)')
  set_command jq . "$file"
  emit_case "$name" null "$repo $version for $HOST_PLATFORM from row $row's declared release asset and digest" - \
    "$ok" "$ok" 0 "$dir/resolution.v1.json" "$verdict"
  while IFS="$(printf '\t')" read -r exe path recorded; do
    run_case "$prefix-version:$repo:$exe" pass "(^|[^0-9.])v?$(ere_escape "$version")([^0-9]|\$)" 120 \
      "$(dirname "$file")/$path" --version
    sum=$(sha256_of "$(dirname "$file")/$path")
    same=false
    if [ -n "$sum" ] && [ "$sum" = "$recorded" ]; then same=true; fi
    emit_check "$prefix-executable-digest:$repo:$exe" "$same" "the sha256 resolution.v1.json records" \
      "$(jq -cn --arg s "$sum" --arg r "$recorded" '{sha256: $s, recorded: $r}')" sha256 "$(dirname "$file")/$path"
  done < <(jq -r '.executables | to_entries[] | [.key, .value.path, .value.sha256] | @tsv' "$file")
  [ -n "$compare" ] || return 0
  saved=$(case_dir "$compare-resolution:$repo")/resolution.v1.json
  if [ -f "$saved" ]; then
    verdict=$(jq -cn --slurpfile a "$saved" --slurpfile b "$file" '{
      archive: ($a[0].archive_sha256 == $b[0].archive_sha256),
      executables: ([$a[0].executables[] | .sha256] == [$b[0].executables[] | .sha256]),
      source: ($a[0].source_url == $b[0].source_url and $a[0].source_kind == $b[0].source_kind)}')
    ok=$(printf '%s' "$verdict" | jq 'all(.[]; .)')
  else
    verdict='{"reason":"no earlier resolution.v1.json"}'
    ok=false
  fi
  emit_check "$prefix-same-bytes:$repo" "$ok" "the archive, executable bytes and source of $compare's resolution" \
    "$verdict" jq -n "compare $saved $file"
}

rm_root() {
  [ -n "$1" ] && [ -d "$1" ] || return 0
  bazel_shutdown "$1"
  chmod -R u+w "$1" 2> /dev/null
  rm -rf "$1"
}

# derive_hosts [<output-base>]: every upstream host a declared repository reads, with the
# source lines that declare it, into $RESULTS/denied-hosts.tsv and $WORK/denied-hosts.txt.
url_hosts() {
  grep -n -o -E 'https?://[A-Za-z0-9.-]+' "$1" | awk -v f="$2" '{
    n = $0; sub(/:.*/, "", n)
    h = $0; sub(/^[0-9]+:https?:\/\//, "", h); sub(/\.+$/, "", h)
    print tolower(h) "\t" f ":" n
  }'
}

derive_hosts() {
  local ob=${1:-} file
  {
    for file in .github/ci-tools.yaml MODULE.bazel MODULE.bazel.lock bun.lock bazel/bun/repositories.bzl \
      bazel/tools/repositories.bzl bazel/go/repositories.bzl bazel/deb/packages.lock.json \
      bazel/playwright/browsers.lock.json; do
      if [ -f "$file" ]; then url_hosts "$file" "$file"; fi
    done
    # rules_go's Go SDK download and version list, as MODULE.bazel's go_sdk fetches them.
    if [ -n "$ob" ] && [ -f "$ob/external/rules_go+/go/private/sdk.bzl" ]; then
      url_hosts "$ob/external/rules_go+/go/private/sdk.bzl" "@rules_go//go/private:sdk.bzl"
    fi
    # The ghcr-mirror copies of the tools rows: the package `registry:` names.
    awk '/^registry:/ { v = $2; sub(/\/.*/, "", v); print v "\t.github/ci-tools.yaml:" NR }' .github/ci-tools.yaml
    # go_modules runs go mod download with the SDK's own GOPROXY and GOSUMDB, then each module's
    # origin in GOPROXY's direct mode.
    awk '/SDK.s standard defaults/ {
      print "proxy.golang.org\tbazel/go/repositories.bzl:" NR
      print "sum.golang.org\tbazel/go/repositories.bzl:" NR }' bazel/go/repositories.bzl
    {
      echo go.work.sum
      awk '/^use \(/ { u = 1; next } u && /^\)/ { u = 0 } u && $1 ~ /^\.\// { d = $1; sub(/^\.\//, "", d); print d "/go.sum" }' go.work
    } | while IFS= read -r file; do
      if [ -f "$file" ]; then
        awk '{ h = $1; sub(/\/.*/, "", h); if (h ~ /\./) print tolower(h) "\t" FILENAME ":" FNR }' "$file"
      fi
    done
    # The hosts GitHub's release and archive URLs redirect to, and its API.
    for file in api.github.com codeload.github.com objects.githubusercontent.com release-assets.githubusercontent.com; do
      printf '%s\tGitHub release and archive host\n' "$file"
    done
  } | awk -F '\t' '$1 ~ /[a-z]/ {
    split($2, s, ":"); key = $1 SUBSEP s[1]
    if (!(key in seen)) { seen[key] = 1; src[$1] = src[$1] (src[$1] == "" ? "" : " ") $2 }
  } END { for (h in src) print h "\t" src[h] }' | LC_ALL=C sort > "$RESULTS/denied-hosts.tsv"
  cut -f 1 "$RESULTS/denied-hosts.tsv" > "$WORK/denied-hosts.txt"
}

# The names of the credential variables this step holds, then none of them.
forget_credentials() {
  local key present=
  for key in $CREDENTIAL_KEYS; do
    if printenv "$key" > /dev/null 2>&1; then
      present="$present $key"
      unset "$key"
    fi
  done
  CREDENTIALS_PRESENT=${present# }
}

fact() {
  local out status
  out=$("$@" 2>&1)
  status=$?
  printf '%s (exit %s)' "$(printf '%s\n' "$out" | head -n 5)" "$status"
}

json_set() { printf '%s' "$1" | jq -c --arg k "$2" --arg v "$3" '. + {($k): $v}'; }

# The host before the bootstrap runs: what the bootstrap and the native POSIX runtime need.
record_host() {
  local json='{}' tool where dir
  forget_credentials
  json=$(json_set "$json" uname "$(uname -sm)")
  json=$(json_set "$json" uname_a "$(uname -a)")
  json=$(json_set "$json" sw_vers "$(fact sw_vers)")
  json=$(json_set "$json" image "${ImageOS:-} ${ImageVersion:-}")
  json=$(json_set "$json" runner "${RUNNER_NAME:-} ${RUNNER_OS:-} ${RUNNER_ARCH:-}")
  json=$(json_set "$json" step_bash "$BASH_VERSION")
  json=$(json_set "$json" bash_on_path "$(command -v bash): $(fact bash --version)")
  json=$(json_set "$json" jq_on_path "$(command -v jq): $(fact jq --version)")
  json=$(json_set "$json" usr_bin_jq "$(fact /usr/bin/jq --version)")
  json=$(json_set "$json" python3 "$(command -v python3): $(fact python3 --version)")
  json=$(json_set "$json" python3_yaml "$(fact python3 -c 'import yaml; print(yaml.__version__)')")
  json=$(json_set "$json" git "$(fact git --version)")
  for tool in sha256sum shasum timeout gtimeout unshare ip curl perl bazel bazelisk; do
    json=$(json_set "$json" "which_$tool" "$(command -v "$tool" || echo absent)")
  done
  # bazel/tools/runtime.bzl's native POSIX runtime takes each of these from /usr/bin or /bin only.
  for tool in bash tar cp mkdir chmod rm cat gzip sh find sort touch jq tr mv ln dirname basename mktemp env git tee grep; do
    where=absent
    for dir in /usr/bin /bin; do
      if [ -e "$dir/$tool" ]; then
        where=$dir/$tool
        break
      fi
    done
    json=$(json_set "$json" "runtime_$tool" "$where")
  done
  json=$(json_set "$json" credential_keys_present "$CREDENTIALS_PRESENT")
  printf '%s\n' "$json" | jq . > "$RESULTS/host-before-bootstrap.json"
  cat "$RESULTS/host-before-bootstrap.json"
}

record_identity() {
  local carrier head base_present=false ancestor=false ok=false
  forget_credentials
  export CI_BASE_SHA=$BASE_SHA
  carrier=$(cat "$PROOF_DIR/carrier-commit" 2> /dev/null)
  head=$(git rev-parse HEAD)
  if git cat-file -e "$BASE_SHA^{commit}" 2> /dev/null; then base_present=true; fi
  if git merge-base --is-ancestor "$BASE_SHA" "$head" 2> /dev/null; then ancestor=true; fi
  jq -n --arg job "$PROOF_JOB" --arg C "$carrier" --arg github_sha "${GITHUB_SHA:-}" --arg H "$HEAD_SHA" \
    --arg G "$head" --arg B "$BASE_SHA" --argjson b_present "$base_present" --argjson b_ancestor "$ancestor" \
    --arg ref "${GITHUB_REF:-}" --arg run "${GITHUB_RUN_ID:-}" --arg attempt "${GITHUB_RUN_ATTEMPT:-}" \
    --arg uname "$(uname -sm)" --arg sw_vers "$(sw_vers 2> /dev/null)" --arg platform "$HOST_PLATFORM" \
    --arg bazelversion "$(tr -d '[:space:]' < .bazelversion)" --arg image "${ImageOS:-} ${ImageVersion:-}" \
    --arg credentials "$CREDENTIALS_PRESENT" '{
      job: $job, C: $C, github_sha: $github_sha, H: $H, G: $G, B: $B,
      B_present: $b_present, B_ancestor_of_G: $b_ancestor, ref: $ref, run_id: $run,
      run_attempt: $attempt, uname: $uname, sw_vers: $sw_vers, host_platform: $platform,
      bazelversion: $bazelversion, runner_image: $image,
      credential_keys_present_and_unset: $credentials}' > "$RESULTS/identity.json"
  cat "$RESULTS/identity.json"
  if [ "$head" = "$HEAD_SHA" ] && [ -n "$carrier" ] && [ "$carrier" = "${GITHUB_SHA:-}" ] && [ "$carrier" != "$head" ] &&
    [ "$base_present" = true ]; then
    ok=true
  fi
  emit_check identity "$ok" "G is the head input H, C is the run's commit and differs from H, and B is in the clone" \
    "$(jq -c . "$RESULTS/identity.json")" git rev-parse HEAD
  run_case identity-bazel-version pass "^bazel $(ere_escape "$(tr -d '[:space:]' < .bazelversion)")\$" 300 bazel --version
}

# worktree_case: no run left a tracked file of H changed, a lock file among them.
worktree_case() {
  local changed ok=false
  changed=$(git status --porcelain --untracked-files=no)
  printf '%s\n' "$changed" > "$RESULTS/worktree-status.txt"
  if [ -z "$changed" ]; then ok=true; fi
  emit_check worktree-unchanged "$ok" "no tracked file of H changed by any run" null git status --porcelain --untracked-files=no
}

# count_files <values> <list> <directory...>: how many files under the directories hold a value;
# their paths, never the values, go to the list.
count_files() {
  local values=$1 list=$2 found status
  shift 2
  found=$(grep -r -l -F -f "$values" "$@" 2> /dev/null)
  status=$?
  if [ -n "$found" ]; then printf '%s\n' "$found" >> "$list"; fi
  if [ -n "$found" ]; then printf '%s\n' "$found" | wc -l | tr -d ' '; else echo 0; fi
  [ "$status" -le 1 ]
}

# bep_value_counts <bep.json> <values>: the stream's lines holding a value, every present line
# counted whether the build failed or the stream was cut; of them, the lines of the client's own
# command-line events, which are recorded apart. A line that does not parse is no command-line
# event, so its value stays counted among the others.
bep_value_counts() {
  local all command_line split=$WORK/bep-split.json
  all=$(grep -c -F -f "$2" "$1")
  [ "$?" -le 1 ] || return 1
  if ! jq -c -R --argjson c "$BEP_COMMAND_LINE_EVENTS" 'fromjson? | select(type == "object")
    | select(((.id // {}) | keys | .[0]) as $k | any($c[]; . == $k))' "$1" > "$split"; then
    rm -f "$split"
    return 1
  fi
  command_line=$(grep -c -F -f "$2" "$split")
  rm -f "$split"
  jq -cn --argjson all "${all:-0}" --argjson command_line "${command_line:-0}" \
    '{lines_with_a_value: $all, command_line_event_lines_with_a_value: $command_line,
      event_lines_with_a_value: ($all - $command_line)}'
}

# scan_invocation <invocation-dir> <values> <canary> <keys-list> <files-list>: one invocation's
# facts and counts, one JSON object. Every present execution log, build event stream and test log
# is scanned, a failed build's or a cut one's included, so no value one of them holds is omitted;
# credential key names go to <keys-list>, paths of test logs holding a value to <files-list>.
# complete says whether a verdict may rest on the invocation: a valid execution log, a complete
# stream of a successful build, a successful terminal result row of its own, its test logs, and
# every scan finished.
scan_invocation() {
  local dir=$1 values=$2 canary=$3 keys=$4 files=$5 stream row scanned=true exec_valid=false logs=false
  local exec_lines=0 canary_spawns=0 checker=0 receipt=0 log_files=0
  local none='{"lines_with_a_value":0,"command_line_event_lines_with_a_value":0,"event_lines_with_a_value":0}' events
  events=$none
  if [ -s "$dir/exec.json" ]; then
    exec_lines=$(grep -c -F -f "$values" "$dir/exec.json")
    [ "$?" -le 1 ] || scanned=false
    exec_lines=${exec_lines:-0}
    if jq -es 'length > 0 and all(.[]; type == "object" and (.environmentVariables | type) == "array")' \
      "$dir/exec.json" > /dev/null 2>&1; then
      exec_valid=true
      canary_spawns=$(jq -s --arg c "$canary" '
        [.[] | select(any(.environmentVariables[]?; .name == "LEGION_PROOF_CANARY" and .value == $c))] | length
      ' "$dir/exec.json")
      checker=$(jq -s --arg c "$canary" '
        [.[] | select(.mnemonic != "TestRunner")
         | select(any(.environmentVariables[]?; .name == "LEGION_PROOF_CANARY" and .value == $c))] | length
      ' "$dir/exec.json")
      receipt=$(jq -s --arg c "$canary" '
        [.[] | select(.mnemonic == "TestRunner" and .cacheHit == false and .exitCode == 0 and (.status // "") == "")
         | select(any(.listedOutputs[]?; endswith("/test.exited_prematurely")))
         | select(any(.environmentVariables[]?; .name == "LEGION_PROOF_CANARY" and .value == $c))] | length
      ' "$dir/exec.json")
      jq -r '.environmentVariables[]?.name' "$dir/exec.json" | grep -E "$CREDENTIAL_KEY_PATTERN" >> "$keys"
    fi
  fi
  stream=$(bep_stream_facts "$dir/bep.json")
  if [ -s "$dir/bep.json" ] && ! events=$(bep_value_counts "$dir/bep.json" "$values"); then
    events=$none
    scanned=false
  fi
  row=$(jq -cs --arg n "$(basename "$dir")" '[.[] | select(.case == $n)]
    | {rows: length, exits: map(.exit),
       successful_terminal: any(.[]; .ok == true and .exit == 0 and .detail.terminal == true)}' "$RESULTS_FILE" 2> /dev/null)
  [ -n "$row" ] || row='{"rows":0,"exits":[],"successful_terminal":false}'
  if [ -d "$dir/testlogs" ]; then
    logs=true
    log_files=$(count_files "$values" "$files" "$dir/testlogs") || scanned=false
  fi
  jq -cn --arg n "$(basename "$dir")" --argjson exec_valid "$exec_valid" --argjson stream "$stream" \
    --argjson row "$row" --argjson logs "$logs" --argjson scanned "$scanned" --argjson exec_lines "$exec_lines" \
    --argjson canary_spawns "$canary_spawns" --argjson checker "$checker" --argjson receipt "$receipt" \
    --argjson events "$events" --argjson log_files "$log_files" '{
      invocation: $n, execution_log_valid: $exec_valid, stream: $stream, result_row: $row,
      test_logs_present: $logs, scan_complete: $scanned, execution_log_lines_with_a_value: $exec_lines,
      spawn_environments_with_the_canary: $canary_spawns, checker_spawn_environments_with_the_canary: $checker,
      receipt_spawn_environments_with_the_canary: $receipt,
      event_lines_with_a_value: $events.event_lines_with_a_value,
      command_line_event_lines_with_a_value: $events.command_line_event_lines_with_a_value,
      test_log_files_with_a_value: $log_files,
      complete: ($exec_valid and $stream.stream_complete and $stream.succeeded and $row.successful_terminal
        and $logs and $scanned)}'
}

# secret_scan_control <case>: before the real inspections, scan_invocation of two synthetic
# invocations that hold a fresh synthetic control value, never a canary or a credential: a
# complete stream of a failed build with the value in one progress event and in one command-line
# event, and a cut stream with it in a progress event and in its cut last line. Each value is
# counted, the command-line line apart, and neither invocation is complete evidence.
secret_scan_control() {
  local name=$1 dir value failed cut ok=false
  dir=$(case_dir "$name")
  value=legion-proof-control-$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
  printf '%s\n' "$value" > "$dir/control-values"
  mkdir -p "$dir/failed" "$dir/cut"
  {
    printf '%s\n' '{"id":{"started":{"uuid":"legion-proof-scan-control"}},"started":{"command":"test"}}'
    printf '{"id":{"unstructuredCommandLine":{}},"unstructuredCommandLine":{"args":["bazel","test","--client_env=LEGION_PROOF_CONTROL=%s"]}}\n' "$value"
    printf '{"id":{"progress":{"opaqueCount":1}},"progress":{"stderr":"control value %s\\n"}}\n' "$value"
    printf '%s\n' '{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}'
    printf '%s\n' '{"id":{"buildMetrics":{}},"lastMessage":true}'
  } > "$dir/failed/bep.json"
  {
    printf '%s\n' '{"id":{"started":{"uuid":"legion-proof-scan-control"}},"started":{"command":"test"}}'
    printf '{"id":{"progress":{"opaqueCount":1}},"progress":{"stderr":"control value %s\\n"}}\n' "$value"
    printf '{"id":{"progress":{"opaqueCount":2}},"progress":{"stderr":"cut %s' "$value"
  } > "$dir/cut/bep.json"
  : > "$dir/keys.txt"
  : > "$dir/files.txt"
  failed=$(scan_invocation "$dir/failed" "$dir/control-values" "" "$dir/keys.txt" "$dir/files.txt")
  cut=$(scan_invocation "$dir/cut" "$dir/control-values" "" "$dir/keys.txt" "$dir/files.txt")
  if jq -en --argjson f "${failed:-null}" --argjson c "${cut:-null}" '
    $f.stream.stream_complete and ($f.stream.succeeded | not) and $f.stream.exit_code == "BUILD_FAILURE"
    and $f.event_lines_with_a_value == 1 and $f.command_line_event_lines_with_a_value == 1
    and $f.scan_complete and ($f.complete | not)
    and ($c.stream.stream_complete | not) and $c.event_lines_with_a_value == 2
    and $c.command_line_event_lines_with_a_value == 0 and $c.scan_complete and ($c.complete | not)
  ' > /dev/null 2>&1; then ok=true; fi
  emit_check "$name" "$ok" "a synthetic value in a complete failed build's stream and in a cut stream is counted, and neither is complete evidence" \
    "$(jq -cn --argjson failed "${failed:-null}" --argjson cut "${cut:-null}" '{failed: $failed, cut: $cut}')" \
    scan_invocation "$dir/failed" "$dir/cut"
}

# inspect_secrets <case> <present|absent> <root> <invocation-dir...>: scan_invocation of each
# invocation, and of <root>'s output tree and repositories, for the synthetic values of
# $SECRET_VALUES; the per-invocation facts go to <case>/invocations.json and inspection.json.
inspect_secrets() {
  local name=$1 want=$2 root=$3 dir ob invocation facts label evidence labels ok=false command_line=false
  local complete=true output_files=0 repository_files=0 keys invocations='[]' targets
  shift 3
  dir=$(case_dir "$name")
  ob=$(output_base "$root")
  : > "$dir/credential-keys.txt"
  : > "$dir/files-holding-a-value.txt"
  if [ "$#" -eq 0 ] || [ ! -s "$SECRET_VALUES" ] || [ -z "$LEGION_PROOF_CANARY" ]; then complete=false; fi
  for invocation in "$@"; do
    facts=$(scan_invocation "$invocation" "$SECRET_VALUES" "$LEGION_PROOF_CANARY" "$dir/credential-keys.txt" \
      "$dir/files-holding-a-value.txt")
    [ -n "$facts" ] || facts=$(jq -cn --arg n "$(basename "$invocation")" '{invocation: $n, complete: false}')
    # Every one of the eight labels needs its own checker build actions, successful
    # executed receipt and test.log. An empty/failed/cached-only population proves nothing.
    if [ "$want" = absent ]; then
      labels='{}'
      for label in "${EIGHT_TARGETS[@]}"; do
        if jq -e --arg l "$label" 'any(.[]; .label == $l)' "$invocation/expected-actions.json" > /dev/null 2>&1; then
          evidence=$(native_label_evidence "$invocation" "$label")
          printf '%s\n' "$evidence" > "$dir/native-$(safe_name "$label").json"
          labels=$(printf '%s' "$labels" | jq -c --arg l "$label" --argjson e "${evidence:-null}" \
            '. + {($l): ($e.ok? == true)}' 2> /dev/null || printf '%s' "$labels" | jq -c --arg l "$label" '. + {($l): false}')
        fi
      done
      facts=$(printf '%s' "$facts" | jq -c --argjson labels "$labels" '. + {labels: $labels}')
    fi
    printf '%s' "$facts" | jq -e '.complete == true' > /dev/null || complete=false
    invocations=$(printf '%s' "$invocations" | jq -c --argjson f "$facts" '. + [$f]')
  done
  printf '%s\n' "$invocations" | jq . > "$dir/invocations.json"
  if [ "$want" = absent ]; then
    targets=$(printf '%s\n' "${EIGHT_TARGETS[@]}" | jq -R . | jq -cs .)
    jq -e --argjson targets "$targets" '
      [$targets[] as $l | [.[] | .labels[$l]? | select(. != null)] | (length == 1 and all(.[]; .))] | all
    ' "$dir/invocations.json" > /dev/null || complete=false
  fi
  if [ -n "$ob" ] && [ -d "$ob/execroot/_main/bazel-out" ]; then
    output_files=$(count_files "$SECRET_VALUES" "$dir/files-holding-a-value.txt" "$ob/execroot/_main/bazel-out") || complete=false
  else
    complete=false
  fi
  if [ -n "$ob" ] && [ -d "$ob/external" ]; then
    repository_files=$(count_files "$SECRET_VALUES" "$dir/files-holding-a-value.txt" "$ob/external") || complete=false
  else
    complete=false
  fi
  sort -u -o "$dir/credential-keys.txt" "$dir/credential-keys.txt"
  keys=$(jq -R . < "$dir/credential-keys.txt" | jq -cs .)
  jq -n --slurpfile inv "$dir/invocations.json" --argjson complete "$complete" --argjson outputs "$output_files" \
    --argjson repositories "$repository_files" --argjson keys "$keys" --arg base "$ob" '
    def total(f): [$inv[0][] | f // 0] | add // 0;
    {evidence_complete: $complete, execution_log_lines_with_a_value: total(.execution_log_lines_with_a_value),
     spawn_environments_with_the_canary: total(.spawn_environments_with_the_canary),
     checker_spawn_environments_with_the_canary: total(.checker_spawn_environments_with_the_canary),
     receipt_spawn_environments_with_the_canary: total(.receipt_spawn_environments_with_the_canary),
     build_event_lines_with_a_value: total(.event_lines_with_a_value),
     command_line_event_lines_with_a_value: total(.command_line_event_lines_with_a_value),
     test_log_files_with_a_value: total(.test_log_files_with_a_value), output_tree_files_with_a_value: $outputs,
     repository_files_with_a_value: $repositories, credential_keys_in_action_environments: $keys,
     output_base: $base, invocations: $inv[0]}' > "$dir/inspection.json"
  if [ "$want" = present ]; then
    if [ "$complete" = true ] && jq -e '.receipt_spawn_environments_with_the_canary > 0' "$dir/inspection.json" > /dev/null &&
      grep -q -x -F LEGION_PROOF_CANARY "$dir/credential-keys.txt"; then ok=true; fi
  elif [ "$complete" = true ] && jq -e '
    .execution_log_lines_with_a_value == 0 and .build_event_lines_with_a_value == 0
    and .test_log_files_with_a_value == 0 and .output_tree_files_with_a_value == 0
    and .repository_files_with_a_value == 0 and .credential_keys_in_action_environments == []
  ' "$dir/inspection.json" > /dev/null; then
    ok=true
  fi
  set_command jq "<spawn environment key/value pairs and complete native evidence; synthetic values only>"
  if [ "$want" = present ]; then
    emit_case "$name" null "the canary value AND key in a successful executed receipt spawn environment, not the client command line" \
      - "$ok" "$ok" 0 "$dir/inspection.json" "$(jq -c . "$dir/inspection.json")"
  else
    emit_case "$name" null "complete executed eight-label evidence, no synthetic value and no credential key in any action environment" \
      - "$ok" "$ok" 0 "$dir/inspection.json" "$(jq -c . "$dir/inspection.json")"
  fi
  if jq -e '.command_line_event_lines_with_a_value > 0' "$dir/inspection.json" > /dev/null; then command_line=true; fi
  emit_case "$name:bep-command-line" null "recorded only: the client's own command line and environment events" - \
    "$command_line" true 0 "$dir/inspection.json"
}

# proxy_observe <sudo-pid> <log>: PROXY_OBSERVED and PROXY_OBSERVATION. The logging proxy runs as
# nobody under a root sudo, and the runner uid's kill -0 answers EPERM for a live root process
# as it does for none, so liveness is sudo's kill -0, of both the sudo (<sudo-pid>) and the
# proxy's own pid, which its first log line names. Observed means both live and a nonempty log;
# a proxy that ended before the observation is not observed.
proxy_observe() {
  local pid=$1 log=$2 own sudo_alive=false own_alive=false bytes=0
  PROXY_OBSERVED=false
  own=$(sed -n 's/^ci-fault-proxy: mode=.* pid=\([0-9][0-9]*\)$/\1/p' "$log" 2> /dev/null | head -n 1)
  if [ -f "$log" ]; then bytes=$(wc -c < "$log" | tr -d ' '); fi
  if [ -n "$pid" ] && sudo -n kill -0 "$pid" 2> /dev/null; then sudo_alive=true; fi
  if [ -n "$own" ] && sudo -n kill -0 "$own" 2> /dev/null; then own_alive=true; fi
  if [ "$sudo_alive" = true ] && [ "$own_alive" = true ] && [ "$bytes" -gt 0 ]; then PROXY_OBSERVED=true; fi
  # PROXY_OBSERVATION is this function's output, which isolation.sh and observer-fixtures.sh read.
  # shellcheck disable=SC2034
  PROXY_OBSERVATION=$(jq -cn --arg pid "$pid" --arg own "$own" --argjson sudo "$sudo_alive" --argjson alive "$own_alive" \
    --argjson bytes "$bytes" --argjson observed "$PROXY_OBSERVED" \
    '{sudo_pid: $pid, proxy_pid: $own, sudo_alive: $sudo, proxy_alive: $alive, log_bytes: $bytes, observed: $observed}')
}

# kernel_judgment <dir> <log-prefix> <families>: <dir>/kernel-judgment.json from the files
# isolation.sh's dns_capture_start, dns_capture_control, dns_capture_stop, klog_start, klog_stop
# and contacts_case keep there. Each record is one new non-loopback flow of the fill's own cgroup,
# of any protocol. The calibration flows (TCP 443 to 1.1.1.1 before the fill and to 1.0.0.1 after
# it, from inside the cgroup) must be logged, and the outside control (TCP 80 to 1.1.1.1, from
# outside it) must not be. Every other record is direct traffic: at an address of api.github.com's
# samples, or of a captured answer to a lookup that asked for api.github.com, it is an API
# destination; at an address that getent gave a declared host after the fill, or that a captured
# answer of the fill window gave a lookup whose question or CNAME chain origin is a declared host
# (a name of denied-hosts.txt), it is attributed to that host; at any other address, one answered
# only for an undeclared name included, it is unattributed. No address range is guessed and no
# record is attributed by its time. kernel_complete means both API samples, a rule for IPv4 and
# for each family of an API address, the calibration, no outside record, and each rule's packet
# counter equal to its family's logged records. The resolver capture is complete when its tool
# started and was still running at the end, the declared host list is there, and in capture order
# it holds the begin marker, then the control marker, then an answered lookup of the control host,
# a declared host, made from the fill's cgroup, then the end marker. Only the records between the
# two markers count; one of them that does not parse fails the judgment, as an unparseable kernel
# record does. complete means both.
#
# The capture is `resolvectl monitor --json=short` output: one JSON object per lookup that
# systemd-resolved completed, with its state, its question and the questions its CNAME chain
# collected (collectedQuestions, the origin first), each a key {class, type, name}, and its answer
# records, each {rr: {key, address (the bytes of an A or AAAA record) or name (a CNAME's target)},
# raw: the record's DNS wire form in base64}. The typed rr form is read first, the wire form else.
kernel_judgment() {
  python3 - "$1" "$2" "$3" > "$1/kernel-judgment.json" << 'PY'
import base64
import collections
import ipaddress
import json
import pathlib
import re
import struct
import sys

root, prefix, installed = pathlib.Path(sys.argv[1]), sys.argv[2], sys.argv[3].split()


def sampled(name):
    return {ipaddress.ip_address(line.split()[1]) for line in (root / name).read_text().splitlines()}


def by_address(addresses):
    return sorted(addresses, key=lambda a: (a.version, int(a)))


def dns_name(value):
    return value.rstrip(".").lower() if isinstance(value, str) else None


def wire_name(data, at):
    labels = []
    while data[at]:
        if data[at] & 0xC0:
            raise ValueError("compressed name in a captured resolver answer")
        labels.append(data[at + 1:at + 1 + data[at]].decode("latin-1"))
        at += 1 + data[at]
    return ".".join(labels).lower(), at + 1


ADDRESS = {1: 4, 28: 6}  # A and AAAA, and the IP version each holds
CNAME = 5


def answer_record(answer):
    """(owner, type, value) of one captured answer: the address of an A or AAAA record, the target
    of a CNAME, None for any other type."""
    if not isinstance(answer, dict):
        raise ValueError("captured resolver answer is not an object")
    rr = answer.get("rr")
    key = rr.get("key") if isinstance(rr, dict) else None
    if isinstance(key, dict) and dns_name(key.get("name")):
        owner, kind, value = dns_name(key["name"]), key.get("type"), None
        if kind in ADDRESS:
            address = rr.get("address")
            try:
                value = ipaddress.ip_address(bytes(address) if isinstance(address, list) else address)
            except (TypeError, ValueError):
                value = None
            if value is not None and value.version != ADDRESS[kind]:
                value = None
        elif kind == CNAME:
            value = dns_name(rr.get("name"))
        else:
            return owner, kind, None
        if value is not None:
            return owner, kind, value
    if not isinstance(answer.get("raw"), str):
        raise ValueError("captured resolver answer with neither a usable rr nor a raw form")
    data = base64.b64decode(answer["raw"], validate=True)
    owner, at = wire_name(data, 0)
    kind, _, _, length = struct.unpack("!HHIH", data[at:at + 10])
    rdata = data[at + 10:]
    if len(rdata) != length:
        raise ValueError("captured resolver answer whose raw form is cut")
    if kind in ADDRESS:
        value = ipaddress.ip_address(rdata)
        if value.version != ADDRESS[kind]:
            raise ValueError("captured resolver answer whose address is not of its type")
        return owner, kind, value
    if kind == CNAME:
        return owner, kind, wire_name(rdata, 0)[0]
    return owner, kind, None


def keys(entry, field):
    value = entry.get(field) or []
    if not isinstance(value, list) or not all(isinstance(k, dict) and isinstance(k.get("name"), str) for k in value):
        raise ValueError("unparseable resolver capture record")
    return value


def asked(entry):
    """The names a captured lookup asked for: its question and the questions its CNAME chain
    collected, whose first is the chain's origin."""
    return {dns_name(k["name"]) for k in keys(entry, "question") + keys(entry, "collectedQuestions")}


def resolved(entry):
    """(owner, address, reached) of each A or AAAA answer of a captured lookup; reached when its
    owner is a name the lookup asked for, or one the lookup's own CNAME answers lead to from one."""
    answers = entry.get("answer") or []
    if not isinstance(answers, list):
        raise ValueError("unparseable resolver capture record")
    rrs = [answer_record(a) for a in answers]
    targets = collections.defaultdict(set)
    for owner, kind, value in rrs:
        if kind == CNAME:
            targets[owner].add(value)
    reached = asked(entry)
    frontier = list(reached)
    while frontier:
        for target in targets[frontier.pop()]:
            if target not in reached:
                reached.add(target)
                frontier.append(target)
    return [(owner, value, owner in reached) for owner, kind, value in rrs if kind in ADDRESS]


def text_lines(name):
    path = root / name
    return path.read_text(errors="replace").splitlines() if path.is_file() else None


facts = json.loads((root / "dns-capture.json").read_text()) if (root / "dns-capture.json").is_file() else {}
capture = text_lines("dns-capture.jsonl")
denied_lines = text_lines("denied-hosts.txt")
denied = {dns_name(line.strip()) for line in denied_lines or [] if line.strip()}
entries = []
for line in capture or []:
    text = line.strip().lstrip("\x1e").strip()
    if text:
        try:
            entry = json.loads(text)
        except ValueError:
            entry = None
        entries.append(entry if isinstance(entry, dict) else None)


def first(name, start, stop):
    """The index of the first parsed record in [start, stop) that asks for name."""
    for index in range(start, stop):
        try:
            if name and entries[index] is not None and name in asked(entries[index]):
                return index
        except ValueError:
            pass
    return None


missing, window, control = [], [], None
declared_answers, undeclared_answers, api_answers = collections.defaultdict(set), collections.defaultdict(set), set()
if not facts:
    missing.append("no capture facts")
elif facts.get("started") is not True:
    missing.append("the capture tool did not start")
if capture is None:
    missing.append("no capture")
elif not entries:
    missing.append("an empty capture")
if denied_lines is None:
    missing.append("no declared host list")
control_host = dns_name(facts.get("control_host"))
if facts and entries:
    begin = first(dns_name(facts.get("begin_marker")), 0, len(entries))
    end = None if begin is None else first(dns_name(facts.get("end_marker")), begin + 1, len(entries))
    if begin is None:
        missing.append("no begin marker")
    elif end is None:
        missing.append("no end marker after the begin marker")
    else:
        window = entries[begin + 1:end]
        if any(entry is None for entry in window):
            raise ValueError("unparseable resolver capture record in the fill window")
        for entry in window:
            names, answers = asked(entry), resolved(entry)
            if entry.get("state") != "success":
                continue
            for owner, address, reached in answers:
                if not reached:
                    undeclared_answers[address].add(owner)
                    continue
                if "api.github.com" in names:
                    api_answers.add(address)
                if names & denied:
                    declared_answers[address] |= names & denied
                else:
                    undeclared_answers[address] |= names
        mark = first(dns_name(facts.get("control_marker")), begin + 1, end)
        if mark is None:
            missing.append("no control marker inside the window")
        else:
            for index in range(mark + 1, end):
                if (entries[index].get("state") == "success" and control_host in asked(entries[index])
                        and any(reached for _, _, reached in resolved(entries[index]))):
                    control = index
                    break
            if control is None:
                missing.append("no answered lookup of the control host after the control marker")
    if control_host not in denied:
        missing.append("the control host is not a declared host")
    if not facts.get("control_cgroup") or facts.get("control_cgroup") != facts.get("fill_cgroup"):
        missing.append("the control lookup did not run in the fill's cgroup")
    if facts.get("alive_at_end") is not True:
        missing.append("the capture was not running at the end of the window")

before, after = sampled("api-addresses-before.tsv"), sampled("api-addresses-after.tsv")
# The third sample: getent's answers for the declared hosts, taken after the fill; then the
# captured answers of the fill window for lookups of declared hosts.
declared = collections.defaultdict(set)
evidence = collections.defaultdict(set)
for line in (root / "denied-host-addresses.tsv").read_text().splitlines():
    address, host = line.split("\t")
    declared[ipaddress.ip_address(address)].add(host)
    evidence[ipaddress.ip_address(address)].add("getent_after")
for address, hosts in declared_answers.items():
    declared[address] |= hosts
    evidence[address].add("capture")
api = before | after | api_answers | {a for a, hosts in declared.items() if "api.github.com" in hosts}
records = []
for line in (root / "kernel-connections.log").read_text().splitlines():
    destination = re.search(r"\bDST=(\S+)", line)
    protocol = re.search(r"\bPROTO=(\S+)", line)
    if not destination or not protocol:
        raise ValueError("unparseable kernel connection record")
    port = re.search(r"\bDPT=(\d+)", line)
    uid = re.search(r"\bUID=(\d+)", line)
    records.append({"protocol": protocol[1], "destination": ipaddress.ip_address(destination[1]),
                    "port": int(port[1]) if port else None, "uid": int(uid[1]) if uid else None})


def flow(r):
    return (r["protocol"], str(r["destination"]), r["port"])


def shown(r, **extra):
    return dict({"protocol": r["protocol"], "destination": str(r["destination"]), "port": r["port"],
                 "uid": r["uid"]}, **extra)


calibration = {ip: sum(flow(r) == ("TCP", ip, 443) for r in records) for ip in ("1.1.1.1", "1.0.0.1")}
outside = sum(flow(r) == ("TCP", "1.1.1.1", 80) for r in records)
controls = {("TCP", "1.1.1.1", 443), ("TCP", "1.0.0.1", 443), ("TCP", "1.1.1.1", 80)}
direct = [r for r in records if flow(r) not in controls]
counts = collections.Counter(str(r["destination"].version) for r in records)
counters = {}
for family in installed:
    rows = [line.split()[0] for line in (root / ("iptables" + family + "-counters.txt")).read_text().splitlines()
            if prefix in line]
    if len(rows) != 1:
        raise ValueError("missing/ambiguous kernel rule counter")
    counters[family] = int(rows[0])
required = {"4"} | {str(a.version) for a in api}
kernel_complete = (bool(before and after) and required <= set(installed) and all(calibration.values()) and outside == 0
                   and all(counts[f] == n for f, n in counters.items()))
print(json.dumps({
    "complete": kernel_complete and not missing,
    "kernel_complete": kernel_complete,
    "api_destinations": sorted({str(r["destination"]) for r in records if r["destination"] in api}),
    "attributed_direct": [shown(r, hosts=sorted(declared[r["destination"]]), evidence=sorted(evidence[r["destination"]]))
                          for r in direct if r["destination"] not in api and r["destination"] in declared],
    "unattributed_direct": [shown(r, **({"answered_for": sorted(undeclared_answers[r["destination"]])}
                                        if r["destination"] in undeclared_answers else {}))
                            for r in direct if r["destination"] not in api and r["destination"] not in declared],
    "rule_packet_counts": counters, "logged_packet_counts": dict(counts), "calibration_packets": calibration,
    "outside_control_packets": outside, "api_addresses": sorted(str(a) for a in api),
    "dns_capture": {
        "complete": not missing, "missing": missing, "tool": facts.get("tool"),
        "records": len(entries), "window_records": len(window),
        "control": {"host": control_host, "cgroup": facts.get("control_cgroup"),
                    "fill_cgroup": facts.get("fill_cgroup"), "answered": control is not None},
        "declared_answers": {str(a): sorted(declared_answers[a]) for a in by_address(declared_answers)},
        "api_answers": [str(a) for a in by_address(api_answers)],
        "undeclared_answers": {str(a): sorted(undeclared_answers[a]) for a in by_address(undeclared_answers)}}}))
PY
}

# direct_traffic_ok: the kernel judgment on stdin is complete, with no API destination and no
# unattributed direct flow.
direct_traffic_ok() {
  jq -e '.complete == true and (.api_destinations | length) == 0 and (.unattributed_direct | length) == 0' > /dev/null
}

proof_finish() {
  local total failed
  total=$(jq -s length "$RESULTS_FILE")
  failed=$(jq -s 'map(select(.ok != true)) | length' "$RESULTS_FILE")
  jq -n --arg job "$PROOF_JOB" --argjson total "$total" --argjson failed "$failed" \
    '{job: $job, cases: $total, failed: $failed}' > "$RESULTS/summary.json"
  echo "proof $PROOF_JOB: $total cases, $failed failed"
  [ "$failed" -eq 0 ]
}

# The two stages of a network-denied command. netns-inner runs as the mapped root of a new user
# and network namespace: it brings loopback up, then maps the caller's own uid and gid back in a
# nested user namespace. netns-proof then shows that no curl reaches the network from there,
# and only then runs the command.
netns_inner() {
  if ! ip link set lo up; then
    echo "netns: ip link set lo up failed" >&2
    exit 96
  fi
  exec unshare --user "--map-user=$PROOF_UID" "--map-group=$PROOF_GID" -- bash "$PROOF_DIR/lib.sh" netns-proof "$@"
}

netns_proof() {
  local proof=$1 target
  shift
  if [ "$1" = -- ]; then shift; fi
  {
    printf 'uid=%s gid=%s\n' "$(id -u)" "$(id -g)"
    ip -o link show
    ip route show
    for target in https://github.com/ https://1.1.1.1/; do
      curl -sS -o /dev/null --max-time 10 "$target"
      printf 'curl %s exit %s\n' "$target" "$?"
    done
  } > "$proof" 2>&1
  if grep -q -E '^curl .* exit 0$' "$proof"; then
    echo "netns: the network answered, so the command does not run" >&2
    exit 97
  fi
  if [ "$(id -u)" != "$PROOF_UID" ]; then
    echo "netns: the command would run as uid $(id -u), not $PROOF_UID" >&2
    exit 98
  fi
  exec "$@"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  case ${1:-} in
    netns-inner)
      shift
      netns_inner "$@"
      ;;
    netns-proof)
      shift
      netns_proof "$@"
      ;;
    *)
      echo "usage: lib.sh netns-inner|netns-proof <proof-log> -- <command...>" >&2
      exit 2
      ;;
  esac
fi
