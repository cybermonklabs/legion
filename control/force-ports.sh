#!/usr/bin/env bash
# The forcing of row 113's control, run the same way before each site in both arms.
#
# Docker picks a host port by walking on from the last port its allocator gave on that host
# address and protocol (moby v28.0.4, libnetwork/portallocator/portallocator.go:133-143 and
# 167-183), learns that a port is taken only when its own bind of it fails
# (libnetwork/drivers/bridge/port_mapping_linux.go:595-653), and refuses the start after ten such
# ports (port_mapping_linux.go:470-486, bridge_linux.go:41). A probe that publishes as the site
# does moves that last port to P; a holder listening on the next ports of the same addresses then
# fails every port of the site's next walk. A site that publishes nothing makes no walk.
#
# DOCKER_HOST names the daemon; unset, the job's own Docker.
#   force-ports.sh record <dir>                          both daemons' settings, before any arm
#   force-ports.sh hold <dir> <image> <publish> <count>  probe twice, then hold <count> ports
#   force-ports.sh release <dir>                         end the holder
#   force-ports.sh after <dir> <image> <publish>         probe once more, after the release
# <publish> is `docker run -p` values joined by commas, or @exposed for each port the image's
# configuration exposes, which testcontainers-go v0.41.0 publishes for a request that names no
# port (lifecycle.go:525-548).
# shellcheck disable=SC2024 # sudo lets ss name other users' processes; this user writes its files.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
read -r range_begin range_end < /proc/sys/net/ipv4/ip_local_port_range

fail() {
  echo "force-ports: $*" >&2
  exit 1
}

field() { sed -n "s/^$1=//p" "$2"; }

next_port() {
  if [ "$1" -ge "$range_end" ]; then
    echo "$range_begin"
  else
    echo $(($1 + 1))
  fi
}

# steps <a> <b>: how many ports on from a, wrapping at the range's end, b is.
steps() { echo $((($2 - $1 + range_end - range_begin + 1) % (range_end - range_begin + 1))); }

lowest() { awk 'NR == 1 || $2 < v { v = $2 } END { print v }' "$1"; }
highest() { awk 'NR == 1 || $2 > v { v = $2 } END { print v }' "$1"; }
addresses_of() { cut -d' ' -f1 "$1" | sort -u | paste -sd, -; }

# A probe whose ports span more than half the range wrapped past its end, and then its highest
# port is not the last one Docker gave.
check_unwrapped() {
  [ $(($(highest "$1") - $(lowest "$1"))) -lt $(((range_end - range_begin) / 2)) ] ||
    fail "the ports in $1 wrap past the end of $range_begin-$range_end, so their highest is not the last port Docker gave"
}

# publish_args <image> <publish>: sets PUBLISH to the probe's -p arguments.
publish_args() {
  local spec exposed
  local -a specs
  PUBLISH=()
  if [ "$2" = @exposed ]; then
    exposed=$(docker image inspect --format '{{range $port, $_ := .Config.ExposedPorts}}{{$port}},{{end}}' "$1") ||
      fail "Docker holds no image $1 to read its exposed ports from"
    IFS=, read -ra specs <<< "${exposed%,}"
  else
    IFS=, read -ra specs <<< "$2"
  fi
  for spec in "${specs[@]}"; do
    PUBLISH+=(-p "$spec")
  done
  [ "${#PUBLISH[@]}" -gt 0 ] || fail "$1 publishes no port under '$2', so there is no walk to force"
}

# probe <prefix> <image>: starts a container of image that publishes as PUBLISH says and sleeps,
# keeps its bindings (<prefix>.ports, `address port` a line) and the listening sockets of this
# network namespace while it runs, then removes it.
probe() {
  local prefix=$1 image=$2 name address port
  name=row113-probe-$(date +%s%N)
  if ! docker run -d --name "$name" --entrypoint /bin/sh "${PUBLISH[@]}" "$image" -c 'sleep 600' > "$prefix.id"; then
    docker rm -f -v "$name" > /dev/null 2>&1 || true
    fail "the probe $name of $image did not start"
  fi
  docker port "$name" > "$prefix.docker-port" || fail "docker port $name failed"
  sudo -n ss -Hltnp > "$prefix.ss" || fail "ss could not list this network namespace's listening sockets"
  pgrep -a docker-proxy > "$prefix.docker-proxy" || true
  docker rm -f -v "$name" > /dev/null || fail "the probe $name could not be removed"
  sed -E -e 's/^.* -> (.*):([0-9]+)$/\1 \2/' -e 's/^\[(.*)\] /\1 /' "$prefix.docker-port" > "$prefix.ports"
  [ -s "$prefix.ports" ] || fail "the probe $name published no port"
  check_unwrapped "$prefix.ports"
  while read -r address port; do
    grep -qE "[[:space:]]\[?${address//./\\.}\]?:${port}[[:space:]]" "$prefix.ss" ||
      fail "no socket of this network namespace listened on $address port $port while the probe published it: the daemon binds where a holder here blocks nothing"
  done < "$prefix.ports"
}

