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
c=0
echo "== architecture"; go run ./cmd/architecture-check ../../.dispatch/architecture || c=1
exit $c ) || s=1
echo "== gazelle"; $BZ run --noshow_progress //:gazelle 2>&1 | tail -5
save rest
git diff --stat $START HEAD
git diff --binary $START HEAD > /work/out/before-tests.patch
echo "== tests"
$BZ test --noshow_progress --keep_going --test_output=errors --experimental_ui_max_stdouterr_bytes=200000000 --local_test_jobs=6  \
  //packages/envoy/internal/dispatch/app/... \
  //packages/envoy/internal/dispatch/api/tests/{routes,access,sight,rest,legion,projects}:all \
  //packages/envoy/internal/dispatch/api/tests/delivery:all \
  //packages/envoy/internal/dispatch/api/tests/{issues,closes}:all \
  //packages/envoy/internal/dispatch/deliveryrank:all \
  //packages/envoy/internal/dispatch/api/apicode:all \
  //:release_paths_test \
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
grep -a -A12 'refusal(s) written with a code' /work/out/tests.log
tr -d '\026\017\016' < /work/out/tests.log | grep -aE '^ *--- FAIL|^panic|_test\.go:[0-9]+:' | grep -v "storetest: dispatch_test_run\|on clickhouse" | cut -c1-900 | sort | uniq -c | sort -rn | head -200
echo "== control: the same tests over the code of before"
git checkout -q 48f8cfcc51c01cf57b0aef60fe64b9e9e14e484d -- packages/envoy/internal/dispatch/api/legion/project_calls.go
sed -i 's/if reads == readLimit {/if readLimit < 0 {/' packages/envoy/internal/dispatch/deliveryrank/answer.go
git diff --stat HEAD
$BZ test --noshow_progress --keep_going --test_output=errors --local_test_jobs=6 --test_filter='TestReadOpenRanksStops|TestTheOrderOfAnAdmissionBlock|TestTheAdmissionBlockIs' \
  //packages/envoy/internal/dispatch/deliveryrank:all //packages/envoy/internal/dispatch/api/tests/legion:all >/work/out/control.log 2>&1
tr -d '\026\017\016' < /work/out/control.log | grep -aE '^ *--- (FAIL|PASS)|_test\.go:[0-9]+:' | cut -c1-400 | sort | uniq -c | head -60
exit $s
