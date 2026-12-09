#!/usr/bin/env bash
# The platform job of the INFRA-8352 proof carrier (.github/workflows/ci.yaml), on one of
# ubuntu-24.04, ubuntu-24.04-arm, macos-15 and macos-15-intel.
#   host  Before setup-bazel: the host, and what the bootstrap and the native runtime need.
#   run   After it, each control before the clean reading it guards: the refusals of the host's
#         ShellCheck pin (wrong digest, missing platform record, no digest, wrong executable)
#         and, on macOS, of a Linux-only ci_tool; then H's lint facts against B, the eight native
#         checks with their catalog configurations, the four checkers' resolution, version and
#         bytes, and Bun, Node, Biome and the Go SDK; then the same checks and resolution in a
#         fresh output root with every declared upstream host denied in /etc/hosts.

# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

case ${1:-} in
  host)
    proof_init platform
    record_host
    exit 0
    ;;
  run) proof_init platform ;;
  *)
    echo "usage: platform.sh host|run" >&2
    exit 2
    ;;
esac

OUTAGE=0

flush_dns() {
  if [ "$(uname -s)" = Darwin ]; then
    sudo -n dscacheutil -flushcache
    sudo -n killall -HUP mDNSResponder
  fi
}

# outage_start: every host of $WORK/denied-hosts.txt resolves to an address that refuses.
outage_start() {
  local host
  cp /etc/hosts "$WORK/hosts.before"
  cp /etc/hosts "$RESULTS/hosts.before"
  {
    cat "$WORK/hosts.before"
    echo "# INFRA-8352 proof carrier: every declared upstream host is denied"
    while IFS= read -r host; do printf '0.0.0.0 %s\n::1 %s\n' "$host" "$host"; done < "$WORK/denied-hosts.txt"
  } > "$WORK/hosts.outage"
  cp "$WORK/hosts.outage" "$RESULTS/hosts.outage"
  if sudo -n cp "$WORK/hosts.outage" /etc/hosts; then OUTAGE=1; fi
  flush_dns
}

outage_stop() {
  [ "$OUTAGE" = 1 ] || return 0
  sudo -n cp "$WORK/hosts.before" /etc/hosts
  flush_dns
  OUTAGE=0
}
trap outage_stop EXIT

# denial_proof_case <case>: no denied host answers curl.
denial_proof_case() {
  local name=$1 log host status refused=0 reached=0 ok=false
  log=$(case_dir "$name")/command.log
  : > "$log"
  while IFS= read -r host; do
    curl -sS -o /dev/null --max-time 10 "https://$host/" < /dev/null >> "$log" 2>&1
    status=$?
    printf 'curl https://%s/ exit %s\n' "$host" "$status" >> "$log"
    if [ "$status" -eq 0 ]; then reached=$((reached + 1)); else refused=$((refused + 1)); fi
  done < "$WORK/denied-hosts.txt"
  if [ "$OUTAGE" = 1 ] && [ "$reached" -eq 0 ] && [ "$refused" -gt 0 ]; then ok=true; fi
  set_command curl -sS -o /dev/null --max-time 10 "https://<each host of denied-hosts.tsv>/"
  emit_case "$name" null "no denied host answers" - "$ok" "$ok" 0 "$log" "{\"refused\":$refused,\"reached\":$reached}"
}

# control_case <case> <file|-> <replace|delete|-> <old> <new> <needle> <target>: one edit of H's
# working tree, a fresh output root's build of the target, which must fail naming the cause,
# and the file restored.
control_case() {
  local name=$1 file=$2 edit=$3 old=$4 new=$5 needle=$6 target=$7 dir root backup status ok=false
  dir=$(case_dir "$name")
  root=$WORK/roots/$(safe_name "$name")
  if [ "$file" != - ]; then
    backup=$WORK/$(safe_name "$name").orig
    cp -p "$file" "$backup"
    if [ "$edit" = delete ]; then
      delete_line_once "$file" "$old" 2> "$dir/edit.log"
    else
      replace_text_once "$file" "$old" "$new" 2> "$dir/edit.log"
    fi
    status=$?
    if [ "$status" -ne 0 ]; then
      emit_check "$name" false "a refusal naming: $needle" '{"reason":"the control edit does not apply to this head"}' \
        "$edit" "$file" "$old" "$new"
      cp -p "$backup" "$file"
      return
    fi
    git diff -- "$file" > "$dir/edit.diff"
  fi
  bazel_case "$name" fail "$needle" 1200 "$root" "" build "$target"
  if [ "$file" != - ]; then
    cp -p "$backup" "$file"
    if git diff --quiet -- "$file"; then ok=true; fi
    emit_check "$name:restored" "$ok" "$file as H holds it" null git diff --exit-code -- "$file"
  fi
  rm_root "$root"
}

