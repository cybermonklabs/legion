#!/usr/bin/env bash
set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /tmp/install.txt 2>&1 || { tail -20 /tmp/install.txt; exit 1; }
cd packages/envoy-client
D=test/native/session-count
bun $D/count.ts > /tmp/starts.txt || exit 1
wc -l < /tmp/starts.txt
while read -r s; do for p in 1 2 3 4 5 6; do printf '%s\0' "$s|$p"; done; done < /tmp/starts.txt | xargs -0 -P 14 -I{} bash -c 'IFS="|" read -r s p <<< "$1"; bun '$D'/count.ts "$s" 3 "$p" 6 2>&1 | tail -3 | sed "s/^/COUNT /" || echo "COUNT-FAILED $1"' _ {}
echo COUNT-DONE
