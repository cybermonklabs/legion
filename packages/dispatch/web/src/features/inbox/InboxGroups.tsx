import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { ListGroupRow } from "../../components/list/ListFrame";
import { focusGoesTo } from "../../components/press-focus";
import type { InboxGroup } from "./grouping";
import { ROW_ATTRIBUTE } from "./inbox-row";
import { rowId } from "./list-row";

export const GROUP_PAGE = 50;

export function groupItems({
  folded,
  group,
  held,
  onShowMore,
  onToggleFold,
  rows,
}: {
  folded: boolean;
  group: InboxGroup;
  held: number;
  onShowMore: (key: string) => void;
  onToggleFold: (key: string) => void;
  rows: readonly ReactNode[];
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
  const next = group.rows[rows.length];
  return [
    heading,
    ...rows,
    held > 0 && !folded ? (
      <li key={`more-${group.key}`}>
        <Button
          data-inbox-show-more={group.key}
          onClick={() => onShowMore(group.key)}
          {...(next === undefined
            ? {}
            : focusGoesTo(`[${ROW_ATTRIBUTE}="${CSS.escape(rowId(next))}"]`))}
        >
          {`Show ${Math.min(held, GROUP_PAGE)} more${group.label === undefined ? "" : ` in ${group.label}`}`}
        </Button>
      </li>
    ) : null,
  ];
}
