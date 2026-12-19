#!/usr/bin/env bash
# Never merged: the outage block of INFRA-8857's c-rebuild-outage (plan v56, "The proof of each
# pull request", step 8) for t-smoke's scratch branches. No job of ci.yaml or ci-caches.yaml defines
# the block at the t-smoke head, so it is written from the plan's text.
#
# It closes egress the way .github/actions/setup-bazel/test-docker.sh closes a test's: a cgroup
# under the job's own, whose iptables and ip6tables OUTPUT rules reject every destination but
# loopback, the test Docker's networks (so a test still reaches its own containers), port 53 of the
# resolvers /etc/resolv.conf names (so a name still resolves and an upstream host fails as a
# refused connection), and port 443 of the addresses ghcr.io and pkg-containers.githubusercontent.com
# (where ghcr.io's blobs redirect) resolve to when the block is set, which `pin` writes into
# /etc/hosts so that a later lookup gives only the opened addresses. The runner's own processes
# stay outside the cgroup and keep their network, so the job keeps its lease and its log, and the
# restores before the block reach GitHub's cache service; the run inside needs neither.
#
#   pin                    resolve the two registry names, pin them in /etc/hosts, print them
#   close                  make the cgroup and insert its rules, and print the rules
#   join <pid>             move a process into the cgroup: a step's shell, $$, before its first
#                          command, so every process it starts, a Bazel server among them, is in it
#   lock-hosts             print each host the listener's lock names: the hosts of the sources its
#                          apt set resolves from (MODULE.bazel.lock, envoy_listener)
#   refused <host>...      one HTTPS request to each host, which must fail as a refused connection
#   container-refused <host>...
#                          the same from a container of the test Docker, which reaches no resolver
#                          outside its networks: the address is resolved here (curl --resolve)
#   published              a container of the test Docker, reached through its published port
#   pull <image@digest>    pull the image for this machine's platform with crane, into a tarball
#
# Each verb after `join` refuses to run outside the cgroup, where a probe proves nothing. The
# container verbs run the image PROBE_IMAGE names, which must already be in the test Docker
# (LEGION_TEST_DOCKER_HOST) and hold curl.
#
# Usage: RUNNER_TEMP=<dir> bash .github/scratch/outage-block.sh <verb> [<argument>...]
set -euo pipefail

state="${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the job}/outage-block"
names=(ghcr.io pkg-containers.githubusercontent.com)
# test-docker.sh's local_networks: its bridge and the pool its user-defined networks come from.
local_networks=10.210.0.0/15
chain=LEGION-OUTAGE

fail() {
  echo "::error::outage block: $*" >&2
  exit 1
}

job_cgroup() { awk -F: '$1 == "0" { print $3 }' /proc/self/cgroup; }

block_cgroup() {
  [ -s "$state/cgroup" ] || fail "the block is not closed: run close first"
  cat "$state/cgroup"
}

inside() {
  local block
  block=$(block_cgroup)
  [ "$(job_cgroup)" = "$block" ] || fail "this process is in the cgroup $(job_cgroup), not the block's $block: join it first"
}

# addresses <host>: the IPv4 addresses this machine resolves the host to, one a line; none for a
# host it cannot resolve.
addresses() { { getent ahostsv4 "$1" || true; } | awk '$2 == "STREAM" { print $1 }' | sort -u; }

