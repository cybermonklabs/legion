#!/usr/bin/env bash
set -euo pipefail

say() { printf 'shard-partition-check: %s\n' "$*"; }
inner=${1:?usage: shard-partition-check.sh <inner test binary> <shards>}
shards=${2:?usage: shard-partition-check.sh <inner test binary> <shards>}
if ! [[ $shards =~ ^[1-9][0-9]*$ ]] || [ "$shards" -lt 2 ]; then
  say "$shards is no count of shards: give a whole number of 2 or more"
  exit 2
fi
runnable='^(Test|Fuzz|Example)'
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/shard-partition.XXXXXX")
trap 'rm -rf "$work"' EXIT

list() {
  local file=$1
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
    while IFS= read -r name; do
      say "deal $((index + 1)) $name"
    done < "$work/shard.$index"
    if [ "$count" -eq "$total" ] && [ "$total" -gt 1 ]; then
      say "shard $((index + 1)) lists all $total tests: the binary does not read its shard"
      failed=1
    fi
    cat "$work/shard.$index" >> "$work/dealt"
  done
done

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
