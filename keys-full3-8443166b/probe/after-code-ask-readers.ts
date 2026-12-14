import { readFileSync } from "node:fs";
import { askBlockNodes, readAskBlocks, type BlockSchema } from "@legion/proof-editor/headless";
import { askBlocks, newAsks } from "../../envoy-client/src/askgate-new-asks";
import { questionBlocks, readMarkdown } from "../../envoy-client/src/markdown";
import { semantics, type ReadNode } from "./after-code-semantics";

const markdown: unknown = JSON.parse(readFileSync(0, "utf8"));
if (typeof markdown !== "string") throw new Error("Expected one stored Markdown string as JSON");
const schema = JSON.parse(readFileSync(
  new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url), "utf8"
)) as BlockSchema;
const { root } = readMarkdown(markdown);
process.stdout.write(JSON.stringify({
  structure: semantics(root as ReadNode),
  questionBlocks: questionBlocks(markdown),
  askBlocks: askBlocks(markdown),
  newAsks: newAsks("dispatch_artifact", { content: markdown }),
  readAskBlocks: readAskBlocks(root, schema),
  askBlockNodes: askBlockNodes(root, schema).map(({ name, attributes }) => ({ name, attributes })),
}));
