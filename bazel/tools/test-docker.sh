#!/usr/bin/env bash
set -euo pipefail

root="${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the job}/legion-test-docker"
socket="$root/docker.sock"
bridge=legiontest0
bridge_address=10.210.0.1/16
bridge_mac=02:42:0a:d2:00:01
network_pool=10.211.0.0/16
local_networks=10.210.0.0/15
cgroup_name=legion-test-net
containers_cgroup=/legion-test-containers
containers_dir=/sys/fs/cgroup$containers_cgroup

job_cgroup() { awk -F: '$1 == "0" { print $3 }' /proc/self/cgroup; }
cgroup_path() { printf '%s/%s' "$(job_cgroup)" "$cgroup_name"; }
cgroup_dir() { printf '/sys/fs/cgroup%s' "$(cgroup_path)"; }

rules() {
  local net tests ports
  net=$(cgroup_path)
  tests="$net/tests"
  ports=$(tr -s '[:space:]' ':' < /proc/sys/net/ipv4/ip_local_port_range)
  ports=${ports%:}
  printf '%s\n' \
    "iptables OUTPUT -m cgroup --path $net ! -o lo ! -d $local_networks -j REJECT" \
    "iptables OUTPUT -m cgroup --path $net ! -o lo ! -d $local_networks -p tcp -j REJECT --reject-with tcp-reset" \
    "iptables OUTPUT -m cgroup --path $tests -o lo ! -p tcp -j REJECT" \
    "iptables OUTPUT -m cgroup --path $tests -o lo -p tcp ! --dport $ports -j REJECT" \
    "iptables OUTPUT -m cgroup --path $tests -o lo -p tcp ! --dport $ports -j REJECT --reject-with tcp-reset" \
    "iptables OUTPUT -m cgroup --path $containers_cgroup ! -o lo ! -d $local_networks -j REJECT" \
    "iptables OUTPUT -m cgroup --path $containers_cgroup ! -o lo ! -d $local_networks -p tcp -j REJECT --reject-with tcp-reset" \
    "iptables OUTPUT -m cgroup --path $containers_cgroup -o lo ! -p tcp -j REJECT" \
    "iptables OUTPUT -m cgroup --path $containers_cgroup -o lo -p tcp ! --dport $ports -j REJECT" \
    "iptables OUTPUT -m cgroup --path $containers_cgroup -o lo -p tcp ! --dport $ports -j REJECT --reject-with tcp-reset" \
    "iptables FORWARD -s $local_networks ! -d $local_networks -j REJECT" \
    "iptables FORWARD -s $local_networks ! -d $local_networks -p tcp -j REJECT --reject-with tcp-reset" \
    "iptables INPUT ! -i lo -s $local_networks -m conntrack --ctstate NEW -j REJECT" \
    "iptables INPUT ! -i lo -s $local_networks -m conntrack --ctstate NEW -p tcp -j REJECT --reject-with tcp-reset" \
    "ip6tables OUTPUT -m cgroup --path $net ! -o lo -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $net ! -o lo -p tcp -j REJECT --reject-with tcp-reset" \
    "ip6tables OUTPUT -m cgroup --path $tests -o lo ! -p tcp -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $tests -o lo -p tcp ! --dport $ports -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $tests -o lo -p tcp ! --dport $ports -j REJECT --reject-with tcp-reset" \
    "ip6tables OUTPUT -m cgroup --path $containers_cgroup ! -o lo -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $containers_cgroup ! -o lo -p tcp -j REJECT --reject-with tcp-reset" \
    "ip6tables OUTPUT -m cgroup --path $containers_cgroup -o lo ! -p tcp -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $containers_cgroup -o lo -p tcp ! --dport $ports -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $containers_cgroup -o lo -p tcp ! --dport $ports -j REJECT --reject-with tcp-reset"
}

answers() { DOCKER_HOST="unix://$socket" docker version > /dev/null 2>&1; }

wait_for() {
  local what=$1 log=$2 deadline=$((SECONDS + 60))
  shift 2
  until "$@"; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      echo "::error::setup-bazel: $what did not answer within 60 s" >&2
      tail -n 20 "$log" >&2 || true
      return 1
    fi
    sleep 0.5
  done
}

