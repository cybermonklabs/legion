import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import { useAddressNavigate, useHistoryEntry } from "../../lib/page-address";
import { placeInView } from "../doc/readers-place";
import { answerDraft } from "./answer-drafts";
import { type InboxEntryState, inboxEntryState } from "./entry-state";
import { buildInboxPath, type InboxRoute } from "./inbox-route";
import { ROW_ATTRIBUTE } from "./inbox-row";
import { type InboxListRow, rowId } from "./list-row";
import type { InboxSection } from "./sections";

/** A row as the reader last saw it: the band it was drawn under and the turn band it sat in,
 *  whatever the server says now. */
export interface PlacedRow {
  /** The grouping band the row was drawn under, whichever Group by the list is on. */
  group: string;
  row: InboxListRow;
  section: InboxSection;
}

/** The rows a row of the reader's stood between, as they last saw it: either is undefined
 *  where it stood at that end of the list. */
interface Neighbours {
  above: string | undefined;
  below: string | undefined;
}

type SelectMode = "column-default" | "push" | "replace";

/** What the address says on a commit, read against the rows the list holds: something this list
 *  has answered already, a listed row the reader linked or went Back to (now selected), or a row
 *  the list does not hold, or none. */
type AddressReading = "answered" | "listed" | "unlisted";

export interface PaneSelectionOptions {
  /** How many rows a bulk snooze is deferring; zero while none is out. */
  bulkSnoozing: number;
  /** Every row the list could hold before its five fields narrow it (`Inbox`'s `candidates`). */
  candidates: readonly InboxListRow[];
  /** Whether the reading column stands beside the list (`READING_PANE_QUERY`, 1280 px). There a
   *  row is always selected - the first one the reader can see, until they pick another - and
   *  the address follows the selection. Below it the address is the selection: no `?item=` is
   *  the list with nothing open, and a row the reader opens is a new history entry whose reading
   *  view takes the list's place. */
  columns: boolean;
  /** The address this list is on. The selection is written into its `?item=`. */
  filter: InboxRoute;
  /** Whether the reader's own write took the row with this id out of the list - their answer,
   *  snooze, dismiss, Assign to me or hand-on - rather than the server on its own. */
  leftByReader: (id: string) => boolean;
  /** The list's root, where the selected row's own element is looked up. */
  listRef: RefObject<HTMLElement | null>;
  /** Below the column's width, the row with this id, which the reading view showed, left the list
   *  without the reader's own write, and the list is back at that place. */
  onOpenRowLeft: (id: string) => void;
  /** Opens the folded band, for an `?item=` naming a row the reader deferred. */
  openFoldedBand: () => void;
  /** Whether this list selects at all: the Inbox page does at every width, the drawer never
   *  does. Without it there is no selection, no reading view shows the row, and nothing is
   *  written to the address. */
  pane: boolean;
  /** The rows the reader can see, in the order they see them, as the list last rendered them.
   *  The list keeps this record for its own motion hold, and the selection is answered against
   *  exactly the rows in it. */
  presented: RefObject<readonly PlacedRow[]>;
  /** Whether the list holds every row it will draw from this read: the asks' read has landed and
   *  the thread side has answered too, or has none to read (`useInboxThreadRows`'s `ready`). The
   *  thread rows come from a read of their own, which can land after the asks', so until then
   *  the selection is not settled at all: a `?item=` naming a thread row would read as a row
   *  this list does not hold, which closes the reading view below the column's width and has the
   *  column pick its top row beside the list. */
  rowsReady: boolean;
  /** Ask ids whose own snooze write is out. */
  snoozing: ReadonlySet<string>;
}

