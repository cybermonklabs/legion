set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run/'; }
show() { awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:/' | cut -c1-1200; }
s4='^TestBlockEditsRefuseWhatTheyCannotWrite$'
n12='^TestAMoveWhoseWordsCannotBeReadIsAnErrorAndNoRemoval$'
echo "== new"
go build ./... && echo GREEN build
go vet ./internal/dispatch/changeplan ./internal/dispatch/docs ./internal/dispatch/api/documents && go vet -tags testhooks ./internal/dispatch/api/tests/documents && echo GREEN vet
go test -count=1 ./internal/dispatch/changeplan 2>&1 | f | show
go test -count=1 -timeout 25m -tags testhooks -run "$s4" ./internal/dispatch/api/tests/documents 2>&1 | f | show
echo "== base S4"
cp internal/dispatch/api/documents/artifact_block_edits.go "$OUT/route-new.go"
cp .redbase/base/internal_dispatch_api_documents_artifact_block_edits.go.txt internal/dispatch/api/documents/artifact_block_edits.go
go test -count=1 -timeout 25m -tags testhooks -run "$s4" ./internal/dispatch/api/tests/documents 2>&1 | f | show
cp "$OUT/route-new.go" internal/dispatch/api/documents/artifact_block_edits.go
echo "== base N12"
cp internal/dispatch/changeplan/edits.go "$OUT/edits-new.go"
cp .redbase/base/internal_dispatch_changeplan_edits.go.txt internal/dispatch/changeplan/edits.go
go test -count=1 -run "$n12" ./internal/dispatch/changeplan 2>&1 | f | show
cp "$OUT/edits-new.go" internal/dispatch/changeplan/edits.go
