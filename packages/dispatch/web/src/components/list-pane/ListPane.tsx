import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { type KeyBinding, type KeymapScope, useKeymap } from "../../hooks/keymap";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { isPageMainFocus, landOnPageMain, readsThePage } from "../../lib/page-main";
import {
  focusLost,
  focusNoScroll,
  focusOwnStop,
  oweFocusOfReplaced,
  passFocusGiven,
  scrollToNearest,
  takeFocusOfReplaced,
  useFocusOfReplaced,
} from "../focus-place";
import { landMarkedControl, type MarkedPlace, useLastMarkedPlace } from "../SelectionBar";
import { ViewportAnchor } from "../ViewportAnchor";
import { holdRows, withHeld } from "./hold-rows";
import { changeEndAfterKeep } from "./keep-start";
import { ListPaneFrame, type ShownItem } from "./ListPaneFrame";
import {
  ALL_GROUP_KEY,
  type AskAnswered,
  type InboxDismissRow,
  ROW_ATTRIBUTE,
  ROW_SELECTOR,
  type RowWindow,
} from "./list-types";
import { type OwnSendHold, type SendHoldInput, useInboxOwnSend } from "./own-send-landing";
import type { ReadingItem } from "./PhoneReadingView";
import { type ListAddress, type PaneSelection, usePaneSelection } from "./pane-selection";
import { PANE_SCROLLER_SELECTOR, type ReadingViewTarget } from "./ReadingView";
import type { RowPaneKeys } from "./row-pane-keys";
import type { ListRow, PlacedRow } from "./selection-place";
import { useInboxHandOff } from "./useInboxHandOff";
import {
  type InboxMode,
  type ListFoot,
  scrollsInItself,
  useInboxLayout,
  usePhoneItem,
  useReadingViewPlace,
} from "./useInboxLayout";
import { focusedRow, type PhoneBarFocus, rowAround, useListFocus } from "./useListFocus";
import { type RowFacts, useListKeys } from "./useListKeys";
import { useListOpening } from "./useListOpening";

/** The checkbox a row draws for its mark (`MarkCheckbox`), the one checkbox every row has. */
const MARK_SELECTOR = '[role="checkbox"]';

const NO_LANDING: MarkedPlace = { land: () => false, rows: () => [] };

const NOTHING: ReadonlySet<string> = new Set();

const NO_ROWS: readonly never[] = [];

export interface PageActs<Row extends ListRow> {
  readonly barSnoozing: ReadonlySet<string>;
  readonly changeUnderWay: (row: Row) => boolean;
  readonly leftByReader: (id: string) => boolean;
  readonly replyUnderWay: (row: Row, list: ListPaneState<Row>) => boolean;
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
  readonly available?: () => boolean;
  readonly field: () => HTMLElement | null;
  readonly label: string;
  readonly open?: () => void;
  readonly searching?: boolean;
  readonly setSearching?: (open: boolean) => void;
}

export interface HoldInput<Row extends ListRow> {
  readonly askWriteOut: (id: string, own: OwnSendHold<Row>) => boolean;
  readonly bands: readonly { readonly key: string; readonly rows: readonly Row[] }[];
  readonly heldUnder: RefObject<{ readonly id: string; readonly words: string } | undefined>;
  readonly layoutKey: string;
  readonly listKey: string;
  readonly presentedBands: RefObject<{
    readonly layout: string | undefined;
    readonly query: string | undefined;
  }>;
  readonly leavingNow: (id: string) => boolean;
  readonly repliesOut: ReadonlySet<string>;
  readonly takeLanded: (id: string) => boolean;
  readonly words: readonly string[];
  readonly writtenHere: RefObject<ReadonlyMap<string, number | null>>;
}

export interface Placement<Row extends ListRow, Bands> {
  readonly bands: Bands;
  readonly drawn: readonly PlacedRow<Row>[];
  readonly listed: readonly PlacedRow<Row>[];
}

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
  OwnSendHold,
  PhoneBarFocus,
  PlacedRow,
  ReadingItem,
  ReadingViewTarget,
  RowFacts,
};

