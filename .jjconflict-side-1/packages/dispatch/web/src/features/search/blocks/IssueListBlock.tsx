import type { ReactNode } from "react";

import { occurrenceKeys } from "../../../lib/occurrence-keys";
import { badgeLow, textPrimaryOnSurface } from "../../../theme/classes";
import { borderDefault, textSecondaryOnSurface } from "../../../theme/shell-classes";
import { statusText } from "../../project/board-model";
import { type BlockOf, cellText } from "./block-cells";

export function IssueListBlock({ block }: { readonly block: BlockOf<"issue_list"> }): ReactNode {
  const keys = occurrenceKeys(block.rows, (row) => cellText(row.key));
  return (
    <ul className="text-xs" data-testid="going-block-issues">
      {block.rows.map((row, index) => (
        <li
          className={`flex items-baseline gap-2 border-b py-1 last:border-b-0 ${borderDefault}`}
          data-testid="going-block-issue"
          key={keys[index]}
        >
          <span className={`shrink-0 font-semibold ${textPrimaryOnSurface}`}>
            {cellText(row.key)}
          </span>
          <span className={`min-w-0 flex-1 truncate ${textSecondaryOnSurface}`}>
            {cellText(row.title)}
          </span>
          <span
            className={`inline-flex min-h-5 shrink-0 items-center rounded-full px-2 ${badgeLow.bg} ${badgeLow.text}`}
          >
            {statusText(cellText(row.status))}
          </span>
        </li>
      ))}
    </ul>
  );
}
