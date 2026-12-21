#!/usr/bin/env bash
# The network drill of a scratch branch's test leg: never merged, and run only by GitHub Actions on
# a refs/heads/scratch/* branch, on a disposable ubuntu-24.04 or ubuntu-24.04-arm runner.
# .github/scripts/ci-leg.sh runs it around its ordinary run when .github/drill/mode exists.
#
# declared-inputs-drill.sh restrict --evidence-dir DIR [--allow-endpoint IP:PORT]...
#     [--canary-v4 IP:PORT] [--canary-v6 '[IP]:PORT'] [--docker-canary-image IMAGE]
#   Records the host's addresses, routes, bridges and rules in DIR; connects to each canary from
#   the runner and, with an image, from a container on a Docker bridge network the drill creates;
#   installs IPv4 and IPv6 rules that reject every new connection out of the runner (its own
#   processes and Docker's daemon) and every forwarded packet (Docker's containers), except
#   loopback, the drill's network and the networks LEGION_DRILL_DOCKER_NETWORKS names, and each
#   --allow-endpoint; then connects again from both and requires each connection refused. It
#   exits 0 with the rules in place and DIR/owned.txt naming each chain, jump and network it made,
#   1 when a canary connects through the rules, and 2 on any other failure. A non-zero exit
#   removes what it made.
# declared-inputs-drill.sh restore --evidence-dir DIR
#   Records the rules and the drill chains' packet and byte counters in DIR/firewall-final.txt,
#   then removes each chain, jump and network DIR/owned.txt names, and nothing else. It exits 0
#   when each removal succeeded, or when restrict left nothing, and 2 otherwise.
# declared-inputs-drill.sh judge --bep FILE --requested FILE [--table FILE]
#   Prints one line for each label of the requested file (one a line) that has no TestResult in
#   the build events, or a result that a cache served or that ran under a strategy other than
#   linux-sandbox; with --table, it writes each result's label, run, shard, attempt, status,
#   strategy and origin as tab-separated lines. It exits 0 whatever it prints.
#
# Endpoints are literal TCP IP:PORT; an IPv6 one is bracketed. A canary must be globally
# routable: a refused connection to a local or unreachable address proves nothing.
set -euo pipefail

usage() {
  printf '%s\n' 'usage: declared-inputs-drill.sh restrict --evidence-dir DIR [--allow-endpoint IP:PORT]... [--canary-v4 IP:PORT] [--canary-v6 [IP]:PORT] [--docker-canary-image IMAGE]' \
    '       declared-inputs-drill.sh restore --evidence-dir DIR' \
    '       declared-inputs-drill.sh judge --bep FILE --requested FILE [--table FILE]'
}

die() { printf 'declared-inputs-drill: %s\n' "$*" >&2; exit 2; }

command=${1:-}
[ "$#" -gt 0 ] && shift
evidence_dir='' canary_v4='1.1.1.1:443' canary_v6='' docker_image='' bep='' requested='' table=''
allow_endpoints=()
while (($#)); do
  case "$1" in
    --evidence-dir | --allow-endpoint | --canary-v4 | --canary-v6 | --docker-canary-image | --bep | --requested | --table)
      (($# >= 2)) || { usage >&2; die "$1 requires a value"; }
      case "$1" in
        --evidence-dir) evidence_dir=$2 ;;
        --allow-endpoint) allow_endpoints+=("$2") ;;
        --canary-v4) canary_v4=$2 ;;
        --canary-v6) canary_v6=$2 ;;
        --docker-canary-image) docker_image=$2 ;;
        --bep) bep=$2 ;;
        --requested) requested=$2 ;;
        --table) table=$2 ;;
      esac
      shift 2
      ;;
    *) usage >&2; die "unknown argument $1" ;;
  esac
done

