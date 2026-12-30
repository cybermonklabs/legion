NEW=$(git status --short . 2>/dev/null | awk '/^\?\?/{print $2}' | sed 's#packages/envoy-client/##' | grep '__tests__.*test.ts$')
NEW=${NEW:-$(cat zz/new.txt)}
echo "NEW: $NEW"
(bun run typecheck > /tmp/types.log 2>&1; echo "types exit $?" >> /tmp/types.log) &
(bunx biome check $NEW src/native test/native/session-bench.ts > /tmp/biome.log 2>&1; echo "biome exit $?" >> /tmp/biome.log) &
bun test --timeout 60000 $NEW > /tmp/new.log 2>&1
(for f in src/__tests__/native-session*.test.ts src/__tests__/native-row.test.ts src/__tests__/native-hand-over.test.ts; do echo $f; done | xargs -P 3 -n 6 bun test --timeout 60000 > /tmp/step.log 2>&1) &
for s in 1 5001 9001; do SECONDS=240 bun zz/same.ts "$PWD/src/native" 3000 80 $s > /tmp/same$s.log 2>&1 & done
(bun zz/sweep.ts 7 $NEW > /tmp/sweep.log 2>&1) &
wait
echo "=== types"; tail -30 /tmp/types.log
echo "=== biome"; tail -80 /tmp/biome.log
echo "=== new"; grep -v '^\s*at ' /tmp/new.log | head -500
echo "=== step"; grep '(fail)\|^ *[0-9]* pass\|^ *[0-9]* fail' /tmp/step.log
echo "=== same"; cat /tmp/same*.log | cut -c1-2500
echo "=== sweep"; cat /tmp/sweep.log
