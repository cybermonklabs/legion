set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run/'; }
echo "== new"
go build ./... && echo GREEN build
go vet ./agentloop ./going/agentwire ./internal/dispatch/changeplan ./internal/dispatch/goingagent ./internal/dispatch/api/going && go vet -tags testhooks ./internal/dispatch/api/tests/going ./internal/dispatch/api/apitest/... && echo GREEN vet
go test -count=1 ./agentloop ./going/agentwire ./going/question ./internal/dispatch/changeplan ./internal/dispatch/goingagent ./internal/dispatch/goingplan ./internal/dispatch/goingapi 2>&1 | f
go test -count=1 -timeout 25m -tags testhooks -run '^(TestAFastPlanChooses|TestALastQuestionAfterTheParts|TestAPartThatStaysFailed|TestThePlannerOffersTheSession|TestEveryListThatAPlan|TestARowWhoseItemLiesPast|TestAMessageRowNamesASession|TestZZRosterCalls|TestTheTypedWorkflowSendsAnIssuesMessage|TestACommandBarMessageIsWritten)' -v ./internal/dispatch/api/tests/going 2>&1 | f | awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:|^ +[0-9]+: /'
