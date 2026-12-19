import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { ArtifactBlock } from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { type OrderId, witnessCases } from "../witness/cases";
import { DOCUMENT_CLOSE_CODES, type WireClose, type WireFrame } from "../witness/doc-wire";
import { judgeNotProducible, type Loss } from "../witness/judge";
import {
  emptyRecord,
  missingFields,
  type RecordSink,
  recordFields,
  type ServingBuild,
  type WitnessRecord,
  writeWitnessRecord,
} from "../witness/record";
import {
  artifactSlug,
  DOCUMENT_LIMIT,
  recordFiles,
  recordHeading,
  verdictOf,
  type WitnessDocument,
  witnessDocuments,
} from "../witness/report";
import {
  type ItemPathRead,
  itemFindings,
  type RollbackEvidence,
  reportedLines,
  rollbackFindings,
} from "../witness/rollback";

// The witness record (e2e/witness/record.ts) against the plan's "Witness record" table: every
// field of the table is written out here, and a record missing any of them, or a key a field must
// hold, is named; a record that misses one is still written and attached, with the miss as its
// error; and no credential value a run names reaches the file. The report (e2e/witness/report.ts)
// writes its summary first, linking each record's document by the slug Dispatch gives it, then
// each class's records on each process count and the runs across two builds, each document with
// its table and each record compact JSON with its frames counted, in as few numbered parts as hold
// them where one document does not; it writes no document past its bound, cuts no record, titles
// each document by its final name, and refuses a record that no document can hold.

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
  "sequence",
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

/** The lines of `text` that head a record or a summary table. */
function headingsOf(text: string): string[] {
  return text.split("\n").filter((line) => line.startsWith("## "));
}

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

const NEW: ServingBuild = { commit: "the new commit", dashboardEntry: "assets/index-new.js" };
const OLD: ServingBuild = { commit: "the old commit", dashboardEntry: "assets/index-old.js" };

/** A fresh record of case `id` in `order` on `processes` processes, page A on process a and page B
 *  on b where there are two, each process serving `NEW`. */
function caseRecord(id: string, order: OrderId, processes: 1 | 2): WitnessRecord {
  const entry = witnessCases.find((candidate) => candidate.id === id);
  if (entry === undefined) throw new Error(`no case ${id}`);
  const record = emptyRecord(entry, order, "the order's sentence", "");
  record.topology = { builds: {}, processes, writers: { A: "a", B: processes === 1 ? "a" : "b" } };
  record.commits = {
    harness: "the harness",
    processes: processes === 1 ? { a: NEW } : { a: NEW, b: NEW },
    source: "the source",
  };
  return record;
}

test("a report document holds a record up to the bound, its final newline counted, and refuses one a byte past it", () => {
  const record = padded("the-case", null, 0, "a-first");
  const [empty] = recordDocuments([record]);
  if (empty === undefined) throw new Error("the report wrote no record document");
  expect(empty.name).toBe(`witness-${record.case.className}-one-process.md`);
  const room = DOCUMENT_LIMIT - Buffer.byteLength(empty.text);
  const full = recordDocuments([padded("the-case", null, room, "a-first")]);
  expect(full.map(({ name, text }) => ({ bytes: Buffer.byteLength(text), name }))).toEqual([
    { bytes: DOCUMENT_LIMIT, name: empty.name },
  ]);
  expect(full[0]?.text.endsWith("```\n\n")).toBe(true);
  // One byte more fits no document: its one numbered part is named `-1`, two bytes more again.
  expect(() => witnessDocuments([padded("the-case", null, room + 1, "a-first")], header)).toThrow(
    `the record of the-case a-first, 1 process(es): A on a, is ${DOCUMENT_LIMIT + 3} bytes in a ` +
      `document of its own, past the ${DOCUMENT_LIMIT}-byte bound`
  );
});

