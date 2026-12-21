/** Hands on the Inbox focus when the reader's write removes a row or the item in the pane. */
import {
  type FocusEvent,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

import { CONTROL, controlIn } from "../../components/control-names";
import {
  ARM_ON_PRESS,
  armHandOff,
  causedByReader,
  focusLost,
  focusNoScroll,
  holdHandOff,
  inSightNow,
  keepFocusThroughRedraw,
  landFirstInSight,
  landNearest,
  lostInSight,
  pressMadeIn,
  pressOfWrite,
  pressOnRowMark,
  useFocusLossOwner,
  useFocusPlace,
  type WritePress,
} from "../../components/focus-place";
import { ASK_CHANGE_ANSWER_SELECTOR } from "../ask-body/AskCompletionCard";
import { closestMatching } from "../shell/roving";
import { askMovedTo, changedAskOf } from "./answer-changes";
import { ROW_SELECTOR } from "./inbox-row";
import { changeEndAfterKeep, pressAfterKeep } from "./keep-start";
import { type InboxListRow, rowId } from "./list-row";
import type { PhoneMore } from "./PhoneReadingView";
import type { PaneSelection } from "./pane-selection";
import type { InboxDismissRow } from "./useInboxDismiss";

const dismissSelector = "[data-inbox-dismiss]";

type ItemPlace = {
  element: Element;
  container: HTMLElement;
  ask: boolean;
  /** The ask a change on the item changes (`changedAskOf`), as the list held the item, or the
   *  column kept it past the list, when the focus came to it: a read that lists that ask under
   *  another row id moved the item there. */
  changes: string | undefined;
} & ({ kind: "row"; index: number } | { kind: "pane"; id: string });

type PanePlace = Extract<ItemPlace, { kind: "pane" }>;

type HandOff = {
  next: string;
  press: WritePress;
  release: () => void;
  target: "dismiss" | "scroller";
};

export function useInboxHandOff({
  answerRecorded,
  byId,
  dismissRows,
  inboxRef,
  listScroller,
  mode,
  ownSendLeaving,
  paneRef,
  paneScroller,
  paneSelection,
  reach,
  rowFocusPending,
  rows,
  readerTook,
}: {
  answerRecorded: (id: string) => boolean;
  byId: ReadonlyMap<string, InboxListRow>;
  dismissRows: (rows: readonly InboxDismissRow[]) => void;
  inboxRef: RefObject<HTMLElement | null>;
  listScroller: RefObject<HTMLElement | null>;
  mode: "cards" | "columns" | "list" | "reading";
  /** Whether the reader's own write on item `id` lets it leave (`InboxOwnSend.leaving`): a form
   *  that write takes away lands through the Inbox's own-send landing (`landAfterOwnSend`). */
  ownSendLeaving: (id: string) => boolean;
  paneRef: RefObject<HTMLElement | null>;
  paneScroller: () => HTMLElement | null;
  paneSelection: Pick<PaneSelection, "id" | "keepBegun" | "nextAfterSelected" | "retained">;
  reach: PhoneMore["reach"];
  /** Whether the Dismissed window still owns a focus request for a row, which it lands once it
   *  draws that row (`DismissedWindowHandle`'s `focusTarget`). A move of the focus meanwhile
   *  cancels that request. */
  rowFocusPending: () => boolean;
  rows: () => readonly HTMLElement[];
  /** Whether the reader's act took item `id` (`readerTook` in `Inbox.tsx`): the one cause this
   *  hand-off accepts for an item's loss. A live press with no such record, such as a Reply out or
   *  a write Dispatch refused, is none. */
  readerTook: (id: string) => boolean;
}) {
  const keyDismiss = useRef<WritePress>(null);
  /** Whether the reader's last press was a pointer's rather than a key's. */
  const pressByPointer = useRef(false);
  useEffect(() => {
    const byPointer = () => {
      pressByPointer.current = true;
    };
    const byKey = () => {
      pressByPointer.current = false;
    };
    document.addEventListener("pointerdown", byPointer, true);
    document.addEventListener("keydown", byKey, true);
    return () => {
      document.removeEventListener("pointerdown", byPointer, true);
      document.removeEventListener("keydown", byKey, true);
    };
  }, []);
  const readingHandOff = useRef<HandOff | null>(null);
  const itemPlace = useRef<ItemPlace | null>(null);
  const ownSendLoss = useRef<WritePress>(null);
  /** The press live at a loss of the item that the reader's act did not take (`readerTook`).
   *  This owner answers that loss by moving nothing, so the held-control watch, which asks it
   *  after the commit, does not walk the focus on while that press lives. */
  const passiveLoss = useRef<WritePress>(null);

  const clearReadingHandOff = useCallback(() => {
    readingHandOff.current?.release();
    readingHandOff.current = null;
  }, []);

  // The item can leave a commit before the next pane is drawn.
  const nextItemOf = (place: PanePlace) =>
    paneSelection.id === place.id ? paneSelection.nextAfterSelected() : paneSelection.id;

  const nextPaneControl = (place: PanePlace, target: HandOff["target"]) => {
    const next = nextItemOf(place);
    const row = next === undefined ? undefined : byId.get(next);
    if (
      next !== undefined &&
      row !== undefined &&
      (target === "scroller" || row.kind === "thread")
    ) {
      if (target === "scroller" && paneRef.current !== null && paneSelection.id === next) {
        return paneScroller() ?? inboxRef.current;
      }
      // The Inbox holds the focus only until the next item's pane is drawn (`readingHandOff`
      // below), never as the final fallback; a focus that is already there was never lost, and
      // the list's own stop does not take it.
      clearReadingHandOff();
      const press = pressOfWrite();
      readingHandOff.current = { next, press, release: holdHandOff(press), target };
      return inboxRef.current;
    }
    // With no next pane and no rows, every reader-caused loss ends at the list's own stop.
    return mode === "columns" || listScroller.current?.querySelector(ROW_SELECTOR) === null
      ? (listScroller.current ?? inboxRef.current)
      : inboxRef.current;
  };

  const replacementOf = (place: ItemPlace): HTMLElement | null => {
    if (place.kind === "pane") {
      const press = pressOfWrite();
      if (press !== null && keyDismiss.current === press) {
        keyDismiss.current = null;
        return nextPaneControl(place, "scroller");
      }
      if (mode === "reading") {
        return nextPaneControl(
          place,
          place.element.matches(dismissSelector) ? "dismiss" : "scroller"
        );
      }
      if (mode === "list") {
        return listScroller.current?.querySelector(ROW_SELECTOR) === null
          ? listScroller.current
          : inboxRef.current;
      }
      // Beside the list, an ask, and a thread a pointer's press took away, hand the focus to the
      // next item's scroller; a thread a key took away hands it to the row now at its place.
      if (place.ask || pressByPointer.current) return nextPaneControl(place, "scroller");
    }
    const remaining = rows();
    if (remaining.length === 0) return listScroller.current ?? inboxRef.current;
    const clips = new Map<Element, boolean>();
    if (place.kind === "pane") {
      // An item the column showed stood where the selection moves on from: the row the column
      // moves to (`nextAfterSelected`, read off the list as it stood while it held the item) is
      // its place now, whether the item was listed when the focus came to it or kept past the
      // list. With none to move to, the first row in sight from the top.
      const next = nextItemOf(place);
      const at =
        next === undefined ? -1 : remaining.findIndex((row) => row.dataset.inboxRow === next);
      const found = (at < 0 ? remaining : remaining.slice(0, at + 1).reverse()).find((row) =>
        inSightNow(row, clips)
      );
      if (found !== undefined) return found;
    } else {
      for (let at = Math.min(place.index, remaining.length - 1); at >= 0; at -= 1) {
        const row = remaining[at];
        if (row !== undefined && inSightNow(row, clips)) return row;
      }
    }
    // The bar's display menu, or **More** where the bar holds it below 640 px of its width.
    const inbox = inboxRef.current;
    const view =
      place.kind === "row" && place.ask && inbox !== null
        ? (controlIn(inbox, CONTROL.displayMenu) ?? controlIn(inbox, CONTROL.moreMenu))
        : null;
    return view ?? listScroller.current ?? inbox;
  };

  const readItemLoss = (): boolean => {
    const ownPress = ownSendLoss.current;
    if (ownPress !== null) {
      if (pressOfWrite() === ownPress && focusLost()) return true;
      ownSendLoss.current = null;
    }
    const passivePress = passiveLoss.current;
    if (passivePress !== null) {
      if (pressOfWrite() === passivePress && focusLost()) return true;
      passiveLoss.current = null;
    }
    const place = itemPlace.current;
    // A later press must not take responsibility for a loss this owner answers or declines now.
    if (place !== null && !place.element.isConnected) itemPlace.current = null;
    // Any move of the focus now, here or through the held-control watch that asks this owner
    // after the commit, would cancel the window's request. So the loss is the window's, whatever
    // item `place` names: `j`/`k` and the phone's Next and Previous change the pane's item with no
    // focus event, and a held control can leave out of sight.
    if (focusLost() && rowFocusPending()) return true;
    if (place === null || place.element.isConnected) return false;
    if (!lostInSight(place.element) || !focusLost()) return false;
    // A row the reader's own write took away and a form it took from the pane land by the
    // Inbox's own-send rule (`landAfterOwnSend`). Keep that ownership until its queued landing
    // places focus, or the press ends: the held-control watcher must not place focus first.
    const itemId = place.kind === "pane" ? place.id : place.container.dataset.inboxRow;
    const ownLanding = place.kind === "row" || place.element.closest("form") !== null;
    if (itemId !== undefined && ownLanding && ownSendLeaving(itemId)) {
      ownSendLoss.current = pressOfWrite();
      return ownSendLoss.current !== null;
    }
    // The reader's own act ended the change of the ask in an item the column still shows: the
    // form, or the card Done drew for the change, went with it, and the focus goes to that ask's
    // Change answer in the column, else to the column's scroller - the control now at its place.
    // Under a press live before the column began keeping the item, it took nothing it shows.
    if (place.kind === "pane" && place.container === paneRef.current) {
      const shown = paneSelection.retained();
      const askId =
        shown !== undefined && rowId(shown) === place.id ? changedAskOf(shown) : undefined;
      const press =
        askId === undefined ? null : changeEndAfterKeep(paneSelection.keepBegun(place.id), askId);
      if (askId !== undefined && press !== null) {
        const id = CSS.escape(askId);
        const target =
          place.container.querySelector<HTMLElement>(
            `[data-ask-card="${id}"] ${ASK_CHANGE_ANSWER_SELECTOR}, [data-ask-record="${id}"] ${ASK_CHANGE_ANSWER_SELECTOR}`
          ) ?? paneScroller();
        if (target !== null && focusNoScroll(target)) {
          keepFocusThroughRedraw(press, target);
          return true;
        }
      }
    }
    // A control can go without its item going. Leave that loss to the local walk or dialog return.
    const gone =
      place.kind === "row"
        ? !place.container.isConnected
        : answerRecorded(place.id) ||
          place.id !== paneSelection.id ||
          place.container !== paneRef.current ||
          !byId.has(place.id);
    if (!gone) return false;
    // Only the reader's act takes the item (`readerTook`). In an item the column still shows past
    // the list, a press made after the keep began is their own act on what they see that took no
    // item: their control's own walk answers that loss, as in a listed item. Any other loss of an
    // item the reader did not take - another write's removal of its row, or the end of a press made
    // before the keep - leaves the focus on the body, whatever press of theirs is live.
    if (itemId === undefined || !readerTook(itemId)) {
      const press = pressOfWrite();
      // An item the column keeps past the list, or whose keep this commit ended, leaves as above:
      // what the list drew for its ask meanwhile did not move it.
      const moved =
        itemId === undefined || paneSelection.keepBegun(itemId) !== undefined
          ? undefined
          : askMovedTo(byId.values(), place.changes, itemId);
      if (moved !== undefined) {
        // The item moved rather than left: the focus follows it, to its row beside the column and
        // to its scroller below it.
        const target =
          mode === "reading" && place.kind === "pane"
            ? nextPaneControl(place, "scroller")
            : (rows().find((row) => row.dataset.inboxRow === moved) ?? null);
        if (target !== null && landAt(place, target, press)) return true;
      }
      const shown = paneSelection.retained();
      if (
        place.kind === "pane" &&
        place.container === paneRef.current &&
        shown !== undefined &&
        rowId(shown) === place.id &&
        pressAfterKeep(paneSelection.keepBegun(place.id), press)
      ) {
        return false;
      }
      passiveLoss.current = press;
      return true;
    }
    // Leave presses on a row's mark to the selection hand-off.
    if (pressOnRowMark()) return false;
    const press = pressOfWrite();
    if (press === null || !(causedByReader(place.element) || pressMadeIn(place.container))) {
      return false;
    }
    const target = replacementOf(place);
    if (target === null) return false;
    return landAt(place, target, press);
  };
  /** Lands the focus a loss of `place` took on `target`, under `press`. */
  const landAt = (place: ItemPlace, target: HTMLElement, press: WritePress): boolean => {
    // The Inbox and its list are stops only while they hold a focus handed to them, as
    // `focusOwnStop` makes them, so a press between the rows still leaves the focus where it put
    // it.
    const madeStop =
      (target === inboxRef.current || target === listScroller.current) &&
      !target.hasAttribute("tabindex");
    if (madeStop) target.tabIndex = -1;
    const landed =
      place.kind === "pane" ? focusNoScroll(target) : landFirstInSight([target]) !== null;
    if (madeStop && !landed) target.removeAttribute("tabindex");
    if (landed) keepFocusThroughRedraw(press, target);
    return landed;
  };
  useFocusLossOwner(inboxRef, readItemLoss);

  useLayoutEffect(() => {
    readItemLoss();
  });

  useLayoutEffect(() => {
    const handoff = readingHandOff.current;
    if (handoff === null) return;
    if (pressOfWrite() !== handoff.press) {
      clearReadingHandOff();
      return;
    }
    if (paneSelection.id !== handoff.next) return;
    const pane = paneRef.current;
    if (pane === null) return;
    const canFinish = () =>
      readingHandOff.current === handoff &&
      pressOfWrite() === handoff.press &&
      document.activeElement === inboxRef.current &&
      paneRef.current === pane;
    const finish = (control: HTMLElement) => {
      if (!canFinish() || !pane.contains(control)) return;
      // On a phone, reach opens More before calling back to focus its button.
      reach(control, (target) => {
        if (!canFinish() || !pane.contains(target)) return;
        if (landNearest(target)) keepFocusThroughRedraw(handoff.press, target);
        clearReadingHandOff();
      });
    };
    const selector = `[data-inbox-dismiss="${CSS.escape(handoff.next)}"]`;
    const control =
      handoff.target === "scroller" ? paneScroller() : pane.querySelector<HTMLElement>(selector);
    if (control !== null) finish(control);
    else if (handoff.target === "dismiss") {
      // The phone's More slot is set by a ref at mount. Its portal draws in the resulting
      // child commit, so read it again after the layout updates from this commit finish.
      queueMicrotask(() => {
        if (!canFinish()) return;
        const button = pane.querySelector<HTMLElement>(selector);
        if (button !== null) finish(button);
      });
    }
  });

  const noteFocus = useFocusPlace(
    (element) =>
      paneRef.current?.contains(element) ? null : closestMatching(element, ROW_SELECTOR),
    (container) => (container instanceof HTMLElement && container.isConnected ? container : null),
    undefined,
    // A row the reader's own write lets leave is the Inbox's own-send landing's to hand on.
    (container) => {
      const id = container instanceof HTMLElement ? container.dataset.inboxRow : undefined;
      return id !== undefined && ownSendLeaving(id);
    }
  );

  const noteItemFocus = (event: FocusEvent) => {
    const element = event.target;
    if (paneSelection.id !== undefined && paneRef.current?.contains(element)) {
      const id = paneSelection.id;
      // The list no longer holds a row the column keeps past it.
      const kept = paneSelection.retained();
      const item = byId.get(id) ?? (kept !== undefined && rowId(kept) === id ? kept : undefined);
      itemPlace.current = {
        kind: "pane",
        element,
        id,
        container: paneRef.current,
        ask: item?.kind === "ask",
        changes: item === undefined ? undefined : changedAskOf(item),
      };
    } else {
      const row = closestMatching(element, ROW_SELECTOR);
      const id = row?.dataset.inboxRow;
      const index = row === null ? -1 : rows().indexOf(row);
      const listed = id === undefined ? undefined : byId.get(id);
      itemPlace.current =
        row === null || index < 0
          ? null
          : {
              kind: "row",
              element,
              container: row,
              index,
              ask: listed?.kind === "ask",
              changes: listed === undefined ? undefined : changedAskOf(listed),
            };
    }
    noteFocus(event);
  };

  useEffect(() => {
    const dropWhereFocusLands = () => {
      if (document.activeElement !== inboxRef.current) clearReadingHandOff();
    };
    document.addEventListener("focusin", dropWhereFocusLands);
    return () => {
      document.removeEventListener("focusin", dropWhereFocusLands);
      clearReadingHandOff();
    };
  }, [clearReadingHandOff, inboxRef]);

  const dismissThread = (named: InboxDismissRow, keyTarget?: EventTarget | null) => {
    if (keyTarget instanceof Element && inboxRef.current?.contains(keyTarget)) {
      armHandOff(keyTarget, inboxRef.current);
      keyDismiss.current = pressOfWrite();
    }
    dismissRows([named]);
  };

  return {
    noteFocus: noteItemFocus,
    dismissThread,
    pressHandlers: ARM_ON_PRESS,
  };
}
