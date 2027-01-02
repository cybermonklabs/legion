s=0
( cd packages/envoy
echo "== vet"; go vet -tags testhooks ./internal/dispatch/api/legion ./internal/dispatch/api/issues ./internal/dispatch/api/tests/legion ./internal/dispatch/api/tests/delivery || exit 1
echo "== five times"; go test -tags testhooks ./internal/dispatch/api/tests/legion -count=5 -timeout 15m -run '^(TestTheAdmissionBlock.*|TestTheOrderOfAnAdmissionBlock.*)$' -v 2>&1 | grep -aE '^(ok|FAIL|panic)|^ *--- (FAIL|PASS)|_test.go:[0-9]+:' | grep -v storetest | cut -c1-400 | sort | uniq -c | sort -rn | head -40
go test -tags testhooks ./internal/dispatch/api/tests/delivery -count=3 -timeout 15m -run '^TestTheWork|^TestTheThreeReads|^TestTheRanks' -v 2>&1 | grep -aE '^(ok|FAIL|panic)|^ *--- (FAIL|PASS)|_test.go:[0-9]+:' | grep -v storetest | cut -c1-400 | sort | uniq -c | sort -rn | head -40
echo "== controls"
sed -i 's/Trees: admission.Trees, //' internal/dispatch/api/legion/project_calls.go; git diff --stat | tail -1
go test -tags testhooks ./internal/dispatch/api/tests/legion -count=1 -run '^TestTheAdmissionBlockOfAProjectIsItsEntryInTheListOfToday$' 2>&1 | grep -aE '^(ok|FAIL)|_test.go:[0-9]+: ' | grep -v storetest | cut -c1-300 | head -3
git checkout -q internal/dispatch/api/legion/project_calls.go
sed -i 's/legion.ListAdmissionBlocks(ctx, tx)/legion.ListAdmissionBlocks(ctx, s.Deps.Store.Pool)/' internal/dispatch/api/legion/project_calls.go; git diff --stat | tail -1
go test -tags testhooks ./internal/dispatch/api/tests/legion -count=1 -run '^TestTheAdmissionBlockIsReadFromOneSnapshot$' 2>&1 | grep -aE '^(ok|FAIL)|_test.go:[0-9]+: |vet|cannot' | grep -v storetest | cut -c1-300 | head -5
git checkout -q internal/dispatch/api/legion/project_calls.go ) || s=1
echo "== tests"
$BZ test --noshow_progress --keep_going --test_output=errors --local_test_jobs=6 //packages/envoy/internal/dispatch/api/tests/{legion,delivery,issues,routes,sight}:all //packages/envoy/checks/... //:gazelle_test //packages/envoy/internal/dispatch/architecture/notes:all >/work/out/tests.log 2>&1 || s=1
grep -E '^//|^Executed|^ERROR' /work/out/tests.log | grep -v PASSED
exit $s
