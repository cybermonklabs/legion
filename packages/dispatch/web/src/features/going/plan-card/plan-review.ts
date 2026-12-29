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

export function inReview(row: PlanRow): boolean {
  return row.state === "waiting" || row.state === "approved";
}

function reviewRows(rows: readonly PlanRow[]): readonly PlanRow[] {
  return rows.filter(inReview);
}

export function tickedCount(rows: readonly PlanRow[], ticks: Ticks): number {
  return reviewRows(rows).filter((row) => isTicked(ticks, row.row)).length;
}

export function approveWords(rows: readonly PlanRow[], ticks: Ticks): string {
  const ticked = tickedCount(rows, ticks);
  return `Approve ${ticked} ${ticked === 1 ? "change" : "changes"}`;
}

const EDITED: Readonly<Record<string, { readonly empty: string; readonly key: string }>> = {
  create_plain: { empty: "A new issue needs a title.", key: "title" },
  send: { empty: "A message needs words.", key: "body" },
  text: { empty: "A post needs words.", key: "body" },
};

function editedValues(
  row: PlanRow,
  edits: Readonly<Record<number, string>>
): Readonly<Record<string, string>> | undefined {
  const edited = EDITED[row.class];
  const edit = edits[row.row]?.trim();
  if (edited === undefined || edit === undefined) return undefined;
  const shown = (row.after as Readonly<Record<string, unknown>> | null)?.[edited.key];
  return edit === shown ? undefined : { [edited.key]: edit };
}

export function approveHeld(
  rows: readonly PlanRow[],
  ticks: Ticks,
  edits: Readonly<Record<number, string>>
): string | undefined {
  const ticked = reviewRows(rows).filter((row) => isTicked(ticks, row.row));
  if (ticked.length === 0) return "No change is ticked.";
  const emptied = ticked.find((row) => edits[row.row]?.trim() === "");
  return emptied === undefined ? undefined : EDITED[emptied.class]?.empty;
}

export function reviewOf(
  plan: ChangePlan,
  ticks: Ticks,
  edits: Readonly<Record<number, string>>
): PlanReview {
  return {
    decision: "approve",
    plan: plan.plan,
    rows: reviewRows(plan.rows ?? []).map((row) => {
      const tick = isTicked(ticks, row.row);
      const values = tick ? editedValues(row, edits) : undefined;
      return values === undefined ? { row: row.row, tick } : { row: row.row, tick, values };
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
  const held = (row: PlanRow) => stable({ before: row.before, claim: row.claim ?? null });
  const before = new Map((shown.rows ?? []).map((row) => [row.row, held(row)]));
  return new Set(
    (next.rows ?? [])
      .filter((row) => before.has(row.row) && before.get(row.row) !== held(row))
      .map((row) => row.row)
  );
}

function sameKeys(rows: readonly PlanRow[]): ReadonlyMap<number, string> {
  const seen = new Map<string, number>();
  return new Map(
    rows.map((row) => {
      const key = [row.tool, row.item, [...(row.fields ?? [])].sort().join(",")].join("\u0000");
      const count = seen.get(key) ?? 0;
      seen.set(key, count + 1);
      return [row.row, `${key}\u0000${count}`];
    })
  );
}

export interface Carried {
  readonly edits: Readonly<Record<number, string>>;
  readonly missed: readonly PlanRow[];
  readonly ticks: Ticks;
}

export function carryReview(
  shown: ChangePlan,
  ticks: Ticks,
  edits: Readonly<Record<number, string>>,
  next: ChangePlan
): Carried {
  const rows = next.rows ?? [];
  const before = sameKeys(shown.rows ?? []);
  const after = new Map([...sameKeys(rows)].map(([row, key]) => [key, row]));
  const byRow = new Map(rows.map((row) => [row.row, row]));
  const missed: PlanRow[] = [];
  let carriedTicks: Ticks = {};
  const carriedEdits: Record<number, string> = {};
  for (const row of shown.rows ?? []) {
    const unticked = ticks[row.row] === false;
    const edit = edits[row.row];
    if (!unticked && edit === undefined) continue;
    const to = after.get(before.get(row.row) ?? "");
    const target = to === undefined ? undefined : byRow.get(to);
    if (target === undefined || !inReview(target)) {
      missed.push(row);
      continue;
    }
    if (unticked) carriedTicks = setTick(rows, carriedTicks, target.row, false);
    if (edit !== undefined && target.class === row.class) carriedEdits[target.row] = edit;
  }
  return { edits: carriedEdits, missed, ticks: carriedTicks };
}
