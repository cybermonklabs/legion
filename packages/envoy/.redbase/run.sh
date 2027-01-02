set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run/'; }
echo "== new"
go build ./... && echo GREEN build
go vet ./agentloop ./going/agentwire ./internal/dispatch/changeplan ./internal/dispatch/goingagent ./internal/dispatch/api/going && go vet -tags testhooks ./internal/dispatch/api/tests/going ./internal/dispatch/api/apitest/... && echo GREEN vet
go test -count=1 ./agentloop ./going/agentwire ./going/question ./internal/dispatch/changeplan ./internal/dispatch/goingagent ./internal/dispatch/goingplan ./internal/dispatch/goingapi 2>&1 | f
go test -count=1 -timeout 25m -tags testhooks -run '^(TestAFastPlanChooses|TestALastQuestionAfterTheParts|TestAPartThatStaysFailed|TestThePlannerOffersTheSession|TestEveryListThatAPlan|TestARowWhoseItemLiesPast|TestAMessageRowNamesASession|TestZZRosterCalls)' -v ./internal/dispatch/api/tests/going 2>&1 | f | awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:|^ +[0-9]+: /'
echo "== rule a"
cp agentloop/parts.go "$OUT/parts-new.go"
cp .redbase/parts-rule-a.go.txt agentloop/parts.go
go test -count=1 -run 'TestOnePartThatNamesASessionUnsurely' ./agentloop 2>&1 | f
cp "$OUT/parts-new.go" agentloop/parts.go
echo "== old"
for x in .redbase/old/*.txt; do n=$(basename "$x" .txt); p=$(echo "$n" | sed 's#^agentloop_#agentloop/#; s#^going_agentwire_#going/agentwire/#; s#^internal_dispatch_api_going_#internal/dispatch/api/going/#; s#^internal_dispatch_changeplan_#internal/dispatch/changeplan/#; s#^internal_dispatch_goingagent_#internal/dispatch/goingagent/#'); cp "$x" "$p" && echo "old $p"; done
go test -count=1 -run 'TestALongRoster' ./internal/dispatch/changeplan 2>&1 | f
go test -count=1 -timeout 25m -tags testhooks -run '^(TestAFastPlanChooses|TestALastQuestionAfterTheParts|TestAPartThatStaysFailed)' ./internal/dispatch/api/tests/going 2>&1 | f
