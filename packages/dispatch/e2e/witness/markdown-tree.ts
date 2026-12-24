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
