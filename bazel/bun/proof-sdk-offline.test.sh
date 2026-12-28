#!/usr/bin/env bash
set -euo pipefail

fixture="$TEST_TMPDIR/invalid-fetch"
archive="$TEST_TMPDIR/invalid-fetch.tar.zst"
log="$TEST_TMPDIR/check.log"
mkdir -p "$fixture"
printf '%s\n' '# proof-sdk-offline fetch: the cold frozen install exited 17' \
  'ci-fault-proxy: pass CONNECT registry.npmjs.org:443' > "$fixture/proxy.log"
tar -C "$fixture" -cf - . | zstd -q -c > "$archive"

if bash bazel/bun/proof-sdk-offline.sh check "$archive" > "$log" 2>&1; then
  echo 'the offline SDK check accepted an archive from a failed install' >&2
  exit 1
fi
cat "$log"
grep -Fq "the fetch's log names no exit of 0 (17)" "$log"
