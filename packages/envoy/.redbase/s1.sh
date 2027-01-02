set +e; set -o pipefail
f() { awk '!/go: downloading|^=== (RUN|PAUSE|CONT)/'; }
show() { awk '/^panic|^(--- |    --- |ok|FAIL|PASS|\?)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:/' | cut -c1-1500; }
Q=./going/question
echo "== new"
go build ./going/... ./internal/dispatch/goingagent && echo GREEN build
go vet $Q && echo GREEN vet
go test -count=1 $Q 2>&1 | f | show
go test -count=1 -run 'TestAnAnswerShowsATimeAsTheLinkItEndsAsAndTakesNoWordBack|TestANumberThatAnItemGivesForSomethingElseIsRefused|TestTheStreamShowsAnAddressOnlyOnceItIsWhole|TestTheStreamReadsAnAnswerInWorkThatGrowsWithItsLength|TestANumberNoItemHoldsIsRefusedAndTheAnswerWrittenAgain' -v $Q 2>&1 | f | show
go test -count=1 ./internal/dispatch/goingagent 2>&1 | f | show
echo "== control: the old stream"
cp going/question/write.go "$OUT/write-new.go"
cp .redbase/write.go.base going/question/write.go
go test -count=1 -run 'TestAnAnswerShowsATimeAsTheLinkItEndsAsAndTakesNoWordBack' -v $Q 2>&1 | f | show
cp "$OUT/write-new.go" going/question/write.go
