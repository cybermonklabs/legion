#!/usr/bin/env bash
# dispatch_snapshot_bytes.test.sh ARCHIVE pg_snapshot.sh LAUNCHER POSTGRES LOCALE_CTYPE CLOCK BUILDER TAR [BUILDER_INPUT ...]
# Bazel's cache can give ARCHIVE from another machine and another day; the second build is this machine's.
set -euo pipefail

archive=$1 tar=$8
again=$TEST_TMPDIR/again.tar.zst
# A machine with other locales than the one that built ARCHIVE.
mkdir "$TEST_TMPDIR/bin"
printf '#!/bin/sh\necho POSIX\n' >"$TEST_TMPDIR/bin/locale"
chmod +x "$TEST_TMPDIR/bin/locale"
env -u TEST_UNDECLARED_OUTPUTS_DIR PATH="$TEST_TMPDIR/bin:$PATH" bash "${@:2:7}" "$again" "${@:9}"
sha256sum "$archive" "$again"
cmp -s "$archive" "$again" && exit

echo "dispatch_snapshot_bytes: two builds from the same inputs differ, in the files below or in the archive's own fields:" >&2
for side in archive again; do
  mkdir "$TEST_TMPDIR/$side"
  "$tar" -xf "${!side}" --no-same-owner -C "$TEST_TMPDIR/$side"
done
diff -rq "$TEST_TMPDIR/archive" "$TEST_TMPDIR/again" >&2 || true

# Run after the byte comparison. These are disposable copies of the two extracted clusters.
diag_bin=$(dirname -- "$4")
export LOCPATH="$PWD/${5%/C.utf8/LC_CTYPE}" TZ=UTC
printf 'PostgreSQL headers: '
if [[ -r $("$diag_bin/pg_config" --includedir-server)/postgres.h ]]; then
  printf 'available\n'
else
  printf 'missing\n'
fi

diagnose() (
  side=$1
  cluster="$TEST_TMPDIR/$side"
  socket=$(mktemp -d /tmp/pg-file-map.XXXXXXXX)
  trap 'if [[ -f $cluster/postmaster.pid ]]; then "$diag_bin/pg_ctl" -D "$cluster" -w -m fast stop; fi; rmdir -- "$socket"' EXIT
  chmod 0700 "$cluster"
  printf 'Control and catalog for %s:\n' "$side"
  LC_ALL=C "$diag_bin/pg_controldata" "$cluster" |
    grep -E '^(Latest checkpoint.s Next(OID|XID)|Database cluster state):'
  "$diag_bin/pg_ctl" -D "$cluster" -l "$TEST_TMPDIR/$side-server.log" -w -o "-k $socket -c listen_addresses='' -c autovacuum=off -c shared_preload_libraries=pg_textsearch" start
  psql=("$diag_bin/psql" -XAt -v ON_ERROR_STOP=1 -h "$socket" -U postgres)
  for name in dispatch_cold_start_kept dispatch_cold_start_dropped; do
    "${psql[@]}" -d postgres -c "alter database $name allow_connections true" >/dev/null
    "${psql[@]}" -d "$name" <<'SQL'
select current_database(), oid, (select extversion from pg_extension where extname='vector')
  from pg_database where datname=current_database();
select pg_relation_filepath(c.oid), n.nspname, c.relname, am.amname, c.reltuples
  from pg_class c
  join pg_namespace n on n.oid=c.relnamespace
  left join pg_am am on am.oid=c.relam
 where pg_relation_filenode(c.oid) in (21800, 27698, 28559, 28563)
    or am.amname='hnsw'
    or c.relname='search_text_versions_fill'
 order by 1;
SQL
  done
)
diagnose archive
diagnose again
exit 1
