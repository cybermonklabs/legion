#!/usr/bin/env bash
# Each sudo command's redirect writes a file of the runner's own user, which the shell opens.
# shellcheck disable=SC2024
# The isolation job of the INFRA-8352 proof carrier (.github/workflows/ci.yaml), on ubuntu-24.04.
#   host  Before setup-bazel, as platform.sh's.
#   run   After it:
#         1. Fill: H's lint facts, the eight native checks and the four checkers' resolution
#            online, through ci-fault-proxy.py as a logging proxy, with the kernel logging every
#            other new connection of this uid. api.github.com in a proxy or downloader host, or
#            one of its resolved addresses among the kernel's direct destinations, is a finding;
#            an observation whose logging, counters, build events or DNS samples are incomplete
#            proves nothing.
#         2. Network denied (a fresh --batch Bazel and output root each, in a user and network
#            namespace with only loopback, proven by failing curls first), one prepared item
#            removed per control: the host's ShellCheck asset in the repository cache, Bun's
#            install cache, go_modules' entry in the repository contents cache, a declared
#            facts file, and B (a clone without it, then the facts directory that never came).
#            Each must fail naming its cause.
#         3. Corrupt bytes of that ShellCheck asset, network denied, and a wrong hash of one
#            registry file in MODULE.bazel.lock, online: each must be refused.
#         4. The synthetic canary in the step's environment, with synthetic values of the cache
#            transport's credential variables: exposed to one test with --test_env, the
#            inspection must find both its value and its key in an executed receipt spawn's
#            environment.
#         5. The complete prepared population network-denied, no disk or remote cache: it must
#            pass with every checker build action and every test executed, the boundary's check,
#            prove, patterns and golangci-lint parts among them. It is also the unexposed canary
#            run: given complete native evidence for all eight labels, the inspection of its
#            execution logs, build events, test logs, output tree and repositories must find no
#            synthetic value and no credential variable in any action's environment.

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
  PROXY_OBSERVED=false
  if kill -0 "$PROXY_PID" 2> /dev/null && [ -s "$PROXY_LOG" ]; then PROXY_OBSERVED=true; fi
  unset HTTPS_PROXY HTTP_PROXY https_proxy http_proxy NO_PROXY no_proxy
  sudo -n kill -TERM "$PROXY_PID" 2> /dev/null
  wait "$PROXY_PID" 2> /dev/null
}

# Unique prefix and exact packet/log counts expose missing/rate-limited kernel
# records. A direct synthetic endpoint is a detection control, never the API.
KLOG_PREFIX="legion-pf-$$ "
KLOG_RULE=(-p tcp -m owner --uid-owner "$PROOF_UID" -m conntrack --ctstate NEW ! -o lo -j LOG --log-prefix "$KLOG_PREFIX" --log-uid)
KLOG=
KLOG_ACTIVE=true
KLOG_READ=false
API_DNS_OK=true

api_addresses() {
  python3 -c 'import ipaddress,socket
answers = {ipaddress.ip_address(a[4][0]) for a in socket.getaddrinfo("api.github.com", 443, type=socket.SOCK_STREAM)}
if not answers:
    raise SystemExit("api.github.com had no address")
for a in sorted(answers, key=lambda a:(a.version,int(a))):
    print(str(a.version) + "\t" + str(a))'
}

klog_control() {
  local phase=$1 address=1.1.1.1
  if [ "$phase" = after ]; then address=1.0.0.1; fi
  # Even a TLS refusal can produce observable SYN packets; curl success is not
  # the logging verdict. Before/after calibration plus counter equality is.
  curl --noproxy '*' --ipv4 -sS -o /dev/null --connect-timeout 5 --max-time 10 "https://$address/" \
    > "$(case_dir fill-contacts)/kernel-control-$phase.log" 2>&1
}

