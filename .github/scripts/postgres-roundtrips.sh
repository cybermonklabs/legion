#!/usr/bin/env bash
# Measure idle and loaded round trips to the envoy-go job's Postgres services.
#
#   .github/scripts/postgres-roundtrips.sh start [--alone] [--invocation <name>=<service>]... <service>=<container>:<host port>...
#   .github/scripts/postgres-roundtrips.sh report
#
# start builds the probe in $RUNNER_TEMP and measures both paths to each service.
# An empty ROUND_TRIPS_MODE selects default, with no control or delay.
# The other modes add a control outside the alone job. The delay modes also add delay.
# start runs background samplers outside the alone job, and in it only in sample-alone mode.
# ROUND_TRIPS_EVERY sets the sample interval (default 200ms).
# report stops the samplers and prints their summaries and the row count of each file under
# $RUNNER_TEMP/go-test-events/pg/.
# Exit 0 on success, 2 on incorrect usage, and 1 on other failures.
set -euo pipefail

usage() {
  printf '%s\n' '::error::usage: postgres-roundtrips.sh start [--alone] [--invocation <name>=<service>]... <service>=<container>:<host port>... | postgres-roundtrips.sh report' >&2
  exit 2
}

error() {
  printf '::error::postgres-roundtrips.sh: %s\n' "$1" >&2
  exit 1
}

idle() {
  local i=$1 kind=$2
  "$bin" idle -out "$pg/roundtrips-${services[i]}.tsv" -kind "$kind" "${controls[@]}" \
    "${localhost_urls[i]}" "${container_urls[i]}" || error "$kind burst failed for ${services[i]}"
}

