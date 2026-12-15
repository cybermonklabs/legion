import { createContext } from "react";

/**
 * What a thread drawn by the reading column's document owner (`DocumentPane`) tells that owner,
 * which holds the column's one scroll: the thread scrolls nothing itself.
 */
export interface DocumentThreadPlacement {
  /** The thread's turns have drawn, or it has since come to stand alone or gone under its block.
   *  `firstUnread` is the turn the thread's own unread-selection and reading-order rule opens it
   *  at while it stands alone, or null where it opens where it stands. */
  readonly opened: (threadId: string, firstUnread: HTMLElement | null) => void;
  /** The thread's own read gave up with nothing to draw. */
  readonly failed: (threadId: string) => void;
  /** The thread's own read is out with nothing yet to draw, which the owner's build of its
   *  document waits for only up to the open's target (`THREAD_READ_GRACE_MS`). Answers the call
   *  that says the read is no longer out. */
  readonly reading: (threadId: string) => () => void;
}

export const DocumentThreadPlacementContext = createContext<DocumentThreadPlacement | undefined>(
  undefined
);
