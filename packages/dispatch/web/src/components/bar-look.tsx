import type { ToolbarGlyphValue } from "@legion/design/ui";

export interface BarLook {
  readonly filled?: boolean;
  readonly icon?: ToolbarGlyphValue;
  readonly joined?: boolean;
  readonly lead?: ToolbarGlyphValue;
}

export function textGlyph(text: string): ToolbarGlyphValue {
  return { text };
}

export const FUNNEL_PATH = "M1.5 2h13l-5 6.2V13l-3 1.5V8.2z";

export const PLUS_GLYPH = textGlyph("+");
