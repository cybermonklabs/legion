import { type ReactNode, useId } from "react";

import { dsGhostControlStart } from "../../components/design-controls";
import { textPrimaryOnSurface } from "../../theme/classes";
import { earlierRepliesLabel } from "./thread-layout";

/**
 * The control a thread's folded replies sit behind: **Show N earlier replies** while they are
 * folded, with "(M new)" where some of them are unread, **Show fewer replies** once they are not,
 * and the replies themselves beneath it.
 *
 * One control for every surface that folds - an ask's thread and the Inbox's own thread body -
 * so the two cannot drift; what folds at all is `threadLayout`'s (`thread-layout.ts`), and the
 * fold is drawn furthest from the newest message, under the root in Oldest first and at the
 * foot of the thread in Newest first. Each host lists its replies its own way, so it is handed
 * the id the button names and gives back the list wearing it. Nothing folded, no control.
 */
export function EarlierReplies({
  controlClassName = dsGhostControlStart,
  count,
  onToggle,
  open,
  replies,
  repliesBeforeControl = false,
  unread = 0,
}: {
  /** The control's box: the design language's ghost control that starts its line, as every
   *  surface draws it, unless the host draws its controls at another height, as Threads draws
   *  them by the pointer (dispatch://INFRA-6935, content U8). */
  controlClassName?: string;
  /** How many replies the fold holds. */
  count: number;
  onToggle: () => void;
  open: boolean;
  /** The folded replies, drawn only while the fold is open, in the element the host lists them
   *  in: it carries `id`, which the button points at. */
  replies: (id: string) => ReactNode;
  /** A tree shown whole keeps its parent/child order. Newest-first Threads puts that complete
   *  tree before its fold control. Other hosts keep their existing control-then-replies order. */
  repliesBeforeControl?: boolean;
  /** How many of the folded replies the reader has not read (`ThreadLayout.foldedUnread`). */
  unread?: number;
}): ReactNode {
  const foldId = useId();
  if (count === 0) {
    return null;
  }
  return (
    <>
      {open && repliesBeforeControl ? replies(foldId) : null}
      <button
        aria-controls={foldId}
        aria-expanded={open}
        // A quiet control of the design language, in the ink: the fold is no link (CR-6). It
        // starts its line, so its words stand at the card's content edge (fix 18).
        className={`${controlClassName} ${textPrimaryOnSurface}`}
        onClick={onToggle}
        type="button"
      >
        {open ? "Show fewer replies" : earlierRepliesLabel(count, unread)}
      </button>
      {open && !repliesBeforeControl ? replies(foldId) : null}
    </>
  );
}
