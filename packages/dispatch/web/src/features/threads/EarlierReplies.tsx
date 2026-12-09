import { type ReactNode, useId } from "react";

import { dsGhostControlStart } from "../../components/design-controls";
import { heldPress } from "../../components/held-press";
import { textPrimaryOnSurface } from "../../theme/classes";
import { earlierRepliesLabel } from "./thread-layout";

/** The replies of a thread its host has not read yet, older than every reply it holds, which a
 *  host that reads a thread a page at a time names (dispatch://INFRA-6935, S10): how many there
 *  are, the read of the next page of them, and whether that read is out. */
export interface EarlierPages {
  readonly count: number;
  readonly onRead: () => void;
  readonly reading: boolean;
}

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
 *
 * A host that reads its thread a page at a time hands `earlier`, the replies it has not read
 * (Threads' opened record and its ask card, dispatch://INFRA-6935 S10, by the architect's ruling
 * dispatch://INFRA-6935/comment/93ab8745-d00b-4586-94f0-44693e6985f2). Folded, the one control
 * then names every earlier reply, read or not; open, a second control stands at the oldest end
 * of the replies drawn, naming the replies not read yet, and each press of it reads one page more.
 * "Show fewer replies" folds them all again. Without `earlier` the control is as it always was.
 */
export function EarlierReplies({
  controlClassName = dsGhostControlStart,
  count,
  earlier,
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
  /** The earlier replies the host has not read yet; absent where it holds every reply. */
  earlier?: EarlierPages;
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
  const notRead = earlier?.count ?? 0;
  if (count + notRead === 0) {
    return null;
  }
  // The replies not read yet stand before the oldest reply drawn: over the replies in Oldest
  // first, under them in Newest first, where the tree is drawn before the fold control.
  const more =
    !open || earlier === undefined || earlier.count === 0 ? null : (
      <button
        aria-controls={foldId}
        className={`${controlClassName} ${textPrimaryOnSurface}`}
        type="button"
        {...heldPress(earlier.reading, earlier.onRead)}
      >
        {earlierRepliesLabel(earlier.count)}
      </button>
    );
  return (
    <>
      {open && repliesBeforeControl ? replies(foldId) : null}
      {repliesBeforeControl ? more : null}
      <button
        aria-controls={foldId}
        aria-expanded={open}
        // A quiet control of the design language, in the ink: the fold is no link (CR-6). It
        // starts its line, so its words stand at the card's content edge (fix 18).
        className={`${controlClassName} ${textPrimaryOnSurface}`}
        onClick={onToggle}
        type="button"
      >
        {open ? "Show fewer replies" : earlierRepliesLabel(count + notRead, unread)}
      </button>
      {repliesBeforeControl ? null : more}
      {open && !repliesBeforeControl ? replies(foldId) : null}
    </>
  );
}
