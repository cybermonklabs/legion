import { useSyncExternalStore } from "react";

import type { ValueEdits } from "../plan-card/call-values";
import type { RowEdits } from "../plan-card/plan-edits";
import type { Ticks } from "../plan-card/plan-review";
import type { ChangePlan } from "../plan-card/run-api";

export interface PagePlan {
  readonly edits: RowEdits;
  readonly plan: ChangePlan;
  readonly runId: string;
  readonly ticks: Ticks;
  readonly values: ValueEdits;
}

const listeners = new Set<() => void>();

function told(): void {
  for (const listener of listeners) listener();
}

let shown: PagePlan | undefined;

let drew: ReadonlyMap<string, readonly number[]> = new Map();

let counted: readonly number[] = [];

const NONE: readonly number[] = [];

function recount(): void {
  const rows = new Set<number>();
  for (const held of drew.values()) for (const row of held) rows.add(row);
  const next = [...rows].sort((a, b) => a - b);
  if (next.length === counted.length && next.every((row, at) => counted[at] === row)) return;
  counted = next;
  told();
}

export function setPagePlan(next: PagePlan | undefined): void {
  if (shown === next) return;
  if (
    shown !== undefined &&
    next !== undefined &&
    shown.runId === next.runId &&
    shown.plan === next.plan &&
    shown.ticks === next.ticks &&
    shown.edits === next.edits &&
    shown.values === next.values
  ) {
    return;
  }
  shown = next;
  told();
}

export function pagePlan(): PagePlan | undefined {
  return shown;
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function usePagePlan(): PagePlan | undefined {
  return useSyncExternalStore(subscribe, pagePlan);
}

export function drewRows(id: string, rows: readonly number[]): void {
  const held = drew.get(id) ?? NONE;
  if (rows.length === 0 && !drew.has(id)) return;
  if (held.length === rows.length && held.every((row, at) => rows[at] === row)) return;
  const next = new Map(drew);
  if (rows.length === 0) next.delete(id);
  else next.set(id, rows);
  drew = next;
  recount();
}

export function drawnOnPage(): readonly number[] {
  return counted;
}

export function useDrawnOnPage(): readonly number[] {
  return useSyncExternalStore(subscribe, drawnOnPage);
}

export function resetPagePlan(): void {
  shown = undefined;
  drew = new Map();
  counted = NONE;
  told();
}
