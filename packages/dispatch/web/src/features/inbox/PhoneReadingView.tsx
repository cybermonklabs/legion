import {
  type ReactNode,
  type RefCallback,
  type RefObject,
  useCallback,
  useEffect,
  useId,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { usePanelDismiss } from "../../components/usePanelDismiss";
import { canvasText, card } from "../../theme/shell-classes";
import { placeInView, putTheBoxAt } from "../doc/readers-place";
import { type KeyboardWrites, useKeyboardFrame } from "../shell/useKeyboardFit";
import { InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { theAnswerKeeperMovedIt } from "./answer-place";
import { type InboxListRow, rowId } from "./list-row";
import { thePlacementLeftItThere } from "./pane-placement";
import { PhoneBackButton, PhoneShape, phoneControl } from "./phone-controls";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { ReadingViewSlotsContext } from "./reading-view-slots";

/** The reading view's way to the rows beside the open one, in the order the list draws them:
 *  undefined where the open row has no row that side (`PaneSelection.neighbour`). */
interface ReadingViewSteps {
  readonly next: ((event: Event) => void) | undefined;
  readonly previous: ((event: Event) => void) | undefined;
}

/** What the Inbox may do with a phone reading view's More from outside it: a key that reaches a
 *  control of the view (`h`, `y`, or a landing on Snooze or Copy reference) acts on it once it is
 *  on the screen, which for a control of the head under More means once More is open. */
export interface PhoneMore {
  readonly reach: (element: HTMLElement, act: (element: HTMLElement) => void) => void;
}

/** The phone strip's title shares one line with the question's urgency mark. An ask's title
 *  has the key's first three characters and an ellipsis ("INF…") as its flex basis, or a key
 *  of five characters or fewer whole ("TSK-4"; `AskOwnerLink`'s `StripTitle`). Only when the
 *  strip cannot hold that does the key give way down to its first character and an ellipsis.
 *  The whole text stays its accessible name and title. A thread's title keeps a zero basis and
 *  `min-w-0`. Its text is the Inbox's first-screen target on a phone (`FIRST_SCREEN_TARGETS`):
 *  the view hides the list, and the pane's head stands in the hidden More panel. */
function ReadingViewTitle({ row }: { row: InboxListRow }): ReactNode {
  return (
    <div
      className={`flex items-center text-sm ${row.kind === "ask" ? "flex-auto" : "flex-1 min-w-0"}`}
      data-inbox-reading-title=""
    >
      {row.kind === "ask" ? (
        <InboxOwnerLink ask={row.ask} elementTiming="inbox-content" fitStrip rowOwner={false} />
      ) : (
        <ThreadOwnerLine
          className="min-w-0 truncate text-sm font-semibold"
          elementTiming="inbox-content"
          thread={row.thread}
        />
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
        if (box instanceof HTMLTextAreaElement) placeInView(box, { block: "nearest" });
      });
    },
  };
}

/** How far the item must scroll down before the strip slides away: the strip's own 44 px. */
const STRIP_HEIGHT = 44;
/** A scroll smaller than this moves the strip neither way: a finger's tremor is no intent. */
const SCROLL_SLACK = 4;

/**
 * On a phone, the row the reader opened, in place of the list: its reading pane (`children`) in
 * the whole height, scrolling in itself with its answer box, under one strip of 44 px that lies
 * over its top. In this order, which is also the order of the focus and of a screen reader:
 *
 * - **Strip**, one line that never wraps: Back, the item's title, which is the one element that
 *   shortens, the item's marks (`StripMark`: a question's urgency), the previous and the next
 *   item, and **More**. Each control is a shape and no word
 *   (`phoneControl`). It slides away as the reader scrolls the item down and comes back as they
 *   scroll up or as the focus enters it; it stays while More is open, and each row opens with it
 *   in place.
 *   While rows are marked, the selection bar takes the strip's place and the item's Previous
 *   item, Next item and More move into its leading slot after Back.
 * - **More**: the pane head's controls (`PaneHead`), in a panel over the item under the strip. A
 *   press outside it, a scroll down, a step to another row, and the head's own moves in the item
 *   (Skip to the answer, Next change) close it. A control's refusal or dialog stays in it while it
 *   is open. The Inbox shows it through `more` for a key that reaches one of its controls.
 * - **Body**: the pane, whose scroller starts its content under the strip and keeps the strip's
 *   height clear at its top for a scroll that places a block there (`scroll-padding-top`), and
 *   whose question card draws a short top (`AskCard`), so the item's words start right under the
 *   strip. An approval's state draws in the item, under its question, where it wraps
 *   (`ApprovalBody`).
 */
export function PhoneReadingView({
  children,
  itemControlsHost,
  more,
  onBack,
  row,
  selectionShown,
  steps,
  viewRef,
}: {
  children: ReactNode;
  /** The selection bar's host for the item controls, once the bar is drawn. */
  itemControlsHost: HTMLSpanElement | null;
  more: RefObject<PhoneMore | null>;
  onBack: () => void;
  row: InboxListRow;
  selectionShown: boolean;
  steps: ReadingViewSteps;
  /** The view's box, where the Inbox's keys act while it shows (`holdPane`). */
  viewRef: RefCallback<HTMLDivElement>;
}): ReactNode {
  const id = rowId(row);
  const menuId = useId();
  const [mark, setMark] = useState<HTMLElement | null>(null);
  const [menu, setMenu] = useState<HTMLElement | null>(null);
  const [menuFor, setMenuFor] = useState<string | undefined>(undefined);
  const menuOpen = menuFor === id;
  const [stripHiddenFor, setStripHiddenFor] = useState<string | undefined>(undefined);
  const stripHidden = stripHiddenFor === id && !menuOpen;
  const openMenu = useCallback(() => {
    setMenuFor(id);
    setStripHiddenFor(undefined);
  }, [id]);
  const closeMenu = useCallback(() => setMenuFor(undefined), []);
  useLayoutEffect(() => {
    if (selectionShown) {
      closeMenu();
      setStripHiddenFor(undefined);
    }
  }, [closeMenu, selectionShown]);
  // Each row opens with the strip in place, whatever the reader did with it on a row they come
  // back to: the placement's own scroll of that row leaves the strip where it stands.
  useLayoutEffect(() => {
    setStripHiddenFor(undefined);
  }, [id]);
  const panelRef = useRef<HTMLElement | null>(null);
  const menuRef = useCallback((node: HTMLDivElement | null) => {
    panelRef.current = node;
    setMenu(node);
  }, []);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const onMenuOpenChange = useCallback(
    (open: boolean) => (open ? openMenu() : closeMenu()),
    [closeMenu, openMenu]
  );
  // A panel a control of More opens - a Snooze's list - is part of More while it stands open
  // (`EnclosingPanel`, which the head draws its controls in), so a pick in it leaves More open with
  // the control's refusal and its Retry in sight.
  const holdPanels = usePanelDismiss({
    onOpenChange: onMenuOpenChange,
    open: menuOpen,
    panelRef,
    triggerRef,
  });
  const slots = useMemo(
    () => ({ closeMenu, holdPanels, mark, menu }),
    [closeMenu, holdPanels, mark, menu]
  );
  // What a key asked of More, run in the commit that shows it, once its controls can take focus.
  const afterShown = useRef<(() => void) | null>(null);
  useImperativeHandle(
    more,
    () => ({
      reach: (element, act) => {
        if (menuOpen || panelRef.current?.contains(element) !== true) {
          act(element);
          return;
        }
        afterShown.current = () => act(element);
        openMenu();
      },
    }),
    [menuOpen, openMenu]
  );
  useLayoutEffect(() => {
    const then = afterShown.current;
    if (!menuOpen || then === null) return;
    afterShown.current = null;
    then();
  }, [menuOpen]);
  const body = useRef<HTMLDivElement>(null);
  useKeyboardFrame(body, true, keepTypingInView);
  // The pane's one scroller does not bubble its scroll, so the body hears it as it is captured.
  useEffect(() => {
    if (selectionShown) return;
    const element = body.current;
    if (element === null) return;
    let last = element.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR)?.scrollTop ?? 0;
    const onScroll = (event: Event) => {
      const scroller = event.target;
      if (!(scroller instanceof HTMLElement) || !scroller.matches(PANE_SCROLLER_SELECTOR)) return;
      const top = scroller.scrollTop;
      const moved = top - last;
      last = top;
      // The answer keeper's correction holds the answer under the reader's pointer, so it is no
      // move of theirs to slide the strip for.
      if (theAnswerKeeperMovedIt(scroller)) return;
      // Nor is the placement's own write, which opens the row with the strip in place. It only
      // keeps the strip from sliding away: a step's write to the column's top, which the next
      // row's placement can hold by the time it is reported, still brings the strip back.
      const placed = thePlacementLeftItThere(scroller);
      if (top <= STRIP_HEIGHT || moved < -SCROLL_SLACK) {
        setStripHiddenFor(undefined);
      } else if (moved > SCROLL_SLACK && !placed) {
        setStripHiddenFor(id);
        setMenuFor(undefined);
      }
    };
    element.addEventListener("scroll", onScroll, { capture: true, passive: true });
    return () => element.removeEventListener("scroll", onScroll, { capture: true });
  }, [id, selectionShown]);
  // The next row opens at its top, not where the reader left the last one: the pane's scroller
  // outlives the row. Set before the step, so a flow that places its row (a decision block at
  // its section) places it after this.
  const step = (go: ((event: Event) => void) | undefined) =>
    go === undefined
      ? undefined
      : (event: { nativeEvent: Event }) => {
          const scroller = body.current?.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
          if (scroller !== null && scroller !== undefined) putTheBoxAt(scroller, 0);
          go(event.nativeEvent);
        };
  const previous = step(steps.previous);
  const next = step(steps.next);
  const itemControls = (
    <>
      <button
        aria-label="Previous item"
        className={phoneControl}
        data-inbox-previous=""
        disabled={previous === undefined}
        onClick={previous}
        type="button"
      >
        <PhoneShape shape="previous" />
      </button>
      <button
        aria-label="Next item"
        className={phoneControl}
        data-inbox-next=""
        disabled={next === undefined}
        onClick={next}
        type="button"
      >
        <PhoneShape shape="next" />
      </button>
      <button
        aria-controls={menuId}
        aria-expanded={menuOpen}
        aria-label="More"
        className={phoneControl}
        data-inbox-more=""
        onClick={menuOpen ? closeMenu : openMenu}
        ref={triggerRef}
        type="button"
      >
        <PhoneShape shape="more" />
      </button>
    </>
  );
  return (
    // One column and one row of `minmax(0, 1fr)`: an implicit track is as wide as its widest
    // item's narrowest form, and the pane would widen it past the screen. The strip and the panel
    // are positioned over the body, so only the body takes the grid's cell.
    <div
      className="relative grid min-h-0 min-w-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[minmax(0,1fr)] overflow-hidden"
      data-inbox-reading-row={id}
      data-testid="inbox-reading-view"
      ref={viewRef}
    >
      {selectionShown ? null : (
        <div
          className={`absolute inset-x-0 top-0 z-10 flex h-11 min-w-0 items-center gap-1 transition-transform duration-200 ${canvasText} ${stripHidden ? "-translate-y-full focus-within:translate-y-0" : ""}`}
          data-inbox-reading-bar=""
          data-inbox-strip-hidden={stripHidden ? "" : undefined}
        >
          <PhoneBackButton onBack={onBack} />
          <ReadingViewTitle row={row} />
          <span className="flex shrink-0 items-center gap-1 empty:hidden" ref={setMark} />
          {itemControls}
        </div>
      )}
      {selectionShown && itemControlsHost !== null
        ? createPortal(itemControls, itemControlsHost)
        : null}
      {/* Firefox makes a box that scrolls and holds controls a Tab stop of its own, which
          Chromium and WebKit do not: -1 takes that stop away, while each control the menu holds
          still takes the focus by Tab and is scrolled into view. */}
      <div
        className={`absolute inset-x-0 ${selectionShown ? "top-0" : "top-11"} z-20 max-h-[calc(100%-3rem)] overflow-y-auto rounded-xl border p-3 shadow-lg ${card}`}
        data-inbox-more-menu=""
        hidden={!menuOpen}
        id={menuId}
        ref={menuRef}
        tabIndex={-1}
      />
      {/* The column keeps the strip's band clear as its scroll padding only while the strip lies
          over it, so what the column measures as in view is what the reader sees. Scroll padding
          moves no scroll by itself: the column has no scroll snapping. */}
      <div
        className={`min-h-0 min-w-0 ${selectionShown ? "" : "[&_[data-testid=inbox-pane-scroller]]:pt-11"} ${selectionShown || stripHidden ? "" : "[&_[data-testid=inbox-pane-scroller]]:scroll-pt-11"}`}
        ref={body}
      >
        <ReadingViewSlotsContext value={slots}>{children}</ReadingViewSlotsContext>
      </div>
    </div>
  );
}
