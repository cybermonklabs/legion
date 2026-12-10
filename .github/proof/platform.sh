#!/usr/bin/env bash
# The platform job of the INFRA-8352 proof carrier (.github/workflows/ci.yaml), on one of
# ubuntu-24.04, ubuntu-24.04-arm, macos-15 and macos-15-intel.
#   host  Before the bootstrap: the host, and what the bootstrap and the native runtime need.
#   run   After it, each control before the clean reading it guards: the refusals of the host's
#         ShellCheck pin (wrong digest, missing platform record, no digest, wrong executable),
#         on macOS of a Linux-only ci_tool, and of an unusable extraction destination before its
#         usable-destination control; then H's lint facts against B, the eight native checks with
#         their catalog configurations, the four checkers' resolution, version and bytes, and
#         Bun, Node, the Biome pin, patch and patched launcher, and the Go SDK; the retired
#         check-shellcheck.test.sh assertions, disposable proof data, under the host's /bin/bash;
#         on ubuntu-24.04-arm alone, the full shell class of a scheduled run read by the native
#         ShellCheck check, measured; then the downloader judgment's synthetic controls; then,
#         with every declared upstream host denied in /etc/hosts, the same checks, resolution and
#         language readings in a fresh output root with no disk or remote action cache, each
#         checker build action executed, and every successful downloader event judged. The
#         /etc/hosts denial is a host-denial observation of the declared hosts, not a proof that
#         nothing used the network.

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

# preparation_destination_cases <row> <digest>: a file planted where ci_tool extracts the host's
# ShellCheck asset (its dist directory), H's rule otherwise unchanged. Bazel 8.9.0's
# download_and_extract makes its temporary directory inside that destination before it reads the
# repository cache or starts a download, so the destination alone refuses: ci_tool's refusal
# must name the row and digest, and the build events must hold no fetch of the row's address.
# Then the usable destination, in a fresh output root, must prepare the same asset.
preparation_destination_cases() {
  local row=$1 digest=$2 file=bazel/tools/repositories.bzl name=control-unusable-destination
  local dir backup old new url cached=false events=false ok=false
  dir=$(case_dir "$name")
  backup=$WORK/$name.orig
  url=$(row_field "$row" url)
  [ -n "$url" ] || url=$(row_field "$row" primary)
  [ -n "$url" ] || url=$(row_field "$row" mirror_from)
  if [ -f "$RC/content_addressable/sha256/$digest/file" ]; then cached=true; fi
  cp -p "$file" "$backup"
  old='    dist = "dist/" + at(rctx.attr.into) if rctx.attr.into else "dist"'
  new=$(printf '%s\n%s' "$old" '    rctx.file(dist, "INFRA-8352 proof carrier: a file where the extraction directory goes\n", executable = False)')
  if [ -n "$url" ] && replace_text_once "$file" "$old" "$new" 2> "$dir/edit.log"; then
    git diff -- "$file" > "$dir/edit.diff"
    bazel_case "$name" fail \
      "no source of the row $(ere_escape "$row") of \\.github/ci-tools\\.yaml served the bytes whose sha256 is $digest: $(ere_escape "$url")" \
      1200 "$WORK/roots/$name" "" build @shellcheck//:shellcheck
    if jq -es --arg u "$url" '(any(.[]; .lastMessage? == true)) and (any(.[]; .id.fetch.url? == $u) | not)' \
      "$dir/bep.json" > /dev/null 2>&1; then events=true; fi
    emit_check "$name:no-download" "$events" "complete build events with no fetch of the row's address: the refusal precedes any download" \
      "$(jq -cn --arg u "$url" --argjson c "$cached" '{url: $u, asset_in_repository_cache: $c}')" \
      jq -s "fetch events of $url" "$dir/bep.json"
  else
    emit_check "$name" false "ci_tool's refusal at an obstructed extraction destination" \
      '{"reason":"the destination plant does not apply to this head, or the row names no address"}' \
      replace_text_once "$file" "$old" "$new"
  fi
  cp -p "$backup" "$file"
  if git diff --quiet -- "$file"; then ok=true; fi
  emit_check "$name:restored" "$ok" "$file as H holds it" null git diff --exit-code -- "$file"
  rm_root "$WORK/roots/$name"
  bazel_case control-usable-destination pass - 1200 "$WORK/roots/control-usable-destination" "" build @shellcheck//:shellcheck
  rm_root "$WORK/roots/control-usable-destination"
}

