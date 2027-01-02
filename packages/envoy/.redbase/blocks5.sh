set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run|^=== (RUN|PAUSE|CONT)/'; }
show() { awk '/^(--- |    --- |ok|FAIL|PASS|\?)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:/' | cut -c1-1500; }
D=internal/dispatch/docs
R=internal/dispatch/api/documents/artifact_block_edits.go
t='^(TestBlockEditsRefuseWhatTheyCannotWrite|TestABlockEditBesideAnAskBlockOpensNoAskAndChangesNoneThatStands|TestTheUndoOfABlockTakenOutAfterAnAskBlockPutsItBack|TestBlockEditsWriteTheBlocksAndAnswerTheBodyThatPutsThemBack)$'
r='^(TestABlockEditOfMoreRunsThanItsDocumentTakesIsRefusedBeforeItRendersTheDocumentAgain|TestBlockRewritesGiveTheTextAfterEachBlockAndEachRun|TestABlockRewriteKeepsAnIDOnlyOnTheBlockItsOwnEditWrites|TestBlockRewritesRefuseWhatTheyCannotMakeExactly)$'
echo "== new"
go build ./... && echo GREEN build
go vet -tags testhooks ./$D ./internal/dispatch/api/documents ./internal/dispatch/api/tests/documents && echo GREEN vet
go test -count=1 -timeout 25m -tags testhooks -run "$r" ./$D 2>&1 | f | show
go test -count=1 -timeout 25m -tags testhooks -run "$t" -v ./internal/dispatch/api/tests/documents 2>&1 | f | show
go test -count=1 -timeout 25m -tags testhooks -run 'BlockEdit|DirectEdit|Undo' ./internal/dispatch/api/tests/documents 2>&1 | f | show
echo "== control: no ask comparison in RewriteBlocks"
cp $D/block_rewrite.go "$OUT/rewrite-new.go"
cp .redbase/base/head_block_rewrite.go.txt $D/block_rewrite.go
go test -count=1 -timeout 25m -tags testhooks -run "$t" -v ./internal/dispatch/api/tests/documents 2>&1 | f | show
cp "$OUT/rewrite-new.go" $D/block_rewrite.go
echo "== control: the route of the head (Undo beside the ask block)"
cp $R "$OUT/route-new.go"
cp .redbase/base/head_artifact_block_edits.go.txt $R
go test -count=1 -timeout 25m -tags testhooks -run "$t" -v ./internal/dispatch/api/tests/documents 2>&1 | f | show
cp "$OUT/route-new.go" $R
echo "== control: no route check of the edit text"
python3 - "$R" <<'EOF'
import sys
p=sys.argv[1]; s=open(p).read()
old='		if holdsAskBlock(edit.Markdown) {\n'
assert s.count(old)==1
open(p,'w').write(s.replace(old,'		if false && holdsAskBlock(edit.Markdown) {\n'))
EOF
go test -count=1 -timeout 25m -tags testhooks -run "$t" -v ./internal/dispatch/api/tests/documents 2>&1 | f | show
cp "$OUT/route-new.go" $R
