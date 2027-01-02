set -u
root=$PWD; D=packages/envoy/internal/dispatch/docs; T=$D/editcompare/testdata/answers.jsonl
/work/bin/rt-npm-cache bun install --frozen-lockfile 2>&1 | tail -2
echo "@@@ typecheck"; (cd packages/proof-editor && bun run typecheck 2>&1 | tail -60)
echo "@@@ format"; bunx biome check --write packages/proof-editor/src/edit-rules packages/proof-editor/tests/recorded-edits.ts packages/proof-editor/tests/edit-rules.test.ts 2>&1 | tail -40 | cut -c1-300; git diff -- packages/proof-editor | sed 's/^/@@fmt /'
cd packages/envoy
echo "@@@ vet"; for tags in "" testhooks; do go vet -tags "$tags" ./internal/dispatch/docs/editgen ./internal/dispatch/docs/editcompare ./internal/dispatch/docs 2>&1 | tail -30; done
rec() { EDITS_RECORD=1 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestTheRecordedEdits$' 2>&1 | cut -c1-900 | tail -40; }
echo "@@@ old rule"; cp internal/dispatch/docs/reject.go /tmp/reject.go; cp "$root/$T" /tmp/before.jsonl
git show 9b714b8aa4:$D/reject.go > internal/dispatch/docs/reject.go && git -C "$root" diff --stat -- $D/reject.go; rec | tail -5
grep '"name":"reject-an-insert-at-two-places-of-a-header-row"' "$root/$T" | perl -ne '/"answer":(.*)$/ and print substr($1,0,900),"\n"'
cp /tmp/reject.go internal/dispatch/docs/reject.go; cp /tmp/before.jsonl "$root/$T"
echo "@@@ record"; rec; git -C "$root" diff --stat -- $T; git -C "$root" diff -- $T | grep -c '^-{'
echo "@@@ rows"; grep '"decision"' "$root/$T" | sed 's/^/@@recorded /'
go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare ./internal/dispatch/docs/editgen 2>&1 | cut -c1-900 | tail -40
echo "@@@ bun"; (cd "$root/packages/proof-editor" && bun test tests/edit-rules.test.ts -t 'reject|suggestion|accept' 2>&1 | cut -c1-500 | tail -500); (cd "$root/packages/proof-editor" && bun test tests/edit-rules.test.ts 2>&1 | grep -a '(fail)\|^ [0-9]* \(pass\|fail\)' | cut -c1-200 | tail -80)
for kind in reject accept; do echo "@@@ generated $kind"
EDITS_WITH=bun EDITS_KINDS=$kind EDITS_COUNT=800 EDITS_SEED=840203 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestEachEditGetsOneAnswer$' -v 2>&1 | cut -c1-2500 | tail -120; done
