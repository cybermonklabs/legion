import { changedValues, stable, type ValueEdits, valuesProblem } from "./call-values";
import type { ChangePlan, PlanReview, PlanRow } from "./run-api";

export type Ticks = Readonly<Record<number, boolean>>;

export const PLAN_TICK_ATTRIBUTE = "data-plan-tick";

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
  edits: Readonly<Record<number, string>>,
  values: ValueEdits = {}
): string | undefined {
  const ticked = reviewRows(rows).filter((row) => isTicked(ticks, row.row));
  if (ticked.length === 0) return "No change is ticked.";
  const emptied = ticked.find((row) => edits[row.row]?.trim() === "");
  const held = emptied === undefined ? undefined : EDITED[emptied.class]?.empty;
  return (
    held ??
    ticked
      .map((row) => valuesProblem(row, values[row.row]))
      .find((problem) => problem !== undefined)
  );
}

export function reviewOf(
  plan: ChangePlan,
  ticks: Ticks,
  edits: Readonly<Record<number, string>>,
  valueEdits: ValueEdits = {}
): PlanReview {
  return {
    decision: "approve",
    plan: plan.plan,
    rows: reviewRows(plan.rows ?? []).map((row) => {
      const tick = isTicked(ticks, row.row);
      const values = !tick
        ? undefined
        : row.class === "call"
          ? changedValues(row, valueEdits[row.row])
          : editedValues(row, edits);
      return values === undefined ? { row: row.row, tick } : { row: row.row, tick, values };
    }),
    version: plan.version,
  };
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

export function rowsAnew(shown: ChangePlan, next: ChangePlan): ReadonlySet<number> {
  const before = new Map((shown.rows ?? []).map((row) => [row.row, stable(row)]));
  return new Set(
    (next.rows ?? []).filter((row) => before.get(row.row) !== stable(row)).map((row) => row.row)
  );
}

const NEW_ISSUE_REFERENCE = /^\$(\d+)$/u;

function newTitles(rows: readonly PlanRow[]): ReadonlyMap<number, unknown> {
  return new Map(
    rows
      .filter((row) => row.class === "create_plain")
      .map((row) => [row.row, (row.after as Readonly<Record<string, unknown>> | null)?.title])
  );
}

function named(value: unknown, titles: ReadonlyMap<number, unknown>): unknown {
  if (typeof value === "string") {
    const at = NEW_ISSUE_REFERENCE.exec(value)?.[1];
    return at === undefined ? value : { newIssue: titles.get(Number(at)) ?? null };
  }
  if (Array.isArray(value)) return value.map((inner: unknown) => named(inner, titles));
  if (typeof value === "object" && value !== null) {
    return Object.fromEntries(
      Object.entries(value).map(([key, inner]) => [key, named(inner, titles)])
    );
  }
  return value;
}

function changeOf(row: PlanRow, titles: ReadonlyMap<number, unknown>, edit?: string): string {
  const edited = EDITED[row.class]?.key;
  const after =
    edit === undefined || edited === undefined
      ? row.after
      : { ...(row.after as Readonly<Record<string, unknown>> | null), [edited]: edit };
  const item = named(row.item, titles);
  if (row.class === "create_plain") {
    return stable([row.tool, row.class, item, (after as Readonly<Record<string, unknown>>).title]);
  }
  return stable([row.tool, row.class, [...(row.fields ?? [])].sort(), item, named(after, titles)]);
}

export interface Placed {
  readonly edits: Readonly<Record<number, string>>;
  readonly missed: readonly PlanRow[];
  readonly ticks: Ticks;
  readonly values: ValueEdits;
}

export function placeChoices(
  from: readonly PlanRow[],
  ticks: Ticks,
  edits: Readonly<Record<number, string>>,
  next: readonly PlanRow[],
  values: ValueEdits = {}
): Placed {
  const fromTitles = newTitles(from);
  const nextTitles = newTitles(next);
  const fromCount = new Map<string, number>();
  for (const row of from) {
    const change = changeOf(row, fromTitles);
    fromCount.set(change, (fromCount.get(change) ?? 0) + 1);
  }
  const open = next.filter(inReview).map((row) => ({ change: changeOf(row, nextTitles), row }));
  const chosen = from.filter(
    (row) =>
      ticks[row.row] === false || edits[row.row] !== undefined || values[row.row] !== undefined
  );
  const found = new Map<number, PlanRow>();
  const reached = new Map<number, number>();
  for (const row of chosen) {
    const own = changeOf(row, fromTitles);
    const edit = edits[row.row]?.trim();
    const changes = new Set([own]);
    if (edit !== undefined && edit !== "") changes.add(changeOf(row, fromTitles, edit));
    const changed = Object.entries(changedValues(row, values[row.row]) ?? {}).filter(([name]) =>
      (row.values ?? []).some((value) => value.in === "body" && value.name === name)
    );
    if (changed.length > 0) {
      const shown = row.after as Readonly<Record<string, unknown>> | null;
      changes.add(
        changeOf({ ...row, after: { ...shown, ...Object.fromEntries(changed) } }, fromTitles)
      );
    }
    const same = open.filter((candidate) => changes.has(candidate.change));
    const [only] = same;
    if (fromCount.get(own) !== 1 || same.length !== 1 || only === undefined) continue;
    found.set(row.row, only.row);
    reached.set(only.row.row, (reached.get(only.row.row) ?? 0) + 1);
  }
  const missed: PlanRow[] = [];
  let placedTicks: Ticks = {};
  const placedEdits: Record<number, string> = {};
  const placedValues: Record<number, Readonly<Record<string, unknown>>> = {};
  for (const row of chosen) {
    const target = found.get(row.row);
    if (target === undefined || reached.get(target.row) !== 1) {
      missed.push(row);
      continue;
    }
    if (ticks[row.row] === false) placedTicks = setTick(next, placedTicks, target.row, false);
    const edit = edits[row.row];
    if (edit !== undefined) placedEdits[target.row] = edit;
    const valueEdit = values[row.row];
    if (valueEdit !== undefined) placedValues[target.row] = valueEdit;
  }
  return { edits: placedEdits, missed, ticks: placedTicks, values: placedValues };
}

export type ChoicePlan = Pick<ChangePlan, "plan" | "rows" | "run" | "titles" | "version">;

export interface NotKept {
  readonly edit: string | undefined;
  readonly on: ChoicePlan;
  readonly row: PlanRow;
  readonly untick: boolean;
  readonly values: Readonly<Record<string, unknown>> | undefined;
}

export interface Choices {
  readonly edits: Readonly<Record<number, string>>;
  readonly notKept: readonly NotKept[];
  readonly on: ChoicePlan;
  readonly ticks: Ticks;
  readonly values: ValueEdits;
}

export function choicePlan({ plan, rows, run, titles, version }: ChangePlan): ChoicePlan {
  return { plan, rows, run, titles, version };
}

export function choicesFit(choices: Choices, plan: ChangePlan): boolean {
  return (
    choices.on.run === plan.run &&
    choices.on.plan === plan.plan &&
    choices.on.version === plan.version
  );
}

export function choicesOn(
  stored: Choices | undefined,
  plan: ChangePlan | undefined
): Choices | undefined {
  if (stored === undefined || plan === undefined || plan.state !== "waiting") return stored;
  if (choicesFit(stored, plan)) return stored;
  const placed = placeChoices(
    stored.on.rows ?? [],
    stored.ticks,
    stored.edits,
    plan.rows ?? [],
    stored.values
  );
  return {
    edits: placed.edits,
    notKept: placed.missed.map((row) => ({
      edit: stored.edits[row.row],
      on: stored.on,
      row,
      untick: stored.ticks[row.row] === false,
      values: stored.values[row.row],
    })),
    on: choicePlan(plan),
    ticks: placed.ticks,
    values: placed.values,
  };
}