hold() {
  local dir=$1 image=$2 publish=$3 count=$4 last first gap p i addresses holder address port
  local -a ports
  [[ $count =~ ^[1-9][0-9]*$ ]] || fail "the holder count is a positive number, not '$count'"
  mkdir -p "$dir"
  publish_args "$image" "$publish"
  probe "$dir/probe-1" "$image"
  probe "$dir/probe-2" "$image"
  addresses=$(addresses_of "$dir/probe-2.ports")
  [ "$(addresses_of "$dir/probe-1.ports")" = "$addresses" ] || fail "the two probes published on different addresses"
  last=$(highest "$dir/probe-1.ports")
  first=$(lowest "$dir/probe-2.ports")
  gap=$(steps "$last" "$first")
  # A walk that succeeds does so within ten ports, past ports another socket holds.
  ((gap >= 1 && gap <= 10)) ||
    fail "Docker gave the second probe port $first, $gap ports on from the first probe's last port $last: it does not walk on from its last port here, so no walk can be forced"
  P=$(highest "$dir/probe-2.ports")
  p=$P
  for ((i = 0; i < count; i++)); do
    p=$(next_port "$p")
    ports+=("$p")
  done
  python3 "$here/hold-ports.py" "$dir/holder.ready" "$addresses" "$(IFS=,; echo "${ports[*]}")" \
    > "$dir/holder.log" 2>&1 < /dev/null &
  holder=$!
  echo "$holder" > "$dir/holder.pid"
  for ((i = 0; i < 100; i++)); do
    [ -e "$dir/holder.ready" ] && break
    kill -0 "$holder" 2> /dev/null || fail "the holder ended before it held every port: $(cat "$dir/holder.log")"
    sleep 0.1
  done
  [ -e "$dir/holder.ready" ] || fail "the holder held no port within 10 s"
  sudo -n ss -Hltnp > "$dir/ss-held.txt" || fail "ss could not list this network namespace's listening sockets"
  sudo -n ss -Htanp > "$dir/ss-all.txt" || fail "ss could not list this network namespace's sockets"
  while read -r address port state; do
    if [ "$state" = held ]; then
      grep -qE "[[:space:]]\[?${address//./\\.}\]?:${port}[[:space:]].*pid=$holder," "$dir/ss-held.txt" ||
        fail "the holder $holder does not listen on $address port $port"
    else
      awk -v port=":$port" 'substr($4, length($4) - length(port) + 1) == port { found = 1 } END { exit !found }' "$dir/ss-all.txt" ||
        fail "the holder found $address port $port in use, and no socket of this network namespace has that port"
    fi
  done < "$dir/holder.ready"
  {
    echo "DOCKER_SERVER=$(docker version --format '{{.Server.Version}}')"
    echo "RANGE=$range_begin-$range_end"
    echo "PROBE1_LAST=$last"
    echo "PROBE2_FIRST=$first"
    echo "PROBE_GAP=$gap"
    echo "P=$P"
    echo "ADDRESSES=$addresses"
    echo "COUNT=$count"
    echo "HELD=$(IFS=,; echo "${ports[*]}")"
    echo "BUSY=$(awk '$3 == "busy" { print $1 " " $2 }' "$dir/holder.ready" | paste -sd, -)"
    echo "HOLDER_PID=$holder"
    echo "HELD_AT=$(date -u +%FT%T.%NZ)"
  } > "$dir/forcing.env"
}

