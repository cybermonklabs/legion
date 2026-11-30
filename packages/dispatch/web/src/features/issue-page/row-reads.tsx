import { createContext, type ReactNode, useContext, useMemo } from "react";

import { useAgentText } from "../refs/AgentName";
import { useAgentTitleSelector } from "../refs/agent-title-scope";
import { OwnerAgentText } from "../refs/owner-agent-text";
import { useProjectKeys } from "../refs/project-keys";

/**
 * The reads that are the same for every row of a view, read once for the view and handed to its
 * rows (one owner per view, the architect's ruling on the leave's split): the agent registry, as
 * the page names an author by it (`useAgentText`), and the projects list (`useProjectKeys`). Read
 * by each row, each was a subscription a row, repeated by every row of a view: about 1,750 of a
 * large issue's Conversation, which its mount made and its leave took down again.
 *
 * A row reads each from the owner above it (`RowReadsOwner`), the agent text through
 * `refs/owner-agent-text.ts`, which the plain-text projection's own name reads and a reference's
 * link read it through too (`reference-target.ts`'s `useReferenceLabel`), and makes the read of
 * its own it made before only where no owner stands above: a row drawn outside a view, as a case
 * draws one. Whether an owner stands above is fixed for a mounted row's life: the owner is
 * mounted with the view, above every row of it, and a row cannot move into or out of it without
 * mounting again. So a row makes its own read in every render or in none, as the rules of hooks
 * ask; each hook takes that read from its caller (`own`), and calls it only where it finds no
 * owner.
 *
 * A thread's read mark reads for itself (`outline-thread-read.tsx`), as the architect ruled: no
 * owner holds the reader's unread set.
 */

/** The projects list every row of a view reads a bare key by (`RowReadsOwner`), as one object:
 *  `keys` is undefined while the page holds no list (`useProjectKeys`). */
const RowProjectKeys = createContext<
  { readonly keys: ReadonlySet<string> | undefined } | undefined
>(undefined);

/**
 * The owner of a view's agent text and projects list: it reads each once, by the read one row
 * made (`useAgentText`, `useProjectKeys`), and hands each to every row under it. Each view mounts
 * it where it draws its rows: the outline's views in `TreeRows`, and the Spec, Plan, Verification
 * and Decisions views in their bodies. So it reads them where the rows did, under the page's words
 * (`NoTooltips`) and the page's title scope, and the page's header, Contents and Details, its
 * margin and the outline's crumb, which are no rows, read for themselves, as before. Each value
 * keeps its identity while its read says the same, so a row is drawn again only where its own
 * read would have drawn it again.
 *
 * It owns them only under the page's title scope (`AgentTitleScope`), which stands above every
 * view (`issue-tree-owner.tsx`), where a row reads the registry's titles alone, which a heartbeat
 * leaves as they were. Above that scope the agent text is the whole registry's, new at every
 * heartbeat; a provider whose value changes reaches every reader of its context below it, so an
 * owner there would draw every row's words again at each heartbeat. Outside the scope a row reads
 * for itself, as before.
 */
export function RowReadsOwner({ children }: { readonly children: ReactNode }): ReactNode {
  // Whether the scope stands above is fixed for the owner's life, as the view mounts it once.
  return useAgentTitleSelector() === undefined ? (
    children
  ) : (
    <ScopedRowReads>{children}</ScopedRowReads>
  );
}

/** `RowReadsOwner` under the page's title scope: the reads, and their providers. */
function ScopedRowReads({ children }: { readonly children: ReactNode }): ReactNode {
  const agentText = useAgentText();
  const keys = useProjectKeys();
  const projects = useMemo(() => ({ keys }), [keys]);
  return (
    <OwnerAgentText.Provider value={agentText}>
      <RowProjectKeys.Provider value={projects}>{children}</RowProjectKeys.Provider>
    </OwnerAgentText.Provider>
  );
}

/** The keys of the projects the page holds, or undefined while it holds no list, which a row
 *  reads a bare key by (`project-keys.ts`): the view's owner's, else `own`, the row's own read
 *  (`useProjectKeys`). */
export function useRowProjectKeys(
  own: () => ReadonlySet<string> | undefined
): ReadonlySet<string> | undefined {
  const owned = useContext(RowProjectKeys);
  return owned === undefined ? own() : owned.keys;
}