klog_start() {
  local dir
  dir=$(case_dir fill-contacts)
  api_addresses > "$dir/api-addresses-before.tsv" 2> "$dir/api-dns-before.log" || API_DNS_OK=false
  if sudo -n iptables -w -I OUTPUT 1 "${KLOG_RULE[@]}" > "$dir/iptables4-install.log" 2>&1; then KLOG="$KLOG 4"; fi
  if sudo -n ip6tables -w -I OUTPUT 1 "${KLOG_RULE[@]}" > "$dir/iptables6-install.log" 2>&1; then KLOG="$KLOG 6"; fi
  klog_control before
}

klog_stop() {
  local dir
  dir=$(case_dir fill-contacts)
  klog_control after
  api_addresses > "$dir/api-addresses-after.tsv" 2> "$dir/api-dns-after.log" || API_DNS_OK=false
  case $KLOG in
    *4*)
      sudo -n iptables -w -C OUTPUT "${KLOG_RULE[@]}" || KLOG_ACTIVE=false
      sudo -n iptables -w -L OUTPUT -v -n -x > "$dir/iptables4-counters.txt" || KLOG_ACTIVE=false
      sudo -n iptables -w -D OUTPUT "${KLOG_RULE[@]}" || KLOG_ACTIVE=false
      ;;
  esac
  case $KLOG in
    *6*)
      sudo -n ip6tables -w -C OUTPUT "${KLOG_RULE[@]}" || KLOG_ACTIVE=false
      sudo -n ip6tables -w -L OUTPUT -v -n -x > "$dir/iptables6-counters.txt" || KLOG_ACTIVE=false
      sudo -n ip6tables -w -D OUTPUT "${KLOG_RULE[@]}" || KLOG_ACTIVE=false
      ;;
  esac
  if sudo -n dmesg > "$WORK/kernel.raw" 2> "$dir/kernel-read.log"; then KLOG_READ=true; fi
  grep -F "$KLOG_PREFIX" "$WORK/kernel.raw" > "$dir/kernel-connections.log"
  rm -f "$WORK/kernel.raw"
  echo "kernel connection logging for IP versions:${KLOG:- none}" > "$dir/kernel-log-families.txt"
}