mkdir -p "$state"
verb=${1:-}
[ $# -gt 0 ] && shift
case "$verb" in
  pin)
    : > "$state/hosts"
    for name in "${names[@]}"; do
      found=$(addresses "$name")
      [ -n "$found" ] || fail "$name resolves to no address"
      while IFS= read -r address; do
        printf '%s %s\n' "$address" "$name" >> "$state/hosts"
      done <<< "$found"
    done
    sudo -n tee -a /etc/hosts < "$state/hosts" > /dev/null
    echo "outage block: pinned in /etc/hosts:"
    cat "$state/hosts"
    ;;
  close)
    [ -s "$state/hosts" ] || fail "no pinned address: run pin first"
    path="$(job_cgroup)/legion-outage"
    # xt_cgroup resolves --path when the rule is inserted, so the cgroup comes first.
    sudo -n mkdir -p "/sys/fs/cgroup$path"
    resolvers=$(awk '$1 == "nameserver" { print $2 }' /etc/resolv.conf | sort -u)
    for family in iptables ip6tables; do
      sudo -n "$family" -N "$chain"
      sudo -n "$family" -A "$chain" -o lo -j RETURN
    done
    sudo -n iptables -A "$chain" -d "$local_networks" -j RETURN
    for resolver in $resolvers; do
      family=iptables
      [[ $resolver == *:* ]] && family=ip6tables
      for protocol in udp tcp; do
        sudo -n "$family" -A "$chain" -d "$resolver" -p "$protocol" --dport 53 -j RETURN
      done
    done
    while read -r address _; do
      sudo -n iptables -A "$chain" -d "$address" -p tcp --dport 443 -j RETURN
    done < <(sort -u -k1,1 "$state/hosts")
    for family in iptables ip6tables; do
      sudo -n "$family" -A "$chain" -j REJECT
      sudo -n "$family" -I OUTPUT 1 -m cgroup --path "$path" -j "$chain"
    done
    printf '%s\n' "$path" > "$state/cgroup"
    echo "outage block: closed the cgroup $path; its rules:"
    for family in iptables ip6tables; do
      sudo -n "$family" -S OUTPUT 1
      sudo -n "$family" -S "$chain"
    done
    ;;
  join)
    [ $# -eq 1 ] || fail "usage: join <pid>"
    path=$(block_cgroup)
    echo "$1" | sudo -n tee "/sys/fs/cgroup$path/cgroup.procs" > /dev/null
    echo "outage block: process $1 joined $path"
    ;;
  lock-hosts)
    lock=$(jq -r '.moduleExtensions["@@rules_distroless+//apt:extensions.bzl%apt"].general.generatedRepoSpecs.envoy_listener.attributes.lock_content // empty' MODULE.bazel.lock)
    [ -n "$lock" ] || fail "MODULE.bazel.lock holds no envoy_listener apt set"
    hosts=$(jq -r '.sources[].uris[]' <<< "$lock" | sed -E 's#^[a-z]+://([^/:]+).*#\1#' | sort -u)
    [ -n "$hosts" ] || fail "the envoy_listener apt set names no source"
    printf '%s\n' "$hosts"
    ;;
  refused)
    inside
    [ $# -gt 0 ] || fail "usage: refused <host>..."
    failed=0
    for host in "$@"; do
      found=$(addresses "$host" | tr '\n' ' ')
      if [ -z "$found" ]; then
        echo "::error::outage block: $host resolves to no address, so its probe shows no refusal" >&2
        failed=1
        continue
      fi
      status=0
      said=$(curl -sS -o /dev/null --max-time 20 "https://$host/" 2>&1) || status=$?
      if [ "$status" -eq 7 ]; then
        echo "outage block: refused: https://$host/ (${found% }): $said"
      else
        echo "::error::outage block: https://$host/ (${found% }) was not refused: curl exited $status: $said" >&2
        failed=1
      fi
    done
    exit "$failed"
    ;;
  container-refused)
    inside
    [ $# -gt 0 ] || fail "usage: container-refused <host>..."
    : "${PROBE_IMAGE:?PROBE_IMAGE must name the image of the probe container in the test Docker}"
    : "${LEGION_TEST_DOCKER_HOST:?LEGION_TEST_DOCKER_HOST must name the test Docker}"
    failed=0
    for host in "$@"; do
      address=$(addresses "$host" | head -n 1)
      if [ -z "$address" ]; then
        echo "::error::outage block: $host resolves to no address, so its probe shows no refusal" >&2
        failed=1
        continue
      fi
      status=0
      said=$(docker --host "$LEGION_TEST_DOCKER_HOST" run --rm --entrypoint curl "$PROBE_IMAGE" \
        -sS -o /dev/null --max-time 20 --resolve "$host:443:$address" "https://$host/" 2>&1) || status=$?
      if [ "$status" -eq 7 ]; then
        echo "outage block: refused from a container of the test Docker: https://$host/ at $address: $said"
      else
        echo "::error::outage block: https://$host/ at $address was not refused from a container of the test Docker: exit $status: $said" >&2
        failed=1
      fi
    done
    exit "$failed"
    ;;
  published)
    inside
    : "${PROBE_IMAGE:?PROBE_IMAGE must name the image of the probe container in the test Docker}"
    : "${LEGION_TEST_DOCKER_HOST:?LEGION_TEST_DOCKER_HOST must name the test Docker}"
    container=$(docker --host "$LEGION_TEST_DOCKER_HOST" run -d --rm -p 127.0.0.1::80 "$PROBE_IMAGE")
    trap 'docker --host "$LEGION_TEST_DOCKER_HOST" stop "$container" > /dev/null' EXIT
    port=$(docker --host "$LEGION_TEST_DOCKER_HOST" port "$container" 80/tcp | head -n 1)
    port=${port##*:}
    for _ in $(seq 30); do
      if page=$(curl -fsS --max-time 5 "http://127.0.0.1:$port/" 2>&1); then
        echo "outage block: reached the test Docker's container $container at 127.0.0.1:$port: $(grep -o '<title>[^<]*</title>' <<< "$page")"
        exit 0
      fi
      sleep 1
    done
    fail "the test Docker's container $container answered on no published port 127.0.0.1:$port within 30 s: $page"
    ;;
  pull)
    inside
    [ $# -eq 1 ] || fail "usage: pull <image@digest>"
    case $(uname -m) in
      x86_64) platform=linux/amd64 ;;
      aarch64) platform=linux/arm64 ;;
      *) fail "no platform for $(uname -m)" ;;
    esac
    crane pull --platform "$platform" "$1" "$state/pulled.tar"
    echo "outage block: pulled $1 for $platform from inside the block: $(stat -c %s "$state/pulled.tar") bytes"
    ;;
  *)
    fail "usage: outage-block.sh pin | close | join <pid> | lock-hosts | refused <host>... | container-refused <host>... | published | pull <image@digest>"
    ;;
esac
