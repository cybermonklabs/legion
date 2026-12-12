// Run with bun, not by Playwright: Node can't load the proof editor's TypeScript dependencies
// from node_modules. Reads markdown on stdin and prints the headless engine's reading of it, the
// `DocumentReading` the pmdoc fixture table stores for every corpus file: each table's rows, as
// the text of their cells, and each paragraph's text with the text of the marks drawn in it. With
// the argument `document` it prints the parsed document instead, as `ProseMirrorNode.toJSON()`
// writes it: the `pm_json` that table stores. With the argument `writing` it prints, as a JSON
// string, the Markdown the headless engine's writer writes for that parse. With the argument
// `document-writing` it reads a document as JSON on stdin instead, in the form `document` prints,
// and prints, as a JSON string, the Markdown the headless engine's writer writes for it.
import { readFileSync } from "node:fs";

import { documentFromJSON } from "@legion/proof-editor/document-json";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { readDocument } from "@legion/proof-editor/reading";
import { Window } from "happy-dom";

const blockSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);
const engine = await createHeadlessProof({ blockSchema });
const input = readFileSync(0, "utf8");
if (process.argv[2] === "document-writing") {
  const written = engine.serializeMarkdown(documentFromJSON(engine.schema, JSON.parse(input)));
  process.stdout.write(JSON.stringify(written));
  process.exit(0);
}
const doc = engine.parseMarkdown(input);
if (process.argv[2] === "document") {
  process.stdout.write(JSON.stringify(doc.toJSON()));
} else if (process.argv[2] === "writing") {
  process.stdout.write(JSON.stringify(engine.serializeMarkdown(doc)));
} else {
  // The reading is the serialized document's DOM, so this command brings a document of its own.
  // It is also the global one, because the commonmark preset's inline `html` node draws itself
  // from `globalThis.document` rather than from the document the serializer hands its `toDOM`.
  const window = new Window();
  const document = window.document as unknown as Document;
  Object.assign(globalThis, { document });
  process.stdout.write(JSON.stringify(readDocument(doc, document)));
  await window.happyDOM.close();
}
