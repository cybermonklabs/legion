s=0
run() { local n=$1; shift; $BZ test --noshow_progress --keep_going --test_output=errors --local_test_jobs=${J:-6} "$@" >/work/out/$n.log 2>&1 || s=1
  echo "== $n $(date -u +%T)"; grep -aE '^//|^Executed|^ERROR' /work/out/$n.log | grep -v ' PASSED in ' | head -60; echo "passed: $(grep -acE '^//.* PASSED in ' /work/out/$n.log)"
  grep -aE '^ *--- FAIL|^panic' /work/out/$n.log | cut -c1-200 | sort | uniq -c
  grep -aE '_test\.go:[0-9]+:|DATA RACE|ran past' /work/out/$n.log | cut -c1-600 | sort | uniq -c | sort -rn | head -80; }
D=//packages/daemon/internal/daemon
I=//packages/daemon/internal
run daemon $D:all
run readers //packages/envoy/internal/dispatch/legion:all //packages/envoy/internal/dispatch/telemetry:all //packages/envoy/internal/contracts:all
exit $s
