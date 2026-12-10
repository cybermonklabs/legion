import { type ReactNode, useId, useState } from "react";

import { linkHoverText, linkText } from "../../theme/shell-classes";
import {
  earlierRepliesLabel,
  type FoldInPlace,
  foldInPlace,
  type ThreadLayout,
} from "./thread-layout";

/**
 * The control a thread's folded replies sit behind: **Show N earlier replies** while they are
 * folded, **Show fewer replies** once they are not, and the replies themselves beneath it.
 *
 * One control for every surface that folds - an ask's thread and the Inbox's own thread body -
 * so the two cannot drift; what folds at all is `threadLayout`'s (`thread-layout.ts`), and the
 * fold is drawn furthest from the newest message, under the root in Oldest first and at the
 * foot of the thread in Newest first. Each host lists its replies its own way, so it is handed
 * the id the button names and gives back the list wearing it. Nothing folded, no control.
 */
export function EarlierReplies({
  count,
  onToggle,
  open,
  replies,
}: {
  /** How many replies the fold holds. */
  count: number;
  onToggle: () => void;
  open: boolean;
  /** The folded replies, drawn only while the fold is open, in the element the host lists them
   *  in: it carries `id`, which the button points at. */
  replies: (id: string) => ReactNode;
}): ReactNode {
  const foldId = useId();
  if (count === 0) {
    return null;
  }
  return (
    <>
      <button
        aria-controls={foldId}
        aria-expanded={open}
        className={`min-h-11 text-sm font-medium ${linkText} ${linkHoverText}`}
        onClick={onToggle}
        type="button"
      >
        {open ? "Show fewer replies" : earlierRepliesLabel(count)}
      </button>
      {open ? replies(foldId) : null}
    </>
  );
}

/** A thread's replies around its fold as a host draws them (`useFoldInPlace`). */
export interface FoldedInPlace<Reply> extends FoldInPlace<Reply> {
  /** For the reader's press that opens the fold: the folded replies standing hidden in the
   *  thread's list go, a press's doing, and the open fold draws them. */
  readonly release: () => void;
}

/**
 * The replies of a thread `layout` lays out, as its host draws them (`foldInPlace`): a reply
 * that folds while the thread's own list draws it - the thread's read mark lands, or a newer
 * reply comes - stays where it stands, mounted and hidden, so no node leaves the page under a
 * reader who may be typing in the thread's box (`components/kept.tsx`). The fold's own list draws
 * every folded reply while it is open, the ones standing hidden too, so an open fold reads as it
 * does unkept, in either order. The reader's press that opens the fold lets the hidden ones go
 * (`release`), so the thread holds each reply once until the next fold. `replies` are the
 * thread's, oldest first, as `threadLayout` was handed them.
 */
export function useFoldInPlace<Reply extends { readonly id: string }>(
  replies: readonly Reply[],
  layout: ThreadLayout<Reply>
): FoldedInPlace<Reply> {
  const [standsFrom, setStandsFrom] = useState<string | undefined>(
    () => replies[layout.folded.length]?.id
  );
  const fold = foldInPlace(replies, layout, standsFrom);
  if (fold.from !== standsFrom) setStandsFrom(fold.from);
  return {
    ...fold,
    release: () => setStandsFrom(replies[layout.folded.length]?.id),
  };
}
