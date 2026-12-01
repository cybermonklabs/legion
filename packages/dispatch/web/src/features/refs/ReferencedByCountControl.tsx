import type { ReactNode, Ref } from "react";

import { surfaceMutedStrongBg, textSecondaryHoverToPrimary } from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageQuietText,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { referencedByControlName } from "../issue-page/details-names";
import { PROPERTY_LABELS } from "../issue-page/page-structure";
import { ROW_LINK } from "../issue-page/row-references";

export interface ReferencedByCountControlProps {
  /** Ref forwarded to the button element (used by Details' focus hand-off). */
  buttonRef?: Ref<HTMLButtonElement>;
  /** `aria-controls` id of the open Referenced by panel. */
  controls: string;
  /** The issue's `referenced_by_count`, or `null` while the background fill has not counted it. */
  count: number | null;
  /** Whether the Referenced by panel is currently open (`aria-expanded`). */
  expanded: boolean;
  /** Opens or closes the Referenced by panel. Ignored when `count === 0`. */
  onToggle: () => void;
  /** `pill` for today's issue header (where `HeaderDetails` draws the "Referenced by" label beside
   *  the value); `margin` for the new issue page's Details panel (which draws the label and the
   *  parenthesized count together). */
  variant: "margin" | "pill";
}

/**
 * Shared Referenced-by count control used by both today's issue header and the new issue page's
 * margin. Draws the same `<button>` element and padding for 0, null and any positive count, and
 * reserves a fixed-minimum-width tabular-nums box (5 digits, plus parentheses in the margin) so
 * the control keeps its box when the count arrives or changes without shifting layout.
 */
export function ReferencedByCountControl({
  buttonRef,
  controls,
  count,
  expanded,
  onToggle,
  variant,
}: ReferencedByCountControlProps): ReactNode {
  const zero = count === 0;
  const label = referencedByControlName(count);

  if (variant === "pill") {
    const tone = zero
      ? `cursor-default ${surfaceMutedStrongBg} ${textMutedOnSurfaceMuted}`
      : `${surfaceMutedStrongBg} ${textSecondaryHoverToPrimary} ${focusVisibleRing}`;
    return (
      <button
        aria-controls={zero ? undefined : controls}
        aria-expanded={zero ? undefined : expanded}
        aria-label={label}
        className={`inline-flex min-h-11 items-center justify-center rounded-full px-3 py-2 text-sm leading-5 font-medium outline-none focus-visible:ring-2 md:min-h-8 md:py-1 xl:px-2 ${tone}`}
        data-referenced-by-control="pill"
        disabled={zero}
        onClick={zero ? undefined : onToggle}
        ref={buttonRef}
        type="button"
      >
        <span
          aria-hidden={count === null ? true : undefined}
          className="inline-block min-w-[5ch] text-center tabular-nums"
          data-referenced-by-count-box=""
        >
          {count === null ? "\u00A0" : count}
        </span>
      </button>
    );
  }

  const tone = zero ? `cursor-default ${pageQuietText}` : `${ROW_LINK} ${pageInkText}`;
  return (
    <button
      aria-controls={zero ? undefined : controls}
      aria-expanded={zero ? undefined : expanded}
      aria-label={label}
      className={`inline-flex min-h-11 items-center text-left text-sm leading-5 font-medium md:min-h-0 ${tone}`}
      data-referenced-by-control="margin"
      disabled={zero}
      onClick={zero ? undefined : onToggle}
      ref={buttonRef}
      type="button"
    >
      <span className="whitespace-pre">{PROPERTY_LABELS.referenced_by} </span>
      <span
        aria-hidden={count === null ? true : undefined}
        className="inline-block min-w-[7ch] tabular-nums"
        data-referenced-by-count-box=""
      >
        {count === null ? "\u00A0" : `(${count})`}
      </span>
    </button>
  );
}
