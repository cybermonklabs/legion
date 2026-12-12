import { createContext, type ReactNode, useContext } from "react";

import type { MyReplyRow } from "../../api/types";
import { heldPress } from "../../components/held-press";
import {
  textMutedHoverToSecondary,
  textMutedOnSurfaceMutedHoverToSecondary,
} from "../../theme/shell-classes";
import type { InboxShow } from "../refs/routes";
import { ThreadLine } from "./ThreadTitle";
import { dismissThreadRow, type InboxDismissRow } from "./useInboxDismiss";

/** What a thread row's Dismiss does, as the Inbox hands it to the three surfaces that draw one:
 *  the short row, the reading column's head and the card. */
export interface RowDismiss {
  /** Takes the row out of the view it is drawn in: out of the Inbox, or - in the Dismissed view -
   *  back into it. The row carries what the page drew in it, which the control reads off the row
   *  it is drawn on, so a press names what the reader was shown. */
  dismiss: (row: InboxDismissRow) => void;
  /** The row ids whose own press is still out. */
  pending: ReadonlySet<string>;
  /** Which view the row is drawn in, which is what its control is called. */
  show: InboxShow;
}

/**
 * The dismiss the Inbox hands to the rows it draws, as a context rather than a prop: a thread is
 * drawn by `ThreadRowCard` and by the reading column, which reaches its head through four bodies
 * of its own, and neither route carries a prop of the list's. Each Inbox provides its own - the
 * page's and the drawer's are separate - and with no provider a thread draws no Dismiss at all,
 * which is what a thread drawn outside the list does.
 */
export const RowDismissContext = createContext<RowDismiss | undefined>(undefined);

/** How a row's own control stands on a row that is not the selected one: unseen until the
 *  reader's hand is on the row - the pointer over it, or the focus in it - and always where the
 *  device has no hover or a coarse pointer, so a touch reaches it with one press and the
 *  keyboard with one Tab. Dismiss and Copy reference both stand so. */
export const ROW_HAND_REVEAL =
  "opacity-0 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 [@media(any-pointer:coarse)]:opacity-100";

/**
 * A thread row's **Dismiss**, which takes it out of the Inbox - or, in the Dismissed view, the
 * **Move to Inbox** that puts it back. An Ask or an Approval row draws none: a question leaves the
 * Inbox by being answered or snoozed.
 *
 * It is one control in one group, **Actions**, the host's: the short row's Actions group beside
 * Copy reference, the reading column's head, the drawer card's. It never moves on its own: at a
 * narrow width it moves only as its host's Actions group moves, whole.
 *
 * On the short row it shows while the pointer is on the row or something in it holds the focus,
 * always on the row the reading column is showing (`shown`), and always on a device a reader
 * taps - one with no hover, or with any coarse pointer - at every width: there no hover reveals
 * it, so a hidden Dismiss would be a control a reader taps without seeing it - in a row they
 * meant to open, below the split width, and beside the column, on a tablet held wide, in a row
 * they meant to select. The column's own head and the card draw it beside their other controls,
 * where there is room for it. It is held while its write is out (`heldPress`).
 *
 * It acts on the first click of a pointer's run of clicks alone (`detail` 1), and on Enter and
 * Space as ever (`detail` 0). Its press takes the row out of the list at once
 * (`useInboxDismiss`'s `onMutate`), so the row below moves up under the pointer, and the second
 * click of a double click would land on that row's Dismiss and dismiss it too: two writes for one
 * gesture, in every engine at 1440 and 390 px wide. The hold covers only the pressed row's own
 * control (`pending`), so it cannot stop that click. What this costs: a reader who clicks one
 * row's Dismiss and then, within the system's double-click time and at the same place, the
 * Dismiss of the row that moved up into it dismisses only the first. A click after the pointer
 * has moved starts a run of its own and acts.
 */
export function DismissControl({
  look,
  shown = false,
  thread,
}: {
  /** `design` draws the control at the design language's control height, 28 px and 36 px below
   *  768 px, its 44 px press square under a finger taking no room (`ds-control`): an Inbox
   *  row's, among that language's controls (the design's Part 3, 15.1), in the stronger muted
   *  shade, which holds 4.5:1 on the selected row's muted surface (`InboxRowShell`). Without it
   *  the box is `main`'s, 44 px and 32 px from `md`. */
  look?: "design";
  /** Whether the control is drawn whatever the reader's hand is doing: the head's and the card's
   *  always are, and so is the selected row's. */
  shown?: boolean;
  thread: MyReplyRow;
}): ReactNode {
  const dismiss = useContext(RowDismissContext);
  if (dismiss === undefined) return null;
  const named = dismissThreadRow(thread);
  const restoring = dismiss.show !== "inbox";
  const label = restoring ? "Move to Inbox" : "Dismiss";
  const live = dismiss.pending.has(named.id);
  const press = heldPress(live, () => dismiss.dismiss(named));
  // The label is an `aria-label`, which can hold no markup: it takes the row's one plain-text
  // line (`ThreadLine`) - the projection of the subject, from the same reader that draws the
  // row's own line and with the record that line names (`ThreadTitle`), or a deleted root's
  // deleted line - so what a reader hears and what they see are the same words: a reference
  // named, not its address.
  return (
    <ThreadLine thread={thread}>
      {(line) => (
        <button
          aria-disabled={press["aria-disabled"]}
          aria-label={`${label}: ${line ?? ""}`}
          // A control, not a link: its words are the muted grey and darken under the pointer.
          // Blue is for links, focus, the selected item and the unread dot alone (the design's
          // Part 5, 21.2 rule 7; the triage's item 35).
          className={`${look === "design" ? `ds-control inline-flex h-7 items-center max-md:h-9 ${textMutedOnSurfaceMutedHoverToSecondary}` : `min-h-11 md:min-h-8 ${textMutedHoverToSecondary}`} shrink-0 text-sm font-medium ${
            shown ? "" : ROW_HAND_REVEAL
          }`}
          data-inbox-dismiss={named.id}
          onClick={(event) => {
            if (event.detail <= 1) press.onClick();
          }}
          type="button"
        >
          {live ? (restoring ? "Moving…" : "Dismissing…") : label}
        </button>
      )}
    </ThreadLine>
  );
}
