// Run with bun, not by Playwright: Node can't load the proof editor's TypeScript dependencies
// from node_modules. Reads markdown on stdin and prints the headless engine's reading of it, the
// `DocumentReading` the pmdoc fixture table stores for every corpus file: each table's rows, as
// the text of their cells, and each paragraph's text with the text of the marks drawn in it. With
// the argument `document` it prints the parsed document instead, as `ProseMirrorNode.toJSON()`
// writes it: the `pm_json` that table stores. `shapes` reads an array of such documents as JSON
// instead of markdown and prints the canonical `DocumentShape` of each. `read-back` reads the pair
// `[tree, markdown]` as JSON and prints the shape of the tree and the shape of the markdown's
// parse, which goes through JSON text first, as `document`'s answer does on its way to `shapes`.
// Each tree is rebuilt against the engine's schema (`documentFromJSON`) before it is shaped.
// `writing` prints, as a JSON string, the Markdown the headless engine's writer writes for the
// parse of its markdown; `document-writing` reads a document as JSON, in the form `document`
// prints, and prints the Markdown that writer writes for it.
import { readFileSync } from "node:fs";
import { isDeepStrictEqual } from "node:util";

import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import {
  BLOCK_ID_ATTR,
  type BlockSchema,
  createHeadlessProof,
  isIdentifiedBlock,
} from "@legion/proof-editor/headless";
import { readDocument } from "@legion/proof-editor/reading";
import { Window } from "happy-dom";

/** A mark of a `DocumentShape`: its type and the attributes it holds other than their defaults. */
type MarkShape = {
  readonly type: string;
  readonly attrs?: Readonly<Record<string, unknown>>;
};

/** What a document says, as two readers of one text must agree on it: each node's kind, its
 *  place in the nesting and the order, its text, its marks with their attributes, and its
 *  attributes. Left out are what no text carries: the generated block id of an ordinary block,
 *  which the editor mints and markdown never holds, and each attribute, of a node or of a mark,
 *  that equals its schema default. A typed block keeps its block id: markdown writes it as the
 *  directive's explicit `#id` (`markdownAttrs` in proof-editor's `block-schema.ts`), so it is
 *  part of the text. Attributes are listed by name, so two shapes compare as JSON. */
export type DocumentShape = {
  readonly type: string;
  readonly attrs?: Readonly<Record<string, unknown>>;
  readonly text?: string;
  readonly marks?: readonly MarkShape[];
  readonly content?: readonly DocumentShape[];
};

/** The attributes of `attrs` that a shape keeps, by name: each but one equal to its definition's
 *  default, and the block id where `withoutBlockId`. Undefined where none is kept. */
function keptAttributes(
  attrs: Readonly<Record<string, unknown>>,
  definitions: Readonly<Record<string, { default?: unknown }>> | undefined,
  withoutBlockId: boolean
): Record<string, unknown> | undefined {
  const kept = Object.entries(attrs)
    .filter(([name, value]) => {
      if (withoutBlockId && name === BLOCK_ID_ATTR) return false;
      const definition = definitions?.[name];
      return !(
        definition !== undefined &&
        Object.hasOwn(definition, "default") &&
        isDeepStrictEqual(value, definition.default)
      );
    })
    .sort(([left], [right]) => (left < right ? -1 : 1));
  return kept.length === 0 ? undefined : Object.fromEntries(kept);
}

/** The shape of `node`, the names of whose typed blocks are `typedBlocks`. */
function shapeOf(node: ProseMirrorNode, typedBlocks: ReadonlySet<string>): DocumentShape {
  const attrs = keptAttributes(
    node.attrs,
    node.type.spec.attrs,
    isIdentifiedBlock(node) && !typedBlocks.has(node.type.name)
  );
  const marks = node.marks.map((mark): MarkShape => {
    const markAttrs = keptAttributes(mark.attrs, mark.type.spec.attrs, false);
    return markAttrs === undefined
      ? { type: mark.type.name }
      : { attrs: markAttrs, type: mark.type.name };
  });
  const content: DocumentShape[] = [];
  node.forEach((child) => {
    content.push(shapeOf(child, typedBlocks));
  });
  return {
    type: node.type.name,
    ...(attrs === undefined ? {} : { attrs }),
    ...(node.text === undefined ? {} : { text: node.text }),
    ...(marks.length === 0 ? {} : { marks }),
    ...(content.length === 0 ? {} : { content }),
  };
}

const blockSchema: BlockSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);
const engine = await createHeadlessProof({ blockSchema });
const input = readFileSync(0, "utf8");
const mode = process.argv[2];
const typedBlocks = new Set(blockSchema.types.map(({ name }) => name));
const shape = (tree: DocumentJSON) => shapeOf(documentFromJSON(engine.schema, tree), typedBlocks);
if (mode === "shapes") {
  const trees: DocumentJSON[] = JSON.parse(input);
  process.stdout.write(JSON.stringify(trees.map(shape)));
} else if (mode === "read-back") {
  const [tree, markdown]: [DocumentJSON, string] = JSON.parse(input);
  const read: DocumentJSON = JSON.parse(JSON.stringify(engine.parseMarkdown(markdown).toJSON()));
  process.stdout.write(JSON.stringify([shape(tree), shape(read)]));
} else if (mode === "document") {
  process.stdout.write(JSON.stringify(engine.parseMarkdown(input).toJSON()));
} else if (mode === "syntax") {
  process.stdout.write(JSON.stringify(engine.parseSyntax(input)));
} else if (mode === "writing") {
  process.stdout.write(JSON.stringify(engine.serializeMarkdown(engine.parseMarkdown(input))));
} else if (mode === "document-writing") {
  const doc = documentFromJSON(engine.schema, JSON.parse(input));
  process.stdout.write(JSON.stringify(engine.serializeMarkdown(doc)));
} else {
  const doc = engine.parseMarkdown(input);
  // The reading is the serialized document's DOM, so this command brings a document of its own.
  // It is also the global one, because the commonmark preset's inline `html` node draws itself
  // from `globalThis.document` rather than from the document the serializer hands its `toDOM`.
  const window = new Window();
  const document = window.document as unknown as Document;
  Object.assign(globalThis, { document });
  process.stdout.write(JSON.stringify(readDocument(doc, document)));
  await window.happyDOM.close();
}
