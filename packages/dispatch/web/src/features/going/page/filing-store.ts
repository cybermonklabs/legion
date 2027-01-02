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
  readonly first: FilingBody;
  readonly key: string;
  readonly last: FilingBody;
  readonly lost: boolean;
}

let filing: Filing | undefined;

let out: FilingOut | undefined;

let sending = false;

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

export function resetFiling(): void {
  sending = false;
  out = undefined;
  told(undefined);
}
