import { type FieldEdits, shownAfter, valuesOf } from "../plan-card/plan-edits";
import { inReview, isTicked, type Ticks } from "../plan-card/plan-review";
import { changesDocument } from "../plan-card/plan-rows";
import type { ChangePlan, PlanRow } from "../plan-card/run-api";

export type RowPlace =
  | { readonly kind: "item"; readonly item: string }
  | { readonly kind: "new"; readonly under: string }
  | { readonly kind: "project"; readonly project: string }
  | { readonly kind: "document"; readonly artifact: string };

const AT_ITEM: Readonly<Record<string, true>> = { claim: true, field: true };

const DOCUMENT_PATH = /^\/api\/v2\/artifacts\/([^/?]+)/u;

function parentOf(row: PlanRow, edit: FieldEdits | undefined): string | undefined {
  const parent = shownAfter(row, edit).parent;
  return typeof parent === "string" && parent !== "" ? parent : undefined;
}

function documentOf(row: PlanRow): string | undefined {
  const path = valuesOf(row.arguments).path;
  const segment = typeof path === "string" ? DOCUMENT_PATH.exec(path)?.[1] : undefined;
  return segment === undefined ? undefined : decodeURIComponent(segment);
}

export function rowPlace(row: PlanRow, edit?: FieldEdits): RowPlace | undefined {
  if (row.class === "create_plain") {
    const parent = parentOf(row, edit);
    return parent === undefined
      ? { kind: "project", project: row.item }
      : { kind: "new", under: parent };
  }
  if (row.class === "call") {
    const artifact = changesDocument(row) ? documentOf(row) : undefined;
    return artifact === undefined ? undefined : { artifact, kind: "document" };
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
