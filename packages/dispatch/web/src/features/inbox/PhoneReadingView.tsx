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

import { usePanelDismiss } from "../../components/usePanelDismiss";
import { canvasText, card } from "../../theme/classes";
import { type KeyboardWrites, useKeyboardFrame } from "../shell/useKeyboardFit";
import { InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { type InboxListRow, rowId } from "./list-row";
import { PhoneShape, phoneControl } from "./phone-controls";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { ReadingViewSlotsContext } from "./reading-view-slots";

/** The reading view's way to the rows beside the open one, in the order the list draws them:
 *  undefined where the open row has no row that side (`PaneSelection.neighbour`). */
interface ReadingViewSteps {
  readonly next: (() => void) | undefined;
  readonly previous: (() => void) | undefined;
}

/** What the Inbox may do with a phone reading view's More from outside it: a key that reaches a
 *  control of the view (`h`, `y`, or a landing on Snooze or Copy reference) acts on it once it is
 *  on the screen, which for a control of the head under More means once More is open. */
export interface PhoneMore {
  readonly reach: (element: HTMLElement, act: (element: HTMLElement) => void) => void;
}

/** The open item's title on a phone's strip: the issue, document or session it belongs to, as
 *  the list's row names it, on one line that ends in an ellipsis. An ask's flex basis is the
 *  key's first three characters and an ellipsis ("INF…"), or a key of five characters or fewer
 *  whole ("TSK-4"; `AskOwnerLink`'s `StripTitle`), and only then does the mark give way
 *  (dispatch://INFRA-6757/comment/d2a302b4-10de-4a13-b033-d65b36882f83). Beside a whole
 *  "Verification v12" a ten-character key has 42.4 px at 390 px, 12.4 px at 360 px and none at
 *  320 px (builds Job e2e-rows-99kzk), so the mark stays whole at 390 px and gives way below it.
 *  The mark's large shrink factor keeps the key at its floor, within its measures' 1 px
 *  allowance, until the mark reaches its minimum, its version alone. Then the key gives way down
 *  to its first character and an ellipsis, as beside "WWWWWWWW-3" at 320 px
 *  (dispatch://INFRA-6757/comment/f64e27f6-a4b3-4b1b-96b3-ed3d5eddd5cc). The title's shrink
 *  factor stays at 1: where the flexible items' factors sum to less than 1, flexbox shares only
 *  that fraction of the overflow, so a smaller factor would leave the mark overflowing.
 *  A thread draws no mark, so its title keeps a zero basis and `min-w-0`. */
function ReadingViewTitle({ row }: { row: InboxListRow }): ReactNode {
  return (
    <div
      className={`flex items-center text-sm ${row.kind === "ask" ? "flex-auto" : "flex-1 min-w-0"}`}
      data-inbox-reading-title=""
    >
      {row.kind === "ask" ? (
        <InboxOwnerLink ask={row.ask} fitStrip rowOwner={false} />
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

/** How far the item must scroll down before the strip slides away: the strip's own 44 px. */
const STRIP_HEIGHT = 44;
/** A scroll smaller than this moves the strip neither way: a finger's tremor is no intent. */
const SCROLL_SLACK = 4;

/**
 * On a phone, the row the reader opened, in place of the list: its reading pane (`children`) in
 * the whole height, scrolling in itself with its answer box, under one strip of 44 px that lies
 * over its top. In this order, which is also the order of the focus and of a screen reader:
 *
 * - **Strip**, one line that never wraps: Back, the item's title, the item's marks (`StripMark`:
 *   a question's urgency or an approval's state), Previous, Next, and **More**. The title shortens
 *   to its floor, then the approval mark shortens, then the title can shorten further.
 *   The four buttons keep their width and show shapes rather than words (`phoneControl`).
 *   The strip slides away on scroll down and returns on scroll up or focus. It stays while More
 *   is open and shows for each new row.
 * - **More**: the pane head's controls (`PaneHead`), in a panel over the item under the strip. A
 *   press outside it, a scroll down, a step to another row, and the head's own moves in the item
 *   (Skip to the answer, Next change) close it. A control's refusal or dialog stays in it while it
 *   is open. The Inbox shows it through `more` for a key that reaches one of its controls.
 * - **Body**: the pane, whose scroller starts its content under the strip, and whose question
 *   card draws a short top (`AskCard`), so the item's words start right under the strip.
 */
export function PhoneReadingView({
  children,
  more,
  onBack,
  row,
  steps,
  viewRef,
}: {
  children: ReactNode;
  more: RefObject<PhoneMore | null>;
  onBack: () => void;
  row: InboxListRow;
  steps: ReadingViewSteps;
  /** The view's box, where the Inbox's keys act while it shows (`holdPane`). */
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
  const stripHidden = stripHiddenFor === id && !menuOpen;
  const openMenu = useCallback(() => {
    setMenuFor(id);
    setStripHiddenFor(undefined);
  }, [id]);
  const closeMenu = useCallback(() => setMenuFor(undefined), []);
  const slots = useMemo(() => ({ closeMenu, mark, menu }), [closeMenu, mark, menu]);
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
  usePanelDismiss({ onOpenChange: onMenuOpenChange, open: menuOpen, panelRef, triggerRef });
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
    // item's narrowest form, and the pane would widen it past the screen. The strip and the panel
    // are positioned over the body, so only the body takes the grid's cell.
    <div
      className="relative grid min-h-0 min-w-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[minmax(0,1fr)] overflow-hidden"
      data-inbox-reading-row={id}
      data-testid="inbox-reading-view"
      ref={viewRef}
    >
      <div
        className={`absolute inset-x-0 top-0 z-10 flex h-11 min-w-0 items-center gap-1 transition-transform duration-200 ${canvasText} ${stripHidden ? "-translate-y-full focus-within:translate-y-0" : ""}`}
        data-inbox-reading-bar=""
        data-inbox-strip-hidden={stripHidden ? "" : undefined}
      >
        <button
          aria-label="Back to the Inbox list"
          className={phoneControl}
          data-inbox-back=""
          onClick={onBack}
          type="button"
        >
          <PhoneShape shape="back" />
        </button>
        <ReadingViewTitle row={row} />
        {/* The mark takes nearly all the shrinkage until its content minimum stops it. */}
        <span className="flex shrink-[1000] items-center gap-1 empty:hidden" ref={setMark} />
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
      </div>
      <div
        className={`absolute inset-x-0 top-11 z-20 max-h-[calc(100%-3rem)] overflow-y-auto rounded-xl border p-3 shadow-lg ${card}`}
        data-inbox-more-menu=""
        hidden={!menuOpen}
        id={menuId}
        ref={menuRef}
      />
      <div className="min-h-0 min-w-0 [&_[data-testid=inbox-pane-scroller]]:pt-11" ref={body}>
        <ReadingViewSlotsContext value={slots}>{children}</ReadingViewSlotsContext>
      </div>
    </div>
  );
}
