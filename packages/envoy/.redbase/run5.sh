set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run/'; }
echo "== new"
go build ./... && echo GREEN build
go vet ./internal/dispatch/changeplan && go vet -tags testhooks ./internal/dispatch/api/tests/going && echo GREEN vet
go test -count=1 ./internal/dispatch/changeplan 2>&1 | f | awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:/' | cut -c1-1500
go test -count=1 -timeout 25m -tags testhooks -run '^(TestARowWhoseItemLiesPastThePagesItsPlanReadsIsJudgedByItsWrite|TestAFastPlanChooses|TestAPartThatStaysFailed)' -v ./internal/dispatch/api/tests/going 2>&1 | f | awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:/' | cut -c1-1500
