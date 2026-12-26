import { TEST_HOOKS } from "../api/query-activity";

export type OpeningMode =
  | "observe"
  | "shell-before-first-tree-frame"
  | "shell-after-first-tree-frame"
  | "reader-move-before-opening"
  | "reader-move-pending-read";

export interface OpeningRecord {
  sequence: number;
  kind: string;
  phase: string;
  detail: Record<string, unknown>;
}

interface OpeningDiagnostic {
  note(kind: string, detail: Record<string, unknown>): void;
  checkpoint?(run: () => void, detail: Record<string, unknown>): boolean;
  cancelCheckpoint?(run: () => void): void;
  shell?(run: () => void, detail: Record<string, unknown>): boolean;
  afterFrame?(detail: Record<string, unknown>): void;
  arm?(mode: OpeningMode, phase: string, address: string): void;
  release?(): void;
  snapshot?(): OpeningRecord[];
  flush?(): Promise<void>;
  disarm?(): void;
}

declare global {
  interface Window {
    __dispatchOpeningDiagnostic?: OpeningDiagnostic;
    __dispatchOpeningRecord?: (line: OpeningRecord) => Promise<void>;
  }
}

const identities = new WeakMap<object, number>();
let nextIdentity = 0;

export function openingIdentity(value: object | undefined): number | undefined {
  if (!TEST_HOOKS || value === undefined) return undefined;
  let id = identities.get(value);
  if (id === undefined) {
    id = ++nextIdentity;
    identities.set(value, id);
  }
  return id;
}

export function noteOpening(kind: string, detail: Record<string, unknown> = {}): void {
  if (TEST_HOOKS) window.__dispatchOpeningDiagnostic?.note(kind, detail);
}

export function holdOpeningCheckpoint(run: () => void, detail: Record<string, unknown>): boolean {
  return TEST_HOOKS && window.__dispatchOpeningDiagnostic?.checkpoint?.(run, detail) === true;
}

export function cancelOpeningCheckpoint(run: () => void): void {
  if (TEST_HOOKS) window.__dispatchOpeningDiagnostic?.cancelCheckpoint?.(run);
}

export function holdOpeningShell(run: () => void, detail: Record<string, unknown>): boolean {
  return TEST_HOOKS && window.__dispatchOpeningDiagnostic?.shell?.(run, detail) === true;
}

export function runOpeningFrame(run: () => void, detail: Record<string, unknown>): void {
  noteOpening("tree-frame-enter", detail);
  try {
    run();
  } finally {
    noteOpening("tree-frame-end", detail);
    if (TEST_HOOKS) window.__dispatchOpeningDiagnostic?.afterFrame?.(detail);
  }
}
