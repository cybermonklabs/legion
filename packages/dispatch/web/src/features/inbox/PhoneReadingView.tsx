import { useQuery } from "@tanstack/react-query";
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

import { issueQuery } from "../../api/queries";
import { StripTitle, stripTitleWidth } from "../../components/strip-text";
import { usePanelDismiss } from "../../components/usePanelDismiss";
import { textMutedOnCanvas } from "../../theme/classes";
import { canvasText, card } from "../../theme/shell-classes";
import { ASK_CARD_WORDS } from "../ask-body/ask-body-words";
import { placeInView, putTheBoxAt } from "../doc/readers-place";
import { type KeyboardWrites, useKeyboardFrame } from "../shell/useKeyboardFit";
import { IssueUnit } from "./AskFrameHead";
import { AskOwnerLink, InboxOwnerLink, inboxAskOwner, ThreadOwnerLine } from "./AskOwnerLink";
import { type InboxListRow, rowId, threadOwner } from "./list-row";
import { PhoneBackButton, PhoneShape, phoneControl } from "./phone-controls";
import { PANE_SCROLLER_SELECTOR } from "./reading-view-landing";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { useSwipeBetweenItems } from "./swipe-between-items";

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

/** The issue of the open row, as the strip draws it: one unit, with the status its row carries
 *  (an ask's or a thread's), or the issue's own read for a row from a server that writes none -
 *  the read the thread's own body already holds, so the strip asks for nothing a second time.
 *
 *  It goes through the strip's shared grid (`components/strip-text.tsx`'s `StripTitle`), as the
 *  owner link's strip form does: the cell is held to the issue's whole key as its floor, and the
 *  unit takes the strip's form (`onStrip`), where the key stays whole and the title goes through
 *  `StripText`, cut on one line rather than clamped, so no part of a letter is ever drawn cut. */
function StripIssue({
  issue,
  status,
}: {
  issue: { readonly key: string; readonly title: string };
  status: string | undefined;
}): ReactNode {
  const read = useQuery({ ...issueQuery(issue.key), enabled: status === undefined });
  return (
    // The floor is the issue's whole key: the strip never squeezes it below the key, and the
    // mark beside it gives way first (the triage's item 3). `stripFloor`'s three letters and
    // an ellipsis left the issue about 55 px, where the key, the title and the mark each
    // wrapped onto a line of their own.
    <StripTitle floor={issue.key}>
      <IssueUnit
        className={stripTitleWidth}
        elementTiming="inbox-content"
        issueKey={issue.key}
        onStrip
        status={status ?? read.data?.status}
        title={issue.title}
      />
    </StripTitle>
  );
}

/** The open item's title on a phone's strip: the issue, document or session it belongs to, as
 *  the list's row names it, on one line that ends in an ellipsis; a project document's question
 *  says so (the design's Part 2, 9.2 row 2). Its box clips what runs past its room, so the card's
 *  kind the strip carries beside it (`StripMark`) is never drawn over.
 *
 *  An issue is the same unit the card's head draws at every other width - its status, its key and
 *  its title, cut after a whole word (`AskFrameHead`'s `IssueUnit`) - since below 768 px the
 *  strip is where the issue stands and the head draws none, so the issue reads the same way
 *  wherever it is drawn (Verification v25; c-fixes row 16).
 *
 *  A question on a project document has no issue, so its owner link draws the strip's own form
 *  (`AskOwnerLink`'s `fitStrip`): the project and name shorten to their first three characters
 *  and an ellipsis before the line gives way, and the link carries its whole text as its title.
 *
 *  Its text is the Inbox's first-screen target in the reading view (`FIRST_SCREEN_TARGETS`): the
 *  view hides the list, and the card's head under the strip draws no issue of its own. */
