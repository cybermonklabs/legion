/** Node-safe access to the HTML first-line fixtures. Bun alone imports the grid builders and the
 *  headless engine (`engine-reading.ts`); the Chromium rows and the two-checkout comparison share
 *  this JSON interface and the unit order of `gen/compare-writers.ts`. */
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { fileURLToPath } from "node:url";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

/** A live writing: the Markdown, the error the writer threw, or, in the Chromium rows only,
 *  `stalled`: the live editor's load of the tree did not return within that many seconds, so its
 *  live writing is unobserved. A stalled tree has no writing and nothing reads one. */
export type Rendering = { markdown: string } | { error: string } | { stalled: number };
export type Reading = { tree: DocumentJSON } | { error: string };
/** A document the comparison writes whole and then block by block. */
export interface FixtureInput {
  name: string;
  pm_json: DocumentJSON;
}
/** One input of both grid goldens: the live bytes the browser golden pins, and what the engine's
 *  reading of those bytes is held to: the R1 tree, or the golden's record outside R1. */
export interface GridInput extends FixtureInput {
  live: string;
  want?: DocumentJSON;
  record?: string;
}
export interface FixtureCollection {
  inputs: string;
  counts: Record<string, number>;
  fixtures: FixtureInput[];
  grid: GridInput[];
}
/** Case 32304 as the grid goldens hold it: the corpus file it opens, the tree after Enter, Go's
 *  writing of that tree and the live editor's. */
export interface EnterFixture {
  corpus: string;
  tree: DocumentJSON;
  go: string;
  live: string;
}
export interface FixtureUnit {
  entry: string;
  block: "whole" | number;
  doc: DocumentJSON;
}
/** One unit's live writing in the file `DISPATCH_E2E_FIXTURE_WRITINGS_OUT` names. */
export interface FixtureWriting {
  entry: string;
  block: "whole" | number;
  /** SHA-256 hex of `JSON.stringify(unit.doc)`, the tree given to `setDocumentJSON`. */
  input: string;
  rendering: Rendering;
}
/** That file: the Go golden's `inputs`, the collection's counts with its entries and units, the
 *  bound in seconds on each call that wrote units (a unit not written within it alone is
 *  `{ stalled: stallSeconds }`), and every unit's writing in `fixtureUnits` order. */
export interface FixtureWritings {
  inputs: string;
  counts: Record<string, number>;
  stallSeconds: number;
  writings: FixtureWriting[];
}
/** Markdown to read, or a tree to build, through the engine's schema; `want`, when given, is
 *  built the same way to compare against. */
export type BatchRequest = ({ markdown: string } | { tree: DocumentJSON }) & {
  want?: DocumentJSON;
};
export interface BatchReading {
  reading: Reading;
  /** The grid golden's record of `reading` (`readingRecord`). */
  record: string;
  want?: DocumentJSON;
}

const ENGINE_SCRIPT = fileURLToPath(new URL("./engine-reading.ts", import.meta.url));

function engine<T>(mode: string, input = ""): T {
  return JSON.parse(
    execFileSync("bun", [ENGINE_SCRIPT, mode], {
      encoding: "utf8",
      input,
      maxBuffer: 256 * 1024 * 1024,
      timeout: 600_000,
    })
  ) as T;
}

/** Every corpus entry, then span and HTML controls, then every input of both grid goldens.
 *  The Bun helper refuses a missing or mismatched golden rather than shrinking the collection. */
export function collectFixtureInputs(): FixtureCollection {
  return engine<FixtureCollection>("html-first-line-fixtures");
}

export function enterFixture(): EnterFixture {
  return engine<EnterFixture>("html-first-line-enter");
}

/** One engine process for the whole batch, including refusals; never one process per row. */
export function engineDocuments(requests: BatchRequest[]): BatchReading[] {
  const readings = engine<BatchReading[]>("documents", JSON.stringify(requests));
  if (readings.length !== requests.length) throw new Error("the engine omitted batch readings");
  return readings;
}

/** The comparison's existing order: each whole fixture immediately followed by its blocks. */
export function* fixtureUnits(collection: FixtureCollection): Generator<FixtureUnit> {
  for (const { name, pm_json } of [...collection.fixtures, ...collection.grid]) {
    yield { entry: name, block: "whole", doc: pm_json };
    for (const [block, node] of (pm_json.content ?? []).entries()) {
      yield { entry: name, block, doc: { type: "doc", content: [node] } };
    }
  }
}

export function inputFingerprint(doc: DocumentJSON): string {
  return createHash("sha256").update(JSON.stringify(doc)).digest("hex");
}

/** Refuses a writing file unless it holds exactly `collection`'s units, in `fixtureUnits` order,
 *  each with the fingerprint of the tree that unit gives `setDocumentJSON`, under a positive bound
 *  that each stalled unit names. */
export function validateFixtureWritings(
  file: FixtureWritings,
  collection: FixtureCollection
): void {
  if (file.inputs !== collection.inputs) {
    throw new Error(
      `fixture writings name inputs ${file.inputs}, the collection ${collection.inputs}`
    );
  }
  if (typeof file.stallSeconds !== "number" || !(file.stallSeconds > 0)) {
    throw new Error(
      `fixture writings name the bound ${JSON.stringify(file.stallSeconds)}, not a positive number of seconds`
    );
  }
  let index = 0;
  for (const unit of fixtureUnits(collection)) {
    const writing = file.writings[index];
    const input = inputFingerprint(unit.doc);
    if (
      writing?.entry !== unit.entry ||
      writing.block !== unit.block ||
      writing.input !== input ||
      !(
        "markdown" in writing.rendering ||
        "error" in writing.rendering ||
        ("stalled" in writing.rendering && writing.rendering.stalled === file.stallSeconds)
      )
    ) {
      throw new Error(
        `fixture writing ${index}: ${JSON.stringify(writing)}, want ${unit.entry} ${unit.block} ${input}`
      );
    }
    index += 1;
  }
  if (file.writings.length !== index || file.counts.units !== index) {
    throw new Error(
      `fixture writings hold ${file.writings.length} writings and count ${file.counts.units} units, the collection ${index}`
    );
  }
}

/** Node.Equal's comparison: only block identity is absent. All other attributes and marks stay. */
export function canonical(node: DocumentJSON): DocumentJSON {
  const attrs = { ...node.attrs };
  delete attrs.blockId;
  return {
    ...node,
    ...(node.attrs === undefined ? {} : { attrs }),
    ...(node.content === undefined ? {} : { content: node.content.map(canonical) }),
  };
}
