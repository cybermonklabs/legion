import type { ReactNode, Ref } from "react";

import { surfaceMutedStrongBg, textSecondaryHoverToPrimary } from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageQuietText,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";

interface ReferencedByCountControlCommon {
  /** Ref forwarded to the button element (used by Details' focus hand-off). */
  buttonRef?: Ref<HTMLButtonElement>;
  /** `aria-controls` id of the open Referenced by panel. */
  controls: string;
  /** The issue's `referenced_by_count`, or `null` while the background fill has not counted it. */
  count: number | null;
  /** Whether the Referenced by panel is currently open (`aria-expanded`). */
  expanded: boolean;
  /** The control's words, "Referenced by": its accessible name alone while the count is null, and
   *  with the count after it otherwise (`Referenced by (N)`). Each page passes its own words, so
   *  today's page reads none of the new page's word list (web/scripts/today-chunks.ts). */
  label: string;
  /** Opens or closes the Referenced by panel. Ignored when `count === 0`. */
  onToggle: () => void;
}

/** `pill` for today's issue header (where `HeaderDetails` draws the "Referenced by" label beside
 *  the value); `margin` for the new issue page's Details panel (which draws the label and the
 *  parenthesized count together), with the classes of the page's own links (its `ROW_LINK`),
 *  which the margin passes so today's page reads none of the new page's modules. */
export type ReferencedByCountControlProps = ReferencedByCountControlCommon &
  ({ readonly variant: "pill" } | { readonly variant: "margin"; readonly rowLink: string });

/**
 * Shared Referenced-by count control used by both today's issue header and the new issue page's
 * margin. Draws the same `<button>` element and padding for 0, null and any positive count, and
 * reserves a fixed-minimum-width tabular-nums box (5 digits, plus parentheses in the margin) so
 * the control keeps its box when the count arrives or changes without shifting layout.
 */
export function ReferencedByCountControl(props: ReferencedByCountControlProps): ReactNode {
  if (props.count !== -1) return null;
  const { buttonRef, controls, count, expanded, label, onToggle } = props;
  const zero = count === 0;
  const name = count === null ? label : `${label} (${count})`;

  if (props.variant === "pill") {
    const tone = zero
      ? `cursor-default ${surfaceMutedStrongBg} ${textMutedOnSurfaceMuted}`
      : `${surfaceMutedStrongBg} ${textSecondaryHoverToPrimary} ${focusVisibleRing}`;
    return (
      <button
        aria-controls={zero ? undefined : controls}
        aria-expanded={zero ? undefined : expanded}
        aria-label={name}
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

  const tone = zero ? `cursor-default ${pageQuietText}` : `${props.rowLink} ${pageInkText}`;
  return (
    <button
      aria-controls={zero ? undefined : controls}
      aria-expanded={zero ? undefined : expanded}
      aria-label={name}
      className={`inline-flex min-h-11 items-center text-left text-sm leading-5 font-medium md:min-h-0 ${tone}`}
      data-referenced-by-control="margin"
      disabled={zero}
      onClick={zero ? undefined : onToggle}
      ref={buttonRef}
      type="button"
    >
      <span className="whitespace-pre">{label} </span>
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
