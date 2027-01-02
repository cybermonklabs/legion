root=$PWD; D=packages/envoy/internal/dispatch/docs; T=$D/editcompare/testdata/answers.jsonl; export GIT_PAGER=cat
echo "@@@ typecheck"; (cd packages/proof-editor && bun run typecheck 2>&1 | grep -v '^\$' | tail -40)
echo "@@@ format"; bunx biome check --write packages/proof-editor/src packages/proof-editor/tests/recorded-edits.ts packages/proof-editor/tests/edit-rules.test.ts 2>&1 | tail -30 | cut -c1-300; git diff -- packages/proof-editor | sed 's/^/@@fmt /'
cd packages/envoy
echo "@@@ record"; EDITS_RECORD=1 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestTheRecordedEdits$' 2>&1 | cut -c1-900 | tail -40; git -C "$root" diff --stat -- $T
echo "@@@ rows"; git -C "$root" diff -U0 -- $T | grep '^+{' | sed 's/^+/@@recorded /'
watch() { echo "@@@ writes $1"; A=packages/proof-editor/src/edit-rules/alone.ts; cp "$root/$A" /tmp/alone.ts
perl -pi -e 's/^(  const writing = new DocumentWriter\(run, doc\)\.alone\(block\);)$/$1\n  console.log("\@\@alone", JSON.stringify({ block, writing }));/' "$root/$A"
(cd "$root/packages/proof-editor" && bun test tests/edit-rules.test.ts -t 'whole blocks accept: (suggestion-empties-a-paragraph-of-an-item|suggestion-empties-the-text-of-a-task|suggestion-with-blocks-at-the-start-of-a-task)' 2>&1 | grep -a '^@@alone\|(fail)\|(pass)\|^ [0-9]* \(pass\|fail\)' | cut -c1-2600); cp /tmp/alone.ts "$root/$A"; }
each() { echo "@@@ each $1 $2"; cd "$root/packages/envoy"; EDITS_WITH=bun EDITS_KINDS=$1 EDITS_COUNT=$3 EDITS_SEED=$4 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestEachEditGetsOneAnswer$' -v > /tmp/gen.txt 2>&1; sed -n '/by operation:/,/shapes:/p' /tmp/gen.txt; grep -a '^@@each' /tmp/gen.txt | sort -u | awk '{ if (n[$2]++ < 24) print }'; grep -a 'build failed\|^#\|\.go:[0-9]*:[0-9]*:' /tmp/gen.txt | head; }
cd "$root"; watch alone
echo "@@@ bun alone"; (cd "$root/packages/proof-editor" && bun test tests/edit-rules.test.ts > /tmp/bun.txt 2>&1; grep -a '(fail)\|^ [0-9]* \(pass\|fail\)' /tmp/bun.txt | sed 's/ \[[0-9.]*ms\]//' | sort | uniq -c; grep -a '^error: ' /tmp/bun.txt | sort | uniq -c | cut -c1-1500)
perl -0pi -e 's/(\tif made\.differs\.kind == sameAnswer \{\n)/\tif made.differs.kind == refusalDiffers || made.differs.kind == blocksDiffer {\n\t\tfmt.Printf("\@\@each %s %s %s\\n", made.differs.kind, made.differs.detail, strings.TrimSpace(made.asked.line()))\n\t}\n$1/' "$root/$D/editcompare/edits_test.go"
echo "@@@ overlay"; cd "$root"; git fetch -q --depth 1 https://github.com/cybermonklabs/legion refs/heads/infra-8402/joined; W=packages/proof-editor/src
for f in quoted-list-spacing empty-list-paragraph; do git show FETCH_HEAD:$W/$f.ts > $W/$f.ts; done
perl -0pi -e 's/(function runsIntoTheBlockAbove\([^{]*\{\n)/$1  if (above.type === "blockquote" && block.type === "blockquote") return true;\n/' $W/quoted-list-spacing.ts
perl -0pi -e 's/import \{ nonInterruptingSublistJoin \} from ".\/empty-list-paragraph.js";/import { blankBeforeClosingFenceJoin, nonInterruptingSublistJoin } from ".\/empty-list-paragraph.js";\nimport { quotedListHandlers, quotedListJoin } from ".\/quoted-list-spacing.js";/; s/join: \[nonInterruptingSublistJoin\]/join: [nonInterruptingSublistJoin, blankBeforeClosingFenceJoin, quotedListJoin]/; s/(\n    \.\.\.codedNeighbourHandlers,)/$1\n    ...quotedListHandlers,/' $W/markdown-writer.ts
git diff --stat -- packages/proof-editor; cd packages/envoy
cd "$root"; watch joined
each accept joined 400 840203
each reject joined 300 840204
