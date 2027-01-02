import type { RefObject } from "react";
import { askMovedTo, changedAskOf } from "../../features/inbox/answer-changes";
import { LATER_GROUP_KEY } from "../../features/inbox/grouping";
import { matchesInboxSearch } from "../../features/inbox/inbox-search";
import { inboxRowOf } from "../../features/inbox/list-row";
import type { OwnSendHold } from "./own-send-landing";
import type { PaneSelection } from "./pane-selection";
import type { ListRow, PlacedRow } from "./selection-place";
import type { InboxMode } from "./useInboxLayout";

function matchesWordsOf(words: readonly string[]): (row: { readonly kind: string }) => boolean {
  return (row) => {
    const inbox = inboxRowOf(row);
    return inbox !== undefined && matchesInboxSearch(inbox, words);
  };
}

/** The row to keep where the reader last saw it (`seen`), if any: one kept for the reader
 *  (`kept`) - the row under their hand, or one whose Assign to me, hand-on, answer, decline,
 *  question back or reply is out, which the Inbox holds (`AskAssignWritesProvider`,
 *  `useAskHandOnWrites`, `useOutstandingAnswerWrites`) - or one whose snooze write is out
 *  (`snoozeOut`) - its own write, which the
 *  Inbox holds too (`useAskSnoozeWrites`), or the bar's over the rows the reader marked. Dropped
 *  from the list: a kept row is kept where last seen, drawn as `current`, or as last seen while
 *  `current` is undefined - an answer or a decline takes its row out of the Inbox's read, an
 *  Assign to me or a hand-on can take it out of the reader's list, and a read of the Inbox can
 *  take it out while a question back, a reply or a review is out. Moved to another band: what the
 *  list says about it changed under the reader's hand, their write or their snooze, so the listed
 *  row is kept in the band they saw it in. A move into or out of Snoozed is a snooze, the reader's
 *  own press, and it is made once its write lands: the row is kept in its band while that write
 *  is out, and moves in the commit in which the Inbox lets go of it (`snoozing`). Its control's
 *  hold lasts through that commit (`useHeldThroughAnswer`), so a press on its own control takes
 *  its own row away while the control is held. A refused or stopped write is not out, so the next
 *  read places its row. With no snooze of it out, a move into or out of Snoozed is shown at once,
 *  for a kept row too. */
function heldRow<Row extends ListRow>(
  seen: PlacedRow<Row>,
  listed: Row | undefined,
  current: Row | undefined,
  now: string | undefined,
  { kept, snoozeOut }: { readonly kept: boolean; readonly snoozeOut: boolean }
): PlacedRow<Row> | undefined {
  if (listed === undefined) {
    if (!kept) return undefined;
    return current === undefined ? seen : { ...seen, row: current };
  }
  const movedBand =
    now !== undefined &&
    now !== seen.group &&
    (snoozeOut || (now !== LATER_GROUP_KEY && seen.group !== LATER_GROUP_KEY));
  return movedBand ? { ...seen, row: listed } : undefined;
}

