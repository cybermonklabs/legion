import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { type OrderId, witnessCases } from "../witness/cases";
import type { WireFrame } from "../witness/doc-wire";
import {
  emptyRecord,
  missingFields,
  type RecordSink,
  recordFields,
  type ServingBuild,
  type WitnessRecord,
  writeWitnessRecord,
} from "../witness/record";
import { artifactSlug, type WitnessDocument, witnessDocuments } from "../witness/report";

// The witness record (e2e/witness/record.ts) against the plan's "Witness record" table: every
// field of the table is written out here, and a record missing any of them is named; and no
// credential value a run names reaches the file. The report (e2e/witness/report.ts) links each
// record's document by the slug Dispatch gives it, and holds each record as compact JSON with its
// frames counted.

const FIELDS = [
  "case",
  "topology",
  "order",
  "producer",
  "commits",
  "fixture",
  "admitted",
  "held",
  "merged",
  "afterMerge",
  "verdict",
  "refusals",
  "stored",
  "markdown",
  "reloaded",
  "judgement",
];

const directory = temporaryDirectory("witness-record-");

const [first] = witnessCases;

/** A fresh record of the case table's first case, as a run starts one. */
function fresh(): WitnessRecord {
  if (first === undefined) throw new Error("the case table holds no case");
  return emptyRecord(first, "a-first", "the order's sentence", "the seed's Markdown\n");
}

/** A sink under this file's directory. */
function sink(row: string): RecordSink {
  return {
    attach: () => Promise.resolve(),
    outputPath: (...segments) => join(directory, row, ...segments),
  };
}

/** `record` without its field `field`. */
function without(record: WitnessRecord, field: string): Record<string, unknown> {
  return Object.fromEntries(Object.entries(record).filter(([name]) => name !== field));
}

test("a run's record starts with every field of the Witness record table", () => {
  const record = fresh();
  expect(FIELDS.filter((field) => !Object.hasOwn(record, field))).toEqual([]);
  expect(Object.keys(recordFields).sort()).toEqual([...FIELDS].sort());
  expect(missingFields(record)).toEqual([]);
});

test("a record missing any field of the table is named", () => {
  for (const field of FIELDS) {
    expect({ field, missing: missingFields(without(fresh(), field)) }).toEqual({
      field,
      missing: [field],
    });
  }
  expect(missingFields(null)).toEqual(Object.keys(recordFields));
});

test("no credential value of the run reaches a written record, and the record says one was removed", async () => {
  const to = sink("credential");
  const cookie = "2.YWxpY2VAZXhhbXBsZS5jb20.0.1765300000.c2lnbmVkLW1hYw";
  const record = fresh();
  record.order.events.push({ at: 1, detail: { header: `dsession=${cookie}` }, what: "a leak" });
  const written = await writeWitnessRecord(to, record, ["e2e-token", cookie]);
  const text = readFileSync(written.path, "utf8");
  expect(text.includes(cookie)).toBe(false);
  expect(text).toContain("[a credential, removed]");
  expect(JSON.stringify(written.record).includes(cookie)).toBe(false);
  expect(written.record.errors).toEqual([
    "1 credential value(s) reached the record and were removed",
  ]);
});

const WHOLE_RECORDS = "gs://theorem-build-io/out/linux/linux-3300/run-1/results.tgz";

const header = {
  command: "the command",
  job: "the job",
  linkBase: "dispatch://LINUX-3300/artifact/",
  wholeRecords: WHOLE_RECORDS,
};

/** The documents the report writes of `records` that hold records: all but the summary, which
 *  comes first. */
function recordDocuments(records: readonly WitnessRecord[]): WitnessDocument[] {
  const [summary, ...documents] = witnessDocuments(records, header);
  expect(summary?.name).toBe("witness-summary.md");
  return documents;
}

const NEW: ServingBuild = { commit: "the new commit", dashboardEntry: "assets/index-new.js" };

/** A fresh record of case `id` in `order`, pages A and B on process a, which serves `NEW`. */
function caseRecord(id: string, order: OrderId): WitnessRecord {
  const entry = witnessCases.find((candidate) => candidate.id === id);
  if (entry === undefined) throw new Error(`no case ${id}`);
  const record = emptyRecord(entry, order, "the order's sentence", "");
  record.topology = { builds: {}, processes: 1, writers: { A: "a", B: "a" } };
  record.commits = { harness: "the harness", processes: { a: NEW }, source: "the source" };
  return record;
}

test("a document's link names it by the slug Dispatch gives its file name", () => {
  const names = [
    "witness-summary.md",
    "witness-list-items-one-process-control:L-checked-rule-only:alone-A.md",
    "Witness  Records__(two builds)!.md",
    "--.Leading, and trailing..--",
    "é:.",
  ];
  expect(names.map(artifactSlug)).toEqual([
    "witness-summary-md",
    "witness-list-items-one-process-control-l-checked-rule-only-alone-a-md",
    "witness-records-two-builds-md",
    "leading-and-trailing",
    "artifact",
  ]);
});

test("a record document holds each record as compact JSON, every field kept but logs.frames, which reads as its count", () => {
  const frame = (at: number, phase: WireFrame["phase"]): WireFrame => ({
    at,
    bytes: "AAE=",
    connection: "A-1",
    direction: "out",
    frame: { document: "the document", kind: "query-awareness" },
    page: "A",
    phase,
  });
  const record = caseRecord("L-plain-bullet-list-only", "a-first");
  record.held = [frame(2, "held")];
  record.observers = { a: { frames: [frame(3, "released")], scope: "read-write" } };
  record.logs = {
    frames: [frame(1, "baseline"), frame(2, "held"), frame(3, "released")],
    gate: [{ at: 4, what: "acquired" }],
    navigations: [{ at: 5, by: "harness", page: "A", url: "/WIT/issues/WIT-1" }],
    sockets: [{ process: "a", url: "/doc/WIT-1" }],
  };
  const [document] = recordDocuments([record]);
  expect(document?.name).toBe("witness-list-items-one-process.md");
  const lines = document?.text.split("\n") ?? [];
  const opened = lines.indexOf("```json");
  // The record is one line between its fences: compact, not indented.
  expect(lines[opened + 2]).toBe("```");
  const { logs, ...fields } = record;
  expect(JSON.parse(lines[opened + 1] ?? "")).toEqual({
    ...fields,
    logs: { frameCount: 3, gate: logs.gate, navigations: logs.navigations, sockets: logs.sockets },
  });
  // The record the report was handed keeps every frame.
  expect(record.logs.frames).toHaveLength(3);
});
