set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run/'; }
db='^(TestAFastPlanChooses|TestALastQuestionAfterTheParts|TestAPartThatStaysFailed|TestThePlannerOffersTheSession|TestEveryListThatAPlan|TestARowWhoseItemLiesPast|TestAMessageRowNamesASession|TestTheTypedWorkflowSendsAnIssuesMessage|TestACommandBarMessageIsWritten|TestZZRosterCalls)'
echo "== new"
go build ./... && echo GREEN build
go vet ./internal/dispatch/changeplan && go vet -tags testhooks ./internal/dispatch/api/tests/going && echo GREEN vet
go test -count=1 ./agentloop ./internal/dispatch/changeplan ./internal/dispatch/goingagent 2>&1 | f | awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:/' | cut -c1-1500
[ -n "$NODB" ] || go test -count=1 -timeout 25m -tags testhooks -run "$db" -v ./internal/dispatch/api/tests/going 2>&1 | f | awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:|^ +[0-9]+: /'
echo "== before early"
cp internal/dispatch/changeplan/fill.go "$OUT/fill-new.go"
cp .redbase/pre-early/fill.go.txt internal/dispatch/changeplan/fill.go
go test -count=1 -run 'TestTheRosterOfASessionThatTheWriteNeeds' ./internal/dispatch/changeplan 2>&1 | f | cut -c1-1500
[ -n "$NODB" ] || go test -count=1 -timeout 25m -tags testhooks -run '^TestAFastPlanChooses' ./internal/dispatch/api/tests/going 2>&1 | f | awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:|^ +[0-9]+: /'
cp "$OUT/fill-new.go" internal/dispatch/changeplan/fill.go
echo "== failed part kept"
cp agentloop/parts.go "$OUT/parts-new.go"
python3 -I - <<'EOF'
p = "agentloop/parts.go"
s = open(p).read()
cut = "\t\t\tcase got.Fault != \"\":\n\t\t\t\tfound.Fault, found.Detail = got.Fault, got.Detail\n\t\t\t\tstop()\n"
assert s.count(cut) == 1
open(p, "w").write(s.replace(cut, ""))
EOF
go test -count=1 -timeout 25m -tags testhooks -run '^TestAPartThatStaysFailed' ./internal/dispatch/api/tests/going 2>&1 | f | awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:/'
cp "$OUT/parts-new.go" agentloop/parts.go
