#!/bin/sh
# A restricted build must refuse one TCP connection to its acquisition's host.
set -eu
[ "$#" -eq 2 ] || { echo 'usage: netprobe.sh <host> <port>' >&2; exit 2; }
host=$1
port=$2
# A failure must mean the connection failed, never that the probe could not run, so each route
# first checks that its tool exists and takes the options the probe gives it.
if command -v bash >/dev/null 2>&1 && command -v timeout >/dev/null 2>&1; then
  # Positional arguments keep the host and port out of the shell program.
  # shellcheck disable=SC2016 # the inner bash expands $1 and $2
  set -- timeout 5 bash -c 'exec 3<>"/dev/tcp/$1/$2"' netprobe "$host" "$port"
elif command -v busybox >/dev/null 2>&1 && busybox nc --help 2>&1 | grep -q -e '-z' && busybox nc --help 2>&1 | grep -q -e '-w'; then
  # Zero-I/O mode connects and closes, so an accepted socket exits 0 at once.
  set -- busybox nc -z -w 5 "$host" "$port"
else
  echo 'netprobe: this stage has neither bash with timeout nor a busybox nc that takes -z and -w' >&2
  exit 2
fi
if error=$("$@" 2>&1); then
  printf 'netprobe: %s:%s reached; this RUN has network access\n' "$host" "$port" >&2
  exit 1
fi
error=$(printf '%s' "$error" | tr '\n' ' ')
printf 'netprobe: %s:%s refused (%s)\n' "$host" "$port" "${error:-TCP connection failed}"