# container_address <container>: the one address the service container has on the runner's Docker
# network, the probe's second path. The tests reach each service at its published localhost port,
# a fixed string in every run, and this path measures what that port's proxy costs them.
container_address() {
  local out addresses=()
  out=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{if .IPAddress}}{{println .IPAddress}}{{end}}{{end}}' "$1") ||
    error "docker inspect failed for the service container $1"
  if [[ -n $out ]]; then
    mapfile -t addresses <<<"$out"
  fi
  (( ${#addresses[@]} == 1 )) ||
    error "docker reports ${#addresses[@]} addresses for the service container $1 (${addresses[*]:-none}); want one"
  printf '%s\n' "${addresses[0]}"
}

add_delay() {
  local service=$1 container=$2 delay=$3 iflink links index link veth='' qdisc
  iflink=$(docker exec "$container" cat /sys/class/net/eth0/iflink) || error "could not read iflink for $service"
  links=$(ip -o link) || error "could not list host interfaces for $service"
  while read -r index link _; do
    if [[ $index == "$iflink:" ]]; then
      veth=${link%:}
      veth=${veth%%@*}
      break
    fi
  done <<< "$links"
  [[ -n $veth ]] || error "could not find the host veth for $service"
  sudo tc qdisc add dev "$veth" root netem delay "$delay" || error "could not add netem delay for $service"
  qdisc=$(tc qdisc show dev "$veth") || error "could not read the qdisc for $service"
  [[ -n $qdisc && $qdisc != *$'\n'* ]] || error "expected one qdisc for $service"
  printf 'pg roundtrips delay: service=%s veth=%s qdisc=%s\n' "$service" "$veth" "$qdisc"
}

start() {
  local mode=${ROUND_TRIPS_MODE:-} delay='' alone=false arg address i
  case $mode in
    '' | default) mode=default ;;
    plain | sample-alone) ;;
    delay-0.5ms) delay=500us ;;
    delay-1ms) delay=1ms ;;
    *) error 'unknown ROUND_TRIPS_MODE. Use default, plain, delay-0.5ms, delay-1ms or sample-alone. An empty value means default.' ;;
  esac
  [[ -n $runner_temp ]] || error 'RUNNER_TEMP is not set'

  local -a invocations=() services=() containers=() localhost_urls=() container_urls=() controls=()
  while (( $# )); do
    case $1 in
      --alone) alone=true ;;
      --invocation)
        [[ ${2:-} =~ ^([a-zA-Z0-9_.-]+)=([a-zA-Z0-9_-]+)$ ]] || usage
        invocations+=("${BASH_REMATCH[1]}"$'\t'"${BASH_REMATCH[2]}")
        shift
        ;;
      *) break ;;
    esac
    shift
  done
  (( $# )) || usage
  for arg in "$@"; do
    [[ $arg =~ ^([a-zA-Z0-9_-]+)=([a-zA-Z0-9_.-]+):([0-9]+)$ ]] || usage
    services+=("${BASH_REMATCH[1]}")
    containers+=("${BASH_REMATCH[2]}")
    localhost_urls+=("localhost=postgres://postgres:ci@localhost:${BASH_REMATCH[3]}/postgres?sslmode=disable")
  done
  if [[ $mode != default && $alone == false ]]; then controls=(-controls); fi

  mkdir -p "$pg" "$state" || error 'could not create the probe directories'
  printf '%s\n' "$mode" > "$pg/mode.txt"
  printf 'pg roundtrips mode: %s\n' "$mode"
  : > "$pg/services.tsv"
  if (( ${#invocations[@]} )); then
    printf '%s\n' "${invocations[@]}" > "$pg/services.tsv"
  fi

  go -C "$root/packages/envoy" build -o "$bin" ./internal/testpg/roundtrips
  for i in "${!services[@]}"; do
    address=$(container_address "${containers[i]}") || exit 1
    container_urls[i]="container=postgres://postgres:ci@$address:5432/postgres?sslmode=disable"
    idle "$i" idle
  done
  if [[ -n $delay ]]; then
    if ! sudo modprobe sch_netem; then
      # A runner image's package lists can be stale or absent, so read them before the install.
      sudo apt-get update -q || error "could not read the package lists to install netem for ${services[*]}"
      sudo apt-get install -y --no-install-recommends "linux-modules-extra-$(uname -r)" || error "could not install netem for ${services[*]}"
      sudo modprobe sch_netem || error "could not load netem for ${services[*]}"
    fi
    for i in "${!services[@]}"; do
      add_delay "${services[i]}" "${containers[i]}" "$delay"
      idle "$i" delayed
    done
  fi
  if [[ $alone == false || $mode == sample-alone ]]; then
    for i in "${!services[@]}"; do
      nohup "$bin" sample -out "$pg/roundtrips-${services[i]}.tsv" -every "${ROUND_TRIPS_EVERY:-200ms}" \
        "${localhost_urls[i]}" "${container_urls[i]}" </dev/null > "$state/${services[i]}.sample.log" 2>&1 &
      printf '%s\n' "$!" > "$state/${services[i]}.pid"
    done
  fi
}

report() {
  local i pid pid_file deadline file rows
  local -a pid_files signaled=()
  shopt -s nullglob
  pid_files=("$state"/*.pid)
  for i in "${!pid_files[@]}"; do
    read -r pid < "${pid_files[i]}"
    # Only signal the probe. An exited sampler's PID might have been reused, and a
    # zombie awaiting reaping no longer has an executable to wait for.
    if [[ /proc/$pid/exe -ef $bin ]] && kill -TERM "$pid" 2>/dev/null; then
      signaled[i]=$pid
    fi
  done
  deadline=$((SECONDS + 20))
  for i in "${!pid_files[@]}"; do
    pid_file=${pid_files[i]}
    if [[ -n ${signaled[i]:-} ]]; then
      pid=${signaled[i]}
      while [[ /proc/$pid/exe -ef $bin ]] && (( SECONDS < deadline )); do sleep 0.1; done
      if [[ /proc/$pid/exe -ef $bin ]] && kill -KILL "$pid" 2>/dev/null; then
        printf '::warning::postgres-roundtrips.sh: killed sampler %s after waiting for TERM\n' "${pid_file##*/}"
      fi
    fi
    cat "${pid_file%.pid}.sample.log"
  done
  for file in "$pg"/*; do
    rows=$(wc -l < "$file")
    printf 'pg roundtrips file: pg/%s rows=%s\n' "${file##*/}" "$rows"
  done
}

case ${1:-} in
  start) (( $# > 1 )) || usage ;;
  report) (( $# == 1 )) || usage ;;
  *) usage ;;
esac

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd)
# start checks the mode before it writes anything, including when RUNNER_TEMP is absent.
runner_temp=${RUNNER_TEMP:-}
bin=$runner_temp/roundtrips
pg=$runner_temp/go-test-events/pg
state=$runner_temp/pg-roundtrips
case $1 in
  start) shift; start "$@" ;;
  report) [[ -n $runner_temp ]] || error 'RUNNER_TEMP is not set'; report ;;
esac
