import type { ReactNode } from "react";

import { FixedTimestamp } from "../../../components/list/age";
import { occurrenceKeys } from "../../../lib/occurrence-keys";
import { badgeLow, textPrimaryOnSurface } from "../../../theme/classes";
import { borderDefault, textMutedOnSurface } from "../../../theme/shell-classes";
import { type BlockOf, cellText } from "./block-cells";

export function TimelineBlock({ block }: { readonly block: BlockOf<"timeline"> }): ReactNode {
  const keys = occurrenceKeys(block.rows, (row) =>
    JSON.stringify([cellText(row.at), cellText(row.lane), cellText(row.label)])
  );
  return (
    <ol className="text-xs" data-testid="going-block-timeline">
      {block.rows.map((row, index) => {
        const at = cellText(row.at);
        const when = new Date(at);
        return (
          <li
            className={`flex items-baseline gap-2 border-b py-1 last:border-b-0 ${borderDefault}`}
            data-testid="going-block-timeline-event"
            key={keys[index]}
          >
            <FixedTimestamp at={at} className={`shrink-0 tabular-nums ${textMutedOnSurface}`}>
              {Number.isNaN(when.getTime()) ? at : when.toLocaleString()}
            </FixedTimestamp>
            <span
              className={`inline-flex min-h-5 shrink-0 items-center rounded-full px-2 ${badgeLow.bg} ${badgeLow.text}`}
            >
              {cellText(row.lane)}
            </span>
            <span className={`min-w-0 flex-1 ${textPrimaryOnSurface}`}>{cellText(row.label)}</span>
          </li>
        );
      })}
    </ol>
  );
}
