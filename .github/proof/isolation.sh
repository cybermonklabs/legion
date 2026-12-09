#!/usr/bin/env bash
# The isolation job of the INFRA-8352 proof carrier (.github/workflows/ci.yaml), on ubuntu-24.04.
#   host  Before setup-bazel, as platform.sh's.
#   run   After it:
#         1. Fill: H's lint facts, the eight native checks and the four checkers' resolution
#            online, through ci-fault-proxy.py as a logging proxy, with the kernel logging every
#            other new connection of this uid; any contact with api.github.com is a finding.
#         2. Network denied (a fresh --batch Bazel and output root each, in a user and network
#            namespace with only loopback, proven by failing curls first), one prepared item
#            removed per control: the host's ShellCheck asset in the repository cache, Bun's
#            install cache, go_modules' entry in the repository contents cache, a declared
#            facts file, and B (a clone without it, then the facts directory that never came).
#            Each must fail naming its cause.
#         3. Corrupt bytes of that ShellCheck asset, network denied, and a wrong hash of one
#            registry file in MODULE.bazel.lock, online: each must be refused.
#         4. The synthetic canary in the step's environment, with synthetic values of the cache
#            transport's credential variables: exposed to one test with --test_env, its
#            inspection must find it.
#         5. The complete prepared population network-denied, no disk cache: it must pass with
#            every test executed, the boundary's check, prove, patterns and golangci-lint parts
#            among them. It is also the unexposed canary run: the inspection of its execution
#            logs, build events, test logs, output tree and repositories must find no synthetic
#            value and no credential variable in any action's environment.

# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

case ${1:-} in
  host)
    proof_init isolation
    record_host
    exit 0
    ;;
  run) proof_init isolation ;;
  *)
    echo "usage: isolation.sh host|run" >&2
    exit 2
    ;;
esac

PROOF_UID=$(id -u)
PROOF_GID=$(id -g)
export PROOF_UID PROOF_GID
ASIDE=/tmp/legion-bazel/.proof-aside
BUN_CACHE=/tmp/legion-bazel/bun-cache
CREDENTIAL_KEY_PATTERN='^(ACTIONS_(RUNTIME_TOKEN|RUNTIME_URL|CACHE_URL|RESULTS_URL|ID_TOKEN_REQUEST_TOKEN|ID_TOKEN_REQUEST_URL)|GITHUB_TOKEN|GH_TOKEN|AWS_[A-Z0-9_]+|LEGION_CACHE_[A-Z0-9_]+|BAZEL_REMOTE_[A-Z0-9_]+|LEGION_PROOF_CANARY)$'
SYNTHETIC_KEYS="AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN LEGION_CACHE_BUCKET LEGION_CACHE_REGION LEGION_CACHE_READER_ROLE"

config_of() { if catalog_has lint "$1"; then echo lint; else echo lint-base; fi; }

# The logging proxy: ci-fault-proxy.py in recover mode with no recovery window passes every
# request on and logs each one ("pass CONNECT <host>:<port>"). It runs as nobody, so the kernel
# log of this uid's own connections below holds only clients that bypass it.
proxy_start() {
  local dir tries=0
  dir=$(mktemp -d /tmp/legion-proof-proxy.XXXXXX)
  chmod 0777 "$dir"
  cp .github/scripts/ci-fault-proxy.py "$dir/ci-fault-proxy.py"
  chmod 0644 "$dir/ci-fault-proxy.py"
  PROXY_LOG=$(case_dir fill-proxy)/proxy.log
  set_command sudo -n -u nobody python3 "$dir/ci-fault-proxy.py" --mode recover --recover-after 0 --port 0 --port-file "$dir/port"
  # The log is this uid's file, opened here and handed to the proxy as its output.
  exec 3> "$PROXY_LOG"
  sudo -n -u nobody python3 "$dir/ci-fault-proxy.py" --mode recover --recover-after 0 --port 0 \
    --port-file "$dir/port" >&3 2>&3 < /dev/null &
  PROXY_PID=$!
  exec 3>&-
  while [ ! -s "$dir/port" ] && [ "$tries" -lt 60 ]; do
    sleep 0.5
    tries=$((tries + 1))
  done
  PROXY_PORT=$(cat "$dir/port" 2> /dev/null)
  if [ -n "$PROXY_PORT" ]; then
    export HTTPS_PROXY=http://127.0.0.1:$PROXY_PORT HTTP_PROXY=http://127.0.0.1:$PROXY_PORT
    export https_proxy=$HTTPS_PROXY http_proxy=$HTTP_PROXY NO_PROXY=localhost,127.0.0.1,::1 no_proxy=localhost,127.0.0.1,::1
    emit_case fill-proxy null "the logging proxy listens" - true true 0 "$PROXY_LOG" "{\"port\":$PROXY_PORT}"
  else
    emit_case fill-proxy null "the logging proxy listens" - false false 0 "$PROXY_LOG"
  fi
}

