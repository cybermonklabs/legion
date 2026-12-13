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
// `drawings` reads displayed HTML with the schema's DOM rules and checks its blocks against the
// live DOM's recorded parents, so a parse that repairs nesting cannot hide a misplaced block.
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
import { DOMParser } from "@legion/proof-editor/testing";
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

export interface DisplayedDocument {
  readonly html: string;
  readonly elements: readonly {
    readonly parent: number | null;
    readonly drawn: boolean;
  }[];
}

export interface DocumentDrawing {
  readonly blocks: number;
  readonly misplaced: string[];
  readonly tree: DocumentJSON;
}

/** A displayed document's drawing, and the path of the text block whose words each element
 *  holds, by the element's index: a paragraph's own element, or a tight item drawn with its only
 *  paragraph's words (`drawsItsParagraph`). */
export interface DisplayedDrawing extends DocumentDrawing {
  readonly textBlocks: Readonly<Record<string, string>>;
}

function drawingOf(
  doc: ProseMirrorNode,
  displayed: DisplayedDocument,
  blockElements: ReadonlyMap<string, number>,
  misplaced: string[],
  drawsItsParagraph: (element: number) => boolean
): DisplayedDrawing {
  const placed: {
    at: string;
    element: number | undefined;
    parent: number | null | undefined;
    inParent: boolean;
  }[] = [];
  const textBlocks: Record<string, string> = {};
  const visit = (node: ProseMirrorNode, parent: number | null | undefined, at: string) => {
    node.forEach((child, _offset, index) => {
      if (!child.isBlock) return;
      const where = `${at}/${index}:${child.type.name}`;
      const element = blockElements.get(child.attrs[BLOCK_ID_ATTR]);
      // The page draws a tight item's only paragraph as the item's own words (`finishBlock` in
      // web/src/features/refs/MarkdownBody.tsx). The parse then makes that paragraph with no
      // element behind it, and its words stand in the item's element.
      const inParent =
        element === undefined &&
        child.type.name === "paragraph" &&
        node.type.name === "list_item" &&
        node.childCount === 1 &&
        typeof parent === "number" &&
        drawsItsParagraph(parent);
      placed.push({ at: where, element, parent, inParent });
      const holder = inParent ? parent : element;
      if (child.isTextblock && holder !== undefined && holder !== null) {
        textBlocks[String(holder)] = where;
      }
      visit(child, element, where);
    });
  };
  visit(doc, null, "doc");
  const elements = new Set<number>();
  for (const { at, element } of placed) {
    if (element === undefined) continue;
    if (elements.has(element)) misplaced.push(`${at}: more than one parsed block uses its element`);
    elements.add(element);
  }
  for (const { at, element, parent, inParent } of placed) {
    if (inParent) continue;
    const drawn = element === undefined ? undefined : displayed.elements[element];
    if (drawn === undefined || !drawn.drawn) {
      misplaced.push(`${at}: not drawn in the document`);
      continue;
    }
    // A DOM parse can repair invalid nesting. Only the browser's original parents can prove
    // that the parsed block was drawn inside its parent block.
    let around = drawn.parent;
    while (around !== null && !elements.has(around)) {
      around = displayed.elements[around].parent;
    }
    if (parent === undefined) {
      misplaced.push(`${at}: its parent block is not drawn`);
    } else if (around !== parent) {
      misplaced.push(`${at}: not drawn inside its parent block's element`);
    }
  }
  for (const element of blockElements.values()) {
    if (!elements.has(element))
      misplaced.push(`element ${element}: drawn block has no parsed node`);
  }
  return { blocks: placed.length, misplaced, textBlocks, tree: doc.toJSON() };
}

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
} else if (mode === "drawings") {
  const displayed: DisplayedDocument[] = JSON.parse(input);
  const window = new Window();
  const document = window.document as unknown as Document;
  Object.assign(globalThis, { document, HTMLElement: window.HTMLElement });
  try {
    const drawings = displayed.map((snapshot) => {
      const root = document.createElement("div");
      root.innerHTML = snapshot.html;
      const blockElements = new Map<string, number>();
      const misplaced: string[] = [];
      const rules = DOMParser.fromSchema(engine.schema).rules.map((rule) => {
        if (
          rule.tag === undefined ||
          rule.node === undefined ||
          !engine.schema.nodes[rule.node].isBlock
        ) {
          return rule;
        }
        return {
          ...rule,
          getAttrs(dom: HTMLElement) {
            const attrs = rule.getAttrs === undefined ? rule.attrs : rule.getAttrs(dom);
            if (attrs === false) return false;
            // This parse reads a detached copy taken once, which nothing changes afterward.
            const element = dom.getAttribute("data-deep-element");
            if (element === null) throw new Error("a parsed block has no browser element index");
            // Ordinary display blocks have no stored id. A temporary one maps each parsed node
            // back to its live element; explicit typed-block ids still reach the shape comparison.
            const id = attrs?.[BLOCK_ID_ATTR] ?? `deep-element-${element}`;
            if (blockElements.has(id) && blockElements.get(id) !== Number(element)) {
              misplaced.push(`${id}: more than one drawn block has this id`);
            }
            blockElements.set(id, Number(element));
            return { ...attrs, [BLOCK_ID_ATTR]: id };
          },
        };
      });
      const parser = new DOMParser(engine.schema, rules);
      const byIndex = new Map(
        [...root.querySelectorAll("[data-deep-element]")].map(
          (element) => [Number(element.getAttribute("data-deep-element")), element] as const
        )
      );
      const drawsItsParagraph = (index: number) => {
        const item = byIndex.get(index);
        if (item?.tagName !== "LI") return false;
        // This DOM was parsed from a fixed snapshot and receives no asynchronous updates.
        const spread = item.getAttribute("data-spread");
        return (
          spread === "false" &&
          ![...item.children].some((child) => ["P", "UL", "OL"].includes(child.tagName))
        );
      };
      return drawingOf(
        parser.parse(root, { preserveWhitespace: "full" }),
        snapshot,
        blockElements,
        misplaced,
        drawsItsParagraph
      );
    });
    process.stdout.write(JSON.stringify(drawings));
  } finally {
    await window.happyDOM.close();
  }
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