launch() {
  local dir=$1 script
  printf '{"exec-opts": ["native.cgroupdriver=cgroupfs"], "cgroup-parent": "%s"}\n' "$containers_cgroup" \
    > "$root/daemon.json"
  printf 'version = 2\ndisabled_plugins = ["io.containerd.grpc.v1.cri"]\n' > "$root/containerd.toml"
  if ! ip link show "$bridge" > /dev/null 2>&1; then
    sudo -n ip link add "$bridge" type bridge
    sudo -n ip addr add "$bridge_address" dev "$bridge"
  fi
  sudo -n ip link set "$bridge" address "$bridge_mac" up
  script="set -euo pipefail
    $(declare -f wait_for)
    echo \$\$ > '$dir/dockerd/cgroup.procs'
    if [ -e '/run/docker.sock' ]; then mount --bind /dev/null '/run/docker.sock'; fi
    if [ -d '/run/containerd' ]; then mount -t tmpfs -o mode=0711 tmpfs '/run/containerd'; fi
    containerd --config '$root/containerd.toml' --root '$root/containerd/root' \
      --state '$root/containerd/state' --address '$root/containerd.sock' >> '$root/containerd.log' 2>&1 &
    wait_for 'the containerd of the test Docker' '$root/containerd.log' test -S '$root/containerd.sock'
    exec dockerd --config-file '$root/daemon.json' --containerd '$root/containerd.sock' \
      --data-root '$root/data' --exec-root '$root/exec' --host 'unix://$socket' \
      --pidfile '$root/dockerd.pid' --group '$(id -g)' --bridge '$bridge' \
      --default-address-pool 'base=$network_pool,size=24' --iptables=false --ip6tables=false"
  : >> "$root/containerd.log"
  # shellcheck disable=SC2024
  sudo -n unshare --mount --propagation private bash -c "$script" >> "$root/dockerd.log" 2>&1 &
  wait_for "the containerd of the test Docker" "$root/containerd.log" test -S "$root/containerd.sock"
  wait_for "the test Docker on $socket" "$root/dockerd.log" answers
}

start() {
  if ! command -v dockerd > /dev/null; then
    echo "setup-bazel: this runner has no dockerd, so it runs no requires-docker test" >&2
    return 0
  fi
  local dir rule words
  dir=$(cgroup_dir)
  sudo -n mkdir -p "$dir/tests" "$dir/dockerd" "$containers_dir"
  sudo -n chown "$(id -u)" "$(dirname "$dir")/cgroup.procs" "$dir/tests" "$dir/tests/cgroup.procs"
  while IFS= read -r rule; do
    read -ra words <<< "$rule"
    sudo -n "${words[0]}" -C "${words[@]:1}" 2> /dev/null || sudo -n "${words[0]}" -I "${words[@]:1}"
  done < <(rules)
  mkdir -p "$root"
  if ! answers; then
    launch "$dir"
  fi
  echo "LEGION_TEST_DOCKER_HOST=unix://$socket"
  echo "LEGION_TEST_NET_CGROUP=$(cgroup_path)/tests"
}

stop() {
  local dir rule words
  dir=$(cgroup_dir)
  while IFS= read -r rule; do
    read -ra words <<< "$rule"
    while sudo -n "${words[0]}" -C "${words[@]:1}" 2> /dev/null; do
      sudo -n "${words[0]}" -D "${words[@]:1}"
    done
  done < <(rules)
  if [ -f "$root/dockerd.pid" ]; then
    local pid deadline=$((SECONDS + 30))
    pid=$(cat "$root/dockerd.pid")
    sudo -n kill "$pid" 2> /dev/null || true
    while sudo -n kill -0 "$pid" 2> /dev/null; do
      if [ "$SECONDS" -ge "$deadline" ]; then
        sudo -n kill -9 "$pid" 2> /dev/null || true
        break
      fi
      sleep 0.2
    done
  fi
  sudo -n pkill -f "^containerd --config $root/containerd.toml" 2> /dev/null || true
  sudo -n ip link del "$bridge" 2> /dev/null || true
  sudo -n rm -rf "$root"
  sudo -n rmdir "$dir/tests" "$dir/dockerd" "$dir" "$containers_dir" 2> /dev/null || true
}

case "${1:-}" in
  start) start ;;
  stop) stop ;;
  *)
    echo "usage: test-docker.sh start|stop" >&2
    exit 2
    ;;
esac
