import type { ReactNode } from "react";

import {
  bgTransparent,
  primaryButtonDisabled,
  surfaceMutedHoverBg,
  tableFilterActive,
  textSecondaryOnSurfaceMuted,
} from "../theme/classes";
import {
  focusVisibleRing,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonDisabledText,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../theme/shell-classes";
import { type ControlSize, controlPadding, toolbarHeight } from "./control-names";

export interface BarLook {
  readonly filled?: boolean;
  readonly icon?: ReactNode;
  readonly joined?: boolean;
}

export type BarTone = "filled" | "pressed" | "quiet" | "tint";

const BUTTON = `inline-flex shrink-0 items-center justify-center gap-2 text-sm whitespace-nowrap outline-none focus-visible:ring-2 ${focusVisibleRing} refused:cursor-not-allowed`;

const TONES: Record<BarTone, string> = {
  filled: `font-semibold ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`,
  pressed: `font-medium ${surfaceMutedBg} ${textSecondaryOnSurfaceMuted}`,
  quiet: `font-medium ${bgTransparent} ${textSecondaryOnCanvas} ${surfaceMutedHoverBg} ${secondaryButtonDisabledText}`,
  tint: `font-medium ${tableFilterActive}`,
};

const ICON_ONLY: Record<ControlSize, string> = {
  comfortable: "min-h-11 min-w-11 p-2",
  compact: "min-h-11 min-w-11 p-1 md:min-h-8 md:min-w-8",
  toolbar: `min-h-11 min-w-11 p-1 ${toolbarHeight} xl:min-w-8.5`,
};

export function barButton(
  size: ControlSize,
  tone: BarTone,
  iconOnly = false,
  corners = "rounded-lg"
): string {
  return `${BUTTON} ${corners} ${TONES[tone]} ${iconOnly ? ICON_ONLY[size] : controlPadding[size]}`;
}

const BADGE = `absolute -top-1.5 -right-2 min-w-4 rounded-full px-1 text-center text-[10px] leading-4 font-semibold tabular-nums ${primaryButtonBg}`;

export function badged(icon: ReactNode, count: number | undefined): ReactNode {
  return (
    <span className="relative inline-flex">
      {icon}
      {count === undefined || count <= 0 ? null : (
        <span aria-hidden="true" className={BADGE}>
          {count}
        </span>
      )}
    </span>
  );
}

function Glyph({ children }: { children: ReactNode }): ReactNode {
  return (
    <svg aria-hidden="true" className="size-4 shrink-0" fill="currentColor" viewBox="0 0 16 16">
      {children}
    </svg>
  );
}

export function textGlyph(char: string): ReactNode {
  return (
    <span aria-hidden="true" className="text-sm leading-none">
      {char}
    </span>
  );
}

export const FUNNEL_PATH = "M1.5 2h13l-5 6.2V13l-3 1.5V8.2z";

export const PLUS_GLYPH = textGlyph("+");

export const FUNNEL_GLYPH = (
  <Glyph>
    <path d={FUNNEL_PATH} />
  </Glyph>
);

export const SLIDERS_GLYPH = (
  <Glyph>
    <path d="M1.5 3.25h13v1.5h-13zm0 4h13v1.5h-13zm0 4h13v1.5h-13z" />
    <circle cx="5" cy="4" r="2" />
    <circle cx="11" cy="8" r="2" />
    <circle cx="7" cy="12" r="2" />
  </Glyph>
);

export const DOTS_GLYPH = (
  <Glyph>
    <circle cx="3" cy="8" r="1.5" />
    <circle cx="8" cy="8" r="1.5" />
    <circle cx="13" cy="8" r="1.5" />
  </Glyph>
);

export const INFO_GLYPH = (
  <Glyph>
    <path
      d="M8 1a7 7 0 1 0 0 14A7 7 0 0 0 8 1zm0 1.5a5.5 5.5 0 1 1 0 11 5.5 5.5 0 0 1 0-11z"
      fillRule="evenodd"
    />
    <rect height="4.5" rx="0.75" width="1.5" x="7.25" y="7" />
    <circle cx="8" cy="5" r="0.9" />
  </Glyph>
);