# biome_cases <prefix> <output-base>: Biome's version and patch, read from the root package.json
# and the frozen bun.lock as H's own NativePinLanguageInputs action normalized it, against the
# prepared install: the package's version, the launcher's bytes against the patch's post-image
# blob, and the launcher, package and patch among the biome_tree_check action's inputs. Then the
# prepared launcher runs a child that SIGTERM kills: the patch makes that exit 143, where the
# unpatched launcher exits 0.
biome_cases() {
  local prefix=$1 ob=$2 dir repo launcher launcher_input package package_input node lock_path lock
  local version key patch expected_blob actual_blob ok=false
  dir=$(case_dir "$prefix-biome-pin-patch")
  repo=$(first_match "$ob"/external/*+bun_deps)
  node=$(first_match "$ob"/external/*+node/dist/bin/node)
  version=$(jq -r '.devDependencies["@biomejs/biome"] // empty' package.json)
  key=@biomejs/biome@$version
  patch=$(jq -r --arg k "$key" '.patchedDependencies[$k] // empty' package.json)
  lock_path=$(jq -r '[.[] | select(.label == "//:check_tool_pins") | .outputs[]
    | select(endswith("/bun.lock.v1.json"))] | unique | if length == 1 then .[0] else empty end' \
    "$(case_dir "$prefix-lint")/expected-actions.json" 2> /dev/null)
  lock=$ob/execroot/_main/$lock_path
  # The launcher as bun_install binds it: node_modules/.bin/biome's real path, relative to the
  # output base as the execution log names action inputs.
  launcher_input=$(python3 -c 'import os, sys; print(os.path.relpath(os.path.realpath(sys.argv[1]), os.path.realpath(sys.argv[2])))' \
    "$repo/node_modules/.bin/biome" "$ob" 2> /dev/null)
  package_input=$(dirname "$(dirname "$launcher_input")")/package.json
  launcher=$ob/$launcher_input
  package=$ob/$package_input
  if [ -n "$version" ] && [ -n "$patch" ] && [ -f "$patch" ] && [ -s "$lock" ] &&
    [ -f "$launcher" ] && [ -f "$package" ] && [ -n "$repo" ] &&
    jq -e --arg v "$version" --arg k "$key" --arg p "$patch" '
      .workspaces[""].devDependencies["@biomejs/biome"] == $v
      and .packages["@biomejs/biome"][0] == $k and .patchedDependencies[$k] == $p
    ' "$lock" > /dev/null &&
    jq -e --arg v "$version" '.name == "@biomejs/biome" and .version == $v' "$package" > /dev/null &&
    jq -e --arg k "$key" --arg p "$patch" '.patchedDependencies[$k] == $p' "$repo/install_fields.json" > /dev/null &&
    cmp -s package.json "$repo/package.json" && cmp -s bun.lock "$repo/bun.lock" &&
    cmp -s "$patch" "$repo/$patch" &&
    jq -es --arg launcher "$launcher_input" --arg package "$package_input" --arg patch "$patch" '
      any(.[]; .targetLabel == "//.github/scripts:biome_tree_check" and .mnemonic == "NativeLint"
        and any(.inputs[]?; .path == $launcher) and any(.inputs[]?; .path == $package)
        and any(.inputs[]?; .path == $patch))
    ' "$(case_dir "$prefix-lint")/exec.json" > /dev/null; then
    expected_blob=$(awk '/^diff --git / { held = ($0 == "diff --git a/bin/biome b/bin/biome") }
      held && /^index / { split($2, hash, /\.\./); print hash[2] }' "$patch")
    actual_blob=$(git hash-object --no-filters "$launcher")
    if [ "${#expected_blob}" -eq 40 ] && [ "$expected_blob" = "$actual_blob" ]; then ok=true; fi
  fi
  emit_check "$prefix-biome-pin-patch" "$ok" "the exact root/frozen-lock Biome version, mapped patch, and prepared patched launcher/package action inputs" \
    "$(jq -cn --arg v "$version" --arg p "$patch" --arg l "$launcher" --arg package "$package" \
      --arg expected "${expected_blob:-}" --arg actual "${actual_blob:-}" \
      '{version: $v, patch: $p, launcher: $l, package: $package, patch_postimage: $expected, launcher_blob: $actual}')" \
    git hash-object --no-filters "$launcher"
  tool_version_case "$prefix-biome-version" "^Version: $(ere_escape "$version")\$" \
    "$(first_match "$ob"/external/*+bun_deps/native/biome)" --version
  if [ -f "$launcher" ] && [ -x "$node" ]; then
    printf '%s\n' '#!/bin/sh' 'kill -TERM "$$"' > "$dir/signal-child"
    chmod +x "$dir/signal-child"
    run_case "$prefix-biome-patch-signal" pass '^patched launcher exit 143$' 120 bash -c \
      'BIOME_BINARY=$3 "$1" "$2" --version; status=$?; printf "patched launcher exit %s\n" "$status"; [ "$status" -eq 143 ]' \
      proof-biome "$node" "$launcher" "$dir/signal-child"
  else
    emit_check "$prefix-biome-patch-signal" false "the prepared patched launcher preserves a child SIGTERM as exit 143" \
      '{"reason":"no prepared Biome launcher or Node in the output base"}' "$node" "$launcher" --version
  fi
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
  biome_cases "$prefix" "$ob"
  tool_version_case "$prefix-go-sdk-version" "go$(ere_escape "$(awk '$1 == "go" { print $2; exit }' go.work)")( |\$)" \
    "$(first_match "$ob"/external/rules_go++go_sdk+*/bin/go)" version
}

