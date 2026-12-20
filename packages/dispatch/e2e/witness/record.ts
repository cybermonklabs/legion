/** The witness record: one JSON document for each run of a case in one topology and order, holding
 *  every field of the plan's "Witness record" table, written under the row's output directory and
 *  attached to the row before the row asserts anything.
 *
 *  A run starts from `emptyRecord`, which holds every field, and fills each as it observes it, so a
 *  run that stops early still writes every field, empty where it observed nothing, with what
 *  stopped it in `errors`. `missingFields` names each field, and each key a field must hold, that a
 *  record lacks, and `writeWitnessRecord` adds each to `errors` rather than write a record that
 *  reads as complete. An error is no measurement; a not-producible result is a schema reading,
 *  distinct from every judgement of content loss or preservation; and a drag's change of a table's
 *  shape is named in its producer's entry (`tableShape`), apart from the judgement too.
 *
 *  No credential reaches a record: what a run records is frames, trees, statuses and Markdown,
 *  never a request's headers, and `writeWitnessRecord` still removes every credential value the
 *  run names (the agent bearer, each context's cookies) from the text before it writes it, and
 *  records that it had to. */

import { mkdir, writeFile } from "node:fs/promises";
import { dirname } from "node:path";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import type { DispatchProcess } from "../harness-processes";
import type { SurfaceBlocks, WordPlace } from "./blocks";
import type { OrderId, StepEdit, WitnessCase, Writer } from "./cases";
import type { WireAdmission, WireClose, WireFrame, WireNavigation } from "./doc-wire";
import type { Judgement } from "./judge";
import type { BlocksRead, ItemPathRead, ServerLogRead } from "./rollback";
import type { RowExpectation } from "./row-expectation";
import type { ElementChange, StoredState } from "./shadow";
import { draggedTableShape, type TableShapeChange } from "./step-edits";
import type { GateEvent } from "./store-gate";
import type { Admission, Answer, PageAccess, PendingRow, TextRead, VersionRead } from "./surfaces";

/** One step of an order, as it happened: a release, a wait and what it observed, a lock. */
export interface OrderEvent {
  readonly at: number;
  readonly what: string;
  readonly detail?: unknown;
}

/** What a run read of one process's room at one moment: the live text's verdict, the room's
 *  counters, and a fresh reader's admission. */
export interface ProcessVerdict {
  readonly text: TextRead | null;
  readonly counters: Answer | null;
  readonly reader: Admission | null;
  readonly readerAccess: PageAccess | null;
}

/** The room's verdict at one moment, on each process, with each writer page's access. */
export interface VerdictRead {
  readonly at: number;
  readonly processes: Partial<Record<DispatchProcess, ProcessVerdict>>;
  readonly pages: Partial<Record<Writer, PageAccess>>;
}

/** A page read after the run: its tree, its admission and access, and its pending edits. */
export interface PageRead {
  readonly process: DispatchProcess;
  readonly admission: Admission | null;
  readonly access: PageAccess | null;
  readonly tree: DocumentJSON | null;
  readonly pendingBefore?: readonly PendingRow[];
  readonly pendingAfter?: readonly PendingRow[];
  readonly error?: string;
}

/** The build one process serves pages from: its web dist and the entry chunk that dist names. */
export interface ProcessBuild {
  readonly webDist: string;
  readonly entry: string | null;
}

/** What one process reports it serves: its `/healthz` commit and its dashboard build. */
export interface ServingBuild {
  readonly commit: string | null;
  readonly dashboardEntry: string | null;
}

/** One producer candidate a row tried for a writer's step before its run (`gestures.ts`), on a
 *  fresh document in a fresh context: the tree the writer held before and after the producer ran,
 *  and why that tree does not show the step's edit, null where it does. */
export interface ProducerTrial {
  readonly producer: string;
  readonly programmatic: boolean;
  /** The row that made this trial: the first row of its worker to qualify the step on its seed and
   *  process, from fresh seeds; the later rows on that worker that need the same take its
   *  qualification. */
  readonly madeIn: string;
  readonly at: number;
  readonly process: DispatchProcess;
  readonly issue: string;
  readonly before: DocumentJSON | null;
  readonly tree: DocumentJSON | null;
  readonly why: string | null;
}

/** The table repair's promotion of a first row, as the writer's own view showed it when its step
 *  left a table with no header row: the first row the step's transaction left, a body row, and
 *  the first row once the view had applied that transaction and its plugins' appended ones, the
 *  header row table repair (`tableRepairPlugin`) made of the body row, with both rows' text. */
export interface RepairPromotion {
  readonly transactionFirstRow: string;
  readonly viewFirstRow: string;
  readonly bodyRowText: string;
  readonly viewFirstRowText: string;
}

