#!/usr/bin/env bash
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
