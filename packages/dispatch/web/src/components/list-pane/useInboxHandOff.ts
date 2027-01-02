import {
  type FocusEvent,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

import { ASK_CHANGE_ANSWER_SELECTOR } from "../../features/ask-body/AskCompletionCard";
import { askMovedTo, changedAskOf } from "../../features/inbox/answer-changes";
import { ROW_SELECTOR } from "../../features/inbox/inbox-row";
import { landAmongRows } from "../../features/inbox/send-form-landing";
import { closestMatching } from "../../lib/roving";
import { CONTROL, controlIn } from "../control-names";
import {
  ARM_ON_PRESS,
  armAcceptedHandOff,
  causedByReader,
  controlBehind,
  focusLost,
  focusNoScroll,
  focusOwnStop,
  holdHandOff,
  inSightNow,
  keepFocusThroughRedraw,
  landFirstInSight,
  landNearest,
  lostInSight,
  outOfSight,
  pressMadeIn,
  pressOfWrite,
  pressOnRowMark,
  pressYields,
  stopFollowing,
  useFocusLossOwner,
  useFocusPlace,
  type WritePress,
} from "../focus-place";
import { changeEndAfterKeep, pressAfterKeep } from "./keep-start";
import type { InboxDismissRow } from "./list-types";
import type { PaneSelection } from "./pane-selection";
import { PANE_CONTENT_SELECTOR } from "./ReadingView";
import type { ListRow } from "./selection-place";

const dismissSelector = "[data-inbox-dismiss]";

type ItemPlace = {
  element: Element;
  container: HTMLElement;
  ask: boolean;
  changes: string | undefined;
} & ({ kind: "row"; index: number } | { kind: "pane"; id: string; dialog: Element | undefined });

type PanePlace = Extract<ItemPlace, { kind: "pane" }>;

function dialogIn(pane: HTMLElement, element: Element): Element | undefined {
  const dialog = element.closest('[role="dialog"]');
  return dialog !== null && pane.contains(dialog) ? dialog : undefined;
}

type HandOff = {
  next: string;
  press: WritePress;
  release: () => void;
  readonly preventScroll: boolean;
  target: "dismiss" | "scroller";
};

export function useInboxHandOff<Row extends ListRow>({
  answerRecorded,
  byId,
  dismissRows,
  focusEndsWithPress,
  inboxRef,
  listScroller,
  mode,
  ownSendLeaving,
  paneRef,
  paneScroller,
  paneSelection,
  rowFocusPending,
  rows,
  readerTook,
}: {
  answerRecorded: (id: string) => boolean;
  byId: ReadonlyMap<string, Row>;
  dismissRows: (rows: readonly InboxDismissRow[]) => void;
  focusEndsWithPress: boolean;
  inboxRef: RefObject<HTMLElement | null>;
  listScroller: RefObject<HTMLElement | null>;
  mode: "cards" | "columns" | "list" | "reading";
  ownSendLeaving: (id: string) => boolean;
  paneRef: RefObject<HTMLElement | null>;
  paneScroller: () => HTMLElement | null;
  paneSelection: Pick<
    PaneSelection<Row>,
    "id" | "keepBegun" | "nextAfterSelected" | "paneId" | "retainedRow"
  >;
  rowFocusPending: () => boolean;
  rows: () => readonly HTMLElement[];
  readerTook: (id: string) => boolean;
}) {
  const keyDismiss = useRef<WritePress>(null);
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
  const passiveLoss = useRef<WritePress>(null);
  const awaitedLoss = useRef<WritePress>(null);

  const clearReadingHandOff = useCallback(() => {
    readingHandOff.current?.release();
    readingHandOff.current = null;
  }, []);

  const nextItemOf = (place: PanePlace) =>
    paneSelection.id === place.id ? paneSelection.nextAfterSelected() : paneSelection.id;

  const nextPaneControl = (place: PanePlace, target: HandOff["target"], preventScroll = false) => {
    const next = nextItemOf(place);
    const row = next === undefined ? undefined : byId.get(next);
    if (
      next !== undefined &&
      row !== undefined &&
      (target === "scroller" || row.kind === "thread")
    ) {
      if (target === "scroller" && paneRef.current !== null && paneSelection.paneId === next) {
        return paneScroller() ?? inboxRef.current;
      }
      clearReadingHandOff();
      const press = pressOfWrite();
      readingHandOff.current = { next, press, preventScroll, release: holdHandOff(press), target };
      return inboxRef.current;
    }
    return mode === "columns" || listScroller.current?.querySelector(ROW_SELECTOR) === null
      ? (listScroller.current ?? inboxRef.current)
      : inboxRef.current;
  };

  const rowsBeside = (place: ItemPlace): readonly HTMLElement[] =>
    place.kind === "row" ? rows().filter((row) => row !== place.container) : rows();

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
      if (place.ask || pressByPointer.current) return nextPaneControl(place, "scroller");
    }
    const remaining = rowsBeside(place);
    if (remaining.length === 0) return listScroller.current ?? inboxRef.current;
    const clips = new Map<Element, boolean>();
    if (place.kind === "pane") {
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
    const awaitedPress = awaitedLoss.current;
    if (awaitedPress !== null) {
      if (pressOfWrite() === awaitedPress && focusLost()) return true;
      awaitedLoss.current = null;
    }
    const place = itemPlace.current;
    if (place !== null && !place.element.isConnected) itemPlace.current = null;
    if (focusLost() && rowFocusPending()) return true;
    if (place === null || place.element.isConnected) return false;
    if (place.kind === "pane" && place.dialog?.isConnected) return false;
    const scrolledAway = outOfSight(place.element);
    if ((!scrolledAway && !lostInSight(place.element)) || !focusLost()) return false;
    const itemId = place.kind === "pane" ? place.id : place.container.dataset.inboxRow;
    const ownLanding = place.kind === "row" || place.element.closest("form") !== null;
    if (itemId !== undefined && ownLanding && ownSendLeaving(itemId)) {
      ownSendLoss.current = pressOfWrite();
      return ownSendLoss.current !== null;
    }
    if (place.kind === "pane" && place.container === paneRef.current) {
      const shown = paneSelection.retainedRow(place.id);
      const askId = shown === undefined ? undefined : changedAskOf(shown);
      const press =
        askId === undefined ? null : changeEndAfterKeep(paneSelection.keepBegun(place.id), askId);
      if (askId !== undefined && press !== null) {
        const id = CSS.escape(askId);
        const changeAnswer = `[data-ask-card="${id}"] ${ASK_CHANGE_ANSWER_SELECTOR}, [data-ask-record="${id}"] ${ASK_CHANGE_ANSWER_SELECTOR}`;
        const container = place.container;
        const drawn = scrolledAway ? null : container.querySelector<HTMLElement>(changeAnswer);
        if (
          drawn === null &&
          !scrolledAway &&
          container.querySelector(`${PANE_CONTENT_SELECTOR}:empty`) !== null
        ) {
          awaitedLoss.current = press;
          requestAnimationFrame(() => {
            awaitedLoss.current = null;
            const later = container.querySelector<HTMLElement>(changeAnswer) ?? paneScroller();
            if (later !== null && focusLost() && focusNoScroll(later)) {
              keepFocusThroughRedraw(press, later);
            }
          });
          return true;
        }
        const target = drawn ?? paneScroller();
        if (target !== null && focusNoScroll(target)) {
          keepFocusThroughRedraw(press, target);
          return true;
        }
      }
    }
    const answeredCard =
      place.kind === "row" &&
      !place.ask &&
      mode === "cards" &&
      itemId !== undefined &&
      answerRecorded(itemId) &&
      readerTook(itemId);
    const gone =
      place.kind === "row"
        ? answeredCard || !place.container.isConnected
        : answerRecorded(place.id) ||
          place.id !== paneSelection.paneId ||
          place.container !== paneRef.current ||
          !byId.has(place.id);
    if (!gone) return false;
    if (itemId === undefined || !readerTook(itemId)) {
      const press = pressOfWrite();
      const moved =
        itemId === undefined || paneSelection.keepBegun(itemId) !== undefined
          ? undefined
          : askMovedTo(byId.values(), place.changes, itemId);
      if (moved !== undefined && !scrolledAway) {
        const target =
          mode === "reading" && place.kind === "pane"
            ? nextPaneControl(place, "scroller")
            : (rows().find((row) => row.dataset.inboxRow === moved) ?? null);
        if (target !== null && landAt(place, target, press)) return true;
      }
      if (
        place.kind === "pane" &&
        place.container === paneRef.current &&
        paneSelection.retainedRow(place.id) !== undefined &&
        pressAfterKeep(paneSelection.keepBegun(place.id), press)
      ) {
        return false;
      }
      if (!focusEndsWithPress) return false;
      passiveLoss.current = press;
      stopFollowing(press);
      return true;
    }
    if (pressOnRowMark() || pressYields()) return false;
    const press = pressOfWrite();
    if (press === null || !(causedByReader(place.element) || pressMadeIn(place.container))) {
      return false;
    }
    if (scrolledAway) {
      const target =
        place.kind === "pane"
          ? nextPaneControl(place, "scroller", true)
          : (listScroller.current ?? inboxRef.current);
      if (target === null) return false;
      focusOwnStop(target);
      if (document.activeElement !== target) return false;
      keepFocusThroughRedraw(press, target);
      return true;
    }
    if (place.kind === "row" && mode === "cards" && answerRecorded(itemId)) {
      const landed = landAmongRows(rowsBeside(place), place.index, "controls");
      if (landed !== null) {
        keepFocusThroughRedraw(press, landed);
        return true;
      }
    }
    const target = replacementOf(place);
    if (target === null) return false;
    return landAt(place, target, press);
  };
  const landAt = (place: ItemPlace, target: HTMLElement, press: WritePress): boolean => {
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
    if (paneSelection.paneId !== handoff.next) return;
    const pane = paneRef.current;
    if (pane === null) return;
    const canFinish = () =>
      readingHandOff.current === handoff &&
      pressOfWrite() === handoff.press &&
      document.activeElement === inboxRef.current &&
      paneRef.current === pane;
    const finish = (control: HTMLElement) => {
      if (!canFinish() || !pane.contains(control)) return;
      const landed = handoff.preventScroll ? focusNoScroll(control) : landNearest(control);
      if (landed) keepFocusThroughRedraw(handoff.press, control);
      clearReadingHandOff();
    };
    const selector = `[data-inbox-dismiss="${CSS.escape(handoff.next)}"]`;
    const control =
      handoff.target === "scroller" ? paneScroller() : pane.querySelector<HTMLElement>(selector);
    if (control !== null) finish(control);
    else if (handoff.target === "dismiss") {
      queueMicrotask(() => {
        if (!canFinish()) return;
        const button = pane.querySelector<HTMLElement>(selector);
        if (button !== null) finish(button);
      });
    }
  });

  const noteFocus = useFocusPlace(
    (element) => {
      const control = controlBehind(inboxRef.current, element);
      return paneRef.current?.contains(control) ? null : closestMatching(control, ROW_SELECTOR);
    },
    (container) => (container instanceof HTMLElement && container.isConnected ? container : null),
    undefined,
    (container) => {
      const id = container instanceof HTMLElement ? container.dataset.inboxRow : undefined;
      return (
        (id !== undefined && ownSendLeaving(id)) ||
        (passiveLoss.current !== null && passiveLoss.current === pressOfWrite())
      );
    }
  );

  const noteItemFocus = (event: FocusEvent) => {
    const element = event.target;
    const control = controlBehind(inboxRef.current, element);
    if (paneSelection.paneId !== undefined && paneRef.current?.contains(control)) {
      const id = paneSelection.paneId;
      const item = byId.get(id) ?? paneSelection.retainedRow(id);
      itemPlace.current = {
        kind: "pane",
        element,
        id,
        container: paneRef.current,
        dialog: dialogIn(paneRef.current, element),
        ask: item?.kind === "ask",
        changes: item === undefined ? undefined : changedAskOf(item),
      };
    } else {
      const row = closestMatching(control, ROW_SELECTOR);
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
      armAcceptedHandOff(keyTarget, inboxRef.current);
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
