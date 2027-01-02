s=0
( cd packages/envoy
echo "== vet"; go vet -tags testhooks ./dispatchops/... ./dispatchwire/... ./internal/dispatch/app/... ./internal/dispatch/api/... ./internal/dispatch/deliveryrank/... ./internal/dispatch/platform/... || exit 1
echo "== capture"; env | grep -c TEST_DATABASE_URL
go test -tags testhooks ./internal/dispatch/api/tests/routes -count=1 -timeout 20m -run '^TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit$' -args -capture-caller-answers -capture-caller-mounts 'GET /api/internal/projects/{key}/work,GET /api/internal/projects/{key}/held-tasks,GET /api/internal/projects/{key}/admission-block' 2>&1 | tail -60
exit ${PIPESTATUS[0]} ) || s=1
echo "== gazelle"; $BZ run --noshow_progress //:gazelle 2>&1 | tail -5
git add -A; git diff --cached --stat
git diff --cached --binary > /work/out/before-tests.patch
echo "== tests"
$BZ test --noshow_progress --keep_going --test_output=errors --local_test_jobs=6 \
  //packages/envoy/internal/dispatch/app/... //packages/envoy/internal/dispatch/deliveryrank:all //packages/envoy/internal/dispatch/api/tests/{routes,access,sight,rest,legion,delivery,projects}:all //packages/envoy/internal/dispatch/platform/routing:all //packages/envoy/internal/dispatch/api/core:all >/work/out/tests.log 2>&1 || s=1
grep -E '^//|^Executed|^ERROR' /work/out/tests.log
grep -E '^ *--- FAIL|_test\.go:[0-9]+:' /work/out/tests.log | cut -c1-600 | sort | uniq -c | sort -rn | head -150
exit $s
