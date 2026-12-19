#!/usr/bin/env bash
# Runs a command in a network namespace of its own, as this user.
#
#   e2e/own-network.sh <command> [<argument>...]
#
# Chromium fails each request still waiting for a connection with ERR_NETWORK_CHANGED when an
# address of its network namespace changes, and a Dispatch page reloads itself when one of its
# scripts fails to download (web/index.html's recovery script, which every build carries). Where
# other containers start and stop on the machine, each one adds and removes an IPv6 link-local
# address on a veth of the host's namespace, so a row's page can reload at any moment: a script
# the row runs in the page is destroyed, or a write whose answer the reload cut off is sent again
# and answered as a replay. In a namespace of its own, the command sees no address but its own.
#
# The namespace has its loopback, where the harness's servers, its proxy and its browser talk, and
# one veth pair, there because Chromium reads navigator.onLine as false with no link but the
# loopback; the pair has a fixed IPv4 address and no IPv6 one, so no address changes. Each stack's
# Postgres is reached through a Unix socket and Docker through its local Unix socket, which a
# network namespace does not change (a DOCKER_HOST on the host's TCP loopback would not reach it).
#
# A user namespace lets an unprivileged user make the network namespace (CI's jobs allow one:
# .github/actions/setup-bazel). A second user namespace inside it maps this user's uid and gid
# again, so the command runs as this user and not as the first namespace's root. Where the host
# refuses an unprivileged user namespace, unshare fails, and so does this script: it never runs the
# command in the caller's network namespace instead.
#
# The namespace has a mount namespace of its own too, where the declared e2e/own-network.hosts and
# e2e/own-network.resolv.conf are bound over /etc/hosts and /etc/resolv.conf. The machine's copies
# name its own host name and name servers, which differ from runner to runner, so a key that held
# them would match on no other machine; inside, a lookup reads the declared files, whose bytes are
# in the key of every target that runs this script, and no name server answers there anyway.
#
# Before the second user namespace, the script prints to stderr the network namespace it made for
# the command, the caller's beside it, each address in it, and the sha256 of the files /etc/hosts
# and /etc/resolv.conf hold there, so a run's log, above the command's own output, shows the
# namespace the command ran in. Where either holds other bytes than the declared file bound over
# it, it says so and the command does not run: every target that runs this script then fails, so
# a bind that stopped taking effect cannot leave a run reading the machine's own name files, which
# no key holds. Where the second unshare fails, the lines are followed by unshare's error and the
# command does not run.
set -euo pipefail

if (($# == 0)); then
  echo "usage: e2e/own-network.sh <command> [<argument>...]" >&2
  exit 2
fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
caller=$(readlink /proc/self/ns/net)
uid=$(id -u)
gid=$(id -g)
# shellcheck disable=SC2016 # the inner sh expands $1 to $5 and "$@", not this shell
exec unshare --user --map-root-user --net --mount -- /bin/sh -c '
  set -e
  mount --bind "$4" /etc/hosts
  mount --bind "$5" /etc/resolv.conf
  ip link set lo up
  ip link add e2e0 type veth peer name e2e1
  ip link set e2e0 addrgenmode none
  ip link set e2e1 addrgenmode none
  # 192.0.2.0/24 is TEST-NET-1 (RFC 5737), which reaches nothing.
  ip address add 192.0.2.1/24 dev e2e0
  ip link set e2e0 up
  ip link set e2e1 up
  caller=$1 uid=$2 gid=$3 hosts=$4 resolv=$5
  shift 5
  namespace=$(readlink /proc/self/ns/net)
  # Each address with its link, and no link state: a veth end can still read LOWERLAYERDOWN here.
  addresses=$(ip -o address)
  echo "own-network.sh: made network namespace $namespace for the command (the caller is in $caller); its addresses:" >&2
  printf "%s\n" "$addresses" |
    sed -E -e "s/^[0-9]+: +([^ ]+) +(inet6?) ([^ ]+).*/\1 \2 \3/" -e "s/^/own-network.sh:   /" >&2
  refused=0
  for file in /etc/hosts /etc/resolv.conf; do
    case $file in
      /etc/hosts) declared=$hosts ;;
      *) declared=$resolv ;;
    esac
    got=$(sha256sum < "$file" | cut -d" " -f1)
    want=$(sha256sum < "$declared" | cut -d" " -f1)
    echo "own-network.sh: $file holds sha256 $got" >&2
    if [ "$got" != "$want" ]; then
      echo "own-network.sh: $file holds sha256 $got, not the $want of $declared, which was bound over it, so the command does not run" >&2
      refused=1
    fi
  done
  [ "$refused" = 0 ] || exit 1
  exec unshare --user --map-user="$uid" --map-group="$gid" -- "$@"
' own-network "$caller" "$uid" "$gid" "$here/own-network.hosts" "$here/own-network.resolv.conf" "$@"
