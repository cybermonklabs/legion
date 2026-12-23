import type { ReactNode } from "react";

import { priorityBadge } from "../../theme/classes";
import { badgeSelectBadge } from "../issue/badge-select";
import type { PriorityView } from "../issue/issue-priority";
import { PrioritySource } from "../issue/PrioritySource";
import { laneLabel } from "../project/board-model";

export function PriorityValue({ priority }: { readonly priority: PriorityView }): ReactNode {
  const { from, level } = priority;
  if (level === null) return laneLabel(null);
  const tone = priorityBadge[level];
  const badge = (
    <span className={`${badgeSelectBadge} ${tone.bg} ${tone.text}`}>{laneLabel(level)}</span>
  );
  if (from === null) return badge;
  return (
    <span className="inline-flex flex-wrap items-baseline">
      {badge}
      <PrioritySource className="ml-1 text-xs" from={from} />
    </span>
  );
}
