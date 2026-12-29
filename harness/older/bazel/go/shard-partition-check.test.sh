#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
checker=$script_dir/shard-partition-check.sh
export SHARD_FIXTURE="$PWD/${1:?a compiled rules_go test fixture is required}"
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/partition.XXXXXX")
trap 'rm -rf "$work"' EXIT

cat > "$work/alter-list" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$LISTING_FAULT" in
  empty) exit 0 ;;
  ignore) unset TEST_TOTAL_SHARDS TEST_SHARD_INDEX ;;
esac
if [ "${TEST_SHARD_INDEX:-}" = 1 ]; then
  case "$LISTING_FAULT" in
    drop) "$SHARD_FIXTURE" "$@" | grep -vx TestE; exit ;;
    double) export TEST_SHARD_INDEX=0 ;;
    error) exit 7 ;;
  esac
fi
"$SHARD_FIXTURE" "$@"
if [ -n "${TEST_SHARD_INDEX:-}" ]; then
  case "$LISTING_FAULT" in
    example) printf '%s\n' ExampleListing ;;
    fuzz) printf '%s\n' FuzzListing ;;
    unknown) [ "$TEST_SHARD_INDEX" != 0 ] || printf '%s\n' TestGhost ;;
    bad-exit) [ "$TEST_SHARD_INDEX" != 0 ] || exit 12 ;;
  esac
fi
SH
chmod +x "$work/alter-list"

run() {
  local case_name=$1 want=$2 shards=${3:-3} got=0 binary=$work/alter-list out
  [ "$case_name" != good ] || binary=$SHARD_FIXTURE
  out=$(LISTING_FAULT=$case_name "$checker" "$binary" "$shards" 2>&1) || got=$?
  if [ "$got" != "$want" ]; then
    printf '%s: exit %d, want %d\n%s\n' "$case_name" "$got" "$want" "$out" >&2
    return 1
  fi
  if [ "$case_name" = good ] && [ "$want" -eq 0 ]; then
    diff -u <(printf 'shard-partition-check: deal %s\n' \
      '1 TestA' '1 TestD' '1 TestG' '2 TestB' '2 TestE' '3 TestC' '3 TestF') \
      <(grep '^shard-partition-check: deal ' <<< "$out" | LC_ALL=C sort)
  fi
}

run good 0
for fault in drop double example fuzz ignore unknown empty; do
  run "$fault" 1
done
run error 1
run bad-exit 1
run good 2 1

lookup() {
  local case_name=$1 want=$2 message=$3 got=0 out
  out=$("$checker" "$SHARD_FIXTURE" 3 "--case=$case_name" 2>&1) || got=$?
  if [ "$got" != "$want" ] || ! grep -Fxq "shard-partition-check: $message" <<< "$out"; then
    printf '%s: exit %d, want %d and %s\n%s\n' "$case_name" "$got" "$want" "$message" "$out" >&2
    return 1
  fi
}

lookup TestE 0 "case TestE: shard 2 of 3"
lookup Test 1 "no shard lists case Test"
