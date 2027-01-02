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

let filing: Filing | undefined;

const listeners = new Set<() => void>();

function told(next: Filing | undefined): void {
  filing = next;
  for (const listener of listeners) listener();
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

export function resetFiling(): void {
  told(undefined);
}