# The retired ShellCheck harness: shellcheck_harness_cases <prefix> <root> runs
# check-shellcheck.test.sh, a retired check kept beside these scripts as disposable proof data;
# no result of it is a permanent check's pass. The host's /bin/bash runs it
# against H with the lint-inputs entry the root built, whose runfiles hold the declared Conftest;
# that entry runs under its own #!/usr/bin/env bash. Its 47 assertions include the failed jq
# listing and the failed symlink preparation. The first case names the Bash that runs them: on
# macOS it must be /bin/bash 3.2, the stock one; on Linux its version is recorded, never 3.2.
shellcheck_harness_cases() {
  local prefix=$1 root=$2 entry version banner stock=false ok=false
  entry=$(producer_path "$root")
  version=$(/bin/bash -c 'printf "%s\n" "$BASH_VERSION"' 2> /dev/null)
  banner=$(/bin/bash --version 2> /dev/null | head -n 1)
  case "$(uname -s)/$version" in
    Darwin/3.2.*) stock=true ;;
  esac
  if [ "$(uname -s)" = Darwin ]; then
    ok=$stock
  elif [ -n "$version" ]; then
    ok=true
  fi
  emit_check "$prefix-shellcheck-harness-bash" "$ok" "the /bin/bash that runs the retired ShellCheck assertions, named; on macOS the stock 3.2" \
    "$(jq -cn --arg v "$version" --arg b "$banner" --argjson stock "$stock" --arg os "$(uname -s)" \
      --arg sum "$(sha256_of "$PROOF_DIR/check-shellcheck.test.sh" 2> /dev/null)" --arg entry "$entry" \
      '{bash: "/bin/bash", version: $v, banner: $b, os: $os, stock_macos_bash_3_2: $stock,
        harness_sha256: $sum, lint_inputs_entry: $entry}')" /bin/bash --version
  if [ -z "$entry" ]; then
    emit_check "$prefix-shellcheck-harness" false "Results: 47 passed, 0 failed" '{"reason":"no built lint-inputs entry in the output root"}' \
      bazel cquery --output=files //tools/bazelci/cmd/lint-inputs
    return
  fi
  run_case "$prefix-shellcheck-harness" pass \
    '^Results: 47 passed, 0 failed$ && ^PASS: committed ShellCheck projections and process statuses$' 900 \
    env "LEGION_CHECKOUT=$WS" "LINT_INPUTS_BIN=$entry" /bin/bash "$PROOF_DIR/check-shellcheck.test.sh"
}

