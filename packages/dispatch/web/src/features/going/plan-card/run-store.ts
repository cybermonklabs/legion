import type { Ticks } from "./plan-review";
import type { RowEdits } from "./plan-rows";

export interface KeptReview {
  readonly edits: RowEdits;
  readonly plan: number;
  readonly ticks: Ticks;
  readonly version: string;
}

export interface KeptRun {
  readonly draft?: string;
  readonly id: string;
  readonly login: string;
  readonly review?: KeptReview;
  readonly typed: string;
}

const NONE: readonly KeptRun[] = [];

let kept: readonly KeptRun[] = NONE;

const listeners = new Set<() => void>();

function told(next: readonly KeptRun[]): void {
  kept = next;
  for (const listener of listeners) listener();
}

function changed(id: string, change: (run: KeptRun) => KeptRun): void {
  kept = kept.map((run) => (run.id === id ? change(run) : run));
}

export function subscribeKeptRuns(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function keptRuns(): readonly KeptRun[] {
  return kept;
}

export function keptRun(id: string | undefined): KeptRun | undefined {
  return kept.find((run) => run.id === id);
}

export function keepRun(run: KeptRun): void {
  told([run, ...kept.filter((one) => one.id !== run.id)]);
}

export function keptReview(id: string): KeptReview | undefined {
  return keptRun(id)?.review;
}

export function keepReview(id: string, review: KeptReview): void {
  changed(id, (run) => ({ ...run, review }));
}

export function keepDraft(id: string, draft: string): void {
  changed(id, (run) => ({ ...run, draft }));
}

export function forgetRun(id: string): void {
  if (kept.some((run) => run.id === id)) told(kept.filter((run) => run.id !== id));
}

export function resetKeptRun(): void {
  told(NONE);
}
