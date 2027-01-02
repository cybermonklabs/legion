set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run|^=== (RUN|PAUSE|CONT)/'; }
show() { awk '/^(--- |ok|FAIL|PASS|\?)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:/' | cut -c1-1500; }
t='^(TestBlockEditsRefuseWhatTheyCannotWrite|TestABlockEditBesideAnAskBlockOpensNoAskAndChangesNoneThatStands|TestTheUndoOfABlockTakenOutAfterAnAskBlockPutsItBack|TestBlockEditsWriteTheBlocksAndAnswerTheBodyThatPutsThemBack)$'
echo "== probe"
go vet -tags testhooks ./internal/dispatch/api/tests/documents && echo GREEN vet
go test -count=1 -timeout 25m -tags testhooks -run "$t" -v ./internal/dispatch/api/tests/documents 2>&1 | f | show
