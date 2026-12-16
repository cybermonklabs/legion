#!/usr/bin/env bash
# The Docker a requires-docker test gets (bazel/sh/defs.bzl), and the closed internet around it.
# setup-bazel runs `start` in a job that builds or tests; `stop` is start's cleanup and what the
# tests of this script call. A runner without dockerd gets neither, and `start` says so and
# succeeds: a job that cannot run such a test is not a broken job, and with-tools.sh fails the
# test itself where one is selected there.
#
# A requires-docker test runs in the sandbox with Bazel's requires-network, so it shares the
# runner's network namespace: that is where the daemon answers and where it publishes a
# container's ports (in a namespace of its own, block-network's, neither does). Three things then
# keep the test's result a function of its declared inputs alone:
#
# - A daemon of its own, this one, which cannot pull: it is in a cgroup whose egress the rule
#   below rejects, so an image that no oci_load gave it (bazel/images) is an image its test cannot
#   start. The job's own dockerd is untouched, and keeps building images and running its services.
# - No route out of a container: this daemon runs with --iptables=false, so nothing writes a
#   MASQUERADE rule for its bridge and a container reaches neither the internet nor the runner.
#   Docker's userland proxy still publishes a container's ports on the runner's loopback, which is
#   what Testcontainers reads.
# - No route out of the test: the test joins the cgroup below (bazel/tools/with-tools.sh). The
#   rule rejects every packet that cgroup's subtree sends but to loopback and to this daemon's own
#   networks, which hold its containers alone; a process the test starts inherits the cgroup, and
#   the kernel matches the whole subtree (xt_cgroup's cgroup_is_descendant). Those networks stay
#   open for the daemon too: with --iptables=false every published port is docker-proxy, the
#   daemon's child, connecting to the container over the bridge. IPv6 gets the same rule.
#
# The cgroup is under the job's own cgroup, since cgroup v2 lets an unprivileged process migrate
# into a cgroup only when it can write the cgroup.procs of the destination and of the common
# ancestor of the two (Documentation/admin-guide/cgroup-v2.rst, "Delegation Containment"); the
# root is no such ancestor, so a top-level cgroup would be refused.
#
# Usage: RUNNER_TEMP=<absolute directory> bash .github/actions/setup-bazel/test-docker.sh start|stop
# start prints LEGION_TEST_DOCKER_HOST and LEGION_TEST_NET_CGROUP, one `<name>=<value>` a line,
# for the caller to add to the job's environment; it prints nothing where there is no dockerd.
set -euo pipefail

root="${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the job}/legion-test-docker"
socket="$root/docker.sock"
bridge=legiontest0
# The bridge's own /16 and the pool Docker takes a user-defined network from, both outside the
# job's own daemon's default pools (172.17-172.31); together they are local_networks, the one
# destination beside loopback the rule leaves open.
bridge_address=10.210.0.1/16
network_pool=10.211.0.0/16
local_networks=10.210.0.0/15
cgroup_name=legion-test-net

# The absolute path of this job's cgroup, and the paths of this script's two children of it: the
# one a test joins and the one the daemon runs in. iptables takes the path from the cgroup root.
job_cgroup() { awk -F: '$1 == "0" { print $3 }' /proc/self/cgroup; }
cgroup_path() { printf '%s/%s' "$(job_cgroup)" "$cgroup_name"; }
cgroup_dir() { printf '/sys/fs/cgroup%s' "$(cgroup_path)"; }

