#!/usr/bin/env bash
# pg_server_other_libc.test.sh LAUNCHER POSTGRES LOCALE_CTYPE TAR: LAUNCHER refuses a prepared
# cluster that was made with another GNU libc, and names both versions.
set -euo pipefail

launcher=$1 postgres=$2 locale=$3 tar=$4
here=$(LC_ALL=C getconf GNU_LIBC_VERSION)
mkdir "$TEST_TMPDIR/cluster"
echo 'glibc 1.0' >"$TEST_TMPDIR/cluster/made-with-libc"
"$tar" -cf "$TEST_TMPDIR/other.tar" -C "$TEST_TMPDIR/cluster" made-with-libc

status=0
said=$(env -u TEST_UNDECLARED_OUTPUTS_DIR RUNFILES_DIR=/ POSTGRES="$PWD/$postgres" LOCALE_CTYPE="$PWD/$locale" PORT=5432 \
  PG_SNAPSHOT_ARCHIVE="$TEST_TMPDIR/other.tar" PG_SNAPSHOT_TAR="$PWD/$tar" bash "$launcher" 2>&1) || status=$?

[[ $status == 1 && $said == *"was made with glibc 1.0, but this machine has $here,"* ]] && exit
printf 'pg_server_other_libc: want exit 1 and both versions, glibc 1.0 and %s; got exit %s and:\n%s\n' "$here" "$status" "$said" >&2
exit 1
