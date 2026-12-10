#!/usr/bin/env bash
# Each sudo command's redirect writes a file of the runner's own user, which the shell opens.
# shellcheck disable=SC2024
# The isolation job of the INFRA-8352 proof carrier (.github/workflows/ci.yaml), on ubuntu-24.04.
#   host  Before setup-bazel, as platform.sh's.
#   run   After it:
#         1. Fill: H's lint facts, the eight native checks and the four checkers' resolution
#            online, through ci-fault-proxy.py as a logging proxy, run in a cgroup v2 group of
#            the fill's own, whose every new non-loopback flow the kernel logs; the runner's
#            background traffic and the proxy's are outside that group. First a proxy that ended
#            before its observation must not count as observed. api.github.com in a proxy or
#            downloader host, or one of its resolved addresses among the fill's direct
#            destinations, is a finding, and so is any direct flow of the fill no sampled
#            declared host's address accounts for: getent's answers after the fill, and the
#            resolver answers systemd-resolved gave during it for lookups of declared hosts. An
#            observation whose proxy, logging, counters, calibration, outside control, build
#            events, DNS samples, resolver capture or cgroup membership are incomplete proves
#            nothing.
#         2. Network denied (a fresh --batch Bazel and output root each, in a user and network
#            namespace with only loopback, proven by failing curls first), one prepared item
#            removed per control: the host's ShellCheck asset in the repository cache, Bun's
#            install cache, go_modules' entry in the repository contents cache, a declared
#            facts file, and B (a clone without it, then the facts directory that never came).
#            Each must fail naming its cause.
#         3. Corrupt bytes of that ShellCheck asset, network denied, and a wrong hash of one
#            registry file in MODULE.bazel.lock, online: each must be refused.
#         4. The synthetic canary in the step's environment, with synthetic values of the cache
#            transport's credential variables. First a synthetic value in a complete failed
#            build's stream and in a cut stream must be counted. Then, exposed to one test with
#            --test_env, the inspection must find both the canary's value and its key in an
#            executed receipt spawn's environment.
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
SYNTHETIC_KEYS="AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN LEGION_CACHE_BUCKET LEGION_CACHE_REGION LEGION_CACHE_READER_ROLE"

config_of() { if catalog_has lint "$1"; then echo lint; else echo lint-base; fi; }

# The logging proxy: ci-fault-proxy.py in recover mode with no recovery window passes every
# request on and logs each one ("pass CONNECT <host>:<port>"). It runs as nobody and is started
# before the shell enters the fill's cgroup, so the kernel log of that cgroup below holds only
# the fill's clients that bypass it.
# proxy_launch <log>: the proxy, logging into <log>, a file of this uid that this shell opens and
# hands it as its output; PROXY_PID is its sudo, and PROXY_PORT stays empty if it never listened.
# The proxy writes its port file before the log line that names its pid, so both are awaited.
proxy_launch() {
  local dir tries=0
  dir=$(mktemp -d /tmp/legion-proof-proxy.XXXXXX)
  chmod 0777 "$dir"
  cp .github/scripts/ci-fault-proxy.py "$dir/ci-fault-proxy.py"
  chmod 0644 "$dir/ci-fault-proxy.py"
  set_command sudo -n -u nobody python3 "$dir/ci-fault-proxy.py" --mode recover --recover-after 0 --port 0 --port-file "$dir/port"
  exec 3> "$1"
  sudo -n -u nobody python3 "$dir/ci-fault-proxy.py" --mode recover --recover-after 0 --port 0 \
    --port-file "$dir/port" >&3 2>&3 < /dev/null &
  PROXY_PID=$!
  exec 3>&-
  while { [ ! -s "$dir/port" ] || ! grep -q -E '^ci-fault-proxy: mode=.* pid=[0-9]+$' "$1"; } && [ "$tries" -lt 60 ]; do
    sleep 0.5
    tries=$((tries + 1))
  done
  PROXY_PORT=$(cat "$dir/port" 2> /dev/null)
}

