#!/usr/bin/env bash
# The Docker a requires-docker test gets (bazel/sh/defs.bzl), and the closed network around it.
# setup-bazel runs `start` in a job that runs tests (its test-docker input); `stop` undoes it, for a
# machine that outlives its job. test-docker.test.sh runs both with stand-ins for the privileged
# commands. A runner without dockerd gets neither, and `start` says so and succeeds: a job that
# cannot run such a test is not a broken job, and with-tools.sh fails the test itself where one is
# selected there.
#
# A requires-docker test runs in the sandbox with Bazel's requires-network, so it shares the
# runner's network namespace: that is where the daemon answers and where it publishes a
# container's ports (in a namespace of its own, block-network's, neither does). Six things then
# keep the test's result a function of its declared inputs alone:
#
# - A daemon of its own, this one, which cannot pull: it and its containerd run in a cgroup whose
#   packets the first rule below rejects but to loopback and to this daemon's own networks, so an
#   image that no oci_load gave it (bazel/images) is an image its test cannot start. It has its
#   own containerd, configuration and image store; the job's own dockerd is untouched, and keeps
#   building images and running its services.
# - No route out of a container: this daemon runs with --iptables=false, so nothing writes a
#   MASQUERADE rule for its bridge, and the FORWARD rule rejects whatever its networks send to
#   any other network (the job Docker's published ports among them, which that daemon's own rules
#   would forward). The INPUT rule rejects a connection its networks open to the runner itself.
#   Docker's userland proxy still publishes a container's ports on the runner's loopback, which
#   is what Testcontainers reads.
# - No route out of a container on the runner's network: one started with NetworkMode host sends
#   from the runner's network namespace, where neither the FORWARD nor the INPUT rule sees it. This
#   daemon runs with the cgroupfs driver and the cgroup parent /legion-test-containers (its
#   daemon.json), so each container's processes are in a child of that cgroup; the systemd driver,
#   moby's default on a cgroup v2 systemd host, would put them under system.slice, which no rule
#   names. Three rules close that cgroup as three close the tests' child: every interface but
#   loopback, but the test Docker's networks, and on loopback the TCP ports of the local port range
#   alone. A bridged container's packets carry no socket of the runner's namespace, so these rules
#   match a container on the runner's network alone. The cgroup is a top-level one of root's, so
#   the cpu, memory and pids controllers the root delegates reach a container that sets --cpus or
#   --memory; below the job's cgroup, which holds processes, cgroup v2 enables no controller.
# - No reach to the job's own Docker: this daemon runs as root, so a container could bind-mount
#   the job Docker's socket (/var/run/docker.sock, which is /run/docker.sock) or a socket of the
#   job's containerd under /run/containerd (its API, its ttrpc socket, and each shim's task API,
#   which runs a process in a container of the job's) and start anything where nothing closes it.
#   Both daemons run in a mount namespace of their own, in which /run/docker.sock is /dev/null and
#   /run/containerd an empty tmpfs, each where it is there: dockerd resolves a bind mount's source
#   in that namespace and runc mounts it from a shim of this containerd, in it too, so a container
#   that mounts either gets no socket of the job's. This containerd's shims make their sockets, and
#   runc its state, in that tmpfs, since both paths are fixed. The namespace shares the filesystem,
#   so what the daemons write under $RUNNER_TEMP (the socket, the pidfile, the logs) is seen
#   outside it.
# - No route out of the test: the test joins this cgroup's `tests` child (bazel/tools/with-tools.sh),
#   and every process it starts inherits it; the kernel matches the whole subtree (xt_cgroup's
#   cgroup_is_descendant). The first rule closes every interface but loopback to it, as to the
#   daemon, but the test Docker's networks, where every container of the job's requires-docker
#   tests is: a test reaches the other tests' containers by their 10.210.0.0/15 addresses too.
# - Loopback narrowed to one port range: on loopback the test, and a container on the runner's
#   network, reaches TCP ports of the local port range alone (ip_local_port_range), the range
#   Docker's port allocator publishes from and the kernel binds a port-0 listener in. That is any
#   TCP listener on loopback in that range, not only its own containers' ports: the containers of
#   the job's other requires-docker tests and those the job's own Docker published on a port it
#   picked, the Bazel server's command port, and the ports svcinit gives the rules_itest services
#   of tests running at the same time. The job's servers on fixed ports (its Postgres on 5432, NATS
#   on 4222, bazel-remote on 9092 and 9093) and the resolver on 127.0.0.53 stay closed. IPv6 gets
#   the same rules.
#
# What else stays open. A container that binds /run/containerd gets the sockets of this
# containerd's own shims (/run/containerd/s), which belong to the closed daemon whose socket the
# test holds anyway; a bind of any other runner file still works, and its content is in no test's
# key. This daemon is root's, and its containers are confined no further than on any rootful
# Docker: a privileged one (--privileged) reaches the runner's devices and namespaces; one that
# binds /run without recursion (bind-recursive=disabled) sees what the two covers, mounts below
# /run, hide; and one on the runner's network given a cgroup parent of its own
# (HostConfig.CgroupParent) is in a cgroup no rule names.
#
# The tests' cgroup is under the job's own cgroup, since cgroup v2 lets an unprivileged process
# migrate into a cgroup only when it can write the cgroup.procs of the destination and of the
# common ancestor of the two (Documentation/admin-guide/cgroup-v2.rst, "Delegation Containment");
# the root is no such ancestor, so a top-level cgroup would be refused. The containers' cgroup
# needs no such migration: runc, as root, makes each container's cgroup in it.
#
# Usage: RUNNER_TEMP=<absolute directory> bash .github/actions/setup-bazel/test-docker.sh start|stop
# start prints LEGION_TEST_DOCKER_HOST, LEGION_TEST_NET_CGROUP and LEGION_TEST_DOCKER_SERVER, one
# `<name>=<value>` a line, for the caller to add to the job's environment; it prints nothing where
# there is no dockerd. A second start adds no rule twice and starts no second daemon. A
# requires-docker test inherits all three (bazel/sh/defs.bzl's DOCKER_ENV), so each is in its key:
# the first two are the same on every runner of one image (its $RUNNER_TEMP, and the cgroup its
# steps run in), and the third is the identity of the daemon it runs on (server_identity).
set -euo pipefail

