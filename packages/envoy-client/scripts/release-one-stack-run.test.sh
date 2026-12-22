#!/usr/bin/env bash
# release-one-stack-run.sh on a fixture tree, with a stub Bun and a stub preparation: a base build
# at the pin is taken and its server exported, one at another commit is refused before Bun starts,
# naming RELEASE_ONE_BASE_COMMIT, and with none named the base is prepared under TEST_TMPDIR. The
# stub Bun records each call and DISPATCH_BASE_BINARY, so a row reads what reached Bun.
set -euo pipefail
runner=$PWD/packages/envoy-client/scripts/release-one-stack-run.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/release-one-stack-run.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
unset DISPATCH_RELEASE_ONE_BASE_BUILD RELEASE_ONE_WEB_DIST

pin=1111111111111111111111111111111111111111
other=2222222222222222222222222222222222222222
tree=$work/tree
mkdir -p "$tree/packages/envoy-client" "$tree/packages/envoy/scripts" "$tree/packages/dispatch" "$work/bin" "$work/tmp"
printf '# fixture pins\nRELEASE_ONE_BASE_COMMIT=%s\n' "$pin" > "$tree/packages/envoy/scripts/dispatch-build-pins.txt"
cat > "$tree/packages/envoy/scripts/dispatch-build-prepare.sh" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$PREPARED"
mkdir -p "$3"
printf '%s\n' "$FIXTURE_PIN" > "$3/COMMIT"
printf '#!/bin/sh\n' > "$3/envoy-dispatch"
chmod +x "$3/envoy-dispatch"
SCRIPT
cat > "$work/bin/bun" <<'SCRIPT'
#!/usr/bin/env bash
printf '%s | %s\n' "$*" "${DISPATCH_BASE_BINARY:-}" >> "$BUN_CALLS"
SCRIPT
chmod +x "$tree/packages/envoy/scripts/dispatch-build-prepare.sh" "$work/bin/bun"
export PATH="$work/bin:$PATH" BUN_CALLS="$work/bun-calls" PREPARED="$work/prepared" FIXTURE_PIN=$pin
export TEST_TMPDIR="$work/tmp"

build() {
  mkdir -p "$work/$1"
  printf '%s\n' "$2" > "$work/$1/COMMIT"
  printf '#!/bin/sh\n' > "$work/$1/envoy-dispatch"
  chmod +x "$work/$1/envoy-dispatch"
}
run() { (cd "$tree/packages/envoy-client" && bash "$runner" "$@"); }
fail() { echo "FAIL: $*" >&2; exit 1; }

# A base at the pin is taken: Bun runs the live test with the row argument, the base's server named.
build at-pin "$pin"
: > "$BUN_CALLS"
DISPATCH_RELEASE_ONE_BASE_BUILD="$work/at-pin" run -t 'one row' > "$work/at-pin.out" 2>&1 ||
  fail "a base at the pin was refused: $(cat "$work/at-pin.out")"
grep -qxF "test --preload @legion/test-fixtures/row-deadline --timeout 300000 src/__tests__/release-one-stack.live.test.ts -t one row | $work/at-pin/envoy-dispatch" "$BUN_CALLS" ||
  fail "Bun did not run the live test with -t and the base's server: $(cat "$BUN_CALLS")"
[ ! -s "$PREPARED" ] || fail "the runner prepared $(cat "$PREPARED") for a base the caller named"
echo "PASS: a named base at RELEASE_ONE_BASE_COMMIT is taken and its server reaches Bun"

# A base at another commit is refused before Bun starts, naming the pin.
build at-other "$other"
: > "$BUN_CALLS"
if DISPATCH_RELEASE_ONE_BASE_BUILD="$work/at-other" run -t 'one row' > "$work/at-other.out" 2>&1; then
  fail "a base at another commit was taken"
fi
grep -qF "not RELEASE_ONE_BASE_COMMIT $pin" "$work/at-other.out" ||
  fail "the refusal does not name RELEASE_ONE_BASE_COMMIT: $(cat "$work/at-other.out")"
grep -qF "'$other'" "$work/at-other.out" || fail "the refusal does not name the build's commit"
[ ! -s "$BUN_CALLS" ] || fail "Bun started for a refused base: $(cat "$BUN_CALLS")"
echo "PASS: a named base at another commit is refused before Bun starts, naming RELEASE_ONE_BASE_COMMIT"

# With no base named, the runner prepares release-one-base under TEST_TMPDIR and names its server.
: > "$BUN_CALLS"
run > "$work/prepared.out" 2>&1 || fail "the runner failed to prepare the base: $(cat "$work/prepared.out")"
grep -qxF "prepare release-one-base $TEST_TMPDIR/dispatch-release-one-base" "$PREPARED" ||
  fail "the runner prepared: $(cat "$PREPARED" 2>/dev/null)"
grep -qF "release-one-stack.live.test.ts | $TEST_TMPDIR/dispatch-release-one-base/envoy-dispatch" "$BUN_CALLS" ||
  fail "Bun was not given the prepared base: $(cat "$BUN_CALLS")"
echo "PASS: with no base named, release-one-base is prepared under TEST_TMPDIR and reaches Bun"
