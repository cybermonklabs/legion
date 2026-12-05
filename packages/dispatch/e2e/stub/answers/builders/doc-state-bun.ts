// Run with bun from Node/Playwright (`builders/doc.ts#buildDocState`): Node cannot load
// `@legion/proof-editor/headless` because its `proof-sdk` dependency ships raw `.ts` files under
// `node_modules` (the same constraint `e2e/engine-reading.ts` works around).
import { readFileSync } from "node:fs";

import { buildDocState, docFrames } from "./doc";

const input = JSON.parse(readFileSync(0, "utf8")) as {
  readonly artifactId: string;
  readonly markdown: string;
  readonly blockIds: readonly string[];
  readonly scope: "read-write" | "readonly";
};

const built = await buildDocState(
  docFrames({
    artifactId: input.artifactId,
    markdown: input.markdown,
    blockIds: input.blockIds,
    scope: input.scope,
  })
);

process.stdout.write(
  JSON.stringify({
    updateBase64: Buffer.from(built.update).toString("base64"),
    pmJson: built.pmJson,
  })
);