root="${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the job}/legion-test-docker"
socket="$root/docker.sock"
bridge=legiontest0
# The bridge's own /16 and the pool Docker takes a user-defined network from, both outside the
# job's own daemon's default pools (172.17-172.31); together they are local_networks.
bridge_address=10.210.0.1/16
network_pool=10.211.0.0/16
local_networks=10.210.0.0/15
cgroup_name=legion-test-net
# The cgroup parent of this daemon's containers (its daemon.json), from the cgroup root, as both
# iptables and the cgroupfs driver take it, and its directory.
containers_cgroup=/legion-test-containers
containers_dir=/sys/fs/cgroup$containers_cgroup

# The absolute path of this job's cgroup, and the paths of this script's two children of it: the
# one a test joins and the one the daemon runs in. iptables takes the path from the cgroup root.
job_cgroup() { awk -F: '$1 == "0" { print $3 }' /proc/self/cgroup; }
cgroup_path() {
  local parent
  parent=$(job_cgroup)
  printf '%s/%s' "${parent%/}" "$cgroup_name"
}
cgroup_dir() { printf '/sys/fs/cgroup%s' "$(cgroup_path)"; }

# rules: each rule start inserts and stop deletes, one a line: the command, the chain, the match.
rules() {
  local net tests ports
  net=$(cgroup_path)
  tests="$net/tests"
  ports=$(tr -s '[:space:]' ':' < /proc/sys/net/ipv4/ip_local_port_range)
  ports=${ports%:}
  printf '%s\n' \
    "iptables OUTPUT -m cgroup --path $net ! -o lo ! -d $local_networks -j REJECT" \
    "iptables OUTPUT -m cgroup --path $tests -o lo ! -p tcp -j REJECT" \
    "iptables OUTPUT -m cgroup --path $tests -o lo -p tcp ! --dport $ports -j REJECT" \
    "iptables OUTPUT -m cgroup --path $containers_cgroup ! -o lo ! -d $local_networks -j REJECT" \
    "iptables OUTPUT -m cgroup --path $containers_cgroup -o lo ! -p tcp -j REJECT" \
    "iptables OUTPUT -m cgroup --path $containers_cgroup -o lo -p tcp ! --dport $ports -j REJECT" \
    "iptables FORWARD -s $local_networks ! -d $local_networks -j REJECT" \
    "iptables INPUT ! -i lo -s $local_networks -m conntrack --ctstate NEW -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $net ! -o lo -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $tests -o lo ! -p tcp -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $tests -o lo -p tcp ! --dport $ports -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $containers_cgroup ! -o lo -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $containers_cgroup -o lo ! -p tcp -j REJECT" \
    "ip6tables OUTPUT -m cgroup --path $containers_cgroup -o lo -p tcp ! --dport $ports -j REJECT"
}

# answers: whether this daemon answers on its socket.
answers() { DOCKER_HOST="unix://$socket" docker version > /dev/null 2>&1; }

