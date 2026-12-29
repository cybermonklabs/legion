import type { Ticks } from "./plan-review";
import type { RowEdits } from "./plan-rows";

export interface KeptReview {
  readonly edits: RowEdits;
  readonly plan: number;
  readonly ticks: Ticks;
  readonly version: string;
}

export interface KeptRun {
  readonly id: string;
  readonly login: string;
  readonly path: string;
  readonly review?: KeptReview;
  readonly typed: string;
}

let kept: KeptRun | undefined;

export function keptRun(path: string, login: string | undefined): KeptRun | undefined {
  return kept !== undefined && kept.path === path && kept.login === login ? kept : undefined;
}

export function keepRun(run: KeptRun): void {
  kept = run;
}

export function keptReview(id: string): KeptReview | undefined {
  return kept?.id === id ? kept.review : undefined;
}

export function keepReview(id: string, review: KeptReview): void {
  if (kept?.id === id) kept = { ...kept, review };
}

export function forgetRun(id: string): void {
  if (kept?.id === id) kept = undefined;
}

export function resetKeptRun(): void {
  kept = undefined;
}
