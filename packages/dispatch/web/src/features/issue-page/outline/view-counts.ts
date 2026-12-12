import type { FilterView, OutlineSource } from "./outline-source";

export interface ViewCount {
  readonly view: FilterView;
  readonly count: number | undefined;
  readonly available: boolean;
}

export const COUNTED_VIEWS: readonly FilterView[] = ["spec", "verification", "plan", "decisions"];

/** No count is computed from nodes, placements, comment pages, or another outline read. */
export function viewCounts(
  source: Pick<OutlineSource, "counts"> | undefined,
  supportedViews: readonly FilterView[]
): Readonly<Record<FilterView, ViewCount>> {
  const count = (view: FilterView): ViewCount => {
    const total = source?.counts?.[view] ?? undefined;
    return { view, count: total, available: supportedViews.includes(view) && total !== undefined };
  };
  return {
    spec: count("spec"),
    verification: count("verification"),
    plan: count("plan"),
    decisions: count("decisions"),
  };
}

/** A supported Plan with an unavailable total still has no control. Zero is an available total. */
export function visibleCountedViews(
  counts: Readonly<Record<FilterView, ViewCount>>
): readonly FilterView[] {
  return COUNTED_VIEWS.filter((view) => view !== "plan" || counts.plan.available);
}