# server_identity: the SHA-256 of the sorted `<name>=<value>` lines of what decides how this daemon
# runs a test's containers, read through its own socket: its engine's and API's versions, its
# containerd's and runc's, its storage driver, its cgroup driver and its image store (the
# driver-type row of DriverStatus, which a daemon on containerd's image store reports). A value
# the daemon does not report is `absent`; a read that fails, or an answer that is no JSON, fails.
server_identity() {
  local version info
  version=$(DOCKER_HOST="unix://$socket" docker version --format '{{json .Server}}') || return 1
  info=$(DOCKER_HOST="unix://$socket" docker info --format '{{json .}}') || return 1
  python3 -c '
import hashlib, json, sys
server, info = (json.loads(text) for text in sys.argv[1:])
components = {component.get("Name"): component.get("Version") for component in server.get("Components") or []}
values = {
    "api": server.get("ApiVersion"),
    "cgroup_driver": info.get("CgroupDriver"),
    "containerd": components.get("containerd"),
    "engine": server.get("Version"),
    "image_store": dict(info.get("DriverStatus") or []).get("driver-type"),
    "runc": components.get("runc"),
    "storage_driver": info.get("Driver"),
}
absent = "absent"
lines = sorted(f"{name}={value if value else absent}\n" for name, value in values.items())
print(hashlib.sha256("".join(lines).encode()).hexdigest())
' "$version" "$info"
}

# wait_for <what> <log> <command...>: run the command every half second until it succeeds, for at
# most 60 s, and fail naming what did not answer, with the end of its log.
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
  # Its own configurations, so the settings of the machine's own daemon (/etc/docker/daemon.json,
  # whose address pools a runner and a development box set) and its containerd
  # (/etc/containerd/config.toml) reach neither this daemon nor its tests. The CRI plugin, which
  # Docker does not use, is off, as the machine's own containerd has it. Its containers go under
  # the containers' cgroup, which the cgroupfs driver takes as written, from the cgroup root.
  printf '{"exec-opts": ["native.cgroupdriver=cgroupfs"], "cgroup-parent": "%s"}\n' "$containers_cgroup" \
    > "$root/daemon.json"
  printf 'version = 2\ndisabled_plugins = ["io.containerd.grpc.v1.cri"]\n' > "$root/containerd.toml"
  if ! ip link show "$bridge" > /dev/null 2>&1; then
    sudo -n ip link add "$bridge" type bridge
    sudo -n ip addr add "$bridge_address" dev "$bridge"
  fi
  sudo -n ip link set "$bridge" up
  # The two daemons, run by one root shell in a mount namespace of their own, whose mounts reach
  # no other process (private propagation). The shell joins the cgroup first, so each daemon is in
  # it from its first moment, since the kernel reads a socket's cgroup where the socket is made: a
  # pull over a socket made before the move would not match the rule. It then covers the job's
  # sockets, each where it is there, starts containerd, and becomes dockerd once containerd's
  # socket is there; it stops at the first step that fails, so no daemon starts outside the cgroup
  # or beside a socket of the job's. containerd is this daemon's own: dockerd without --containerd
  # takes the machine's, whose image store holds whatever the job pulled, and then an image no
  # target declared would start.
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
  # Each log is this user's: the redirect opens dockerd's, which takes the shell's own output too,
  # before sudo runs, as it means to, and containerd's is made here, so the root shell appends to it.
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
  local dir rule words server
  dir=$(cgroup_dir)
  # The delegated subtree: the job's own cgroup.procs, so a test may migrate out of it, and the
  # test cgroup, so it may migrate in. The daemon's is root's; nothing unprivileged writes it. The
  # containers' cgroup is made here too, before the rules, since xt_cgroup resolves a rule's --path
  # when the rule is inserted and refuses one that names no cgroup.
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
  server=$(server_identity)
  echo "LEGION_TEST_DOCKER_HOST=unix://$socket"
  echo "LEGION_TEST_NET_CGROUP=$(cgroup_path)/tests"
  echo "LEGION_TEST_DOCKER_SERVER=$server"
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
    # dockerd stops its containers within its 15 s shutdown timeout; one that has not ended 30 s
    # after the signal is killed, so stop always ends.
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
  # The containerd of this daemon alone: its own --config, which no other containerd names. The
  # pattern is anchored, so it matches neither pkill nor the sudo that runs it.
  sudo -n pkill -f "^containerd --config $root/containerd.toml" 2> /dev/null || true
  sudo -n ip link del "$bridge" 2> /dev/null || true
  sudo -n rm -rf "$root"
  # The cgroups, once the rules that name them are gone and the daemons have ended: the
  # containers' cgroup is empty once dockerd has stopped its containers. rmdir refuses one that
  # still holds a cgroup, or that is gone, and still removes the others.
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
