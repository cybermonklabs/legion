#!/usr/bin/env bash
set -euo pipefail
runner=$PWD/packages/envoy-client/scripts/release-one-stack-run.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/release-one-stack-run.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
unset LOCAL_STACK_CLAUDE_PLUGIN DISPATCH_LOCAL_STACK_WEB_DIST DISPATCH_E2E_CHROMIUM_NETLINK
unset BUN_RUNNER_RUNFILE_ONLY_LOCAL_STACK_WEB_DIST BUN_RUNNER_RUNFILE_ONLY_LOCAL_STACK_CLAUDE_PLUGIN
unset BUN_RUNNER_RUNFILE_ONLY_LOCAL_STACK_CHROMIUM_NETLINK

mkdir -p "$work/bin" "$work/runfiles/_main" "$work/tmp"
cat > "$work/bin/bun" <<'SCRIPT'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$BUN_CALLS"
printf '%s\n' "${DISPATCH_LOCAL_STACK_WEB_DIST:-}" > "$BUN_WEB"
printf '%s\n' "${LOCAL_STACK_CLAUDE_PLUGIN:-}" > "$BUN_PLUGIN"
printf '%s\n' "${DISPATCH_E2E_CHROMIUM_NETLINK:-}" > "$BUN_NETLINK"
SCRIPT
chmod +x "$work/bin/bun"
export PATH="$work/bin:$PATH" BUN_CALLS="$work/bun-calls"
export BUN_WEB="$work/bun-web" BUN_PLUGIN="$work/bun-plugin"
export BUN_NETLINK="$work/bun-netlink"
export TEST_TMPDIR="$work/tmp" TEST_SRCDIR="$work/runfiles"
lane=src/__tests__/release-one-stack/direct.live.test.ts

fail() { echo "FAIL: $*" >&2; exit 1; }
expect_file() {
  [[ "$(cat "$1")" == "$2" ]] || fail "$1 held: $(cat "$1")"
}

: > "$BUN_CALLS"
if bash "$runner" > "$work/no-lane.out" 2>&1; then fail "a run that names no lane was accepted"; fi
grep -qF "name a lane file" "$work/no-lane.out" || fail "the refusal held: $(cat "$work/no-lane.out")"
[[ ! -s "$BUN_CALLS" ]] || fail "Bun started without a lane: $(cat "$BUN_CALLS")"
echo "PASS: a run that names no lane is refused before Bun starts"

bash "$runner" "$lane" -t 'one row' > "$work/lane.out" 2>&1 || fail "the lane was refused: $(cat "$work/lane.out")"
printf 'test\n--preload\n@legion/test-fixtures/row-deadline\n--timeout\n45000\n%s\n-t\none row\n' "$lane" > "$work/expected-args"
cmp -s "$work/expected-args" "$BUN_CALLS" || fail "Bun did not receive the lane and its row argument: $(cat "$BUN_CALLS")"
expect_file "$BUN_WEB" ""
expect_file "$BUN_PLUGIN" ""
expect_file "$BUN_NETLINK" ""
echo "PASS: the lane and its arguments reach Bun"

export BUN_RUNNER_RUNFILE_ONLY_LOCAL_STACK_WEB_DIST=_main/web
export BUN_RUNNER_RUNFILE_ONLY_LOCAL_STACK_CLAUDE_PLUGIN=_main/claude-plugin
export BUN_RUNNER_RUNFILE_ONLY_LOCAL_STACK_CHROMIUM_NETLINK=_main/chromium-netlink.so
bash "$runner" "$lane" > "$work/runfile-only.out" 2>&1 || fail "the runfiles were refused: $(cat "$work/runfile-only.out")"
expect_file "$BUN_WEB" "$TEST_SRCDIR/_main/web"
expect_file "$BUN_PLUGIN" "$TEST_SRCDIR/_main/claude-plugin"
expect_file "$BUN_NETLINK" "$TEST_SRCDIR/_main/chromium-netlink.so"
echo "PASS: the web, Claude plugin and Chromium library runfiles reach Bun"

LOCAL_STACK_CLAUDE_PLUGIN="$work/own-plugin" bash "$runner" "$lane" > "$work/own-plugin.out" 2>&1 ||
  fail "the caller's plugin was refused: $(cat "$work/own-plugin.out")"
expect_file "$BUN_PLUGIN" "$work/own-plugin"
echo "PASS: the caller's Claude plugin takes precedence over the runfile"