# tool_version_case <case> <needle> <executable|""> <argument...>
tool_version_case() {
  local name=$1 needle=$2 executable=$3
  shift 3
  if [ -z "$executable" ]; then
    emit_check "$name" false "a prepared executable" '{"reason":"no such file in the output base"}' ls "$name"
    return
  fi
  run_case "$name" pass "$needle" 120 "$executable" "$@"
}

# language_cases <prefix> <output-base>: Bun at .bun-version, Node at its row, the Biome of the
# frozen install and the Go SDK of go.work's go line, as the native checks prepared them.
language_cases() {
  local prefix=$1 ob=$2
  tool_version_case "$prefix-bun-version" "^$(ere_escape "$(tr -d '[:space:]' < .bun-version)")\$" \
    "$(first_match "$ob"/external/*+bun/bun)" --version
  tool_version_case "$prefix-node-version" "^v$(ere_escape "$(row_field "$(host_row node)" version)")\$" \
    "$(first_match "$ob"/external/*+node/dist/bin/node)" --version
  tool_version_case "$prefix-biome-version" '[0-9]+\.[0-9]+\.[0-9]+' \
    "$(first_match "$ob"/external/*+bun_deps/native/biome)" --version
  tool_version_case "$prefix-go-sdk-version" "go$(ere_escape "$(awk '$1 == "go" { print $2; exit }' go.work)")( |\$)" \
    "$(first_match "$ob"/external/rules_go++go_sdk+*/bin/go)" version
}

record_identity
catalog_case
FACTS=$WORK/facts

# The ShellCheck pin of this host, refused four ways (platform-probe-driver.py's recipes, with
# the host's own row in place of the Linux x64 one), before any clean resolution.
row=$(host_row shellcheck)
digest=$(row_field "$row" digest)
wrong=$(flip_hex "$digest" last)
control_case control-wrong-digest .github/ci-tools.yaml replace "digest: $digest" "digest: $wrong" \
  "no source of the row $row of \\.github/ci-tools\\.yaml served the bytes whose sha256 is $wrong" @shellcheck//:shellcheck
control_case control-missing-platform .github/ci-tools.yaml replace "  - name: shellcheck-darwin-aarch64" \
  "  - name: shellcheck-darwin-arm-removed" "required row shellcheck-darwin-aarch64 occurs 0 times" @shellcheck//:shellcheck
control_case control-checksum-free .github/ci-tools.yaml delete "    digest: $digest" - \
  "required row $row needs a 64-character lower-case SHA-256" @shellcheck//:shellcheck
control_case control-wrong-executable MODULE.bazel replace 'executables = {"shellcheck": "shellcheck"},' \
  'executables = {"shellcheck": "README.txt"},' 'did not report version 0\.11\.0' @shellcheck//:shellcheck
# changie's ci_tool has Linux rows only, so _tool_machine keeps host_machine's refusal.
if [ "$(uname -s)" = Darwin ]; then
  control_case control-unsupported-host - - - - \
    'ci_tool: this repository has an asset for Linux on amd64 and arm64, and the host is mac os x on ' @changie//:changie
fi

# The clean reading, which fills the repository caches and the disk cache.
FILL=$WORK/roots/fill
bazel_server on
collect_case fill-collect "$FILL" "$FACTS"
run_eight fill PASSED "$FILL" "$FACTS" "$DISK"
resolution_cases fill "$FILL"
fill_base=$(output_base "$FILL")
language_cases fill "$fill_base"
derive_hosts "$fill_base"
rm_root "$FILL"

# The upstream outage: the same checks and resolution in a fresh output root, reading only the
# filled repository caches, Bun's install cache and the disk cache. Every test runs again.
run_case outage-precheck pass - 60 curl -sS -o /dev/null --max-time 30 https://github.com/
outage_start
denial_proof_case outage-denial
OUTAGE_ROOT=$WORK/roots/outage
run_eight outage SAME:fill "$OUTAGE_ROOT" "$FACTS" "$DISK" --nocache_test_results
resolution_cases outage "$OUTAGE_ROOT" fill
rm_root "$OUTAGE_ROOT"
outage_stop
restored=false
if cmp -s /etc/hosts "$WORK/hosts.before"; then restored=true; fi
emit_check outage-restored "$restored" "/etc/hosts as the job found it" null cmp /etc/hosts "$WORK/hosts.before"

worktree_case
proof_finish
