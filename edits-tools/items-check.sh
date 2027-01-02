cat > /tmp/zz.test.ts <<'TS'
import { test } from "bun:test";
import { createServerText } from "../src/server-text.js";
import { serverBlockSchema } from "./block-schema-fixture";
test("items", async () => {
  const text = await createServerText(serverBlockSchema);
  const { nodes } = text.editor.schema;
  const words = (held: string) => (held ? text.editor.schema.text(held) : null);
  const p = (held: string) => nodes.paragraph.create(null, words(held));
  const q = (held: string) => nodes.blockquote.create(null, p(held));
  const h = nodes.heading.create({ level: 2 }, words("head"));
  const ul = nodes.bullet_list.create({ spread: false }, nodes.list_item.create({ spread: false }, p("deep")));
  const code = nodes.code_block.create({ language: "none" }, words("three"));
  const shapes = { pqp: [p("one"), q("first"), p("two")], pqq: [p("one"), q("first"), q("two")], pqh: [p("one"), q("first"), h], pppq: [p("one"), p("first"), q("x")], pulp: [p("one"), ul, p("two")], pulq: [p("one"), ul, q("two")], pcp: [p("one"), code, p("two")], eqp: [p(""), q("first"), p("two")], eq: [p(""), q("first")], ec: [p(""), code], ep: [p(""), p("two")], eul: [p(""), ul] };
  for (const [name, held] of Object.entries(shapes))
    for (const spread of [false, true])
      for (const checked of [null, false])
        for (const place of ["inside"] as const) {
          const list = nodes.bullet_list.create({ spread: false }, nodes.list_item.create({ spread, checked }, held));
          const [w] = text.writeRuns([{ blocks: [list], place, footnotes: [], readBack: true }]) as any[];
          console.log("@@item", name, spread, checked, JSON.stringify([w.markdown, w.misread ?? w.reason ?? null]));
        }
});
TS
cp /tmp/zz.test.ts "$1/packages/proof-editor/tests/zz.test.ts"
(cd "$1/packages/proof-editor" && bun test tests/zz.test.ts 2>&1 | cut -c1-400 | head -90); rm "$1/packages/proof-editor/tests/zz.test.ts"
