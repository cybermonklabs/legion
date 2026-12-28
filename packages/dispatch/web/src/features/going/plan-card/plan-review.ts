import type { ChangePlan, PlanReview, PlanRow } from "./run-api";

export type Ticks = Readonly<Record<number, boolean>>;

export function isTicked(ticks: Ticks, row: number): boolean {
  return ticks[row] !== false;
}

function reach(start: number, next: (row: number) => readonly number[]): ReadonlySet<number> {
  const seen = new Set<number>([start]);
  const queue = [start];
  for (let at = queue.shift(); at !== undefined; at = queue.shift()) {
    for (const row of next(at)) {
      if (seen.has(row)) continue;
      seen.add(row);
      queue.push(row);
    }
  }
  return seen;
}

export function setTick(rows: readonly PlanRow[], ticks: Ticks, row: number, tick: boolean): Ticks {
  const reached = tick
    ? reach(row, (at) => rows.find((candidate) => candidate.row === at)?.needs ?? [])
    : reach(row, (at) =>
        rows.filter((candidate) => candidate.needs?.includes(at) === true).map((r) => r.row)
      );
  const next: Record<number, boolean> = { ...ticks };
  for (const at of reached) next[at] = tick;
  return next;
}

function waitingRows(rows: readonly PlanRow[]): readonly PlanRow[] {
  return rows.filter((row) => row.state === "waiting");
}

export function tickedCount(rows: readonly PlanRow[], ticks: Ticks): number {
  return waitingRows(rows).filter((row) => isTicked(ticks, row.row)).length;
}

export function approveWords(rows: readonly PlanRow[], ticks: Ticks): string {
  const ticked = tickedCount(rows, ticks);
  return ticked === waitingRows(rows).length ? "Approve" : `Approve ${ticked}`;
}

function editedTitle(row: PlanRow, edits: Readonly<Record<number, string>>): string | undefined {
  const edit = edits[row.row]?.trim();
  const title = (row.after as { readonly title?: unknown } | null)?.title;
  return row.class === "create_plain" && edit !== undefined && edit !== title ? edit : undefined;
}

export function approveHeld(
  rows: readonly PlanRow[],
  ticks: Ticks,
  edits: Readonly<Record<number, string>>
): string | undefined {
  const ticked = waitingRows(rows).filter((row) => isTicked(ticks, row.row));
  if (ticked.length === 0) return "No change is ticked.";
  const untitled = ticked.some(
    (row) =>
      row.class === "create_plain" && edits[row.row] !== undefined && edits[row.row]?.trim() === ""
  );
  return untitled ? "A new issue needs a title." : undefined;
}

export function reviewOf(
  plan: ChangePlan,
  ticks: Ticks,
  edits: Readonly<Record<number, string>>
): PlanReview {
  return {
    decision: "approve",
    plan: plan.plan,
    rows: waitingRows(plan.rows ?? []).map((row) => {
      const tick = isTicked(ticks, row.row);
      const title = tick ? editedTitle(row, edits) : undefined;
      return title === undefined
        ? { row: row.row, tick }
        : { row: row.row, tick, values: { title } };
    }),
    version: plan.version,
  };
}

function stable(value: unknown): string {
  return JSON.stringify(value, (_key, inner: unknown) =>
    typeof inner === "object" && inner !== null && !Array.isArray(inner)
      ? Object.fromEntries(
          Object.entries(inner).sort(([left], [right]) => left.localeCompare(right))
        )
      : inner
  );
}

export function changedRows(shown: ChangePlan, next: ChangePlan): ReadonlySet<number> {
  const before = new Map((shown.rows ?? []).map((row) => [row.row, stable(row.before)]));
  return new Set(
    (next.rows ?? [])
      .filter((row) => before.has(row.row) && before.get(row.row) !== stable(row.before))
      .map((row) => row.row)
  );
}
