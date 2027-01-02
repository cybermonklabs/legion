mkdir -p /work/out; exec > >(tee /work/out/all.log) 2>&1
here=$(git rev-parse --show-toplevel); cd "$here"
T=packages/envoy/internal/dispatch/docs/editcompare/testdata/answers.jsonl
bun install --frozen-lockfile --ignore-scripts > /work/out/install.log 2>&1 || tail -20 /work/out/install.log
answer() { (cd packages/envoy && EDITS_RECORD=1 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestTheRecordedEdits$' 2>&1 | grep -v downloading | tail -15 | cut -c1-600); }
echo "== recorded edits"; answer; cp $T /work/out/answers.jsonl
(cd packages/proof-editor && timeout 300 bun test tests/edit-rules.test.ts 2>&1 | grep -v "^(pass)\|^(skip)" | tail -60 | cut -c1-900)
echo "== fixtures"; (cd packages/envoy && go test -count=1 -tags testhooks ./internal/dispatch/doctext 2>&1 | grep -v downloading | tail -12 | cut -c1-500)
echo "== documents"; bun er-tools/only-go.mjs documents - $T; answer; cp $T /work/out/documents.jsonl
echo "== edits"; bun er-tools/only-go.mjs edits /work/out/documents.jsonl $T; answer; cp $T /work/out/only-go.jsonl; git checkout -q -- $T
echo "== what Go says"; bun er-tools/only-go.mjs count /work/out/only-go.jsonl
echo "== the editor against Go"; CHECKOUT=$here timeout 1500 bun er-tools/gen.ts /work/out/only-go.jsonl '' 20 whole,named,parts
echo "== done"
