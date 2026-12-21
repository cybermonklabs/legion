import type { ReactNode } from "react";

import {
  pageInkFill,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedHoverToSecondary,
} from "../theme/shell-classes";
import { dsHeight } from "./design-controls";
import { useTooltips } from "./tooltips";

/** The one pin glyph: an outline that fills with `currentColor` once pinned. */
function PinIcon({ pinned }: { pinned: boolean }): ReactNode {
  return (
    <svg aria-hidden="true" className="h-4 w-4" fill="none" viewBox="0 0 16 16">
      <path
        d="M5 2.5h6v3l1.5 2v1H9v4.75L8 14.5l-1-1.25V8.5H3.5v-1L5 5.5z"
        fill={pinned ? "currentColor" : "none"}
        stroke="currentColor"
        strokeLinejoin="round"
        strokeWidth="1.25"
      />
    </svg>
  );
}

/** A pin toggle: 44 px tap target that shrinks to 32 px on desktop, `aria-pressed` for the
 *  pinned state, filled primary once pinned. `quiet` is for hosts that show one per row
 *  (conversation turns): no resting border, so a list is not a column of boxes, and the 44 px
 *  target on every breakpoint, so a turn's height never depends on its asynchronously rendered
 *  Markdown body (`ViewportAnchor` compensates React commits, not that later DOM swap). `design`
 *  draws it as a design control instead (today's issue head): a square of the one control
 *  height, 28 px with a mouse and 36 px with a finger, with its 44 px press square, and no
 *  resting border (the design's Part 5, 21.2 rule 3). */
export function PinButton({
  className,
  design = false,
  disabled = false,
  label,
  onClick,
  pinned,
  quiet = false,
  title,
}: {
  className?: string;
  design?: boolean;
  disabled?: boolean;
  label: string;
  onClick: () => void;
  pinned: boolean;
  quiet?: boolean;
  /** A shorter tooltip than `label`, for a host whose label names a long thing. Drawn only on
   *  a surface that offers tooltips (`components/tooltips.tsx`). */
  title?: string;
}): ReactNode {
  const tooltips = useTooltips();
  const resting =
    quiet || design
      ? textMutedHoverToSecondary
      : `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;
  // Inside `NoTooltips` each colour is one of the new issue page's: pinned is filled with the
  // page's ink, as its one filled control is; unpinned is its header control's rule and muted
  // words, or quiet words that turn muted under the pointer for a quiet pin.
  const look = tooltips
    ? pinned
      ? `${primaryButtonBg} ${primaryButtonEnabledHoverBg}`
      : resting
    : pinned
      ? pageInkFill
      : quiet
        ? `${pageQuietText} hover:text-page-muted`
        : `${pageLineBorder} ${pageMutedText}`;
  const shape = design
    ? `ds-control inline-flex ${dsHeight} w-7 shrink-0 items-center justify-center rounded-md pointer-coarse:w-9`
    : `flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg ${quiet ? "" : "md:min-h-8 md:min-w-8"}`;
  return (
    <button
      aria-label={label}
      aria-pressed={pinned}
      className={`${shape} disabled:cursor-not-allowed disabled:opacity-50 ${look} ${className ?? ""}`}
      disabled={disabled}
      onClick={onClick}
      title={tooltips ? (title ?? label) : undefined}
      type="button"
    >
      <PinIcon pinned={pinned} />
    </button>
  );
}
