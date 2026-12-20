// Run with bun, not by Playwright: Node cannot load the proof editor's TypeScript entries (the
// header of e2e/engine-reading.ts says why). Reads Markdown on stdin and prints the document the
// browser's headless engine parses it into, as `Node.toJSON()` writes it: what a page that loads
// that Markdown starts from, which the witness judges as it judges every other surface's tree
// (e2e/witness/surfaces.ts, `markdownTree`).
import { readFileSync } from "node:fs";

import { createHeadlessProof } from "@legion/proof-editor/headless";

const blockSchema = JSON.parse(
  readFileSync(
    new URL("../../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);
const engine = await createHeadlessProof({ blockSchema });
process.stdout.write(JSON.stringify(engine.parseMarkdown(readFileSync(0, "utf8")).toJSON()));
