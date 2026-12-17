import { type RefObject, useLayoutEffect } from "react";

import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { closestMatching } from "../shell/roving";
import { ROW_SELECTOR } from "./inbox-row";
import { ROW_SNOOZE_SELECTOR } from "./SnoozeControl";

/** The reading column's own scroller: `l` hands it focus and Escape takes it back to the list. */
export const PANE_SCROLLER_SELECTOR = '[data-testid="inbox-pane-scroller"]';

/** The box in that scroller holding what the column draws, beneath its section bar
 *  (`PaneFrame`). The question card's answer keeper reads its bottom (`answer-place.ts`). */
export const PANE_CONTENT_SELECTOR = "[data-inbox-pane-content]";

/** Where the reading view below 1280 px takes the reader once it has drawn the row they opened:
 *  its scroller, where the next Enter reaches the answer box; its head's Snooze (`h`); its head's
 *  Copy reference (`y`); or the question's option at `index` (`1`-`9`), which is pressed, and the
 *  scroller where the question has no such option. */
export type ReadingViewTarget =
  | { readonly kind: "copy-ref" }
  | { readonly kind: "option"; readonly index: number }
  | { readonly kind: "scroller" }
  | { readonly kind: "snooze" };

/** The target a pick that names none lands on. */
export const READING_VIEW_SCROLLER: ReadingViewTarget = { kind: "scroller" };

/** What a target comes to once the view has drawn it: an element to focus, or a control to press. */
type Landing = { readonly focus: HTMLElement } | { readonly press: HTMLElement };

/** The landing `target` names in `view` for the row `askId`, or null while the view has not drawn
 *  it yet: a decision block or an approval draws a skeleton first. */
function landingIn(view: HTMLElement, askId: string, target: ReadingViewTarget): Landing | null {
  const scroller = (): Landing | null => {
    const element = view.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
    return element === null ? null : { focus: element };
  };
  switch (target.kind) {
    case "scroller":
      return scroller();
    case "snooze": {
      const element = view.querySelector<HTMLElement>(ROW_SNOOZE_SELECTOR);
      return element === null ? null : { focus: element };
    }
    case "copy-ref": {
      const element = view.querySelector<HTMLElement>(COPY_REF_SELECTOR);
      return element === null ? null : { press: element };
    }
    case "option": {
      const card = view.querySelector(`[data-ask-card="${CSS.escape(askId)}"]`);
      if (card === null) return null;
      const option = card.querySelectorAll<HTMLElement>("[data-ask-option]")[target.index];
      return option === undefined ? scroller() : { press: option };
    }
  }
}

/**
 * The landing a key or a pick owes a row it opens: held until the commit that has the row open
 * (`openId`) and drawn under `root`, then done once (`find`). A decision block or an approval
 * draws a skeleton first, so the landing waits for the first commit or DOM change that draws
 * what it names. A reader who has put the focus somewhere of their own meanwhile keeps it there,
 * and a row opened over the one the landing waits for drops it. The returned function holds a
 * landing for the row `id`; its caller opens the row after it.
 *
 * A focus on the body as the target draws is the pick's own doing, its hiding of the list, only
 * while the reader has not moved the focus since the pick (`useLeavingWatch`): a focus that comes
 * into anything but a row, or a press there, drops the landing, as a focus found there does, and
 * the reader keeps where they went even once a live update has taken it away.
 */
export function usePendingLanding<T>({
  find,
  openId,
  rootRef,
}: {
  /** What the landing does once `root` draws what `want` names, or null while it does not. */
  find: (
    root: HTMLElement,
    want: { readonly id: string; readonly target: T }
  ) => (() => void) | null;
  /** The row open this commit. */
  openId: string | undefined;
  /** Where what the landing names is looked up. */
  rootRef: RefObject<HTMLElement | null>;
}): (id: string, target: T) => void {
  const pending = useLeavingWatch<{ id: string; target: T }>();
  useLayoutEffect(() => {
    const want = pending.held();
    const root = rootRef.current;
    if (want === undefined) return;
    if (want.id !== openId) {
      pending.take();
      return;
    }
    if (root === null) return;
    const land = (): boolean => {
      // The watch dropped the landing: the reader moved on while the row drew.
      if (pending.held() !== want) return true;
      const active = document.activeElement;
      if (
        active !== null &&
        active !== document.body &&
        closestMatching(active, ROW_SELECTOR) === null
      ) {
        pending.take();
        return true;
      }
      const act = find(root, want);
      if (act === null) return false;
      pending.take();
      act();
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(root, { childList: true, subtree: true });
    return () => observer.disconnect();
  });
  return (id, target) => {
    // A row is no place the reader moved to: the pick is made from one, and the list hides it.
    pending.start(
      { id, target },
      (node) => node instanceof Element && closestMatching(node, ROW_SELECTOR) !== null
    );
  };
}

/**
 * Below 1280 px, the reader's pick of a row by key or click: opens the row's reading view
 * (`open`) and, once it has drawn, takes the reader to `target` in it (`usePendingLanding`). The
 * pick hid the row they picked with the list, so the view takes the focus: its scroller by
 * default, the focus stop `l` moves to beside the list, where the next Enter reaches the answer
 * box, and never the view's Inbox control, whose own Enter closes the view. Beside the list
 * (`columns`) a pick lands nowhere: the reader stays in the list. A target the view keeps out of
 * sight (a phone's More holds the head's Snooze and Copy reference) is reached through `reach`,
 * which shows it before the landing acts on it.
 */
export function useReadingViewLanding({
  columns,
  open,
  openId,
  reach,
  viewRef,
}: {
  columns: boolean;
  /** Opens the row, the selection's own pick (`PaneSelection.open`). */
  open: (id: string) => void;
  /** The row the reading view shows this commit (`PaneSelection.id`). */
  openId: string | undefined;
  /** Acts on an element of the view once the reader can see it. */
  reach: (element: HTMLElement, act: (element: HTMLElement) => void) => void;
  /** The reading view, or the column beside the list: where the target is looked up. */
  viewRef: RefObject<HTMLElement | null>;
}): (id: string, target?: ReadingViewTarget) => void {
  const hold = usePendingLanding<ReadingViewTarget>({
    find: (view, want) => {
      const landing = landingIn(view, want.id, want.target);
      if (landing === null) return null;
      return "press" in landing
        ? () => reach(landing.press, (control) => control.click())
        : () => reach(landing.focus, (stop) => stop.focus({ preventScroll: true }));
    },
    openId,
    rootRef: viewRef,
  });
  return (id, target = READING_VIEW_SCROLLER) => {
    if (!columns) hold(id, target);
    open(id);
  };
}
