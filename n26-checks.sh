set -e
p=./internal/dispatch
go test -count=1 -v -run '^(TestAnEarlierRowOnAnotherIssueLeavesTheAlsoOfALaterRowCompared|TestOnlyARowThatClosesOrReopensAnIssueUnderItExcusesMoreStops|TestARowThatLeavesTheParentAloneExcusesNoMoreStops)$' $p/goingplan 2>&1 | grep -E '^(=== RUN|--- |ok|FAIL|PASS)' | sed 's/^/MAIN-AND-STOPS: /'
go test -count=1 $p/goingplan
go test -tags testhooks -count=1 $p/goingplan
echo GOINGPLAN-TESTS-OK
go vet $p/goingplan/... $p/api/going/... $p/api/tests/going/...
go vet -tags testhooks $p/goingplan/... $p/api/going/... $p/api/tests/going/...
echo VET-BOTH-OK
test -z "$(gofmt -l $p/goingplan $p/api/going $p/api/tests/going)" && echo GOFMT-OK
cp ../../n26-red-review.go.txt $p/goingplan/review.go
if go test -count=1 -v -run '^(TestOnlyARowThatClosesOrReopensAnIssueUnderItExcusesMoreStops|TestARowThatLeavesTheParentAloneExcusesNoMoreStops)$' $p/goingplan > /tmp/red.log 2>&1; then
  echo STOPS-RED-MISSING; cat /tmp/red.log; exit 1
fi
sed 's/^/STOPS-RED: /' /tmp/red.log
echo STOPS-RED-OK