# contacts_case: every host the fill reached, through the proxy, Bazel's downloader (its build
# events) or directly (the kernel log, by address); none may be api.github.com.
contacts_case() {
  local dir found=false ok=false invocation host evidence_valid=true kernel='{"complete":false}' file
  dir=$(case_dir fill-contacts)
  sed -n -E -e 's/^ci-fault-proxy: [^ ]+ CONNECT ([^ :]+):[0-9]+.*/\1/p' \
    -e 's/^ci-fault-proxy: [^ ]+ [A-Z]+ http:\/\/([^\/: ]+).*/\1/p' "$PROXY_LOG" |
    sort | uniq -c | sort -rn > "$dir/proxy-hosts.txt"
  : > "$dir/bep-fetches.tsv"
  for invocation in fill-collect fill-lint fill-lint-base fill-resolution-build; do
    file=$(case_dir "$invocation")/bep.json
    if ! jq -es 'any(.[]; .lastMessage? == true) and
      any(.[]; .finished.overallSuccess? == true)' "$file" > /dev/null 2>&1; then evidence_valid=false; fi
    jq -r 'select(.id.fetch) | [.id.fetch.url, (.fetch.success // false | tostring)] | @tsv' \
      "$file" >> "$dir/bep-fetches.tsv" 2> /dev/null || evidence_valid=false
  done
  for invocation in fill-lint fill-lint-base; do
    file=$(case_dir "$invocation")/aquery.bep.json
    if ! jq -es 'any(.[]; .lastMessage? == true) and
      any(.[]; .finished.overallSuccess? == true)' "$file" > /dev/null 2>&1; then evidence_valid=false; fi
    jq -r 'select(.id.fetch) | [.id.fetch.url, (.fetch.success // false | tostring)] | @tsv' \
      "$file" >> "$dir/bep-fetches.tsv" 2> /dev/null || evidence_valid=false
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
  if python3 - "$dir" "$KLOG_PREFIX" "$KLOG" > "$dir/kernel-judgment.json" <<'PY'
import collections
import ipaddress
import json
import pathlib
import re
import sys

root, prefix, installed = pathlib.Path(sys.argv[1]), sys.argv[2], sys.argv[3].split()
before = {ipaddress.ip_address(line.split()[1]) for line in (root / "api-addresses-before.tsv").read_text().splitlines()}
after = {ipaddress.ip_address(line.split()[1]) for line in (root / "api-addresses-after.tsv").read_text().splitlines()}
# The third sample: getent's answers for the denied hosts, taken after the fill.
sampled = {ipaddress.ip_address(line.split("\t")[0]) for line in (root / "denied-host-addresses.tsv").read_text().splitlines()
           if line.split("\t")[1:] == ["api.github.com"]}
addresses = before | after | sampled
records = []
for line in (root / "kernel-connections.log").read_text().splitlines():
    match = re.search(r"\bDST=(\S+).*?\bDPT=(\d+)", line)
    if not match:
        raise ValueError("unparseable kernel connection record")
    records.append((ipaddress.ip_address(match[1]), int(match[2])))
counts = collections.Counter(str(a.version) for a, _ in records)
counters = {}
for family in installed:
    rows = [line.split()[0] for line in (root / ("iptables" + family + "-counters.txt")).read_text().splitlines() if prefix in line]
    if len(rows) != 1:
        raise ValueError("missing/ambiguous kernel rule counter")
    counters[family] = int(rows[0])
required = {"4"} | {str(a.version) for a in addresses}
hits = sorted({str(a) for a, _ in records if a in addresses})
calibration = {ip: sum(str(a) == ip and p == 443 for a, p in records) for ip in ("1.1.1.1", "1.0.0.1")}
complete = bool(before and after) and required <= set(installed) and all(calibration.values())
complete = complete and all(counts[f] == n for f, n in counters.items())
print(json.dumps({"complete": complete, "api_destinations": hits, "rule_packet_counts": counters,
                  "logged_packet_counts": dict(counts), "calibration_packets": calibration,
                  "api_addresses": sorted(str(a) for a in addresses)}))
PY
  then kernel=$(cat "$dir/kernel-judgment.json"); else evidence_valid=false; fi
  if grep -q -x -F api.github.com "$dir/hosts.txt" ||
    printf '%s' "$kernel" | jq -e '.api_destinations | length > 0' > /dev/null; then found=true; fi
  if [ "$found" = false ] && [ "$evidence_valid" = true ] && [ "${PROXY_OBSERVED:-false}" = true ] &&
    [ "$KLOG_ACTIVE" = true ] && [ "$KLOG_READ" = true ] && [ "$API_DNS_OK" = true ] &&
    printf '%s' "$kernel" | jq -e '.complete == true' > /dev/null; then ok=true; fi
  set_command python3 "<compare normalized kernel destinations with before/after api.github.com addresses and packet counters>"
  emit_case fill-no-github-api null "complete proxy/BEP/kernel observation, with no API host or resolved API destination" \
    'api\.github\.com' "$found" "$ok" 0 "$dir/kernel-judgment.json" \
    "$(printf '%s' "$kernel" | jq -c --argjson events "$evidence_valid" \
      --argjson dns "$API_DNS_OK" --argjson active "$KLOG_ACTIVE" --argjson readable "$KLOG_READ" \
      '. + {build_events_complete: $events, dns_complete: $dns, rules_active: $active, kernel_readable: $readable}')"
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
  local list=$1 found status
  shift
  found=$(grep -r -l -F -f "$SECRET_VALUES" "$@" 2> /dev/null)
  status=$?
  if [ -n "$found" ]; then printf '%s\n' "$found" >> "$list"; fi
  if [ -n "$found" ]; then printf '%s\n' "$found" | wc -l | tr -d ' '; else echo 0; fi
  [ "$status" -le 1 ]
}