/** The producer selected for one writer's step, with each candidate tried where the step names
 *  more than one. A not-producible result attempts none of the selected steps. */
export interface ProducerRecord {
  readonly producer: string;
  readonly programmatic: boolean;
  readonly fallback: boolean;
  readonly does: string;
  readonly trials?: readonly ProducerTrial[];
  /** For a drag onto a cell, the change of the table's shape that the writer's own held tree
   *  shows against the tree it opened (`draggedTableShape`), null where the held tree is not that
   *  drag's. `writeWitnessRecord` reads it from `admitted`. It is no part of the judgement, which
   *  counts words, marks and box states, never cells. */
  readonly tableShape?: TableShapeChange | null;
  /** For a step that leaves a table with no header row, the repair's promotion its writer's view
   *  showed. */
  readonly promotion?: RepairPromotion;
  /** For an agent's insert of a paragraph, where each word it added stands in the final stored
   *  tree (`placeOf`, blocks.ts). */
  readonly landed?: readonly WordPlace[];
}

/** One writer's admission: its process, each connection's granted scope, and its own tree once
 *  admitted and once its step was made with its frames held. */
export interface AdmittedRecord {
  readonly process: DispatchProcess;
  readonly connections: readonly WireAdmission[];
  readonly opened: DocumentJSON | null;
  readonly held: DocumentJSON | null;
}

/** One frame a page sent after the release, with what it inserted and deleted. */
export interface AfterMergeFrame {
  readonly frame: WireFrame;
  readonly inserted: readonly ElementChange[];
  readonly deleted: readonly ElementChange[];
}

/** The live text and the newest stored version one process serves. */
export interface MarkdownRead {
  readonly live: TextRead | null;
  readonly newest: VersionRead | null;
}

/** A step the run makes before the held steps or after it has settled: which edit, which producer
 *  made it, and the writer's tree once it was checked (null for an API step, whose producer reads
 *  back the store). Each entry is made only once the producer's own-tree check holds, except the
 *  after step of a row that holds main's result, which records why its tree did not show it. */
export interface SequenceRecord {
  readonly at: number;
  readonly phase: "before" | "after";
  readonly writer: Writer;
  readonly edit: StepEdit;
  readonly producer: string;
  readonly does: string;
  readonly tree: DocumentJSON | null;
  /** Why the writer's tree did not show this after step; the run makes no later after step and
   *  judges without this one. */
  readonly notMade?: string;
}

