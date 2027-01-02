import { readFileSync } from "node:fs";
const root = process.argv[2];
const { createServerText } = await import(root + "/packages/proof-editor/src/server-text.ts");
const schema = JSON.parse(readFileSync(root + "/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json", "utf8"));
const text = await createServerText(schema);
const inputs = JSON.parse(readFileSync(process.argv[3], "utf8"));
for (const [mode, markdown] of inputs) {
  console.log(`--- ${mode} ${JSON.stringify(markdown).slice(0, 200)}`);
  try { console.log(text.displayTrees([{ markdown, mode }])[0].slice(0, 1500)); } catch (e: any) { console.log("THREW", e.constructor.name, e.message.slice(0, 300)); }
}