export interface ListPaneState<Row extends ListRow> extends PaneSelection<Row> {
  readonly answered: AskAnswered;
  readonly armPaneKey: () => void;
  readonly armPhoneBarKey: () => void;
  readonly backApplies: () => boolean;
  readonly cardHand: () => HTMLElement | null;
  readonly cardScope: KeymapScope;
  readonly columns: boolean;
  readonly dismissThread: (named: InboxDismissRow, keyTarget?: EventTarget | null) => void;
  readonly focusInList: () => boolean;
  readonly focusInPane: () => boolean;
  readonly closeWithoutRow: () => void;
  readonly focusedRow: () => HTMLElement | null;
  readonly focusRow: (id: string) => void;
  readonly hand: () => HTMLElement | null;
  readonly handRow: () => Row | undefined;
  readonly inHand: (selector: string) => HTMLElement | null;
  readonly keys: ListKeys;
  readonly keysOnShownRow: boolean;
  readonly listedIds: () => string[];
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
  readonly openWithoutRow: (id: string, opener?: HTMLElement) => void;
  readonly openRow: (id: string, event?: Event, target?: ReadingViewTarget) => void;
  readonly own: OwnSendHold<Row>;
  readonly ownStop: () => HTMLElement | null;
  readonly paneScroller: () => HTMLElement | null;
  readonly phoneBarFocus: RefObject<PhoneBarFocus | null>;
  readonly phonePage: boolean;
  readonly phoneReading: boolean;
  readonly readingRow: string | undefined;
  readonly readingView: (id: string) => HTMLElement | null;
  readonly refs: {
    readonly list: RefObject<HTMLElement | null>;
    readonly listScroller: RefObject<HTMLElement | null>;
    readonly pane: RefObject<HTMLDivElement | null>;
    readonly region: RefObject<HTMLElement | null>;
  };
  readonly release: () => void;
  readonly rowAround: (node: Element | null) => HTMLElement | null;
  readonly rows: () => HTMLElement[];
  readonly tightHead: boolean;
  // biome-ignore lint/plugin/free-element-prop: the list's anchor, which ListPane draws around the rows the page gives it
  readonly viewportAnchor: (children: ReactNode) => ReactNode;
  cardsLeft: ReadonlySet<string> | undefined;
  handHeld: PlacedRow<Row> | undefined;
  held: readonly PlacedRow<Row>[];
  keptBands: ReadonlySet<string>;
  landAtPlace: MarkedPlace;
  layout: string | undefined;
  listQuery: string | undefined;
  replying: ReadonlySet<string>;
  subject: Row | undefined;
  unlisted: readonly Row[];
}

