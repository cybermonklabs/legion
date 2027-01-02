s=0
( cd packages/envoy && go vet -tags testhooks ./internal/dispatch/api/tests/legion ./internal/dispatch/app ) 2>&1 | grep -v downloading || true
( cd packages/envoy && go run -tags testhooks ./cmd/dispatch openapi 2>&1 | grep -v downloading ); echo "== documents"; git status --short | head
( cd packages/envoy && go test -tags testhooks ./internal/dispatch/api/tests/legion -count=3 -timeout 20m -run '^(TestLegionOutageRecoversALostAnswer|TestARaiseRefusesEachDaemonRouteBeforeItCommits)$' 2>&1 | grep -aE '^(ok|FAIL|panic)|^ *--- FAIL|_test.go:[0-9]+: ' | grep -v 'storetest' | cut -c1-500 | head -30 )
$BZ test --noshow_progress --keep_going --test_output=errors --local_test_jobs=6 //packages/envoy/internal/dispatch/api/tests/legion:all //packages/envoy/internal/dispatch/app:all //packages/envoy/internal/dispatch/app/...:all //:gazelle_test >/work/out/tests.log 2>&1 || s=1
grep -E '^//|^Executed|^ERROR' /work/out/tests.log | grep -v PASSED
exit $s
