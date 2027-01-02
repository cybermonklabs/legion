import type { ReactNode } from "react";
import type { PriorityView } from "../../components/list/issue-priority";
import { PriorityBadge } from "../../components/list/priority";
import { laneLabel } from "../project/board-model";

export function PriorityValue({ priority }: { readonly priority: PriorityView }): ReactNode {
  return priority.level === null ? (
    laneLabel(null)
  ) : (
    <PriorityBadge linkedSource priority={priority} />
  );
}
