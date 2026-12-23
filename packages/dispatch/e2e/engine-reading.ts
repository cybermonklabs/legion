import { readFileSync } from "node:fs";
import { createInterface } from "node:readline";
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

export type EngineRequest =
  | { readonly mode: "reading" | "document"; readonly input: string }
  | { readonly mode: "shapes"; readonly input: readonly DocumentJSON[] }
  | { readonly mode: "read-back"; readonly input: readonly [DocumentJSON, string] };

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
const typedBlocks = new Set(blockSchema.types.map(({ name }) => name));
const shape = (tree: DocumentJSON) => shapeOf(documentFromJSON(engine.schema, tree), typedBlocks);

async function answer(request: EngineRequest): Promise<unknown> {
  if (request.mode === "shapes") return request.input.map(shape);
  if (request.mode === "read-back") {
    const [tree, markdown] = request.input;
    const read: DocumentJSON = JSON.parse(JSON.stringify(engine.parseMarkdown(markdown).toJSON()));
    return [shape(tree), shape(read)];
  }
  if (request.mode === "document") return engine.parseMarkdown(request.input).toJSON();
  const doc = engine.parseMarkdown(request.input);
  const window = new Window();
  const document = window.document as unknown as Document;
  Object.assign(globalThis, { document });
  try {
    return readDocument(doc, document);
  } finally {
    Reflect.deleteProperty(globalThis, "document");
    await window.happyDOM.close();
  }
}

for await (const line of createInterface({ input: process.stdin })) {
  const { id, request } = JSON.parse(line) as { id: number; request: EngineRequest };
  let reply: string;
  try {
    reply = JSON.stringify({ answer: await answer(request), id });
  } catch (error) {
    const text = error instanceof Error ? (error.stack ?? error.message) : String(error);
    reply = JSON.stringify({ error: text, id });
  }
  process.stdout.write(`${reply}\n`);
}
