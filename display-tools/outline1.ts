import { readFileSync } from "node:fs";
const [, , root, file] = process.argv;
const { createServerText } = await import(root + "/packages/proof-editor/src/server-text.ts");
const schema = JSON.parse(readFileSync(root + "/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json", "utf8"));
const text = await createServerText(schema);
for (const [mode, markdown] of JSON.parse(readFileSync(file, "utf8"))) console.log(JSON.stringify(markdown), "\n  ", JSON.stringify(text.displayOutlines([{ markdown, mode }])[0]));
