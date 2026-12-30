import { inReview, isTicked, type Ticks } from "../plan-card/plan-review";
import type { ChangePlan, PlanRow } from "../plan-card/run-api";

export type RowPlace =
  | { readonly kind: "item"; readonly item: string }
  | { readonly kind: "new"; readonly under: string }
  | { readonly kind: "project"; readonly project: string }
  | { readonly kind: "document"; readonly artifact: string };

const AT_ITEM: Readonly<Record<string, true>> = { claim: true, field: true, link: true };

function parentOf(row: PlanRow): string | undefined {
  const after = row.after;
  if (typeof after !== "object" || after === null || Array.isArray(after)) return undefined;
  const parent = (after as Readonly<Record<string, unknown>>).parent;
  return typeof parent === "string" && parent !== "" ? parent : undefined;
}

export function rowPlace(row: PlanRow): RowPlace | undefined {
  if (row.class === "create_plain") {
    const parent = parentOf(row);
    return parent === undefined
      ? { kind: "project", project: row.item }
      : { kind: "new", under: parent };
  }
  if (row.class === "document") {
    return row.item === "" ? undefined : { artifact: row.item, kind: "document" };
  }
  if (AT_ITEM[row.class] !== true) return undefined;
  const item = row.issue ?? row.item;
  return item === "" ? undefined : { item, kind: "item" };
}

const PLAN_DRAWS: Readonly<Record<string, true>> = { approved: true, waiting: true };

export function drawnRows(plan: ChangePlan, ticks: Ticks): readonly PlanRow[] {
  if (PLAN_DRAWS[plan.state] !== true) return [];
  return (plan.rows ?? []).filter((row) => inReview(row) && isTicked(ticks, row.row));
}