proxy_stop() {
  unset HTTPS_PROXY HTTP_PROXY https_proxy http_proxy NO_PROXY no_proxy
  sudo -n kill -TERM "$PROXY_PID" 2> /dev/null
  wait "$PROXY_PID" 2> /dev/null
}

KLOG_PREFIX='legion-proof-fill '
KLOG_RULE=(-p tcp -m owner --uid-owner "$PROOF_UID" -m conntrack --ctstate NEW ! -o lo -j LOG --log-prefix "$KLOG_PREFIX" --log-uid)
KLOG=

klog_start() {
  if sudo -n iptables -w -I OUTPUT 1 "${KLOG_RULE[@]}"; then KLOG="$KLOG 4"; fi
  if sudo -n ip6tables -w -I OUTPUT 1 "${KLOG_RULE[@]}"; then KLOG="$KLOG 6"; fi
}

klog_stop() {
  local dir
  dir=$(case_dir fill-contacts)
  case $KLOG in *4*) sudo -n iptables -w -D OUTPUT "${KLOG_RULE[@]}" ;; esac
  case $KLOG in *6*) sudo -n ip6tables -w -D OUTPUT "${KLOG_RULE[@]}" ;; esac
  sudo -n dmesg 2> /dev/null | grep -F "$KLOG_PREFIX" > "$dir/kernel-connections.log"
  echo "kernel connection logging for IP versions:${KLOG:- none}" > "$dir/kernel-log-families.txt"
}

# contacts_case: every host the fill reached, through the proxy, Bazel's downloader (its build
# events) or directly (the kernel log, by address); none may be api.github.com.
contacts_case() {
  local dir found=false ok=false invocation host
  dir=$(case_dir fill-contacts)
  sed -n -E -e 's/^ci-fault-proxy: [^ ]+ CONNECT ([^ :]+):[0-9]+.*/\1/p' \
    -e 's/^ci-fault-proxy: [^ ]+ [A-Z]+ http:\/\/([^\/: ]+).*/\1/p' "$PROXY_LOG" |
    sort | uniq -c | sort -rn > "$dir/proxy-hosts.txt"
  : > "$dir/bep-fetches.tsv"
  for invocation in fill-collect fill-lint fill-lint-base fill-resolution-build; do
    if [ -f "$(case_dir "$invocation")/fetches.tsv" ]; then cat "$(case_dir "$invocation")/fetches.tsv" >> "$dir/bep-fetches.tsv"; fi
  done
  {
    awk '{ print $2 }' "$dir/proxy-hosts.txt"
    cut -f 1 "$dir/bep-fetches.tsv" | sed -n -E 's#^[a-z]+://([^/:]+).*#\1#p'
  } | sort -u > "$dir/hosts.txt"
  sed -n -E 's/.* DST=([^ ]+) .* DPT=([0-9]+) .*/\1 \2/p' "$dir/kernel-connections.log" |
    sort | uniq -c | sort -rn > "$dir/direct-destinations.txt"
  while IFS= read -r host; do
    getent ahosts "$host" | awk -v h="$host" '{ print $1 "\t" h }'
  done < "$WORK/denied-hosts.txt" | sort -u > "$dir/denied-host-addresses.tsv"
  if grep -q -x -F api.github.com "$dir/hosts.txt"; then found=true; fi
  if [ "$found" = false ] && [ -n "$PROXY_PORT" ]; then ok=true; fi
  set_command grep -x -F api.github.com "$dir/hosts.txt"
  emit_case fill-no-github-api null "no contact with api.github.com" 'api\.github\.com' "$found" "$ok" 0 "$dir/hosts.txt"
}

