import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { type OrderId, witnessCases } from "../witness/cases";
import { judgeNotProducible } from "../witness/judge";
import {
  emptyRecord,
  missingFields,
  type RecordSink,
  recordFields,
  type WitnessRecord,
  writeWitnessRecord,
} from "../witness/record";
import {
  DOCUMENT_LIMIT,
  recordFiles,
  recordHeading,
  verdictOf,
  witnessDocuments,
} from "../witness/report";

// The witness record (e2e/witness/record.ts) against the plan's "Witness record" table: every
// field of the table is written out here, and a record missing any of them, or a key a field must
// hold, is named; a record that misses one is still written and attached, with the miss as its
// error; and no credential value a run names reaches the file. The report (e2e/witness/report.ts)
// writes no document past its bound, cuts no record, and refuses one that no document can hold.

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

/** A sink under this file's directory, keeping every attachment it was handed. */
function sink(row: string): RecordSink & { attached: { name: string; path: string }[] } {
  const attached: { name: string; path: string }[] = [];
  return {
    async attach(name, options) {
      attached.push({ name, path: options.path });
    },
    attached,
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

test("a field missing a key it must hold is named", () => {
  const judgement = { duplicated: [], extra: [], lost: [], surfaces: [], verdict: "no loss" };
  const judged: Record<string, unknown> = { ...fresh(), judgement };
  for (const [field, keys] of Object.entries(recordFields)) {
    const value = judged[field] as Record<string, unknown>;
    for (const key of keys) {
      const lacking = Object.fromEntries(Object.entries(value).filter(([name]) => name !== key));
      const missing = missingFields({ ...judged, [field]: lacking });
      expect({ key, missing }).toEqual({ key, missing: [`${field}.${key}`] });
    }
  }
});

test("a record missing a field is written and attached before its row asserts, with the miss as its error", async () => {
  const to = sink("missing");
  const record = without(fresh(), "stored") as unknown as WitnessRecord;
  const written = await writeWitnessRecord(to, record, []);
  expect(written.record.errors).toEqual(["the record holds no stored"]);
  expect(to.attached).toEqual([{ name: "witness record", path: written.path }]);
  expect(written.path.startsWith(join(directory, "missing"))).toBe(true);
  expect(JSON.parse(readFileSync(written.path, "utf8"))).toEqual(written.record);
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

test("the report reads a row's record once, not again in Playwright's copy of the attachment", async () => {
  const written = await writeWitnessRecord(sink("attached"), fresh(), []);
  // Playwright keeps an attached file's copy under the row's `attachments` directory.
  const attachments = join(directory, "attached", "attachments");
  mkdirSync(attachments, { recursive: true });
  copyFileSync(written.path, join(attachments, "witness-record-0123abcd.json"));
  expect(recordFiles(join(directory, "attached"))).toEqual([written.path]);
});

const header = { command: "the command", job: "the job" };

/** A record of the first case's class, as case `id` with first child type `block` in `order`,
 *  writer A on process a, whose order holds `pad` bytes more than it otherwise would. */
function padded(id: string, block: string | null, pad: number, order: OrderId): WitnessRecord {
  const record = fresh();
  record.order.events.push({
    at: 1,
    detail: "é".repeat(Math.floor(pad / 2)) + "x".repeat(pad % 2),
    what: "padding",
  });
  return {
    ...record,
    case: { ...record.case, block, id },
    order: { ...record.order, id: order },
    topology: { ...record.topology, writers: { A: "a" } },
  };
}

test("a report document holds a record up to the bound, its final newline counted, and refuses one a byte past it", () => {
  const [empty] = witnessDocuments([padded("the-case", null, 0, "a-first")], header);
  if (empty === undefined) throw new Error("the report wrote no document");
  const room = DOCUMENT_LIMIT - Buffer.byteLength(empty.text);
  const full = witnessDocuments([padded("the-case", null, room, "a-first")], header);
  expect(full.map(({ name, text }) => ({ bytes: Buffer.byteLength(text), name }))).toEqual([
    { bytes: DOCUMENT_LIMIT, name: empty.name },
  ]);
  expect(full[0]?.text.endsWith("```\n\n")).toBe(true);
  // One byte more fits no document: the case parts nothing, so its one numbered part is named
  // `-1`, two bytes more again.
  expect(() => witnessDocuments([padded("the-case", null, room + 1, "a-first")], header)).toThrow(
    `the record of the-case a-first, 1 process(es): A on a, is ${DOCUMENT_LIMIT + 3} bytes in a ` +
      `document of its own, past the ${DOCUMENT_LIMIT}-byte bound`
  );
});

test("a report past its bound splits by first child type, then by case, then into numbered parts of whole records", () => {
  // Each record takes about two fifths of a document, so two fit one and three do not.
  const pad = Math.floor(DOCUMENT_LIMIT * 0.4);
  const records = [
    padded("c1", "b1", pad, "a-first"),
    padded("c1", "b1", pad, "b-first"),
    padded("c2", "b1", pad, "a-first"),
    padded("c3", "b3-1", pad, "a-first"),
    padded("c4", "b3", pad, "api-while-held"),
    padded("c4", "b3", pad, "both-local"),
    padded("c4", "b3", pad, "page-before-api"),
  ];
  const [single] = witnessDocuments([padded("c0", null, 0, "a-first")], header);
  const name = single?.name.replace(/\.md$/u, "");
  const documents = witnessDocuments(records, header);
  const headings = records.map(recordHeading);
  expect(
    documents.map(({ name: part, text }) => [
      part,
      text.split("\n").filter((line) => line.startsWith("## ")),
    ])
  ).toEqual([
    [`${name}-b1-c1.md`, [headings[0], headings[1]]],
    [`${name}-b1-c2.md`, [headings[2]]],
    [`${name}-b3-1.md`, [headings[4], headings[5]]],
    [`${name}-b3-2.md`, [headings[6]]],
    [`${name}-b3-1-2.md`, [headings[3]]],
  ]);
  for (const { name: part, text } of documents) {
    expect({ part, within: Buffer.byteLength(text) <= DOCUMENT_LIMIT }).toEqual({
      part,
      within: true,
    });
  }
  for (const record of records) {
    const complete = JSON.stringify(record, null, 2);
    expect(
      documents.filter(({ text }) => text.includes(complete)).length,
      `${record.case.id} ${record.order.id} is kept whole, once`
    ).toBe(1);
  }
  expect(witnessDocuments([...records].reverse(), header)).toEqual(documents);
});

test("a not-producible record is complete and its report draws no content-loss conclusion", async () => {
  const entry = witnessCases.find((candidate) => candidate.id === "C-programmatic");
  if (entry === undefined) throw new Error("no C-programmatic case");
  const record = emptyRecord(entry, "a-first", "A first", "");
  record.commits = { harness: "harness", processes: {}, source: "merge-base-source" };
  record.judgement = judgeNotProducible(record.commits.source ?? "", [
    { content: "paragraph", oneParagraph: true, twoParagraphs: false },
  ]);
  expect(missingFields(record)).toEqual([]);
  for (const key of ["reason", "source", "rule"]) {
    const judgement = Object.fromEntries(
      Object.entries(record.judgement).filter(([name]) => name !== key)
    );
    expect(missingFields({ ...record, judgement })).toEqual([`judgement.${key}`]);
  }
  const written = await writeWitnessRecord(sink("not-producible"), record, []);
  expect(written.record.errors).toEqual([]);
  expect(verdictOf(written.record)).toBe("not producible");
  const [document] = witnessDocuments([written.record], header);
  expect(document?.text).toContain("| not producible | At source merge-base-source");
  expect(recordHeading(written.record)).toContain(
    "not producible (no transaction or raw Yjs frame attempted)"
  );
  expect(Object.hasOwn(written.record.judgement ?? {}, "lost")).toBe(false);
  const failed = { ...written.record, errors: ["a real harness failure"] };
  expect(verdictOf(failed)).toBe("error");
});

/** The table seed as the drag of Intro onto B1 leaves it (`draggedTableShape`): Intro's paragraph
 *  empty, a cell holding Intro before B1's own cell, and one empty cell at the end of each other
 *  row. */
function dragged(seed: DocumentJSON): DocumentJSON {
  const [intro, grid] = seed.content ?? [];
  const rows = (grid.content ?? []).map((row, index) => {
    const cells = row.content ?? [];
    if (index !== 2) {
      const pad = { content: [{ type: "paragraph" }], type: cells[0].type };
      return { ...row, content: [...cells, pad] };
    }
    const paragraph = { content: intro.content, type: "paragraph" };
    return { ...row, content: [{ content: [paragraph], type: "table_cell" }, ...cells] };
  });
  return {
    ...seed,
    content: [
      { ...intro, content: [] },
      { ...grid, content: rows },
    ],
  };
}

test("a drag's record names its table-shape change in its producer entry, apart from the judgement", async () => {
  const entry = witnessCases.find((candidate) => candidate.id === "C-drag");
  if (entry === undefined) throw new Error("no C-drag case");
  const seed = fixture(entry.seed).pm_json;
  const recordOf = (held: DocumentJSON): WitnessRecord => {
    const record = emptyRecord(entry, "a-first", "A first", fixture(entry.seed).markdown);
    for (const step of entry.steps) {
      record.producer[step.writer] = {
        does: step.does,
        fallback: false,
        producer: step.producers[0],
        programmatic: false,
      };
    }
    record.admitted.A = { connections: [], held, opened: seed, process: "a" };
    record.admitted.B = { connections: [], held: seed, opened: seed, process: "a" };
    return record;
  };
  const [drag, typed] = entry.steps;
  expect(recordOf(seed).case.edits).toEqual({ A: drag.edit, B: typed.edit });

  const named = await writeWitnessRecord(sink("drag-shape"), recordOf(dragged(seed)), []);
  expect(named.record.errors).toEqual([]);
  expect(named.record.judgement).toBeNull();
  expect(named.record.producer.A?.tableShape).toEqual({
    cellsPerRow: { after: [3, 3, 3], before: [2, 2, 2] },
    dropped: { column: 0, row: 2, text: "Intro" },
    padded: [
      { column: 2, row: 0, type: "table_header" },
      { column: 2, row: 1, type: "table_cell" },
    ],
    table: 0,
    target: { column: 1, row: 2, text: "B1" },
  });
  expect(Object.hasOwn(named.record.producer.B ?? {}, "tableShape")).toBe(false);

  // A held tree that is not the drag's names no change; the miss is an error unless the run
  // already recorded the producer's failure, which it does not repeat.
  const missed = await writeWitnessRecord(sink("drag-no-shape"), recordOf(seed), []);
  expect(missed.record.producer.A?.tableShape).toBeNull();
  expect(missed.record.errors).toHaveLength(1);
  expect(missed.record.errors[0]).toContain(
    "A's held tree names no table-shape change of its drag"
  );
  const failed = recordOf(seed);
  failed.errors.push("A's producer text-drag did not make its step");
  const written = await writeWitnessRecord(sink("drag-failed"), failed, []);
  expect(written.record.producer.A?.tableShape).toBeNull();
  expect(written.record.errors).toEqual(["A's producer text-drag did not make its step"]);
});
