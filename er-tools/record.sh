mkdir -p /work/out; exec > >(tee /work/out/all.log) 2>&1
echo "== gofmt"; gofmt -l packages/envoy/internal/dispatch
cd packages/envoy
echo "== record"; EDITS_RECORD=1 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestTheRecordedEdits$' 2>&1 | tail -40
cp internal/dispatch/docs/editcompare/testdata/answers.jsonl /work/out/; git diff --stat
echo "== editcompare"; go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run 'Recorded|Refusal|Judge' 2>&1 | tail -40
echo "== vet"; go vet -tags testhooks ./internal/dispatch/docs/... ./internal/dispatch/doctext/... ./internal/dispatch/pmdoc 2>&1 | grep -v downloading | tail -40
echo "== done"
