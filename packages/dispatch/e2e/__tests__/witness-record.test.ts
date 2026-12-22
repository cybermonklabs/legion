import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { ArtifactBlock } from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { type OrderId, witnessCases } from "../witness/cases";
import { DOCUMENT_CLOSE_CODES, type WireClose, type WireFrame } from "../witness/doc-wire";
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
import {
  type ItemPathRead,
  itemFindings,
  type RollbackEvidence,
  reportedLines,
  rollbackFindings,
} from "../witness/rollback";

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

const WHOLE_RECORDS = "gs://example-job-bucket/out/example/run-1/results.tgz";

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
        "dispatch: refuse a parked part of a page's document update that inserts what the Proof schema never admits",
        'client=7 clock=3 error="outside"'
      ),
    ],
    [
      "a schema or admission refusal",
      line(
        "WARN",
        "dispatch: block index skipped a document holding an element this build cannot read",
        'artifact=0198 error="newer"'
      ),
    ],
    [
      "a schema or admission refusal",
      line(
        "WARN",
        "dispatch: reference excerpt reconciliation cannot read the document; its mentions keep the document's name",
        'artifact=0198 error="outside"'
      ),
    ],
    [
      "a deletion",
      line(
        "INFO",
        "dispatch: document settlement ended on a room update the store will never hold: its document's delete or its issue's close refused it, or ygo logged it unobserved; the room closes and the document settles from the store",
        ""
      ),
    ],
    [
      "a deletion",
      line(
        "WARN",
        "dispatch: settlement stores the updates of a retired document and writes no version of it",
        "latest_version=4"
      ),
    ],
    [
      "a repair of the stored history",
      line(
        "INFO",
        "dispatch: decisions step rebuilt a document's history past the decode cap",
        "removed_updates=4"
      ),
    ],
    [
      "a failed document room",
      line("WARN", "dispatch: a document room's load failed", 'stage=load error="timeout"'),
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
