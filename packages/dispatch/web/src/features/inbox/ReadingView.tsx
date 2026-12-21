import { type ReactNode, type RefCallback, type RefObject, useLayoutEffect } from "react";

import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { focusVisibleRing, linkHoverText, linkText } from "../../theme/shell-classes";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { closestMatching } from "../shell/roving";
import { askAnswerControl } from "./ask-card-keys";
import { ROW_SELECTOR } from "./inbox-row";
import { type InboxListRow, rowId } from "./list-row";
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
      if (card === null || card.hasAttribute("data-ask-options-pending")) return null;
      const option = askAnswerControl(card, "[data-ask-option]", target.index);
      return option === null ? scroller() : { press: option };
    }
  }
}

/** The landing a pick owes the row it opens. Wait for a skeleton to give way to its controls,
 *  unless the reader moves away or opens a different row first. */
export function usePendingLanding<T>({
  find,
  openId,
  rootRef,
}: {
  find: (root: HTMLElement, want: { id: string; target: T }) => (() => void) | null;
  openId: string | undefined;
  rootRef: RefObject<HTMLElement | null>;
}): (id: string, target: T) => void {
  /** The landing the pick waits to make, held until it lands or the reader moves the focus out of
   *  the rows. */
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
      // The watch dropped the landing: the reader moved on while the view drew.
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
      const landing = find(root, want);
      if (landing === null) return false;
      pending.take();
      landing();
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(root, { childList: true, subtree: true });
    return () => observer.disconnect();
  });
  return (id, target) =>
    pending.start(
      { id, target },
      (node) => node instanceof Element && closestMatching(node, ROW_SELECTOR) !== null
    );
}

/** The row's reading view takes focus after it replaces the list, but the reading column
 *  beside the list leaves focus where the reader picked the row. */
export function useReadingViewLanding({
  columns,
  open,
  openId,
  viewRef,
}: {
  columns: boolean;
  open: (id: string) => void;
  openId: string | undefined;
  viewRef: RefObject<HTMLElement | null>;
}): (id: string, target?: ReadingViewTarget) => void {
  const hold = usePendingLanding<ReadingViewTarget>({
    find: (view, want) => {
      const landing = landingIn(view, want.id, want.target);
      if (landing === null) return null;
      return "press" in landing
        ? () => landing.press.click()
        : () => landing.focus.focus({ preventScroll: true });
    },
    openId,
    rootRef: viewRef,
  });
  return (id, target = READING_VIEW_SCROLLER) => {
    if (!columns) hold(id, target);
    open(id);
  };
}

/**
 * From 768 px to 1280 px, the row the reader opened, read in place of the list and its header,
 * in two named groups in this order (a phone's is `PhoneReadingView`):
 *
 * - **Back**: the Inbox control, which returns to the list at the row the reader left, as the
 *   browser's Back and Escape do.
 * - **Body**: the row's reading pane (`children`), the same one the column beside the list draws
 *   from 1280 px, in the height left under Back, scrolling in itself.
 *
 * Neither draws the row's checkbox: the opened item is the one row there is. `x` marks it, and
 * so does its row's checkbox in the list.
 */
export function ReadingView({
  children,
  onBack,
  row,
  viewRef,
}: {
  children: ReactNode;
  onBack: () => void;
  row: InboxListRow;
  /** The view's box, where the Inbox's keys act while it shows (`holdPane`). */
  viewRef: RefCallback<HTMLDivElement>;
}): ReactNode {
  return (
    // Two rows, the view's own line and `minmax(0, 1fr)` for the body, for the reason the
    // columns' grid has one: the body scrolls in itself.
    <div
      className="grid min-h-0 min-w-0 flex-1 grid-rows-[auto_minmax(0,1fr)] gap-2"
      data-inbox-reading-row={rowId(row)}
      data-testid="inbox-reading-view"
      ref={viewRef}
    >
      <div className="flex items-center">
        <button
          aria-label="Back to the Inbox list"
          className={`inline-flex min-h-11 items-center gap-1 rounded text-sm font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`}
          data-inbox-back=""
          onClick={onBack}
          type="button"
        >
          <span aria-hidden="true">←</span>
          Inbox
        </button>
      </div>
      <div className="min-h-0 min-w-0">{children}</div>
    </div>
  );
}