# proxy_control: before the fill's proxy, the same proxy launched, observed while it runs, ended,
# and observed again: proxy_observe sees the running proxy and not the one that ended before it.
# The runner uid's own unprivileged kill -0 of the running sudo is recorded beside them.
proxy_control() {
  local log running ended unprivileged=false ok=false
  log=$(case_dir fill-proxy-control)/proxy.log
  proxy_launch "$log"
  if kill -0 "$PROXY_PID" 2> /dev/null; then unprivileged=true; fi
  proxy_observe "$PROXY_PID" "$log"
  running=$PROXY_OBSERVATION
  sudo -n kill -TERM "$PROXY_PID" 2> /dev/null
  wait "$PROXY_PID" 2> /dev/null
  proxy_observe "$PROXY_PID" "$log"
  ended=$PROXY_OBSERVATION
  if [ -n "$PROXY_PORT" ] && printf '%s' "$running" | jq -e '.observed == true' > /dev/null &&
    printf '%s' "$ended" | jq -e '.observed == false' > /dev/null; then ok=true; fi
  emit_case fill-proxy-control null "the running proxy observed, and the proxy that ended before its observation not observed" - \
    "$ok" "$ok" 0 "$log" "$(jq -cn --argjson running "$running" --argjson ended "$ended" --argjson unprivileged "$unprivileged" \
      '{running: $running, ended: $ended, unprivileged_kill0_of_running_sudo: $unprivileged}')"
}

proxy_start() {
  PROXY_LOG=$(case_dir fill-proxy)/proxy.log
  proxy_launch "$PROXY_LOG"
  if [ -n "$PROXY_PORT" ]; then
    export HTTPS_PROXY=http://127.0.0.1:$PROXY_PORT HTTP_PROXY=http://127.0.0.1:$PROXY_PORT
    export https_proxy=$HTTPS_PROXY http_proxy=$HTTP_PROXY NO_PROXY=localhost,127.0.0.1,::1 no_proxy=localhost,127.0.0.1,::1
    emit_case fill-proxy null "the logging proxy listens" - true true 0 "$PROXY_LOG" "{\"port\":$PROXY_PORT}"
  else
    emit_case fill-proxy null "the logging proxy listens" - false false 0 "$PROXY_LOG"
  fi
}

# proxy_stop: the proxy observed at the end of the fill (PROXY_OBSERVED), then stopped.
proxy_stop() {
  proxy_observe "$PROXY_PID" "$PROXY_LOG"
  unset HTTPS_PROXY HTTP_PROXY https_proxy http_proxy NO_PROXY no_proxy
  sudo -n kill -TERM "$PROXY_PID" 2> /dev/null
  wait "$PROXY_PID" 2> /dev/null
}

# The fill's identity boundary: a cgroup v2 group of its own, which this shell enters for the fill
# alone. Every process the fill starts (each Bazel client and server, each action, each
# calibration curl) inherits it; the runner's own processes, whose cgroup the step's shell keeps,
# and the proxy, started before this shell enters, stay outside it. Each socket carries the
# cgroup of the process that made it, so the kernel's cgroup match logs every new non-loopback
# flow of the fill, of any protocol and uid, and nothing of the runner's background traffic or
# the proxy's. A unique prefix and exact packet/log counts expose missing or rate-limited kernel
# records; the calibration flows from inside and the outside control prove what the rule logs
# and what it does not. A direct synthetic endpoint is a detection control, never the API.
CGROUP_ROOT=/sys/fs/cgroup
FILL_CGROUP=legion-proof-fill-$$
KLOG_PREFIX="legion-pf-$$ "
KLOG_RULE=(-m cgroup --path "$FILL_CGROUP" -m conntrack --ctstate NEW ! -o lo -j LOG --log-prefix "$KLOG_PREFIX" --log-uid)
KLOG=
KLOG_ACTIVE=true
KLOG_READ=false
API_DNS_OK=true
ORIGINAL_CGROUP=
FILL_ENTERED=false
FILL_SERVER_INSIDE=false
FILL_LEFT=false

api_addresses() {
  python3 -c 'import ipaddress,socket
answers = {ipaddress.ip_address(a[4][0]) for a in socket.getaddrinfo("api.github.com", 443, type=socket.SOCK_STREAM)}
if not answers:
    raise SystemExit("api.github.com had no address")
for a in sorted(answers, key=lambda a:(a.version,int(a))):
    print(str(a.version) + "\t" + str(a))'
}

