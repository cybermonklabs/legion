import type { ReactNode } from "react";

import { FixedTimestamp } from "../../../components/list/age";
import { badgeLow, textPrimaryOnSurface } from "../../../theme/classes";
import { borderDefault, textMutedOnSurface } from "../../../theme/shell-classes";
import { type BlockOf, cellText } from "./block-cells";

/** A timeline: each dated event of the read in its lane, oldest first, as the read ordered them. */
export function TimelineBlock({ block }: { readonly block: BlockOf<"timeline"> }): ReactNode {
  return (
    <ol className="text-xs" data-testid="going-block-timeline">
      {block.rows.map((row, index) => {
        const at = cellText(row.at);
        const when = new Date(at);
        return (
          <li
            className={`flex items-baseline gap-2 border-b py-1 last:border-b-0 ${borderDefault}`}
            data-testid="going-block-timeline-event"
            key={index}
          >
            <FixedTimestamp at={at} className={`shrink-0 tabular-nums ${textMutedOnSurface}`}>
              {Number.isNaN(when.getTime()) ? at : when.toLocaleString()}
            </FixedTimestamp>
            <span className={`shrink-0 rounded-full px-2 py-0.5 ${badgeLow.bg} ${badgeLow.text}`}>
              {cellText(row.lane)}
            </span>
            <span className={`min-w-0 flex-1 ${textPrimaryOnSurface}`}>{cellText(row.label)}</span>
          </li>
        );
      })}
    </ol>
  );
}
