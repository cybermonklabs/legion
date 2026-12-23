#!/usr/bin/env bash
# Runs a command, as this user, with the declared e2e/name-files.hosts and
# e2e/name-files.resolv.conf bound over /etc/hosts and /etc/resolv.conf.
#
#   e2e/name-files.sh <command> [<argument>...]
#
# The machine's copies name its own host name and name servers, which differ from runner to runner
# (Docker writes a container's own), so a key that held them would match on no other machine. Under
# this script a lookup reads the declared files instead, whose bytes are in the key of every target
# that runs it. No name server answers there anyway: the target's sandbox has its loopback alone
# (.bazelrc, --nosandbox_default_allow_network).
#
# A user namespace lets an unprivileged user make the mount namespace the two files are bound in
# (CI's jobs allow one: .github/actions/setup-bazel). A second user namespace inside it maps this
# user's uid and gid again, so the command runs as this user and not as the first namespace's root.
# The script makes no network namespace: the command keeps the sandbox's. Where the host refuses an
# unprivileged user namespace, unshare fails, and so does this script: it never runs the command
# with the machine's name files instead.
#
# Before the second user namespace, the script prints to stderr the sha256 of the files /etc/hosts
# and /etc/resolv.conf hold there, so a run's log, above the command's own output, shows the name
# files the command ran with. Where either holds other bytes than the declared file bound over it,
# it says so and the command does not run: every target that runs this script then fails, so a bind
# that stopped taking effect cannot leave a run reading the machine's own name files, which no key
# holds.
set -euo pipefail

if (($# == 0)); then
  echo "usage: e2e/name-files.sh <command> [<argument>...]" >&2
  exit 2
fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
uid=$(id -u)
gid=$(id -g)
# shellcheck disable=SC2016 # the inner sh expands $1 to $4 and "$@", not this shell
exec unshare --user --map-root-user --mount -- /bin/sh -c '
  set -e
  mount --bind "$3" /etc/hosts
  mount --bind "$4" /etc/resolv.conf
  uid=$1 gid=$2 hosts=$3 resolv=$4
  shift 4
  refused=0
  for file in /etc/hosts /etc/resolv.conf; do
    case $file in
      /etc/hosts) declared=$hosts ;;
      *) declared=$resolv ;;
    esac
    got=$(sha256sum < "$file" | cut -d" " -f1)
    want=$(sha256sum < "$declared" | cut -d" " -f1)
    echo "name-files.sh: $file holds sha256 $got" >&2
    if [ "$got" != "$want" ]; then
      echo "name-files.sh: $file holds sha256 $got, not the $want of $declared, which was bound over it, so the command does not run" >&2
      refused=1
    fi
  done
  [ "$refused" = 0 ] || exit 1
  exec unshare --user --map-user="$uid" --map-group="$gid" -- "$@"
' name-files "$uid" "$gid" "$here/name-files.hosts" "$here/name-files.resolv.conf" "$@"