export interface PaneSelection {
  /** Leaves the row's reading view for the list, below the column's width: back through the
   *  history entry `open` pushed where the entry says it did, else to the address with no
   *  `?item=`. The list then hands the focus to the row the reader left, scrolled into view. */
  close: () => void;
  /** The selected row, by its `rowId`: the row the column is showing, or undefined while it
   *  shows none. The one exception is the commit before the column's own pick is made, where the
   *  column already shows the row that pick will select and this is still undefined (`showing`). */
  id: string | undefined;
  /** Whether the row the column shows is one the page landed on rather than one the reader
   *  moved to: the column's own pick - where nothing is selected yet, and a selection the column
   *  made by itself - or the row the address named as it was read (the first visit, a link, a
   *  reload, the browser's Back). A row the reader stepped, clicked or opened to, and the row a
   *  selection of theirs is handed on to as its own row leaves, are moves, which the column
   *  settles on before it opens their document (`useSettledOnDocument`); a row the page landed
   *  on is no such move, and its document is read at once. */
  landed: boolean;
  /** The reader's own pick of a row, by a click or Enter: from the column's width it is
   *  `select`; below it, it opens the row's reading view in place of the list as a new history
   *  entry, so the browser's Back returns to the list as the view's own Inbox control does. */
  open: (id: string) => void;
  /** Selects a row, or nothing, and writes it to the address in place of the entry it is on.
   *  Below the column's width, nothing selected on an entry `open` pushed goes back through it. */
  select: (id: string | undefined) => void;
  /** The selection as it stands now, for a callback whose closure is older than it: an answer's
   *  own card holds the `onAnswered` of the render its write began in, and by the time the
   *  server records that answer the row has left the list and the selection has moved on. */
  selectedNow: RefObject<string | undefined>;
  /** The row `step(delta)` would select, by its `rowId`, or undefined where it would select none:
   *  what a phone's reading view enables its previous and next controls by. */
  neighbour: (delta: 1 | -1) => string | undefined;
  /** The selected row's own element, or null while the list holds none. */
  selectedRow: () => HTMLElement | null;
  /** Selects the row `delta` from the selected one, in the order the reader sees: what `j`, `k`
   *  and the arrows do while the reading column is on, in place of roving the focus. */
  step: (delta: 1 | -1) => void;
  /**
   * Every row the list holds this commit, a folded band's included, and, from the rows the
   * reader can see, the row the column shows. Called once per commit, after `presented`
   * is written: where the selection would go next is read there, off the rows as they stand,
   * rather than when it is wanted. From the column's width, where nothing is selected yet, the
   * row it shows is the one the column is about to pick for the reader, drawn in the commit that
   * draws the rows it is picked from.
   */
  showing: (listed: readonly PlacedRow[]) => InboxListRow | undefined;
  /** Where the selection goes when the row it is on leaves the bands: the row below where that
   *  one stood, else the row above it, read off the list as it stood while it still held it. */
  nextAfterSelected: () => string | undefined;
}

/**
 * The Inbox reading column's selection: which row the column shows, how the keys and the
 * address move it, and what keeps it on a question whose row has gone.
 *
 * The address holds the selection (`?item=`), so a reload or a link keeps the reader's place.
 * From the column's width a row is always selected; below it a row is selected only while its
 * reading view is open, so there an address with no `?item=` is the list. In the drawer there
 * is no selection and nothing is written.
 */
