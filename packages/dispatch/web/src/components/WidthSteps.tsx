import type { CSSProperties, ReactNode } from "react";

import {
  focusVisibleRing,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  surfaceBg,
} from "../theme/shell-classes";
import { focusedPress } from "./held-press";

/** One step button of a `WidthSteps` pair. */
export interface WidthStep {
  readonly held: boolean;
  readonly label: string;
  readonly onPress: () => void;
}

export interface WidthStepsProps {
  /** Layout, positioning and breakpoint visibility on the pair's box; defaults to `flex`. */
  readonly className?: string;
  /** Lays the two buttons out in a row above a divider or stacks them along a vertical handle. */
  readonly direction?: "column" | "row";
  readonly narrower: WidthStep;
  readonly style?: CSSProperties;
  readonly wider: WidthStep;
}

/** The picture each step button draws, on a 16 px grid (matching `ColumnsMenu`'s width steps). */
const GLYPHS = {
  narrower: "M8 3v10M1 8h4M3 6l2 2-2 2M15 8h-4M13 6l-2 2 2 2",
  wider: "M8 3v10M5 8H1M3 6 1 8l2 2M11 8h4M13 6l2 2-2 2",
} as const;

const stepButtonClass = `inline-flex min-h-[24px] min-w-[24px] shrink-0 items-center justify-center rounded border refused:cursor-default refused:opacity-40 focus-visible:outline-none focus-visible:ring-2 ${surfaceBg} ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText} ${focusVisibleRing}`;

/**
 * The shared Narrower and Wider pair beside a pane divider or resize handle (WCAG 2.2, 2.5.7):
 * two buttons, each at least 24 by 24 CSS px at every font size, taking their names, held states
 * and press handlers from their host, and keeping the focus on the pressed button through
 * `focusedPress`.
 *
 * Its one group, in this order: Steps (Narrower, Wider).
 */
export function WidthSteps({
  className = "flex",
  direction = "row",
  narrower,
  style,
  wider,
}: WidthStepsProps): ReactNode {
  return (
    <div
      className={`${direction === "column" ? "flex-col" : "flex-row"} items-center gap-1 ${className}`}
      style={style}
    >
      <button
        aria-label={narrower.label}
        className={stepButtonClass}
        type="button"
        {...focusedPress(narrower.held, narrower.onPress)}
      >
        <svg aria-hidden="true" className="h-4 w-4" fill="none" viewBox="0 0 16 16">
          <path
            d={GLYPHS.narrower}
            stroke="currentColor"
            strokeLinecap="round"
            strokeLinejoin="round"
            strokeWidth="1.5"
          />
        </svg>
      </button>
      <button
        aria-label={wider.label}
        className={stepButtonClass}
        type="button"
        {...focusedPress(wider.held, wider.onPress)}
      >
        <svg aria-hidden="true" className="h-4 w-4" fill="none" viewBox="0 0 16 16">
          <path
            d={GLYPHS.wider}
            stroke="currentColor"
            strokeLinecap="round"
            strokeLinejoin="round"
            strokeWidth="1.5"
          />
        </svg>
      </button>
    </div>
  );
}