# own_cgroup <pid>: the cgroup v2 path of the process.
own_cgroup() { sed -n 's/^0:://p' "/proc/$1/cgroup" 2> /dev/null; }

# cgroup_move <path>: this shell, and so what it starts from now on, into the cgroup at <path>.
cgroup_move() { sudo -n sh -c 'printf "%s\n" "$1" > "$2/cgroup.procs"' proof-cgroup "$$" "$CGROUP_ROOT$1"; }

# klog_control before|after|outside: a direct flow the judgment knows. before and after run inside
# the fill's cgroup, to 1.1.1.1 and 1.0.0.1 on 443; outside runs before this shell enters it, to
# 1.1.1.1 on 80, and must not be logged. Even a TLS refusal can produce observable SYN packets;
# curl success is not the logging verdict. Calibration plus counter equality is.
klog_control() {
  local url=https://1.1.1.1/
  case $1 in
    after) url=https://1.0.0.1/ ;;
    outside) url=http://1.1.1.1/ ;;
  esac
  curl --noproxy '*' --ipv4 -sS -o /dev/null --connect-timeout 5 --max-time 10 "$url" \
    > "$(case_dir fill-contacts)/kernel-control-$1.log" 2>&1
}

klog_start() {
  local dir
  dir=$(case_dir fill-contacts)
  api_addresses > "$dir/api-addresses-before.tsv" 2> "$dir/api-dns-before.log" || API_DNS_OK=false
  ORIGINAL_CGROUP=$(own_cgroup "$$")
  printf '%s\n' "$ORIGINAL_CGROUP" > "$dir/cgroup-original.txt"
  if sudo -n mkdir "$CGROUP_ROOT/$FILL_CGROUP" > "$dir/cgroup-create.log" 2>&1; then
    if sudo -n iptables -w -I OUTPUT 1 "${KLOG_RULE[@]}" > "$dir/iptables4-install.log" 2>&1; then KLOG="$KLOG 4"; fi
    if sudo -n ip6tables -w -I OUTPUT 1 "${KLOG_RULE[@]}" > "$dir/iptables6-install.log" 2>&1; then KLOG="$KLOG 6"; fi
  fi
  klog_control outside
  if [ -n "$ORIGINAL_CGROUP" ] && cgroup_move "/$FILL_CGROUP" 2> "$dir/cgroup-enter.log" &&
    [ "$(own_cgroup "$$")" = "/$FILL_CGROUP" ]; then FILL_ENTERED=true; fi
  own_cgroup "$$" > "$dir/cgroup-fill.txt"
  klog_control before
}

