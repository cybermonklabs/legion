import { gzipSync } from "node:zlib";
import type { ArtifactUploadResponse } from "@legion/contracts";
import type { APIRequestContext } from "@playwright/test";
import { dashboardOrigin } from "./api";
import { expect } from "./test";

export const countedNoun = "<b>drawn row</b>";
export const heldNoun = "<em>unchecked</em>";
export const heldKindNoun = "<strong>reference</strong>";
export const citedFile = "src/read#part?mode%.ts";
export const citedText = "// Keep <i>this example</i> literal.";

const commit = "0123456789abcdef0123456789abcdef01234567";
const citation = { file: citedFile, line: 2 };
const generated = { kind: "generated" };
const read = { key: "reads", kind: "read", passed: true, rows: 1, words: "reads" };
const snapshot = {
  format: "stack-explorer-v1",
  system: "Example Engine",
  commit,
  builtAt: null,
  heldNoun,
  heldKindNouns: { reference: { one: heldKindNoun, many: "references" } },
  countNouns: { read: countedNoun },
  holdsByNoun: true,
  viewGrid: { "@root": [["lookup", "archive"]] },
  knownMissing: [{ say: "The archive may also read the index.", cites: [citation] }],
  signalsNotDrawn: [],
  nodes: [
    {
      id: "reader",
      name: "Index reader",
      kind: "module",
      layer: null,
      parent: null,
      code: null,
      unresolved: 0,
      source: generated,
    },
    {
      id: "index",
      name: "Index",
      kind: "module",
      layer: null,
      parent: "reader",
      code: citation,
      unresolved: 0,
      source: generated,
    },
    {
      id: "store",
      name: "Record store",
      kind: "module",
      layer: null,
      parent: null,
      code: null,
      unresolved: 0,
      source: generated,
    },
  ],
  lines: [
    {
      id: "read-from-store",
      kind: "read",
      gates: [read.key],
      from: "index",
      to: "store",
      name: "Reads a record",
      words: null,
      coupling: null,
      group: null,
      ends: { from: [citation], to: [] },
      direction: "from-to",
      crosses: null,
      resolvedBy: null,
      sources: [generated],
      standIn: null,
    },
  ],
  gate: [{ ...read, group: null, rowsShown: 1, need: null, why: "", review: null, coupling: null }],
  kinds: [{ ...read, say: null, quiet: false, status: "", checkedAt: null }],
  heldBack: [],
  candidates: [
    ["reader", null],
    ["index", "reader"],
    ["store", null],
  ],
  divisions: [
    {
      format: "division-v1",
      division: "1 Example grouping",
      system: "Example Engine",
      levels: ["Part", "Piece", "<mark>module</mark>"],
      parts: [
        { id: "lookup", name: "Lookup", in: null, pieces: ["reader"] },
        { id: "archive", name: "Archive", in: null, pieces: ["store"] },
      ],
      not_placed: [],
    },
  ],
  notes: [],
  held: [{ from: "store", to: "index", kind: "reference", why: "Still to check" }],
  repo: {
    url: `https://github.com/example/engine/blob/${commit}/{file}#L{line}`,
    commit,
    short: commit.slice(0, 7),
    date: null,
    lineMap: {},
  },
};

async function uploadGzip(
  request: APIRequestContext,
  project: string,
  name: string,
  contents: unknown
) {
  const answer = await request.post(`/api/v1/projects/${project}/artifacts`, {
    headers: { Origin: dashboardOrigin },
    multipart: {
      name,
      file: {
        name,
        mimeType: "application/gzip",
        buffer: gzipSync(JSON.stringify(contents)),
      },
    },
  });
  expect(answer.status(), await answer.text()).toBe(201);
  return ((await answer.json()) as ArtifactUploadResponse).artifact;
}

export async function seedExplorerPolicyFiles(request: APIRequestContext, project: string) {
  await uploadGzip(request, project, "stack-explorer.example.engine.json.gz", snapshot);
  return uploadGzip(request, project, "stack-explorer.example.engine.source.json.gz", {
    [citedFile]: `export const index = 1;\n${citedText}\n`,
  });
}
