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
grep -Fx -- '--frozen-lockfile --ignore-scripts' "$TEST_TMPDIR/status-0/bun.log"
