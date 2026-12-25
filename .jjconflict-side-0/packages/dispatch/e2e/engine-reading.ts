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

type MarkShape = {
  readonly type: string;
  readonly attrs?: Readonly<Record<string, unknown>>;
};

export type DocumentShape = {
  readonly type: string;
  readonly attrs?: Readonly<Record<string, unknown>>;
  readonly text?: string;
  readonly marks?: readonly MarkShape[];
  readonly content?: readonly DocumentShape[];
};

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
} else {
  const doc = engine.parseMarkdown(input);
  const window = new Window();
  const document = window.document as unknown as Document;
  Object.assign(globalThis, { document });
  process.stdout.write(JSON.stringify(readDocument(doc, document)));
  await window.happyDOM.close();
}
