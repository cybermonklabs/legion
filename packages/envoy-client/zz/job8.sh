NEW=$(cat zz/new.txt); P=$PWD; T=$(grep "ts$" zz/changed.txt)
STEP="$(ls src/__tests__/native-session*.test.ts) src/__tests__/native-row.test.ts src/__tests__/native-hand-over.test.ts"
(bun run typecheck > /tmp/types.log 2>&1; echo "types exit $?" >> /tmp/types.log) &
(bunx biome check $T > /tmp/biome.log 2>&1; echo "biome exit $?" >> /tmp/biome.log) &
wait
bun test --timeout 60000 $STEP > /tmp/step.log 2>&1; echo "step exit $?" >> /tmp/step.log
bun test --timeout 60000 $(ls src/__tests__/native-follows-{debts,removals,restored}.test.ts) > /tmp/follows3.log 2>&1; echo "follows3 exit $?" >> /tmp/follows3.log
bun test --timeout 60000 $(ls src/__tests__/native-{follows,list,mailbox}*.test.ts) > /tmp/others.log 2>&1; echo "others exit $?" >> /tmp/others.log
bash zz/neutral.sh > /tmp/neutral.log 2>&1
for s in 1 5001; do SECONDS=240 bun zz/same.ts "$P/src/native" 4000 80 $s > /tmp/same$s.log 2>&1 & done
for s in 1 5001 11001; do SECONDS=240 bun zz/same.ts "$P/zz/neutral/src/native" 4000 80 $s > /tmp/neutral$s.log 2>&1 & done
bun zz/sweep.ts 9 $NEW > /tmp/sweep.log 2>&1
cp /tmp/sweep.json /tmp/new.json
wait
ONLY=$(seq -s, 1001 1120) bun zz/sweep.ts 12 $STEP > /tmp/all.log 2>&1
python3 zz/hand/hand.py $P/zz/hand /tmp/new.json $P > /tmp/hand.log 2>&1
mkdir -p /tmp/f && cp zz/hand/run.py /tmp/f/ && cp zz/hand/res/faults.json /tmp/f/
timeout 900 bun test --timeout 120000 $(ls src/__tests__/native-role*.test.ts) > /tmp/role.log 2>&1; echo "role exit $?" >> /tmp/role.log
POD_LOCK=/tmp/pod.lock python3 /tmp/f/run.py $(realpath ../..) /tmp/f/faults.json > /tmp/faults.log 2>&1; echo "faults exit $?" >> /tmp/faults.log
cp zz/hand/res/older.json /tmp/f/older.json; POD_LOCK=/tmp/pod.lock python3 /tmp/f/run.py $(realpath ../..) /tmp/f/older.json > /tmp/older.log 2>&1; echo "older exit $?" >> /tmp/older.log
S='^(fail)\|^ *[0-9]* pass\|^ *[0-9]* fail\|^Ran\|^error\|exit'
echo "=== types"; tail -12 /tmp/types.log; echo "=== biome"; tail -40 /tmp/biome.log | cut -c1-200
echo "=== step"; grep "$S" /tmp/step.log; echo "=== role"; grep "$S" /tmp/role.log
echo "=== follows3"; grep "$S" /tmp/follows3.log; echo "=== others"; grep "$S" /tmp/others.log
echo "=== same"; grep -h played /tmp/same*.log; echo "=== neutral"; cat /tmp/neutral.log /tmp/neutral[0-9]*.log | cut -c1-900
echo "=== all"; grep -v ' SEEN by' /tmp/all.log | cut -c1-300
echo "=== hand"; cut -c1-300 /tmp/hand.log
echo "=== faults"; grep '^FOUND\|^NOT FOUND\|^found\|^baseline\|exit' /tmp/faults.log | cut -c1-420
echo "=== older"; grep '^FOUND\|^NOT FOUND\|^found\|^baseline\|exit' /tmp/older.log | cut -c1-500
echo "=== baseline"; sed -n '/^baseline did not pass/,/^NOT FOUND/p' /tmp/faults.log | grep -v '^(pass)' | cut -c1-300 | sed -n 1,60p
echo "=== FILES"; tar -cz -C /tmp new.json f/faults.json f/faults-results.json -C $P/zz/hand/res table.md | base64 -w 0; echo; echo "=== END"
