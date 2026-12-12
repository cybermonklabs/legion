// Run with bun, not Playwright: Node cannot load the proof editor's TypeScript dependencies.
// Default: read Markdown on stdin and print DocumentReading. `document`: print its document JSON.
// `documents`: batch-read [{markdown,want?}], preserving every refusal. The HTML modes share the
// committed grid builders with the Bun grid and the two-checkout comparison, never bun:test.
// `shapes`: read document JSON and print canonical DocumentShape values. `read-back`: read
// [tree,markdown] and print the tree's shape and the shape of the Markdown's parse. Both rebuild
// trees through the engine's schema before shaping them.
import { readFileSync } from "node:fs";
import { isDeepStrictEqual } from "node:util";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import {
  BLOCK_ID_ATTR,
  type BlockSchema,
  createHeadlessProof,
  type HeadlessProofEditor,
  isIdentifiedBlock,
} from "@legion/proof-editor/headless";
import { readDocument } from "@legion/proof-editor/reading";
import { Window } from "happy-dom";
import {
  type BatchReading,
  type BatchRequest,
  canonical,
  type EnterFixture,
  type FixtureCollection,
  type FixtureInput,
  type GridInput,
} from "./html-first-line-fixtures";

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

/** Fixture listing must not construct the editor engine or wait for stdin. */
function headlessEngine(): Promise<HeadlessProofEditor> {
  return createHeadlessProof({ blockSchema });
}
const mode = process.argv[2];

/** A static import would pull proof-editor's test sources into e2e's composite rootDir.
 *  Only Bun loads them, not Playwright's Node process. */
async function gridTools() {
  const path = new URL("../../proof-editor/tests/html-first-line-grid.ts", import.meta.url).href;
  return import(path);
}

async function goldens() {
  const tools = await gridTools();
  return { tools, grid: tools.readGoGrid(), browser: tools.requireBrowserGrid() };
}

function built(engine: HeadlessProofEditor, tree: DocumentJSON): DocumentJSON {
  return canonical(documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON);
}

if (mode === "html-first-line-fixtures") {
  const { tools, grid, browser } = await goldens();
  const fixtures: FixtureInput[] = [];
  const counts: Record<string, number> = {};
  for (const path of tools.COMPARISON_FIXTURE_PATHS) {
    const entries: FixtureInput[] = tools.readComparisonFixtures(path);
    counts[new URL(path).pathname.split("/").at(-1) ?? ""] = entries.length;
    fixtures.push(...entries);
  }
  const sharedInputs: {
    name: string;
    tree: DocumentJSON;
    live: string;
    want?: DocumentJSON;
    record?: string;
  }[] = tools.gridInputs(grid, browser);
  const inputs: GridInput[] = sharedInputs.map((input) => ({
    ...tools.gridEntry(input),
    live: input.live,
    ...(input.want === undefined ? {} : { want: input.want }),
    ...(input.record === undefined ? {} : { record: input.record }),
  }));
  counts.gridProbes = grid.probes.reduce(
    (count: number, probe: { followers?: number[] }) =>
      count + tools.followersOf(grid, probe).length,
    0
  );
  counts.gridRows = inputs.length - counts.gridProbes - 3;
  counts.gridEnter = 3;
  const collection: FixtureCollection = { inputs: grid.inputs, counts, fixtures, grid: inputs };
  process.stdout.write(JSON.stringify(collection));
} else if (mode === "html-first-line-enter") {
  const { grid, browser } = await goldens();
  if (browser.inputs !== grid.inputs) {
    throw new Error("the browser golden was not written from the Go golden's inputs");
  }
  const entry: EnterFixture = {
    corpus: grid.enter.corpus,
    go: grid.enter.markdown,
    live: browser.enter.live,
    tree: grid.enter.tree,
  };
  process.stdout.write(JSON.stringify(entry));
} else {
  const engine = await headlessEngine();
  const input = readFileSync(0, "utf8");
  if (mode === "documents") {
    const { readingRecord } = await gridTools();
    const requests: BatchRequest[] = JSON.parse(input);
    const readings: BatchReading[] = requests.map((request) => {
      let reading: BatchReading["reading"];
      let record: string;
      try {
        const tree =
          "tree" in request
            ? built(engine, request.tree)
            : canonical(engine.parseMarkdown(request.markdown).toJSON() as DocumentJSON);
        reading = { tree };
        record = readingRecord(JSON.stringify(tree));
      } catch (error) {
        const message = error instanceof Error ? error.message : String(error);
        reading = { error: message };
        record = readingRecord({ refused: message });
      }
      return {
        reading,
        record,
        ...(request.want === undefined ? {} : { want: built(engine, request.want) }),
      };
    });
    process.stdout.write(JSON.stringify(readings));
  } else if (mode === "shapes" || mode === "read-back") {
    const typedBlocks = new Set(blockSchema.types.map(({ name }) => name));
    const shape = (tree: DocumentJSON) =>
      shapeOf(documentFromJSON(engine.schema, tree), typedBlocks);
    if (mode === "shapes") {
      const trees: DocumentJSON[] = JSON.parse(input);
      process.stdout.write(JSON.stringify(trees.map(shape)));
    } else {
      const [tree, markdown]: [DocumentJSON, string] = JSON.parse(input);
      const read: DocumentJSON = JSON.parse(
        JSON.stringify(engine.parseMarkdown(markdown).toJSON())
      );
      process.stdout.write(JSON.stringify([shape(tree), shape(read)]));
    }
  } else if (mode === "document") {
    process.stdout.write(JSON.stringify(engine.parseMarkdown(input).toJSON()));
  } else {
    const doc = engine.parseMarkdown(input);
    // Inline HTML draws from globalThis.document rather than the serializer's document.
    const window = new Window();
    const document = window.document as unknown as Document;
    Object.assign(globalThis, { document });
    process.stdout.write(JSON.stringify(readDocument(doc, document)));
    await window.happyDOM.close();
  }
}