export interface ListPaneProps<Row extends ListRow, Bands> {
  // biome-ignore lint/plugin/free-element-prop: the content above the list, which the page draws from the handle after ListPane's hooks
  readonly aboveList?: (list: ListPaneState<Row>) => ReactNode;
  readonly active?: boolean;
  readonly acts?: PageActs<Row>;
  readonly address: ListAddress;
  readonly answerKeysReach: "page" | "list";
  readonly afterSettle?: (list: ListPaneState<Row>) => void;
  // biome-ignore lint/plugin/free-element-prop: the page's providers, which wrap the frame ListPane draws
  readonly around?: (list: ListPaneState<Row>, frame: ReactNode) => ReactNode;
  readonly backLabel?: string;
  // biome-ignore lint/plugin/free-element-prop: the selection bar, which the page draws from its marks and the handle
  readonly bar?: (list: ListPaneState<Row>) => ReactNode;
  readonly beforeSettle?: (list: ListPaneState<Row>) => void;
  readonly candidates: readonly Row[];
  readonly composing: boolean;
  readonly dismissRows?: (rows: readonly InboxDismissRow[]) => void;
  readonly documentAddress?: (row: Row | undefined) => string | undefined;
  readonly drawn?: RefObject<readonly PlacedRow<Row>[]>;
  readonly facts: (row: Row) => RowFacts;
  readonly foot?: ListFoot;
  readonly handle?: RefObject<ListPaneState<Row> | null>;
  readonly idOf: (row: Row) => string;
  // biome-ignore lint/plugin/free-element-prop: the head line, which the page draws from its controls and the handle
  readonly head?: (list: ListPaneState<Row>) => ReactNode;
  readonly hold?: HoldInput<Row>;
  readonly itemControlsHosts?: {
    readonly column: HTMLSpanElement | null;
    readonly phone: HTMLSpanElement | null;
  };
  readonly keymapScope: KeymapScope;
  readonly label: string;
  readonly keys?: (list: ListPaneState<Row>) => readonly KeyBinding[];
  // biome-ignore lint/plugin/free-element-prop: the list column, which the page draws from its placed rows and the handle
  readonly list?: (
    list: ListPaneState<Row>,
    placed: Placement<Row, Bands | undefined>
  ) => ReactNode;
  readonly marks?: ListMarks;
  // biome-ignore lint/plugin/free-element-prop: the notices under the list, which the page draws from the handle
  readonly notices?: (list: ListPaneState<Row>) => ReactNode;
  readonly onOpen?: () => void;
  readonly onOpenStart?: (id: string, event: Event | undefined) => void;
  readonly onOpenRowLeft?: (id: string) => void;
  readonly openFoldedBand?: (group: string) => void;
  readonly openItemClosed?: (id: string) => boolean;
  readonly opensUnlisted: boolean;
  readonly ownPage?: (list: ListPaneState<Row>) => string | undefined;
  // biome-ignore lint/plugin/free-element-prop: the reading pane or view, which the page draws for the row the handle shows
  readonly pane?: (list: ListPaneState<Row>) => ReactNode;
  readonly paneClassName?: string;
  readonly place?: (list: ListPaneState<Row>) => Placement<Row, Bands>;
  readonly readableRow?: (row: Row) => Row | undefined;
  readonly readingHead?: (row: Row) => ShownItem["row"];
  readonly readsAdopted?: boolean;
  readonly ready: boolean;
  readonly refs?: {
    readonly list: RefObject<HTMLElement | null>;
    readonly listScroller: RefObject<HTMLElement | null>;
  };
  readonly rowsById?: ReadonlyMap<string, Row>;
  readonly scroller?: RefObject<HTMLElement | null>;
  readonly search?: ListSearch;
  readonly sendHold: SendHoldInput<Row>;
  readonly split?: boolean;
  readonly stillListed: (id: string) => boolean;
  readonly subject?: (list: ListPaneState<Row>) => Row | ReadingItem | undefined;
  readonly undrawn?: UndrawnRows;
  readonly viewport?: (list: ListPaneState<Row>) => ListViewport;
  // biome-ignore lint/plugin/free-element-prop: what the page shows while its reads are loading or failed, in the list's place
  readonly waiting?: ReactNode;
  readonly withdrawn?: (id: string) => boolean;
  readonly focusEndsWithPress?: boolean;
}

const NO_ELEMENT: RefObject<HTMLElement | null> = { current: null };

const NO_WINDOW: RefObject<RowWindow | null> = { current: null };

const doNothing = (): undefined => undefined;

const never = (): false => false;

const noActs = <Row extends ListRow>(): PageActs<Row> => ({
  barSnoozing: NOTHING,
  changeUnderWay: never,
  leftByReader: never,
  replyUnderWay: never,
  snoozeRefused: never,
  snoozing: NOTHING,
  takenByReader: never,
  writeStillTakes: never,
});

const NO_MARKS: ListMarks = {
  bar: NO_ELEMENT,
  lastMarked: () => null,
  leaving: never,
  picker: ":not(*)",
  pressRefused: never,
  shown: false,
};

const NO_SEARCH: ListSearch = { field: () => null, label: "" };

const NO_UNDRAWN: UndrawnRows = { indexOf: () => -1, window: NO_WINDOW, windowed: false };

const NO_HOSTS = { column: null, phone: null };

const NO_REASONS: ListViewport = { leaving: never };

const noAddress = (): undefined => undefined;

const asGiven = <Row,>(row: Row): Row => row;

interface DrawnControl {
  readonly control: string | null;
  readonly name: string;
}

function controlName(element: Element): string {
  return element.getAttribute("aria-label") ?? element.textContent?.trim() ?? "";
}

function drawnControl(box: HTMLElement, { control, name }: DrawnControl): HTMLElement | undefined {
  const drawn = box.querySelectorAll<HTMLElement>(
    control === null ? "button" : `[data-control="${CSS.escape(control)}"]`
  );
  return [...drawn].find((each) => controlName(each) === name);
}

