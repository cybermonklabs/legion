import {
  type FocusEvent,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";
import { flushSync } from "react-dom";
import {
  focusEmptyList,
  landWhereRowStood,
  placeAmongRows,
} from "../../features/inbox/send-form-landing";
import { appKeymap, isEditableTarget } from "../../hooks/keymap";
import { catalogueEntry } from "../../hooks/keymap-catalogue";
import { closestMatching, focusedMatching, roveFocus, roveIndex } from "../../lib/roving";
import {
  armHandOff,
  controlBehind,
  focusLost,
  focusOwnStop,
  panelTriggerOf,
  pressMadeIn,
} from "../focus-place";
import { ROW_ATTRIBUTE, ROW_SELECTOR, type RowWindow } from "./list-types";
import type { PaneSelection } from "./pane-selection";
import type { ListRow, PlacedRow } from "./selection-place";
import type { InboxMode } from "./useInboxLayout";

export const PHONE_READING_STRIP = "[data-inbox-reading-bar]";
const PHONE_ITEM_CONTROLS = ["[data-inbox-back]", "[data-inbox-previous]", "[data-inbox-next]"];

/** The row that holds keyboard focus itself — not one merely containing a focused control. */
export function focusedRow(): HTMLElement | null {
  return focusedMatching(ROW_SELECTOR);
}

function actsOnTheRow(event: KeyboardEvent): boolean {
  return appKeymap.actionsOfPress(event).some((action) => catalogueEntry(action).repeats !== true);
}

function inPanelOf(pane: Element, element: Element | null): boolean {
  return pane.contains(panelTriggerOf(element));
}

export function rowAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, ROW_SELECTOR);
}

export interface PhoneBarFocus {
  element: HTMLElement;
  selected: boolean;
  place: Element;
  row: string | undefined;
  matchingControl: string | undefined;
}

