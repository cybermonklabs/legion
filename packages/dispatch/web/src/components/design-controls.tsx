import type { ReactNode } from "react";

import { dsGhostHoverOnHead } from "../theme/classes";
import { focusVisibleRing, linkHoverText, linkText } from "../theme/shell-classes";

/**
 * The design language's controls on the ask card and the issue header (the design's Part 3 and
 * Part 5, rule 3): one height, 36 px and 28 px from `layout-md` (the width of the frame it stands
 * in on the new issue page, the body frame's in the body, and the window's elsewhere); the ghost
 * look, words that fill with the control-edge grey under the pointer; and `ds-control`, which
 * keeps the height at every width and gives a finger a 44 px target (styles.css).
 */
export const dsGhostControl = `ds-control inline-flex h-9 shrink-0 items-center gap-1 rounded-md px-2 text-sm font-medium outline-none focus-visible:ring-2 layout-md:h-7 ${focusVisibleRing} ${dsGhostHoverOnHead}`;

/** A ghost control that starts a line: the same box, pulled left by its own 8 px of padding, so
 *  its words begin at the card's content edge and line up with the question's rather than
 *  standing 8 px inside them (the design's Part 5, 21.2 rule 1; step 9's review, fix 18). A
 *  control that stands after something else on its line keeps `dsGhostControl`: the pull is the
 *  first item's alone, and the line's own rhythm follows it. */
export const dsGhostControlStart = `${dsGhostControl} -ml-2`;

/** The box of the card's filled and outlined sends - Answer, Ask back, Approve, Reply - at the
 *  same one height, with the room its words need around them. Each look adds its weight and its
 *  colours (`components/RefusableButton.tsx`'s `LOOKS`), so a send that says why it refuses and
 *  one that cannot refuse draw the same box. */
export const dsControlBox =
  "ds-control inline-flex h-9 items-center rounded-md px-3 text-sm layout-md:h-7";

/** A text action of the card: words in link colour that do one thing, with no box drawn around
 *  them - the jump to the answer, "Write a reply", and on Threads a reply's own Reply and Edit -
 *  at the same one height as the card's other controls. */
export const dsTextAction = `ds-control inline-flex h-9 items-center text-sm font-medium layout-md:h-7 ${linkText} ${linkHoverText}`;

/** The trigger of the shared list (`components/MultiSelect.tsx`) where a ghost control stands:
 *  the same look as `dsGhostControl`, narrowing with the row it is in. The trigger is the button
 *  itself, so it draws the focus ring, and `ds-control` keeps the design's height at every width
 *  and gives a finger a 44 px press square (styles.css). */
export const dsGhostTrigger = `${dsGhostControl} min-w-0`;

/** The box a `dsGhostTrigger` holds its own row of a mark and words in (`MultiSelect`'s
 *  `triggerTextClassName`): a flex box, so the row is centred in the 28 px control as every
 *  other box of the line it stands on is. As the shared list's default block, the row stood on
 *  that block's own line, whose baseline is the mark's foot, and its words stood 2 px above the
 *  kind's beside them in the ask card's head (`e2e/ask-header-sweep.e2e.ts`, the head's one
 *  baseline; the design's Part 2, 9.2 row 1). */
export const dsGhostTriggerFace = "flex items-center";

/** The same trigger for a control whose words are a stored value a reader wrote - the login of
 *  the person a question is asked of - rather than the page's own: it shrinks with the row it is
 *  in and grows past the one line where the value is longer than the room, so the value wraps
 *  inside its card rather than runs past it (the design's Part 5, 21.2 rule 4). */
export const dsGhostTriggerValue = `ds-control inline-flex min-h-9 min-w-0 items-center gap-1 rounded-md px-2 text-sm font-medium outline-none focus-visible:ring-2 layout-md:min-h-7 ${focusVisibleRing} ${dsGhostHoverOnHead}`;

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

/** Decline to answer's mark, which stands for the words on a phone (critic v7's fault 2): a
 *  ring with a stroke through it, the "no answer" mark. */
export function DeclineIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <circle cx={8} cy={8} r={5.5} />
      <path d="m4.25 11.75 7.5-7.5" />
    </StrokeIcon>
  );
}

/** Close issue's mark, which stands for its words below a 768 px frame, where the header's row
 *  has no room for them (step 9's review, fix 7): a ring with a check in it, the mark an issue
 *  that is done carries. */
export function CloseIssueIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <circle cx={8} cy={8} r={5.5} />
      <path d="m5.5 8.25 1.75 1.75 3.25-3.5" />
    </StrokeIcon>
  );
}
