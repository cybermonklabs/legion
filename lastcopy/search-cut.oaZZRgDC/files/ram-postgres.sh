#!/usr/bin/env bash
set -eu
work=$1
bin=/usr/lib/postgresql/18/bin
mount -t tmpfs -o size=1G,mode=0700 tmpfs "$work/ramdb"
"$bin/initdb" -D "$work/ramdb/data" --no-sync -A trust --no-locale --encoding=UTF8
exec "$bin/postgres" -D "$work/ramdb/data" -k "$work" -p 55440 -c listen_addresses=127.0.0.1 -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c log_lock_waits=on