export interface WitnessRecord {
  readonly witness: 1;
  readonly startedAt: number;
  endedAt: number | null;
  readonly case: {
    readonly id: string;
    readonly className: WitnessCase["className"];
    readonly line: WitnessCase["line"];
    readonly seed: string;
    readonly control: WitnessCase["control"] | null;
    readonly block: string | null;
    readonly expected: WitnessCase["expected"];
    /** The edit each writer's step names (`StepEdit`, `cases.ts`). */
    readonly edits: Partial<Record<Writer, StepEdit>>;
    readonly before: readonly { readonly writer: Writer; readonly edit: StepEdit }[];
    readonly after: readonly { readonly writer: Writer; readonly edit: StepEdit }[];
  };
  /** The classification used by the row; merge-base titles print this class too. */
  expectation?: RowExpectation;
  /** What a rollback read with a stopped and b, the previous release, serving alone, with no
   *  page or reader on b (`rollBack`, `run.ts`): the stored state before b started and after its
   *  reads, each close of the room observer on b, b's live Markdown, newest version and blocks,
   *  b's path of each stored list item's first block, its log over the rollback, what the reads
   *  violate (`rollbackFindings`) and their judgement. */
  rollback?: {
    readonly before: string;
    readonly after: string;
    readonly stored: StoredState;
    readonly closes: readonly WireClose[];
    readonly markdown: MarkdownRead;
    readonly blocks: BlocksRead;
    readonly paths: readonly ItemPathRead[];
    readonly log: ServerLogRead;
    readonly findings: readonly string[];
    readonly judgement: Judgement;
  };
  topology: {
    readonly name?: string;
    /** A rollback row's placement of its case before a stopped (`all-on-a`, `run-plan.ts`). */
    readonly placement?: string;
    readonly pages?: Partial<Record<"A" | "B", DispatchProcess>>;
    readonly processes: 1 | 2;
    readonly writers: Partial<Record<Writer, DispatchProcess>>;
    readonly builds: Partial<Record<DispatchProcess, ProcessBuild>>;
  };
  order: { readonly id: OrderId; readonly how: string; readonly events: OrderEvent[] };
  producer: Partial<Record<Writer, ProducerRecord>>;
  commits: {
    readonly source: string | null;
    readonly harness: string | null;
    readonly processes: Partial<Record<DispatchProcess, ServingBuild>>;
  };
  fixture: {
    readonly seed: string;
    readonly markdown: string;
    readonly words: readonly string[];
    readonly marks: WitnessCase["fixture"]["marks"];
    readonly boxes: WitnessCase["fixture"]["boxes"];
  };
  admitted: Partial<Record<Writer, AdmittedRecord>>;
  held: readonly WireFrame[];
  merged: { readonly tree: DocumentJSON | null; readonly updates: number };
  afterMerge: readonly AfterMergeFrame[];
  readonly sequence: SequenceRecord[];
  verdict: { settled: VerdictRead | null; rechecked: VerdictRead | null };
  refusals: { readonly closes: readonly WireClose[]; readonly reloads: readonly WireNavigation[] };
  stored: { seed: StoredState | null; final: StoredState | null };
  markdown: Partial<Record<DispatchProcess, MarkdownRead>>;
  /** Each writer page's own editor, read once the run settled and before its reload. */
  live: { pages: Partial<Record<Writer, PageRead>> };
  reloaded: {
    pages: Partial<Record<Writer, PageRead>>;
    readers: Partial<Record<DispatchProcess, PageRead>>;
  };
  /** Each raw room observer: its scope, its failure, its closes and every frame it received. */
  observers: Partial<Record<DispatchProcess, unknown>>;
  /** Every frame of every page's wire, each page's navigations, the store gate's events and the
   *  round-robin proxy's record of every socket, which proves each observer's process. */
  logs: {
    frames: readonly WireFrame[];
    navigations: readonly WireNavigation[];
    gate: readonly GateEvent[];
    readonly severed: readonly WireClose[];
    sockets: readonly unknown[];
  };
  judgement: Judgement | null;
  /** Each block of the fixture that each surface lacks (`missingBlocks`, blocks.ts): the merged
   *  tree before any cleanup and every surface the judgement read. It names what changed beside
   *  the verdict and is no part of it, which counts words, marks and box states, never blocks. */
  blocks: readonly SurfaceBlocks[];
  readonly errors: string[];
}

/** Each field of the plan's "Witness record" table, with the keys it must hold. */
export const recordFields: Readonly<Record<string, readonly string[]>> = {
  admitted: [],
  afterMerge: [],
  case: ["id", "className", "seed", "before", "after"],
  commits: ["source", "harness", "processes"],
  fixture: ["markdown", "words", "marks", "boxes"],
  held: [],
  judgement: ["verdict", "lost", "duplicated"],
  markdown: [],
  merged: ["tree"],
  order: ["id", "how", "events"],
  producer: [],
  refusals: ["closes", "reloads"],
  reloaded: ["pages", "readers"],
  sequence: [],
  stored: ["seed", "final"],
  topology: ["processes", "writers"],
  verdict: ["settled", "rechecked"],
};

/** The record a run of `witnessCase` in `order` starts from: every field, empty. */
export function emptyRecord(
  witnessCase: WitnessCase,
  order: OrderId,
  how: string,
  markdown: string
): WitnessRecord {
  const edits: Partial<Record<Writer, StepEdit>> = {};
  for (const step of witnessCase.steps) edits[step.writer] = step.edit;
  return {
    admitted: {},
    afterMerge: [],
    blocks: [],
    case: {
      block: witnessCase.block ?? null,
      className: witnessCase.className,
      control: witnessCase.control ?? null,
      edits,
      expected: witnessCase.expected,
      id: witnessCase.id,
      line: witnessCase.line,
      before: (witnessCase.before ?? []).map(({ edit, writer }) => ({ edit, writer })),
      after: (witnessCase.after ?? []).map(({ edit, writer }) => ({ edit, writer })),
      seed: witnessCase.seed,
    },
    commits: { harness: null, processes: {}, source: null },
    endedAt: null,
    errors: [],
    fixture: { ...witnessCase.fixture, markdown, seed: witnessCase.seed },
    held: [],
    judgement: null,
    live: { pages: {} },
    logs: { frames: [], gate: [], navigations: [], severed: [], sockets: [] },
    markdown: {},
    merged: { tree: null, updates: 0 },
    observers: {},
    order: { events: [], how, id: order },
    producer: {},
    refusals: { closes: [], reloads: [] },
    reloaded: { pages: {}, readers: {} },
    sequence: [],
    startedAt: Date.now(),
    stored: { final: null, seed: null },
    topology: { builds: {}, processes: 1, writers: {} },
    verdict: { rechecked: null, settled: null },
    witness: 1,
  };
}

