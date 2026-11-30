/**
 * Hands on the keyboard focus when **Dismiss**, **Move to Inbox** or `e` takes a thread away.
 * The list tries the row at the lost row's place, then walks back to a row in sight. In the reading
 * view a button hands on to the next thread's button. The `e` key inside either pane layout hands
 * on to the next pane's scroller. While the pane is absent, the Inbox section holds the focus.
 * The replacement takes it only while the press is live and the focus is still on that section.
 */
import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";

import {
  armHandOff,
  causedByReader,
  focusOwnStop,
  inSightNow,
  landNearest,
  landWhole,
  outOfSight,
  pressOfWrite,
  useFocusPlace,
  type WritePress,
} from "../../components/focus-place";
import { PANEL_ATTRIBUTE } from "../shell/keymap";
import { closestMatching, focusOnDocument } from "../shell/roving";
import { ROW_SELECTOR } from "./inbox-row";
import type { InboxListRow } from "./list-row";
import type { PhoneMore } from "./PhoneReadingView";
import type { PaneSelection } from "./pane-selection";
import type { InboxDismissRow } from "./useInboxDismiss";

const dismissSelector = "[data-inbox-dismiss]";

type HandOff = { origin: HTMLElement; next?: string } & (
  | { target: "dismiss" }
  | { target: "scroller"; press: WritePress; region: HTMLElement | null }
);

export function useDismissHandOff({
  byId,
  dismissRows,
  inboxRef,
  listScroller,
  mode,
  paneRef,
  paneScroller,
  paneSelection,
  reach,
  rows,
}: {
  byId: ReadonlyMap<string, InboxListRow>;
  dismissRows: (rows: readonly InboxDismissRow[]) => void;
  inboxRef: RefObject<HTMLElement | null>;
  listScroller: RefObject<HTMLElement | null>;
  mode: "cards" | "columns" | "list" | "reading";
  paneRef: RefObject<HTMLElement | null>;
  paneScroller: () => HTMLElement | null;
  paneSelection: Pick<PaneSelection, "id" | "nextAfterSelected">;
  reach: PhoneMore["reach"];
  rows: () => readonly HTMLElement[];
}) {
  const dismissedAt = useRef(-1);
  const readingDismiss = useRef<HandOff | null>(null);

  const readingDismissFallback = (handoff: HandOff): HTMLElement | null => {
    // The optimistic removal leaves a commit with no pane. Remember where the selection is
    // due to go and leave the focus on the Inbox until that pane is drawn.
    const next = paneSelection.nextAfterSelected();
    const row = next === undefined ? undefined : byId.get(next);
    if (
      next !== undefined &&
      row !== undefined &&
      (handoff.target === "scroller" || row.kind === "thread")
    ) {
      handoff.next = next;
      return inboxRef.current;
    }
    readingDismiss.current = null;
    return mode === "reading" ? inboxRef.current : listScroller.current;
  };

  useLayoutEffect(() => {
    const handoff = readingDismiss.current;
    if (handoff === null) return;
    if (handoff.target === "scroller" && pressOfWrite() !== handoff.press) {
      readingDismiss.current = null;
      return;
    }
    if (handoff.next === undefined) {
      // Only this `e` press counts the pane's focused element. Read its loss before
      // useFocusPlace, since a button holding focus can also have an ordinary place there.
      if (handoff.target !== "scroller" || handoff.origin.isConnected) return;
      if (!focusOnDocument() || outOfSight(handoff.origin) || !causedByReader(handoff.origin)) {
        readingDismiss.current = null;
        return;
      }
      const fallback = readingDismissFallback(handoff);
      if (fallback !== null && inSightNow(fallback, new Map()) && landWhole(fallback)) return;
      const { region } = handoff;
      readingDismiss.current = null;
      if (
        region?.isConnected &&
        region.closest("[hidden]") === null &&
        region.getClientRects().length > 0
      ) {
        focusOwnStop(region);
      }
      return;
    }
    if (paneSelection.id !== handoff.next || (handoff.target === "dismiss" && mode !== "reading"))
      return;
    const pane = paneRef.current;
    if (pane === null) return;
    const canFinish = () =>
      readingDismiss.current === handoff &&
      (handoff.target === "dismiss" || pressOfWrite() === handoff.press) &&
      document.activeElement === inboxRef.current &&
      paneRef.current === pane &&
      causedByReader(handoff.origin);
    const finish = (control: HTMLElement) => {
      if (!canFinish() || !pane.contains(control)) return;
      // On a phone, reach opens More before calling back to focus its button.
      reach(control, (target) => {
        if (!canFinish() || !pane.contains(target)) return;
        readingDismiss.current = null;
        landNearest(target);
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
    (element) => {
      if (element.matches(dismissSelector)) {
        // In the reading view the replacement Dismiss is the only destination in the pane.
        if (mode === "reading" && paneRef.current?.contains(element)) return element;
        return paneRef.current?.contains(element)
          ? paneRef.current
          : closestMatching(element, ROW_SELECTOR);
      }
      return element.matches(ROW_SELECTOR) && element.querySelector(dismissSelector) !== null
        ? element
        : null;
    },
    (container) => {
      const handoff = readingDismiss.current;
      if (handoff?.target === "dismiss" && handoff.origin === container)
        return readingDismissFallback(handoff);
      if (mode === "reading") return inboxRef.current;
      const remaining = rows();
      const clips = new Map<Element, boolean>();
      const start = Math.min(Math.max(dismissedAt.current, 0), remaining.length - 1);
      for (let at = start; at >= 0; at -= 1) {
        const row = remaining[at];
        if (row !== undefined && inSightNow(row, clips)) return row;
      }
      return listScroller.current;
    }
  );

  useEffect(() => {
    const dropWhereFocusLands = () => {
      const handoff = readingDismiss.current;
      if (handoff === null) return;
      const expected = handoff.next === undefined ? handoff.origin : inboxRef.current;
      if (document.activeElement !== expected) readingDismiss.current = null;
    };
    document.addEventListener("focusin", dropWhereFocusLands);
    return () => document.removeEventListener("focusin", dropWhereFocusLands);
  }, [inboxRef]);

  const dismissThread = (named: InboxDismissRow, keyTarget?: EventTarget | null) => {
    dismissedAt.current = rows().findIndex((row) => row.dataset.inboxRow === named.id);
    const root = inboxRef.current;
    if (keyTarget instanceof Element && root?.contains(keyTarget)) armHandOff(keyTarget, root);
    readingDismiss.current = null;
    const active = document.activeElement;
    if (active instanceof HTMLElement && paneRef.current?.contains(active)) {
      if (keyTarget === active) {
        const region =
          active.closest<HTMLElement>(`[role="dialog"], [${PANEL_ATTRIBUTE}]`) ??
          active.closest("main") ??
          document.querySelector("main");
        readingDismiss.current = {
          origin: active,
          press: pressOfWrite(),
          region,
          target: "scroller",
        };
      } else if (mode === "reading" && active.dataset.inboxDismiss === named.id) {
        readingDismiss.current = { origin: active, target: "dismiss" };
      }
    }
    dismissRows([named]);
  };

  return { noteFocus, dismissThread };
}
