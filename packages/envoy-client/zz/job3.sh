NEW=$(cat zz/new.txt)
P=$PWD
(bun run typecheck > /tmp/types.log 2>&1; echo "types exit $?" >> /tmp/types.log) &
(bunx biome check $(grep "ts$" zz/changed.txt) > /tmp/biome.log 2>&1; echo "biome exit $?" >> /tmp/biome.log) &
wait
for s in 1 5001 11001; do SECONDS=240 bun zz/same.ts "$P/src/native" 4000 80 $s > /tmp/same$s.log 2>&1 & done
bun zz/sweep.ts 9 $NEW > /tmp/sweep.log 2>&1 &
bun test --timeout 60000 $(ls src/__tests__/native-session*.test.ts) src/__tests__/native-row.test.ts src/__tests__/native-hand-over.test.ts > /tmp/step.log 2>&1; echo "step exit $?" >> /tmp/step.log
wait
timeout 900 bun test --timeout 120000 $(ls src/__tests__/native-role*.test.ts) > /tmp/role.log 2>&1; echo "role exit $?" >> /tmp/role.log
D=zz/before; mkdir -p $D/src/__tests__ $D/test && cp -r zz/old/src/. $D/src/ && cp -r test/native $D/test/native && for f in $NEW; do cp $f $D/src/__tests__/; done
(cd $D && bun test --timeout 60000 $(ls -d ./src/__tests__/*.test.ts) > /tmp/before.log 2>&1)
echo "=== before"; grep '^(fail)\|^ *[0-9]* pass\|^ *[0-9]* fail\|^Ran\|^error' /tmp/before.log
echo "=== types"; tail -12 /tmp/types.log; echo "=== biome"; tail -60 /tmp/biome.log | cut -c1-200
echo "=== step"; grep '(fail)\|^ *[0-9]* pass\|^ *[0-9]* fail\|^Ran\|^error\|exit' /tmp/step.log
echo "=== role"; grep '(fail)\|^ *[0-9]* pass\|^ *[0-9]* fail\|^Ran\|^error\|exit' /tmp/role.log
echo "=== same"; cat /tmp/same*.log | cut -c1-1000
echo "=== sweep"; grep -v ' SEEN by' /tmp/sweep.log; echo "=== seen"; grep ' SEEN by' /tmp/sweep.log
echo "=== BLOB"; gzip -c /tmp/sweep.json | base64 -w 0; echo; echo "=== END"
