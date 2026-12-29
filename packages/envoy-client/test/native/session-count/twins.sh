#!/usr/bin/env bash
# The search's own test at two events, then every pair of states that the key takes for one, played on from both.
set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /tmp/install.txt 2>&1 || { tail -20 /tmp/install.txt; exit 1; }
cd packages/envoy-client
LEGION_TEST_SESSION_DEPTH=2 bun test --timeout 600000 src/__tests__/native-session-orders.test.ts 2>&1 | tail -30
echo "DEPTH2 ${PIPESTATUS[0]}"
cat > test/native/session-count/twins.ts <<'T'
import type { StartName } from "../session-orders/starts";
import { compareTwins } from "../session-orders/twins";
const start = process.argv[2] as StartName;
console.log("TWINS", start, JSON.stringify(compareTwins(start, 2, 1)));
T
bun test/native/session-count/count.ts | xargs -d '\n' -P 7 -I{} bun test/native/session-count/twins.ts {}
echo "TWINS-DONE $?"