export function useListFocus<Row extends ListRow>({
  bulkBarRef,
  byId,
  openItem,
  columns,
  composing,
  dismissedRowIndex,
  dismissedWindow,
  done,
  idOf,
  keysOnShownRow,
  listRef,
  listScroller,
  mode,
  ownSend,
  paneRef,
  paneScroller,
  paneSelection,
  phoneBarFocus,
  presented,
  openItemClosed,
  readerTook,
  regionRef,
  rows,
  startOpenTiming,
  tightHead,
}: {
  bulkBarRef: RefObject<HTMLElement | null>;
  byId: ReadonlyMap<string, Row>;
  openItem: () => Row | undefined;
  columns: boolean;
  composing: boolean;
  dismissedRowIndex: (id: string) => number;
  dismissedWindow: RefObject<RowWindow | null>;
  done: boolean;
  idOf: (row: Row) => string;
  keysOnShownRow: boolean;
  listRef: RefObject<HTMLElement | null>;
  listScroller: RefObject<HTMLElement | null>;
  mode: InboxMode;
  ownSend: { tookRow: (id: string) => boolean };
  paneRef: RefObject<HTMLDivElement | null>;
  paneScroller: () => HTMLElement | null;
  paneSelection: PaneSelection<Row>;
  phoneBarFocus: RefObject<PhoneBarFocus | null>;
  presented: RefObject<readonly PlacedRow<Row>[]>;
  openItemClosed: (id: string) => boolean;
  readerTook: (id: string) => boolean;
  regionRef: RefObject<HTMLElement | null>;
  rows: () => HTMLElement[];
  startOpenTiming: (id: string, event: Event | undefined) => void;
  tightHead: boolean;
}) {
  const step = (delta: 1 | -1, onFocus?: (id: string) => void) => {
    const current = rowAround(document.activeElement);
    if (!done) {
      roveFocus(rows(), current, delta);
      const id = rowAround(document.activeElement)?.dataset.inboxRow;
      if (id !== undefined) onFocus?.(id);
      return;
    }
    const handle = dismissedWindow.current;
    if (handle === null) return;
    const placed = presented.current;
    const currentId = handle.focusTarget() ?? current?.dataset.inboxRow ?? handle.windowedOrigin();
    const at = currentId === undefined ? -1 : dismissedRowIndex(currentId);
    const next = roveIndex(placed.length, at, delta);
    const target = placed[next];
    if (target !== undefined) {
      const id = idOf(target.row);
      handle.focusRow(id, next, "auto", () => onFocus?.(id));
    }
  };
  const focusInPane = () => {
    const pane = paneRef.current;
    return pane?.contains(controlBehind(pane, document.activeElement)) === true;
  };
  const focusInList = () => listRef.current?.contains(document.activeElement) === true;
  const listedRow = (id: string | null): HTMLElement | null =>
    id === null
      ? null
      : (listRef.current?.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`) ??
        null);
  /** The row `l` was pressed on, which may differ from the selected row when the reader focuses
   *  another row without selecting it. Escape returns there from the column. Other ways in
   *  leave this unset or record the row the column shows.
   *
   *  It is written by one key - `read-pane`'s `run` - and only where no record stands: a second
   *  `l`, and the `l` a reader comes back in on after an unmount inside the column left the
   *  record standing, both leave it alone, where either would otherwise write the row the
   *  column is showing over the row the reader came from. So re-entry by key and re-entry by
   *  click, which writes nothing at all, leave a standing record alike. The test is the record
   *  alone, with no check of where the focus is, because none is needed: a press from inside
   *  the column with no record standing finds no focused row there (`focusedRow()` is null in
   *  the column), so it writes the row of the question the column shows, or null where that
   *  question has no listed row, and either sends Escape exactly where `paneWayBack`'s fallback
   *  already would - the stored value differs from a click's null, the row Escape reaches does
   *  not. It is read by one accessor, `paneWayBack`, which both halves of Escape ask, so the
   *  `when` and the `run` cannot disagree about where the key goes.
   *
   *  The record stands exactly while two facts hold of the reader, each with its own drops;
   *  between them no route can outlive the record.
   *
   *  (a) The column still shows the question the record was made on. The layout effect below
   *      drops it wherever `paneSelection.paneId` has changed under a standing column: a step of
   *      `j` or `k`, the reader's own answer. Where the commit has nothing shown at all the
   *      column itself goes and `holdPane` drops the record first - a snooze of theirs and a
   *      question the server withdraws both take the selected row off the list before the next
   *      one is handed the selection - and that is also the only drop for the Inbox falling
   *      below the column's width, where the selection stands and the column goes.
   *  (b) The reader's focus has not left the column. The document's `focusin` below drops the
   *      record wherever the focus lands outside the wrapper, which is every route out at once:
   *      `f` to the search box, Escape to the row, a Tab onto a row's checkbox, a click into
   *      the list, the row a step out of the column focuses on its way, the dialog a picture
   *      opens full size. `forgetPaneReturn`, the wrapper's `onBlur`, covers the one exit that
   *      lands nowhere and so fires no `focusin`: a focus leaving the column for no node at all
   *      - a `blur()` of the control holding it, a click on the page outside its focusable
   *      `main` - which leaves `document.body` holding the focus. A click on non-focusable
   *      content inside `main` focuses `main` itself, which is a `focusin` outside the wrapper.
   *
   *  Two cases look like a route out and keep the record, because neither breaks that pair. A
   *  window or tab blur moves no focus at all: nothing is focused anew, so no `focusin` fires,
   *  and the `onBlur` that does names no target while the scroller still holds the focus - the
   *  reader is still in the column, and back on the tab Escape owes them the row they came
   *  from. A focused node React removes from inside the column - one body component swapped
   *  for another - while the column still shows the question the record was made on leaves
   *  the reader on that question, so the record is still theirs: React fires no blur for a
   *  node it removes, and the `document.body` the focus falls to is focused by nothing, so
   *  neither drop of (b) reads it. Their next focus does. A control that disables itself is
   *  not that case: Chromium blurs it as it is disabled, before React removes it, so the
   *  wrapper's `onBlur` reads the focus leaving for the body and drops the record, and Escape
   *  then goes to the row of the question the column shows. A control held under the reader's
   *  press while its write is out - the head's Assign to me and Snooze, a thread's Reply and its
   *  box - is never disabled: it is held by `aria-disabled` (`held-press.ts`), the box read-only
   *  as well, so it keeps the focus, and the record stands. */
  const paneReturn = useRef<string | null>(null);
  /** The question the column was showing when this component last looked, which is how the
   *  layout effect below tells a commit that changed it from one that did not, and what the
   *  column's noted focus is told to be in (`paneFocus`). Nothing else writes it, so the record
   *  itself still names a row and nothing more. */
  const shownQuestion = useRef<string | undefined>(undefined);
  /** The element in the column that holds the focus, the column's wrapper it is in (`pressMadeIn`
   *  reads it, since it can go with the element) and the question the column shows, as the
   *  document's `focusin` below notes them, forgotten where the focus leaves the column
   *  (`followFocus`, `forgetPaneReturn`, `move`). The column's own hand-off (below `paneScroller`)
   *  is the one writer of `leave`, the reader's records of that question as the commit that takes
   *  the element away finds them, and makes the note anew without it once the column shows another
   *  question with the element still in the page (`components/focus-place.ts`'s doc has the
   *  rule). */
  const paneFocus = useRef<{
    element: Element;
    pane: Element;
    question: string | undefined;
    leave?: { readonly own: boolean; readonly taken: boolean };
  } | null>(null);
  /** The last selection change a step of the reader's own made (`move`): the row it left and the
   *  row it selected, while that row stays selected. A selection a read hands on, because the
   *  selected row left the list, is no step of the reader's and is never written here, and once a
   *  pick, an address or a read selects another row the record ends (the `shownQuestion` effect
   *  below), so a read that later hands the selection back to the step's row is not taken for
   *  that step. */
  const readerStep = useRef<{ readonly from: string | undefined; readonly to: string } | null>(
    null
  );
  /** The list row that held the reader's focus when the Inbox last looked, or null where none
   *  did: what the row hand-off below reads once a commit has taken that row away (below
   *  `paneScroller`). Three places write it: the document's `focusin` below, at every focus move,
   *  since a focus moved into the row the column already shows - a pick of that row, Escape from
   *  the column - commits nothing; the row hand-off, after each commit but one at which it waits
   *  for the column to be drawn, where it keeps the row it found gone; and the Escape that blurs
   *  the focused row (`back`), whose focus falls to the body and raises no `focusin`. A focus that
   *  leaves a row for no element, such as a click on nothing outside the list, raises no
   *  `focusin` either, so the ref still names that row until the row hand-off notes the focus
   *  again. */
  const rowFocus = useRef<HTMLElement | null>(null);
  /** Where `rowFocus`'s row stands among the list's rows in the list layout (`placeAmongRows`),
   *  as noted by the document's `focusin` and after each commit the row hand-off does not wait
   *  for the column. Each writes -1 outside that layout or with no row; `back` also clears it.
   *  The list-layout hand-off lands by this place after the row goes. */
  const rowFocusPlace = useRef(-1);
  /** The last committed layout, read by the document's `focusin` listener. */
  const modeNow = useRef(mode);
  // The column shows another question, so the record is spent: the row it names belongs to a
  // question the reader has been carried off, whichever route carried them. Read after every
  // commit, as the selection's own settling is (`pane-selection.ts`), and dropped here rather
  // than tested against the question at Escape, because a record kept past its question would
  // come back the moment the reader selected that question again. On the layout lane, so that
  // the drop lands in the commit that changed the question: React flushes a passive effect
  // before the next key only for the changes it commits synchronously, and the question can
  // change on another lane - a transition, a `?item=` the router settles - which would leave the
  // reader one Escape with a record its question has already left. A step's record ends here too
  // unless the step selected this question (`readerStep`): a pick, an address or a read that
  // selects another row replaces it, before the column's hand-off reads the commit.
  useLayoutEffect(() => {
    if (shownQuestion.current === paneSelection.paneId) return;
    shownQuestion.current = paneSelection.paneId;
    paneReturn.current = null;
    if (readerStep.current?.to !== paneSelection.paneId) readerStep.current = null;
  });
  /** The column wrapper: the node the keys above act in, and the drop its unmount makes. React
   *  calls a ref callback with null whenever the callback's identity changes, so this one is
   *  stable - an arrow written into the JSX would be a new callback every render, called with
   *  null each time, and would drop a record the reader is still owed. */
  // biome-ignore lint/correctness/useExhaustiveDependencies: paneRef is the page's ref object, the same one on every render
  const holdPane = useCallback((node: HTMLDivElement | null) => {
    paneRef.current = node;
    // The column has gone, taking the question the record was made on off the screen and the
    // focus the scroller held to `document.body` with it. Nothing else reports that: no blur
    // fires for a node React removes and `body` takes no `focusin`. So this is the drop that
    // covers the commit a snooze or a withdrawal of the selected question leaves with nothing
    // shown, before the next question is handed the selection - it is first there, ahead of the
    // layout effect above - and the only one that covers the Inbox falling below the column's
    // width, where the selection stands and the column goes.
    if (node === null) paneReturn.current = null;
  }, []);
  // Fact (b), stated as itself: wherever the focus lands, the record stands only while that
  // place is inside the column. A focus the column itself takes - the head's Snooze under `h`,
  // a link in the drawn document, the scroller `l` focuses as it writes the record - lands
  // inside the wrapper and changes nothing, so the key's own `focusin` cannot undo it, and
  // Escape's `run` reads the record before it focuses the row, so the drop that press makes
  // takes nothing it still needs. The same listener notes the element the focus lands on inside
  // the column for the column's own hand-off (`paneFocus`), and forgets it wherever the focus
  // lands outside a column still drawn. While the column is being let go, `paneRef` is already
  // null: React detaches the wrapper's ref before the cleanups of the refs inside it. The card's
  // form hands the focus to the column's stop only once that commit is done and only while the
  // column still shows its ask (`useAnswerFormFocus`'s `handOffFocus`), so a column that goes
  // takes no such focus, and the focus falls to the body, which raises no `focusin`: the note
  // stands for the column drawn next to hand the focus to its own stop. A form that the reader's
  // own Send took away hands off through `useSendFormRef` (`send-form-landing.ts`): the focus
  // falls to the body the same way, so the note stands then too. It also notes a control of the
  // phone's bars the focus lands on, for their own hand-off (`phoneBarFocus`), and forgets it
  // wherever else the focus lands.
  //
  // One listener for this component's life, not one put up and taken down around each record:
  // the record is a ref precisely so that `l` commits nothing, so there is no render to hang a
  // record-shaped subscription on, and making one would mean rendering the Inbox twice per `l`.
  // The handler reads refs alone and nothing of this render, so it never goes stale and the
  // effect has nothing to depend on: it binds once on mount, unbinds on unmount, and no render
  // in between churns it.
  // biome-ignore lint/correctness/useExhaustiveDependencies: listScroller, phoneBarFocus, regionRef and paneRef are the page's ref objects, the same ones on every render
  useEffect(() => {
    const followFocus = () => {
      // `focusin` fires once the focus has landed, so the document already names where.
      const focused = document.activeElement;
      const control = controlBehind(regionRef.current, focused);
      rowFocus.current = rowAround(control);
      rowFocusPlace.current =
        modeNow.current === "list" ? placeAmongRows(listScroller.current, rowFocus.current) : -1;
      phoneBarFocus.current = null;
      if (focused instanceof HTMLElement && regionRef.current?.contains(focused)) {
        const matchingControl = PHONE_ITEM_CONTROLS.find((selector) => focused.matches(selector));
        const bar = bulkBarRef.current;
        const selected = bar?.contains(focused) === true;
        // The selection bar is noted for an item control alone; the strip and the list's own bar
        // for any control of theirs.
        const place =
          selected && matchingControl !== undefined
            ? bar
            : (focused.closest(PHONE_READING_STRIP) ?? focused.closest("[data-inbox-phone-bar]"));
        if (place !== null) {
          phoneBarFocus.current = {
            element: focused,
            matchingControl,
            place,
            row: paneRef.current?.dataset.inboxReadingRow,
            selected,
          };
        }
      }
      const pane = paneRef.current;
      if (focused !== null && pane?.contains(control) === true) {
        paneFocus.current = { element: focused, pane, question: shownQuestion.current };
        return;
      }
      if (pane !== null && inPanelOf(pane, focused)) return;
      paneReturn.current = null;
      if (paneRef.current !== null) paneFocus.current = null;
    };
    document.addEventListener("focusin", followFocus);
    return () => document.removeEventListener("focusin", followFocus);
  }, [bulkBarRef]);
  /** The drop a focus that lands nowhere makes, which is the half of fact (b) no `focusin`
   *  reports: React's `onBlur` bubbles from the column's descendants, so a reader whose control
   *  blurs itself, or who clicks the page outside its focusable `main`, has left the column with
   *  `document.body` holding the focus, and nothing is focused for the listener above to read.
   *
   *  Where the focus went is `relatedTarget`, and `document.activeElement` where the event names
   *  none, because those two nulls mean opposite things: a window or tab blur moves no focus and
   *  keeps the record, while a focus that left for the body drops it. The routes out that land
   *  on a node are this handler's too, an event before the listener above reads them, so what
   *  needs it is only the focus that lands nowhere. The column's noted focus (`paneFocus`) is
   *  dropped with the record, here as in the listener above. */
  const forgetPaneReturn = (event: FocusEvent<HTMLDivElement>) => {
    const pane = event.currentTarget;
    const into = event.relatedTarget ?? document.activeElement;
    const inside = into instanceof Element ? into : null;
    if (!pane.contains(controlBehind(pane, inside)) && !inPanelOf(pane, inside)) {
      paneReturn.current = null;
      paneFocus.current = null;
    }
  };
  /** One way back for both halves of Escape: the recorded origin, else the pane's selected row.
   * In Dismissed, either row can still be loaded without being drawn. */
  const paneWayBack = (): (() => void) | null => {
    const handle = dismissedWindow.current;
    if (handle === null) {
      const row = listedRow(paneReturn.current) ?? paneSelection.selectedRow();
      return row === null ? null : () => row.focus();
    }
    const returnTo = (id: string | null | undefined) => {
      if (id == null) return null;
      const index = dismissedRowIndex(id);
      return index === -1 ? null : () => handle.focusRow(id, index);
    };
    return returnTo(paneReturn.current) ?? returnTo(paneSelection.id);
  };
  /** Whether the column shows an ask that its own read (`askThreadQuery`, which its card and an
   *  approval's exchange draw from) says the server has closed - answered or resolved elsewhere -
   *  while the Inbox's read, not yet asked again, still lists its row. */
  const shownQuestionClosed = (): boolean => {
    const id = paneSelection.paneId;
    if (id === undefined || byId.get(id)?.kind !== "ask") return false;
    return openItemClosed(id);
  };
  /** Arms the column's own hand-off (below `paneScroller`) for a key of the reader's that acts
   *  with the focus in the column - `j`, `k` and `e` - as a press in the column arms it
   *  (`PaneFrame`'s `armOnPress`). The key's own record - the step (`readerStep`) or the dismissal
   *  (`readerTook`) - is what makes the commit that takes the question away a loss the reader
   *  caused; the armed key (`armHandOff`, `pressMadeIn`) is needed beside it, never enough alone.
   *  A key from anywhere else arms nothing here. */
  const armPaneKey = () => {
    const focused = document.activeElement;
    const pane = paneRef.current;
    if (focused !== null && pane?.contains(focused) === true) armHandOff(focused, pane);
  };
  /** Arms the phone's hand-off between its bars (after the column's own, below `paneScroller`) for
   *  a key of the reader's that marks or unmarks rows - `x` and Shift+X - with the focus on the
   *  control that hand-off has noted (`phoneBarFocus`), as `armPaneKey` arms the column's for a key
   *  in the column: the selection bar's coming or going that key makes is then the reader's own act
   *  (`armHandOff`, `pressMadeIn`). Armed at the Inbox's region, which stays in the page when the
   *  bar goes and takes the item control it held with it. A key from anywhere else arms nothing
   *  here. */
  const armPhoneBarKey = () => {
    const held = phoneBarFocus.current;
    const region = regionRef.current;
    if (held !== null && region !== null && held.element === document.activeElement) {
      armHandOff(held.element, region);
    }
  };
  /** One step of the reader's, in whichever mode the Inbox is in. Beside the list, focus on the
   *  selected row or in its column moves to the destination before selection swaps the pane.
   *  An undrawn destination uses the window's existing request, owned by a row or the list's
   *  own stop rather than a column that selection may disconnect.
   *
   *  A closed question leaves focus in the column, as it does after the Inbox read removes its
   *  row. The narrow reading view has no visible list to focus.
   *
   *  A step taken with the focus in the column is the reader's own act there, so it arms the
   *  column's hand-off as a press in the column does (`armPaneKey`). */
  const finishMove = (
    next: string,
    event: Event,
    onFocus?: (id: string) => void,
    deferPane = false
  ) => {
    const inPane = focusInPane();
    const inColumn = mode === "columns" && inPane;
    if (inPane) armPaneKey();
    else paneFocus.current = null;
    const from = mode === "columns" ? paneSelection.selectedRow() : null;
    const handle = dismissedWindow.current;
    const index = handle === null ? -1 : dismissedRowIndex(next);
    if (inColumn && handle?.focusTarget() !== undefined) {
      // Escape has a still-owned column origin. Leave it before selection can replace it.
      if (from !== null) from.focus({ preventScroll: true });
      else if (listScroller.current !== null) focusOwnStop(listScroller.current);
      const destination = listedRow(next);
      if (destination !== null) destination.focus({ preventScroll: true });
      else handle.focusRow(next, index, "auto");
    } else if (
      from !== null &&
      (inColumn ? !shownQuestionClosed() : from.contains(document.activeElement))
    ) {
      const destination = listedRow(next);
      if (destination !== null) destination.focus({ preventScroll: true });
      else if (handle !== null && index !== -1) {
        if (inColumn) from.focus({ preventScroll: true });
        handle.focusRow(next, index, "auto");
      }
    } else if (mode === "columns" && from === null && index !== -1) {
      handle?.carryFocus(next, index);
    }
    startOpenTiming(next, event);
    readerStep.current = { from: paneSelection.paneId, to: next };
    if (deferPane) paneSelection.selectByKey(next);
    else paneSelection.select(next);
    onFocus?.(next);
  };
  const move = (delta: 1 | -1, event: Event, onFocus?: (id: string) => void, deferPane = false) => {
    if (!keysOnShownRow) {
      step(delta, onFocus);
      return;
    }
    const next = paneSelection.neighbour(delta, paneSelection.selectedNow.current);
    if (next !== undefined) finishMove(next, event, onFocus, deferPane);
  };
  /** The row the keys act on: the one the column is showing, or the one holding the focus. */
  const handRow = (): Row | undefined => {
    const id = keysOnShownRow ? paneSelection.selectedNow.current : focusedRow()?.dataset.inboxRow;
    if (id === undefined) return undefined;
    return byId.get(id) ?? (keysOnShownRow ? openItem() : undefined);
  };
  /** Where the Inbox's keys act: the reading column while it is on - the Snooze in its card's
   *  head band, and Open page and Copy reference in that head's More, and the answer form of whatever it is showing - else the row holding
   *  the focus. Null where there is neither, which is an Inbox with nothing selected (a wide
   *  but empty list, or the commit a snooze of the selected row leaves behind) and a list
   *  nothing in is focused. */
  const paneIsBehind = () => paneSelection.paneId !== paneSelection.selectedNow.current;
  const preparePaneKey = useRef<(event: KeyboardEvent) => void>(() => {});
  useLayoutEffect(() => {
    preparePaneKey.current = (event) => {
      if (!paneIsBehind() || composing || event.defaultPrevented || event.isComposing) return;
      const target = event.target;
      if (!(target instanceof HTMLElement) || isEditableTarget(target)) return;
      // Leave native activation on a visible control alone. The pane shortcuts come from the
      // list, its own focus stop, or the body, not from the earlier pane's controls.
      const held = event.altKey || event.ctrlKey || event.metaKey || event.shiftKey;
      if (event.key === "Enter" && !held) {
        if (
          target !== document.body &&
          target !== paneScroller() &&
          !target.matches(ROW_SELECTOR)
        ) {
          return;
        }
      } else if (
        !actsOnTheRow(event) ||
        (target !== document.body &&
          target !== paneScroller() &&
          !listRef.current?.contains(target))
      ) {
        return;
      }
      if (target.closest('[aria-modal="true"]') !== null) return;
      const id = paneSelection.selectedNow.current;
      if (id !== undefined) flushSync(() => paneSelection.select(id));
    };
  });
  useEffect(() => {
    if (mode !== "columns") return;
    const prepare = (event: KeyboardEvent) => preparePaneKey.current(event);
    // The registry's window listener resolves bindings on bubble, after their pane is present.
    window.addEventListener("keydown", prepare, true);
    return () => window.removeEventListener("keydown", prepare, true);
  }, [mode]);
  const hand = () => (keysOnShownRow ? (paneIsBehind() ? null : paneRef.current) : focusedRow());
  /** The control `selector` names in whichever of the two that is, or null for none: every
   *  `when` below tests this against `null`, so the accessor never answers `undefined`. */
  const inHand = (selector: string) => hand()?.querySelector<HTMLElement>(selector) ?? null;
  /** Where a hand-off puts a focus that went with what held it. `undefined` when all four hold:
   *  the commit draws no column focus stop (`paneScroller` answers null), the focus is lost
   *  (`focusLost`), the layout is `columns`, and the list holds a row (`presented`); the caller
   *  then waits for the commit the selection's settling makes, which draws the column. Otherwise,
   *  while the focus is lost, the column's own focus stop, which is null where no column is
   *  drawn; and null while the focus is not lost. */
  const lostFocusStop = (): HTMLElement | null | undefined => {
    const stop = paneScroller();
    const lost = focusLost();
    if (stop === null && lost && mode === "columns" && presented.current.length > 0) {
      return undefined;
    }
    return lost ? stop : null;
  };
  // The column's own hand-off (`paneFocus`): at the commit that takes the noted element away it
  // reads the reader's records of the question the column showed - its own Send took the row
  // (`ownSend.tookRow`), or another act of theirs is taking it or took it (`readerTook`) -
  // and there, or at the commit that draws the next question's column where that one draws none,
  // it moves the lost focus to the column's stop for that Send, or for such a write or a step of
  // the reader's (`readerStep`) under a press or a key of theirs still armed in the column
  // (`pressMadeIn`), and with no column stop drawn to the list's own stop as `focusEmptyList`
  // says. A press armed in the column with no such record - a Reply out, a write Dispatch
  // refused, a bare click - is no cause: another write's removal leaves the focus on the body. A
  // note still in the page once the column shows another question is made anew for that question
  // (`components/focus-place.ts`'s doc has the rule).
  const wasTightHead = useRef(tightHead);
  useLayoutEffect(() => {
    const changedStrip = columns && wasTightHead.current !== tightHead;
    wasTightHead.current = tightHead;
    const noted = paneFocus.current;
    if (noted === null) return;
    const question = noted.question;
    if (noted.element.isConnected) {
      const shown = shownQuestion.current;
      if (question !== shown) {
        paneFocus.current = { element: noted.element, pane: noted.pane, question: shown };
      }
      return;
    }
    noted.leave ??= {
      own: question !== undefined && ownSend.tookRow(question),
      taken: question !== undefined && readerTook(question),
    };
    const stop = lostFocusStop();
    if (stop === undefined) return;
    paneFocus.current = null;
    const ownLeave = noted.leave.own;
    const taken = noted.leave.taken || (question !== undefined && readerTook(question));
    if (stop === null) {
      focusEmptyList(listScroller.current, ownLeave || taken);
      return;
    }
    const step = readerStep.current;
    const stepped = step !== null && step.from === question && step.to === paneSelection.paneId;
    if (
      ownLeave ||
      (changedStrip && question === paneSelection.paneId && noted.pane === paneRef.current) ||
      (paneSelection.paneId !== question && (taken || stepped) && pressMadeIn(noted.pane))
    ) {
      stop.focus({ preventScroll: true });
    }
  });
  // The hand-off of a list row that held the reader's focus (`rowFocus`) once a commit has taken
  // it away: where the row's own Send took it out (`ownSend.tookRow` at that commit, or
  // `rowGone` kept from a commit that drew no column to the next), it moves the focus with no
  // scroll to the column's stop, from which the column's own hand-off above decides again as the
  // column goes, or below the split width to where the row stood among the rows (`landWhereRowStood`).
  // Where the commit draws no column or view stop, it moves a loss of the reader's to the list's
  // own stop where the list holds no row (`focusEmptyList`; `components/focus-place.ts`'s doc has
  // the rule).
  /** The row the hand-off below found gone at a commit that drew no column yet, its own Send
   *  letting it leave: the decision that hand-off keeps for the commit that draws the column's
   *  focus stop. Null at every other commit. */
  const rowGone = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    modeNow.current = mode;
    const noted = rowFocus.current;
    const id = noted?.dataset.inboxRow;
    const leaves =
      noted?.isConnected === false &&
      id !== undefined &&
      (rowGone.current === noted || ownSend.tookRow(id));
    rowGone.current = null;
    const list = listScroller.current;
    if (leaves && mode === "columns") {
      const stop = lostFocusStop();
      if (stop === undefined) {
        rowGone.current = noted;
        return;
      }
      stop?.focus({ preventScroll: true });
    } else if (leaves && mode === "list" && list !== null && focusLost()) {
      landWhereRowStood(list, rowFocusPlace.current, "rows");
    }
    if (noted?.isConnected === false && paneScroller() === null) {
      focusEmptyList(list, leaves || (id !== undefined && readerTook(id)));
    }
    rowFocus.current = rowAround(controlBehind(regionRef.current, document.activeElement));
    rowFocusPlace.current = mode === "list" ? placeAmongRows(list, rowFocus.current) : -1;
  });
  return {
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
  };
}