# The ShellCheck full class: shellcheck_full_class_cases <collect-root> is c-shellcheck's full-class
# run, on the ARM Linux host alone. H's facts as a scheduled CI run collects them (--event schedule
# against B: scope full; every other case keeps its local event), the selection kept by name; then
# the actual native //.github/scripts:shellcheck_check over them in a fresh --batch output root
# with no disk or remote action cache, so its checker action and receipt test execute, its
# expectations derived first. measure_under measures that one test invocation: the wall clock and
# summed user and system CPU of the whole invocation and every process it waited for (Bazel's JVM,
# the tools it built, the checker action, the receipt test), and the maximum resident set size of
# the largest single one of them, not a sum. The checker action's own wall time is the execution
# log's, and the launcher's read count, scope, highest status and each status above 1 it names
# are from its output; it names no file's status 0 or 1 apart, so those are folded into the
# highest status.
shellcheck_full_class_cases() {
  local root=$1 label=//.github/scripts:shellcheck_check facts=$WORK/facts-full-class measured=$WORK/roots/full-class
  local dir projection selection config invocation resources by spawns lines report ok=false
  collect_case full-class-collect "$root" "$facts" schedule
  projection=$facts/shellcheck.json
  dir=$(case_dir full-class-selection)
  jq -r '.selected[].path' "$projection" > "$dir/selected-files.txt" 2> "$dir/selection-error.log"
  selection=$(jq -c '{event, scope, sweep_reason, membership: (.membership | length), selected: (.selected | length)}' \
    "$projection" 2> /dev/null)
  if jq -e '.event == "schedule" and .scope == "full" and (.membership | length) > 0
    and ([.selected[].path] | sort) == (.membership | sort)' "$projection" > /dev/null 2>&1; then ok=true; fi
  emit_check full-class-selection "$ok" "the scheduled event's full scope: every shell-class file of H selected, each named" \
    "${selection:-null}" jq '{event, scope, membership, selected}' "$projection"
  config=lint-base
  if catalog_has lint "$label"; then config=lint; fi
  bazel_server off
  action_expectations full-class "$measured" "$config" "$facts" "$label"
  invocation=$(case_dir full-class)
  resources=$invocation/resources.txt
  rm -f "$resources"
  measure_under "$resources"
  by=${RUN_UNDER[0]}
  check_case full-class pass - "$measured" "$config" "$facts" "" \
    --remote_cache= --noremote_accept_cached --nocache_test_results -- "$label"
  RUN_UNDER=()
  target_cases full-class "$invocation" EXECUTED "$label"
  native_target_cases full-class "$invocation" "$label"
  lines=$invocation/launcher-lines.txt
  grep -E '^(ShellCheck reads [0-9]+ shell-class file|check-shellcheck: ShellCheck read [0-9]+ file|ShellCheck exited [0-9]+ on )|no process status was recorded' \
    "$invocation/command.log" > "$lines" 2> /dev/null
  spawns=$(jq -cs --arg l "$label" '[.[] | select(.targetLabel == $l)
    | {mnemonic, runner, cacheHit, exitCode, execution_wall_time: .metrics.executionWallTime}]' "$invocation/exec.json" 2> /dev/null)
  report=$(jq -cn --rawfile lines "$lines" --argjson spawns "${spawns:-null}" \
    --argjson selected "$(wc -l < "$dir/selected-files.txt" | tr -d ' ')" --arg by "$by" \
    --arg user "$(time_field "$resources" 'User time (seconds)')" \
    --arg system "$(time_field "$resources" 'System time (seconds)')" \
    --arg wall "$(time_field "$resources" 'Elapsed (wall clock) time (h:mm:ss or m:ss)')" \
    --arg rss "$(time_field "$resources" 'Maximum resident set size (kbytes)')" \
    --arg status "$(time_field "$resources" 'Exit status')" '
    def number: if . == "" then null else tonumber end;
    def seconds: if . == "" then null else split(":") | map(tonumber) | reduce .[] as $x (0; . * 60 + $x) end;
    ($lines | split("\n") | map(select(length > 0))) as $l
    | {measured_by: $by, selected_files: $selected,
       invocation: {scope: "the whole bazel --batch test invocation and every process it waited for",
         wall_clock_seconds: ($wall | seconds), user_cpu_seconds_summed: ($user | number),
         system_cpu_seconds_summed: ($system | number),
         max_rss_kbytes_of_the_largest_single_process: ($rss | number), exit_status: ($status | number)},
       checker_spawns: $spawns,
       launcher: {
         reads: ([$l[] | capture("^ShellCheck reads (?<files>[0-9]+) shell-class file\\(s\\), scope=(?<scope>[a-z]+)$")] | first),
         summary: ([$l[] | capture("^check-shellcheck: ShellCheck read (?<files>[0-9]+) file\\(s\\), and the highest status it exited with is (?<highest>[0-9]+)$")] | first),
         error_statuses: [$l[] | select(test("^ShellCheck exited [0-9]+ on |no process status was recorded"))]}}' 2> /dev/null)
  printf '%s\n' "${report:-null}" > "$invocation/resources.json"
  ok=false
  if printf '%s' "${report:-null}" | jq -e '
    .invocation.wall_clock_seconds != null and .invocation.user_cpu_seconds_summed != null
    and .invocation.system_cpu_seconds_summed != null
    and (.invocation.max_rss_kbytes_of_the_largest_single_process // 0) > 0 and .invocation.exit_status == 0
    and .selected_files > 0 and .launcher.reads.scope == "full"
    and (.launcher.reads.files | tonumber) == .selected_files and (.launcher.summary.files | tonumber) == .selected_files
    and .launcher.summary.highest == "0" and (.launcher.error_statuses | length) == 0
    and ([.checker_spawns[] | select(.mnemonic != "TestRunner")] | length > 0
      and all(.[]; .cacheHit == false and .exitCode == 0))
  ' > /dev/null 2>&1; then ok=true; fi
  emit_check full-class-resources "$ok" "the measured full-class invocation (wall clock and summed CPU of it and every process it waited for; maximum resident set size of its largest single process, not a sum), the executed checker action's own wall time, and the launcher reading every selected file, scope full, highest status 0, no error status" \
    "${report:-null}" "$by" bazel test "$label"
  rm_root "$measured"
  bazel_server on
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
preparation_destination_cases "$row" "$digest"

# The clean reading, which fills the repository caches and the disk cache.
FILL=$WORK/roots/fill
bazel_server on
collect_case fill-collect "$FILL" "$FACTS"
run_eight fill PASSED "$FILL" "$FACTS" "$DISK"
resolution_cases fill "$FILL" "$DISK"
fill_base=$(output_base "$FILL")
language_cases fill "$fill_base"
shellcheck_harness_cases fill "$FILL"
if [ "$HOST_PLATFORM" = linux-arm64 ]; then shellcheck_full_class_cases "$FILL"; fi
derive_hosts "$fill_base"
rm_root "$FILL"

# The downloader judgment, refusing and accepting synthetic streams before it judges the outage's.
fetch_judgment_controls outage

# The upstream outage: a fresh output root that reads the filled repository, repository contents
# and Bun install caches, and no disk or remote action result, so every checker build action and
# every receipt test runs again; the cache state is kept on both sides of it.
OUTAGE_ROOT=$WORK/roots/outage
run_case outage-precheck pass - 60 curl -sS -o /dev/null --max-time 30 https://github.com/
outage_cache_state before "$OUTAGE_ROOT"
outage_start
denial_proof_case outage-denial
run_eight outage SAME:fill "$OUTAGE_ROOT" "$FACTS" "" \
  --remote_cache= --noremote_accept_cached --nocache_test_results
resolution_cases outage "$OUTAGE_ROOT" "" fill
language_cases outage "$(output_base "$OUTAGE_ROOT")"
for invocation in outage-lint outage-lint-base; do
  outage_fetch_case "$invocation-expectations-fetches" "$(case_dir "$invocation")/aquery.bep.json"
  outage_fetch_case "$invocation-fetches" "$(case_dir "$invocation")/bep.json"
done
outage_fetch_case outage-resolution-fetches "$(case_dir outage-resolution-build)/bep.json"
outage_cache_state after "$OUTAGE_ROOT"
rm_root "$OUTAGE_ROOT"
outage_stop
restored=false
if cmp -s /etc/hosts "$WORK/hosts.before"; then restored=true; fi
emit_check outage-restored "$restored" "/etc/hosts as the job found it" null cmp /etc/hosts "$WORK/hosts.before"

worktree_case
proof_finish