export function holdRows<Row extends ListRow>({
  anchor,
  askWriteOut,
  bands,
  bulkSnoozing,
  byId,
  candidates,
  focusInPane,
  heldUnder,
  layoutKey,
  idOf,
  inInbox,
  leavingNow,
  listKey,
  mode,
  ownSend,
  paneSelection,
  presented,
  presentedBands,
  readableRow,
  repliesOut,
  snoozing,
  takeLanded,
  withdrawn,
  words,
  writtenHere,
}: {
  anchor: { readonly id: string; readonly row: HTMLElement } | null;
  askWriteOut: (id: string) => boolean;
  bands: readonly { readonly key: string; readonly rows: readonly Row[] }[];
  bulkSnoozing: ReadonlySet<string>;
  byId: ReadonlyMap<string, Row>;
  candidates: readonly Row[];
  focusInPane: () => boolean;
  heldUnder: RefObject<{ readonly id: string; readonly words: string } | undefined>;
  layoutKey: string;
  idOf: (row: Row) => string;
  inInbox: (id: string) => boolean;
  leavingNow: (id: string) => boolean;
  listKey: string;
  mode: InboxMode;
  ownSend: Pick<OwnSendHold<Row>, "hasNewerPress" | "holdPastRead" | "leaving" | "reviewLanded">;
  paneSelection: PaneSelection<Row>;
  presented: RefObject<readonly PlacedRow<Row>[]>;
  presentedBands: RefObject<{
    readonly layout: string | undefined;
    readonly query: string | undefined;
  }>;
  readableRow: (row: Row) => Row | undefined;
  repliesOut: ReadonlySet<string>;
  snoozing: ReadonlySet<string>;
  takeLanded: (id: string) => boolean;
  withdrawn: (id: string) => boolean;
  words: readonly string[];
  writtenHere: RefObject<ReadonlyMap<string, number | null>>;
}) {
  // The rows held where the reader saw them: the row under their hand (focus or pointer), with
  // or without the reading column, and a row whose Assign to me, hand-on, answer, decline,
  // question back, reply or review from the column's card is out. A row the column merely shows
  // is not held; `paneRow` (`pane-selection.ts`) handles a selected question the server removes.
  // A row the reader dismissed or answered is not held either. Their successful Assign to me
  // or hand-on releases the hand's hold only if the row is no longer listed (`takeLanded`).
  // Their Snooze releases the same rows the bar's hand-off waits for (`leavingNow`), so the
  // focus parked on the last marked row cannot keep it after the write lands.
  //
  // The reader's own typing drops a row at once, so an excluded row is not `seen`. The words
  // are tested only on a row not held at the last render, or once the words change. A row held
  // under unchanged words stays held though the server changes its text or drops it. The
  // reader's own change of the list's query - who it is for, its filters, section, agent or
  // view - asks for another list, so across that change the hand holds a row only while the new
  // list lists it, whatever its band holds.
  //
  // A hover left on a row of the list the reading view hides is no live hand. The list the page
  // draws while the view has no row to show is not hidden, and its hand holds as anywhere else.
  const handId = anchor === null || anchor.row.closest("[hidden]") !== null ? undefined : anchor.id;
  const typed = words.join(" ");
  const heldBefore = heldUnder.current;
  const heldUnderWords =
    heldBefore !== undefined && heldBefore.id === handId && heldBefore.words === typed;
  // A write that removed this row releases it as it settles, even under a resting pointer.
  // While the write is live the anchor can still keep the row so its control can show a refusal.
  const ownRemoval =
    handId !== undefined &&
    !byId.has(handId) &&
    typeof writtenHere.current.get(handId) === "number";
  const listQuery = listKey;
  const sameQuery = presentedBands.current.query === listQuery;
  // A row an approval's Request changes has reviewed is no row to hold for the hand either, as a
  // row the reader answered is not (`ownSend.reviewLanded`).
  const matchesWords = matchesWordsOf(words);
  const seen =
    handId === undefined ||
    ownSend.leaving(handId) ||
    ownSend.reviewLanded(handId) ||
    leavingNow(handId) ||
    ownRemoval ||
    !(sameQuery || byId.has(handId))
      ? undefined
      : presented.current.find(
          (placed) => idOf(placed.row) === handId && (heldUnderWords || matchesWords(placed.row))
        );
  // A snooze out, from the row or the bar, keeps its listed row in its band until the write
  // lands (`heldRow`), under the same grouping and view. A refused or stopped write holds
  // nothing. Under Blocked on you, which lists no snoozed ask, the row goes at once and the
  // hand does not hold it (`leavingNow`). An Assign to me, hand-on, answer, decline, question
  // back, reply or review out holds its row as the hand does. An own Send follows the live read
  // only while its pane or view keeps that row's form, and only until this hold has kept its row
  // past a read that left it out (`ownSend.holdPastRead`): from then on the row's own Send no
  // longer lets it follow a read until the write answers. An ask's Answer or Reply keeps the row
  // whichever row the reader picks (`written`); a thread's composer Send keeps it only while it
  // is the row under the reader's hand. A form in the row itself keeps this hold until the write
  // answers.
  //
  // Under the same layout, `keptBands` keeps the band a write or the hand holds a row in,
  // whether the row moved to another band or dropped from the list. The band stays even
  // when no other row is left in it, so the held row and its focused control stay drawn.
  const layout = layoutKey;
  const sameLayout = presentedBands.current.layout === layout;
  const held: PlacedRow<Row>[] = [];
  const keptBands = new Set<string>();
  // The Reply rows this list last drew whose reply is out, by id. The anchor is told they are
  // leaving, as it is told of the rows an ask write keeps.
  const replying = new Set<string>();
  let handHeld: PlacedRow<Row> | undefined;
  // The drawer's cards the reader's hand holds after their row left this view, by no write of
  // theirs: the page says they left, and they draw no control that needs the row listed, as for
  // a row the reading column keeps (`subjectLeft`).
  let cardsLeft: Set<string> | undefined;
  for (const previous of presented.current) {
    const row = readableRow(previous.row);
    if (row === undefined) continue;
    const placed = row === previous.row ? previous : { ...previous, row };
    const id = idOf(placed.row);
    if (withdrawn(id)) continue;
    const listed = byId.get(id);
    // A row whose ask the list draws under another id has moved there (`askMovedTo`), so the hand
    // holds no second copy of it where it stood.
    const inHand =
      (seen !== undefined &&
        idOf(seen.row) === id &&
        (listed !== undefined ||
          (!takeLanded(id) &&
            askMovedTo(byId.values(), changedAskOf(placed.row), id) === undefined))) ||
      (paneSelection.paneId === id && focusInPane() && ownSend.hasNewerPress(id));
    const out = sameLayout && (snoozing.has(id) || bulkSnoozing.has(id));
    const inboxRow = inboxRowOf(placed.row);
    const written =
      inboxRow?.kind === "ask"
        ? askWriteOut(id)
        : inboxRow?.kind === "thread" &&
          inboxRow.thread.kind === "ask" &&
          repliesOut.has(inboxRow.thread.thread_id) &&
          !ownSend.leaving(id);
    if (written && placed.row.kind !== "ask") replying.add(id);
    if (!inHand && !out && !written) continue;
    const kept = heldRow(
      placed,
      listed,
      // A held row dropped from the list is drawn as its candidate, the row as the Inbox holds
      // it now, so a pick in it shows there.
      (inHand || written) && listed === undefined
        ? candidates.find((row) => idOf(row) === id)
        : undefined,
      listed === undefined
        ? undefined
        : bands.find(({ rows: banded }) => banded.includes(listed))?.key,
      { kept: inHand || written, snoozeOut: out }
    );
    if (kept === undefined) continue;
    held.push(kept);
    if (listed === undefined) ownSend.holdPastRead(id);
    if (sameLayout) {
      keptBands.add(kept.group);
    }
    if (inHand) handHeld = kept;
    if (mode === "cards" && inHand && !written && listed === undefined && !inInbox(id)) {
      cardsLeft ??= new Set();
      cardsLeft.add(id);
    }
  }
  heldUnder.current = handHeld === undefined ? undefined : { id: idOf(handHeld.row), words: typed };
  return { cardsLeft, handHeld, held, keptBands, layout, listQuery, replying };
}

/** The rows of one band, with each held row - one the server no longer lists here, or lists in
 *  another band, while the reader is still on it or a write of theirs on it is still out - kept
 *  after the nearest row above it that is still drawn here, so it does not move while they
 *  finish. `held` is in the order the reader last saw the rows, so of two held rows the lower is
 *  kept after the upper. */
export function withHeld<Row extends ListRow>(
  rows: readonly Row[],
  held: readonly Row[],
  previous: readonly PlacedRow<Row>[],
  idOf: (row: Row) => string
): readonly Row[] {
  let banded = rows;
  for (const row of held) {
    const heldId = idOf(row);
    const ids = banded.map((each) => idOf(each));
    let at = -1;
    for (
      let index = previous.findIndex((placed) => idOf(placed.row) === heldId) - 1;
      index >= 0 && at === -1;
      index -= 1
    ) {
      const above = previous[index];
      at = above === undefined ? -1 : ids.indexOf(idOf(above.row));
    }
    banded = [...banded.slice(0, at + 1), row, ...banded.slice(at + 1)];
  }
  return banded;
}
