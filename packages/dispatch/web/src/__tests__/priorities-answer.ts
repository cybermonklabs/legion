import type { PrioritiesV2, PriorityRow } from "@legion/contracts/dispatch-api-v2";

export function prioritiesAnswer(
  items: readonly PriorityRow[] = [],
  faults: Pick<
    Partial<PrioritiesV2>,
    "empty" | "priority_work_parked" | "work_under_no_priority"
  > = {}
): PrioritiesV2 {
  return {
    items: [...items],
    limit: 200,
    offset: 0,
    priority_work_parked: { count: 0 },
    total: items.length,
    work_under_no_priority: { count: 0 },
    ...faults,
  };
}