# inspect_secrets <case> <present|absent> <root> <invocation-dir...>
inspect_secrets() {
  local name=$1 want=$2 root=$3 dir ob invocation n label matches evidence ok=false command_line=false complete=true
  local exec_hits=0 canary_hits=0 checker_canary=0 receipt_canary=0 event_hits=0 command_line_hits=0
  local log_files=0 output_files=0 repository_files=0 keys
  local split=$WORK/bep-split.json
  local command_line_events='["started", "unstructuredCommandLine", "structuredCommandLine", "optionsParsed"]'
  shift 3
  dir=$(case_dir "$name")
  ob=$(output_base "$root")
  : > "$dir/credential-keys.txt"
  : > "$dir/files-holding-a-value.txt"
  if [ "$#" -eq 0 ] || [ ! -s "$SECRET_VALUES" ] || [ -z "$LEGION_PROOF_CANARY" ]; then complete=false; fi
  for invocation in "$@"; do
    if [ -s "$invocation/exec.json" ] && jq -es '
      length > 0 and all(.[]; type == "object" and (.environmentVariables | type) == "array")
    ' "$invocation/exec.json" > /dev/null 2>&1; then
      n=$(grep -c -F -f "$SECRET_VALUES" "$invocation/exec.json")
      exec_hits=$((exec_hits + n))
      n=$(jq -s --arg c "$LEGION_PROOF_CANARY" '
        [.[] | select(any(.environmentVariables[]?; .name == "LEGION_PROOF_CANARY" and .value == $c))] | length
      ' "$invocation/exec.json")
      canary_hits=$((canary_hits + n))
      n=$(jq -s --arg c "$LEGION_PROOF_CANARY" '
        [.[] | select(.mnemonic != "TestRunner")
         | select(any(.environmentVariables[]?; .name == "LEGION_PROOF_CANARY" and .value == $c))] | length
      ' "$invocation/exec.json")
      checker_canary=$((checker_canary + n))
      n=$(jq -s --arg c "$LEGION_PROOF_CANARY" '
        [.[] | select(.mnemonic == "TestRunner" and .cacheHit == false and .exitCode == 0 and (.status // "") == "")
         | select(any(.listedOutputs[]?; endswith("/test.exited_prematurely")))
         | select(any(.environmentVariables[]?; .name == "LEGION_PROOF_CANARY" and .value == $c))] | length
      ' "$invocation/exec.json")
      receipt_canary=$((receipt_canary + n))
      jq -r '.environmentVariables[]?.name' "$invocation/exec.json" |
        grep -E "$CREDENTIAL_KEY_PATTERN" >> "$dir/credential-keys.txt"
    else
      complete=false
    fi
    if [ -s "$invocation/bep.json" ] && jq -es '
      any(.[]; .finished.overallSuccess? == true and .finished.exitCode.name? == "SUCCESS")
      and any(.[]; .lastMessage? == true)' "$invocation/bep.json" > /dev/null 2>&1; then
      jq -c --argjson c "$command_line_events" 'select((.id | keys[0]) as $k | $c | index($k) | not)' \
        "$invocation/bep.json" > "$split" || complete=false
      n=$(grep -c -F -f "$SECRET_VALUES" "$split")
      event_hits=$((event_hits + n))
      jq -c --argjson c "$command_line_events" 'select((.id | keys[0]) as $k | $c | index($k))' \
        "$invocation/bep.json" > "$split" || complete=false
      n=$(grep -c -F -f "$SECRET_VALUES" "$split")
      command_line_hits=$((command_line_hits + n))
      rm -f "$split"
    else
      complete=false
    fi
    if ! jq -es --arg n "$(basename "$invocation")" \
      'any(.[]; .case == $n and .ok == true and .exit == 0 and .detail.terminal == true)' \
      "$RESULTS_FILE" > /dev/null 2>&1; then complete=false; fi
    if [ -d "$invocation/testlogs" ]; then
      n=$(count_files "$dir/files-holding-a-value.txt" "$invocation/testlogs") || complete=false
      log_files=$((log_files + n))
    else
      complete=false
    fi
  done
  # Every one of the eight labels needs its own checker build actions, successful
  # executed receipt and test.log. An empty/failed/cached-only population proves nothing.
  if [ "$want" = absent ]; then
    for label in "${EIGHT_TARGETS[@]}"; do
      matches=0
      for invocation in "$@"; do
        if jq -e --arg l "$label" 'any(.[]; .label == $l)' "$invocation/expected-actions.json" > /dev/null 2>&1; then
          matches=$((matches + 1))
          evidence=$(native_label_evidence "$invocation" "$label")
          printf '%s\n' "$evidence" > "$dir/native-$(safe_name "$label").json"
          printf '%s' "$evidence" | jq -e '.ok == true' > /dev/null 2>&1 || complete=false
        fi
      done
      if [ "$matches" -ne 1 ]; then complete=false; fi
    done
  fi
  if [ -n "$ob" ] && [ -d "$ob/execroot/_main/bazel-out" ]; then
    output_files=$(count_files "$dir/files-holding-a-value.txt" "$ob/execroot/_main/bazel-out") || complete=false
  else
    complete=false
  fi
  if [ -n "$ob" ] && [ -d "$ob/external" ]; then
    repository_files=$(count_files "$dir/files-holding-a-value.txt" "$ob/external") || complete=false
  else
    complete=false
  fi
  sort -u -o "$dir/credential-keys.txt" "$dir/credential-keys.txt"
  keys=$(jq -R . < "$dir/credential-keys.txt" | jq -cs .)
  if [ "$want" = present ]; then
    if [ "$complete" = true ] && [ "$receipt_canary" -gt 0 ] &&
      grep -q -x -F LEGION_PROOF_CANARY "$dir/credential-keys.txt"; then ok=true; fi
  elif [ "$complete" = true ] && [ "$exec_hits" -eq 0 ] && [ "$event_hits" -eq 0 ] &&
    [ "$log_files" -eq 0 ] && [ "$output_files" -eq 0 ] && [ "$repository_files" -eq 0 ] && [ "$keys" = '[]' ]; then
    ok=true
  fi
  jq -n --argjson exec "$exec_hits" --argjson canary "$canary_hits" --argjson events "$event_hits" \
    --argjson checker "$checker_canary" --argjson receipt "$receipt_canary" --argjson complete "$complete" \
    --argjson command_line "$command_line_hits" --argjson logs "$log_files" --argjson outputs "$output_files" \
    --argjson repositories "$repository_files" --argjson keys "$keys" --arg base "$ob" '{
      evidence_complete: $complete, execution_log_lines_with_a_value: $exec, spawn_environments_with_the_canary: $canary,
      checker_spawn_environments_with_the_canary: $checker, receipt_spawn_environments_with_the_canary: $receipt,
      build_event_lines_with_a_value: $events, command_line_event_lines_with_a_value: $command_line,
      test_log_files_with_a_value: $logs, output_tree_files_with_a_value: $outputs,
      repository_files_with_a_value: $repositories, credential_keys_in_action_environments: $keys,
      output_base: $base}' > "$dir/inspection.json"
  set_command jq "<spawn environment key/value pairs and complete native evidence; synthetic values only>"
  if [ "$want" = present ]; then
    emit_case "$name" null "the canary value AND key in a successful executed receipt spawn environment, not the client command line" \
      - "$ok" "$ok" 0 "$dir/inspection.json" "$(jq -c . "$dir/inspection.json")"
  else
    emit_case "$name" null "complete executed eight-label evidence, no synthetic value and no credential key in any action environment" \
      - "$ok" "$ok" 0 "$dir/inspection.json" "$(jq -c . "$dir/inspection.json")"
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
resolution_cases fill "$FILL" "$DISK"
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
  --nocache_test_results --test_env=LEGION_PROOF_CANARY -- //.github/scripts:gofmt_check
allow_network
target_cases canary-exposed "$(case_dir canary-exposed)" EXECUTED //.github/scripts:gofmt_check
inspect_secrets canary-exposed-detected present "$EXPOSED" "$(case_dir canary-exposed)"
rm_root "$EXPOSED"

# 5. The complete prepared population, network denied, every action executed: the unexposed
# canary run as well.
POPULATION=$WORK/roots/population
deny_network
run_eight population EXECUTED "$POPULATION" "$FACTS" "" \
  --remote_cache= --noremote_accept_cached --nocache_test_results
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