test("a record document holds its records whole in their order, in one document where they fit and else in as few numbered parts as hold them, each titled by its name", () => {
  const [single] = recordDocuments([padded("c0", null, 0, "a-first")]);
  const name = single?.name.replace(/\.md$/u, "");
  // Records of other first child types and cases share a document while they fit.
  const apart = [padded("c1", "b1", 0, "a-first"), padded("c2", "b2", 0, "a-first")];
  expect(recordDocuments(apart).map(({ name: part, text }) => [part, headingsOf(text)])).toEqual([
    [`${name}.md`, apart.map(recordHeading)],
  ]);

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
  const documents = recordDocuments(records);
  const headings = records.map(recordHeading);
  const laidOut = documents.map(({ name: part, text }) => [
    part,
    text.split("\n", 1)[0],
    headingsOf(text),
  ]);
  // Each part takes the next records in order, across first child types and cases, while they fit.
  expect(laidOut).toEqual([
    [`${name}-1.md`, `# ${name}-1`, [headings[0], headings[1]]],
    [`${name}-2.md`, `# ${name}-2`, [headings[2], headings[3]]],
    [`${name}-3.md`, `# ${name}-3`, [headings[4], headings[5]]],
    [`${name}-4.md`, `# ${name}-4`, [headings[6]]],
  ]);
  for (const { name: part, text } of documents) {
    expect({ part, within: Buffer.byteLength(text) <= DOCUMENT_LIMIT }).toEqual({
      part,
      within: true,
    });
  }
  for (const record of records) {
    const { frames, ...logs } = record.logs;
    const complete = JSON.stringify({ ...record, logs: { ...logs, frameCount: frames.length } });
    expect(
      documents.filter(({ text }) => text.includes(complete)).length,
      `${record.case.id} ${record.order.id} is kept whole, once`
    ).toBe(1);
  }
  expect(recordDocuments([...records].reverse())).toEqual(documents);
});

test("a document whose name Dispatch would slug as an earlier document's takes a suffix, and is titled and linked by the name it takes", () => {
  // No case of the table has the class `list.items`, but a record read from disk can, and its
  // document's name reads as the list-items one's once slugged.
  const className = "list.items" as string as WitnessRecord["case"]["className"];
  const other = padded("c2", null, 0, "a-first");
  const records = [
    padded("c1", null, 0, "a-first"),
    { ...other, case: { ...other.case, className } },
  ];
  const [summary, ...documents] = witnessDocuments(records, header);
  expect(documents.map(({ name: part, text }) => [part, text.split("\n", 1)[0]])).toEqual([
    ["witness-list-items-one-process.md", "# witness-list-items-one-process"],
    ["witness-list.items-one-process-2.md", "# witness-list.items-one-process-2"],
  ]);
  const links = summary?.text.split("\n").map((line) => line.split(" | ").at(-1));
  expect(links).toContain(
    "[witness-list-items-one-process.md](dispatch://LINUX-3300/artifact/" +
      "witness-list-items-one-process-md): c1 a-first, 1 process(es) |"
  );
  expect(links).toContain(
    "[witness-list.items-one-process-2.md](dispatch://LINUX-3300/artifact/" +
      "witness-list-items-one-process-2-md): c2 a-first, 1 process(es) |"
  );
});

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
  const record = caseRecord("L-plain-bullet-list-only", "a-first", 1);
  record.held = [frame(2, "held")];
  record.observers = { a: { frames: [frame(3, "released")], scope: "read-write" } };
  record.logs = {
    frames: [frame(1, "baseline"), frame(2, "held"), frame(3, "released")],
    gate: [{ at: 4, what: "acquired" }],
    navigations: [{ at: 5, by: "harness", page: "A", url: "/WIT/issues/WIT-1" }],
    severed: [],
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
    logs: {
      frameCount: 3,
      gate: logs.gate,
      navigations: logs.navigations,
      severed: logs.severed,
      sockets: logs.sockets,
    },
  });
  // The record the report was handed keeps every frame.
  expect(record.logs.frames).toHaveLength(3);
});

test("the report writes its summary first, then one document for each class and process count, and one for the runs across two builds", () => {
  const crossed = caseRecord("T-menu-delete-type", "a-first", 2);
  crossed.commits = { ...crossed.commits, processes: { a: NEW, b: OLD } };
  const records = [
    caseRecord("L-plain-bullet-list-only", "a-first", 1),
    caseRecord("L-plain-bullet-list-only", "both-local", 2),
    caseRecord("A-plain-delete-p2", "api-while-held", 2),
    caseRecord("T-menu-delete-type", "b-first", 1),
    caseRecord("T-menu-delete-type", "b-first", 2),
    crossed,
  ];
  const [oneList, twoList, twoApi, oneTable, twoTable, acrossTables] = records.map(recordHeading);
  expect(recordDocuments(records).map(({ name, text }) => [name, headingsOf(text)])).toEqual([
    ["witness-api-delete-two-processes.md", [twoApi]],
    ["witness-cross-build.md", [acrossTables]],
    ["witness-list-items-one-process.md", [oneList]],
    ["witness-list-items-two-processes.md", [twoList]],
    ["witness-tables-one-process.md", [oneTable]],
    ["witness-tables-two-processes.md", [twoTable]],
  ]);
});

