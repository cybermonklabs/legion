# seeds-run.tmp.sh FROM MS PLANTFROM PLANTCOUNT : types, lint, 7 parts of MS milliseconds in each mode, then the planted faults
bun run typecheck > /tmp/types.txt 2>&1; echo "TYPES errors $(grep -c 'error TS' /tmp/types.txt)"; grep -E 'session-mail|session-service' /tmp/types.txt | cut -c1-250
(cd ../.. && node_modules/@biomejs/biome/bin/biome check --diagnostic-level=warn --max-diagnostics=30 packages/envoy-client/test/native/session-mail packages/envoy-client/src/__tests__/native-session-service*.test.ts) 2>&1 | tail -40; echo "BIOME done"
for mode in fanout-events public; do for part in 0 1 2 3 4 5 6; do
  bun seeds-wide.tmp.ts $(($1 + part * 100000)) 100000 $mode $2 > /tmp/wide-$mode-$part.txt 2>&1 &
done; done; wait
cat /tmp/wide-*.txt | grep -v '^played' | cut -c1-1500 | head -300
cat /tmp/wide-*.txt | grep '^played'
bun seeds-plants.tmp.ts $3 $4
