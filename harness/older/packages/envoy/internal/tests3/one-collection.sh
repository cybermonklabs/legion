#!/bin/sh
set -eu

usage() {
  echo "::error::usage: one-collection.sh prepare|check|check-log <filer collection>[,<bucket>...] <server log> [<master> [<filer>]]; it was given: $*" >&2
  exit 1
}
[ $# -ge 3 ] && [ $# -le 5 ] || usage "$@"
step=$1
collections=$2
log=$3
bad_list() {
  echo "::error::the collection list \"$collections\" $1" >&2
  exit 1
}
case $collections in
  '' | ,* | *, | *,,*) bad_list "names an empty collection: it is empty, or a comma begins it, ends it or follows another" ;;
  *[!a-z0-9.,-]*) bad_list "holds a character other than a lowercase letter, a digit, a dot, a hyphen or a comma" ;;
esac
filer_collection=${collections%%,*}
buckets=
case $collections in *,*) buckets=$(printf '%s' "${collections#*,}" | tr , ' ') ;; esac
count=1
for bucket in $buckets; do
  [ "$bucket" != "$filer_collection" ] ||
    bad_list "names the server's own collection, $filer_collection, as a bucket too"
  count=$((count + 1))
done
master_default=127.0.0.1:${SEAWEED_MASTER_PORT:-9333}
filer_default=127.0.0.1:${SEAWEED_FILER_PORT:-8888}
[ -z "${SEAWEED_MASTER_GRPC_PORT:-}" ] || master_default=$master_default.$SEAWEED_MASTER_GRPC_PORT
[ -z "${SEAWEED_FILER_GRPC_PORT:-}" ] || filer_default=$filer_default.$SEAWEED_FILER_GRPC_PORT
master=${4:-$master_default}
filer=${5:-$filer_default}
case $master in
  *:*.*) master_http=${master%.*} ;;
  *) master_http=$master ;;
esac
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fail() {
  echo "::error::$1"
  shift
  for file in "$@"; do
    echo "--- $(basename "$file")"
    cat "$file"
  done
  echo "--- the last 200 lines of $log"
  tail -n 200 -- "$log" 2>/dev/null || echo "(no log at $log)"
  exit 1
}

shell() {
  out=$1
  shift
  printf '%s\n' "$@" | timeout -s KILL 60 weed shell -master="$master" -filer="$filer" > "$out" 2>&1 ||
    fail "weed shell could not run" "$out"
}

master() {
  if [ -n "${TESTS3_MASTER_GET:-}" ]; then
    timeout -s KILL 10 "$TESTS3_MASTER_GET" "http://$master_http$1"
  else
    timeout -s KILL 10 wget -q -O - "http://$master_http$1"
  fi > "$2" 2>&1 || {
    status=$?
    echo "(no answer: exit $status; 137 is the 10 s bound ending it)" >> "$2"
    return "$status"
  }
}

within() {
  seconds=$1 message=$2 seen=$3
  shift 3
  deadline=$(( $(date +%s) + seconds ))
  until "$@"; do
    [ "$(date +%s)" -lt "$deadline" ] || fail "$message" "$seen"
    sleep 1
  done
}

listed() {
  master /dir/status "$work/status.txt" && grep -q '"Url"' "$work/status.txt"
}
registered() {
  within "$1" "the master lists no volume server, so the store cannot take a write" "$work/status.txt" listed
}

grow() {
  within 10 "the master grew no volume for $1" "$work/grow.txt" master "/vol/grow?collection=$1&count=1" "$work/grow.txt"
}

grow_filer() {
  grow "$filer_collection"
}

make_buckets() {
  [ -n "$buckets" ] || return 0
  set --
  for bucket in $buckets; do set -- "$@" "s3.bucket.create -name $bucket"; done
  shell "$work/buckets.txt" "$@" s3.bucket.list
  for bucket in $buckets; do
    grep -qF "$(printf '  %s\tsize:' "$bucket")" "$work/buckets.txt" ||
      fail "the filer lists no bucket $bucket, so s3.bucket.create did not make it" "$work/buckets.txt"
  done
}

grow_buckets() {
  for bucket in $buckets; do grow "$bucket"; done
}

list() {
  shell "$work/collections.txt" collection.list
}

alone() {
  [ "$(grep -c 'collection:"' "$work/collections.txt")" = "$count" ] || return 1
  for name in $filer_collection $buckets; do
    grep -F "collection:\"$name\"" "$work/collections.txt" | grep -q -- "$1" || return 1
  done
}

alone_before_writes() {
  list
  alone "volumeCount:[1-9]" ||
    fail "before the first write the store does not hold $collections alone, each with its volume" "$work/collections.txt"
}

# If this test fails because it is brittle, delete it.
check_log() {
  [ -s "$log" ] || fail "the server's log $log is missing or empty, so no growth can be read from it"
  if grep 'volume grow &' "$log" > "$work/growths.txt"; then
    fail "a write grew the store's storage: the master grew a collection for a write that found no writable volume" "$work/growths.txt"
  fi
}

check() {
  check_log
  registered 0
  list
  alone "" ||
    fail "the store holds a collection outside $collections, so a write grew one" "$work/collections.txt"
}

prepare() {
  registered 60
  grow_filer
  make_buckets
  grow_buckets
  alone_before_writes
}

case $step in
  prepare) prepare ;;
  check) check ;;
  check-log) check_log ;;
  *) usage "$@" ;;
esac