klog_stop() {
  local dir pid
  dir=$(case_dir fill-contacts)
  klog_control after
  pid=$(cat "$(output_base "$FILL")/server/server.pid.txt" 2> /dev/null)
  if [ -n "$pid" ] && [ "$(own_cgroup "$pid")" = "/$FILL_CGROUP" ]; then FILL_SERVER_INSIDE=true; fi
  printf 'fill Bazel server pid %s, cgroup %s\n' "$pid" "$(own_cgroup "$pid")" > "$dir/cgroup-fill-server.txt"
  while IFS= read -r pid; do
    ps -o pid=,user=,comm= -p "$pid"
  done < "$CGROUP_ROOT/$FILL_CGROUP/cgroup.procs" > "$dir/cgroup-fill-processes.txt" 2>&1
  if [ -n "$ORIGINAL_CGROUP" ] && cgroup_move "$ORIGINAL_CGROUP" 2> "$dir/cgroup-leave.log" &&
    [ "$(own_cgroup "$$")" = "$ORIGINAL_CGROUP" ]; then FILL_LEFT=true; fi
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

# The fill's resolver answers. On ubuntu-24.04 systemd-resolved answers the runner's lookups:
# glibc's NSS and Go's resolver ask it through the 127.0.0.53 stub that /etc/resolv.conf names, or
# through nss-resolve. `resolvectl monitor --json=short` (systemd 252 and later; it needs root, so
# it runs under the runner's passwordless sudo) prints one JSON object for each lookup it
# completes, from its cache or upstream: the question, the CNAME chain's questions and the exact
# answer records (kernel_judgment in lib.sh reads them). A loopback packet capture would miss the
# lookups nss-resolve makes over resolved's socket, and its DNS text would need a parser of its
# own. The monitor runs as root outside the fill's cgroup, from before the fill to after it, and
# watches every process of the runner, not the fill's alone. Three unique names under example.com,
# which no fill asks for, mark its window: the begin marker, recorded before the shell enters the
# fill's cgroup, shows it subscribed before the fill; the control marker, then the control host (a
# declared host), both looked up from inside the fill's cgroup after the fill's work, show it
# records a lookup made there; the end marker, after the shell left, shows it still recorded after
# the fill. Only the answers between the begin and end markers count.
DNS_PID=
DNS_STARTED=false
DNS_ALIVE=false
DNS_TAG=legion-proof-dns-$$-$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')
DNS_CONTROL_HOST=bcr.bazel.build
DNS_CONTROL_CGROUP=

# dns_await <name> <capture>: the name looked up once a second, at most 30 times, until the
# capture holds a record that asks for it.
dns_await() {
  local tries=0
  while [ "$tries" -lt 30 ]; do
    getent ahosts "$1" > /dev/null 2>&1
    if grep -q -F "\"$1\"" "$2"; then return 0; fi
    sleep 1
    tries=$((tries + 1))
  done
  return 1
}

dns_capture_start() {
  local dir
  dir=$(case_dir fill-contacts)
  : > "$dir/dns-capture.jsonl"
  {
    command -v resolvectl stdbuf getent
    resolvectl --version
    systemctl is-active systemd-resolved
    ls -l /etc/resolv.conf
    grep -E '^(nameserver|search|options)' /etc/resolv.conf
    grep -E '^hosts:' /etc/nsswitch.conf
  } > "$dir/dns-capture-host.txt" 2>&1
  if command -v resolvectl > /dev/null 2>&1 && command -v stdbuf > /dev/null 2>&1; then
    # stdbuf -oL writes each record out as the monitor prints it.
    sudo -n stdbuf -oL resolvectl monitor --json=short > "$dir/dns-capture.jsonl" 2> "$dir/dns-capture.log" < /dev/null &
    DNS_PID=$!
    DNS_STARTED=true
    dns_await "$DNS_TAG-begin.example.com" "$dir/dns-capture.jsonl"
  fi
}

# dns_capture_control: inside the fill's cgroup after the fill's work, the control marker, then
# the control host, whose lookup process writes its own cgroup first.
dns_capture_control() {
  local dir
  dir=$(case_dir fill-contacts)
  [ "$DNS_STARTED" = true ] || return 0
  dns_await "$DNS_TAG-control.example.com" "$dir/dns-capture.jsonl"
  DNS_CONTROL_CGROUP=$(bash -c 'sed -n "s/^0:://p" "/proc/$$/cgroup"; exec getent ahosts "$1" > "$2" 2>&1' \
    proof-dns-control "$DNS_CONTROL_HOST" "$dir/dns-control-getent.txt")
}

# dns_capture_stop: the end marker, the monitor's liveness, the monitor stopped, and the facts
# kernel_judgment reads beside the capture.
dns_capture_stop() {
  local dir
  dir=$(case_dir fill-contacts)
  if [ "$DNS_STARTED" = true ]; then
    dns_await "$DNS_TAG-end.example.com" "$dir/dns-capture.jsonl"
    if sudo -n kill -0 "$DNS_PID" 2> /dev/null; then DNS_ALIVE=true; fi
    sudo -n kill -TERM "$DNS_PID" 2> /dev/null
    wait "$DNS_PID" 2> /dev/null
  fi
  jq -n --argjson started "$DNS_STARTED" --argjson alive "$DNS_ALIVE" --arg tag "$DNS_TAG" \
    --arg host "$DNS_CONTROL_HOST" --arg control "$DNS_CONTROL_CGROUP" --arg fill "/$FILL_CGROUP" '
    {tool: "resolvectl monitor --json=short", started: $started, alive_at_end: $alive,
     begin_marker: ($tag + "-begin.example.com"), control_marker: ($tag + "-control.example.com"),
     control_host: $host, control_cgroup: $control, fill_cgroup: $fill,
     end_marker: ($tag + "-end.example.com")}' > "$dir/dns-capture.json"
}

# contacts_case: every host the fill reached, through the proxy, Bazel's downloader (its build
# events) or directly (the kernel log of the fill's cgroup, by address, attributed through the
# declared hosts' getent answers after the fill and the resolver capture during it); none may be
# api.github.com, and no direct flow may be unattributed.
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
  sed -n -E 's/.* DST=([^ ]+) .* PROTO=([A-Za-z0-9]+)( SPT=[0-9]+ DPT=([0-9]+))?.*/\2 \1 \4/p' \
    "$dir/kernel-connections.log" | sort | uniq -c | sort -rn > "$dir/direct-destinations.txt"
  cp "$WORK/denied-hosts.txt" "$dir/denied-hosts.txt"
  while IFS= read -r host; do
    getent ahosts "$host" | awk -v h="$host" '{ print $1 "\t" h }'
  done < "$WORK/denied-hosts.txt" | sort -u > "$dir/denied-host-addresses.tsv"
  if kernel_judgment "$dir" "$KLOG_PREFIX" "$KLOG"; then kernel=$(cat "$dir/kernel-judgment.json"); else evidence_valid=false; fi
  if grep -q -x -F api.github.com "$dir/hosts.txt" ||
    printf '%s' "$kernel" | jq -e '.api_destinations | length > 0' > /dev/null; then found=true; fi
  if [ "$found" = false ] && [ "$evidence_valid" = true ] && [ "${PROXY_OBSERVED:-false}" = true ] &&
    [ "$KLOG_ACTIVE" = true ] && [ "$KLOG_READ" = true ] && [ "$API_DNS_OK" = true ] &&
    [ "$FILL_ENTERED" = true ] && [ "$FILL_SERVER_INSIDE" = true ] &&
    printf '%s' "$kernel" | direct_traffic_ok; then ok=true; fi
  set_command python3 "<classify the fill cgroup's kernel records against the api.github.com and declared-host address samples and the fill window's resolver capture, the calibration, the outside control and the packet counters>"
  emit_case fill-no-github-api null "complete proxy/BEP/kernel/resolver observation of the fill's own cgroup, with no API host, no resolved API destination and no unattributed direct flow" \
    'api\.github\.com' "$found" "$ok" 0 "$dir/kernel-judgment.json" \
    "$(printf '%s' "$kernel" | jq -c --argjson events "$evidence_valid" \
      --argjson dns "$API_DNS_OK" --argjson active "$KLOG_ACTIVE" --argjson readable "$KLOG_READ" \
      --argjson observed "${PROXY_OBSERVED:-false}" --argjson proxy "${PROXY_OBSERVATION:-null}" \
      --arg cgroup "$FILL_CGROUP" --arg original "$ORIGINAL_CGROUP" --argjson entered "$FILL_ENTERED" \
      --argjson server "$FILL_SERVER_INSIDE" --argjson left "$FILL_LEFT" \
      '. + {build_events_complete: $events, dns_complete: $dns, rules_active: $active, kernel_readable: $readable,
            proxy_observed: $observed, proxy: $proxy,
            fill_identity: {cgroup: ("/" + $cgroup), runner_cgroup: $original, shell_entered: $entered,
              bazel_server_inside: $server, shell_left: $left}}')"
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

record_identity
catalog_case
run_case userns-allowed pass - 120 bash -c \
  'sudo -n sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 || true; unshare --user --map-root-user --net -- ip link set lo up'

# 1. The fill.
FILL=$WORK/roots/fill
FACTS=$WORK/facts
bazel_server on
proxy_control
proxy_start
dns_capture_start
klog_start
collect_case fill-collect "$FILL" "$FACTS"
run_eight fill PASSED "$FILL" "$FACTS" "$DISK"
resolution_cases fill "$FILL" "$DISK"
dns_capture_control
klog_stop
dns_capture_stop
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

# 4. The scan of failed and cut streams, then the canary exposure control.
secret_scan_control canary-scan-control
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
