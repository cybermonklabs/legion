s=0; f=packages/envoy/internal/dispatch/api/legion/project_calls.go
run() { ( cd packages/envoy && go test -tags testhooks ./internal/dispatch/api/tests/legion -count=$1 -timeout 20m -run '^(TestLegionOutageRecoversALostAnswer|TestARaiseRefusesEachDaemonRouteBeforeItCommits)$' 2>&1 | grep -aE '^(ok|FAIL|panic)|^ *--- FAIL|_test.go:[0-9]+: |^internal|error' | grep -v 'storetest' | cut -c1-400 | head -12 ); }
echo "== three times"; run 3
echo "== control: an outage's answer is not recovered"
perl -0pi -e 's/, Recovery: routing\.Recover\(.*?routing\.ReplaysLost\)\}\),/}),/s' $f; git diff --stat | tail -1; run 1; git checkout -q $f
echo "== control: the recovered answer is an empty record"
sed -i 's/OutageAnswer{Body: point.Answer}/OutageAnswer{}/' $f; git diff --stat | tail -1; run 1; git checkout -q $f
$BZ test --noshow_progress --keep_going --test_output=errors --local_test_jobs=6 //packages/envoy/internal/dispatch/api/tests/legion:all //packages/envoy/cmd/dispatch-side-by-side:all //:gazelle_test >/work/out/tests.log 2>&1 || s=1
grep -E '^//|^Executed|^ERROR' /work/out/tests.log
exit $s
