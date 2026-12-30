#!/usr/bin/env bash
set -euo pipefail

bin="$TEST_TMPDIR/bin"
mkdir -p "$bin"
cat > "$bin/bun" <<'BUN'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$BUN_INVOCATIONS"
exit 23
BUN
chmod +x "$bin/bun"

check_fetch_status() {
  local fetch_status=$1 expected_status=$2 status=0
  local work="$TEST_TMPDIR/status-$fetch_status"
  local archive="$work/fetch.tar.zst"
  mkdir -p "$work/input/cache"
  printf '# proof-sdk-offline fetch: the cold frozen install exited %s\n' "$fetch_status" > "$work/input/proxy.log"
  printf '%s\n' 'ci-fault-proxy: pass CONNECT registry.npmjs.org:443' >> "$work/input/proxy.log"
  tar -C "$work/input" -cf - . | zstd -q -c > "$archive"

  PATH="$bin:$PATH" TEST_TMPDIR="$work" BUN_INVOCATIONS="$work/bun.log" \
    bash bazel/bun/proof-sdk-offline.sh check "$archive" || status=$?
  if [ "$status" != "$expected_status" ]; then
    printf 'check with fetch status %s exited %s, expected %s\n' "$fetch_status" "$status" "$expected_status" >&2
    exit 1
  fi
}

check_fetch_status 17 1
test ! -e "$TEST_TMPDIR/status-17/bun.log"
check_fetch_status 0 23
test -s "$TEST_TMPDIR/status-0/bun.log"

fetch_bin="$TEST_TMPDIR/fetch-bin"
mkdir -p "$fetch_bin" "$TEST_TMPDIR/fetch-tmp"
cat > "$fetch_bin/bun" <<'BUN'
#!/usr/bin/env bash
if [ "$1" = -e ]; then exit 0; fi
if [ "$1 ${2:-}" = "install --cwd" ]; then
  mkdir -p "$BUN_INSTALL_CACHE_DIR/@T@sha512-a@@@1" "$BUN_INSTALL_CACHE_DIR/@T@sha512-b@@@1"
  exit 0
fi
echo "stand-in bun: the frozen install ran"
BUN
chmod +x "$fetch_bin/bun"
status=0
PATH="$fetch_bin:$PATH" TMPDIR="$TEST_TMPDIR/fetch-tmp" \
  bash bazel/bun/proof-sdk-offline.sh fetch "$TEST_TMPDIR/fetch-out" > "$TEST_TMPDIR/fetch.log" 2>&1 || status=$?
if [ "$status" != 1 ] ||
  ! grep -qF 'registry.npmjs.org could not be reached through the proxy' "$TEST_TMPDIR/fetch.log" ||
  ! grep -qF 'ci-fault-proxy: 502 CONNECT registry.npmjs.org:443' "$TEST_TMPDIR/fetch.log" ||
  grep -qF 'stand-in bun: the frozen install ran' "$TEST_TMPDIR/fetch.log"; then
  echo "fetch with no network exited $status; want 1, naming the unreachable registry with the proxy's 502:" >&2
  sed 's/^/  /' "$TEST_TMPDIR/fetch.log" >&2
  exit 1
fi
