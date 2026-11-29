import {
  type ReactNode,
  type RefCallback,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

import { focusVisibleRing, linkHoverText, linkText } from "../../theme/classes";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { closestMatching, watchFocusLeaving } from "../shell/roving";
import { ROW_SELECTOR } from "./inbox-row";
import { type InboxListRow, rowId } from "./list-row";

/** The reading column's own scroller: `l` hands it focus and Escape takes it back to the list. */
export const PANE_SCROLLER_SELECTOR = '[data-testid="inbox-pane-scroller"]';

/** The Snooze the reading view's head draws for the question it shows (`ReadingPaneHead`). */
export const SNOOZE_SELECTOR = "[data-inbox-snooze]";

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
      const element = view.querySelector<HTMLElement>(SNOOZE_SELECTOR);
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
 * Below 1280 px, the reader's pick of a row by key or click: opens the row's reading view
 * (`open`) and, once it has drawn, takes the reader to `target` in it. The pick hid the row they
 * picked with the list, so the view takes the focus: its scroller by default, the focus stop `l`
 * moves to beside the list, where the next Enter reaches the answer box. A decision block or an
 * approval draws a skeleton first, so the reader lands in the first commit or DOM change that
 * draws the target, and never on the view's Inbox control in its place, whose own Enter closes
 * the view. A reader who has put the focus somewhere of their own meanwhile keeps it there, and
 * a selection that moves to another row first drops the landing. Beside the list (`columns`) a
 * pick lands nowhere: the reader stays in the list. A target the view keeps out of sight (a
 * phone's More holds the head's Snooze and Copy reference) is reached through `reach`, which
 * shows it before the landing acts on it.
 *
 * A focus on the body as the target draws says only that a control went, not who took it: the
 * pick's own hiding of the list, or a live update that took away a control the reader moved to
 * while the view drew its skeleton, and a removal sends no event to tell the two apart. So the
 * pick watches the reader's focus while its landing waits (`watchFocusLeaving`): a focus that
 * comes into anything but a row, or a press there, drops the landing, as a focus found there
 * does, and the reader keeps where they went even once a live update has taken it away.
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
  const pending = useRef<{ id: string; target: ReadingViewTarget } | null>(null);
  /** What ends the watch of the pending landing while it is live: it drops the landing when the
   *  reader moves the focus out of the rows. */
  const pendingWatch = useRef<(() => void) | null>(null);
  /** Drops the pending landing and ends its watch, before a landing moves the focus itself. */
  const drop = () => {
    pending.current = null;
    pendingWatch.current?.();
    pendingWatch.current = null;
  };
  useLayoutEffect(() => {
    const want = pending.current;
    const view = viewRef.current;
    if (want === null) return;
    if (want.id !== openId) {
      drop();
      return;
    }
    if (view === null) return;
    const land = (): boolean => {
      // The watch dropped the landing: the reader moved on while the view drew.
      if (pending.current !== want) return true;
      const active = document.activeElement;
      if (
        active !== null &&
        active !== document.body &&
        closestMatching(active, ROW_SELECTOR) === null
      ) {
        drop();
        return true;
      }
      const landing = landingIn(view, want.id, want.target);
      if (landing === null) return false;
      drop();
      if ("press" in landing) reach(landing.press, (control) => control.click());
      else reach(landing.focus, (stop) => stop.focus({ preventScroll: true }));
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(view, { childList: true, subtree: true });
    return () => observer.disconnect();
  });
  // Leaving the page, the landing leaves nothing watching the reader's focus.
  useEffect(() => () => pendingWatch.current?.(), []);
  return (id, target = READING_VIEW_SCROLLER) => {
    if (!columns) {
      pending.current = { id, target };
      pendingWatch.current?.();
      // A row is no place the reader moved to: the pick is made from one, and the list hides it.
      pendingWatch.current = watchFocusLeaving(
        (node) => node instanceof Element && closestMatching(node, ROW_SELECTOR) !== null,
        () => {
          pending.current = null;
          pendingWatch.current = null;
        }
      );
    }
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