producer_path() {
  local execroot relative
  set_startup "$1"
  execroot=$(bazel "${STARTUP[@]}" info execution_root 2> /dev/null | tail -n 1)
  relative=$(bazel "${STARTUP[@]}" cquery --config=ci "--repository_cache=$RC" "--repo_contents_cache=$RCC" \
    --output=files //tools/bazelci/cmd/lint-inputs 2> /dev/null | tail -n 1)
  if [ -n "$execroot" ] && [ -n "$relative" ] && [ -x "$execroot/$relative" ]; then printf '%s/%s\n' "$execroot" "$relative"; fi
}

# denied_check <case> <needle> <facts> <label> [flag...]: one target, network denied, in a fresh
# output root, with the disk cache of the fill; it must fail naming its cause.
denied_check() {
  local name=$1 needle=$2 facts=$3 label=$4 root
  shift 4
  root=$WORK/roots/$(safe_name "$name")
  deny_network
  check_case "$name" fail "$needle" "$root" "$(config_of "$label")" "$facts" "$DISK" "$@" -- "$label"
  allow_network
  rm_root "$root"
}

digest_case() {
  local sum ok=false
  sum=$(sha256_of "$2" 2> /dev/null)
  if [ "$sum" = "$3" ]; then ok=true; fi
  emit_check "$1" "$ok" "the cached asset back, sha256 $3" "$(jq -cn --arg s "$sum" '{sha256: $s}')" sha256 "$2"
}

nonempty_case() {
  local ok=false
  if [ -n "$(ls -A "$2" 2> /dev/null)" ]; then ok=true; fi
  emit_check "$1" "$ok" "$2 back in place" null ls -A "$2"
}

canary_start() {
  local key value
  SECRET_VALUES=$WORK/synthetic-values
  (umask 077 && : > "$SECRET_VALUES")
  LEGION_PROOF_CANARY=legion-proof-canary-$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
  export LEGION_PROOF_CANARY
  printf '%s\n' "$LEGION_PROOF_CANARY" >> "$SECRET_VALUES"
  for key in $SYNTHETIC_KEYS; do
    value=legion-proof-synthetic-$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
    export "$key=$value"
    printf '%s\n' "$value" >> "$SECRET_VALUES"
  done
}

canary_stop() {
  local key
  unset LEGION_PROOF_CANARY
  for key in $SYNTHETIC_KEYS; do unset "$key"; done
  rm -f "$SECRET_VALUES"
}

# count_files <list> <directory...>: how many files under the directories hold a synthetic
# value; their paths, never the values, go to the list.
count_files() {
  local list=$1 found
  shift
  found=$(grep -r -l -F -f "$SECRET_VALUES" "$@" 2> /dev/null)
  if [ -n "$found" ]; then printf '%s\n' "$found" >> "$list"; fi
  if [ -n "$found" ]; then printf '%s\n' "$found" | wc -l | tr -d ' '; else echo 0; fi
}

# inspect_secrets <case> <present|absent> <root> <invocation-dir...>
inspect_secrets() {
  local name=$1 want=$2 root=$3 dir ob invocation n ok=false command_line=false
  local exec_hits=0 canary_hits=0 event_hits=0 command_line_hits=0 log_files=0 output_files=0 repository_files=0 keys
  local split=$WORK/bep-split.json
  local command_line_events='["started", "unstructuredCommandLine", "structuredCommandLine", "optionsParsed"]'
  shift 3
  dir=$(case_dir "$name")
  ob=$(output_base "$root")
  : > "$dir/credential-keys.txt"
  : > "$dir/files-holding-a-value.txt"
  for invocation in "$@"; do
    if [ -f "$invocation/exec.json" ]; then
      n=$(grep -c -F -f "$SECRET_VALUES" "$invocation/exec.json")
      exec_hits=$((exec_hits + n))
      n=$(grep -c -F -e "$LEGION_PROOF_CANARY" "$invocation/exec.json")
      canary_hits=$((canary_hits + n))
      jq -r '.environmentVariables[]?.name' "$invocation/exec.json" 2> /dev/null | grep -E "$CREDENTIAL_KEY_PATTERN" >> "$dir/credential-keys.txt"
    fi
    if [ -f "$invocation/bep.json" ]; then
      jq -c --argjson c "$command_line_events" 'select((.id | keys[0]) as $k | $c | index($k) | not)' "$invocation/bep.json" > "$split"
      n=$(grep -c -F -f "$SECRET_VALUES" "$split")
      event_hits=$((event_hits + n))
      jq -c --argjson c "$command_line_events" 'select((.id | keys[0]) as $k | $c | index($k))' "$invocation/bep.json" > "$split"
      n=$(grep -c -F -f "$SECRET_VALUES" "$split")
      command_line_hits=$((command_line_hits + n))
      rm -f "$split"
    fi
    if [ -d "$invocation/testlogs" ]; then
      n=$(count_files "$dir/files-holding-a-value.txt" "$invocation/testlogs")
      log_files=$((log_files + n))
    fi
  done
  if [ -n "$ob" ] && [ -d "$ob/execroot/_main/bazel-out" ]; then
    output_files=$(count_files "$dir/files-holding-a-value.txt" "$ob/execroot/_main/bazel-out")
  fi
  if [ -n "$ob" ] && [ -d "$ob/external" ]; then
    repository_files=$(count_files "$dir/files-holding-a-value.txt" "$ob/external")
  fi
  sort -u -o "$dir/credential-keys.txt" "$dir/credential-keys.txt"
  keys=$(jq -R . < "$dir/credential-keys.txt" | jq -cs .)
  if [ "$want" = present ]; then
    if [ "$canary_hits" -gt 0 ]; then ok=true; fi
  elif [ "$exec_hits" -eq 0 ] && [ "$event_hits" -eq 0 ] && [ "$log_files" -eq 0 ] && [ "$output_files" -eq 0 ] &&
    [ "$repository_files" -eq 0 ] && [ "$keys" = '[]' ]; then
    ok=true
  fi
  jq -n --argjson exec "$exec_hits" --argjson canary "$canary_hits" --argjson events "$event_hits" \
    --argjson command_line "$command_line_hits" --argjson logs "$log_files" --argjson outputs "$output_files" \
    --argjson repositories "$repository_files" --argjson keys "$keys" --arg base "$ob" '{
      execution_log_lines_with_a_value: $exec, execution_log_lines_with_the_canary: $canary,
      build_event_lines_with_a_value: $events, command_line_event_lines_with_a_value: $command_line,
      test_log_files_with_a_value: $logs, output_tree_files_with_a_value: $outputs,
      repository_files_with_a_value: $repositories, credential_keys_in_action_environments: $keys,
      output_base: $base}' > "$dir/inspection.json"
  set_command grep -c -F -f "<synthetic values>" "<execution logs, build events, test logs, bazel-out, external>"
  if [ "$want" = present ]; then
    emit_case "$name" null "the exposed canary in the execution log's action environment" - "$ok" "$ok" 0 \
      "$dir/inspection.json" "$(jq -c . "$dir/inspection.json")"
  else
    emit_case "$name" null "no synthetic value in any surface and no credential variable in any action environment" - \
      "$ok" "$ok" 0 "$dir/inspection.json" "$(jq -c . "$dir/inspection.json")"
  fi
  if [ "$command_line_hits" -gt 0 ]; then command_line=true; fi
  emit_case "$name:bep-command-line" null "recorded only: the client's own command line and environment events" - \
    "$command_line" true 0 "$dir/inspection.json"
}

