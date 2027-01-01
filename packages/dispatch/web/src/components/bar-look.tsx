import type { IconName, ToolbarGlyphValue } from "@legion/design/ui";

export interface BarLook {
  readonly filled?: boolean;
  readonly icon?: ToolbarGlyphValue;
  readonly joined?: boolean;
  readonly lead?: ToolbarGlyphValue;
  readonly tinted?: boolean;
  readonly trailing?: IconName;
}

export function textGlyph(text: string): ToolbarGlyphValue {
  return { text };
}

export const PLUS_GLYPH = textGlyph("+");
