import { createHash } from "node:crypto";
import { signs, texts } from "./text.mjs";
const { createHeadlessProof } = await import(`${process.argv[2]}/packages/proof-editor/src/lib-headless.ts`);
let count = 0; const editor = await createHeadlessProof({ blockId: () => `b-${++count}` });
const h = createHash("sha256"); let n = 0, threw = 0;
const one = (t: string) => { n++; try { const d = editor.parseMarkdown(t); h.update(JSON.stringify(d.toJSON())); h.update(editor.serializeMarkdown(d)); } catch (e) { threw++; h.update(String(e).slice(0, 200)); } };
for (const seed of [11, 12]) { texts(seed, 2500, one); signs(seed + 20, 10000, one); }
console.log(`HEADLESS ${n} texts, ${threw} refused, ids ${count}: ${h.digest("hex")}`); process.exit(0);
