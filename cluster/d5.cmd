$BZ test --noshow_progress --keep_going --test_output=errors //packages/daemon/internal/api:all //packages/daemon/internal/dispatch:all //packages/contracts:all >/work/out/tests.log 2>&1; s=$?
grep -E '^//|^Executed|^ERROR' /work/out/tests.log
grep -E '^ *--- FAIL|_test\.go:[0-9]+:' /work/out/tests.log | grep -v ':1285:\|:1286:' | cut -c1-700 | head -60
exit $s
