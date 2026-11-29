import {
  type ReactNode,
  type RefCallback,
  type RefObject,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { usePanelDismiss } from "../../components/usePanelDismiss";
import { canvasText, card, focusVisibleRing, linkHoverText, linkText } from "../../theme/classes";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { closestMatching } from "../shell/roving";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { type KeyboardWrites, useKeyboardFrame } from "../shell/useKeyboardFit";
import { InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { ROW_SELECTOR } from "./inbox-row";
import { type InboxListRow, rowId } from "./list-row";
import { ReadingViewSlotsContext } from "./reading-view-slots";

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
 * pick lands nowhere: the reader stays in the list.
 */
export function useReadingViewLanding({
  columns,
  open,
  openId,
  viewRef,
}: {
  columns: boolean;
  /** Opens the row, the selection's own pick (`PaneSelection.open`). */
  open: (id: string) => void;
  /** The row the reading view shows this commit (`PaneSelection.id`). */
  openId: string | undefined;
  /** The reading view, or the column beside the list: where the target is looked up. */
  viewRef: RefObject<HTMLElement | null>;
}): (id: string, target?: ReadingViewTarget) => void {
  const pending = useRef<{ id: string; target: ReadingViewTarget } | null>(null);
  useLayoutEffect(() => {
    const want = pending.current;
    const view = viewRef.current;
    if (want === null) return;
    if (want.id !== openId) {
      pending.current = null;
      return;
    }
    if (view === null) return;
    const land = (): boolean => {
      const active = document.activeElement;
      if (
        active !== null &&
        active !== document.body &&
        closestMatching(active, ROW_SELECTOR) === null
      ) {
        pending.current = null;
        return true;
      }
      const landing = landingIn(view, want.id, want.target);
      if (landing === null) return false;
      pending.current = null;
      if ("press" in landing) landing.press.click();
      else landing.focus.focus({ preventScroll: true });
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(view, { childList: true, subtree: true });
    return () => observer.disconnect();
  });
  return (id, target = READING_VIEW_SCROLLER) => {
    if (!columns) pending.current = { id, target };
    open(id);
  };
}

/** The reading view's way to the rows beside the open one, in the order the list draws them:
 *  undefined where the open row is the first or the last. */
export interface ReadingViewSteps {
  readonly next: (() => void) | undefined;
  readonly previous: (() => void) | undefined;
}

/** The phone reading view's square controls: 44 px, a glyph and no word. */
const squareControl = `inline-flex size-11 shrink-0 items-center justify-center rounded-lg text-lg outline-none focus-visible:ring-2 disabled:opacity-40 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

/** The open item's title on a phone's top line: the issue, document or session it belongs to,
 *  as the list's row names it, on one line that ends in an ellipsis. */
function ReadingViewTitle({ row }: { row: InboxListRow }): ReactNode {
  return (
    <div className="flex min-w-0 flex-1 items-center" data-inbox-reading-title="">
      {row.kind === "ask" ? (
        <InboxOwnerLink ask={row.ask} rowOwner={false} />
      ) : (
        <ThreadOwnerLine className="min-w-0 truncate text-sm font-semibold" thread={row.thread} />
      )}
    </div>
  );
}

/** With the keyboard up, the box the reader types in stays in the part of the body they can
 *  see. The shell caps `<main>` at the keyboard's top edge (`useKeyboardFit`), which shortens
 *  the body under the box; the frame after that cap scrolls the box back into the body. A frame
 *  and not the event's own task: the shell's write is a listener of the same event, and this one
 *  must run after it. */
function keepTypingInView(): KeyboardWrites {
  let frame = 0;
  return {
    clear: () => cancelAnimationFrame(frame),
    write: (typing) => {
      if (!typing) return;
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => {
        const box = document.activeElement;
        if (box instanceof HTMLTextAreaElement) box.scrollIntoView({ block: "nearest" });
      });
    },
  };
}

/** The strip's height, and how far the item must scroll down before the strip slides away. */
const STRIP_HEIGHT = 44;
/** A scroll smaller than this moves the strip neither way: a finger's tremor is no intent. */
const SCROLL_SLACK = 4;

/**
 * On a phone, the row the reader opened: its reading pane (`children`) in the whole height,
 * scrolling in itself with its answer box, under one strip of 44 px that lies over its top.
 *
 * - **Strip**, one line that never wraps: Back, the item's title, which is the one element that
 *   shortens, the item's marks (a question's urgency, an approval's state), the previous and the
 *   next item, and **More**. Each control is a glyph and no word. It slides away as the reader
 *   scrolls the item down and comes back as they scroll up or as the focus enters it, and each
 *   row opens with it in place.
 * - **More**: the pane head's controls (`PaneHead`), in a panel over the item under the strip. A
 *   press outside it, the strip sliding away, a step to another row, and the head's own moves in
 *   the item (Skip to the answer, Next change) close it. A control's refusal or dialog stays in
 *   it while it is open.
 * - **Body**: the pane, whose scroller starts its content under the strip, and whose question
 *   card draws a short top (`AskCard`), so the item's words start 52 px down.
 */
function PhoneReadingView({
  children,
  onBack,
  row,
  steps,
  viewRef,
}: {
  children: ReactNode;
  onBack: () => void;
  row: InboxListRow;
  steps: ReadingViewSteps;
  viewRef: RefCallback<HTMLDivElement>;
}): ReactNode {
  const id = rowId(row);
  const menuId = useId();
  const [mark, setMark] = useState<HTMLElement | null>(null);
  const [menu, setMenu] = useState<HTMLElement | null>(null);
  // More is open for one row, and the strip hidden for one row: another row closes the one and
  // shows the other.
  const [menuFor, setMenuFor] = useState<string | undefined>(undefined);
  const menuOpen = menuFor === id;
  const [stripHiddenFor, setStripHiddenFor] = useState<string | undefined>(undefined);
  const stripHidden = stripHiddenFor === id;
  const closeMenu = useCallback(() => setMenuFor(undefined), []);
  const slots = useMemo(() => ({ closeMenu, mark, menu }), [closeMenu, mark, menu]);
  const panelRef = useRef<HTMLElement | null>(null);
  const menuRef = useCallback((node: HTMLDivElement | null) => {
    panelRef.current = node;
    setMenu(node);
  }, []);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const onMenuOpenChange = useCallback((open: boolean) => setMenuFor(open ? id : undefined), [id]);
  usePanelDismiss({ onOpenChange: onMenuOpenChange, open: menuOpen, panelRef, triggerRef });
  const body = useRef<HTMLDivElement>(null);
  useKeyboardFrame(body, true, keepTypingInView);
  // The pane's one scroller does not bubble its scroll, so the body hears it as it is captured.
  useEffect(() => {
    const element = body.current;
    if (element === null) return;
    let last = 0;
    const onScroll = (event: Event) => {
      const scroller = event.target;
      if (!(scroller instanceof HTMLElement) || !scroller.matches(PANE_SCROLLER_SELECTOR)) return;
      const top = scroller.scrollTop;
      const moved = top - last;
      last = top;
      if (top <= STRIP_HEIGHT || moved < -SCROLL_SLACK) {
        setStripHiddenFor(undefined);
      } else if (moved > SCROLL_SLACK) {
        setStripHiddenFor(id);
        setMenuFor(undefined);
      }
    };
    element.addEventListener("scroll", onScroll, { capture: true, passive: true });
    return () => element.removeEventListener("scroll", onScroll, { capture: true });
  }, [id]);
  // The next row opens at its top, not where the reader left the last one: the pane's scroller
  // outlives the row. Set before the step, so a flow that places its row (a decision block at
  // its section) places it after this.
  const step = (go: (() => void) | undefined) =>
    go === undefined
      ? undefined
      : () => {
          const scroller = body.current?.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
          if (scroller !== null && scroller !== undefined) scroller.scrollTop = 0;
          go();
        };
  const previous = step(steps.previous);
  const next = step(steps.next);
  return (
    // One column and one row of `minmax(0, 1fr)`: an implicit track is as wide as its widest
    // item's narrowest form, and the pane would widen it past the screen.
    <div
      className="relative grid min-h-0 min-w-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[minmax(0,1fr)] overflow-hidden"
      data-inbox-reading-row={id}
      data-testid="inbox-reading-view"
      ref={viewRef}
    >
      <div className="min-h-0 min-w-0 [&_[data-testid=inbox-pane-scroller]]:pt-11" ref={body}>
        <ReadingViewSlotsContext value={slots}>{children}</ReadingViewSlotsContext>
      </div>
      <div
        className={`absolute inset-x-0 top-0 z-10 flex h-11 min-w-0 items-center gap-1 transition-transform duration-200 ${canvasText} ${stripHidden ? "-translate-y-full focus-within:translate-y-0" : ""}`}
        data-inbox-reading-bar=""
        data-inbox-strip-hidden={stripHidden ? "" : undefined}
      >
        <button
          aria-label="Back to the Inbox list"
          className={squareControl}
          data-inbox-back=""
          onClick={onBack}
          type="button"
        >
          <span aria-hidden="true">←</span>
        </button>
        <ReadingViewTitle row={row} />
        <span className="flex shrink-0 items-center gap-1 empty:hidden" ref={setMark} />
        <button
          aria-label="Previous item"
          className={squareControl}
          data-inbox-previous=""
          disabled={previous === undefined}
          onClick={previous}
          type="button"
        >
          <span aria-hidden="true">‹</span>
        </button>
        <button
          aria-label="Next item"
          className={squareControl}
          data-inbox-next=""
          disabled={next === undefined}
          onClick={next}
          type="button"
        >
          <span aria-hidden="true">›</span>
        </button>
        <button
          aria-controls={menuId}
          aria-expanded={menuOpen}
          aria-label="More"
          className={squareControl}
          data-inbox-more=""
          onClick={() => setMenuFor(menuOpen ? undefined : id)}
          ref={triggerRef}
          type="button"
        >
          <span aria-hidden="true">⋯</span>
        </button>
      </div>
      <div
        className={`absolute inset-x-0 top-11 z-20 max-h-[calc(100%-3rem)] overflow-y-auto rounded-xl border p-3 shadow-lg ${card}`}
        data-inbox-more-menu=""
        hidden={!menuOpen}
        id={menuId}
        ref={menuRef}
      />
    </div>
  );
}

/**
 * Below 1280 px, the row the reader opened, read in place of the list and its header. On a phone
 * it is `PhoneReadingView`. From 768 px it is two named groups in this order:
 *
 * - **Back**: the Inbox control, which returns to the list at the row the reader left, as the
 *   browser's Back and Escape do.
 * - **Body**: the row's reading pane (`children`), the same one the column beside the list draws
 *   from 1280 px, in the height left under Back, scrolling in itself.
 *
 * Neither draws the row's checkbox: the opened item is the one row there is, and `x` marks it.
 */
export function ReadingView({
  children,
  onBack,
  row,
  steps,
  viewRef,
}: {
  children: ReactNode;
  onBack: () => void;
  row: InboxListRow;
  /** The previous and the next row, which a phone's top line steps to. */
  steps: ReadingViewSteps;
  /** The view's box, where the Inbox's keys act while it shows (`holdPane`). */
  viewRef: RefCallback<HTMLDivElement>;
}): ReactNode {
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  if (phone) {
    return (
      <PhoneReadingView onBack={onBack} row={row} steps={steps} viewRef={viewRef}>
        {children}
      </PhoneReadingView>
    );
  }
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
