import { type RefObject, useRef } from "react";
import type { InboxListPane } from "./inbox-list-pane";
import type { AskSnoozeWrites } from "./useAskSnooze";
import { useInboxReads } from "./useInboxAsks";
import type { InboxSelection } from "./useInboxSelection";

/** What the Inbox keeps of a row a Snooze of the reader's is taking (`snoozedHere`): how many
 *  reads of the Inbox Dispatch had answered in the list it drew while the write was out
 *  (`useInboxReads`), the write that named the row, the row's own or the bar's, whose refusal
 *  alone ends the name, and whether that write brings the row back (an Un-snooze, a row's own
 *  write with no moment), which takes no row. */
interface SnoozeName {
  readonly back: boolean;
  readonly from: "bar" | "row";
  readonly reads: number;
}

export function useLeavingNames({
  bulkSnoozing,
  dismissedHere,
  forgetDismissed,
  ownRead,
  snoozeRefused,
  snoozeWrites,
}: Pick<InboxSelection, "dismissedHere" | "forgetDismissed" | "snoozeRefused"> & {
  readonly bulkSnoozing: InboxSelection["snoozing"];
  readonly ownRead: boolean;
  readonly snoozeWrites: AskSnoozeWrites;
}): {
  readonly keepNames: (list: InboxListPane) => void;
  readonly leavingNow: (id: string) => boolean;
  readonly openRowTaken: RefObject<string | undefined>;
  readonly snoozeTakes: (id: string) => boolean;
} {
  const snoozing = snoozeWrites.out;

  /** The rows a Snooze of this view is taking, by id, each with the reads the list drew while its
   *  write was out and the write that named it, the row's own or the bar's: from the pick until the
   *  list draws the first read Dispatch answered after that write, which places the row, or until
   *  Dispatch refuses that write. Kept after every commit (below). */
  const snoozedHere = useRef<Map<string, SnoozeName>>(new Map());
  const readsAnswered = useInboxReads();
  /** How many reads of the Inbox the list draws (`useInboxReads`): every one answered so far in a
   *  commit that draws the Inbox's own data, and, in one that draws the older answer the motion
   *  hold keeps while the pointer travels (`ownRead`), as many as when the list last drew its
   *  own. Written by the names' effect (below), before the names read it. */
  const readsDrawn = useRef(0);
  /** Whether Dispatch refused the Snooze that `name` (`snoozedHere`) keeps for the row with this
   *  id: the row's own write, or the bar's pick. Both `snoozeTakes` and the names' end read it. */
  const snoozeNameRefused = (id: string, name: SnoozeName): boolean =>
    name.from === "row" ? snoozeWrites.of(id).error !== undefined : snoozeRefused(id);
  /** Whether a Snooze of the reader's, the row's own or the bar's, is taking the row with this id
   *  or took it. The names (`snoozedHere`) are kept after the hand-offs have read a commit,
   *  so a refusal that lands in the same commit as the read that drops the row is read here, from
   *  the write itself. An Un-snooze, the row's own write with no moment, brings the row back and
   *  takes nothing. */
  const snoozeTakes = (id: string): boolean => {
    if (bulkSnoozing.has(id)) return true;
    if (snoozing.has(id)) return snoozeWrites.of(id).pendingUntil !== null;
    const name = snoozedHere.current.get(id);
    return name !== undefined && !name.back && !snoozeNameRefused(id, name);
  };
  // The bar's hand-off (`useLastMarkedPlace`): after a press of the bar that hands the reader on
  // (a Dismiss, a Move to Inbox, a Snooze once it lands), the target it hands them on to - the
  // row of the item after the marked ones, which takes the focus itself, or the list's empty
  // message (`takeHandOff`), with the list's own stop (`barStop`) holding the
  // focus until the list draws it. Else the mark of the row the reader marked last while the list
  // holds it, out of sight or not. Dismissed draws an undrawn target before that cancellable
  // hand-off lands. After a press that took the row away: a row the reader can see at its place,
  // else before it, else after it. With no row marked: the first row the reader can
  // see below whatever the page draws over the list. Each is shown whole at its nearest edge. Else
  // the list's own stop, with no scroll (`barStop`). While a press is taking a listed row off this
  // view (`leavingNow`), the landing is owed and made by the commit that takes those rows away: a
  // Dismiss's or a Move to Inbox's rows (`dismissedHere`), and a Snooze's, the bar's and a row's
  // own (`snoozedHere`). The list keeps a snoozed row in its band only until the write lands, and
  // its move into a folded Snoozed then is no press's doing, so a focus put on it falls to the page's
  // body in WebKit. So the name stands until the read that places the row.
  /** Whether a press of the reader's is taking this row off the view: a Dismiss's or a Move to
   *  Inbox's (`dismissedHere`), and a Snooze's, the bar's or a row's own, from the pick until the
   *  list draws the first read answered after its write (`snoozedHere`). The answer the bar's
   *  hand-off is given, which names the reading view's open row past it too (`openRowTaken`), the
   *  one the hand's own hold reads (`seen`), and the one the list's anchor reads beside its
   *  own other reasons (`ViewportAnchor`'s `leaving`): the rows the hand-off waits for are
   *  the rows the anchor lets go, so once the landing is made, their going moves nothing. The
   *  anchor names the rows of a commit before that commit's layout effects run
   *  (`getSnapshotBeforeUpdate`), where the Snooze names below are still the last commit's,
   *  so a Snooze's write out (`snoozing`, `bulkSnoozing`) names its rows too: the pick's own
   *  commit is named for it. A row named here is never kept on the page for the hand in it: the
   *  hold that keeps a row under the reader's hand would keep this one for the focus the hand-off
   *  parked on it, and the write that takes it away would never land. */
  const leavingNow = (id: string): boolean =>
    dismissedHere(id) || snoozing.has(id) || bulkSnoozing.has(id) || snoozedHere.current.has(id);
  /** The open row whose name a press of the reader's made (`leavingNow`) and the names' effect
   *  below ended as the list let its row go, while the selection is still on it and the list does
   *  not draw it; else undefined. The hand-off's one row is the open row, so its name lasts until
   *  the selection is handed on from it (`MarkedList`'s `leaving`), and the list lets the row go
   *  a commit before that hand-on (`usePaneSelection`'s `settleReadingView`): a Dismiss Dispatch
   *  took names its row only until the page no longer draws it (`forgetDismissed`), and a Snooze
   *  only until the read that moves the row out of its band. Were the name to end there, the
   *  hand-off would find its one row named by nothing and drawn nowhere, make the owed landing on
   *  no mark and no stop, and leave the focus on the page's body in Chromium, Firefox and WebKit.
   *  A row no press named is never here. A press refused or undone while the list draws its row
   *  ends its name there (`leavingNow`), and a row the list draws again ends it here. Written by
   *  the names' effect only. */
  const openRowTaken = useRef<string | undefined>(undefined);
  // The names the hand-off reads, kept after every commit and before it reads them in that commit
  // (`useLastMarkedPlace`).
  //
  // A Dismiss's name ends once the page no longer draws its row after Dispatch took it
  // (`forgetDismissed`), and not before: a read that has not dropped the row yet still draws it.
  // The Dismissed view draws a window of the rows it holds, and its hand-off reads every one of
  // them (`order`), so there the name ends once the list no longer holds the row, drawn or
  // not.
  //
  // A Snooze's name is made while its write is out, with the reads the list draws then, and ends
  // in the first commit that draws a read Dispatch answered after that write (`useInboxReads`). It
  // outlives `snoozing` and `bulkSnoozing`, which empty when the write settles, because a commit
  // after that settle can still draw the row in its band. In WebKit the bar's hand-off can read
  // the row marked last still listed there with no name if the name ends at the settle. The row
  // does not have to wait for that read to leave. In Chromium, with `?group=none`, it can leave in
  // the commit that removes the bar while the read is still held. The hand-off lands once the row
  // leaves (`useLastMarkedPlace` waits only while a named row is listed). The first read answered
  // after the write is the one that places the row out of its band wherever Dispatch took the
  // snooze. No read begun before Dispatch took it can be that read: each snooze
  // write cancels the Inbox's reads in flight at the pick and holds back every read asked while it
  // is out until Dispatch has taken it (`useAskSnooze.tsx`: the row's write through `holds` and
  // `cancelQueries` in `onMutate`, the bar's through `holdBackReads` and `cancelQueries` in
  // `submit`). So a row that read leaves in its band is staying, as a list with no Snoozed band
  // leaves it. A change to the Inbox's data that no read made ends no name: another press's
  // optimistic update, or a refused write's rollback, can change the data after the write's
  // answer and before that read, while the row is still listed where the reader saw it, and a
  // name ended there would leave the row listed with nothing naming it. While the motion hold
  // keeps an older answer drawn, the list draws as many reads as it drew with it (`readsDrawn`).
  // The name ends at once where Dispatch refused the write that made it - the row's own, whose
  // refusal stays with the ask until its next press, or the bar's newest pick - since the
  // rollback has put the row's moment back and the row is staying.
  const keepNames = (list: InboxListPane) => {
    const open = list.readingRow;
    // Whether a press of the reader's names the open row as this commit begins, before the names
    // below can end.
    const named = open !== undefined && leavingNow(open);
    const drawn = new Set(list.rows().map((row) => row.dataset.inboxRow ?? ""));
    const listed = new Set(list.listedIds());
    forgetDismissed((id) => listed.has(id));
    // A reviewed row keeps its name until the page no longer draws it, as a Dismiss Dispatch took
    // does: a read that has not dropped the row yet still draws it. The list's anchor reads this
    // name, the bar's hand-off does not.
    list.own.forgetReviewsOutside(drawn);
    if (ownRead) readsDrawn.current = readsAnswered;
    const reads = readsDrawn.current;
    const names = snoozedHere.current;
    for (const id of bulkSnoozing) names.set(id, { back: false, from: "bar", reads });
    for (const id of snoozing) {
      names.set(id, { back: snoozeWrites.of(id).pendingUntil === null, from: "row", reads });
    }
    for (const [id, name] of names) {
      if (snoozing.has(id) || bulkSnoozing.has(id)) continue;
      if (snoozeNameRefused(id, name) || reads > name.reads) names.delete(id);
    }
    // The open row stays named past its press's own name while the list does not draw it: from
    // the commit whose names ended here as the list let it go, until the selection is handed on
    // from it (`openRowTaken`).
    const taken =
      open !== undefined &&
      !drawn.has(open) &&
      (openRowTaken.current === open || (named && !leavingNow(open)));
    openRowTaken.current = taken ? open : undefined;
  };
  return { keepNames, leavingNow, openRowTaken, snoozeTakes };
}
