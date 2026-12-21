import type { ReactNode } from "react";

import { dsGhostHoverOnHead, dsGhostRefused } from "../theme/classes";
import { focusVisibleRing, linkHoverText, linkText } from "../theme/shell-classes";

/** The design language's one control height, set by the pointer and not the window's width: 28 px
 *  with a mouse and 36 px with a finger, at every width. `dsMinHeight` is the same height as a
 *  floor, for a control whose words may wrap. */
export const dsHeight = "h-7 pointer-coarse:h-9";
export const dsMinHeight = "min-h-7 pointer-coarse:min-h-9";

const ghostControlBox = `ds-control inline-flex ${dsHeight} shrink-0 items-center gap-1 rounded-md px-2 text-sm font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${dsGhostHoverOnHead}`;

/**
 * The design language's controls (the design's Part 3 and Part 5, rule 3): one height at every
 * width, set by the primary pointer, 28 px with a mouse and 36 px with a finger
 * (`pointer-coarse:`); the ghost look, words that fill with the hairline grey under the
 * pointer while the control can be pressed and take the disabled shade, with no fill, while it
 * cannot (`disabled` or `aria-disabled`, `refused:` in `styles.css`); and `ds-control`, which
 * keeps that height under the 44 px floor and gives a finger a 44 px press square that takes no
 * room in the layout (`styles.css`).
 */
export const dsGhostControl = `${ghostControlBox} ${dsGhostRefused}`;
export const dsPageGhostControl = `${ghostControlBox} refused:cursor-not-allowed refused:text-page-quiet`;

/** A ghost control that starts a line: the same box, pulled left by its own 8 px of padding, so
 *  its words begin at the content edge with the words under them. A control after something
 *  else on its line keeps `dsGhostControl`. */
export const dsGhostControlStart = `${dsGhostControl} -ml-2`;

/** The box of a filled or outlined send - Answer, Ask back, Approve, Reply - at the one height,
 *  with the room its words need around them. Each look adds its weight and its colours. */
export const dsControlBox = `ds-control inline-flex ${dsHeight} items-center rounded-md px-3 text-sm`;

/** A text action: words in the link colour that do one thing, with no box around them, at the
 *  one height. */
export const dsTextAction = `ds-control inline-flex ${dsHeight} items-center text-sm font-medium ${linkText} ${linkHoverText}`;

/** The trigger of the shared list (`components/MultiSelect.tsx`) where a ghost control stands:
 *  the same look as `dsGhostControl`, narrowing with the row it is in. */
export const dsGhostTrigger = `${dsGhostControl} min-w-0`;
export const dsPageGhostTrigger = `${dsPageGhostControl} min-w-0`;

/** The box a `dsGhostTrigger` holds its own row of a mark and words in (`MultiSelect`'s
 *  `triggerTextClassName`): a flex box, so the row is centred in the 28 px control as the other
 *  boxes of its line are, rather than standing on a block's baseline. */
export const dsGhostTriggerFace = "flex items-center";

/** The same trigger for a value a reader wrote - the login a question is asked of - rather than
 *  the page's own words: it shrinks with its row and grows past one line where the value is
 *  longer than the room, so the value wraps inside its card rather than runs past it. */
export const dsGhostTriggerValue = `ds-control inline-flex ${dsMinHeight} min-w-0 items-center gap-1 rounded-md px-2 text-sm font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${dsGhostHoverOnHead} ${dsGhostRefused}`;

/** A 16 px stroke icon, the design language's one icon size, hidden from assistive technology:
 *  the control that holds it names it. */
function StrokeIcon({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <svg
      aria-hidden="true"
      className={`size-4 shrink-0 ${className ?? ""}`}
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth={1.5}
      viewBox="0 0 16 16"
    >
      {children}
    </svg>
  );
}

/** Snooze's clock; an open-ended snooze draws the clock with a pause in it. */
export function ClockIcon({ className, paused = false }: { className?: string; paused?: boolean }) {
  return (
    <StrokeIcon className={className}>
      <circle cx={8} cy={8} r={6} />
      {paused ? <path d="M6.75 5.75v4.5M9.25 5.75v4.5" /> : <path d="M8 4.75V8l2.25 1.5" />}
    </StrokeIcon>
  );
}

/** The mark that a control opens a menu. */
export function ChevronDownIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <path d="M4.5 6.25 8 9.75l3.5-3.5" />
    </StrokeIcon>
  );
}

/** The "⋯" of a menu of further acts. */
export function MoreIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <path d="M3.5 8h.01M8 8h.01M12.5 8h.01" strokeWidth={2.25} />
    </StrokeIcon>
  );
}

/** The thread order's mark: an arrow up beside an arrow down. */
export function OrderIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <path d="M5 13V3M2.75 5.25 5 3l2.25 2.25M11 3v10M8.75 10.75 11 13l2.25-2.25" />
    </StrokeIcon>
  );
}

/** The assign mark: a person with a plus. */
export function AssignIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <circle cx={6.5} cy={5.5} r={2.5} />
      <path d="M2 13.5c.6-2.3 2.4-3.5 4.5-3.5s3.9 1.2 4.5 3.5M12.5 5v4M10.5 7h4" />
    </StrokeIcon>
  );
}

/** Decline to answer's mark, which stands for its words where a line has no room for them: a
 *  ring with a stroke through it. */
export function DeclineIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <circle cx={8} cy={8} r={5.5} />
      <path d="m4.25 11.75 7.5-7.5" />
    </StrokeIcon>
  );
}

/** Close issue's mark, which stands for its words below 768 px: a ring with a check in it, the
 *  mark an issue that is done carries. */
export function CloseIssueIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <circle cx={8} cy={8} r={5.5} />
      <path d="m5.5 8.25 1.75 1.75 3.25-3.5" />
    </StrokeIcon>
  );
}