function isReadingItem<Row extends ListRow>(subject: Row | ReadingItem): subject is ReadingItem {
  return subject.kind === "item";
}

const allKeys = <Row extends ListRow>(list: ListPaneState<Row>): readonly KeyBinding[] =>
  list.keys.all;

export function ListPane<Row extends ListRow, Bands = undefined>({
  aboveList,
  active = true,
  acts = noActs<Row>(),
  address,
  afterSettle,
  answerKeysReach,
  around,
  backLabel,
  bar,
  beforeSettle,
  candidates: candidatesGiven,
  composing,
  dismissRows = doNothing,
  documentAddress = noAddress,
  drawn: drawnGiven,
  facts,
  foot,
  handle: handleGiven,
  idOf,
  head,
  hold,
  itemControlsHosts = NO_HOSTS,
  keymapScope,
  label,
  keys: pageKeys = allKeys,
  list: listContent,
  marks = NO_MARKS,
  notices,
  onOpen = doNothing,
  onOpenStart = doNothing,
  onOpenRowLeft = doNothing,
  openFoldedBand = doNothing,
  openItemClosed = never,
  opensUnlisted,
  ownPage,
  pane: paneContent,
  paneClassName,
  place,
  readableRow = asGiven,
  readingHead = noAddress,
  readsAdopted = true,
  ready,
  refs,
  rowsById: rowsByIdGiven,
  scroller,
  search: searchGiven,
  sendHold,
  split = true,
  stillListed,
  subject: subjectOf,
  undrawn = NO_UNDRAWN,
  viewport: pageViewport,
  waiting,
  withdrawn = never,
  focusEndsWithPress = false,
}: ListPaneProps<Row, Bands>): ReactNode {
  const ownList = useRef<HTMLElement>(null);
  const ownScroller = useRef<HTMLElement>(null);
  const { list: listRef, listScroller } = refs ?? { list: ownList, listScroller: ownScroller };
  const ownDrawn = useRef<readonly PlacedRow<Row>[]>([]);
  const drawn = drawnGiven ?? ownDrawn;
  const ownHandle = useRef<ListPaneState<Row>>(null);
  const handle = handleGiven ?? ownHandle;
  const candidates = useMemo(() => {
    const kept = candidatesGiven.filter((row) => !withdrawn(idOf(row)));
    return kept.length === candidatesGiven.length ? candidatesGiven : kept;
  }, [candidatesGiven, idOf, withdrawn]);
  const unlisted = useRef<readonly Row[]>(NO_ROWS);
  const candidatesById = useMemo(
    () => new Map(candidates.map((row) => [idOf(row), row])),
    [candidates, idOf]
  );
  const rowsById = rowsByIdGiven ?? candidatesById;
  const search = searchGiven ?? NO_SEARCH;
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
  // The row the reader's hand is on (focus or pointer), read from the DOM as last committed. When
  // the server has dropped it (answered or resolved elsewhere) or handed its turn the other way
  // (their own ask-back, an agent's note or reply), it is kept - `held` - where the reader last
  // saw it, until their focus or pointer leaves it; `release` re-renders so the row is chosen
  // afresh without it and takes its new place then.
  const viewport = useRef<ViewportAnchor>(null);
  const [, setReleased] = useState(0);
  const release = useCallback(() => setReleased((count) => count + 1), []);
  const renders = useRef(0);
  renders.current += 1;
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
  const focusUndrawnRow = (id: string): boolean => {
    const window = rowWindow.current;
    if (window === null) return false;
    const index = undrawnIndex(id);
    if (index === -1) return false;
    window.focusRow(id, index, "center");
    return true;
  };
  useLayoutEffect(() => beforeSettle?.(list));
  /** Whether the reader's own answer to the row with this id has landed: their own send or a
   *  decline (`ownSend.landed`), or an approval's Request changes, which the Inbox hands on at
   *  the write's answer (`ownSend.reviewLanded`). What tells the column's hand-off that the item
   *  in the pane went with that answer (`useInboxHandOff`). */
  const answerRecorded = (id: string): boolean => ownSend.landed(id) || ownSend.reviewLanded(id);
  const leftByReader = (id: string): boolean =>
    acts.leftByReader(id) ||
    (ownSend.landed(id) && ownSend.tookRow(id)) ||
    ownSend.reviewLanded(id);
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
    focusUndrawnRow,
    leftByReader,
    readerTook,
    listRef,
    listScroller,
    onOpenRowLeft,
    openFoldedBand,
    opensUnlisted,
    // The selection calls these from its effect or from `showing` below, after both hooks run.
    ownSendLanded: (id) => {
      const retained = paneSelection.retainedRow(id);
      return (retained !== undefined && readableRow(retained) === undefined) || ownSend.landed(id);
    },
    ownSendHeld: (row) => readableRow(row) !== undefined && ownSend.held(row),
    pane: split,
    placeKeptAtBack: () => scrollsInItself(listScroller.current),
    presented: drawn,
    region: regionRef,
    replyUnderWay: (row) => acts.replyUnderWay(row, list),
    rowsReady: active && ready,
    snoozeRefused: acts.snoozeRefused,
    snoozing: acts.snoozing,
    stillListed,
  });
  const ownSend: OwnSendHold<Row> = useInboxOwnSend({
    idOf,
    inInbox: stillListed,
    presented: drawn,
    readsAdopted,
    release,
    renders,
    retained: paneSelection.retained,
    sendHold,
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
  const { keysOnShownRow, landOnRow, mode, phoneReading } = useListOpening({
    bulkBarRef: marks.bar,
    bulkBarShown: marks.shown,
    columns,
    onOpen,
    paneRef,
    paneScroller,
    paneSelection,
    phonePage,
    phoneSearching: search.searching ?? false,
    searchField: search.field,
    setPhoneSearching: search.setSearching ?? doNothing,
  });
  const startOpenTiming = onOpenStart;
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
  const recordAnswered: AskAnswered = (id, act) => {
    if (!ownSend.reviewLanded(id)) ownSend.markOtherAnswer(id, act === "decline");
    if (keysOnShownRow && ownSend.isRowOfAsk(paneSelection.selectedNow.current, id)) {
      paneSelection.select(paneSelection.nextAfterSelected());
    }
  };
  const answerDrawn = useRef(recordAnswered);
  useLayoutEffect(() => {
    answerDrawn.current = recordAnswered;
  });
  const answered: AskAnswered = useCallback((...landing) => answerDrawn.current(...landing), []);
  const { noteFocus, dismissThread, pressHandlers } = useInboxHandOff({
    byId: rowsById,
    dismissRows,
    focusEndsWithPress,
    inboxRef: regionRef,
    answerRecorded,
    listScroller,
    mode,
    ownSendLeaving: (id) => ownSend.formLands(id),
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
    openItem: () => {
      const shown = handle.current === null ? undefined : subjectOf?.(handle.current);
      return shown === undefined || isReadingItem(shown) ? undefined : shown;
    },
    ownSend,
    paneRef,
    paneScroller,
    paneSelection,
    phoneBarFocus,
    presented: drawn,
    openItemClosed,
    readerTook,
    regionRef,
    rows,
    startOpenTiming,
    tightHead,
  });
  const opener = useRef<{
    readonly control: DrawnControl | undefined;
    readonly element: HTMLElement | undefined;
    readonly id: string;
  }>(undefined);
  const landing = useLeavingWatch<string>();
  const openWithoutRow = (id: string, element?: HTMLElement) => {
    opener.current = {
      control:
        element === undefined
          ? undefined
          : { control: element.getAttribute("data-control"), name: controlName(element) },
      element,
      id,
    };
    if (element === undefined && focusInPane()) {
      landing.start(id, isPageMainFocus);
    }
    paneSelection.openUnlisted(id);
  };
  useLayoutEffect(() => {
    const opened = landing.held();
    if (opened === undefined) return;
    const stop = paneSelection.paneId === opened ? paneScroller() : null;
    if (stop === null) {
      if (focusLost()) landOnPageMain(regionRef.current?.closest("main") ?? null);
      return;
    }
    landing.take();
    if (readsThePage() || focusLost()) focusNoScroll(stop);
  });
  const replacedPane = useFocusOfReplaced();
  const drawnPane = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const stop = paneScroller();
    if (drawnPane.current === stop) return;
    drawnPane.current = stop;
    if (focusEndsWithPress) return;
    if (stop !== null) {
      takeFocusOfReplaced(stop, replacedPane.current, () => (focusNoScroll(stop) ? stop : null));
      if (regionRef.current !== null) passFocusGiven(regionRef.current, stop);
      return;
    }
    oweFocusOfReplaced(replacedPane.current);
    queueMicrotask(() => {
      const region = regionRef.current;
      if (region === null || paneScroller() !== null) return;
      takeFocusOfReplaced(region, { goes: false }, () => {
        focusOwnStop(region);
        return document.activeElement === region ? region : null;
      });
    });
  });
  const focusRow = (id: string) => {
    const row = listedRow(id);
    if (row === null) {
      focusUndrawnRow(id);
      return;
    }
    row.focus({ preventScroll: true });
    scrollToNearest(row);
  };
  useLayoutEffect(() => {
    const opened = opener.current;
    if (opened === undefined || paneSelection.paneId === opened.id) return;
    opener.current = undefined;
    if (paneSelection.paneId !== undefined || !focusLost()) return;
    const around = regionRef.current?.parentElement;
    const element =
      opened.element?.isConnected === true
        ? opened.element
        : around === null || around === undefined || opened.control === undefined
          ? undefined
          : drawnControl(around, opened.control);
    element?.focus({ preventScroll: true });
  });
  const { answerReach, backApplies, cardHand, cardScope, keys, listKeys } = useListKeys({
    active,
    answerKeysReach,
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
    listScroller,
    mode,
    move,
    openFocused,
    openPhoneSearch: search.open ?? doNothing,
    ownPage: ownPage === undefined ? undefined : () => ownPage(list),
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
    searchAvailable: search.available ?? never,
    searchField: search.field,
    searchLabel: search.label,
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
      ? drawn.current.map(({ row }) => idOf(row))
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
    closeWithoutRow: paneSelection.close,
    columns,
    dismissThread,
    focusInList,
    focusInPane,
    focusedRow,
    focusRow,
    hand,
    handHeld: undefined,
    handRow,
    held: [],
    inHand,
    keptBands: NOTHING,
    keys: {
      ...keys,
      all: [
        keys.next,
        keys.previous,
        keys.arrows,
        ...keys.scroll,
        keys.openRow,
        keys.openOption,
        keys.reply,
        keys.open,
        keys.copyRef,
        keys.back,
        keys.leaveReading,
        keys.readPane,
        ...(searchGiven === undefined ? [] : [keys.search, keys.leaveSearch]),
      ],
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
    openWithoutRow,
    own: ownSend,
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
    unlisted: unlisted.current,
    viewportAnchor: (children) => {
      const reasons = pageViewport?.(list) ?? NO_REASONS;
      return (
        <ViewportAnchor
          arriving={reasons.arriving}
          className="space-y-4"
          enabled={() => mode === "columns" || !scrollsInItself(listScroller.current)}
          group="data-inbox-section"
          item={ROW_ATTRIBUTE}
          leaving={(id) =>
            reasons.leaving(id) ||
            ownSend.reviewLanded(id) ||
            ownSend.leaving(id) ||
            list.replying.has(id)
          }
          ref={viewport}
          rootRef={listRef}
          scroller={mode === "columns" ? listScroller : scroller}
        >
          {children}
        </ViewportAnchor>
      );
    },
  };
  useKeymap(keymapScope, listKeys([...pageKeys(list), ...answerReach]));
  useLayoutEffect(() => afterSettle?.(list));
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
  useReadingViewPlace({
    columns: mode === "columns",
    foot,
    list: listRef,
    listScroller,
    open: barOpenRow,
    region: regionRef,
  });
  const phoneItem = usePhoneItem(
    (delta) => paneSelection.neighbour(delta) !== undefined,
    move,
    paneScroller
  );
  useLayoutEffect(() => {
    handle.current = list;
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
  const shownItem = (loaded: boolean): ShownItem | undefined => {
    if (list.subject !== undefined) {
      return { id: idOf(list.subject), row: readingHead(list.subject) };
    }
    const page = loaded ? subjectOf?.(list) : undefined;
    if (page === undefined) return undefined;
    return isReadingItem(page)
      ? { id: page.id, row: page }
      : { id: idOf(page), row: readingHead(page) };
  };
  const readingPane = (shown: ShownItem | undefined): ReactNode =>
    shown !== undefined && withdrawn(shown.id) ? (
      <div
        className="min-h-0 flex-1 overflow-y-auto p-4 text-sm outline-none"
        data-inbox-pane-scroller=""
        data-testid="inbox-pane-scroller"
        tabIndex={-1}
      >
        <p>You can no longer see this item.</p>
      </div>
    ) : (
      paneContent?.(list)
    );
  const frame = (listColumn: ReactNode, loaded: boolean): ReactNode => (
    <ListPaneFrame
      aboveList={loaded ? aboveList?.(list) : null}
      around={around === undefined ? undefined : (section) => around(list, section)}
      automatic={address.automatic}
      backLabel={backLabel}
      bar={loaded ? bar?.(list) : null}
      barItemControlsHost={itemControlsHosts.column}
      bulkBarShown={marks.shown}
      columns={columns}
      focusEndsWithPress={focusEndsWithPress}
      forgetPaneReturn={forgetPaneReturn}
      head={columns ? head?.(list) : null}
      label={label}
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
      readingPane={loaded ? readingPane(shownItem(loaded)) : null}
      regionRef={regionRef}
      setListWidth={setListWidth}
      shown={shownItem(loaded)}
      subject={list.subject}
      tightHead={tightHead}
    />
  );

  if (waiting !== undefined || listContent === undefined) {
    return (
      <>
        {columns ? null : head?.(list)}
        {columns ? frame(waiting, false) : waiting}
      </>
    );
  }

  if (hold !== undefined) {
    const { cardsLeft, handHeld, held, keptBands, layout, listQuery, replying } = holdRows({
      idOf,
      anchor: viewport.current?.interacted() ?? null,
      askWriteOut: (id) => hold.askWriteOut(id, ownSend),
      bands: hold.bands,
      bulkSnoozing: acts.barSnoozing,
      byId: rowsById,
      candidates,
      focusInPane,
      heldUnder: hold.heldUnder,
      layoutKey: hold.layoutKey,
      inInbox: stillListed,
      leavingNow: hold.leavingNow,
      listKey: hold.listKey,
      mode,
      ownSend,
      paneSelection,
      presented: drawn,
      presentedBands: hold.presentedBands,
      readableRow,
      repliesOut: hold.repliesOut,
      snoozing: acts.snoozing,
      takeLanded: hold.takeLanded,
      withdrawn,
      words: hold.words,
      writtenHere: hold.writtenHere,
    });
    list.cardsLeft = cardsLeft;
    list.handHeld = handHeld;
    list.held = held;
    list.keptBands = keptBands;
    list.layout = layout;
    list.listQuery = listQuery;
    list.replying = replying;
  }
  const inOrder = (): Placement<Row, undefined> => {
    const heldIds = new Set(list.held.map((placed) => idOf(placed.row)));
    const rows = withHeld(
      candidates.filter((row) => !heldIds.has(idOf(row))),
      list.held.map((placed) => placed.row),
      drawn.current,
      idOf
    ).map((row) => ({ group: ALL_GROUP_KEY, row, section: "human" as const }));
    drawn.current = rows;
    if (hold !== undefined) {
      hold.presentedBands.current = { layout: list.layout, query: list.listQuery };
    }
    return { bands: undefined, drawn: rows, listed: rows };
  };
  const placed: Placement<Row, Bands | undefined> = place === undefined ? inOrder() : place(list);
  const showing = paneSelection.showing(placed.listed);
  list.subject = showing === undefined ? undefined : readableRow(showing);
  const gone = [
    ...list.held.map((kept) => kept.row),
    ...(list.subject === undefined ? [] : [list.subject]),
  ].filter((row, index, rows) => {
    const id = idOf(row);
    return (
      !rowsById.has(id) && !stillListed(id) && rows.findIndex((each) => idOf(each) === id) === index
    );
  });
  const was = unlisted.current;
  if (
    gone.length !== was.length ||
    gone.some((row, index) => {
      const before = was[index];
      return before === undefined || idOf(before) !== idOf(row);
    })
  ) {
    unlisted.current = gone;
  }
  list.unlisted = unlisted.current;
  return (
    <>
      {columns ? null : head?.(list)}
      {frame(listContent(list, placed), true)}
    </>
  );
}
