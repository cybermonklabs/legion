import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { ListGroupRow } from "../../components/list/ListFrame";
import type { InboxGroup } from "./grouping";

export const GROUP_PAGE = 50;

export function groupItems({
  children,
  folded,
  group,
  held,
  onShowMore,
  onToggleFold,
}: {
  children: readonly ReactNode[];
  folded: boolean;
  group: InboxGroup;
  held: number;
  onShowMore: (key: string) => void;
  onToggleFold: (key: string) => void;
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
    ...children,
    held > 0 && !folded ? (
      <li key={`more-${group.key}`}>
        <Button data-inbox-show-more={group.key} onClick={() => onShowMore(group.key)}>
          {`Show ${Math.min(held, GROUP_PAGE)} more${group.label === undefined ? "" : ` in ${group.label}`}`}
        </Button>
      </li>
    ) : null,
  ];
}