start() {
  if ! command -v dockerd > /dev/null; then
    echo "setup-bazel: this runner has no dockerd, so it runs no requires-docker test" >&2
    return 0
  fi
  local dir
  dir=$(cgroup_dir)
  # The delegated subtree: the job's own cgroup.procs, so a test may migrate out of it, and the
  # test cgroup, so it may migrate in. The daemon's is root's; nothing unprivileged writes it.
  sudo -n mkdir -p "$dir/tests" "$dir/dockerd"
  sudo -n chown "$(id -u)" "$(dirname "$dir")/cgroup.procs" "$dir/tests" "$dir/tests/cgroup.procs"
  sudo -n iptables -I OUTPUT -m cgroup --path "$(cgroup_path)" '!' -o lo '!' -d "$local_networks" -j REJECT
  sudo -n ip6tables -I OUTPUT -m cgroup --path "$(cgroup_path)" '!' -o lo -j REJECT

  mkdir -p "$root"
  # Its own empty configuration, so the settings of the machine's own daemon (/etc/docker/daemon.json,
  # whose address pools a runner and a development box set) reach neither this daemon nor its tests.
  echo '{}' > "$root/daemon.json"
  sudo -n ip link add "$bridge" type bridge
  sudo -n ip addr add "$bridge_address" dev "$bridge"
  sudo -n ip link set "$bridge" up
  # Each of the two in the cgroup from its first moment, since the kernel reads a socket's cgroup
  # where the socket is made: a pull over a socket made before the move would not match the rule.
  # containerd is this daemon's own: dockerd without --containerd takes the machine's, whose image
  # store holds whatever the job pulled, and then an image no target declared would start.
  sudo -n bash -c "echo \$\$ > '$dir/dockerd/cgroup.procs'; exec containerd \
    --root '$root/containerd/root' --state '$root/containerd/state' \
    --address '$root/containerd.sock'" >> "$root/containerd.log" 2>&1 &
  local deadline=$((SECONDS + 60))
  until [ -S "$root/containerd.sock" ]; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      echo "::error::setup-bazel: the containerd of the test Docker did not answer within 60 s" >&2
      tail -n 20 "$root/containerd.log" >&2 || true
      return 1
    fi
    sleep 0.5
  done
  sudo -n bash -c "echo \$\$ > '$dir/dockerd/cgroup.procs'; exec dockerd --config-file '$root/daemon.json' \
    --containerd '$root/containerd.sock' \
    --data-root '$root/data' --exec-root '$root/exec' --host 'unix://$socket' \
    --pidfile '$root/dockerd.pid' --group '$(id -g)' --bridge '$bridge' \
    --default-address-pool 'base=$network_pool,size=24' \
    --iptables=false --ip6tables=false" >> "$root/dockerd.log" 2>&1 &
  deadline=$((SECONDS + 60))
  until DOCKER_HOST="unix://$socket" docker version > /dev/null 2>&1; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      echo "::error::setup-bazel: the test Docker did not answer on $socket within 60 s" >&2
      tail -n 20 "$root/dockerd.log" >&2 || true
      return 1
    fi
    sleep 0.5
  done
  # The two settings a requires-docker test needs, for the caller to put in the job's environment,
  # which such a test inherits (bazel/tools/defs.bzl's DOCKER_ENV): no test's key holds either,
  # since the daemon is the execution platform and the images it starts are the declared inputs.
  echo "LEGION_TEST_DOCKER_HOST=unix://$socket"
  echo "LEGION_TEST_NET_CGROUP=$(cgroup_path)/tests"
}

stop() {
  local dir
  dir=$(cgroup_dir)
  sudo -n iptables -D OUTPUT -m cgroup --path "$(cgroup_path)" '!' -o lo '!' -d "$local_networks" -j REJECT 2> /dev/null || true
  sudo -n ip6tables -D OUTPUT -m cgroup --path "$(cgroup_path)" '!' -o lo -j REJECT 2> /dev/null || true
  if [ -f "$root/dockerd.pid" ]; then
    local pid
    pid=$(cat "$root/dockerd.pid")
    sudo -n kill "$pid" 2> /dev/null || true
    while sudo -n kill -0 "$pid" 2> /dev/null; do sleep 0.2; done
  fi
  # The containerd of this daemon alone: its own --root, so no pattern reaches the machine's.
  sudo -n pkill -f "containerd --root $root/containerd/root" 2> /dev/null || true
  sudo -n ip link del "$bridge" 2> /dev/null || true
  sudo -n rm -rf "$root"
  sudo -n rmdir "$dir/tests" "$dir/dockerd" "$dir" 2> /dev/null || true
}

case "${1:-}" in
  start) start ;;
  stop) stop ;;
  *)
    echo "usage: test-docker.sh start|stop" >&2
    exit 2
    ;;
esac
