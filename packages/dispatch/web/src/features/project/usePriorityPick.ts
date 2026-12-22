import { useRef } from "react";

import { causedByReader, pressOfWrite, type WritePress } from "../../components/focus-place";
import { pressStillReaders } from "../writes/write-store";

/** An issue's Priority trigger that left the page with the focus, and that issue's key. */
interface LostTrigger {
  readonly element: Element;
  readonly key: string;
}

/**
 * The rule by which the List and the Board follow a pick in an issue's Priority list that takes
 * the issue's trigger off the page with the focus - the List's row sorted out of its window, the
 * Board's card moved to another lane - to the copy of the trigger drawn where the issue stands
 * now. Answers whether the focus follows the loss of `lost`: a loss the reader's live press caused
 * (`causedByReader`), or a later draw of the pick it last followed while that pick's press is
 * still the reader's (`pressStillReaders`). That later draw - the read after a pick that may have
 * been made, or its put-back - takes the copy the focus followed the pick to away again, and the
 * copy is no place of the press's. It keeps the press of each new pick it follows, with its
 * issue's key.
 */
export function usePriorityPick(): (lost: LostTrigger) => boolean {
  const followed = useRef<{ key: string; press: WritePress } | null>(null);
  return (lost) => {
    const pick = followed.current;
    const samePick = pick?.key === lost.key && pressStillReaders(pick.press);
    if (!causedByReader(lost.element) && !samePick) return false;
    if (!samePick) followed.current = { key: lost.key, press: pressOfWrite() };
    return true;
  };
}
