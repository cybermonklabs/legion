#!/usr/bin/env bash
# The test `<name>_shards_test` of a go_test with shards (bazel/go/defs.bzl): it holds the inner
# test binary's deal of its tests over the shards to "each test in exactly one shard".
#
#   shard-partition-check.sh <inner test binary> <shards>
#
# It lists the binary's tests with the binary's own -test.list, once with no shard (every test it
# declares) and once as each shard, with TEST_TOTAL_SHARDS=<shards> and TEST_SHARD_INDEX=<index>
# (and its own TEST_SHARD_STATUS_FILE), as wrapper.sh --shard runs each
# shard. So the deal it checks is rules_go's own (testsInShard in its generated main). It lists
# what a run without -test.bench runs, -test.list '^(Test|Fuzz|Example)': tests, fuzz targets
# (whose seed corpus runs as a test) and examples. A benchmark runs only under -test.bench, so it
# is not listed. It fails on what would make a shard run a test twice, or no shard run one:
#   - a name a shard lists more than once, or that two shards list (an example or a fuzz target,
#     which rules_go does not deal, lists in every shard);
#   - a name a shard lists that the binary does not declare;
#   - a declared name no shard lists;
#   - a binary that ignores the shard (every shard lists every test), and an empty listing.
# It prints the count of each shard and the total. GO_TEST_WRAP=0 keeps rules_go's wrapper off,
# which would add -test.v and write the test's XML report over this test's own.
set -euo pipefail

say() { printf 'shard-partition-check: %s\n' "$*"; }
inner=${1:?usage: shard-partition-check.sh <inner test binary> <shards>}
shards=${2:?usage: shard-partition-check.sh <inner test binary> <shards>}
if ! [[ $shards =~ ^[1-9][0-9]*$ ]] || [ "$shards" -lt 2 ]; then
  say "$shards is no count of shards: give a whole number of 2 or more"
  exit 2
fi
# What a run without -test.bench runs (the header).
runnable='^(Test|Fuzz|Example)'
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/shard-partition.XXXXXX")
trap 'rm -rf "$work"' EXIT

# list <file> [<index>]: the names -test.list gives for $runnable, into file, as shard <index>
# where one is given.
list() {
  local file=$1
  # Listing runs no test. Do not pay the race runtime's exit delay for each list.
  local listing_race_options="${GORACE:+$GORACE }atexit_sleep_ms=0"
  if [ "$#" -gt 1 ]; then
    GO_TEST_WRAP=0 GORACE="$listing_race_options" TEST_TOTAL_SHARDS=$shards TEST_SHARD_INDEX=$2 TEST_SHARD_STATUS_FILE=$work/status.$2 \
      "$inner" -test.list "$runnable" > "$file"
  else
    GO_TEST_WRAP=0 GORACE="$listing_race_options" env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX "$inner" -test.list "$runnable" > "$file"
  fi
}

list "$work/declared"
total=$(wc -l < "$work/declared")
if [ "$total" -eq 0 ]; then
  say "UNKNOWN: $inner -test.list named no test, so no deal could be checked"
  exit 1
fi
LC_ALL=C sort "$work/declared" > "$work/declared.sorted"
failed=0
dupes=$(LC_ALL=C uniq -d < "$work/declared.sorted")
if [ -n "$dupes" ]; then
  say "the binary lists these names more than once: $(paste -sd ' ' <<< "$dupes")"
  failed=1
fi

: > "$work/dealt"
# Check each child separately. Bash wait with multiple process IDs returns only the last one's status.
batch=4
for ((first = 0; first < shards; first += batch)); do
  pids=()
  for ((index = first; index < shards && index < first + batch; index++)); do
    list "$work/shard.$index" "$index" &
    pids+=("$!")
  done
  for offset in "${!pids[@]}"; do
    index=$((first + offset))
    if wait "${pids[offset]}"; then
      count=$(wc -l < "$work/shard.$index")
    else
      code=$?
      say "shard $((index + 1)) exited $code while listing tests"
      failed=1
      continue
    fi
    say "shard $((index + 1)) of $shards (TEST_SHARD_INDEX=$index): $count tests"
    if [ "$count" -eq "$total" ] && [ "$total" -gt 1 ]; then
      say "shard $((index + 1)) lists all $total tests: the binary does not read its shard"
      failed=1
    fi
    cat "$work/shard.$index" >> "$work/dealt"
  done
done

# Every name every shard lists, as many times as they list it.
LC_ALL=C sort "$work/dealt" > "$work/dealt.names"
twice=$(LC_ALL=C uniq -d < "$work/dealt.names")
if [ -n "$twice" ]; then
  say "these tests run in more than one shard (or twice in one): $(paste -sd ' ' <<< "$twice" | cut -c1-2000)"
  failed=1
fi
LC_ALL=C sort -u "$work/dealt.names" > "$work/dealt.unique"
unknown=$(LC_ALL=C comm -13 "$work/declared.sorted" "$work/dealt.unique")
if [ -n "$unknown" ]; then
  say "a shard lists tests the binary does not declare: $(paste -sd ' ' <<< "$unknown" | cut -c1-2000)"
  failed=1
fi
missing=$(LC_ALL=C comm -23 "$work/declared.sorted" "$work/dealt.unique")
if [ -n "$missing" ]; then
  say "no shard runs these declared tests: $(paste -sd ' ' <<< "$missing" | cut -c1-2000)"
  failed=1
fi
dealt=$(wc -l < "$work/dealt.names")
say "total: $total tests declared, $dealt listed over $shards shards"
if [ "$failed" -ne 0 ]; then
  exit 1
fi
say "each of the $total tests runs in exactly one of the $shards shards"