export function usePaneSelection({
  bulkSnoozing,
  candidates,
  columns,
  filter,
  leftByReader,
  listRef,
  onOpenRowLeft,
  openFoldedBand,
  pane,
  presented,
  rowsReady,
  snoozing,
}: PaneSelectionOptions): PaneSelection {
  const go = useAddressNavigate();
  const historyEntry = useHistoryEntry();
  const entry = inboxEntryState(historyEntry.state);
  const [selectedId, setSelectedId] = useState<string | undefined>(undefined);
  const selectedNow = useRef<string | undefined>(undefined);
  selectedNow.current = selectedId;
  /** The `?item=` this list has already answered: without it, writing the selection to the
   *  address would read back as a reader's own navigation and select the row again, one step
   *  behind every `j`. */
  const shownItem = useRef<string | undefined>(undefined);
  /** The row the page landed on (`landed`), for as long as it is the selection: the one the
   *  column picked by itself, or the one the address named as it was read. Any other selection
   *  clears it. */
  const landedOn = useRef<string | undefined>(undefined);

  /** Every row this list holds, a folded band's included: what `?item=` is answered against. */
  const listedRows = useRef<readonly PlacedRow[]>([]);
  /** The row the column is showing, as the Inbox last held it, and whether it is being kept
   *  there past its row. */
  const paneSubject = useRef<{ row: InboxListRow; kept: boolean } | undefined>(undefined);
  // The rows the selected one stood between when the list last held it, either of them
  // undefined where it stood at that end: where it stood, rather than the one row the
  // selection would move to, because that one row cannot say where it stood. For the last row
  // there is nothing below, so the row above names it, and a step reading that as the row
  // which took its place walks up for `j` and over a row for `k`.
  //
  // One record for every way a row leaves - the reader's own answer, which takes it once the
  // server records it, their own snooze, which takes it once the write lands, and the server
  // withdrawing, resolving or answering the question elsewhere - and read on every commit rather
  // than when it is wanted, because by then the row has gone. While the selected row's snooze
  // write is out the read is held, so where they are sent is read off the list as it stood when
  // they deferred; the list keeps that row where it stood until the write lands, and moves it
  // into `Later` in the commit it lets go of it. The commit that drops the row holds it for the
  // same reason: the row is gone from that commit's list, and where it was heading is exactly
  // what the settling effect is about to read this for.
  const stoodBetween = useRef<Neighbours>({ above: undefined, below: undefined });
  /** Where the selection goes when the row it is on leaves the bands: the next row the reader
   *  can see after it, else the nearest above it, so the column always shows something they
   *  can act on. */
  const nextAfterSelected = (): string | undefined =>
    stoodBetween.current.below ?? stoodBetween.current.above;

  /** The history entry `close` went back from, by its key, while that step is under way. A
   *  browser's `history.go` lands a frame or more later, so until it does the address still
   *  names the row the reader closed: read as a new address, it would select that row again. */
  const leaving = useRef<string | undefined>(undefined);
  const listAnswered = useRef(false);
  /** Below the column's width, the row that now stands where the row the reading view showed
   *  stood, when that row left the list on its own: the list comes back with the focus there. */
  const returnTo = useRef<string | undefined>(undefined);

  const select = (id: string | undefined, mode: SelectMode = "replace"): void => {
    setSelectedId(id);
    selectedNow.current = id;
    shownItem.current = id;
    landedOn.current = mode === "column-default" ? id : undefined;
    const written: InboxEntryState =
      mode === "push"
        ? { inboxOverList: true }
        : id === undefined
          ? {}
          : inboxEntryState({
              inboxDefaultPick: mode === "column-default",
              inboxOverList: entry.inboxOverList,
            });
    if (
      id === filter.item &&
      written.inboxDefaultPick === entry.inboxDefaultPick &&
      written.inboxOverList === entry.inboxOverList
    ) {
      return;
    }
    // Replace, but for a row the reader opens below the column's width: a reader walking the
    // list with `j` would otherwise have to press Back once per row to leave the page, the rule
    // the assignee filter already holds to (`lib/page-address.ts`). Selecting nothing clears
    // `?item=` rather than leaving it on the row that has just left: a reload reads the address,
    // and an address naming a row the reader deferred would open the folded band and put that
    // question back in front of them.
    go(buildInboxPath({ ...filter, item: id }), {
      replace: mode !== "push",
      state: Object.keys(written).length === 0 ? undefined : written,
    });
  };

  /** Below the column's width, the way from a row's reading view to the list: back through the
   *  entry `open` pushed over the list's own, rather than writing the list a second entry the
   *  next Back would only land on again, and else nothing selected on the entry the view is on.
   *  The view stays as it is until a back step lands, so nothing is drawn for an address it is
   *  about to leave. */
  const leaveView = (): void => {
    if (entry.inboxOverList !== true) {
      select(undefined);
      return;
    }
    if (leaving.current !== historyEntry.key) {
      leaving.current = historyEntry.key;
      historyEntry.back();
    }
  };

  const neighbour = (delta: 1 | -1): string | undefined => {
    const visible = presented.current;
    const at = visible.findIndex((placed) => rowId(placed.row) === selectedId);
    if (at !== -1) {
      const next = visible[at + delta];
      return next === undefined ? undefined : rowId(next.row);
    }
    // The column is holding a question past its row (their unsent answer), so there is no row to
    // step from: the place that row held is read off the rows it stood between, and the step runs
    // from there rather than from the top of the list. The row it stood above took its place;
    // where it stood last there is no such row, and the row it stood below is the one before the
    // place it held.
    const { above, below } = stoodBetween.current;
    const belowAt = visible.findIndex((placed) => rowId(placed.row) === below);
    const aboveAt = visible.findIndex((placed) => rowId(placed.row) === above);
    const stood = belowAt !== -1 ? belowAt : aboveAt !== -1 ? aboveAt + 1 : -1;
    const next =
      stood === -1
        ? visible[delta === 1 ? 0 : visible.length - 1]
        : visible[delta === 1 ? stood : stood - 1];
    return next === undefined ? undefined : rowId(next.row);
  };

  const step = (delta: 1 | -1): void => {
    const next = neighbour(delta);
    if (next !== undefined) select(next);
  };

  /** A listed row's own element, or null where the list does not draw it. */
  const rowElement = useCallback(
    (id: string): HTMLElement | null =>
      listRef.current?.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`) ?? null,
    [listRef]
  );
  /** The row the column is showing, or null while it is showing none. Held to the selection,
   *  because the effect keeping that row on screen is the selection's and nothing else's. */
  const selectedRow = useCallback(
    () => (selectedId === undefined ? null : rowElement(selectedId)),
    [rowElement, selectedId]
  );

  /** The row the reader has open, by the rule of the width the Inbox is at. Beside the list it is
   *  the selection. Below it, a row the column picked by itself is no row the reader opened:
   *  nothing is drawn for it, not even for the one commit before `settleReadingView` clears it. */
  const openId = columns || entry.inboxDefaultPick !== true ? selectedId : undefined;
  /**
   * What the column shows this commit, given the row with id `id` among the ones the list renders
   * (`listed`, none where it renders none at all): the row the reader has open (`openId`), or the
   * column's own pick before it is made (`columnPick`). Normally that row, which leaves the column
   * as it leaves the list. The reader's unsent answer to a question outlives its row: a question
   * whose row the server dropped while they had typed one into its box stays in the column - the
   * card draws its closed state, with that text under it - until they select another row, so an
   * answer they are in the middle of writing is never taken off the screen under their hands.
   *
   * Their sent answer needs no hold of the column's: the list keeps the row where they saw it
   * while the answer or a decline is out (`Inbox.tsx`, `heldRow`), though the write takes it out
   * of the Inbox read, so the selected row is among those the list renders. The column hands the
   * selection on when the server records the answer (`recordAnswered`), and a refusal leaves the
   * question here with the card's own refusal and its Retry under what they answered.
   *
   * A kept row is drawn as its row among `candidates` where it is one, else as last seen.
   *
   * Any other row - an ask they have typed no answer into, and every thread row, which a dismiss
   * takes out of the list under its own optimistic update - leaves the column as it leaves the
   * list, the first row this list selected for them included.
   */
  const paneRow = (
    id: string | undefined,
    listed: InboxListRow | undefined
  ): InboxListRow | undefined => {
    const subject = paneSubject.current;
    if (!pane || id === undefined) {
      paneSubject.current = undefined;
      return undefined;
    }
    if (listed !== undefined) {
      paneSubject.current = { kept: false, row: listed };
      return listed;
    }
    if (subject === undefined || rowId(subject.row) !== id) {
      paneSubject.current = undefined;
      return undefined;
    }
    const kept = subject.kept || answerDraft(id) !== "";
    const row = candidates.find((candidate) => rowId(candidate) === id) ?? subject.row;
    paneSubject.current = kept ? { kept: true, row } : undefined;
    return kept ? row : undefined;
  };

  /**
   * From the column's width, while nothing is selected, the row the settling effect below is
   * about to select (`settleBesideList`), read from the column's one rule for its own pick
   * (`columnDefaultRow`). The column draws it in the commit that draws the rows it is picked
   * from, rather than in the commit after the effect has picked it, so the reads that row makes
   * start in the same pass of effects as the list's own: a commit later they would start only
   * after those, and could start after one of them had already answered. The effect still makes
   * the pick, and writes it to the address as the column's own.
   */
  const columnPick = (visible: readonly PlacedRow[]): string | undefined => {
    if (!pane || !columns || !rowsReady || selectedId !== undefined) return undefined;
    // A back step `leaveView` started is under way, and the effect reads nothing until it lands.
    if (leaving.current === historyEntry.key) return undefined;
    return columnDefaultRow(listedRows.current, visible, filter.item, shownItem.current);
  };

  const showing = (listed: readonly PlacedRow[]): InboxListRow | undefined => {
    listedRows.current = listed;
    listAnswered.current = true;
    const visible = presented.current;
    // Read here, where the rows stand as the reader sees them, and held while a snooze of the
    // selected row is out, so the answer is the one taken as the reader deferred: the list keeps
    // that row where it stood until the write lands, and moves it into `Later` in the commit it
    // lets go of it. Held too on a commit whose list no longer holds the selected row at all: that
    // is the commit the settling effect reads this on, and the answer it wants is the one taken
    // while the row was still there.
    if (selectedId === undefined) {
      stoodBetween.current = { above: undefined, below: undefined };
    } else if (!snoozing.has(selectedId) && bulkSnoozing === 0) {
      const at = visible.findIndex(({ row }) => rowId(row) === selectedId);
      if (at !== -1) {
        stoodBetween.current = {
          above: visible[at - 1] === undefined ? undefined : rowId(visible[at - 1].row),
          below: visible[at + 1] === undefined ? undefined : rowId(visible[at + 1].row),
        };
      }
    }
    const id = openId ?? columnPick(visible);
    return paneRow(id, visible.find(({ row }) => rowId(row) === id)?.row);
  };

  /** The step both widths share: the address is read as the reader's own move - the first
   *  visit, a link, a reload, the browser's Back - exactly while it says something this list has
   *  not already answered. A row it holds is selected, its band opened first if the reader linked
   *  into a folded one: following the link is what they asked for. */
  const readAddress = (visible: readonly PlacedRow[]): AddressReading => {
    if (filter.item === shownItem.current) return "answered";
    const id = addressedRow(listedRows.current, filter.item, shownItem.current);
    shownItem.current = filter.item;
    if (id === undefined) return "unlisted";
    setSelectedId(id);
    landedOn.current = id;
    if (!shown(visible, id)) openFoldedBand();
    return "listed";
  };

  /** From the column's width a row is always selected. An address the list cannot answer leaves
   *  the first visible row selected, as the column's own pick, and the address rewritten; a row
   *  that leaves hands the selection to where it was heading. Otherwise the selection is the
   *  reader's, and the address follows it. The column's own pick is the row its one rule
   *  answers (`columnDefaultRow`), which `columnPick` reads too, to draw that row a commit
   *  sooner. */
  const settleBesideList = (): void => {
    // A list that holds nothing - still loading, failed, or genuinely empty - answers no
    // address: `?item=` is left unread until there are rows to read it against. A selected row
    // that went with the rest - the last row dismissed, or taken away by the server, so that no
    // candidate is that row any more - leaves the selection and the address, unless the column
    // keeps its question for the reader's answer. A row the typed text or the filter fields only
    // hide is still a candidate: it stays selected and named in the address, so taking that
    // narrowing off brings the reader back to the item they were reading.
    if (listedRows.current.length === 0) {
      if (
        selectedId !== undefined &&
        paneSubject.current?.kept !== true &&
        !candidates.some((row) => rowId(row) === selectedId)
      ) {
        select(undefined);
      }
      return;
    }
    const visible = presented.current;
    const address = readAddress(visible);
    if (address === "listed") return;
    // Back onto an entry that names no row - the one a row opened below the column's width was
    // pushed over - is the reader's own way back: the column takes its first row by itself,
    // rather than writing back the row the Back left.
    const pick = columnDefaultRow(listedRows.current, visible, filter.item, shownItem.current);
    if (
      address === "unlisted" &&
      filter.item === undefined &&
      historyEntry.navigationType === "POP" &&
      pick !== undefined
    ) {
      select(pick, "column-default");
      return;
    }
    if (shown(visible, selectedId)) {
      if (selectedId !== filter.item) select(selectedId);
      return;
    }
    // A question the column is keeping for the reader's unsent answer keeps the selection with
    // it: the row has gone, the question has not, and only their next pick ends that.
    if (paneSubject.current?.kept === true) return;
    // The row the selection was on has left the bands - the reader deferred it, the server took
    // it away - so the selection goes where that row was heading, a pick of the column's own
    // staying its own, and with nowhere to go to the first row the reader can see.
    const next = nextAfterSelected();
    if (shown(visible, next)) {
      select(next, entry.inboxDefaultPick === true ? "column-default" : "replace");
      return;
    }
    select(pick, "column-default");
  };

  /** Below the column's width the address is the selection: no `?item=` is the list, and a row
   *  the column picked by itself is not open either. An open row the reader's own write takes
   *  out of the list hands the view to where it was heading; one that leaves on its own brings
   *  the list back at its place, saying so; with nowhere to go the view gives way to the list. */
  const settleReadingView = (): void => {
    // An address that names no row is the list with nothing open, whatever was open before: the
    // browser's Back, or the reading view's own Inbox control. Read before the rows are, since
    // an empty list is still a list to come back to.
    if (filter.item === undefined) {
      shownItem.current = undefined;
      if (selectedId !== undefined) setSelectedId(undefined);
      return;
    }
    if (entry.inboxDefaultPick === true) {
      leaveView();
      return;
    }
    // Before the Inbox's read has landed there are no rows to read `?item=` against, so it is
    // left unread. Once the list has answered and holds nothing, the row the address names
    // cannot be shown: the view gives way to the list - saying so when the row left on its own -
    // unless it is keeping a question for an unsent answer.
    if (listedRows.current.length === 0) {
      if (listAnswered.current && paneSubject.current?.kept !== true) {
        if (selectedId !== undefined && !leftByReader(selectedId)) onOpenRowLeft(selectedId);
        leaveView();
      }
      return;
    }
    const visible = presented.current;
    if (readAddress(visible) === "listed") return;
    if (shown(visible, selectedId)) {
      if (selectedId !== filter.item) select(selectedId);
      return;
    }
    if (paneSubject.current?.kept === true) return;
    const next = nextAfterSelected();
    // The list is hidden behind the view, so a row that left on its own is not swapped for one
    // the reader never opened: the list comes back at that place, and says the row left.
    if (selectedId !== undefined && !leftByReader(selectedId)) {
      returnTo.current = shown(visible, next) ? next : undefined;
      onOpenRowLeft(selectedId);
      leaveView();
      return;
    }
    if (shown(visible, next)) {
      select(next);
      return;
    }
    leaveView();
  };

  // What the selection is, settled after each commit against the rows this list holds, by the
  // rule of the width the Inbox is at: one or the other, chosen once. Not before every row the
  // list will draw has arrived (`rowsReady`): the address, a reload's or a link's, is read once.
  //
  // On the layout lane, so that the selection a commit hands on is drawn in the same task as that
  // commit. The commit that takes the selected row off the list draws no column, and takes away
  // whatever in the column held the focus; the next row's column is then drawn in the same task,
  // and the Inbox hands the focus to the new column's own focus stop in that commit (`Inbox.tsx`).
  useLayoutEffect(() => {
    if (!pane || !rowsReady) {
      return;
    }
    // A back step `leaveView` started is under way: the address still names the row it is
    // leaving, and is read again once the step lands.
    if (leaving.current !== undefined) {
      if (leaving.current === historyEntry.key) return;
      leaving.current = undefined;
    }
    if (columns) settleBesideList();
    else settleReadingView();
  });

  // The selected row is kept on screen as the reader walks the list: the column beside it shows
  // the row they cannot see otherwise. Below the column's width the reading view stands in the
  // list's place, so there is no list to keep it in. The move is the page placing what it draws,
  // so it goes through the one call that records it (`placeInView`,
  // `features/doc/readers-place.ts`), which measures what the browser's own
  // `scrollIntoView({ block: "nearest" })` would do and writes it through `moveTheBox`: the
  // browser's own call tells nobody, and a landing correction watching the same box would read
  // it as the reader taking the list over (`refocus-when-settled.ts`).
  useEffect(() => {
    if (!columns || selectedId === undefined) {
      return;
    }
    const row = selectedRow();
    if (row !== null) {
      placeInView(row, { block: "nearest" });
    }
  }, [columns, selectedId, selectedRow]);

  // Below the column's width, the commit that closes a row's reading view brings the list back
  // at that row: it takes the focus, so the keys walk on from it, and is scrolled to the middle
  // of the screen. A layout effect, so the row is placed in the commit that shows the list
  // again rather than one frame after the list painted at its top. Only a row a reading view was
  // drawn for is remembered: the column's own row, dropped as the window narrows, never had
  // one, so the focus stays where the reader has it - in the search box, say. The scroll is the
  // page placing what it draws, so it goes through `placeInView` as the walk's does above.
  const lastSelected = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    const left = lastSelected.current;
    lastSelected.current = columns ? undefined : openId;
    if (!pane || columns || left === undefined || selectedId !== undefined) {
      return;
    }
    const back = returnTo.current;
    returnTo.current = undefined;
    const row = rowElement(left) ?? (back === undefined ? null : rowElement(back));
    if (row === null) {
      return;
    }
    row.focus({ preventScroll: true });
    placeInView(row, { block: "center" });
  });

  return {
    close: leaveView,
    id: openId,
    landed: selectedId === undefined || selectedId === landedOn.current,
    neighbour,
    nextAfterSelected,
    open: (id) => select(id, columns ? "replace" : "push"),
    // Below the column's width, nothing selected is the way back to the list.
    select: (id) => (id === undefined && !columns ? leaveView() : select(id)),
    selectedNow,
    selectedRow,
    showing,
    step,
  };
}

/** Whether the reader can see the row with this id among `visible`. */
function shown(visible: readonly PlacedRow[], id: string | undefined): boolean {
  return visible.some((placed) => rowId(placed.row) === id);
}

/** The row the address names, as the column reads it: `item`, where the list has not answered
 *  that address yet (`answered` is the `?item=` it answered last) and `listed`, every row it
 *  holds, holds a row with that id; else undefined. */
function addressedRow(
  listed: readonly Pick<PlacedRow, "row">[],
  item: string | undefined,
  answered: string | undefined
): string | undefined {
  return item !== answered && listed.some((placed) => rowId(placed.row) === item)
    ? item
    : undefined;
}

/** The row the column selects by itself where nothing is selected: the row the address names
 *  (`addressedRow`), else the first row the reader can see among `visible`, else none. The row
 *  the column draws before it is selected (`columnPick`) is this. The settling effect
 *  (`settleBesideList`) selects the same row: the addressed one through `readAddress`, which
 *  reads `addressedRow`, and otherwise this, read once `readAddress` has recorded the address,
 *  when it answers the first row the reader can see. The row the landing names for the Inbox to
 *  open (`inbox_pick.go`) is held to the one this selects as the page lands by one table
 *  (`inbox-open-row.test.ts`). */
function columnDefaultRow(
  listed: readonly Pick<PlacedRow, "row">[],
  visible: readonly Pick<PlacedRow, "row">[],
  item: string | undefined,
  answered: string | undefined
): string | undefined {
  return (
    addressedRow(listed, item, answered) ??
    (visible[0] === undefined ? undefined : rowId(visible[0].row))
  );
}
