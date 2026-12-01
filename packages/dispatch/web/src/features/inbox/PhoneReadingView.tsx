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

import { issueQuery } from "../../api/queries";
import { usePanelDismiss } from "../../components/usePanelDismiss";
import { textMutedOnCanvas } from "../../theme/classes";
import { canvasText, card } from "../../theme/shell-classes";
import { ASK_CARD_WORDS } from "../ask-body/ask-body-words";
import { type KeyboardWrites, useKeyboardFrame } from "../shell/useKeyboardFit";
import { IssueUnit } from "./AskFrameHead";
import { InboxOwnerLink, inboxAskOwner, ThreadOwnerLine } from "./AskOwnerLink";
import { type InboxListRow, rowId, threadOwner } from "./list-row";
import { PhoneShape, phoneControl } from "./phone-controls";
import { PANE_SCROLLER_SELECTOR } from "./reading-view-landing";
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

/** The issue of the open row, as the strip draws it: one unit, with the status its row carries
 *  (an ask's) or the issue's own read (a thread's, whose row names key and title alone - the
 *  read the thread's own body already holds, so the strip asks for nothing a second time). */
function StripIssue({
  issue,
  status,
}: {
  issue: { readonly key: string; readonly title: string };
  status: string | undefined;
}): ReactNode {
  const read = useQuery({ ...issueQuery(issue.key), enabled: status === undefined });
  return (
    <IssueUnit
      className="min-w-0 flex-1"
      issueKey={issue.key}
      status={status ?? read.data?.status}
      title={issue.title}
    />
  );
}

/** The open item's title on a phone's strip: the issue, document or session it belongs to, as
 *  the list's row names it, on one line that ends in an ellipsis; a project document's question
 *  says so (the design's Part 2, 9.2 row 2). Its box clips what runs past its room, so the card's
 *  kind the strip carries beside it (`StripMark`) is never drawn over (dispatch://INFRA-6758).
 *
 *  An issue is the same unit the card's head draws at every other width - its status, its key and
 *  its title, cut after a whole word (`AskFrameHead`'s `IssueUnit`) - since below 768 px the
 *  strip is where the issue stands and the head draws none, so the issue reads the same way
 *  wherever it is drawn (INFRA-6758's architect, Verification v25; c-fixes row 16). */
function ReadingViewTitle({ row }: { row: InboxListRow }): ReactNode {
  const owner = row.kind === "ask" ? inboxAskOwner(row.ask) : threadOwner(row.thread);
  const issue = owner?.issue;
  if (issue !== undefined) {
    return (
      <div className="flex min-w-0 flex-1 items-center overflow-hidden" data-inbox-reading-title="">
        <StripIssue issue={issue} status={row.kind === "ask" ? row.ask.issue?.status : undefined} />
      </div>
    );
  }
  return (
    <div
      className="flex min-w-0 flex-1 items-center overflow-hidden [&>*]:min-w-0 [&>*]:truncate"
      data-inbox-reading-title=""
    >
      {row.kind === "ask" ? (
        <>
          <InboxOwnerLink ask={row.ask} rowOwner={false} />
          {row.ask.document === undefined || row.ask.issue_key !== null ? null : (
            <span className={`shrink-0 text-sm whitespace-nowrap ${textMutedOnCanvas}`}>
              {` · ${ASK_CARD_WORDS.project_document}`}
            </span>
          )}
        </>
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
 * - **Strip**, one line that never wraps: Back, the item's marks (`StripMark`: a question's kind
 *   with its mark and its word, an approval's short state - which document of the request awaits
 *   the reader, never its whole chip, which the line cut), the item's title, which is the one
 *   element that shortens, the previous and the next item, and **More**. Each control is a shape
 *   and no word (`phoneControl`). It slides away as the reader scrolls the item down and comes
 *   back as they scroll up or as the focus enters it; it stays while More is open, and each row
 *   opens with it in place.
 * - **More**: the pane head's controls (`PaneHead`), in a panel over the item under the strip. A
 *   press outside it, a scroll down, a step to another row, and the head's own moves in the item
 *   (Skip to the answer, Next change) close it. A control's refusal or dialog stays in it while it
 *   is open. The Inbox shows it through `more` for a key that reaches one of its controls.
 * - **Body**: the pane, whose scroller starts its content under the strip, and whose question
 *   card draws a short top (`AskCard`), so the item's words start right under the strip. An
 *   approval's whole state draws in the item, under its question, where it wraps
 *   (`AskCard`'s `approvalState`).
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
      {/* 8 px between the strip's 36 px controls, so the centres stand 44 px apart and each
          control's 44 px hit target (`ds-control`) is its own (dispatch://INFRA-6758). */}
      <div
        className={`absolute inset-x-0 top-0 z-10 flex h-11 min-w-0 items-center gap-2 transition-transform duration-200 ${canvasText} ${stripHidden ? "-translate-y-full focus-within:translate-y-0" : ""}`}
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
        <span className="flex shrink-0 items-center gap-1 empty:hidden" ref={setMark} />
        <ReadingViewTitle row={row} />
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
