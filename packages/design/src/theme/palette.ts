import type { Oklch } from "./contrast";

/** A named sheet colour. Each OKLCH triple round-trips to its pinned sRGB bytes. */
export interface Swatch {
  readonly name: string;
  readonly oklch: Oklch;
}

function swatch(name: string, l: number, c: number, h: number): Swatch {
  return { name, oklch: { l, c, h } };
}

export const WHITE = swatch("white", 1, 0, 0);
export const SHEET_BG_DARK = swatch("sheet-bg-dark", 0.1298, 0.0425, 265.132);
export const SHEET_SURFACE_LIGHT = swatch("sheet-surface-light", 0.9848, 0.0013, 106.423);
export const SHEET_SURFACE_DARK = swatch("sheet-surface-dark", 0.2084, 0.0417, 266.359);
export const SHEET_SURFACE_HOVER_LIGHT = swatch(
  "sheet-surface-hover-light",
  0.9468,
  0.0046,
  78.298
);
export const SHEET_SURFACE_HOVER_DARK = swatch("sheet-surface-hover-dark", 0.2799, 0.0408, 260.329);
export const SHEET_BORDER_LIGHT = swatch("sheet-border-light", 0.9378, 0.0046, 78.297);
export const SHEET_BORDER_DARK = swatch("sheet-border-dark", 0.2799, 0.0408, 260.329);
export const SHEET_BORDER_STRONG_LIGHT = swatch(
  "sheet-border-strong-light",
  0.5534,
  0.0116,
  58.071
);
export const SHEET_BORDER_STRONG_DARK = swatch("sheet-border-strong-dark", 0.5542, 0.046, 257.526);
export const SHEET_TEXT_LIGHT = swatch("sheet-text-light", 0.2161, 0.0061, 56.043);
export const SHEET_TEXT_DARK = swatch("sheet-text-dark", 0.9683, 0.0069, 247.896);
export const SHEET_TEXT_MUTED_LIGHT = swatch("sheet-text-muted-light", 0.4444, 0.0096, 73.639);
export const SHEET_TEXT_MUTED_DARK = swatch("sheet-text-muted-dark", 0.7038, 0.0402, 256.993);
export const SHEET_ACCENT_LIGHT = swatch("sheet-accent-light", 0.4882, 0.2172, 264.376);
export const SHEET_ACCENT_DARK = swatch("sheet-accent-dark", 0.704, 0.1583, 253.627);
export const SHEET_PRIMARY = swatch("sheet-primary", 0.5465, 0.2455, 262.866);
export const SHEET_ATTENTION_LIGHT = swatch("sheet-attention-light", 0.5534, 0.1739, 38.402);
export const SHEET_ATTENTION_DARK = swatch("sheet-attention-dark", 0.8337, 0.1256, 67.192);
export const SHEET_ATTENTION_TINT_LIGHT = swatch(
  "sheet-attention-tint-light",
  0.9796,
  0.0158,
  73.684
);
export const SHEET_ATTENTION_TINT_DARK = swatch(
  "sheet-attention-tint-dark",
  0.2662,
  0.0789,
  35.913
);
export const SHEET_DANGER_LIGHT = swatch("sheet-danger-light", 0.5054, 0.1905, 27.518);
export const SHEET_DANGER_DARK = swatch("sheet-danger-dark", 0.7022, 0.1892, 22.228);
export const SHEET_SUCCESS_LIGHT = swatch("sheet-success-light", 0.4479, 0.1083, 151.328);
export const SHEET_SUCCESS_DARK = swatch("sheet-success-dark", 0.7914, 0.2091, 151.662);
export const SHEET_PROGRESS_LIGHT = swatch("sheet-progress-light", 0.5255, 0.1076, 92.923);
export const SHEET_PROGRESS_DARK = swatch("sheet-progress-dark", 0.829, 0.1712, 81.038);
export const SHEET_MERGED_LIGHT = swatch("sheet-merged-light", 0.5413, 0.2466, 293.009);
export const SHEET_MERGED_DARK = swatch("sheet-merged-dark", 0.6989, 0.176, 294.115);
