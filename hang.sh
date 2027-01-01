set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy
one() {
  for i in $(seq 1 "$2"); do
    o=/work/tmp/o.$1.$i
    timeout -k 2 45 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline tests/codex-native-mail.test.ts tests/codex-native-recovery.test.ts ${FILTER:+-t "$FILTER"} > "$o" 2>&1
    c=$?
    if [ $c = 0 ]; then echo "GREEN"; else echo "RED $1 $i exit $c"; echo "---- $1 $i"; tail -${TAIL:-40} "$o"; fi
    rm -f "$o"
  done
}
for w in $(seq 1 "$1"); do one "$w" "$2" > "/work/tmp/w.$w" & done
wait
cat /work/tmp/w.* | grep -cx GREEN | sed 's/^/GREENS /'
cat /work/tmp/w.* | grep '^RED' 
cat /work/tmp/w.* | grep -vx GREEN | head -400
