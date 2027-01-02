s=0
git config user.name cluster; git config user.email cluster@example.invalid
START=$(git rev-parse HEAD)
( cd packages/envoy; go run -tags testhooks ./cmd/dispatch openapi ) || exit 1
git add -A; git commit -q --no-verify -m documents || true
git diff --stat $START HEAD
git diff --binary $START HEAD > /work/out/before-tests.patch
$BZ test --noshow_progress --keep_going --test_output=errors --experimental_ui_max_stdouterr_bytes=200000000 --local_test_jobs=6  \
  //packages/envoy/internal/dispatch/app/... \
  //packages/envoy/internal/dispatch/api/tests/{routes,rest}:all \
  //packages/envoy/internal/dispatch/api/tests/sight:sight_walk_7_test \
  //packages/envoy/internal/dispatch/platform/routing:all \
  //packages/envoy/internal/dispatch/routes:all \
  //packages/envoy/dispatchops/... \
  //packages/daemon/internal/dispatch:api_document_test \
  //packages/envoy/cmd/dispatch:openapi_check \
  //packages/envoy/cmd/dispatch:openapi_hooks_check \
  //:gazelle_test \
  //:changelog_fragments_test >/work/out/tests.log 2>&1 || s=1
grep -aE '^//|^Executed|^ERROR' /work/out/tests.log
grep -a -A12 'refusal(s) written with a code' /work/out/tests.log
tr -d '\026\017\016' < /work/out/tests.log | grep -aE '^ *--- FAIL|^panic|_test\.go:[0-9]+:' | grep -v "storetest: dispatch_test_run\|on clickhouse" | cut -c1-900 | sort | uniq -c | sort -rn | head -200
exit $s
