import { createContext, type ReactNode, useContext, useId, useState } from "react";

import { inboxOpenIdentifier, inboxOpenPrefix } from "./inbox-open-end";

export const InboxOpenGenerationContext = createContext("0");

export function useInboxOpenGeneration(): string {
  return useContext(InboxOpenGenerationContext);
}

const InboxOpenPaintContext = createContext<string | undefined>(undefined);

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

export function useInboxOpenElementTiming(): string | undefined {
  const prefix = useContext(InboxOpenPaintContext);
  const partId = useId();
  const scoped = prefix === undefined ? undefined : inboxOpenIdentifier(prefix, partId);
  const [kept, setKept] = useState(scoped);
  if (scoped !== undefined && scoped !== kept) setKept(scoped);
  return scoped ?? kept;
}