release() {
  local dir=$1 holder i
  holder=$(cat "$dir/holder.pid")
  kill -TERM "$holder" 2> /dev/null || true
  for ((i = 0; i < 100; i++)); do
    kill -0 "$holder" 2> /dev/null || break
    sleep 0.1
  done
  if kill -0 "$holder" 2> /dev/null; then
    kill -KILL "$holder" 2> /dev/null || true
    sleep 0.5
  fi
  sudo -n ss -Hltnp > "$dir/ss-released.txt" || fail "ss could not list this network namespace's listening sockets"
  ! grep -q "pid=$holder," "$dir/ss-released.txt" || fail "the holder $holder still listens"
  echo "RELEASED_AT=$(date -u +%FT%T.%NZ)" >> "$dir/forcing.env"
}

# after: the steps Docker's allocator took on these addresses between the second probe and now,
# read from where a third probe lands: 0 where nothing was published there, one walk's ten where a
# publish was refused on every held port.
after() {
  local dir=$1 image=$2 publish=$3 P first
  publish_args "$image" "$publish"
  probe "$dir/probe-after" "$image"
  [ "$(addresses_of "$dir/probe-after.ports")" = "$(field ADDRESSES "$dir/forcing.env")" ] ||
    fail "the probe after the site published on other addresses than the probes before it"
  P=$(field P "$dir/forcing.env")
  first=$(lowest "$dir/probe-after.ports")
  {
    echo "AFTER_FIRST=$first"
    echo "CONSUMED=$(($(steps "$P" "$first") - 1))"
  } >> "$dir/forcing.env"
}

# record_daemon <name> <host> <daemon.json> <dir>
record_daemon() {
  local name=$1 host=$2 config=$3 dir=$4 args proxy
  DOCKER_HOST=$host docker version > "$dir/$name-docker-version.txt" ||
    fail "the $name Docker at $host does not answer"
  DOCKER_HOST=$host docker info --format '{{json .}}' > "$dir/$name-docker-info.json"
  if [ -r "$config" ]; then
    cp "$config" "$dir/$name-daemon.json"
  fi
  if [ "$name" = test ]; then
    args=$(pgrep -a -x dockerd | cut -d' ' -f2- | grep -F -- "--host unix://${host#unix://}" || true)
  else
    args=$(pgrep -a -x dockerd | cut -d' ' -f2- | grep -vF legion-test-docker || true)
  fi
  proxy="on: neither the command line nor daemon.json sets userland-proxy, whose default is true"
  if grep -q -- --userland-proxy <<< "$args"; then
    proxy="command line: $(grep -o -- '--userland-proxy[^ ]*' <<< "$args" | paste -sd' ' -)"
  elif [ -r "$config" ] && grep -q '"userland-proxy"' "$config"; then
    proxy="daemon.json: $(grep -o '"userland-proxy"[^,}]*' "$config")"
  fi
  {
    echo "server=$(DOCKER_HOST=$host docker version --format '{{.Server.Version}}')"
    echo "dockerd=$args"
    echo "userland_proxy=$proxy"
  } > "$dir/$name-daemon.env"
}

record() {
  local dir=$1
  mkdir -p "$dir"
  {
    echo "kernel=$(uname -r)"
    echo "ip_local_port_range=$range_begin $range_end"
    echo "ip_local_reserved_ports=$(cat /proc/sys/net/ipv4/ip_local_reserved_ports)"
  } > "$dir/host.env"
  pgrep -a 'dockerd|docker-proxy|containerd' > "$dir/daemon-processes.txt" || true
  systemctl cat docker.service > "$dir/job-docker.service" 2>&1 || true
  record_daemon job unix:///var/run/docker.sock /etc/docker/daemon.json "$dir"
  record_daemon test "${LEGION_TEST_DOCKER_HOST:?setup-bazel exports the test Docker as LEGION_TEST_DOCKER_HOST}" \
    "${RUNNER_TEMP:?}/legion-test-docker/daemon.json" "$dir"
}

usage="usage: force-ports.sh record <dir> | hold <dir> <image> <publish> <count> | release <dir> | after <dir> <image> <publish>"
case "${1:-}" in
  record) [ $# = 2 ] || fail "$usage"; record "$2" ;;
  hold) [ $# = 5 ] || fail "$usage"; hold "$2" "$3" "$4" "$5" ;;
  release) [ $# = 2 ] || fail "$usage"; release "$2" ;;
  after) [ $# = 4 ] || fail "$usage"; after "$2" "$3" "$4" ;;
  *) fail "$usage" ;;
esac
