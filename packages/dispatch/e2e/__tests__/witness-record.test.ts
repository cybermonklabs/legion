import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { witnessCases } from "../witness/cases";
import {
  emptyRecord,
  missingFields,
  type RecordSink,
  recordFields,
  type WitnessRecord,
  writeWitnessRecord,
} from "../witness/record";
import { recordFiles } from "../witness/report";

// The witness record (e2e/witness/record.ts) against the plan's "Witness record" table: every
// field of the table is written out here, and a record missing any of them, or a key a field must
// hold, is named; a record that misses one is still written and attached, with the miss as its
// error; and no credential value a run names reaches the file.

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
