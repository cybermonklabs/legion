#!/usr/bin/env bash
set -euo pipefail
runner=$PWD/packages/envoy-client/scripts/release-one-stack-run.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/release-one-stack-run.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
unset DISPATCH_RELEASE_ONE_BASE_BUILD RELEASE_ONE_BASE_RUNFILE
unset RELEASE_ONE_T0_PI_ENVOY RELEASE_ONE_T0_RUNFILE RELEASE_ONE_WEB_DIST
unset RELEASE_ONE_CLAUDE_PLUGIN RELEASE_ONE_CLAUDE_PLUGIN_RUNFILE
unset BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_BASE BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_T0
unset BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_WEB_DIST BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CLAUDE_PLUGIN
unset BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CHROMIUM_NETLINK DISPATCH_E2E_CHROMIUM_NETLINK

pin=1111111111111111111111111111111111111111
other=2222222222222222222222222222222222222222
tree=$work/tree
mkdir -p "$tree/packages/envoy-client" "$tree/packages/envoy/scripts" "$work/bin" "$work/runfiles/_main" "$work/tmp"
printf 'RELEASE_ONE_BASE_COMMIT=%s\n' "$pin" > "$tree/packages/envoy/scripts/dispatch-build-pins.txt"
cat > "$work/bin/bun" <<'SCRIPT'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$BUN_CALLS"
printf '%s\n' "${DISPATCH_BASE_BINARY:-}" > "$BUN_BASE"
printf '%s\n' "${RELEASE_ONE_T0_PI_ENVOY:-}" > "$BUN_T0"
printf '%s\n' "${DISPATCH_RELEASE_ONE_WEB_DIST:-}" > "$BUN_WEB"
printf '%s\n' "${RELEASE_ONE_CLAUDE_PLUGIN:-}" > "$BUN_PLUGIN"
printf '%s\n' "${DISPATCH_E2E_CHROMIUM_NETLINK:-}" > "$BUN_NETLINK"
SCRIPT
chmod +x "$work/bin/bun"
export PATH="$work/bin:$PATH" BUN_CALLS="$work/bun-calls" BUN_BASE="$work/bun-base"
export BUN_T0="$work/bun-t0" BUN_WEB="$work/bun-web" BUN_PLUGIN="$work/bun-plugin"
export BUN_NETLINK="$work/bun-netlink"
export TEST_TMPDIR="$work/tmp" TEST_SRCDIR="$work/runfiles"
lane=src/__tests__/release-one-stack/direct.live.test.ts

base() {
  mkdir -p "$1"
  printf '%s\n' "$2" > "$1/COMMIT"
  printf '#!/bin/sh\n' > "$1/envoy-dispatch"
  chmod +x "$1/envoy-dispatch"
}
pack() {
  mkdir -p "$1"
  printf '%s\n' "$2" > "$1/COMMIT"
  printf 'a declared plugin pack\n' > "$1/pi-envoy.tgz"
}
run() { (cd "$tree/packages/envoy-client" && bash "$runner" "$lane" "$@"); }
fail() { echo "FAIL: $*" >&2; exit 1; }
expect_file() {
  [[ "$(cat "$1")" == "$2" ]] || fail "$1 held: $(cat "$1")"
}
refused() {
  local name=$1 message=$2
  shift 2
  : > "$BUN_CALLS"
  if "$@" > "$work/$name.out" 2>&1; then fail "$name was accepted"; fi
  grep -qF "$message" "$work/$name.out" || fail "$name did not name $message: $(cat "$work/$name.out")"
  [[ ! -s "$BUN_CALLS" ]] || fail "Bun started for $name: $(cat "$BUN_CALLS")"
  echo "PASS: $name is refused before Bun starts"
}

