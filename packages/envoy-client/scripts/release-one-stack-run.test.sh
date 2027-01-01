#!/usr/bin/env bash
set -euo pipefail
runner=$PWD/packages/envoy-client/scripts/release-one-stack-run.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/release-one-stack-run.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
unset DISPATCH_RELEASE_ONE_BASE_BUILD RELEASE_ONE_BASE_RUNFILE
unset DISPATCH_COVERED_MIGRATIONS_BUILD COVERED_MIGRATIONS_RUNFILE BUN_RUNNER_RUNFILE_ONLY_COVERED_MIGRATIONS
unset RELEASE_ONE_WEB_DIST
unset RELEASE_ONE_CLAUDE_PLUGIN RELEASE_ONE_CLAUDE_PLUGIN_RUNFILE
unset BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_BASE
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
printf '%s\n' "${DISPATCH_COVERED_MIGRATIONS_BINARY:-}" > "$BUN_COVERED"
printf '%s\n' "${DISPATCH_RELEASE_ONE_WEB_DIST:-}" > "$BUN_WEB"
printf '%s\n' "${RELEASE_ONE_CLAUDE_PLUGIN:-}" > "$BUN_PLUGIN"
printf '%s\n' "${DISPATCH_E2E_CHROMIUM_NETLINK:-}" > "$BUN_NETLINK"
SCRIPT
chmod +x "$work/bin/bun"
export PATH="$work/bin:$PATH" BUN_CALLS="$work/bun-calls" BUN_BASE="$work/bun-base"
export BUN_WEB="$work/bun-web" BUN_PLUGIN="$work/bun-plugin"
export BUN_NETLINK="$work/bun-netlink" BUN_COVERED="$work/bun-covered"
export TEST_TMPDIR="$work/tmp" TEST_SRCDIR="$work/runfiles"
lane=src/__tests__/release-one-stack/direct.live.test.ts

base() {
  mkdir -p "$1"
  printf '%s\n' "$2" > "$1/COMMIT"
  printf '#!/bin/sh\n' > "$1/envoy-dispatch"
  chmod +x "$1/envoy-dispatch"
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
base "$TEST_SRCDIR/_main/covered" "$other"

DISPATCH_RELEASE_ONE_BASE_BUILD="$work/at-pin" refused 'a missing covered-migrations source' COVERED_MIGRATIONS_RUNFILE run
mkdir "$work/no-binary"
DISPATCH_RELEASE_ONE_BASE_BUILD="$work/at-pin" DISPATCH_COVERED_MIGRATIONS_BUILD="$work/no-binary" \
  refused 'a covered-migrations build without its binary' "$work/no-binary holds no executable envoy-dispatch" run
export BUN_RUNNER_RUNFILE_ONLY_COVERED_MIGRATIONS=_main/covered

DISPATCH_RELEASE_ONE_BASE_BUILD="$work/at-pin" run -t 'one row' > "$work/at-pin.out" 2>&1 ||
  fail "a base at the pin was refused: $(cat "$work/at-pin.out")"
expect_file "$BUN_BASE" "$work/at-pin/envoy-dispatch"
printf 'test\n--preload\n@legion/test-fixtures/row-deadline\n--timeout\n45000\n%s\n-t\none row\n' "$lane" > "$work/expected-args"
cmp -s "$work/expected-args" "$BUN_CALLS" || fail "Bun did not receive the lane and its row argument: $(cat "$BUN_CALLS")"
echo "PASS: a named base at RELEASE_ONE_BASE_COMMIT and the lane arguments reach Bun"

DISPATCH_RELEASE_ONE_BASE_BUILD="$work/at-other" refused 'a base at another commit' "not RELEASE_ONE_BASE_COMMIT $pin" run
grep -qF "'$other'" "$work/a base at another commit.out" ||
  fail "the base refusal does not name the build's commit"
export RELEASE_ONE_BASE_RUNFILE=_main/base
run > "$work/runfiles.out" 2>&1 || fail "the runfile build was refused: $(cat "$work/runfiles.out")"
expect_file "$BUN_BASE" "$TEST_SRCDIR/_main/base/envoy-dispatch"
echo "PASS: the base runfile reaches Bun"

DISPATCH_RELEASE_ONE_BASE_BUILD="$work/at-pin" run > "$work/overrides.out" 2>&1 ||
  fail "the caller's override was refused: $(cat "$work/overrides.out")"
expect_file "$BUN_BASE" "$work/at-pin/envoy-dispatch"
echo "PASS: the caller's base variable takes precedence over the runfile"

unset RELEASE_ONE_BASE_RUNFILE
refused 'a missing base source' RELEASE_ONE_BASE_RUNFILE run
export BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_BASE=_main/base
export BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_WEB_DIST=_main/web
export BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CLAUDE_PLUGIN=_main/claude-plugin
export BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CHROMIUM_NETLINK=_main/chromium-netlink.so
run > "$work/runfile-only.out" 2>&1 || fail "runfile-only builds were refused: $(cat "$work/runfile-only.out")"
expect_file "$BUN_BASE" "$TEST_SRCDIR/_main/base/envoy-dispatch"
expect_file "$BUN_COVERED" "$TEST_SRCDIR/_main/covered/envoy-dispatch"
expect_file "$BUN_WEB" "$TEST_SRCDIR/_main/web"
expect_file "$BUN_PLUGIN" "$TEST_SRCDIR/_main/claude-plugin"
expect_file "$BUN_NETLINK" "$TEST_SRCDIR/_main/chromium-netlink.so"
echo "PASS: runfile-only base, covered migrations, web, Claude plugin and Chromium library paths reach Bun"
