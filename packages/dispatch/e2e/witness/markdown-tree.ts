// Run with bun, not by Playwright: Node cannot load the proof editor's TypeScript entries (the
// header of e2e/engine-reading.ts says why). Reads one JSON request a line on stdin,
// `{"id": n, "markdown": "..."}`, and answers each with one line, `{"id": n, "tree": ...}`, the
// document the browser's headless engine parses the Markdown into, as `Node.toJSON()` writes it:
// what a page that loads that Markdown starts from, which the witness judges as it judges every
// other surface's tree (e2e/witness/surfaces.ts, `markdownTree`); or `{"id": n, "error": "..."}`.
// One process serves every read of a Playwright worker, so the engine loads once, not once a read.
import { readFileSync } from "node:fs";
import { createInterface } from "node:readline";

import { createHeadlessProof } from "@legion/proof-editor/headless";

const blockSchema = JSON.parse(
  readFileSync(
    new URL("../../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);
const engine = await createHeadlessProof({ blockSchema });
for await (const line of createInterface({ input: process.stdin })) {
  const { id, markdown } = JSON.parse(line) as { id: number; markdown: string };
  try {
    process.stdout.write(
      `${JSON.stringify({ id, tree: engine.parseMarkdown(markdown).toJSON() })}\n`
    );
  } catch (error) {
    process.stdout.write(`${JSON.stringify({ error: String(error), id })}\n`);
  }
}
