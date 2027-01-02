import type { ReactNode } from "react";

import { useWindowRow } from "../../../components/RowWindow";

export function AgentsListItem({
  children,
  hidden,
}: {
  readonly children: ReactNode;
  readonly hidden: boolean;
}): ReactNode {
  return (
    <li {...useWindowRow()} className="relative pb-3" hidden={hidden} tabIndex={undefined}>
      {children}
    </li>
  );
}