record_identity
catalog_case
run_case userns-allowed pass - 120 bash -c \
  'sudo -n sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 || true; unshare --user --map-root-user --net -- ip link set lo up'

# 1. The fill.
FILL=$WORK/roots/fill
FACTS=$WORK/facts
bazel_server on
proxy_start
klog_start
collect_case fill-collect "$FILL" "$FACTS"
run_eight fill PASSED "$FILL" "$FACTS" "$DISK"
resolution_cases fill "$FILL"
klog_stop
proxy_stop
derive_hosts "$(output_base "$FILL")"
contacts_case
PRODUCER=$(producer_path "$FILL")
bazel_shutdown "$FILL"
bazel_server off
mkdir -p "$ASIDE"
run_case network-precheck pass - 60 curl -sS -o /dev/null --max-time 30 https://github.com/

# 2. One prepared item removed per control, network denied.
row=$(host_row shellcheck)
digest=$(row_field "$row" digest)
entry=$RC/content_addressable/sha256/$digest
if [ -f "$entry/file" ] && mv "$entry" "$ASIDE/checker-asset"; then
  denied_check nofetch-checker-asset \
    "no source of the row $row of \\.github/ci-tools\\.yaml served the bytes whose sha256 is $digest" \
    "$FACTS" //.github/scripts:shellcheck_check
  rm -rf "$entry"
  mv "$ASIDE/checker-asset" "$entry"
  digest_case nofetch-checker-asset:restored "$entry/file" "$digest"
else
  emit_check nofetch-checker-asset false "the fill's ShellCheck asset to remove" '{"reason":"not in the repository cache"}' ls "$entry/file"
fi

