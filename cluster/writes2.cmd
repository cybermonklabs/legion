s=0
git config user.name cluster; git config user.email cluster@example.invalid
save() { git add -A; git commit -q --no-verify -m "$1" || true; }
( cd packages/envoy
echo "== build"; go build ./dispatchops/... ./dispatchwire/... ./internal/dispatch/app ./cmd/dispatch || exit 1
echo "== vet"; go vet -tags testhooks ./dispatchops/... ./dispatchwire/... ./internal/dispatch/app/... ./internal/dispatch/api/... ./internal/dispatch/deliveryrank/... ./internal/dispatch/platform/... || exit 1
echo "== documents"; go run -tags testhooks ./cmd/dispatch openapi || exit 1
git status --short | head -20 ) || s=1
START=$(git rev-parse HEAD)
save documents
( cd packages/envoy
echo "== capture"
go test -tags testhooks ./internal/dispatch/api/tests/routes -count=1 -timeout 20m -run '^TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit$' -args -capture-caller-answers -capture-caller-mounts 'GET /api/internal/projects/{key}/work,GET /api/internal/projects/{key}/held-tasks,GET /api/internal/projects/{key}/admission-block,PUT /api/internal/projects/{key}/controller,PUT /api/internal/projects/{key}/fence,POST /api/internal/projects/{key}/outages,GET /api/internal/repositories/{owner}/{repo},POST /api/v2/projects/{key}/delivery-rank,POST /api/v1/projects/{key}/delivery-rank' 2>&1 | tail -60
c=${PIPESTATUS[0]}
echo "== architecture"; go run ./cmd/architecture-check ../../.dispatch/architecture || c=1
exit $c ) || s=1
echo "== gazelle"; $BZ run --noshow_progress //:gazelle 2>&1 | tail -5
save rest
git diff --stat $START HEAD
git diff --binary $START HEAD > /work/out/before-tests.patch
echo "== tests"
$BZ test --noshow_progress --keep_going --test_output=errors --experimental_ui_max_stdouterr_bytes=200000000 --local_test_jobs=6  \
  //packages/envoy/internal/dispatch/app/... \
  //packages/envoy/internal/dispatch/api/tests/{routes,access,sight,rest,legion,projects,issues,issuestate,writes,requests,github,closes,conversations}:all \
  //packages/envoy/internal/dispatch/api/tests/delivery:all \
  //packages/envoy/internal/dispatch/platform/routing:all \
  //packages/envoy/internal/dispatch/api/core:all \
  //packages/envoy/checks/... \
  //packages/envoy/internal/dispatch/architecture/notes:all \
  //packages/envoy/internal/dispatch/routes:all \
  //packages/envoy/dispatchwire/... \
  //packages/envoy/dispatchops/... \
  //packages/daemon/internal/dispatch:api_document_test \
  //packages/envoy/cmd/dispatch:openapi_check \
  //packages/envoy/cmd/dispatch:openapi_hooks_check \
  //:gazelle_test \
  //:changelog_fragments_test >/work/out/tests.log 2>&1 || s=1
grep -E '^//|^Executed|^ERROR' /work/out/tests.log | grep -v PASSED
tr -d '\026\017\016' </work/out/tests.log | grep -a -A60 'refusal(s) written with a code'
tr -d '\026\017\016' </work/out/tests.log | grep -aE '^ *--- FAIL|^panic|_test\.go:[0-9]+:' | grep -v "storetest: dispatch_test_run\|on clickhouse" | cut -c1-900 | sort | uniq -c | sort -rn | head -200
exit $s
