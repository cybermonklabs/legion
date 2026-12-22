import {
  type ReactNode,
  type RefCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { canvasText, focusVisibleRing, linkHoverText, linkText } from "../../theme/shell-classes";
import { placeInView, putTheBoxAt } from "../doc/readers-place";
import { type KeyboardWrites, useKeyboardFrame } from "../shell/useKeyboardFit";
import { IssueUnit } from "./AskFrameHead";
import { AskOwnerLink, InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { theAnswerKeeperMovedIt } from "./answer-place";
import { type InboxListRow, rowId, threadOwner } from "./list-row";
import { takeSectionPlacement } from "./pane-placement";
import { PhoneShape } from "./phone-controls";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { ReadingViewSlotsContext, StripMarkHost } from "./reading-view-slots";

/** The reading view's way to the rows beside the open one, in the order the list draws them:
 *  undefined where the open row has no row that side (`PaneSelection.neighbour`). */
interface ReadingViewSteps {
  readonly next: ((event: Event) => void) | undefined;
  readonly previous: ((event: Event) => void) | undefined;
}

/** The issue keeps its whole key on the strip; only its title gives way. */
function ReadingViewTitle({ row }: { row: InboxListRow }): ReactNode {
  const issue =
    row.kind === "ask"
      ? row.ask.issue_key === null
        ? undefined
        : { key: row.ask.issue_key, title: row.ask.issue?.title ?? row.ask.issue_key }
      : row.kind === "answered"
        ? row.answered.entries[0].owner.issue
        : threadOwner(row.thread)?.issue;
  if (issue !== undefined) {
    return (
      <div
        className="flex min-w-0 flex-1 items-center"
        data-ask-head-issue=""
        data-inbox-reading-title=""
      >
        <IssueUnit
          className="min-w-0 flex-1"
          elementTiming="inbox-content"
          issueKey={issue.key}
          onStrip
          title={issue.title}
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
        <InboxOwnerLink ask={row.ask} elementTiming="inbox-content" fitStrip rowOwner={false} />
      ) : row.kind === "answered" ? (
        <AskOwnerLink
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

// These belong to the reading strip, not the controls sized by the generic table bar rule.
const readingControl = `inline-flex h-7 w-9 shrink-0 items-center justify-center rounded-md text-base outline-none focus-visible:ring-2 disabled:opacity-40 pointer-coarse:size-11 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

/** The phone reading view shows the selected item below its issue and navigation strip. */
export function PhoneReadingView({
  children,
  itemControlsHost,
  onBack,
  row,
  selectionShown,
  steps,
  viewRef,
}: {
  children: ReactNode;
  /** The selection bar's host for the item controls, once the bar is drawn. */
  itemControlsHost: HTMLSpanElement | null;
  onBack: () => void;
  row: InboxListRow;
  selectionShown: boolean;
  steps: ReadingViewSteps;
  /** The view's box, where the Inbox's keys act while it shows (`holdPane`). */
  viewRef: RefCallback<HTMLDivElement>;
}): ReactNode {
  const id = rowId(row);
  const [mark, setMark] = useState<HTMLElement | null>(null);
  const [stripHiddenFor, setStripHiddenFor] = useState<string | undefined>(undefined);
  const stripHidden = stripHiddenFor === id;
  useLayoutEffect(() => {
    if (selectionShown) setStripHiddenFor(undefined);
  }, [selectionShown]);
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
      // Opening a document at its section or keeping an answer still is not a reader scroll.
      if (takeSectionPlacement(scroller) || theAnswerKeeperMovedIt(scroller)) return;
      if (top <= STRIP_HEIGHT || moved < -SCROLL_SLACK) {
        setStripHiddenFor(undefined);
      } else if (moved > SCROLL_SLACK) {
        setStripHiddenFor(id);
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
        className={`${readingControl}${selectionShown ? "" : " col-start-4"}`}
        data-inbox-previous=""
        disabled={previous === undefined}
        onClick={previous}
        type="button"
      >
        <PhoneShape shape="previous" />
      </button>
      <button
        aria-label="Next item"
        className={`${readingControl}${selectionShown ? "" : " col-start-5 justify-self-center"}`}
        data-inbox-next=""
        disabled={next === undefined}
        onClick={next}
        type="button"
      >
        <PhoneShape shape="next" />
      </button>
    </>
  );
  return (
    // One column and one row of `minmax(0, 1fr)`: an implicit track is as wide as its widest
    // item's narrowest form, and the pane would widen it past the screen. The strip and the panel
    // are positioned over the body, so only the body takes the grid's cell.
    <div
      className="relative -mx-5 grid min-h-0 min-w-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[minmax(0,1fr)] overflow-hidden"
      data-inbox-reading-row={id}
      data-testid="inbox-reading-view"
      ref={viewRef}
    >
      {/* The edge buttons use the page gutters, leaving the issue the rest of the strip.
          The 44 px touch boxes meet at their edges; they do not need another gap. */}
      {selectionShown ? null : (
        <div
          className={`pointer-events-none absolute inset-x-0 top-0 z-10 grid h-11 min-w-0 grid-cols-[2.25rem_minmax(0,1fr)_auto_auto_2.25rem] items-center transition-transform duration-200 pointer-coarse:grid-cols-[2.75rem_minmax(0,1fr)_auto_auto_2.75rem] [&>*]:pointer-events-auto ${canvasText} ${stripHidden ? "-translate-y-full focus-within:translate-y-0" : ""}`}
          data-inbox-reading-bar=""
          data-inbox-strip-hidden={stripHidden ? "" : undefined}
        >
          <button
            aria-label="Back to the Inbox list"
            className={`${readingControl} col-start-1 justify-self-center`}
            data-inbox-back=""
            onClick={onBack}
            type="button"
          >
            <PhoneShape shape="back" />
          </button>
          <ReadingViewTitle row={row} />
          <span className="col-start-3 flex items-center gap-1" ref={setMark} />
          {itemControls}
        </div>
      )}
      {selectionShown && itemControlsHost !== null
        ? createPortal(itemControls, itemControlsHost)
        : null}
      <div
        className={`min-h-0 min-w-0 ${selectionShown ? "" : "[&_[data-testid=inbox-pane-scroller]]:pt-[45px]"}`}
        ref={body}
      >
        <ReadingViewSlotsContext value={true}>
          <StripMarkHost value={mark}>{children}</StripMarkHost>
        </ReadingViewSlotsContext>
      </div>
    </div>
  );
}
