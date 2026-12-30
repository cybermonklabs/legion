import type { ToolbarGlyphValue } from "@legion/design/ui";
import type { ReactNode } from "react";

import { primaryButtonBg } from "../theme/shell-classes";

export interface BarLook {
  readonly filled?: boolean;
  readonly icon?: ToolbarGlyphValue;
  readonly joined?: boolean;
  readonly lead?: ToolbarGlyphValue;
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

export function textGlyph(text: string): ToolbarGlyphValue {
  return { text };
}

export const FUNNEL_PATH = "M1.5 2h13l-5 6.2V13l-3 1.5V8.2z";

export const PLUS_GLYPH = textGlyph("+");
