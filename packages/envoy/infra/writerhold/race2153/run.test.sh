#!/usr/bin/env bash
set -euo pipefail

runner=$PWD/packages/envoy/infra/writerhold/race2153/run.sh
adapter=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/${1:?the native Go converter is required}
checker=$TEST_SRCDIR/${2:?the selected-case check is required}
export RACE2153_TEST_BINARY=$TEST_SRCDIR/${3:?the nested Go test fixture is required}
export RACE2153_FIXTURE_OPTION=${4:?the fixture option is required}
work=$(mktemp -d "${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/race2153-run.XXXXXX")
trap 'rm -rf "$work"' EXIT
root=$work/runfiles/_main
mkdir -p "$root/binaries" "$root/module/fixture" "$work/tmp"
ln -s "$PWD/bazel" "$root/bazel"
ln -s "$PWD/packages" "$root/packages"
ln -s "$adapter" "$root/adapter"
ln -s "$checker" "$root/check"

cat > "$root/binaries/fixture.test" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1" = -test.list ] && [ "${RACE2153_FIXTURE:-}" = missing_top ]; then
  GO_TEST_WRAP=0 "$RACE2153_TEST_BINARY" "$RACE2153_FIXTURE_OPTION" "$@" | grep -vx TestD
  exit 0
fi
if [ "$1" != -test.list ]; then
  arguments=("$@")
  run=
  while [ $# -gt 0 ]; do
    case $1 in
      -test.run) run=$2; shift 2 ;;
      *) shift ;;
    esac
  done
  [ "$run" = "$EXPECT_RUN" ] || exit 9
  if [ "${RACE2153_FIXTURE:-}" = missing_top ]; then
    arguments+=(-test.skip '^TestD$')
  fi
  set -- "${arguments[@]}"
fi
status=0
GO_TEST_WRAP=0 "$RACE2153_TEST_BINARY" "$RACE2153_FIXTURE_OPTION" "$@" || status=$?
exit "${BINARY_STATUS:-$status}"
SH
chmod +x "$root/binaries/fixture.test"

run() {
  local mode=$1 want=$2 expected=$3 status=0
  shift 3
  rm -f "$work/test.xml"
  RACE2153_FIXTURE=$mode EXPECT_RUN=$expected \
    TEST_SRCDIR=$work/runfiles TEST_TMPDIR=$work/tmp \
    TEST_TARGET=//packages/envoy/infra/writerhold/race2153:${TARGET:-run_leaf_test} \
    XML_OUTPUT_FILE=$work/test.xml LEGION_DEADLINE_END=$(($(date +%s) + 30)) \
    bash "$runner" binaries module fixture "$@" > "$work/log" 2>&1 || status=$?
  if [ "$status" -ne "$want" ]; then
    printf '%s %s: exit %d, want %d\n' "$mode" "$*" "$status" "$want" >&2
    cat "$work/log" >&2
    return 1
  fi
}

leaf='^TestHoldReleaseAndAbortWithAnAbsentBucket$/^envoy_roles$/^release$'
pair='^(TestB|TestD)$'
checked=(-adapter _main/adapter -check _main/check)

run parent_only 2 "$leaf" -test.run "$leaf"
for mode in parent_only no_child sibling failed skipped other_skipped; do
  run "$mode" 1 "$leaf" "${checked[@]}" -test.run "$leaf"
done
run good 0 "$leaf" "${checked[@]}" -test.run "$leaf"
BINARY_STATUS=7 run good 7 "$leaf" "${checked[@]}" -test.run "$leaf"
BINARY_STATUS=0 run failed 1 "$leaf" "${checked[@]}" -test.run "$leaf"
run good 2 "$leaf" "${checked[@]}" -test.run "$leaf" -shard 1/2

TARGET=run_pair_test run good 0 "$pair" "${checked[@]}" -test.run "$pair"
TARGET=run_pair_test run good 1 '^TestB$' "${checked[@]}" -test.run '^TestB$'
TARGET=run_pair_test run missing_top 1 "$pair" "${checked[@]}" -test.run "$pair"

run good 0 '^TestA$' -test.run '^TestA$'
run skipped_top 1 '^TestA$' -test.run '^TestA$'
run failed_top 1 '^TestA$' -test.run '^TestA$'
run good 1 '^TestA$' -test.run '^TestA$' -test.skip '^TestA$'

run good 0 "$pair" -test.skip '^TestHold' -shard 2/2
run skipped_top 1 '^(TestA|TestC)$' -test.skip '^TestHold' -shard 1/2
run good 1 . -test.skip '^TestHold' -shard 5/5
run good 2 '^TestA$' -test.run '^TestA$' -shard 2/1
