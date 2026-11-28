import { type RefObject, useLayoutEffect, useRef, useState } from "react";

/** Where the header draws its approval control: the one element the control is drawn into, and
 *  the two places on the header's lines that element stands in (`useApprovalPlace`). */
export interface ApprovalPlace {
  /** The element the header draws `HeaderApprovalControl` into, through a portal: one element
   *  for the header's whole life, so React never draws the control again. */
  readonly holder: HTMLElement;
  /** The properties line's place, after the count of what waits on the reader
   *  (`IssuePropertiesRow.tsx`): below 1024 px. */
  readonly propertiesLine: RefObject<HTMLDivElement | null>;
  /** Row one's place, after the overflow menu (`IssueIdentityRow.tsx`): from 1024 px up. */
  readonly rowOne: RefObject<HTMLDivElement | null>;
}

/**
 * The approval control is one element that changes place with the width and is never drawn again
 * (R23 of dispatch://INFRA-3940/spec, decision 612). The header draws `HeaderApprovalControl` -
 * the Not requested pill, the document's chip and the gate's steps - once, through a portal, into
 * `holder`, an element made once for the header's life, and this hook moves that element between
 * the two places the header's lines keep for it: row one's from 1024 px up (`onRowOne`, read from
 * `CONTENTS_PANE_QUERY`), the properties line's below. The portal's container never changes, so
 * React keeps the control mounted across the move, and what it holds goes with it: a Request
 * changes dialog the reader has open stays open, with the words typed in it, and a review in
 * flight stays the control's. Two controls, one drawn on each side of 1024 px, would close that
 * dialog and lose its words as the width crossed it.
 *
 * The element and both places are `display: contents`, so the control's parts are items of the
 * line that holds them, as they are when the line draws them itself.
 *
 * The move is an `append`, which takes the element out of the page and puts it back, and the
 * browser drops a focus inside it to the page's body. The hook gives that focus back, in the same
 * commit, to the element that held it - Approve, the chip, or the open dialog's reason box with its
 * caret - before the header's focus keeper reads the change (`useFocusKeeper`), so the reader is
 * where they were on the control's new line. The page does not scroll to it.
 */
export function useApprovalPlace(onRowOne: boolean): ApprovalPlace {
  const [holder] = useState(() => {
    const made = document.createElement("div");
    made.className = "contents";
    return made;
  });
  const rowOne = useRef<HTMLDivElement | null>(null);
  const propertiesLine = useRef<HTMLDivElement | null>(null);
  // A layout effect: the header's lines attach their places in the commit before this effect
  // runs, so the control stands on its line in the first frame drawn and in every frame after a
  // move.
  useLayoutEffect(() => {
    const place = (onRowOne ? rowOne : propertiesLine).current;
    if (place === null || holder.parentElement === place) return;
    const focused = holder.ownerDocument.activeElement;
    place.append(holder);
    if (
      focused instanceof HTMLElement &&
      holder.contains(focused) &&
      holder.ownerDocument.activeElement !== focused
    ) {
      focused.focus({ preventScroll: true });
    }
  }, [holder, onRowOne]);
  return { holder, propertiesLine, rowOne };
}
