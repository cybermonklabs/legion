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
import { useTooltips } from "./tooltips";

/** The one pin glyph: an outline that fills with `currentColor` once pinned. It is drawn by the
 *  pin toggle below, and by the new issue page's own header control, which draws it alone below
 *  768 px and its words beside it above (`features/issue-page/IssueHeader.tsx`). */
export function PinIcon({ className, pinned }: { className?: string; pinned: boolean }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className={`h-4 w-4 shrink-0 ${className ?? ""}`}
      fill="none"
      viewBox="0 0 16 16"
    >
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

/** A pin toggle: `main`'s is a 44 px tap target that shrinks to 32 px on desktop, `aria-pressed`
 *  for the pinned state, filled primary once pinned. `quiet` is for hosts that show one per row
 *  (conversation turns): no resting border, so a list is not a column of boxes, and the 44 px
 *  target on every breakpoint, so a turn's height never depends on its asynchronously rendered
 *  Markdown body (`ViewportAnchor` compensates React commits, not that later DOM swap).
 *
 *  `design` is this part's own look, taken by the surfaces its design draws - the issue header,
 *  the issue's sidebar and its history, the margin's pinned list, the Activity tab and a
 *  conversation turn: the design language's one control height (Part 3, 15.1), 28 px from
 *  768 px up and 36 px below it, with the 44 px press square `ds-control` hangs off it as an
 *  `::after` that takes no room in the line. It is a prop and never the component's own, so a
 *  surface this part does not govern - the Agents page, an agent's conversation, the shell's
 *  sidebar - keeps `main`'s box, which an R8 row reads at the base. */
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
  /** Whether the toggle takes this part's own control height (above). */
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
  const resting = quiet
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
  return (
    <button
      aria-label={label}
      aria-pressed={pinned}
      // This part's own height where its design draws the toggle (`design`): the design
      // language's one control height at each width (Part 3, 15.1), 28 px from 768 px up and
      // 36 px below it, with the 44 px press square `ds-control` draws around it under a
      // finger. Everywhere else `main`'s box, the 44 px target that shrinks to 32 px on a
      // desktop.
      className={`flex shrink-0 items-center justify-center rounded-lg disabled:cursor-not-allowed disabled:opacity-50 ${
        design
          ? "ds-control h-7 w-7 max-md:h-9 max-md:w-9"
          : `min-h-11 min-w-11 ${quiet ? "" : "md:min-h-8 md:min-w-8"}`
      } ${look} ${className ?? ""}`}
      disabled={disabled}
      onClick={onClick}
      title={tooltips ? (title ?? label) : undefined}
      type="button"
    >
      <PinIcon pinned={pinned} />
    </button>
  );
}
