import type { ToolbarGlyphValue } from "@legion/design/ui";

export interface BarLook {
  readonly filled?: boolean;
  readonly icon?: ToolbarGlyphValue;
  readonly joined?: boolean;
  readonly lead?: ToolbarGlyphValue;
  readonly tinted?: boolean;
}

export function textGlyph(text: string): ToolbarGlyphValue {
  return { text };
}

export const PLUS_GLYPH = textGlyph("+");