test("every document opens with its records' commits, the Job, the command and where the whole records are", () => {
  const records = [
    caseRecord("L-plain-bullet-list-only", "a-first", 1),
    caseRecord("L-plain-bullet-list-only", "both-local", 2),
  ];
  const served = "serves commit `the new commit`, dashboard build `assets/index-new.js`";
  const opening = (...processes: string[]): string[] => [
    "- Source commit (the checkout of the run that wrote this record): `the source`",
    "- Harness commit: `the harness`",
    ...processes.map((process) => `- Process ${process} ${served}`),
    "- Job: the job",
    "- Command: `the command`",
    `- Whole records, \`logs.frames\` included: ${WHOLE_RECORDS}`,
  ];
  const openings = witnessDocuments(records, header).map(({ name, text }) => [
    name,
    ...text.split("\n\n", 2).map((part) => part.split("\n")),
  ]);
  expect(openings).toEqual([
    ["witness-summary.md", ["# witness-summary"], opening("a", "b")],
    ["witness-list-items-one-process.md", ["# witness-list-items-one-process"], opening("a")],
    [
      "witness-list-items-two-processes.md",
      ["# witness-list-items-two-processes"],
      opening("a", "b"),
    ],
  ]);
});

test("the summary gives each case and order under its class and topology, with its verdict, what it lost or duplicated of its class's fixture, and a link to its record's document beside the record's heading", () => {
  const lost = caseRecord("L-checked-bullet-list-only", "a-first", 1);
  expect(lost.fixture).toMatchObject({
    boxes: [{ checked: true, words: ["ALPHA", "BRAVO", "CHARLIE", "DELTA"] }],
    marks: [{ mark: "strong", word: "DELTA" }],
  });
  const surfaces = ["room:a", "stored", "live:a", "reloaded:A"];
  const loss = (kind: Loss["kind"], what: string, surface: string): Loss => ({
    detail: "no text of the surface holds it",
    kind,
    surface,
    what,
  });
  lost.judgement = {
    duplicated: [
      { kind: "word", of: "CHARLIE", surface: "stored", text: "CHARLIE", within: "CHARLIE" },
      { kind: "word", of: "CHARLIE", surface: "stored", text: "CHARLIE", within: "CHARLIEx" },
      { kind: "fragment", of: "DELTA", surface: "live:a", text: "DEL", within: "DELDELTA" },
    ],
    expected: lost.fixture,
    extra: [],
    lost: [
      loss("word", "DELTA", "room:a"),
      ...surfaces.map((surface) => loss("mark", "strong of DELTA", surface)),
      loss("word", "DELTA", "stored"),
      loss("box", "checked=true of the item holding ALPHA BRAVO CHARLIE DELTA", "reloaded:A"),
    ],
    surfaces,
    verdict: "loss",
  };
  const failed = caseRecord("L-checked-bullet-list-only", "b-first", 1);
  failed.errors.push("A's producer node-selection-delete did not make its step");
  const kept = caseRecord("T-menu-delete-type", "b-first", 2);
  kept.judgement = {
    duplicated: [],
    expected: kept.fixture,
    extra: [],
    lost: [],
    surfaces,
    verdict: "no loss",
  };
  const crossed = caseRecord("T-menu-delete-type", "a-first", 2);
  crossed.commits = { ...crossed.commits, processes: { a: NEW, b: OLD } };
  crossed.judgement = kept.judgement;
  const schema = caseRecord("C-programmatic", "a-first", 1);
  const notProducible = judgeNotProducible("the source", [
    { content: "paragraph", oneParagraph: true, twoParagraphs: false },
  ]);
  schema.judgement = notProducible;

  const [summary] = witnessDocuments([kept, schema, failed, crossed, lost], header);
  expect(summary?.name).toBe("witness-summary.md");
  const lines = summary?.text.split("\n") ?? [];
  const table = (heading: string, ...rows: string[]): string[] => [
    heading,
    "",
    "| Case | Order | Verdict | Lost, duplicated, blocks gone, landed, promoted, schema result or error | Document |",
    "| --- | --- | --- | --- | --- |",
    ...rows,
    "",
  ];
  // The link to a document is the link base and its file name's slug, beside the heading the
  // record has there.
  const at = (document: string, record: WitnessRecord): string =>
    `[${document}.md](dispatch://LINUX-3300/artifact/${document}-md): ` +
    recordHeading(record).replace(/^## /u, "");
  const items = "witness-list-items-one-process";
  expect(lines.slice(lines.findIndex((line) => line.startsWith("## ")))).toEqual([
    ...table(
      "## cell-producers, one process",
      `| C-programmatic | a-first | not producible | ${notProducible.reason} | ` +
        `${at("witness-cell-producers-one-process", schema)} |`
    ),
    ...table(
      "## list-items, one process",
      "| L-checked-bullet-list-only | a-first | loss | lost word DELTA (room:a, stored); " +
        "lost mark strong of DELTA (every surface); lost box checked=true of the item holding " +
        "ALPHA BRAVO CHARLIE DELTA (reloaded:A); duplicated word CHARLIE (stored); " +
        `duplicated fragment DEL of DELTA (live:a) | ${at(items, lost)} |`,
      "| L-checked-bullet-list-only | b-first | error | A's producer node-selection-delete " +
        `did not make its step | ${at(items, failed)} |`
    ),
    ...table(
      "## tables, two processes",
      `| T-menu-delete-type | b-first | no loss |  | ${at("witness-tables-two-processes", kept)} |`
    ),
    ...table(
      "## tables, two processes on two builds",
      `| T-menu-delete-type | a-first | no loss |  | ${at("witness-cross-build", crossed)} |`
    ),
    "",
  ]);
  expect(recordHeading(schema)).toBe(
    "## C-programmatic a-first, 1 process(es) — not producible (no transaction or raw Yjs " +
      "frame attempted)"
  );
});

test("a summary row names each block a surface lacks, where an inserted word landed and the repair's promotion", () => {
  const noLoss = (record: WitnessRecord, surfaces: string[]) => {
    record.judgement = {
      duplicated: [],
      expected: record.fixture,
      extra: [],
      lost: [],
      surfaces,
      verdict: "no loss",
    };
  };
  const rule = caseRecord("L-plain-rule-siblings", "a-first", 1);
  noLoss(rule, ["stored", "live:a"]);
  const alpha = { at: "1.1.0", block: "paragraph", deleted: true, words: ["ALPHA"] };
  const item = { at: "1.1", block: "list_item", deleted: false, words: ["ALPHA", "BRAVO"] };
  const hr = { at: "1.1.2", block: "hr", deleted: false, words: [] };
  rule.blocks = [
    { missing: [alpha], surface: "merged" },
    { missing: [item, alpha, hr], surface: "stored" },
    { missing: [item, alpha, hr], process: "a", surface: "live:a" },
    { missing: [], process: "a", refused: "the socket closed", surface: "reader:a" },
  ];
  const insert = caseRecord("C-api-insert", "api-while-held", 1);
  noLoss(insert, ["stored"]);
  insert.producer.api = {
    does: "inserts INSERTED",
    fallback: false,
    landed: [
      {
        after: { at: "1", block: "table" },
        at: "2",
        block: "paragraph",
        within: [],
        word: "INSERTED",
      },
    ],
    producer: "api-anchored-insert",
    programmatic: false,
  };
  const promoted = caseRecord("T-repair-promote-type", "a-first", 1);
  noLoss(promoted, ["stored"]);
  promoted.producer.A = {
    does: "deletes the header row",
    fallback: true,
    producer: "programmatic-header-row-delete",
    programmatic: true,
    promotion: {
      bodyRowText: "A1A2",
      transactionFirstRow: "table_row",
      viewFirstRow: "table_header_row",
      viewFirstRowText: "A1A2",
    },
  };
  const [summary] = witnessDocuments([rule, insert, promoted], header);
  const rows = (summary?.text.split("\n") ?? []).filter((line) => / no loss \| [^|]/u.test(line));
  expect(rows.map((line) => line.split(" | ")[3])).toEqual([
    "api's INSERTED landed in the paragraph at 2 at the top level, after the table at 1",
    "gone paragraph ALPHA at 1.1.0, deleted by a step (every surface); gone list_item ALPHA " +
      "BRAVO at 1.1 (stored, live:a); gone hr (no word) at 1.1.2 (stored, live:a)",
    "A's transaction left a table_row first and table repair made it a table_header_row " +
      "reading A1A2",
  ]);
});

test("a record document opens with its header, then a table of each of its records, then each record", () => {
  const lost = caseRecord("L-checked-bullet-list-only", "a-first", 1);
  lost.judgement = {
    duplicated: [
      { kind: "fragment", of: "DELTA", surface: "stored", text: "DEL", within: "DELDELTA" },
    ],
    expected: lost.fixture,
    extra: [],
    lost: [{ detail: "no text holds it", kind: "word", surface: "stored", what: "DELTA" }],
    surfaces: ["stored", "live:a"],
    verdict: "loss",
  };
  const failed = caseRecord("L-checked-bullet-list-only", "b-first", 1);
  failed.errors.push("the observer on a failed");
  const [document] = recordDocuments([failed, lost]);
  const [title, opening, table, first] = document?.text.split("\n\n") ?? [];
  expect([title, opening?.split("\n")[0], table?.split("\n"), first]).toEqual([
    "# witness-list-items-one-process",
    "- Source commit (the checkout of the run that wrote this record): `the source`",
    [
      "| Case | Topology | Order | Verdict | Lost, duplicated, blocks gone, landed, promoted or schema result |",
      "| --- | --- | --- | --- | --- |",
      "| L-checked-bullet-list-only | 1 process(es): A on a, B on a | a-first | loss | " +
        "lost word DELTA (stored); duplicated fragment DEL of DELTA (stored) |",
      "| L-checked-bullet-list-only | 1 process(es): A on a, B on a | b-first | error | " +
        "the observer on a failed |",
    ],
    recordHeading(lost),
  ]);
});

test("a summary past its bound is split by class, and a class whose own summary passes it is refused", () => {
  // A record of case `id` in `order` whose error takes `share` of a document in its summary row,
  // and twice that in its record document, in its table row and in the record.
  const failing = (id: string, order: OrderId, share: number): WitnessRecord => {
    const record = caseRecord(id, order, 1);
    record.errors.push("x".repeat(Math.floor(DOCUMENT_LIMIT * share)));
    return record;
  };
  const records = [
    failing("L-plain-bullet-list-only", "a-first", 0.4),
    failing("T-menu-delete-type", "a-first", 0.4),
    failing("K-tab", "a-first", 0.4),
  ];
  const documents = witnessDocuments(records, header);
  expect(documents.map(({ name }) => name)).toEqual([
    "witness-summary-list-items.md",
    "witness-summary-list-kind-and-tab.md",
    "witness-summary-tables.md",
    "witness-list-items-one-process.md",
    "witness-list-kind-and-tab-one-process.md",
    "witness-tables-one-process.md",
  ]);
  expect(documents.slice(0, 3).map(({ text }) => headingsOf(text))).toEqual([
    ["## list-items, one process"],
    ["## list-kind-and-tab, one process"],
    ["## tables, one process"],
  ]);
  for (const { name, text } of documents) {
    expect({ name, within: Buffer.byteLength(text) <= DOCUMENT_LIMIT }).toEqual({
      name,
      within: true,
    });
  }
  const crowded = [
    failing("K-tab", "a-first", 0.4),
    failing("K-tab", "b-first", 0.4),
    failing("K-tab", "both-local", 0.4),
  ];
  expect(() => witnessDocuments(crowded, header)).toThrow(
    /^the summary of list-kind-and-tab is \d+ bytes/u
  );
  expect(() => witnessDocuments(crowded, header)).toThrow(`past the ${DOCUMENT_LIMIT}-byte bound`);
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
  const [summary] = witnessDocuments([written.record], header);
  expect(summary?.name).toBe("witness-summary.md");
  expect(summary?.text).toContain("| not producible | At source merge-base-source");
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

test("a written record keeps each before and after step in order, and its sever apart from the refusals", async () => {
  const entry = witnessCases.find(({ id }) => id === "K-tab-redo");
  if (entry === undefined) throw new Error("no typist Redo case");
  const record = emptyRecord(entry, "a-first", "A first", fixture(entry.seed).markdown);
  const [undo, redo] = entry.after ?? [];
  if (undo === undefined || redo === undefined) throw new Error("no Undo and Redo sequence");
  record.sequence.push(
    {
      at: 10,
      does: undo.does,
      edit: undo.edit,
      phase: "after",
      producer: "keyboard-undo",
      tree: fixture("witness-K-nested").pm_json,
      writer: "B",
    },
    {
      at: 20,
      does: redo.does,
      edit: redo.edit,
      phase: "after",
      producer: "keyboard-redo",
      tree: null,
      writer: "B",
    }
  );
  record.logs = {
    ...record.logs,
    severed: [
      {
        at: 5,
        by: "harness",
        code: 1012,
        connection: "B#1",
        page: "B",
        reason: "witness transport blip",
        unsent: 1,
      },
    ],
  };
  const written = await writeWitnessRecord(sink("sequence-and-sever"), record, []);
  const read = JSON.parse(readFileSync(written.path, "utf8")) as WitnessRecord;
  expect(read.errors).toEqual([]);
  expect(read.sequence.map(({ edit, producer }) => [producer, edit.kind])).toEqual([
    ["keyboard-undo", "untyped"],
    ["keyboard-redo", "typed"],
  ]);
  expect(read.sequence[0]?.tree).toEqual(fixture("witness-K-nested").pm_json);
  expect(read.logs.severed).toEqual(record.logs.severed);
  expect(read.logs.severed.map(({ by }) => by)).toEqual(["harness"]);
  const undoDelete = witnessCases.find(({ id }) => id === "K-undo-delete-tab");
  if (undoDelete === undefined) throw new Error("no undone deliberate delete case");
  const before = emptyRecord(undoDelete, "a-first", "A first", fixture(undoDelete.seed).markdown);
  const edits = before.case.before.map(({ edit }) => edit.kind);
  expect(edits).toEqual(["item-removed", "item-restored"]);
  expect(before.case.after).toEqual([]);
});

// A rollback's findings (e2e/witness/rollback.ts), read from what a rollback row reads with only
// the previous release serving: each close of the room observer on b, whatever its code, a stored
// state vector that moved, each block of the stored tree that b's blocks do not read back, each
// list item whose own block ID b's path of its first block does not read back, and each line of
// b's log that reports a refusal, a deletion, a repair or a failed room of a document. The
// Markdown holds characters of more than one byte before most blocks, since b's ranges count
// bytes, and a character reference, which reads as the character it stands for.

const ROLLBACK_MARKDOWN = "&#32;Intro — naïve\n\n- [x] KEPT **AFIRST**\n\n| H1 |\n| --- |\n| A1 |";

function rollbackText(text: string, marks: readonly string[] = []): DocumentJSON {
  return { marks: marks.map((type) => ({ type })), text, type: "text" };
}

function rollbackBlock(
  type: string,
  blockId: string,
  content: readonly DocumentJSON[],
  attrs: Record<string, unknown> = {}
): DocumentJSON {
  return { attrs: { ...attrs, blockId }, content, type };
}

const ROLLBACK_TREE: DocumentJSON = {
  content: [
    rollbackBlock("paragraph", "p-intro", [rollbackText(" Intro — naïve")]),
    rollbackBlock("bullet_list", "l-list", [
      rollbackBlock(
        "list_item",
        "i-item",
        [
          rollbackBlock("paragraph", "p-item", [
            rollbackText("KEPT "),
            rollbackText("AFIRST", ["strong"]),
          ]),
        ],
        { checked: true }
      ),
    ]),
    rollbackBlock("table", "t-table", [
      rollbackBlock("table_header_row", "r-head", [
        rollbackBlock("table_header", "c-head", [
          rollbackBlock("paragraph", "p-head", [rollbackText("H1")]),
        ]),
      ]),
      rollbackBlock("table_row", "r-body", [
        rollbackBlock("table_cell", "c-body", [
          rollbackBlock("paragraph", "p-body", [rollbackText("A1")]),
        ]),
      ]),
    ]),
  ],
  type: "doc",
};

/** A block b lists, over the bytes of `ROLLBACK_MARKDOWN` that `markdown` takes there. */
function listedBlock(
  id: string,
  type: string,
  markdown: string,
  table?: ArtifactBlock["table"]
): ArtifactBlock {
  const at = ROLLBACK_MARKDOWN.indexOf(markdown);
  const from = Buffer.byteLength(ROLLBACK_MARKDOWN.slice(0, at));
  return {
    from,
    id,
    references: { asks: 0, comments: 0 },
    to: from + Buffer.byteLength(markdown),
    token: "",
    type,
    ...(table === undefined ? {} : { table }),
  };
}

function rollbackTable(bodyRow = "r-body", bodyText = "A1"): ArtifactBlock["table"] {
  return {
    rows: [
      {
        cells: [{ column: 0, header: "", id: "c-head", row: 0, text: "H1" }],
        id: "r-head",
        index: 0,
      },
      {
        cells: [{ column: 0, header: "H1", id: "c-body", row: 1, text: bodyText }],
        id: bodyRow,
        index: 1,
      },
    ],
  };
}

function rollbackBlocks(table = rollbackTable()): ArtifactBlock[] {
  return [
    listedBlock("p-intro", "paragraph", "&#32;Intro — naïve"),
    listedBlock("l-list", "bullet_list", "- [x] KEPT **AFIRST**"),
    listedBlock("p-item", "paragraph", "KEPT **AFIRST**"),
    listedBlock("t-table", "table", "| H1 |\n| --- |\n| A1 |", table),
  ];
}

/** b's path of the stored item's first block, with `above` the node directly over it, or none. */
function itemPath(above?: { readonly type: string; readonly id: string }): ItemPathRead {
  return {
    block: "p-item",
    item: "i-item",
    path: {
      id: "p-item",
      path: [
        { id: "l-list", index: 1, type: "bullet_list" },
        ...(above === undefined ? [] : [{ ...above, index: 0 }]),
        { id: "p-item", index: 0, type: "paragraph" },
      ],
      type: "paragraph",
    },
  };
}

/** What a rollback reads where it holds every observation, with the stored document `doc`. */
function rollbackEvidence(doc: Y.Doc): RollbackEvidence {
  const state = Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64");
  return {
    after: state,
    before: state,
    blocks: { blocks: rollbackBlocks() },
    closes: [],
    log: [],
    markdown: ROLLBACK_MARKDOWN,
    paths: [itemPath({ id: "i-item", type: "list_item" })],
    tree: ROLLBACK_TREE,
  };
}

function storedDoc(): Y.Doc {
  const doc = new Y.Doc();
  doc.getText("text").insert(0, "KEPT");
  return doc;
}

const LOGGED = "time=2026-12-17T10:00:00.000Z";

/** Lines a server writes in the ordinary run of things, some naming a repair, a schema or a
 *  deleted item, none of them a document's refusal, deletion or repair. */
const ORDINARY_LINES = [
  `${LOGGED} level=INFO msg="dispatch: repaired the asks of closed and reopened issues" issues=0`,
  `${LOGGED} level=INFO msg="dispatch: meaning vector owners repaired" count=0`,
  `${LOGGED} level=WARN msg="dispatch: re-check the document sockets' schema admission" error="context canceled"`,
  `${LOGGED} level=INFO msg="dispatch outbox: a fallback copy of a deleted comment is withdrawn, so nothing is sent" event_id=7`,
  `${LOGGED} level=ERROR msg="dispatch: settle document" room=0198 error="dispatch: refuse a write into a retired document"`,
];

test("rollback: an unchanged stored vector, no close, every block read back and only ordinary log lines make no finding", () => {
  const doc = storedDoc();
  try {
    expect(rollbackFindings({ ...rollbackEvidence(doc), log: ORDINARY_LINES })).toEqual([]);
    expect(reportedLines(ORDINARY_LINES)).toEqual([]);
  } finally {
    doc.destroy();
  }
});

test("rollback: every close of the room observer on b is a finding, whatever its code", () => {
  const doc = storedDoc();
  try {
    const code = Number(Object.keys(DOCUMENT_CLOSE_CODES)[0]);
    expect(DOCUMENT_CLOSE_CODES[1006]).toBeUndefined();
    const close = (closed?: number): WireClose => ({
      at: 1,
      by: "server",
      ...(closed === undefined ? {} : { code: closed }),
      connection: "probe-b",
      page: "probe-b",
      unsent: 0,
    });
    const closes = [close(code), close(1006), close()];
    expect(rollbackFindings({ ...rollbackEvidence(doc), closes })).toEqual([
      `probe-b: closed ${code} (${DOCUMENT_CLOSE_CODES[code]})`,
      "probe-b: closed 1006",
      "probe-b: closed with no code",
    ]);
  } finally {
    doc.destroy();
  }
});

test("rollback: a stored state vector that moved is a finding", () => {
  const doc = storedDoc();
  try {
    const evidence = rollbackEvidence(doc);
    doc.getText("text").insert(4, "!");
    const after = Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64");
    expect(rollbackFindings({ ...evidence, after })).toEqual([
      "the stored state vector changed across the rollback",
    ]);
  } finally {
    doc.destroy();
  }
});

test("rollback: a line of b's log that reports a schema or admission refusal, a deletion or a repair is a finding", () => {
  const schema = `${LOGGED} level=WARN msg="dispatch: refuse a document socket outside Proof schema; a replacement from markdown repairs it" room=0198 error="outside schema"`;
  const deletion = `${LOGGED} level=INFO msg="dispatch: refuse a document socket whose page read the document before a delete; the page reads it again" room=0198 carried_deletes=0 deletes=1`;
  const repair = `${LOGGED} level=INFO msg="dispatch: closed a document room whose stored history was replaced" room=0198`;
  const doc = storedDoc();
  try {
    const log = [...ORDINARY_LINES, schema, deletion, repair];
    expect(rollbackFindings({ ...rollbackEvidence(doc), log })).toEqual([
      `b's log reports a schema or admission refusal: ${schema}`,
      `b's log reports a deletion: ${deletion}`,
      `b's log reports a repair of the stored history: ${repair}`,
    ]);
    expect(reportedLines(log)).toEqual([schema, deletion, repair]);
  } finally {
    doc.destroy();
  }
});

test("rollback: a line of each message the previous release logs where it refuses, deletes, rebuilds or fails a document is a finding", () => {
  const line = (level: string, message: string, rest: string) =>
    `${LOGGED} level=${level} msg="${message}" room=0198 ${rest}`;
  const reported = [
    [
      "a schema or admission refusal",
      line("WARN", "dispatch: updated document outside Proof schema", 'error="outside"'),
    ],
    [
      "a schema or admission refusal",
      line(
        "WARN",
        "dispatch: updated document holds an element this build cannot read",
        'error="newer"'
      ),
    ],
    [
      "a schema or admission refusal",
      line(
        "WARN",
        "dispatch: close a document socket whose token step could not read the document's count of deletes under its lock; the page connects again",
        'error="lock wait"'
      ),
    ],
    [
      "a deletion",
      line(
        "INFO",
        "dispatch: close a document socket whose page read the document before a delete the room loaded after; the page reads it again",
        "carried_deletes=0 deletes=1"
      ),
    ],
    [
      "a deletion",
      line(
        "INFO",
        "dispatch: close a document socket that joined a room behind the document's deletes or one that dropped an update; the page reads the document again",
        "deletes=1 room_deletes=0"
      ),
    ],
    [
      "a deletion",
      line(
        "INFO",
        "dispatch: close a document socket whose room is not the document's at the count of deletes its token step read under the lock; the page reads the document again",
        "deletes=1 room_deletes=0"
      ),
    ],
    [
      "a repair of the stored history",
      line(
        "INFO",
        "dispatch: an upload past the decode cap rebuilt its document's history",
        "removed_updates=4 head=9"
      ),
    ],
    [
      "a failed document room",
      line("WARN", "dispatch: a document room failed", 'error="room behind head"'),
    ],
  ] as const;
  const doc = storedDoc();
  try {
    const log = reported.map(([, logged]) => logged);
    expect(rollbackFindings({ ...rollbackEvidence(doc), log })).toEqual(
      reported.map(([kind, logged]) => `b's log reports ${kind}: ${logged}`)
    );
    expect(reportedLines(log)).toEqual(log);
  } finally {
    doc.destroy();
  }
});

test("rollback: a list item whose first block has no block ID, or whose path through b holds another list item or none above its first block, is a finding", () => {
  const doc = storedDoc();
  try {
    const evidence = rollbackEvidence(doc);
    const findings = (paths: readonly ItemPathRead[]) => rollbackFindings({ ...evidence, paths });
    expect(findings([itemPath({ id: "i-other", type: "list_item" })])).toEqual([
      "list_item i-item reads as list_item i-other above its first block p-item on b",
    ]);
    expect(findings([itemPath()])).toEqual([
      "list_item i-item reads as bullet_list l-list above its first block p-item on b",
    ]);
    expect(findings([itemPath({ id: "", type: "list_item" })])).toEqual([
      "list_item i-item reads as list_item with no ID above its first block p-item on b",
    ]);
    const refused = "GET /api/v1/artifacts/x/blocks/p-item failed: 404";
    expect(findings([{ block: "p-item", item: "i-item", refused }])).toEqual([
      `list_item i-item: b refused its first block's path: ${refused}`,
    ]);
    expect(findings([])).toEqual([
      "list_item i-item: the path of its first block p-item was not read",
    ]);
    const paragraph = { content: [{ text: "KITEM", type: "text" }], type: "paragraph" };
    const unreadable: DocumentJSON = {
      content: [
        {
          attrs: { blockId: "l-list" },
          content: [{ attrs: { blockId: "i-item" }, content: [paragraph], type: "list_item" }],
          type: "bullet_list",
        },
      ],
      type: "doc",
    };
    expect(itemFindings(unreadable, [])).toEqual([
      "list_item i-item: its first block has no block ID to read b's path by",
    ]);
  } finally {
    doc.destroy();
  }
});

test("rollback: a block of the stored tree that b's blocks do not read back is a finding", () => {
  const doc = storedDoc();
  try {
    const evidence = rollbackEvidence(doc);
    const findings = (changed: Partial<RollbackEvidence>) =>
      rollbackFindings({ ...evidence, ...changed });
    const blocks = rollbackBlocks();
    expect(findings({ blocks: { blocks: blocks.filter(({ id }) => id !== "p-item") } })).toEqual([
      "paragraph p-item is not among b's blocks",
    ]);
    expect(findings({ markdown: ROLLBACK_MARKDOWN.replace("Intro", "Intra") })).toEqual([
      `paragraph p-intro reads "&#32;Intra — naïve" on b, not " Intro — naïve"`,
    ]);
    expect(findings({ markdown: ROLLBACK_MARKDOWN.replace("[x]", "[ ]") })).toEqual([
      "list_item i-item reads checked=false on b, not checked=true",
    ]);
    expect(findings({ blocks: { blocks: rollbackBlocks(rollbackTable("r-body", "A2")) } })).toEqual(
      [`table_cell c-body reads "A2" on b, not "A1"`]
    );
    expect(findings({ blocks: { blocks: rollbackBlocks(rollbackTable("r-other")) } })).toEqual([
      "table_row r-body is in no table of b's blocks",
    ]);
    expect(findings({ blocks: { refused: "GET /api/v1/artifacts/x/blocks failed: 500" } })).toEqual(
      ["b refused its blocks read: GET /api/v1/artifacts/x/blocks failed: 500"]
    );
  } finally {
    doc.destroy();
  }
});