if [ -n "$(ls -A "$BUN_CACHE" 2> /dev/null)" ] && mv "$BUN_CACHE" "$ASIDE/bun-cache"; then
  denied_check nofetch-bun-tree 'bun install failed' "$FACTS" //.github/scripts:biome_tree_check
  rm -rf "$BUN_CACHE"
  mv "$ASIDE/bun-cache" "$BUN_CACHE"
  nonempty_case nofetch-bun-tree:restored "$BUN_CACHE"
else
  emit_check nofetch-bun-tree false "the fill's Bun install cache to remove" '{"reason":"empty or absent"}' ls -A "$BUN_CACHE"
fi

# Bazel keeps a contents cache entry as <dir> beside <dir>.recorded_inputs; _trash holds the
# entries it is deleting.
find "$RCC" -path "$RCC/_trash" -prune -o -name gomodcache.tar.gz -type f -print > "$WORK/go-modules-found.txt" 2> /dev/null
: > "$WORK/go-modules-aside.tsv"
moved=0
while IFS= read -r module; do
  for path in "$(dirname "$module")" "$(dirname "$module")".*; do
    [ -e "$path" ] || continue
    moved=$((moved + 1))
    if mv "$path" "$ASIDE/go-modules-$moved"; then printf '%s\t%s\n' "$path" "$ASIDE/go-modules-$moved" >> "$WORK/go-modules-aside.tsv"; fi
  done
done < "$WORK/go-modules-found.txt"
cp "$WORK/go-modules-aside.tsv" "$(case_dir nofetch-go-modules)/moved-aside.tsv"
if [ -s "$WORK/go-modules-aside.tsv" ]; then
  denied_check nofetch-go-modules 'frozen Go preparation: go mod download' "$FACTS" //.github/scripts:dispatch_envoy_boundary
  while IFS="$(printf '\t')" read -r path aside; do
    rm -rf "$path"
    mv "$aside" "$path"
  done < "$WORK/go-modules-aside.tsv"
  restored=true
  while IFS="$(printf '\t')" read -r path aside; do [ -e "$path" ] || restored=false; done < "$WORK/go-modules-aside.tsv"
  emit_check nofetch-go-modules:restored "$restored" "go_modules' repository contents cache entry back" null \
    cat "$WORK/go-modules-aside.tsv"
else
  emit_check nofetch-go-modules false "go_modules' entry in the repository contents cache" '{"reason":"no gomodcache.tar.gz under the repository contents cache"}' \
    find "$RCC" -name gomodcache.tar.gz
fi

missing=$(jq -r '[.files[] | select((.purposes | index("census")) and (.path | startswith("sources/") | not)) | .path][0] // empty' \
  "$FACTS/inputs.json" 2> /dev/null)
if [ -n "$missing" ] && cp -al "$FACTS" "$WORK/facts-missing-file" && rm -f "$WORK/facts-missing-file/$missing"; then
  denied_check nofetch-facts-missing-file "declared input is absent: $(ere_escape "$missing")" "$WORK/facts-missing-file" \
    //.github/scripts:quality_class_check
else
  emit_check nofetch-facts-missing-file false "a declared census fact to remove" '{"reason":"no inputs.json census entry"}' \
    jq .files "$FACTS/inputs.json"
fi

# B absent: a clone of H one commit deep, whose collection must refuse B, and then the check
# whose facts directory that refusal never made.
shallow=$WORK/shallow
git branch -f proof-carrier-head "$HEAD_SHA" > /dev/null 2>&1
git clone -q --depth 1 --no-tags --branch proof-carrier-head "file://$WS" "$shallow" > /dev/null 2>&1
precondition=false
if [ -n "$PRODUCER" ] && [ "$(git -C "$shallow" rev-parse HEAD 2> /dev/null)" = "$HEAD_SHA" ] &&
  ! git -C "$shallow" cat-file -e "$BASE_SHA^{commit}" 2> /dev/null; then
  precondition=true
fi
emit_check nofetch-base-object:precondition "$precondition" "a built producer, and a clone holding H but not B" \
  "$(jq -cn --arg p "$PRODUCER" '{producer: $p}')" git -C "$shallow" cat-file -e "$BASE_SHA^{commit}"
deny_network
run_case nofetch-base-object exit:2 "census B object \"$(ere_escape "$BASE_SHA")\" is not prepared" 600 \
  env -u BUILD_WORKSPACE_DIRECTORY bash -c 'cd "$1" && shift && exec "$@"' proof-cd "$shallow" \
  "$PRODUCER" collect --head "$HEAD_SHA" --base "$BASE_SHA" --event local \
  --mode-helper "$WS/.github/scripts/dispatch-modules-mode.sh" --out "$WORK/facts-no-base"
