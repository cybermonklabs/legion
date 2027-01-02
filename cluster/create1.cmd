s=0
( cd packages/envoy
echo "== build"; go build ./... || exit 1
echo "== vet"; go vet -tags testhooks ./internal/dispatch/api/... ./internal/dispatch/app/... ./cmd/... || exit 1
echo "== documents"; go run -tags testhooks ./cmd/dispatch openapi || exit 1
git status --short | head -20 ) || exit 1
echo "== gazelle"; $BZ run --noshow_progress //:gazelle 2>&1 | tail -5
git add -A; git diff --cached --stat
git diff --cached --binary > /work/out/before-tests.patch
echo "== tests"
$BZ test --noshow_progress --keep_going --test_output=errors --local_test_jobs=6 \
  //packages/envoy/internal/dispatch/api/tests/{issues,issuelists,requests,legion,rest,routes,search,writes,going,dependencies,plain}:all //packages/envoy/internal/dispatch/upkeep:all //packages/envoy/internal/dispatch/api:all \
  //packages/envoy/internal/dispatch/api/core/... //packages/envoy/internal/dispatch/api/issues/... //packages/envoy/internal/dispatch/api/search/... \
  //packages/envoy/checks/... //packages/envoy/internal/dispatch/model:all //packages/envoy/cmd/dispatch:openapi_check //packages/envoy/cmd/dispatch:openapi_hooks_check //:gazelle_test >/work/out/tests.log 2>&1 || s=1
grep -E '^//|^Executed|^ERROR' /work/out/tests.log | grep -v PASSED
grep -E '^ *--- FAIL|^panic|_test\.go:[0-9]+:' /work/out/tests.log | grep -v "storetest: dispatch_test_run\|on clickhouse" | cut -c1-900 | sort | uniq -c | sort -rn | head -200
exit $s
