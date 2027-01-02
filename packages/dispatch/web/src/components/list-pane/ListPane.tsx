import { useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import type { AskAnswered } from "../../features/ask-body/ask-writes";
import type { DismissedWindowHandle } from "../../features/inbox/dismissed-window";
import {
  type InboxOpenSelection,
  useInboxOpenTiming,
} from "../../features/inbox/inbox-open-timing";
import type { InboxRoute } from "../../features/inbox/inbox-route";
import { ROW_ATTRIBUTE, ROW_SELECTOR } from "../../features/inbox/inbox-row";
import type { InboxDismissRow } from "../../features/inbox/useInboxDismiss";
import { type KeyBinding, type KeymapScope, useKeymap } from "../../features/shell/keymap";
import { ViewportAnchor } from "../../features/shell/ViewportAnchor";
import { landMarkedControl, type MarkedPlace, useLastMarkedPlace } from "../SelectionBar";
import {
  type DrawnRecord,
  DrawnRecordCommit,
  type DrawnRecords,
  type DrawnTakes,
  useDrawnRecord,
} from "./drawn-records";
import { holdRows } from "./hold-rows";
import { changeEndAfterKeep } from "./keep-start";
import { ListPaneFrame } from "./ListPaneFrame";
import { withPastRead } from "./own-marks";
import { type OwnSendFace, type OwnSendHold, useInboxOwnSend } from "./own-send-landing";
import { type PaneHand, PaneHands } from "./pane-hand";
import { type ListAddress, type PaneSelection, usePaneSelection } from "./pane-selection";
import { PANE_SCROLLER_SELECTOR, type ReadingViewTarget } from "./ReadingView";
import type { RowPaneKeys } from "./row-pane-keys";
import type { ListRow, PlacedRow } from "./selection-place";
import { useInboxHandOff } from "./useInboxHandOff";
import { type InboxMode, useInboxLayout, usePhoneItem } from "./useInboxLayout";
import { focusedRow, type PhoneBarFocus, rowAround, useListFocus } from "./useListFocus";
import { type RowFacts, useListKeys } from "./useListKeys";
import { useListOpening } from "./useListOpening";

/** The checkbox a row draws for its mark (`MarkCheckbox`), the one checkbox every row has. */
const MARK_SELECTOR = '[role="checkbox"]';

const NO_LANDING: MarkedPlace = { land: () => false, rows: () => [] };

const NOTHING: ReadonlySet<string> = new Set();

export interface PageActs<Row extends ListRow> {
  readonly barSnoozing: ReadonlySet<string>;
  readonly changeUnderWay: (row: Row) => boolean;
  /** Whether the reader's own write took the row with this id out of the list, read with the
   *  marks of their writes (`writtenHere`) the caller passes: in render, the last commit's. */
  readonly leftByReader: (id: string, writtenHere: ReadonlyMap<string, number | null>) => boolean;
  /** Whether a reply the reader is writing keeps this row, read with what their own sends say
   *  (`own`) and where their hand is at this render (`PaneHand`). */
  readonly replyUnderWay: (
    row: Row,
    own: Pick<OwnSendFace<Row>, "askSendRefused">,
    hand: PaneHand
  ) => boolean;
  readonly snoozeRefused: (id: string) => boolean;
  readonly snoozing: ReadonlySet<string>;
  readonly takenByReader: (id: string) => boolean;
  readonly writeStillTakes: (id: string) => boolean;
}

export interface ListMarks {
  readonly bar: RefObject<HTMLElement | null>;
  readonly lastMarked: () => string | null;
  readonly leaving: (id: string) => boolean;
  readonly picker: string;
  readonly pressRefused: () => boolean;
  readonly shown: boolean;
}

export interface ListSearch {
  readonly available: () => boolean;
  readonly field: RefObject<HTMLInputElement | null>;
  readonly open: () => void;
  readonly searching: boolean;
  readonly setSearching: (open: boolean) => void;
}

export interface HoldInput<Row extends ListRow> {
  readonly askWriteOut: (id: string, own: Pick<OwnSendFace<Row>, "leaving">) => boolean;
  readonly bands: readonly { readonly key: string; readonly rows: readonly Row[] }[];
  readonly done: boolean;
  readonly filter: InboxRoute;
  readonly groupBy: NonNullable<InboxRoute["group"]>;
  readonly leavingNow: (id: string) => boolean;
  readonly repliesOut: ReadonlySet<string>;
  /** Whether the reader's Assign to me or hand-on landed, read with the takes (`DrawnTakes`)
   *  the caller passes: in render, the last commit's. */
  readonly takeLanded: (id: string, takes: DrawnTakes) => boolean;
  readonly words: readonly string[];
}

export interface Placement<Row extends ListRow, Bands> {
  readonly bands: Bands;
  readonly drawn: readonly PlacedRow<Row>[];
  readonly listed: readonly PlacedRow<Row>[];
  /** What this render draws, which its commit writes into the list's record (`drawn`). */
  readonly record: Partial<DrawnRecord<Row>>;
}

export type RowWindow = DismissedWindowHandle;

export interface UndrawnRows {
  readonly indexOf: (id: string) => number;
  readonly window: RefObject<RowWindow | null>;
  readonly windowed: boolean;
}

export interface ListViewport {
  readonly arriving?: (id: string) => boolean;
  readonly leaving: (id: string) => boolean;
}

export type ListKeys = RowPaneKeys & {
  readonly all: readonly KeyBinding[];
  readonly openOption: KeyBinding;
};

export type {
  ListAddress,
  ListRow,
  OwnSendFace,
  OwnSendHold,
  PhoneBarFocus,
  PlacedRow,
  ReadingViewTarget,
  RowFacts,
};

/** What the list hands the page both in render and in its effects and handlers. */
export interface ListPaneShared<Row extends ListRow> extends PaneSelection<Row> {
  readonly armPaneKey: () => void;
  readonly armPhoneBarKey: () => void;
  readonly backApplies: () => boolean;
  readonly cardHand: () => HTMLElement | null;
  readonly cardScope: KeymapScope;
  readonly columns: boolean;
  readonly dismissThread: (named: InboxDismissRow, keyTarget?: EventTarget | null) => void;
  /** What the list drew at its last commit, as this render reads it. */
  readonly drawnBefore: DrawnRecord<Row>;
  readonly focusInList: () => boolean;
  readonly focusInPane: () => boolean;
  readonly focusedRow: () => HTMLElement | null;
  readonly hand: () => HTMLElement | null;
  readonly handRow: () => Row | undefined;
  readonly inHand: (selector: string) => HTMLElement | null;
  readonly keys: () => ListKeys;
  readonly keysOnShownRow: boolean;
  readonly listedRow: (id: string | null) => HTMLElement | null;
  readonly listWidth: number;
  readonly mode: InboxMode;
  readonly move: (
    delta: 1 | -1,
    event: Event,
    onFocus?: (id: string) => void,
    deferPane?: boolean
  ) => void;
  readonly openFocused: (target?: ReadingViewTarget, event?: Event) => void;
  readonly openRow: (id: string, event?: Event, target?: ReadingViewTarget) => void;
  readonly openTiming: RefObject<InboxOpenSelection | undefined>;
  readonly own: OwnSendHold<Row>;
  /** What the reader's own sends say of a row as this render draws the list, for render; `own`
   *  says it as it is now, for effects and handlers. */
  readonly ownDrawn: OwnSendFace<Row>;
  readonly phoneBarFocus: RefObject<PhoneBarFocus | null>;
  readonly phonePage: boolean;
  readonly phoneReading: boolean;
  readonly readingRow: string | undefined;
  readonly refs: {
    readonly list: RefObject<HTMLElement | null>;
    readonly listScroller: RefObject<HTMLElement | null>;
    readonly pane: RefObject<HTMLDivElement | null>;
    readonly region: RefObject<HTMLElement | null>;
  };
  readonly release: () => void;
  readonly rowAround: (node: Element | null) => HTMLElement | null;
  readonly tightHead: boolean;
}

/** The list as its effects and handlers read it, from the page's handle (`handleRef`): what it
 *  shares with render, and the reads of the page's nodes that only an effect or a handler makes. */
export interface ListPaneState<Row extends ListRow> extends ListPaneShared<Row> {
  readonly answered: AskAnswered;
  readonly listedIds: () => string[];
  readonly ownStop: () => HTMLElement | null;
  readonly paneScroller: () => HTMLElement | null;
  readonly readingView: (id: string) => HTMLElement | null;
  readonly rows: () => HTMLElement[];
}

/** The list as a render of the page draws it: what it shares with the handle, and what this
 *  render holds and shows - the rows kept for the reader, the landing of the bar, the row the
 *  column or the reading view shows (`subject`) and the list's anchor. */
export interface ListPaneView<Row extends ListRow> extends ListPaneShared<Row> {
  readonly cardsLeft: ReadonlySet<string> | undefined;
  readonly handHeld: PlacedRow<Row> | undefined;
  readonly held: readonly PlacedRow<Row>[];
  readonly keptBands: ReadonlySet<string>;
  readonly landAtPlace: MarkedPlace;
  readonly layout: string | undefined;
  readonly listQuery: string | undefined;
  readonly replying: ReadonlySet<string>;
  readonly subject: Row | undefined;
  // biome-ignore lint/plugin/free-element-prop: the list's anchor, which ListPane draws around the rows the page gives it
  readonly viewportAnchor: (children: ReactNode) => ReactNode;
}

export interface ListPaneProps<Row extends ListRow, Bands> {
  // biome-ignore lint/plugin/free-element-prop: the content above the list, which the page draws from the handle after ListPane's hooks
  readonly aboveList?: (list: ListPaneView<Row>) => ReactNode;
  readonly acts: PageActs<Row>;
  readonly address: ListAddress;
  readonly afterSettle: (list: ListPaneState<Row>) => void;
  // biome-ignore lint/plugin/free-element-prop: the page's providers, which wrap the frame ListPane draws
  readonly around?: (list: ListPaneView<Row>, frame: ReactNode) => ReactNode;
  // biome-ignore lint/plugin/free-element-prop: the selection bar, which the page draws from its marks and the handle
  readonly bar?: (list: ListPaneView<Row>) => ReactNode;
  /** What the page does at each commit before the list's own layout effects. */
  readonly beforeSettle: () => void;
  readonly candidates: readonly Row[];
  readonly composing: boolean;
  readonly dismissRows: (rows: readonly InboxDismissRow[]) => void;
  readonly documentAddress: (row: Row) => string | undefined;
  /** The record of what the list drew at each commit: written by the commit, read back by the
   *  next render, and by effects and handlers after it. */
  readonly drawn: DrawnRecords<Row>;
  readonly facts: (row: Row) => RowFacts;
  readonly handleRef: RefObject<ListPaneState<Row> | null>;
  readonly idOf: (row: Row) => string;
  // biome-ignore lint/plugin/free-element-prop: the head line, which the page draws from its controls and the handle
  readonly head?: (list: ListPaneView<Row>) => ReactNode;
  readonly hold: HoldInput<Row>;
  readonly itemControlsHosts: {
    readonly column: HTMLSpanElement | null;
    readonly phone: HTMLSpanElement | null;
  };
  readonly keymapScope: KeymapScope;
  readonly keys: (list: ListPaneState<Row>) => readonly KeyBinding[];
  // biome-ignore lint/plugin/free-element-prop: the list column, which the page draws from its placed rows and the handle
  readonly list?: (list: ListPaneView<Row>, placed: Placement<Row, Bands>) => ReactNode;
  readonly marks: ListMarks;
  // biome-ignore lint/plugin/free-element-prop: the notices under the list, which the page draws from the handle
  readonly notices?: (list: ListPaneView<Row>) => ReactNode;
  readonly onOpen: () => void;
  readonly onOpenRowLeft: (id: string) => void;
  readonly openFoldedBand: (group: string) => void;
  readonly ownPage: (list: ListPaneState<Row>) => string | undefined;
  // biome-ignore lint/plugin/free-element-prop: the reading pane or view, which the page draws for the row the handle shows
  readonly pane?: (list: ListPaneView<Row>) => ReactNode;
  readonly paneClassName?: string;
  readonly place?: (list: ListPaneView<Row>) => Placement<Row, Bands>;
  readonly readsAdopted: boolean;
  readonly ready: boolean;
  readonly refs: {
    readonly list: RefObject<HTMLElement | null>;
    readonly listScroller: RefObject<HTMLElement | null>;
  };
  readonly rowsById: ReadonlyMap<string, Row>;
  readonly scroller: RefObject<HTMLElement | null> | undefined;
  readonly search: ListSearch;
  readonly split: boolean;
  readonly stillListed: (id: string) => boolean;
  readonly undrawn: UndrawnRows;
  /** The reasons the list's anchor reads, asked with what the reader's own sends say now. */
  readonly viewport: (own: Pick<OwnSendFace<Row>, "leaving">) => ListViewport;
  // biome-ignore lint/plugin/free-element-prop: what the page shows while its reads are loading or failed, in the list's place
  readonly waiting?: ReactNode;
}

export function ListPane<Row extends ListRow, Bands = undefined>({
  aboveList,
  acts,
  address,
  afterSettle,
  around,
  bar,
  beforeSettle,
  candidates,
  composing,
  dismissRows,
  documentAddress,
  drawn,
  facts,
  handle,
  idOf,
  head,
  hold,
  itemControlsHosts,
  keymapScope,
  keys: pageKeys,
  list: listContent,
  marks,
  notices,
  onOpen,
  onOpenRowLeft,
  openFoldedBand,
  ownPage,
  pane: paneContent,
  paneClassName,
  place,
  readsAdopted,
  ready,
  refs,
  rowsById,
  scroller,
  search,
  split,
  stillListed,
  undrawn,
  viewport: pageViewport,
  waiting,
}: ListPaneProps<Row, Bands>): ReactNode {
  const { list: listRef, listScroller } = refs;
  const drawnBefore = useDrawnRecord(drawn);
  // Where the reader's hand is on the page as this render reads it: the row under their focus or
  // pointer, and the focus, typing and press in the reading pane (`PaneHands`).
  const [hands] = useState(() => new PaneHands());
  const paneHand = useSyncExternalStore(hands.subscribe, hands.read, hands.read);
  /** The rows the list drew at the commit under way, or at the last one, for its effects and
   *  handlers. */
  const presented = (): readonly PlacedRow<Row>[] => drawn.committed().presented;
  const queryClient = useQueryClient();
  const { columns, listWidth, phonePage, setListWidth, tightHead } = useInboxLayout(split);
  /** This list's own part of the page, with its rows and the reading view: the bar's hand-off
   *  looks for its target here (`usePaneSelection`'s `region`), so the drawer's list never
   *  reaches into the page under it, and the Inbox's own hand-off owns the focus lost in it
   *  (`useInboxHandOff`). */
  const regionRef = useRef<HTMLElement>(null);
  /** The reading column, where `h`, `o`, `y`, Enter and `1`-`9` act while it is on. Written by
   *  `holdPane` below rather than handed to the wrapper, so the column's unmount is seen. */
  const paneRef = useRef<HTMLDivElement | null>(null);
  /** The column's scroller, the focus stop `l` moves the reader into, or null where no column
   *  is rendered. */
  const paneScroller = () =>
    paneRef.current?.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR) ?? null;
  /** The control of the phone's bars that holds the focus, noted by the document's `focusin`
   *  (`followFocus`): one of the reading strip's (`PHONE_READING_STRIP`), one of the list's own
   *  bar's (`PhoneInboxBar`), or an item control the selection bar holds in the strip's place
   *  (`PHONE_ITEM_CONTROLS`). It keeps whether that control stood in the selection bar, the bar or
   *  strip it stood in (`place`), the row the reading view showed, and which item control it is:
   *  what the phone's hand-off between its bars (after the column's own, below `paneScroller`)
   *  reads once the selection bar's coming or going has taken that control away, or hidden it,
   *  with no focus event. That hand-off moves the focus only where the coming or going is the
   *  reader's own act - a press or a key of theirs made in this Inbox is still armed
   *  (`pressMadeIn`) - and leaves the focus on the body after any other, since a refetch or
   *  another session's change can empty the selection under a reader who pressed nothing. */
  const phoneBarFocus = useRef<PhoneBarFocus | null>(null);
  // The row the reader's hand is on (focus or pointer), read from the page (`paneHand`). When
  // the server has dropped it (answered or resolved elsewhere) or handed its turn the other way
  // (their own ask-back, an agent's note or reply), it is kept - `held` - where the reader last
  // saw it, until their focus or pointer leaves it; `release` re-renders so the row is chosen
  // afresh without it and takes its new place then.
  const [, setReleased] = useState(0);
  const release = useCallback(() => setReleased((count) => count + 1), []);
  const rows = () => [...(listRef.current?.querySelectorAll<HTMLElement>(ROW_SELECTOR) ?? [])];
  const { indexOf: undrawnIndex, window: rowWindow, windowed } = undrawn;
  const drawUndrawnRow = useCallback(
    (id: string, land: (row: HTMLElement) => void): (() => void) => {
      const index = undrawnIndex(id);
      return index === -1
        ? () => undefined
        : (rowWindow.current?.drawRow(id, index, land) ?? (() => undefined));
    },
    [rowWindow, undrawnIndex]
  );
  useLayoutEffect(() => beforeSettle(list));
  /** Whether the reader's own answer to the row with this id has landed: their own send or a
   *  decline (`ownSend.landed`), or an approval's Request changes, which the Inbox hands on at
   *  the write's answer (`ownSend.reviewLanded`). What tells the column's hand-off that the item
   *  in the pane went with that answer (`useInboxHandOff`). */
  const answerRecorded = (id: string): boolean => ownSend.landed(id) || ownSend.reviewLanded(id);
  /** Whether an act of the reader's took the row with this id, read with what their own sends say
   *  under `own`. */
  const leftUnder = (
    own: OwnSendFace<Row>,
    writtenHere: ReadonlyMap<string, number | null>,
    id: string
  ): boolean =>
    acts.leftByReader(id, writtenHere) ||
    (own.landed(id) && own.tookRow(id)) ||
    own.reviewLanded(id);
  const leftByReader = (id: string): boolean =>
    leftUnder(ownSend, drawn.committed().writtenHere, id);
  const takenByReader = (id: string): boolean =>
    ownSend.tookRow(id) || acts.takenByReader(id) || ownSend.reviewLanded(id);
  /** Whether the reader's act took the row with this id: a write of theirs took it
   *  (`takenByReader`) or may have, under a press still theirs (`writeStillTakes`), or the column
   *  kept it past the list for a change of its ask's answer, keeps it no longer, and their own act
   *  ended that change under a press made after the keep began (`changeEndAfterKeep`, the rule
   *  the landing on Change answer reads too). The start of the keep (`keepBegun`) is read only
   *  once the column no longer shows the row. A press of theirs that was live before the keep
   *  began - a Save another tab's read overtook - takes nothing when its write ends the change:
   *  the row left by that other write.
   *  The one cause every hand-off of the Inbox accepts for a removal, and what the reading view
   *  reads to hand the view on (`usePaneSelection`). The selection is read only after it is drawn:
   *  the hand-offs and the settling run after the commit. */
  const readerTook = (id: string): boolean => {
    if (takenByReader(id)) return true;
    if (acts.writeStillTakes(id)) return true;
    if (paneSelection.retainedRow(id) !== undefined) return false;
    const begun = paneSelection.keepBegun(id);
    if (begun?.askId === undefined) return false;
    return changeEndAfterKeep(begun, begun.askId) !== null;
  };
  const paneSelection: PaneSelection<Row> = usePaneSelection({
    address,
    idOf,
    answerRecorded,
    bulkSnoozing: acts.barSnoozing,
    candidates,
    changeUnderWay: acts.changeUnderWay,
    columns,
    drawUndrawnRow,
    focusUndrawnRow: (id) => {
      const window = rowWindow.current;
      if (window === null) return false;
      const index = undrawnIndex(id);
      if (index === -1) return false;
      window.focusRow(id, index, "center");
      return true;
    },
    leftByReader,
    readerTook,
    listRef,
    onOpenRowLeft,
    openFoldedBand,
    // The selection calls these from its effect or from `showing` below, after both hooks run.
    ownSendLanded: (id) => ownSend.landed(id),
    pane: split,
    presented,
    region: regionRef,
    replyUnderWay: (row) => acts.replyUnderWay(row, ownSend.drawn, paneHand),
    rowsReady: ready,
    snoozeRefused: acts.snoozeRefused,
    snoozing: acts.snoozing,
  });
  const ownSend: OwnSendHold<Row> = useInboxOwnSend({
    drawn: drawnBefore.own,
    idOf,
    inInbox: stillListed,
    presented,
    readsAdopted,
    records: drawn,
    release,
    retained: paneSelection.retained,
    shownId: split ? paneSelection.paneId : undefined,
    threads: candidates.filter((row) => row.kind !== "ask"),
    // The page's own stop as it draws it when a form asks for it (`InboxOwnSend.viewStop`).
    viewStop: () => {
      const stop = paneScroller();
      return stop === null ? listScroller.current : columns ? null : stop;
    },
  });
  useEffect(() => {
    ownSend.afterSelection();
  });
  const { answerFocusBefore, keysOnShownRow, landOnRow, mode, phoneReading, searchFocusBefore } =
    useListOpening({
      bulkBarRef: marks.bar,
      bulkBarShown: marks.shown,
      columns,
      onOpen,
      paneRef,
      paneScroller,
      paneSelection,
      phonePage,
      phoneSearching: search.searching,
      searchRef: search.field,
      setPhoneSearching: search.setSearching,
    });
  const { slot: openTiming, start: startOpenTiming } = useInboxOpenTiming(
    paneSelection.paneId,
    paneRef
  );
  const openRow = (id: string, event?: Event, target?: ReadingViewTarget) => {
    startOpenTiming(id, event);
    landOnRow(id, target);
  };
  /** Below 1280 px with no row open, the pick of the focused row, landing on `target` in its
   *  reading view: what Enter, `1`-`9`, `y` and `h` do there. */
  const openFocused = (target?: ReadingViewTarget, event?: Event) => {
    const id = focusedRow()?.dataset.inboxRow;
    if (id !== undefined) openRow(id, event, target);
  };
  // The reader's own Send waits for the server's read, and the selection's own settling hands it
  // on when the row goes (`ownSend`). A decline, an approval's Approve, and an approval's Request
  // changes hand it on here at the write's answer, and only while it is still the selected
  // question: the list keeps the row where the reader saw it until the server decides their
  // answer (`heldRow`), but a selection that moved on meanwhile - a row they walked off - must
  // not be pulled back off the row it moved to. A Request changes names its row as reviewed
  // (`ownSend.reviewLanded`), which is the mark its removal is read against; no own Send's mark
  // is made for it, so the hand-off lands here rather than wait for that read.
  const recordAnswered: AskAnswered = (id) => {
    if (!ownSend.reviewLanded(id)) ownSend.markOtherAnswer(id);
    if (keysOnShownRow && paneSelection.selectedNow.current === id) {
      paneSelection.select(paneSelection.nextAfterSelected());
    }
  };
  const answerDrawn = useRef(recordAnswered);
  useLayoutEffect(() => {
    answerDrawn.current = recordAnswered;
  });
  const answered: AskAnswered = useCallback((id) => answerDrawn.current(id), []);
  const { noteFocus, dismissThread, pressHandlers } = useInboxHandOff({
    byId: rowsById,
    dismissRows,
    inboxRef: regionRef,
    answerRecorded,
    listScroller,
    mode,
    ownSendLeaving: (id) => ownSend.leaving(id),
    paneRef,
    paneScroller,
    paneSelection,
    rowFocusPending: () => rowWindow.current?.focusTarget() !== undefined,
    rows,
    readerTook,
  });
  const {
    armPaneKey,
    armPhoneBarKey,
    focusInList,
    focusInPane,
    forgetPaneReturn,
    hand,
    handRow,
    holdPane,
    inHand,
    listedRow,
    move,
    paneIsBehind,
    paneReturn,
    paneWayBack,
    rowFocus,
    rowFocusPlace,
  } = useListFocus({
    idOf,
    bulkBarRef: marks.bar,
    byId: rowsById,
    columns,
    composing,
    dismissedRowIndex: undrawnIndex,
    dismissedWindow: rowWindow,
    done: windowed,
    keysOnShownRow,
    listRef,
    listScroller,
    mode,
    ownSend,
    paneAt: hands.paneAt,
    paneRef,
    paneScroller,
    paneSelection,
    phoneBarFocus,
    presented,
    queryClient,
    readerTook,
    regionRef,
    rows,
    startOpenTiming,
    tightHead,
  });
  const { backApplies, cardHand, cardScope, keys, listKeys } = useListKeys({
    BULK_PICKER_SELECTOR: marks.picker,
    bulkBarShown: marks.shown,
    composing,
    documentAddress,
    done: windowed,
    facts,
    focusInList,
    focusInPane,
    hand,
    handRow,
    inHand,
    keymapScope,
    keysOnShownRow,
    landOnRow,
    listRef,
    mode,
    move,
    openFocused,
    openPhoneSearch: search.open,
    ownPage: () => ownPage(list),
    paneIsBehind,
    paneRef,
    paneReturn,
    paneScroller,
    paneSelection,
    paneWayBack,
    phonePage,
    rowFocus,
    rowFocusPlace,
    rows,
    scroller,
    searchAvailable: search.available,
    searchRef: search.field,
  });
  // Below 1280 px with a row open, the page draws that row's reading view in the list's place and
  // hides the list (`page`'s `readingView`), and a focus put in the hidden list falls to the
  // page's body. So there the hand-off reads the open row alone, as the pane selection names it
  // rather than as the page draws it: the commit that takes the open row off the list draws the
  // list for that one commit, before the selection is handed on to the next row, whose view hides
  // the list again in the commit after it. The open row is the one row; the view draws no mark of
  // its own (`ReadingView`, `PhoneReadingView`: `x` marks the row there), so that row has no mark
  // to land on; the view itself is that row for where the focus stands (`MarkedList`'s `row`),
  // since it carries no row marker; and the view's scroller is the list's own stop. The open row
  // is named as leaving only where a press of the reader's names it, as every row is
  // (`leavingNow`), and that name stands until the selection is handed on from it
  // (`openRowTaken`), so a landing the bar's press owes waits for the next row's view and lands on
  // its scroller.
  /** The row open in the reading view, by id, while the view stands in the list's place (`mode`
   *  is `reading`), else undefined. */
  const barOpenRow = mode === "reading" ? paneSelection.id : undefined;
  /** The reading view while it is drawn for the open row `id`, else null. */
  const barReadingView = (id: string): HTMLElement | null => {
    const view = paneRef.current;
    return id === barOpenRow && view?.dataset.inboxReadingRow === id ? view : null;
  };
  /** The list's own stop for the bar's hand-off: the reading view's scroller while a row is open
   *  in it, else the list column. */
  const barStop = (): HTMLElement | null =>
    barOpenRow === undefined ? listScroller.current : paneScroller();
  /** The listed row IDs: in Dismissed every loaded presented row, including rows its window has
   *  not drawn, as its selection covers them; otherwise the DOM's drawn rows. Both the dismissal
   *  names and the bar's order read this list. */
  const listedRowIds = (): string[] =>
    windowed
      ? presented().map(({ row }) => idOf(row))
      : rows().map((row) => row.dataset.inboxRow ?? "");
  const list: ListPaneState<Row> = {
    ...paneSelection,
    answered,
    armPaneKey,
    armPhoneBarKey,
    backApplies,
    cardHand,
    cardScope,
    cardsLeft: undefined,
    columns,
    dismissThread,
    drawnBefore,
    focusInList,
    focusInPane,
    focusedRow,
    hand,
    handHeld: undefined,
    handRow,
    held: [],
    inHand,
    keptBands: NOTHING,
    keys: () => {
      const rowKeys = keys();
      return {
        ...rowKeys,
        all: [
          rowKeys.next,
          rowKeys.previous,
          rowKeys.arrows,
          ...rowKeys.scroll,
          rowKeys.openRow,
          rowKeys.openOption,
          rowKeys.reply,
          rowKeys.open,
          rowKeys.copyRef,
          rowKeys.back,
          rowKeys.leaveReading,
          rowKeys.readPane,
          rowKeys.search,
          rowKeys.leaveSearch,
        ],
      };
    },
    keysOnShownRow,
    landAtPlace: NO_LANDING,
    layout: undefined,
    listedIds: listedRowIds,
    listedRow,
    listQuery: undefined,
    listWidth,
    mode,
    move,
    openFocused,
    openRow,
    openTiming,
    own: ownSend,
    ownDrawn: ownSend.drawn,
    ownStop: barStop,
    paneScroller,
    phoneBarFocus,
    phonePage,
    phoneReading,
    readingRow: barOpenRow,
    readingView: barReadingView,
    refs: { list: listRef, listScroller, pane: paneRef, region: regionRef },
    release,
    replying: NOTHING,
    rowAround,
    rows,
    subject: undefined,
    tightHead,
    viewportAnchor: (children) => {
      const reasons = pageViewport(list);
      return (
        <ViewportAnchor
          arriving={reasons.arriving}
          className="space-y-4"
          group="data-inbox-section"
          item={ROW_ATTRIBUTE}
          leaving={(id) =>
            reasons.leaving(id) ||
            ownSend.reviewLanded(id) ||
            ownSend.leaving(id) ||
            list.replying.has(id)
          }
          ref={hands.anchorAt}
          rootRef={listRef}
          scroller={mode === "columns" ? listScroller : scroller}
        >
          {children}
        </ViewportAnchor>
      );
    },
  };
  useKeymap(keymapScope, () => listKeys(pageKeys(list)));
  useLayoutEffect(() => afterSettle(list));
  /** In the Dismissed view, which draws a window of its loaded rows, has the window draw the loaded
   *  row `id` and lands on its mark once drawn (`MarkedList`'s `drawRow`): shown whole at its
   *  nearest edge, with no scroll of the engine's own, as the hand-off lands a drawn mark. */
  const drawDismissedRow = (id: string, onLand?: (mark: HTMLElement) => void): (() => void) =>
    drawUndrawnRow(id, (row) => {
      const mark = row.querySelector<HTMLElement>(MARK_SELECTOR);
      if (mark !== null && landMarkedControl(mark, marks.bar.current)) onLand?.(mark);
    });
  list.landAtPlace = useLastMarkedPlace({
    // The Inbox's own bar, the one that covers its list for a landing: never the project List's,
    // which the document draws under the drawer while List rows are marked.
    bar: () => marks.bar.current,
    // A listed row's mark is its own checkbox. The reading view draws none, so the open row there
    // has no mark, and the landing is the view's scroller (`barStop`): the first checkbox in the
    // view would be one of the question's own options.
    control: (id) =>
      barOpenRow === undefined
        ? (listedRow(id)?.querySelector<HTMLElement>(MARK_SELECTOR) ?? null)
        : null,
    // Below the column's width with a row open, the window is not the list the reader sees: the
    // reading view stands in its place, and its one row has no mark to land on.
    drawRow: barOpenRow === undefined && windowed ? drawDismissedRow : undefined,
    lastMarked: marks.lastMarked,
    leaving: marks.leaving,
    list: barStop,
    order: () => (barOpenRow === undefined ? listedRowIds() : [barOpenRow]),
    pressRefused: marks.pressRefused(),
    row: barOpenRow === undefined ? undefined : barReadingView,
    shown: marks.shown,
    takeHandOff: paneSelection.takeHandOff,
  });
  const phoneItem = usePhoneItem(
    (delta) => paneSelection.neighbour(delta, undefined, drawnBefore.presented) !== undefined,
    move,
    paneScroller
  );
  useLayoutEffect(() => {
    handle.current = list;
  });
  // What this commit drew becomes what the next render reads, once React has checked the record
  // this render read (`useDrawnRecord`, above) against the store.
  useEffect(() => {
    drawn.publish();
  });

  // Two columns from the split width, the reading column to the right of the list, each scrolling in
  // itself inside the height the page gives them (`app.tsx` makes the Inbox page fill the
  // viewport here). Below that width, a row the reader opened is read in place of the list
  // and its header, under the view's own Inbox control, in a box that scrolls in itself for the
  // same reason (`useInboxFillsViewport`); the list and the header stay mounted, hidden, so the
  // reader comes back to them as they left them.
  //
  // One root, selection or none: the column is what appears and disappears beside the list,
  // never the list itself. A selection empties for a commit whenever the selected row leaves
  // the rendered bands - the reader's own bulk snooze of that row does it, before the effect
  // above hands the selection on - and a root that changed shape there would have React
  // unmount the whole list, taking the keyboard's focus, the bulk bar and every row's state
  // with it and mounting a fresh one a commit later.
  const frame = (listColumn: ReactNode, loaded: boolean): ReactNode => (
    <ListPaneFrame
      idOf={idOf}
      aboveList={loaded ? aboveList?.(list) : null}
      around={around === undefined ? undefined : (section) => around(list, section)}
      automatic={address.automatic}
      bar={loaded ? bar?.(list) : null}
      barItemControlsHost={itemControlsHosts.column}
      bulkBarShown={marks.shown}
      columns={columns}
      forgetPaneReturn={forgetPaneReturn}
      head={columns ? head?.(list) : null}
      holdPane={holdPane}
      listColumn={listColumn}
      listWidth={listWidth}
      mode={mode}
      noteFocus={noteFocus}
      notices={loaded ? notices?.(list) : null}
      ownSend={ownSend}
      paneClassName={paneClassName}
      paneSelection={paneSelection}
      phoneItem={phoneItem}
      phoneItemControlsHost={itemControlsHosts.phone}
      phonePage={phonePage}
      pressHandlers={pressHandlers}
      readingPane={loaded ? paneContent?.(list) : null}
      regionRef={regionRef}
      setListWidth={setListWidth}
      subject={list.subject}
      tightHead={tightHead}
    />
  );

  if (waiting !== undefined || place === undefined || listContent === undefined) {
    return (
      <>
        <DrawnRecordCommit records={drawn} write={undefined} />
        {columns ? null : head?.(list)}
        {columns ? frame(waiting, false) : waiting}
        {answerFocusBefore}
        {searchFocusBefore}
      </>
    );
  }

  const { cardsLeft, handHeld, held, heldUnder, keptBands, layout, listQuery, pastRead, replying } =
    holdRows({
      idOf,
      handId: paneHand.handId,
      askWriteOut: (id) => hold.askWriteOut(id, ownSend.drawn),
      bands: hold.bands,
      bulkSnoozing: acts.barSnoozing,
      byId: rowsById,
      candidates,
      done: hold.done,
      filter: hold.filter,
      focusInPane: paneHand.focusInPane,
      groupBy: hold.groupBy,
      heldUnder: drawnBefore.heldUnder,
      inInbox: stillListed,
      leavingNow: hold.leavingNow,
      mode,
      keepsPastRead: ownSend.keepsPastRead,
      ownSend: ownSend.drawn,
      paneSelection,
      presented: drawnBefore.presented,
      presentedBands: drawnBefore.bands,
      repliesOut: hold.repliesOut,
      snoozing: acts.snoozing,
      takeLanded: (id) => hold.takeLanded(id, drawnBefore.takes),
      words: hold.words,
      writtenHere: drawnBefore.writtenHere,
    });
  list.cardsLeft = cardsLeft;
  list.handHeld = handHeld;
  list.held = held;
  list.keptBands = keptBands;
  list.layout = layout;
  list.listQuery = listQuery;
  list.replying = replying;
  const placed = place(list);
  // What the reader's own sends say of a row once this render's hold has kept its rows past the
  // read: what the column's row is read with, as the commit that draws it writes those rows.
  const ownDrawn = ownSend.afterHold(pastRead);
  list.subject = paneSelection.showing(placed.listed, placed.drawn, {
    held: ownDrawn.held,
    landed: ownDrawn.landed,
    leftByReader: (id) => leftUnder(ownDrawn, drawnBefore.writtenHere, id),
  });
  return (
    <>
      <DrawnRecordCommit
        records={drawn}
        write={(before) => ({
          ...placed.record,
          heldUnder,
          own: withPastRead(before.own, pastRead),
        })}
      />
      {columns ? null : head?.(list)}
      {frame(listContent(list, placed), true)}
      {answerFocusBefore}
      {searchFocusBefore}
    </>
  );
}
