#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

usage() {
  echo "::error::dispatch-browser-postgres.sh takes one argument, the number of stacks the" \
    "calling job runs: .github/scripts/dispatch-browser-postgres.sh <stack count>." \
    "It was given: $*"
  exit 1
}

[ "$#" -eq 1 ] || usage "$@"
stacks=$1
case "$stacks" in '' | *[!0-9]* | 0) usage "$@" ;; esac

id

work="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/pg-reading"
rm -rf "$work"
mkdir -p "$work/template"
start=$(date +%s.%N)
initdb -D "$work/template/pgdata" -U postgres --auth=trust --no-sync -E UTF8 > /dev/null
after_initdb=$(date +%s.%N)
pg_ctl -D "$work/template/pgdata" -l "$work/template/postgres.log" \
  -o "-p 55432 -h 127.0.0.1 -k $work/template -c pg_textsearch.compress_segments=off" -w start > /dev/null
url="postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable"
psql "$url" -v ON_ERROR_STOP=1 -c 'create database dispatch_e2e' > /dev/null
database="postgres://postgres@127.0.0.1:55432/dispatch_e2e?sslmode=disable"
psql "$database" -v ON_ERROR_STOP=1 -c 'create extension vector' > /dev/null
psql "$database" -XAt -v ON_ERROR_STOP=1 -c 'select version()'
psql "$database" -XAt -v ON_ERROR_STOP=1 \
  -c "select 'vector ' || extversion from pg_extension where extname = 'vector'"
pg_ctl -D "$work/template/pgdata" -m fast -w stop > /dev/null
after_template=$(date +%s.%N)
stack_number=0
while [ "$stack_number" -lt "$stacks" ]; do
  mkdir -p "$work/stack-$stack_number"
  cp -a "$work/template/pgdata" "$work/stack-$stack_number/pgdata"
  stack_number=$((stack_number + 1))
done
done_at=$(date +%s.%N)
awk -v a="$start" -v b="$after_initdb" -v c="$after_template" -v d="$done_at" -v n="$stacks" 'BEGIN {
  printf "%-22s%.2f s\n", "initdb:", b - a
  printf "%-22s%.2f s\n", "template db + vector:", c - b
  printf "%-22s%.2f s\n", n " stack cop" (n == 1 ? "y:" : "ies:"), d - c
  printf "%-22s%.2f s\n", "the whole provider:", d - a
}'
rm -rf "$work"