base "$work/at-pin" "$pin"
base "$work/at-other" "$other"
base "$TEST_SRCDIR/_main/base" "$pin"
pack "$work/t0-at-pin" "$pin"
pack "$work/t0-at-other" "$other"
pack "$TEST_SRCDIR/_main/t0" "$pin"
export RELEASE_ONE_T0_PI_ENVOY="$work/t0-at-pin"

DISPATCH_RELEASE_ONE_BASE_BUILD="$work/at-pin" run -t 'one row' > "$work/at-pin.out" 2>&1 ||
  fail "a base at the pin was refused: $(cat "$work/at-pin.out")"
expect_file "$BUN_BASE" "$work/at-pin/envoy-dispatch"
printf 'test\n--preload\n@legion/test-fixtures/row-deadline\n--timeout\n45000\n%s\n-t\none row\n' "$lane" > "$work/expected-args"
cmp -s "$work/expected-args" "$BUN_CALLS" || fail "Bun did not receive the lane and its row argument: $(cat "$BUN_CALLS")"
echo "PASS: a named base at RELEASE_ONE_BASE_COMMIT and the lane arguments reach Bun"

DISPATCH_RELEASE_ONE_BASE_BUILD="$work/at-other" refused 'a base at another commit' "not RELEASE_ONE_BASE_COMMIT $pin" run
grep -qF "'$other'" "$work/a base at another commit.out" ||
  fail "the base refusal does not name the build's commit"
unset RELEASE_ONE_T0_PI_ENVOY
export RELEASE_ONE_BASE_RUNFILE=_main/base RELEASE_ONE_T0_RUNFILE=_main/t0
run > "$work/runfiles.out" 2>&1 || fail "runfile builds were refused: $(cat "$work/runfiles.out")"
expect_file "$BUN_BASE" "$TEST_SRCDIR/_main/base/envoy-dispatch"
expect_file "$BUN_T0" "$TEST_SRCDIR/_main/t0"
echo "PASS: the base and T0 runfiles reach Bun"

DISPATCH_RELEASE_ONE_BASE_BUILD="$work/at-pin" RELEASE_ONE_T0_PI_ENVOY="$work/t0-at-pin" run > "$work/overrides.out" 2>&1 ||
  fail "caller overrides were refused: $(cat "$work/overrides.out")"
expect_file "$BUN_BASE" "$work/at-pin/envoy-dispatch"
expect_file "$BUN_T0" "$work/t0-at-pin"
echo "PASS: caller base and T0 variables take precedence over runfiles"

RELEASE_ONE_T0_PI_ENVOY="$work/t0-at-other" refused 'a T0 pack at another commit' "not RELEASE_ONE_BASE_COMMIT $pin" run
unset RELEASE_ONE_BASE_RUNFILE
refused 'a missing base source' RELEASE_ONE_BASE_RUNFILE run
export RELEASE_ONE_BASE_RUNFILE=_main/base
unset RELEASE_ONE_T0_RUNFILE
refused 'a missing T0 source' RELEASE_ONE_T0_RUNFILE run
unset RELEASE_ONE_BASE_RUNFILE
export BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_BASE=_main/base
export BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_T0=_main/t0
export BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_WEB_DIST=_main/web
export BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CLAUDE_PLUGIN=_main/claude-plugin
export BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CHROMIUM_NETLINK=_main/chromium-netlink.so
run > "$work/runfile-only.out" 2>&1 || fail "runfile-only builds were refused: $(cat "$work/runfile-only.out")"
expect_file "$BUN_BASE" "$TEST_SRCDIR/_main/base/envoy-dispatch"
expect_file "$BUN_T0" "$TEST_SRCDIR/_main/t0"
expect_file "$BUN_WEB" "$TEST_SRCDIR/_main/web"
expect_file "$BUN_PLUGIN" "$TEST_SRCDIR/_main/claude-plugin"
expect_file "$BUN_NETLINK" "$TEST_SRCDIR/_main/chromium-netlink.so"
echo "PASS: runfile-only base, T0, web, Claude plugin and Chromium library paths reach Bun"
