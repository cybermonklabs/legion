#!/usr/bin/env bash
# Exercise the public runner using only the declared builds and tools. Checkout build options
# must be refused before the runner reads any inputs.
set -euo pipefail
runner=$PWD/packages/envoy/scripts/dispatch-build-test.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/dispatch-runner.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/runfiles" "$work/tmp"
export TEST_SRCDIR="$work/runfiles" TEST_TMPDIR="$work/tmp"
for gone in previous first-rollout base retry-rollback same; do
  if bash "$runner" --build "DISPATCH_PREVIOUS_BUILD=$gone" --wrapper "$work/wrapper" --test TestExample inner >"$work/gone.out" 2>&1; then
    echo "--build of $gone accepted" >&2
    exit 1
  fi
  grep -qF 'usage: dispatch-build-test.sh' "$work/gone.out"
done

# A held build reads no checkout: with no pin at all, --declare names the runfile by its absolute
# path, and --tool puts the held executable first on PATH under its own name.
mkdir -p "$work/held/_main/build" "$work/held/tools" "$work/held-tmp"
printf 'held\n' > "$work/held/_main/build/COMMIT"
printf '#!/bin/sh\necho held bun\n' > "$work/held/tools/bun"
chmod +x "$work/held/tools/bun"
cat > "$work/held-wrapper" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
[ "$1" = inner ] && [ "$2" = -test.run ] && [ "$3" = '^TestExample$' ]
[ "$DISPATCH_PREVIOUS_BUILD" = "$TEST_SRCDIR/_main/build" ]
[ "$(cat "$DISPATCH_PREVIOUS_BUILD/COMMIT")" = held ]
[ "$(command -v bun)" = "$TEST_TMPDIR/bin/bun" ]
[ "$(bun)" = 'held bun' ]
SCRIPT
chmod +x "$work/held-wrapper"
held() { TEST_SRCDIR="$work/held" TEST_TMPDIR="$work/held-tmp" bash "$runner" --declare "DISPATCH_PREVIOUS_BUILD=$1" --tool tools/bun --wrapper "$work/held-wrapper" --test TestExample inner; }
held _main/build
# A declared runfile the runfiles do not hold fails, naming it, before the inner runs.
if held _main/absent >"$work/absent.out" 2>&1; then echo 'a missing declared runfile accepted' >&2; exit 1; fi
grep -qF 'DISPATCH_PREVIOUS_BUILD names _main/absent, which the runfiles do not hold' "$work/absent.out"

# A held base release reads no checkout either: --base-build links its server as base-dispatch in
# the TMPDIR the inner gets, where baseRelease reads it.
mkdir -p "$work/held/_main/base" "$work/base-tmp"
printf '#!/bin/sh\necho base server\n' > "$work/held/_main/base/envoy-dispatch"
chmod +x "$work/held/_main/base/envoy-dispatch"
cat > "$work/base-wrapper" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
[ "$TMPDIR" = "$TEST_TMPDIR/tmp" ]
[ "$("$TMPDIR/base-dispatch")" = 'base server' ]
SCRIPT
chmod +x "$work/base-wrapper"
based() { TEST_SRCDIR="$work/held" TEST_TMPDIR="$work/base-tmp" bash "$runner" "$@" --wrapper "$work/base-wrapper" --test TestExample inner; }
based --base-build _main/base
# A base release with no server fails, naming it, before the inner runs.
if based --base-build _main/build >"$work/no-server.out" 2>&1; then echo 'a base build with no server accepted' >&2; exit 1; fi
grep -qF 'the base build _main/build holds no executable envoy-dispatch' "$work/no-server.out"

# The dedicated case owns the first shard. The other shards keep the Go partition
# but cannot run that case. Without the option the runner passes Bazel's shard through.
export dedicated_test=TestDedicatedExample
export TEST_SHARD_STATUS_FILE="$work/shard-status"
cat > "$work/list-inner" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
[[ $GO_TEST_WRAP = 0 && $1 = -test.list && $2 = "^$dedicated_test\$" ]]
printf '%s\n' "$dedicated_test"
SCRIPT
cat > "$work/shard-wrapper" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
shift
case $shard_case in
  dedicated)
    [[ ! -v TEST_TOTAL_SHARDS && ! -v TEST_SHARD_INDEX && $* = "-test.run ^$dedicated_test\$" ]] ;;
  regular)
    [[ $TEST_TOTAL_SHARDS = 4 && $TEST_SHARD_INDEX = 3 && $* = "-test.skip ^($dedicated_test)\$" ]] ;;
  regular-many)
    [[ $TEST_TOTAL_SHARDS = 4 && $TEST_SHARD_INDEX = 3 && $* = '-test.skip ^(TestDedicatedExample|TestOtherDedicatedExample)$' ]] ;;
  default)
    [[ $TEST_TOTAL_SHARDS = 5 && $TEST_SHARD_INDEX = 4 && $# = 0 ]] ;;
  unsharded)
    [[ $TEST_TOTAL_SHARDS = 0 && $# = 0 ]] ;;
esac
SCRIPT
chmod +x "$work/list-inner" "$work/shard-wrapper"
sharded() { bash "$runner" --wrapper "$work/shard-wrapper" "$1"; }
shard_case=default TEST_SHARD_INDEX=4 TEST_TOTAL_SHARDS=5 DISPATCH_TWOBUILD_DEDICATED_TESTS= sharded "$work/list-inner"
shard_case=unsharded TEST_SHARD_INDEX=0 TEST_TOTAL_SHARDS=0 DISPATCH_TWOBUILD_DEDICATED_TESTS=$dedicated_test sharded "$work/list-inner"
shard_case=dedicated TEST_SHARD_INDEX=0 TEST_TOTAL_SHARDS=5 DISPATCH_TWOBUILD_DEDICATED_TESTS=$dedicated_test sharded "$work/list-inner"
[[ -f $TEST_SHARD_STATUS_FILE ]]
shard_case=regular TEST_SHARD_INDEX=4 TEST_TOTAL_SHARDS=5 DISPATCH_TWOBUILD_DEDICATED_TESTS=$dedicated_test sharded "$work/list-inner"
if shard_case=dedicated TEST_SHARD_INDEX=0 TEST_TOTAL_SHARDS=5 \
   DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDoesNotExist sharded /bin/true > "$work/no-dedicated-test" 2>&1; then
  echo 'a dedicated shard without its test was accepted' >&2
  exit 1
fi
grep -qF 'the inner declares no dedicated test named TestDoesNotExist' "$work/no-dedicated-test"
shard_case=regular-many TEST_SHARD_INDEX=5 TEST_TOTAL_SHARDS=6 \
  DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicatedExample,TestOtherDedicatedExample sharded "$work/list-inner"
shard_case=dedicated dedicated_test=TestOtherDedicatedExample TEST_SHARD_INDEX=1 TEST_TOTAL_SHARDS=6 \
  DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicatedExample,TestOtherDedicatedExample sharded "$work/list-inner"
if shard_case=default TEST_SHARD_INDEX=4 TEST_TOTAL_SHARDS=5 \
   DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicatedExample,TestDedicatedExample sharded "$work/list-inner" > "$work/duplicate-dedicated-test" 2>&1; then
  echo 'a dedicated case was assigned twice' >&2
  exit 1
fi
grep -qF 'usage: dispatch-build-test.sh' "$work/duplicate-dedicated-test"
