import { mkdir, writeFile } from "node:fs/promises";
import { dirname } from "node:path";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import type { DispatchProcess } from "../harness-processes";
import type { SurfaceBlocks, WordPlace } from "./blocks";
import type { OrderId, StepEdit, WitnessCase, Writer } from "./cases";
import type { WireAdmission, WireClose, WireFrame, WireNavigation } from "./doc-wire";
import type { Judgement } from "./judge";
import type { ElementChange, StoredState } from "./shadow";
import { draggedTableShape, type TableShapeChange } from "./step-edits";
import type { GateEvent } from "./store-gate";
import type { Admission, Answer, PageAccess, PendingRow, TextRead, VersionRead } from "./surfaces";

export interface OrderEvent {
  readonly at: number;
  readonly what: string;
  readonly detail?: unknown;
}

export interface ProcessVerdict {
  readonly text: TextRead | null;
  readonly counters: Answer | null;
  readonly reader: Admission | null;
  readonly readerAccess: PageAccess | null;
}

export interface VerdictRead {
  readonly at: number;
  readonly processes: Partial<Record<DispatchProcess, ProcessVerdict>>;
  readonly pages: Partial<Record<Writer, PageAccess>>;
}

export interface PageRead {
  readonly process: DispatchProcess;
  readonly admission: Admission | null;
  readonly access: PageAccess | null;
  readonly tree: DocumentJSON | null;
  readonly pendingBefore?: readonly PendingRow[];
  readonly pendingAfter?: readonly PendingRow[];
  readonly error?: string;
}

export interface ProcessBuild {
  readonly webDist: string;
  readonly entry: string | null;
}

export interface ServingBuild {
  readonly commit: string | null;
  readonly dashboardEntry: string | null;
}

export interface ProducerTrial {
  readonly producer: string;
  readonly programmatic: boolean;
  readonly madeIn: string;
  readonly at: number;
  readonly process: DispatchProcess;
  readonly issue: string;
  readonly before: DocumentJSON | null;
  readonly tree: DocumentJSON | null;
  readonly why: string | null;
}

export interface RepairPromotion {
  readonly transactionFirstRow: string;
  readonly viewFirstRow: string;
  readonly bodyRowText: string;
  readonly viewFirstRowText: string;
}

export interface ProducerRecord {
  readonly producer: string;
  readonly programmatic: boolean;
  readonly fallback: boolean;
  readonly does: string;
  readonly trials?: readonly ProducerTrial[];
  readonly tableShape?: TableShapeChange | null;
  readonly promotion?: RepairPromotion;
  readonly landed?: readonly WordPlace[];
}

export interface AdmittedRecord {
  readonly process: DispatchProcess;
  readonly connections: readonly WireAdmission[];
  readonly opened: DocumentJSON | null;
  readonly held: DocumentJSON | null;
}

export interface AfterMergeFrame {
  readonly frame: WireFrame;
  readonly inserted: readonly ElementChange[];
  readonly deleted: readonly ElementChange[];
}

export interface MarkdownRead {
  readonly live: TextRead | null;
  readonly newest: VersionRead | null;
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
    readonly edits: Partial<Record<Writer, StepEdit>>;
  };
  topology: {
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
  verdict: { settled: VerdictRead | null; rechecked: VerdictRead | null };
  refusals: { readonly closes: readonly WireClose[]; readonly reloads: readonly WireNavigation[] };
  stored: { seed: StoredState | null; final: StoredState | null };
  markdown: Partial<Record<DispatchProcess, MarkdownRead>>;
  reloaded: {
    pages: Partial<Record<Writer, PageRead>>;
    readers: Partial<Record<DispatchProcess, PageRead>>;
  };
  observers: Partial<Record<DispatchProcess, unknown>>;
  logs: {
    frames: readonly WireFrame[];
    navigations: readonly WireNavigation[];
    gate: readonly GateEvent[];
    sockets: readonly unknown[];
  };
  judgement: Judgement | null;
  blocks: readonly SurfaceBlocks[];
  readonly errors: string[];
}

export const recordFields: Readonly<Record<string, readonly string[]>> = {
  admitted: [],
  afterMerge: [],
  case: ["id", "className", "seed"],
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
  stored: ["seed", "final"],
  topology: ["processes", "writers"],
  verdict: ["settled", "rechecked"],
};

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
      seed: witnessCase.seed,
    },
    commits: { harness: null, processes: {}, source: null },
    endedAt: null,
    errors: [],
    fixture: { ...witnessCase.fixture, markdown, seed: witnessCase.seed },
    held: [],
    judgement: null,
    logs: { frames: [], gate: [], navigations: [], sockets: [] },
    markdown: {},
    merged: { tree: null, updates: 0 },
    observers: {},
    order: { events: [], how, id: order },
    producer: {},
    refusals: { closes: [], reloads: [] },
    reloaded: { pages: {}, readers: {} },
    startedAt: Date.now(),
    stored: { final: null, seed: null },
    topology: { builds: {}, processes: 1, writers: {} },
    verdict: { rechecked: null, settled: null },
    witness: 1,
  };
}

function fieldsOf(value: unknown): Record<string, unknown> {
  return typeof value === "object" && value !== null ? (value as Record<string, unknown>) : {};
}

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

export interface RecordSink {
  outputPath(...segments: string[]): string;
  attach(name: string, options: { path: string; contentType: string }): Promise<void>;
}

const REMOVED = "[a credential, removed]";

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

export function recordName(record: WitnessRecord): string {
  return `witness-${record.case.id}-${record.order.id}.json`.replace(/[^A-Za-z0-9._-]+/gu, "_");
}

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
