/** Hands on the Inbox focus when the reader's write removes a row or the item in the pane. */
import {
  type FocusEvent,
  type RefObject,
  type SyntheticEvent,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

import {
  armHandOff,
  armOnPress,
  finishFocusPlace,
  holdHandOff,
  inSightNow,
  pressOfWrite,
  useFocusPlace,
  type WritePress,
} from "../../components/focus-place";
import { closestMatching } from "../shell/roving";
import { ROW_SELECTOR } from "./inbox-row";
import type { InboxListRow } from "./list-row";
import type { PhoneMore } from "./PhoneReadingView";
import type { PaneSelection } from "./pane-selection";
import type { InboxDismissRow } from "./useInboxDismiss";

const dismissSelector = "[data-inbox-dismiss]";
const dialogSelector = '[role="dialog"]';

type ItemPlace =
  | { kind: "row"; index: number; ask: boolean }
  | { kind: "pane"; id: string; container: Element; index: number; ask: boolean };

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
  leftByReader,
  listScroller,
  mode,
  paneRef,
  paneScroller,
  paneSelection,
  reach,
  rows,
}: {
  answerRecorded: (id: string) => boolean;
  byId: ReadonlyMap<string, InboxListRow>;
  dismissRows: (rows: readonly InboxDismissRow[]) => void;
  inboxRef: RefObject<HTMLElement | null>;
  leftByReader: (id: string) => boolean;
  listScroller: RefObject<HTMLElement | null>;
  mode: "cards" | "columns" | "list" | "reading";
  paneRef: RefObject<HTMLElement | null>;
  paneScroller: () => HTMLElement | null;
  paneSelection: Pick<PaneSelection, "id" | "nextAfterSelected">;
  reach: PhoneMore["reach"];
  rows: () => readonly HTMLElement[];
}) {
  const keyDismiss = useRef<WritePress>(null);
  const readingHandOff = useRef<HandOff | null>(null);
  const itemPlace = useRef<ItemPlace | null>(null);

  const clearReadingHandOff = useCallback(() => {
    readingHandOff.current?.release();
    readingHandOff.current = null;
  }, []);

  const containerOf = (element: Element): Element | null => {
    const pane = paneRef.current;
    const item = pane?.contains(element) ? pane : closestMatching(element, ROW_SELECTOR);
    if (item === null) return null;
    // The confirmation is a region of its own until it goes with the item.
    const dialog = element.closest(dialogSelector);
    if (dialog !== null && item.contains(dialog)) return dialog;
    return mode === "reading" && element.matches(dismissSelector) ? element : item;
  };

  const nextPaneControl = (
    place: Extract<ItemPlace, { kind: "pane" }>,
    target: HandOff["target"]
  ) => {
    // The item can leave a commit before the next pane is drawn.
    const next =
      paneSelection.id === place.id ? paneSelection.nextAfterSelected() : paneSelection.id;
    const row = next === undefined ? undefined : byId.get(next);
    if (
      next !== undefined &&
      row !== undefined &&
      (target === "scroller" || row.kind === "thread")
    ) {
      if (target === "scroller" && paneRef.current !== null && paneSelection.id === next) {
        return paneScroller() ?? inboxRef.current;
      }
      clearReadingHandOff();
      const press = pressOfWrite();
      readingHandOff.current = { next, press, release: holdHandOff(press), target };
      return inboxRef.current;
    }
    return mode === "columns" ? (listScroller.current ?? inboxRef.current) : inboxRef.current;
  };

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
        finishFocusPlace(target);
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
    containerOf,
    (container) => {
      const place = itemPlace.current;
      if (place?.kind === "pane") {
        const press = pressOfWrite();
        if (press !== null && keyDismiss.current === press) {
          keyDismiss.current = null;
          return nextPaneControl(place, "scroller");
        }
        if (mode === "reading") {
          return nextPaneControl(
            place,
            container.matches(dismissSelector) ? "dismiss" : "scroller"
          );
        }
        if (mode === "list") return inboxRef.current;
        if (place.ask) return nextPaneControl(place, "scroller");
      }
      const remaining = rows();
      const clips = new Map<Element, boolean>();
      const start = Math.min(Math.max(place?.index ?? 0, 0), remaining.length - 1);
      for (let at = start; at >= 0; at -= 1) {
        const row = remaining[at];
        if (row !== undefined && inSightNow(row, clips)) return row;
      }
      const view =
        place?.kind === "row" && place.ask
          ? inboxRef.current?.querySelector<HTMLElement>("[data-inbox-view]")
          : null;
      return view ?? listScroller.current ?? inboxRef.current;
    },
    (container) => {
      const place = itemPlace.current;
      if (place?.kind !== "pane") return "local";
      if (
        container.matches(dismissSelector) ||
        answerRecorded(place.id) ||
        ((mode !== "columns" || leftByReader(place.id)) &&
          (place.id !== paneSelection.id ||
            place.container !== paneRef.current ||
            !byId.has(place.id)))
      ) {
        return "replacement";
      }
      return false;
    }
  );

  const noteItemFocus = (event: FocusEvent) => {
    const element = event.target;
    if (paneSelection.id !== undefined && paneRef.current?.contains(element)) {
      const id = paneSelection.id;
      itemPlace.current = {
        kind: "pane",
        id,
        container: paneRef.current,
        index: rows().findIndex((row) => row.dataset.inboxRow === id),
        ask: byId.get(id)?.kind === "ask",
      };
    } else {
      const row = closestMatching(element, ROW_SELECTOR);
      const index = row === null ? -1 : rows().indexOf(row);
      itemPlace.current =
        index < 0
          ? null
          : { kind: "row", index, ask: byId.get(row?.dataset.inboxRow ?? "")?.kind === "ask" };
    }
    noteFocus(event);
  };
  const armItemPress = (event: SyntheticEvent) => {
    const item = event.target instanceof Element ? containerOf(event.target) : null;
    armOnPress(event, undefined, item);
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
    pressHandlers: {
      onChangeCapture: armItemPress,
      onClickCapture: armItemPress,
      onKeyDownCapture: armItemPress,
    },
  };
}
