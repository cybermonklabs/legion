set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run|^=== (RUN|PAUSE|CONT)/'; }
show() { awk '/^(--- |ok|FAIL|PASS|\?)|_test\.go:[0-9]+:|ZZ|\.go:[0-9]+:[0-9]+:/' | cut -c1-1500; }
D=internal/dispatch/docs
n12='^TestAMoveWhoseWordsCannotBeReadIsAnErrorAndNoRemoval$'
s2='^(TestABlockEditOfMoreRunsThanItsDocumentTakesIsRefusedBeforeItRendersTheDocumentAgain|TestBlockRewritesGiveTheTextAfterEachBlockAndEachRun|TestABlockRewriteKeepsAnIDOnlyOnTheBlockItsOwnEditWrites|TestBlockRewritesRefuseWhatTheyCannotMakeExactly)$'
echo "== new"
go build ./... && echo GREEN build
go vet -tags testhooks ./internal/dispatch/changeplan ./$D ./internal/dispatch/api/documents ./internal/dispatch/api/tests/documents && echo GREEN vet
go test -count=1 -tags testhooks ./internal/dispatch/changeplan 2>&1 | f | show
go test -count=1 -timeout 30m -tags testhooks -run "$s2" -v ./$D 2>&1 | f | show
echo "== new measure"
go test -count=1 -timeout 30m -tags testhooks -run '^TestZZRewriteMeasure$' -v ./$D 2>&1 | f | show
echo "== base N12"
cp internal/dispatch/changeplan/edits.go "$OUT/edits-new.go"
cp .redbase/base/internal_dispatch_changeplan_edits.go.txt internal/dispatch/changeplan/edits.go
go test -count=1 -tags testhooks -run "$n12" ./internal/dispatch/changeplan 2>&1 | f | show
cp "$OUT/edits-new.go" internal/dispatch/changeplan/edits.go
echo "== base S2"
cp $D/block_rewrite.go "$OUT/rewrite-new.go"
cp .redbase/base/block_rewrite_s2.go.txt $D/block_rewrite.go
cp .redbase/shim_rewrite_work.go.txt $D/zz_shim_test.go
go test -count=1 -timeout 30m -tags testhooks -run "$s2" -v ./$D 2>&1 | f | show
echo "== base measure"
go test -count=1 -timeout 30m -tags testhooks -run '^TestZZRewriteMeasure$' -v ./$D 2>&1 | f | show
cp "$OUT/rewrite-new.go" $D/block_rewrite.go
rm -f $D/zz_shim_test.go
