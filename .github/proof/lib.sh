#!/usr/bin/env bash
# The helpers of the INFRA-8352 proof carrier, which platform.sh and isolation.sh source.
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
# written before the command's.
run_case() {
  local name=$1 expected=$2 needle=$3 limit=$4 dir log proof=
  shift 4
  dir=$(case_dir "$name")
  log=$dir/command.log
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

# outage_fetch_case <case> <bep.json>: no successful downloader event of the outage invocation
# reached a network address. In Bazel 8.9.0 (bazelbuild/bazel 8.9.0: downloader/DownloadManager.java,
# downloader/HttpDownloader.java, cache/DownloadCacheHitEvent.java, buildeventstream/FetchEvent.java)
# only HttpDownloader posts the BEP fetch event, once per URL it tries, file: URLs included;
# a repository cache hit returns before it and posts DownloadCacheHitEvent, which is not a build
# event. So success=true means bytes came from that URL: a local file: copy is accounted for, any
# other success is an upstream fetch during the outage and fails. Registry files read through
# downloadAndReadOneUrl post no fetch event; under the outage a missed one fails the build. A
# missing or cut stream, or another Bazel version, is incomplete, never a pass.
outage_fetch_case() {
  local name=$1 file=$2 dir ok=false
  dir=$(case_dir "$name")
  if [ "$(tr -d '[:space:]' < .bazelversion)" = 8.9.0 ] && [ -s "$file" ] && jq -es '
    any(.[]; .finished.overallSuccess? == true and .finished.exitCode.name? == "SUCCESS")
    and any(.[]; .lastMessage? == true)' "$file" > /dev/null 2>&1; then
    if jq -s '
      [.[] | select(.id.fetch) | {url: .id.fetch.url, downloader: (.id.fetch.downloader // "UNKNOWN"),
        success: (.fetch.success // false)}
       | select(.success and ((.url | type) != "string" or (.url | test("^file:/([^/]|//)") | not)))]
    ' "$file" > "$dir/unaccounted-successes.json" &&
      jq -e 'length == 0' "$dir/unaccounted-successes.json" > /dev/null; then ok=true; fi
  fi
  emit_check "$name" "$ok" "complete pinned-Bazel fetch evidence with no successful non-file downloader event" \
    '{"scope":"Bazel 8.9.0 FetchEvent; repository-cache hits emit no such event; file: copies are local"}' \
    jq -s "judge successful fetch events" "$file"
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

# collect_case <case> <root> <out>: the facts of H against B, as ci-lint-inputs.sh collects them
# for a local event.
collect_case() {
  bazel_case "$1" pass - 1800 "$2" "$DISK" run //tools/bazelci/cmd/lint-inputs -- collect \
    --head "$HEAD_SHA" --base "$BASE_SHA" --event local \
    --mode-helper "$WS/.github/scripts/dispatch-modules-mode.sh" --out "$3"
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
