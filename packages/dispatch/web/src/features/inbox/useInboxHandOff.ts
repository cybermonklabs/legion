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
import { closestMatching } from "../shell/roving";
import { changeAskOf, landAfterChangeEnd } from "./change-ends";
import { ROW_SELECTOR } from "./inbox-row";
import type { InboxListRow } from "./list-row";
import type { PhoneMore } from "./PhoneReadingView";
import type { PaneSelection } from "./pane-selection";
import type { InboxDismissRow } from "./useInboxDismiss";

const dismissSelector = "[data-inbox-dismiss]";

type ItemPlace = {
  element: Element;
  container: HTMLElement;
  index: number;
  ask: boolean;
} & ({ kind: "row" } | { kind: "pane"; id: string });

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
  changeEndedByReader,
  dismissRows,
  inboxRef,
  listScroller,
  mode,
  ownSendLeaving,
  paneRef,
  paneScroller,
  paneSelection,
  reach,
  readerTook,
  rowFocusPending,
  rows,
}: {
  answerRecorded: (id: string) => boolean;
  byId: ReadonlyMap<string, InboxListRow>;
  /** Whether the reader's own act ended a change of the answer of the ask item `id` holds, while
   *  that act's press is live (`changeEndedByReader` in `Inbox.tsx`). */
  changeEndedByReader: (id: string) => boolean;
  dismissRows: (rows: readonly InboxDismissRow[]) => void;
  inboxRef: RefObject<HTMLElement | null>;
  listScroller: RefObject<HTMLElement | null>;
  mode: "cards" | "columns" | "list" | "reading";
  /** Whether the reader's own write on item `id` lets it leave (`InboxOwnSend.leaving`): a form
   *  that write takes away lands through the Inbox's own-send landing (`landAfterOwnSend`). */
  ownSendLeaving: (id: string) => boolean;
  paneRef: RefObject<HTMLElement | null>;
  paneScroller: () => HTMLElement | null;
  paneSelection: Pick<PaneSelection, "id" | "nextAfterSelected">;
  reach: PhoneMore["reach"];
  /** Whether the Dismissed window still owns a focus request for a row, which it lands once it
   *  draws that row (`DismissedWindowHandle`'s `focusTarget`). A move of the focus meanwhile
   *  cancels that request. */
  rowFocusPending: () => boolean;
  rows: () => readonly HTMLElement[];
  /** Whether the reader caused item `id` to go (`readerTook` in `Inbox.tsx`): a write of theirs
   *  took it, or their own act ended the change the column kept it for, once the column no longer
   *  shows it. The one cause this hand-off accepts for an item's loss; a live press with no such
   *  record, such as a Reply out or a write Dispatch refused, is none. */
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
  /** The press live at a loss of the item that the reader did not cause (`readerTook`). This
   *  owner answers that loss by moving nothing, so the held-control watch, which asks it after
   *  the commit, does not walk the focus on while that press lives. */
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
    // An item no row of the list drew when the focus came to it - one the column kept past the
    // list, or a Dismissed-window row not drawn then - stood at no row (`index` -1): the row the
    // column moves to is its place now, and the walk back starts there.
    const next = place.kind === "pane" && place.index < 0 ? nextItemOf(place) : undefined;
    const moved =
      next === undefined ? undefined : remaining.find((row) => row.dataset.inboxRow === next);
    const clips = new Map<Element, boolean>();
    if (moved !== undefined && inSightNow(moved, clips)) return moved;
    const start =
      moved === undefined
        ? Math.min(Math.max(place.index, 0), remaining.length - 1)
        : remaining.indexOf(moved);
    for (let at = start; at >= 0; at -= 1) {
      const row = remaining[at];
      if (row !== undefined && inSightNow(row, clips)) return row;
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
    // A control can go without its item going. Leave that loss to the local walk or dialog return.
    const gone =
      place.kind === "row"
        ? !place.container.isConnected
        : answerRecorded(place.id) ||
          place.id !== paneSelection.id ||
          place.container !== paneRef.current ||
          !byId.has(place.id);
    if (!gone) return false;
    // Only the reader's own act takes the item (`readerTook`). Their act that ended a change of
    // its answer while the column still shows it (`changeEndedByReader`, which `readerTook`
    // answers only once the column no longer shows the item) took only the change form: the focus
    // lands as Done's swap lands it (`landAfterChangeEnd`). Any other loss of an item the reader
    // did not take - another write's removal of its row - leaves the focus on the body, whatever
    // press of theirs is live.
    if (itemId === undefined || !readerTook(itemId)) {
      const column = paneRef.current;
      if (
        itemId !== undefined &&
        place.kind === "pane" &&
        column !== null &&
        changeEndedByReader(itemId) &&
        landAfterChangeEnd(column, changeAskOf(itemId), pressOfWrite())
      ) {
        return true;
      }
      passiveLoss.current = pressOfWrite();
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
      itemPlace.current = {
        kind: "pane",
        element,
        id,
        container: paneRef.current,
        index: rows().findIndex((row) => row.dataset.inboxRow === id),
        ask: byId.get(id)?.kind === "ask",
      };
    } else {
      const row = closestMatching(element, ROW_SELECTOR);
      const id = row?.dataset.inboxRow;
      const index = row === null ? -1 : rows().indexOf(row);
      itemPlace.current =
        row === null || index < 0
          ? null
          : {
              kind: "row",
              element,
              container: row,
              index,
              ask: id !== undefined && byId.get(id)?.kind === "ask",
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
