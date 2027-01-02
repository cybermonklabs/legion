import { readFileSync } from "node:fs";
const root = process.argv[2];
const P = root + "/packages/proof-editor/src/";
const { createServerText } = await import(P + "server-text.ts");
const { documentFromJSON } = await import(P + "document-json.ts");

const schema = JSON.parse(readFileSync(root + "/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json", "utf8"));
const text = await createServerText(schema);

const doc = (tree: any) => documentFromJSON((text as any).editor.schema, tree).toJSON();
const rows = JSON.parse(readFileSync(root + "/packages/envoy/internal/dispatch/doctext/testdata/display/trees.json", "utf8"));
const only = process.argv[3];
let same = 0, threw = 0;
const full = (row: any, s: string) => Object.entries(row.repeat ?? {}).reduce((t: string, [w, [p, n]]: any) => t.replaceAll(w, p.repeat(n)), s);
const short = (row: any, s: string) => Object.entries(row.repeat ?? {}).reduce((t: string, [w, [p, n]]: any) => t.replaceAll(p.repeat(n), w), s);
for (const row of rows) {
  if (only && !row.name.includes(only)) continue;
  if (process.argv[4] === "short" && row.repeat) continue;
  const began = performance.now();
  let got: string;
  try { [got] = text.displayTrees([{ markdown: full(row, row.markdown), mode: row.mode }]); } catch (e: any) { threw++; console.log(`THREW ${row.name}, ${row.mode}: ${e.message.slice(0, 160)}`); continue; }
  const took = performance.now() - began; if (took > 300) console.log(`SLOW ${row.name}: ${took.toFixed()} ms`);
  const want = row.go ?? row.tree;
  if (want !== undefined && Bun.deepEquals(doc(JSON.parse(got)), doc(JSON.parse(full(row, JSON.stringify(want)))))) { same++; continue; }
  if (want !== undefined) console.log(`DIFFERS ${row.name}, ${row.mode}\n  md     ${JSON.stringify(row.markdown).slice(0, 300)}\n  go     ${JSON.stringify(want).slice(0, 900)}\n  editor ${short(row, got).slice(0, 900)}`);
  else if (only) console.log(got.slice(0, 2000));
}
console.log({ rows: rows.length, same, threw });
