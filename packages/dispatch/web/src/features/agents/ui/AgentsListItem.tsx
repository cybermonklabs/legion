import type { ReactNode } from "react";

import { useWindowRow } from "../../../components/RowWindow";

export function AgentsListItem({ children }: { readonly children: ReactNode }): ReactNode {
  return (
    <li {...useWindowRow()} className="relative pb-3" tabIndex={undefined}>
      {children}
    </li>
  );
}