function ReadingViewTitle({ row }: { row: InboxListRow }): ReactNode {
  const owner =
    row.kind === "ask"
      ? inboxAskOwner(row.ask)
      : row.kind === "answered"
        ? row.answered.entries[0].owner
        : threadOwner(row.thread);
  const issue = owner?.issue;
  if (issue !== undefined) {
    return (
      // `shrink-0 grow`, not `flex-1`: the cell's own basis is the issue's key
      // (`StripTitle`'s floor), so the strip's line asks for more room than it has and the
      // marks beside it give way, rather than the issue taking whatever the marks leave. With
      // `flex-1` the basis was nothing, the line always fitted, nothing ever shrank, and an
      // approval's "Map-ci-scripts-docs v1" pill left the issue 34 px (the triage's item 3).
      <div
        className="flex min-w-0 shrink-0 grow items-center overflow-hidden"
        data-inbox-reading-title=""
      >
        <StripIssue
          issue={issue}
          status={
            row.kind === "ask"
              ? row.ask.issue?.status
              : row.kind === "thread"
                ? row.thread.issue?.status
                : undefined
          }
        />
      </div>
    );
  }
  return (
    <div
      className={`flex items-center text-sm ${row.kind === "thread" ? "flex-1 min-w-0" : "flex-auto"}`}
      data-inbox-reading-title=""
    >
      {row.kind === "ask" ? (
        <>
          <InboxOwnerLink ask={row.ask} elementTiming="inbox-content" fitStrip rowOwner={false} />
          {row.ask.document === undefined || row.ask.issue_key !== null ? null : (
            <span className={`shrink-0 text-sm whitespace-nowrap ${textMutedOnCanvas}`}>
              {` · ${ASK_CARD_WORDS.project_document}`}
            </span>
          )}
        </>
      ) : row.kind === "answered" ? (
        <AskOwnerLink
          askId={row.answered.id}
          elementTiming="inbox-content"
          fitStrip
          owner={row.answered.entries[0].owner}
        />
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
/** What the reader does to move the column themselves, which a scroll of the page's own - the
 *  column placing itself as a row opens - never does. They are the acts the column's own hold
 *  reads (`inbox/pane-placement.ts`), so the strip and the placement agree on whose move a
 *  scroll is. */
const READER_MOVES = ["pointerdown", "wheel", "touchstart", "keydown"] as const;

/**
 * On a phone, the row the reader opened, in place of the list: its reading pane (`children`) in
 * the whole height, scrolling in itself with its answer box, under one strip of 44 px that lies
 * over its top. In this order, which is also the order of the focus and of a screen reader:
 *
 * - **Strip**, one line that never wraps: Back, the item's marks (`StripMark`: a question's kind
 *   with its mark and its word, an approval's short state - which document of the request awaits
 *   the reader, never its whole chip, which the line cut), the item's title, which is the one
 *   element that shortens, the previous and the next item, and **More**. Each control is a shape
 *   and no word (`phoneControl`). It slides away as the reader scrolls the item down and comes
 *   back as they scroll up or as the focus enters it; it stays while More is open, and each row
 *   opens with it in place.
 *   While rows are marked, the selection bar takes the strip's place and the item's Previous
 *   item, Next item and More move into its leading slot after Back.
 * - **More**: the pane head's controls (`PaneHead`), in a panel over the item under the strip. A
 *   press outside it, a scroll down, a step to another row, and the head's own moves in the item
 *   (Skip to the answer, Next change) close it. A control's refusal or dialog stays in it while it
 *   is open. The Inbox shows it through `more` for a key that reaches one of its controls.
 * - **Body**: the pane, whose scroller starts its content under the strip, and whose question
 *   card draws a short top (`AskCard`), so the item's words start right under the strip. An
 *   approval's whole state draws in the item, under its question, where it wraps
 *   (`AskCard`'s `approvalState`). A swipe across it opens the item beside it, as Previous and
 *   Next do (`swipe-between-items.ts`).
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
  // (`EnclosingPanel`, which the head draws its controls in), so a pick in it leaves More open
  // with the control's refusal and its Retry in sight.
  const holdPanels = usePanelDismiss({
    onOpenChange: onMenuOpenChange,
    open: menuOpen,
    panelRef,
    triggerRef,
  });
  // Whether the More panel holds anything to open. The item's head portals its controls into it
  // (`reading-view-slots.tsx`'s `PaneHead`), and a head with no controls - a question or a
  // thread whose card's own frame head carries them all (the design's Part 2, 9.4; step 9's
  // review, fix 5) - leaves it empty. An empty panel gets no More: a control that opens nothing
  // is one the reader presses for nothing, and its 44 px press square stood over the card's own
  // "⋯" below it. The panel is written by a portal, so it is watched rather than counted at
  // render.
  const [menuHolds, setMenuHolds] = useState(false);
  useEffect(() => {
    if (menu === null) {
      setMenuHolds(false);
      return;
    }
    const read = () => setMenuHolds(menu.childElementCount > 0);
    read();
    const watch = new MutationObserver(read);
    watch.observe(menu, { childList: true, subtree: true });
    return () => watch.disconnect();
  }, [menu]);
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
  //
  // The strip hides for a scroll of the reader's alone. The column places itself as a row opens
  // - at the section an approval's question is about, at a decision's block
  // (`inbox/pane-placement.ts`) - and that write scrolls the column down by as much as the
  // reader ever would; read as the reader's it hid the strip the moment the row opened, and
  // Back, the item's key and "⋯" stood off the top of the window until the reader scrolled up.
  // So the view waits for the reader to press, scroll, touch or type in it, for the row it
  // shows, before a downward scroll hides anything; the four acts are the ones the column's own
  // hold reads, so the two agree on whose move a scroll is.
  useEffect(() => {
    if (selectionShown) return;
    const element = body.current;
    if (element === null) return;
    let last = element.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR)?.scrollTop ?? 0;
    let moving = false;
    const onScroll = (event: Event) => {
      const scroller = event.target;
      if (!(scroller instanceof HTMLElement) || !scroller.matches(PANE_SCROLLER_SELECTOR)) return;
      const top = scroller.scrollTop;
      const moved = top - last;
      last = top;
      if (top <= STRIP_HEIGHT || moved < -SCROLL_SLACK) {
        setStripHiddenFor(undefined);
      } else if (moving && moved > SCROLL_SLACK) {
        setStripHiddenFor(id);
        setMenuFor(undefined);
      }
    };
    const moves = () => {
      moving = true;
    };
    element.addEventListener("scroll", onScroll, { capture: true, passive: true });
    for (const act of READER_MOVES) {
      element.addEventListener(act, moves, { capture: true, passive: true });
    }
    return () => {
      element.removeEventListener("scroll", onScroll, { capture: true });
      for (const act of READER_MOVES) element.removeEventListener(act, moves, { capture: true });
    };
  }, [id, selectionShown]);
  // The next row opens at its top, not where the reader left the last one: the pane's scroller
  // outlives the row. Set before the step, so a flow that places its row (a decision block at
  // its section) places it after this.
  const step = (go: ((event: Event) => void) | undefined) =>
    go === undefined
      ? undefined
      : (event: Event) => {
          const scroller = body.current?.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
          if (scroller !== null && scroller !== undefined) putTheBoxAt(scroller, 0);
          go(event);
        };
  const previous = step(steps.previous);
  const next = step(steps.next);
  // A swipe across the item steps the same way, which is what a reader reaches for on a phone,
  // where Previous and Next are two squares at the far end of the strip.
  useSwipeBetweenItems(body, { next, previous });
  // The item's own controls: at the end of the strip, and in the selection bar's leading slot
  // while that bar stands in the strip's place (`itemControlsHost`).
  const itemControls = (
    <>
      <button
        aria-label="Previous item"
        className={phoneControl}
        data-inbox-previous=""
        disabled={previous === undefined}
        onClick={previous === undefined ? undefined : (event) => previous(event.nativeEvent)}
        type="button"
      >
        <PhoneShape shape="previous" />
      </button>
      <button
        aria-label="Next item"
        className={phoneControl}
        data-inbox-next=""
        disabled={next === undefined}
        onClick={next === undefined ? undefined : (event) => next(event.nativeEvent)}
        type="button"
      >
        <PhoneShape shape="next" />
      </button>
      {/* More only where its panel holds something (`menuHolds`): a card whose own frame head
          carries every control of the item leaves the panel empty, and a control that opens
          nothing is one the reader presses for nothing (step 9's review, fix 5). */}
      {menuHolds ? (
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
      ) : null}
    </>
  );
  return (
    // One column and one row of `minmax(0, 1fr)`: an implicit track is as wide as its widest
    // item's narrowest form, and the pane would widen it past the screen. The strip and the panel
    // are positioned over the body, so only the body takes the grid's cell.
    //
    // `-mx-5` gives the open item the window's own width: the Inbox's phone layout insets
    // `<main>` by 20 px for the room a list row's checkbox square reaches into (`app.tsx`'s
    // `mainInset`), and the reading view draws no list. The card's head needs every pixel of
    // the window at 390 px - the kind, the urgency, the priority, Snooze and "⋯" stand in
    // 352 px, and in 312 px they took two rows (the triage's item 3) - and the card's own
    // 12 px padding is the content edge there. The strip takes the 20 px back below, so its
    // controls and their press squares stand where they stood.
    <div
      className="relative -mx-5 grid min-h-0 min-w-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[minmax(0,1fr)] overflow-hidden"
      data-inbox-reading-row={id}
      data-testid="inbox-reading-view"
      ref={viewRef}
    >
      {/* 8 px between the strip's 36 px controls, so the centres stand 44 px apart and each
          control's 44 px hit target (`ds-control`) is its own.

          The strip lies over the column, so only its own controls take a press: the blank
          ground between and around them passes one on. Otherwise a press beside a control of
          the card's head, 21 px above its centre and inside the 44 px square a finger is owed
          (Part 5, 22.3), landed on the strip's ground and missed the control.

          The strip's own controls fill its 44 px, so the card's head cannot start higher than
          47 px: the two press squares would overlap (step 9's review, fix 4, read in the rows
          file's row 15 - the item's first words are the strip's, within 56 px of the window's
          top, and the card's body within 92 px).

          `px-5` is the page's own inset, which the view gives back to the strip alone: the
          card under it takes the window's width (above).

          While rows are marked the selection bar takes the strip's place, and the item's own
          controls move into the bar's leading slot after its Back (`itemControlsHost`). */}
      {selectionShown ? null : (
        <div
          className={`pointer-events-none absolute inset-x-0 top-0 z-10 flex h-11 min-w-0 items-center gap-2 px-5 transition-transform duration-200 [&>*]:pointer-events-auto ${canvasText} ${stripHidden ? "-translate-y-full focus-within:translate-y-0" : ""}`}
          data-inbox-reading-bar=""
          data-inbox-strip-hidden={stripHidden ? "" : undefined}
        >
          <PhoneBackButton onBack={onBack} />
          {/* The marks give way before the issue does: an approval's "Verification v2" pill is
              as wide as its document's name, and the issue the strip is there to name must read
              whole beside it (the triage's item 3). Each mark holds its own whole words as its
              title and in its accessible name. */}
          <span className="flex min-w-0 shrink items-center gap-1 empty:hidden" ref={setMark} />
          <ReadingViewTitle row={row} />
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
      {/* 45 px, the one inset that meets both bounds the card's head stands between at 390 px.
          The strip is 44 px and its controls' centres sit at 22 px; the card's head line is one
          36 px control under the card's 1 px rule, so its box starts at `inset + 1`. Its press
          square is not centred on it: it starts at the strip's foot and runs 44 px down
          (`styles.css`), so the strip keeps its own 44 px squares and the head's line may stand
          2 px higher than a centred square would allow. The head's words are painted 10 px into
          that 36 px line, so they start at `inset + 11` and row 15 holds them to 56 px from the
          window's top (Verification v65); the card's body starts 8 px under the head's foot, at
          `inset + 45`, within the 92 px of row 1. The inset goes while the selection bar stands
          in the strip's place, which takes its own room above the item. */}
      {/* The item's own scroller takes no sideways pan and no sideways overscroll to the
          browser: in a window with touch that the browser does not read as a phone's - a
          tri-fold's 1022 px, a desktop Chromium with touch on - a swipe across the item that
          reached the browser was its own back gesture, so a swipe to the right left the Inbox
          and the next left Dispatch (fault 2).

          `touch-action` stands on the scroller rather than on this box, which is the element
          the swipe is read on (`swipe-between-items.ts`): the browser reads the chain from
          where the finger lands up to the scroller that would take the pan, and a value above
          that scroller is never read. Measured at 1022 px in the full Chromium: with
          `pan-y pinch-zoom` on this box and `auto` on the scroller, one swipe to the right
          still made the browser's own back traversal (its document's navigation type reads
          `back_forward`), and with it on the scroller the swipe makes one navigation, the
          page's own. A code block, a table or the board keeps its sideways pan, since the
          chain from a finger inside one up to that block holds nothing of this. The root
          carries the overscroll rule as well (styles.css), since a scroller passes what it
          does not take up its chain. */}
      <div
        className={`min-h-0 min-w-0 [&_[data-testid=inbox-pane-scroller]]:[touch-action:pan-y_pinch-zoom] [&_[data-testid=inbox-pane-scroller]]:overscroll-x-none ${selectionShown ? "" : "[&_[data-testid=inbox-pane-scroller]]:pt-[45px]"}`}
        ref={body}
      >
        <ReadingViewSlotsContext value={slots}>{children}</ReadingViewSlotsContext>
      </div>
    </div>
  );
}
