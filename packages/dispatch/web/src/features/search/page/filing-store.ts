import { pageStorage, readEntry, removeEntry, shape } from "../../writes/tab-storage";
import { resumesOnItsOwn } from "../../writes/write-storage";
import type { RunContext, RunPlace } from "../plan-card/run-api";
import type { ApprovalMode } from "../RunControls";

export interface FilingAgain {
  readonly key: string;
  readonly lost: boolean;
}

export interface Filing {
  readonly again?: FilingAgain;
  readonly context: RunContext;
  readonly login: string | undefined;
  readonly mode: ApprovalMode | undefined;
  readonly place: RunPlace;
  readonly project: string;
  readonly run: string;
  readonly words: string;
}

export type FilingBody = Omit<Filing, "again" | "run">;

export interface FilingOut {
  readonly at: number;
  readonly first: FilingBody;
  readonly key: string;
  readonly last: FilingBody;
  readonly lost: boolean;
}

const STORED_OUT = "dispatch.filing-out";

const contextShape = shape.record({
  block: shape.string,
  blocks: shape.array(shape.string),
  issue: shape.string,
  issues: shape.array(shape.string),
  path: shape.string,
  project: shape.string,
  selection: shape.string,
  session: shape.string,
});

const bodyShape = shape.record({
  context: contextShape,
  login: shape.optional(shape.string),
  mode: shape.optional(shape.oneOf("ask", "auto_review")),
  place: shape.record({
    context: contextShape,
    scope: shape.optional(shape.record({ lead: shape.string, name: shape.string })),
  }),
  project: shape.string,
  words: shape.string,
});

const outShape = shape.record({
  at: shape.number,
  first: bodyShape,
  key: shape.string,
  last: bodyShape,
  lost: shape.boolean,
});

let filing: Filing | undefined;

let out: FilingOut | undefined;

let sending = false;

let resumed = false;

const listeners = new Set<() => void>();

function heard(): void {
  for (const listener of listeners) listener();
}

function told(next: Filing | undefined): void {
  filing = next;
  heard();
}

function toldOut(next: FilingOut | undefined): void {
  out = next;
  const storage = pageStorage();
  if (next === undefined) removeEntry(storage, STORED_OUT);
  else {
    try {
      storage?.setItem(STORED_OUT, JSON.stringify(next));
    } catch {}
  }
  heard();
}

export function subscribeFiling(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function keptFiling(): Filing | undefined {
  return filing;
}

export function keepFiling(next: Filing): void {
  told(next);
}

export function forgetFiling(run: string): void {
  if (filing?.run === run) told(undefined);
}

export function keepFilingAgain(run: string, again: FilingAgain | undefined): void {
  if (filing?.run === run) told({ ...filing, again });
}

export function filingOut(): FilingOut | undefined {
  return out;
}

export function keepFilingOut(next: FilingOut | undefined): void {
  toldOut(next);
}

export function filingSending(): boolean {
  return sending;
}

export function keepFilingSending(next: boolean): void {
  sending = next;
  heard();
}

export function resumeFilingOut(login: string): FilingOut | undefined {
  if (resumed) return undefined;
  resumed = true;
  const storage = pageStorage();
  const kept = storage === undefined ? undefined : readEntry(storage, STORED_OUT);
  if (!outShape(kept)) return undefined;
  if (kept.first.login !== login) {
    removeEntry(storage, STORED_OUT);
    return undefined;
  }
  toldOut({ ...kept, lost: true });
  return resumesOnItsOwn(kept.at) ? kept : undefined;
}

export function resetFiling(): void {
  sending = false;
  resumed = false;
  out = undefined;
  removeEntry(pageStorage(), STORED_OUT);
  told(undefined);
}
