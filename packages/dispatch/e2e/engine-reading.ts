// Run with bun, not Playwright: Node cannot load the proof editor's TypeScript dependencies.
// Default: read Markdown on stdin and print DocumentReading. `document`: print its document JSON.
// `documents`: batch-read [{markdown,want?}], preserving every refusal. The HTML modes share the
// committed grid builders with the Bun grid and the two-checkout comparison, never bun:test.
import { readFileSync } from "node:fs";
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "@legion/proof-editor/headless";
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

/** Builds the engine only in modes that read or build documents, not those that list fixtures. */
function headlessEngine(): Promise<HeadlessProofEditor> {
  const blockSchema = JSON.parse(
    readFileSync(
      new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
      "utf8"
    )
  );
  return createHeadlessProof({ blockSchema });
}
const mode = process.argv[2];

/** This test loading boundary uses a URL import: a static import would pull proof-editor's test
 *  sources into e2e's composite rootDir. Only Bun loads them, not Playwright's Node process. */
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
} else if (mode === "documents") {
  const engine = await headlessEngine();
  const { readingRecord } = await gridTools();
  const requests: BatchRequest[] = JSON.parse(readFileSync(0, "utf8"));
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
} else {
  const engine = await headlessEngine();
  const doc = engine.parseMarkdown(readFileSync(0, "utf8"));
  if (mode === "document") {
    process.stdout.write(JSON.stringify(doc.toJSON()));
  } else {
    // The reading is the serialized document's DOM. Inline HTML draws from globalThis.document.
    const window = new Window();
    const document = window.document as unknown as Document;
    Object.assign(globalThis, { document });
    process.stdout.write(JSON.stringify(readDocument(doc, document)));
    await window.happyDOM.close();
  }
}
