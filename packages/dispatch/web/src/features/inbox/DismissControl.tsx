import { createContext, type ReactNode, useContext } from "react";

import type { MyReplyRow } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { LabelPill } from "../../components/Pill";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import type { InboxShow } from "../refs/routes";
import { ThreadLine } from "./ThreadTitle";
import {
  DISMISS_DOING,
  type DismissMove,
  type DismissPress,
  dismissThreadRow,
  type InboxDismissRow,
} from "./useInboxDismiss";

/** What a thread row's Dismiss and Mute do, as the Inbox hands them to the three surfaces that
 *  draw one: the short row, the reading column's head and the card. */
export interface RowDismiss {
  /** Takes the row out of the view it is drawn in: out of the Inbox - for good, until it is moved
   *  back, with `mute` - or, in the Dismissed view, back into it. The row carries what the page
   *  drew in it, which the control reads off the row it is drawn on, so a press names what the
   *  reader was shown. */
  dismiss: (row: InboxDismissRow, press?: DismissPress) => void;
  /** The row ids whose own press is still out, with which way each moves its row. */
  pending: ReadonlyMap<string, DismissMove>;
  /** Which view the row is drawn in, which is what its controls are. */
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

/** What each way of a press is called on its control. */
const MOVE_LABELS: Record<DismissMove, string> = {
  dismiss: "Dismiss",
  mute: "Mute",
  restore: "Move to Inbox",
};

/**
 * A thread row's **Mute** and **Dismiss**, which take it out of the Inbox - or, in the Dismissed
 * view, the **Move to Inbox** that puts it back, after a **Mute** on a row its reader dismissed,
 * which keeps the row there and draws it Muted, or the **Muted** label on a row its reader muted.
 * A Dismiss lasts until somebody else writes in the thread; a Mute lasts until the reader moves
 * the thread back. An Ask or an Approval row draws none: a question leaves the Inbox by being
 * answered or snoozed.
 *
 * They are one group, **Actions**, the host's: the short row's Actions group beside Copy
 * reference, the reading column's head, the drawer card's. Dismiss is the last of them, the
 * place a reader's hand already knows. They never move on their own: at a narrow width they move
 * only as their host's Actions group moves, whole.
 *
 * On the short row the controls show while the pointer is on the row or something in it holds
 * the focus, always on the row the reading column is showing (`shown`), and always on a device a
 * reader taps - one with no hover, or with any coarse pointer - at every width: there no hover
 * reveals them, so a hidden control would be one a reader taps without seeing it - below 1280 px
 * in a row they meant to open, and beside the column, on a tablet held wide, in a row they meant
 * to select. The column's own head and the card draw them beside their other controls, where
 * there is room for them. The **Muted** label is no control, and shows whatever the hand does.
 * Each control is held while either press of its row is out (`heldPress`).
 *
 * Each acts on the first click of a pointer's run of clicks alone (`detail` 1), and on Enter and
 * Space as ever (`detail` 0). Its press takes the row out of the list at once
 * (`useInboxDismiss`'s `onMutate`), so the row below moves up under the pointer, and the second
 * click of a double click would land on the same control of that row and press it too: two
 * writes for one gesture, in every engine at 1440 and 390 px wide. The hold covers only the
 * pressed row's own controls (`pending`), so it cannot stop that click. What this costs: a reader
 * who clicks one row's control and then, within the system's double-click time and at the same
 * place, the control of the row that moved up into it presses only the first. A click after the
 * pointer has moved starts a run of its own and acts.
 */
export function DismissControl({
  shown = false,
  thread,
}: {
  /** Whether the controls are drawn whatever the reader's hand is doing: the head's and the
   *  card's always are, and so are the selected row's. */
  shown?: boolean;
  thread: MyReplyRow;
}): ReactNode {
  const dismiss = useContext(RowDismissContext);
  if (dismiss === undefined) return null;
  const named = dismissThreadRow(thread);
  const live = dismiss.pending.get(named.id);
  const reveal = shown
    ? ""
    : "opacity-0 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 [@media(any-pointer:coarse)]:opacity-100";
  // The label is an `aria-label`, which can hold no markup: it takes the row's one plain-text
  // line (`ThreadLine`) - the projection of the subject, from the same reader that draws the
  // row's own line and with the record that line names (`ThreadTitle`), or a deleted root's
  // deleted line - so what a reader hears and what they see are the same words: a reference
  // named, not its address.
  const control = (move: DismissMove, line: string | undefined) => {
    const press = heldPress(live !== undefined, () =>
      dismiss.dismiss(named, { mute: move === "mute" })
    );
    const label = MOVE_LABELS[move];
    return (
      <button
        aria-disabled={press["aria-disabled"]}
        aria-label={`${label}: ${line ?? ""}`}
        className={`min-h-11 shrink-0 text-sm font-medium md:min-h-8 ${linkText} ${linkHoverText} ${reveal}`}
        {...(move === "mute"
          ? { "data-inbox-mute": named.id }
          : { "data-inbox-dismiss": named.id })}
        onClick={(event) => {
          if (event.detail <= 1) press.onClick();
        }}
        type="button"
      >
        {live === move ? `${DISMISS_DOING[move]}…` : label}
      </button>
    );
  };
  return (
    <ThreadLine thread={thread}>
      {(line) =>
        dismiss.show === "dismissed" ? (
          <>
            {thread.muted ? <LabelPill>Muted</LabelPill> : control("mute", line)}
            {control("restore", line)}
          </>
        ) : (
          <>
            {control("mute", line)}
            {control("dismiss", line)}
          </>
        )
      }
    </ThreadLine>
  );
}