# judge reads files alone, so it runs anywhere, the synthetic controls' stand-ins included.
if [ "$command" = judge ]; then
  [ -n "$bep" ] && [ -n "$requested" ] || { usage >&2; die 'judge requires --bep and --requested'; }
  [ -f "$requested" ] || die "no requested labels file $requested"
  if [ ! -f "$bep" ]; then
    sed '/^$/d; s/$/: no build events, so it never executed/' "$requested"
    exit 0
  fi
  results=$(jq -R -c 'fromjson? | select(.id.testResult) |
    {label: .id.testResult.label, run: .id.testResult.run, shard: .id.testResult.shard,
     attempt: .id.testResult.attempt, status: (.testResult.status // "NO_STATUS"),
     strategy: (.testResult.executionInfo.strategy // "none"),
     origin: (if .testResult.cachedLocally then "reused-local"
              elif .testResult.executionInfo.cachedRemotely then "reused-remote"
              else "executed" end)}' "$bep")
  if [ -n "$table" ]; then
    jq -r '[.label, .run, .shard, .attempt, .status, .strategy, .origin] | @tsv' <<<"$results" > "$table"
  fi
  jq -n -r --rawfile want "$requested" '
    [inputs] as $results
    | ($want | split("\n") | map(select(length > 0)))[] as $label
    | [$results[] | select(.label == $label or .label == "@@" + $label)] as $mine
    | if ($mine | length) == 0 then "\($label): no TestResult, so it never executed"
      else $mine[]
        | "\($label) run \(.run) shard \(.shard) attempt \(.attempt)" as $at
        | (if .origin != "executed" then "\($at): \(.origin), a cache served its result" else empty end),
          (if .strategy != "linux-sandbox" then "\($at): ran under \(.strategy), not linux-sandbox" else empty end)
      end' <<<"$results"
  exit 0
fi

case "$command" in
  restrict | restore) ;;
  *) usage >&2; exit 2 ;;
esac
[ -n "$evidence_dir" ] || { usage >&2; die "$command requires --evidence-dir"; }
[[ "${GITHUB_ACTIONS:-}" == true && "${GITHUB_REF:-}" == refs/heads/scratch/* ]] ||
  die 'run only in GitHub Actions on a refs/heads/scratch/* branch'
for tool in python3 ip iptables ip6tables timeout; do
  command -v "$tool" > /dev/null || die "required tool is unavailable: $tool"
done
mkdir -p -- "$evidence_dir"
evidence_dir=$(realpath -- "$evidence_dir")
exec 3>> "$evidence_dir/drill.log"
log() { printf '%s\n' "$*" >&3; printf 'declared-inputs-drill: %s\n' "$*" >&2; }

privilege=()
if ((EUID != 0)); then
  command -v sudo > /dev/null || die 'root or passwordless sudo is required'
  sudo -n true || die 'passwordless sudo is required'
  privilege=(sudo -n)
fi
fw() { "${privilege[@]}" "$1" -w 10 "${@:2}"; }
docker_cmd() { "${privilege[@]}" docker "$@"; }
owned=$evidence_dir/owned.txt

# remove_owned: removes each jump, chain and network owned.txt names, jumps first, and says
# whether every removal succeeded.
remove_owned() {
  local failed=0 kind binary parent chain name
  [ -f "$owned" ] || return 0
  while read -r kind binary parent chain; do
    [ "$kind" = jump ] || continue
    fw "$binary" -D "$parent" -j "$chain" >> "$evidence_dir/cleanup.txt" 2>&1 || failed=1
  done < "$owned"
  while read -r kind binary chain _; do
    [ "$kind" = chain ] || continue
    fw "$binary" -F "$chain" >> "$evidence_dir/cleanup.txt" 2>&1 || failed=1
    fw "$binary" -X "$chain" >> "$evidence_dir/cleanup.txt" 2>&1 || failed=1
  done < "$owned"
  while read -r kind name _; do
    [ "$kind" = network ] || continue
    docker_cmd network rm "$name" >> "$evidence_dir/cleanup.txt" 2>&1 || failed=1
  done < "$owned"
  rm -f -- "$owned"
  return "$failed"
}

# record_rules <file>: each family's rules and the drill chains' packet and byte counters. A chain
# that is not there (restrict failed before making it, or restore ran twice) is recorded with
# iptables' own refusal, and stops nothing.
record_rules() {
  local - binary chain
  set +e
  for binary in iptables ip6tables; do
    {
      printf '\n### %s rules\n' "$binary"
      fw "$binary" -S
      for chain in LEGION_DRILL_OUT LEGION_DRILL_FWD; do
        printf '\n### %s %s packet and byte counters\n' "$binary" "$chain"
        fw "$binary" -L "$chain" -v -n -x
      done
    } >> "$1" 2>&1
  done
  return 0
}

if [ "$command" = restore ]; then
  record_rules "$evidence_dir/firewall-final.txt"
  status=0
  remove_owned || status=2
  log "RESTORE_STATUS=$status"
  printf '%s\n' "$status" > "$evidence_dir/restore-status"
  exit "$status"
fi

[ ! -e "$owned" ] || die "$owned exists: an earlier restrict was never restored"
done_ok=0
on_exit() {
  local rc=$?
  set +e
  trap - EXIT
  if ((!done_ok)); then
    record_rules "$evidence_dir/firewall-failed.txt"
    remove_owned || log 'CLEANUP_FAILED: the chains, jumps or network above remain'
  fi
  printf '%s\n' "$rc" > "$evidence_dir/restrict-status"
  exit "$rc"
}
trap on_exit EXIT
trap 'exit 143' TERM
trap 'exit 130' INT

# ipaddress validates literals, not DNS names or CIDR ranges.
parse_endpoint() {
  python3 - "$1" "${2:-0}" "${3:-endpoint}" <<'PY'
import ipaddress
import sys
text, family, kind = sys.argv[1], int(sys.argv[2]), sys.argv[3]
try:
    if text.startswith('['):
        host, sep, port = text[1:].partition(']:')
        if not sep:
            raise ValueError('bracketed IPv6 needs ]:PORT')
    else:
        host, sep, port = text.rpartition(':')
        if not sep:
            raise ValueError('expected IP:PORT')
    address = ipaddress.ip_address(host)
    if '%' in host or not port.isascii() or not port.isdecimal() or not 1 <= int(port) <= 65535:
        raise ValueError('expected an unscoped IP and port 1..65535')
    if family and address.version != family:
        raise ValueError(f'expected IPv{family}')
    if kind == 'canary' and not address.is_global:
        raise ValueError('canary must be a globally routable outside address')
    print(f'{address.version}\t{address}\t{int(port)}')
except ValueError as error:
    sys.exit(f'invalid {kind} {text!r}: {error}')
PY
}

ip -j address show > "$evidence_dir/host-addresses.json"
ip -j -4 route show table all > "$evidence_dir/host-routes-v4.json"
ip -j -6 route show table all > "$evidence_dir/host-routes-v6.json"
ip -j link show type bridge > "$evidence_dir/host-bridges.json"
ip -6 route show default > "$evidence_dir/host-ipv6-default-routes.txt"
iptables --version > "$evidence_dir/iptables-version.txt" 2>&1 || true
has_v6=0
if [[ -s "$evidence_dir/host-ipv6-default-routes.txt" ]]; then has_v6=1; fi
log "HOST_IPV6_DEFAULT_ROUTE=$has_v6"
if ((has_v6)); then
  [[ -n "$canary_v6" ]] || canary_v6='[2606:4700:4700::1111]:443'
else
  [[ -z "$canary_v6" ]] || die 'IPv6 canary requested but the host has no IPv6 default route'
  log 'IPV6_DENIAL=NOT_PROVED_NO_DEFAULT_ROUTE (the IPv6 rules are installed; no IPv6 canary can show them)'
fi

canary_rows=()
normalized=$(parse_endpoint "$canary_v4" 4 canary) || die 'invalid IPv4 canary'
canary_rows+=("$normalized")
if ((has_v6)); then
  normalized=$(parse_endpoint "$canary_v6" 6 canary) || die 'invalid IPv6 canary'
  canary_rows+=("$normalized")
fi
allow_rows=()
for endpoint in "${allow_endpoints[@]}"; do
  normalized=$(parse_endpoint "$endpoint") || die "invalid allow endpoint $endpoint"
  for canary in "${canary_rows[@]}"; do
    [[ "$normalized" != "$canary" ]] || die "the canary endpoint is allowed: $endpoint"
  done
  allow_rows+=("$normalized")
  log "ALLOW_TCP_ENDPOINT=$normalized"
done
printf '%s\n' "${allow_rows[@]}" > "$evidence_dir/allow-endpoints.tsv"

for binary in iptables ip6tables; do
  fw "$binary" -S > "$evidence_dir/$binary-before.rules"
  # A second drill's chain is never flushed: refuse instead.
  for chain in LEGION_DRILL_OUT LEGION_DRILL_FWD; do
    if fw "$binary" -S "$chain" > /dev/null 2>&1; then die "$binary chain $chain already exists"; fi
  done
done

docker_present=0
if command -v docker > /dev/null; then
  docker_present=1
  docker_cmd info > "$evidence_dir/docker-info.txt" 2>&1 || die 'Docker is present but its daemon does not answer'
  docker_cmd network ls --no-trunc > "$evidence_dir/docker-networks-before.txt"
fi
if [[ -n "$docker_image" && "$docker_present" == 0 ]]; then die 'a Docker canary image is given but Docker is unavailable'; fi
log "DOCKER_PRESENT=$docker_present"

network_names=()
if [[ -n "${LEGION_DRILL_DOCKER_NETWORKS:-}" ]]; then
  ((docker_present)) || die 'target-owned Docker networks require Docker'
  IFS=',' read -r -a network_names <<<"$LEGION_DRILL_DOCKER_NETWORKS"
fi
if [[ -n "$docker_image" ]]; then
  if ! docker_cmd image inspect "$docker_image" > /dev/null 2>&1; then
    docker_cmd pull "$docker_image" > "$evidence_dir/docker-canary-pull.txt" 2>&1 || die "pulling the canary image $docker_image failed"
  fi
  docker_cmd image inspect "$docker_image" > "$evidence_dir/docker-canary-image.json" || die "no canary image $docker_image"
  network_name="legion-drill-${GITHUB_RUN_ID:-local}-$$"
  network_args=(--driver bridge --label "legion.declared-inputs-drill.owner=$network_name")
  if ((has_v6)); then
    # A ULA subnet of the run's own gives the canary container an IPv6 path to probe.
    ula=$(python3 -c 'import secrets; print("fd" + secrets.token_hex(1) + ":" + secrets.token_hex(2) + ":" + secrets.token_hex(2) + "::/64")')
    network_args+=(--ipv6 --subnet "$ula")
  fi
  docker_cmd network create "${network_args[@]}" "$network_name" > /dev/null
  printf 'network %s\n' "$network_name" >> "$owned"
  network_names+=("$network_name")
else
  log 'DOCKER_CANARY=NOT_CONFIGURED (no container canary is claimed)'
fi

# The only local exceptions are the named Docker bridge networks, each by its subnet and its bridge
# interface together, never a private or WAN range.
network_rows=()
for network in "${network_names[@]}"; do
  [[ -n "$network" ]] || die 'an empty target-owned network name'
  inspect=$(docker_cmd network inspect "$network")
  printf '%s\n' "$inspect" >> "$evidence_dir/docker-owned-networks.jsonl"
  normalized=$(python3 -c '
import ipaddress, json, re, sys
net = json.load(sys.stdin)[0]
if net["Driver"] != "bridge" or net.get("Scope") != "local":
    sys.exit("only local Docker bridge networks are supported")
iface = net.get("Options", {}).get("com.docker.network.bridge.name")
if not iface:
    iface = "docker0" if net["Name"] == "bridge" else "br-" + net["Id"][:12]
if not re.fullmatch(r"[a-zA-Z0-9_.-]{1,15}", iface):
    sys.exit("invalid bridge interface")
for item in net["IPAM"].get("Config") or []:
    if item.get("Subnet"):
        subnet = ipaddress.ip_network(item["Subnet"], strict=True)
        if not subnet.is_private or subnet.is_unspecified or subnet.prefixlen == 0:
            sys.exit("an owned bridge subnet must be local, not a WAN or default range")
        print(f"{subnet.version}\t{iface}\t{subnet}")
' <<<"$inspect") || die "unsupported target-owned network $network"
  [[ -n "$normalized" ]] || die "the target-owned network $network has no subnet"
  while IFS= read -r row; do network_rows+=("$row"); done <<<"$normalized"
  log "TARGET_OWNED_NETWORK=$network"
done
printf '%s\n' "${network_rows[@]}" > "$evidence_dir/docker-owned-subnets.tsv"

# Each probe opens a new TCP connection and records what happened. A failed launch is no
# refusal: only the CONNECT_DENIED marker with status 42 is one.
host_probe='import socket,sys
family=socket.AF_INET if sys.argv[1]=="4" else socket.AF_INET6
s=socket.socket(family, socket.SOCK_STREAM)
s.settimeout(5)
try:
    s.connect((sys.argv[2], int(sys.argv[3])))
except OSError as error:
    print("CONNECT_DENIED", type(error).__name__, str(error), flush=True)
    sys.exit(42)
else:
    print("CONNECT_SUCCEEDED", flush=True)
finally:
    s.close()'
# The canary image need hold no Python: bash's /dev/tcp opens the connection, and that bash, in the
# container, expands $1 and $2.
# shellcheck disable=SC2016
container_probe='if timeout 5 bash -c "exec 3<>/dev/tcp/$1/$2"; then echo CONNECT_SUCCEEDED; else echo "CONNECT_DENIED exit $?"; exit 42; fi'
probe() {
  local phase=$1 origin=$2 family=$3 address=$4 port=$5 rc=0 transcript
  transcript="$evidence_dir/canary-$phase-$origin-v$family.txt"
  printf 'phase=%s origin=%s family=%s address=%s port=%s\n' "$phase" "$origin" "$family" "$address" "$port" > "$transcript"
  if [[ "$origin" == runner ]]; then
    python3 -c "$host_probe" "$family" "$address" "$port" >> "$transcript" 2>&1 || rc=$?
  else
    timeout --kill-after=2s 30s "${privilege[@]}" docker run --rm --pull=never \
      --network "$network_name" --entrypoint bash "$docker_image" \
      -c "$container_probe" probe "$address" "$port" >> "$transcript" 2>&1 || rc=$?
  fi
  printf 'exit_code=%s\n' "$rc" >> "$transcript"
  log "CANARY phase=$phase origin=$origin IPv$family exit_code=$rc"
  if [[ "$phase" == before ]]; then
    ((rc == 0)) || die "the $origin IPv$family canary did not connect before the rules (exit $rc, $transcript)"
  elif ((rc == 0)); then
    log "CANARY_BREACH origin=$origin IPv$family"
    exit 1
  elif ((rc != 42)); then
    die "the $origin IPv$family canary failed for another reason than a refused connection (exit $rc, $transcript)"
  fi
}

for canary in "${canary_rows[@]}"; do
  read -r family address port <<<"$canary"
  probe before runner "$family" "$address" "$port"
  if [[ -n "$docker_image" ]]; then probe before docker "$family" "$address" "$port"; fi
done

new_chain() {
  fw "$1" -N "$2"
  printf 'chain %s %s\n' "$1" "$2" >> "$owned"
}
jump() {
  fw "$1" -I "$2" 1 -j "$3"
  printf 'jump %s %s %s\n' "$1" "$2" "$3" >> "$owned"
}
for binary in iptables ip6tables; do
  family=4
  [[ "$binary" != ip6tables ]] || family=6
  new_chain "$binary" LEGION_DRILL_OUT
  new_chain "$binary" LEGION_DRILL_FWD
  fw "$binary" -A LEGION_DRILL_OUT -o lo -j RETURN
  if ((family == 4)); then
    fw "$binary" -A LEGION_DRILL_OUT -d 127.0.0.0/8 -j RETURN
  else
    fw "$binary" -A LEGION_DRILL_OUT -d ::1/128 -j RETURN
  fi
  for chain in LEGION_DRILL_OUT LEGION_DRILL_FWD; do
    # The runner's own connections to GitHub, opened before the rules, carry the step's log and
    # the job's lease; a cut there can lose the job. Every connection the rules see open is new.
    fw "$binary" -A "$chain" -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN
    for endpoint in "${allow_rows[@]}"; do
      read -r endpoint_family address port <<<"$endpoint"
      if [[ "$endpoint_family" == "$family" ]]; then
        fw "$binary" -A "$chain" -p tcp -d "$address" --dport "$port" -j RETURN
      fi
    done
  done
  for row in "${network_rows[@]}"; do
    read -r network_family interface subnet <<<"$row"
    [[ "$network_family" == "$family" ]] || continue
    fw "$binary" -A LEGION_DRILL_OUT -o "$interface" -d "$subnet" -j RETURN
    for peer in "${network_rows[@]}"; do
      read -r peer_family peer_interface peer_subnet <<<"$peer"
      [[ "$peer_family" == "$family" ]] || continue
      fw "$binary" -A LEGION_DRILL_FWD -i "$interface" -o "$peer_interface" -s "$subnet" -d "$peer_subnet" -j RETURN
    done
    if ((family == 6)); then
      # Neighbour discovery is link-local, and confined to the owned bridge.
      fw "$binary" -A LEGION_DRILL_OUT -o "$interface" -p ipv6-icmp --icmpv6-type neighbor-solicitation -j RETURN
      fw "$binary" -A LEGION_DRILL_OUT -o "$interface" -p ipv6-icmp --icmpv6-type neighbor-advertisement -j RETURN
    fi
  done
  fw "$binary" -A LEGION_DRILL_OUT -j REJECT
  fw "$binary" -A LEGION_DRILL_FWD -j REJECT
  # FORWARD covers a Docker that has no DOCKER-USER chain or makes it later; both jumps come before
  # Docker's own accept rules.
  jump "$binary" OUTPUT LEGION_DRILL_OUT
  jump "$binary" FORWARD LEGION_DRILL_FWD
  if fw "$binary" -S DOCKER-USER > /dev/null 2>&1; then
    jump "$binary" DOCKER-USER LEGION_DRILL_FWD
  fi
  fw "$binary" -S > "$evidence_dir/$binary-restricted.rules"
done
log 'RESTRICTION_INSTALLED=runner-and-forwarded-ipv4-and-ipv6'

for canary in "${canary_rows[@]}"; do
  read -r family address port <<<"$canary"
  probe during runner "$family" "$address" "$port"
  if [[ -n "$docker_image" ]]; then probe during docker "$family" "$address" "$port"; fi
done
log 'CANARIES_REFUSED; the rules stay until restore'
done_ok=1