/** `value`'s fields where it is an object, none otherwise. */
function fieldsOf(value: unknown): Record<string, unknown> {
  return typeof value === "object" && value !== null ? (value as Record<string, unknown>) : {};
}

/** Each field of the table `record` lacks, and each key a field holds that the field lacks, as
 *  `<field>` or `<field>.<key>`. A field whose value is `null` where it must hold keys lacks them
 *  all; `judgement` is `null` only where the run never judged, which `errors` says why. */
export function missingFields(record: unknown): string[] {
  const fields = fieldsOf(record);
  return Object.entries(recordFields).flatMap(([field, keys]) => {
    if (!Object.hasOwn(fields, field)) return [field];
    const value = fields[field];
    if (keys.length === 0) return [];
    if (field === "judgement" && value === null) return [];
    const held = fieldsOf(value);
    const required =
      field === "judgement" && held.verdict === "not producible"
        ? ["verdict", "reason", "source", "rule"]
        : keys;
    return required.filter((key) => !Object.hasOwn(held, key)).map((key) => `${field}.${key}`);
  });
}

/** What a row writes its record with: Playwright's `TestInfo` is one. */
export interface RecordSink {
  outputPath(...segments: string[]): string;
  attach(name: string, options: { path: string; contentType: string }): Promise<void>;
}

const REMOVED = "[a credential, removed]";

/** `text` with every occurrence of each of `credentials` removed, and how many it removed. A
 *  value shorter than four characters is no credential a run carries and is left alone. */
export function withoutCredentials(
  text: string,
  credentials: readonly string[]
): { readonly text: string; readonly removed: number } {
  let removed = 0;
  let out = text;
  for (const credential of credentials) {
    if (credential.length < 4) continue;
    const parts = out.split(credential);
    removed += parts.length - 1;
    out = parts.join(REMOVED);
  }
  return { removed, text: out };
}

/** The file name of `record`'s run: its case and order, each run of characters a path would read
 *  otherwise replaced. */
export function recordName(record: WitnessRecord): string {
  const topology = record.rollback === undefined ? (record.topology.name ?? "default") : "rollback";
  const suffix = topology === "default" ? "" : `-${topology}`;
  return `witness-${record.case.id}-${record.order.id}${suffix}.json`.replace(
    /[^A-Za-z0-9._-]+/gu,
    "_"
  );
}

/** Names, in the producer entry of each page writer whose step drags text onto a cell, the change
 *  of the table's shape its held tree shows against the tree it opened (`draggedTableShape`).
 *  Where that held tree is not the drag's and the run recorded no error, the miss becomes one. */
function nameTableShapes(record: WitnessRecord): void {
  for (const writer of ["A", "B"] as const) {
    const edit = record.case.edits[writer];
    const producer = record.producer[writer];
    const admitted = record.admitted[writer];
    if (edit?.kind !== "dragged-to-new-cell" || producer === undefined) continue;
    if (admitted === undefined || admitted.opened === null || admitted.held === null) continue;
    const made = draggedTableShape(edit, admitted.opened, admitted.held);
    record.producer[writer] = { ...producer, tableShape: "shape" in made ? made.shape : null };
    if ("why" in made && record.errors.length === 0) {
      record.errors.push(
        `${writer}'s held tree names no table-shape change of its drag: ${made.why}`
      );
    }
  }
}

/** Writes `record` under `sink`'s output directory and attaches it, before the row asserts:
 *  each field it misses and each credential value of `credentials` it held become errors of the
 *  record, which is written without them. A drag's change of a table's shape is named in its
 *  producer's entry first (`nameTableShapes`). Answers the path and the record as written, which
 *  is the one a row reads from then on: the record handed in may still hold what was removed. */
export async function writeWitnessRecord(
  sink: RecordSink,
  record: WitnessRecord,
  credentials: readonly string[]
): Promise<{ readonly path: string; readonly record: WitnessRecord }> {
  record.endedAt ??= Date.now();
  nameTableShapes(record);
  for (const missing of missingFields(record)) {
    record.errors.push(`the record holds no ${missing}`);
  }
  const first = withoutCredentials(JSON.stringify(record, null, 2), credentials);
  const written = JSON.parse(first.text) as WitnessRecord;
  if (first.removed > 0) {
    written.errors.push(`${first.removed} credential value(s) reached the record and were removed`);
  }
  const text = withoutCredentials(JSON.stringify(written, null, 2), credentials).text;
  const path = sink.outputPath(recordName(record));
  await mkdir(dirname(path), { recursive: true });
  await writeFile(path, `${text}\n`);
  await sink.attach("witness record", { contentType: "application/json", path });
  return { path, record: written };
}
