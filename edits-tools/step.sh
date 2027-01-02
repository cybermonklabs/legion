root=$PWD; D=packages/envoy/internal/dispatch/docs; T=$D/editcompare/testdata/answers.jsonl
echo "@@@ typecheck"; (cd packages/proof-editor && bun run typecheck 2>&1 | grep -v '^\$' | tail -40)
echo "@@@ format"; bunx biome check --write packages/proof-editor/src/edit-rules packages/proof-editor/src/server-text.ts packages/proof-editor/src/read-back.ts packages/proof-editor/tests/recorded-edits.ts packages/proof-editor/tests/edit-rules.test.ts 2>&1 | tail -30 | cut -c1-300; git diff -- packages/proof-editor | sed 's/^/@@fmt /'
echo "@@@ tight"; cat > packages/proof-editor/tests/zz.test.ts <<'TS'
import { serverBlockSchema } from "./server-block-schema.js";
TS
sed -n '1,45p' packages/proof-editor/tests/edit-rules.test.ts | grep '^import.*serverBlockSchema' > packages/proof-editor/tests/zz.test.ts
cat >> packages/proof-editor/tests/zz.test.ts <<'TS'
import { test } from "bun:test";
import { createServerText } from "../src/server-text.js";
test("tight", async () => {
  const text = await createServerText(serverBlockSchema);
  const { nodes } = text.editor.schema;
  const p = (words: string) => nodes.paragraph.create(null, words ? text.editor.schema.text(words) : null);
  const q = nodes.blockquote.create(null, p("first"));
  const code = nodes.code_block.create({ language: "" }, text.editor.schema.text("three"));
  for (const spread of [false, true])
    for (const held of [[p(""), q, p("two")], [p("one"), q, p("two")], [p("one"), p("first"), q, code], [p("one"), code, p("two")]]) {
      const item = nodes.list_item.create({ spread }, held);
      const list = nodes.bullet_list.create({ spread: false }, item);
      console.log(spread, JSON.stringify(text.writeRuns([{ blocks: [list], place: "inside", footnotes: [], readBack: true }]).map((w: any) => [w.markdown, w.misread, w.read?.map(String), w.read?.[0]?.firstChild?.attrs.spread])));
    }
});
TS
(cd packages/proof-editor && bun test tests/zz.test.ts 2>&1 | head -60); rm packages/proof-editor/tests/zz.test.ts
cd packages/envoy
echo "@@@ vet"; for tags in "" testhooks; do go vet -tags "$tags" ./internal/dispatch/docs/editgen ./internal/dispatch/docs/editcompare ./internal/dispatch/docs 2>&1 | tail -30; done
echo "@@@ record"; EDITS_RECORD=1 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestTheRecordedEdits$' 2>&1 | cut -c1-900 | tail -40; git -C "$root" diff --stat -- $T
echo "@@@ rows"; git -C "$root" diff -U0 -- $T | grep '^+{' | sed 's/^+/@@recorded /'
echo "@@@ go"; go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare ./internal/dispatch/docs/editgen 2>&1 | cut -c1-900 | tail -40
echo "@@@ bun"; (cd "$root/packages/proof-editor" && bun test tests/edit-rules.test.ts > /tmp/bun.txt 2>&1; grep -a '(fail)\|^ [0-9]* \(pass\|fail\)' /tmp/bun.txt | sort | uniq -c; grep -a '^error: {' /tmp/bun.txt | sort | uniq -c | cut -c1-2500; echo "@@@ bun detail"; grep -av '(pass)' /tmp/bun.txt | cut -c1-400 | tail -300)
for kind in reject accept; do echo "@@@ generated $kind"
EDITS_WITH=bun EDITS_KINDS=$kind EDITS_COUNT=400 EDITS_SEED=840203 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestEachEditGetsOneAnswer$' -v > /tmp/gen.txt 2>&1; sed -n '/by operation:/,/shapes:/p' /tmp/gen.txt; grep -v '^ *{' /tmp/gen.txt | cut -c1-700 | sort | uniq -c | sort -rn | head -40; grep -A1 'edits_test.go:[0-9]*: \(refusal\|blocks\|facts\|text\|marks\|the code\)' /tmp/gen.txt | cut -c1-3500; done
