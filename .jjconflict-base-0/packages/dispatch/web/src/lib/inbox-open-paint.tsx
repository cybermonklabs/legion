import { createContext, type ReactNode, useContext, useId, useState } from "react";

import { inboxOpenIdentifier, inboxOpenPrefix } from "./inbox-open-end";

/** The Inbox's selection generation (`PaneSelection.generation`), which every change of selection
 *  mints anew. A result drawn under no Inbox list, as a surface's own test draws it, stays in the
 *  first generation. */
export const InboxOpenGenerationContext = createContext("0");

export function useInboxOpenGeneration(): string {
  return useContext(InboxOpenGenerationContext);
}

const InboxOpenPaintContext = createContext<string | undefined>(undefined);

/** Scope only the selected result, using its underlying thread or ask ID rather than its row ID:
 *  its owners tag what they build with `inbox-open:<generation>:<thread>:<part>`. A scope with no
 *  thread leaves the enclosing one in place, so a surface can keep one scope element around each
 *  result whether or not it is selected, and a change of selection re-renders the result rather
 *  than mounting it again. */
export function InboxOpenPaintScope({
  children,
  threadId,
}: {
  children: ReactNode;
  threadId: string | undefined;
}): ReactNode {
  const enclosing = useContext(InboxOpenPaintContext);
  const generation = useContext(InboxOpenGenerationContext);
  const prefix = threadId === undefined ? enclosing : inboxOpenPrefix(generation, threadId);
  return <InboxOpenPaintContext.Provider value={prefix}>{children}</InboxOpenPaintContext.Provider>;
}

/**
 * The `elementtiming` value of the body or part that calls it: undefined until the part is first
 * drawn inside the selected result's scope, then fixed for that selection generation. It keeps
 * its value when the result leaves the selection, so leaving draws nothing again; it changes only
 * when the result is selected under a new generation, which is when its owner builds its text
 * holders again, tagged with the new value. So the tag never depends on whether an open is timed.
 */
export function useInboxOpenElementTiming(): string | undefined {
  const prefix = useContext(InboxOpenPaintContext);
  const partId = useId();
  const scoped = prefix === undefined ? undefined : inboxOpenIdentifier(prefix, partId);
  const [kept, setKept] = useState(scoped);
  if (scoped !== undefined && scoped !== kept) setKept(scoped);
  return scoped ?? kept;
}
