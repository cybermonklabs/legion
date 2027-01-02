root=$PWD; D=packages/envoy/internal/dispatch/docs; T=$D/editcompare/testdata/answers.jsonl; export GIT_PAGER=cat
echo "@@@ typecheck"; (cd packages/proof-editor && bun run typecheck 2>&1 | grep -v '^\$' | tail -40)
echo "@@@ format"; bunx biome check --write packages/proof-editor/src packages/proof-editor/tests/recorded-edits.ts packages/proof-editor/tests/edit-rules.test.ts 2>&1 | tail -30 | cut -c1-300; git diff -- packages/proof-editor | sed 's/^/@@fmt /'
echo "@@@ doctext"; cd packages/envoy; go test -count=1 -tags testhooks ./internal/dispatch/doctext 2>&1 | cut -c1-600 | tail -30
echo "@@@ doctext red"; perl -pi -e 's/ \+ "\\n", Starts/, Starts/' internal/dispatch/doctext/splice.go internal/dispatch/doctext/splice_parts.go; git diff --stat -- internal/dispatch/doctext; go test -count=1 -tags testhooks ./internal/dispatch/doctext -run '^TestABlockKeepsALineEndOfItsOwn$' 2>&1 | cut -c1-600 | tail -8; git checkout -q -- internal/dispatch/doctext
echo "@@@ record"; EDITS_RECORD=1 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestTheRecordedEdits$' 2>&1 | cut -c1-900 | tail -40; git -C "$root" diff --stat -- $T
echo "@@@ rows"; git -C "$root" diff -U0 -- $T | grep '^+{' | sed 's/^+/@@recorded /'
decide() {
echo "@@@ bun $1"; (cd "$root/packages/proof-editor" && bun test tests/edit-rules.test.ts > /tmp/bun.txt 2>&1; grep -a '(fail)\|^ [0-9]* \(pass\|fail\)' /tmp/bun.txt | sed 's/ \[[0-9.]*ms\]//; s/from [a-z]* blocks/from blocks/' | sort | uniq -c; grep -a '^error: ' /tmp/bun.txt | sort | uniq -c | cut -c1-2500; echo "@@@ bun detail"; grep -av '(pass)' /tmp/bun.txt | cut -c1-400 | tail -${2:-300})
for kind in reject accept; do echo "@@@ generated $kind $1"
EDITS_WITH=bun EDITS_KINDS=$kind EDITS_COUNT=400 EDITS_SEED=840203 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestEachEditGetsOneAnswer$' -v > /tmp/gen.txt 2>&1; sed -n '/by operation:/,/shapes:/p' /tmp/gen.txt; grep -a -A1 'edits_test.go:[0-9]*: \(refusal\|blocks\|facts\|text\|marks\|the code\)' /tmp/gen.txt | cut -c1-3500; done; }
decide alone 300
echo "@@@ overlay"; cd "$root"; git fetch -q --depth 1 https://github.com/cybermonklabs/legion refs/heads/infra-8402/joined; W=packages/proof-editor/src
for f in quoted-list-spacing empty-list-paragraph; do git show FETCH_HEAD:$W/$f.ts > $W/$f.ts; done
perl -0pi -e 's/(function runsIntoTheBlockAbove\([^{]*\{\n)/$1  if (above.type === "blockquote" && block.type === "blockquote") return true;\n/' $W/quoted-list-spacing.ts
perl -0pi -e 's/import \{ nonInterruptingSublistJoin \} from ".\/empty-list-paragraph.js";/import { blankBeforeClosingFenceJoin, nonInterruptingSublistJoin } from ".\/empty-list-paragraph.js";\nimport { quotedListHandlers, quotedListJoin } from ".\/quoted-list-spacing.js";/; s/join: \[nonInterruptingSublistJoin\]/join: [nonInterruptingSublistJoin, blankBeforeClosingFenceJoin, quotedListJoin]/; s/(\n    \.\.\.codedNeighbourHandlers,)/$1\n    ...quotedListHandlers,/' $W/markdown-writer.ts
git diff --stat -- packages/proof-editor; cd packages/envoy
decide joined 300
