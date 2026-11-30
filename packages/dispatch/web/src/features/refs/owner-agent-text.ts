import { createContext, useContext } from "react";

import type { AgentText } from "./AgentName";

/**
 * The agent text one owner reads for every reader under it: on the new issue page, the owner of
 * the reads that are the same for every row of a view (`issue-page/row-reads.tsx`'s
 * `RowReadsOwner`), which reads the registry once for the view rather than once a reader.
 * Undefined where no owner stands above, which is every other surface, where each reader reads
 * the registry for itself (`useAgentText`), as it always has.
 */
export const OwnerAgentText = createContext<AgentText | undefined>(undefined);

/**
 * The agent text a reader names an agent by (`AgentText`): the owner's where one stands above
 * (`OwnerAgentText`), else `own`, the reader's own read (`useAgentText`).
 *
 * Whether an owner stands above is fixed for a mounted reader's life: an owner is mounted with its
 * view, above every reader of it, and a reader cannot move under one or out of it without mounting
 * again. So the reader makes its own read in every render or in none, as the rules of hooks ask,
 * and `own` is called only where no owner stands.
 */
export function useOwnerAgentText(own: () => AgentText): AgentText {
  const owned = useContext(OwnerAgentText);
  return owned ?? own();
}
