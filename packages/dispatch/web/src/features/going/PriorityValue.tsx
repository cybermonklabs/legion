import type { ReactNode } from "react";

import { PriorityBadge } from "../../components/list/priority";
import type { PriorityView } from "../issue/issue-priority";
import { laneLabel } from "../project/board-model";

/**
 * A priority in the one form the issue page draws it (design v3, rule 6), wherever the
 * command bar shows one - a plan row's value now and its new value, a new issue's line, a table's
 * cell: the priority the issue works at (`issuePriority`), P0 to P3 as the page's tinted badge,
 * the badge the page's priority menu draws (`PriorityEditor`), and no priority in the page's
 * words, "No priority". An inherited priority names the issue it comes from after the badge, as
 * that menu does: "P0 · from ACME-1" (`PrioritySource`).
 */
export function PriorityValue({ priority }: { readonly priority: PriorityView }): ReactNode {
  return priority.level === null ? (
    laneLabel(null)
  ) : (
    <PriorityBadge linkedSource priority={priority} />
  );
}
