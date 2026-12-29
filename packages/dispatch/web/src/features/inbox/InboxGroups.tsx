import type { ReactNode } from "react";

import { ListGroupRow } from "../../components/list/ListFrame";
import { borderDefault, linkHoverText, linkText } from "../../theme/shell-classes";
import type { InboxGroup } from "./grouping";
import type { InboxListRow } from "./list-row";

export const GROUP_PAGE = 50;

export function groupItems({
  folded,
  group,
  held,
  onShowMore,
  onToggleFold,
  renderRow,
  rows,
}: {
  folded: boolean;
  group: InboxGroup;
  held: number;
  onShowMore: (key: string) => void;
  onToggleFold: (key: string) => void;
  renderRow: (row: InboxListRow) => ReactNode;
  rows: readonly InboxListRow[];
}): ReactNode[] {
  const heading =
    group.label === undefined ? null : (
      <ListGroupRow
        expanded={!folded}
        form="list"
        key={`heading-${group.key}`}
        label={`${group.label} (${group.rows.length})`}
        onToggle={() => onToggleFold(group.key)}
      />
    );
  return [
    heading,
    ...rows.map((row) => renderRow(row)),
    held > 0 && !folded ? (
      <li key={`more-${group.key}`}>
        <button
          className={`min-h-11 rounded-lg border px-3 py-1.5 text-sm font-medium ${borderDefault} ${linkText} ${linkHoverText}`}
          data-inbox-show-more={group.key}
          onClick={() => onShowMore(group.key)}
          type="button"
        >
          Show {Math.min(held, GROUP_PAGE)} more
          {group.label === undefined ? "" : ` in ${group.label}`}
        </button>
      </li>
    ) : null,
  ];
}