allow_network
denied_check nofetch-facts-absent 'committed lint facts directory is absent' "$WORK/facts-no-base" \
  //.github/scripts:quality_class_check

# 3. Corrupt cached bytes, network denied, then an invalid frozen lock entry, online.
file=$entry/file
if [ -f "$file" ] && cp -p "$file" "$ASIDE/checker-asset.file" && chmod u+w "$file"; then
  printf 'INFRA-8352 proof carrier: not the bytes whose sha256 is %s\n' "$digest" > "$file"
  denied_check corrupt-checker-asset \
    "does not match expected|Please delete the directory|no source of the row $row of \\.github/ci-tools\\.yaml served" \
    "$FACTS" //.github/scripts:shellcheck_check
  mkdir -p "$entry"
  rm -f "$file"
  cp -p "$ASIDE/checker-asset.file" "$file"
  digest_case corrupt-checker-asset:restored "$file" "$digest"
else
  emit_check corrupt-checker-asset false "the fill's ShellCheck asset to corrupt" '{"reason":"not in the repository cache"}' ls "$file"
fi

rules_go=$(sed -n 's/^bazel_dep(name = "rules_go", version = "\([^"]*\)").*/\1/p' MODULE.bazel)
url=https://bcr.bazel.build/modules/rules_go/$rules_go/MODULE.bazel
hash=$(jq -r --arg u "$url" '.registryFileHashes[$u] // empty' MODULE.bazel.lock)
cp -p MODULE.bazel.lock "$WORK/MODULE.bazel.lock.orig"
lock_dir=$(case_dir invalid-lock-entry)
if [ -n "$hash" ] && replace_text_once MODULE.bazel.lock "\"$url\": \"$hash\"" "\"$url\": \"$(flip_hex "$hash" first)\"" 2> "$lock_dir/edit.log"; then
  git diff -- MODULE.bazel.lock > "$lock_dir/edit.diff"
  check_case invalid-lock-entry fail "$(ere_escape "$url") && [Cc]hecksum" "$WORK/roots/invalid-lock-entry" \
    "$(config_of //:check_tool_pins)" "$FACTS" "$DISK" -- //:check_tool_pins
  rm_root "$WORK/roots/invalid-lock-entry"
else
  emit_check invalid-lock-entry false "a registry file hash of rules_go $rules_go in MODULE.bazel.lock" \
    '{"reason":"no such registryFileHashes entry"}' jq .registryFileHashes MODULE.bazel.lock
fi
cp -p "$WORK/MODULE.bazel.lock.orig" MODULE.bazel.lock
restored=false
if git diff --quiet -- MODULE.bazel.lock; then restored=true; fi
emit_check invalid-lock-entry:restored "$restored" "MODULE.bazel.lock as H holds it" null git diff --exit-code -- MODULE.bazel.lock

# 4. The canary exposure control.
canary_start
EXPOSED=$WORK/roots/canary-exposed
deny_network
check_case canary-exposed pass - "$EXPOSED" "$(config_of //.github/scripts:gofmt_check)" "$FACTS" "$DISK" \
  --test_env=LEGION_PROOF_CANARY -- //.github/scripts:gofmt_check
allow_network
inspect_secrets canary-exposed-detected present "$EXPOSED" "$(case_dir canary-exposed)"
rm_root "$EXPOSED"

# 5. The complete prepared population, network denied, every action executed: the unexposed
# canary run as well.
POPULATION=$WORK/roots/population
deny_network
run_eight population EXECUTED "$POPULATION" "$FACTS" ""
allow_network
boundary=$(first_match "$(case_dir population-lint-base)/testlogs/$(safe_name //.github/scripts:dispatch_envoy_boundary)/test.log" \
  "$(case_dir population-lint)/testlogs/$(safe_name //.github/scripts:dispatch_envoy_boundary)/test.log")
log_case population-boundary-parts \
  'dispatch-modules check: exit 0 && dispatch-modules prove: exit 0 && dispatch-modules patterns: exit 0 && golangci-lint boundaries: exit 0' \
  "${boundary:-$(case_dir population-lint-base)/testlogs/missing}"
inspect_secrets canary-unexposed-absent absent "$POPULATION" "$(case_dir population-lint)" "$(case_dir population-lint-base)"
canary_stop

worktree_case
proof_finish
