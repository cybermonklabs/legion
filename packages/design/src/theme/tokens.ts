import type { ColorPair } from "./classes";
import type { Swatch } from "./palette";
import * as P from "./palette";

export const SHEET_COLOR_ROLES = [
  "bg",
  "surface",
  "surface-hover",
  "border",
  "border-strong",
  "text",
  "text-muted",
  "accent",
  "primary",
  "on-primary",
  "attention",
  "attention-tint",
  "danger",
  "success",
  "progress",
  "merged",
] as const;

function color(
  light: string,
  dark: string,
  job: string,
  lightSwatch: Swatch,
  darkSwatch = lightSwatch
): {
  readonly light: string;
  readonly dark: string;
  readonly job: string;
  readonly pair: ColorPair;
} {
  return { light, dark, job, pair: { light: lightSwatch, dark: darkSwatch } };
}

/** The sheet's sRGB values and the named OKLCH swatches that render exactly those bytes. */
export const SHEET_COLORS = {
  bg: color("#ffffff", "#020618", "The page", P.WHITE, P.SHEET_BG_DARK),
  surface: color(
    "#fafaf9",
    "#0f172b",
    "A card, a pane, the sidebar",
    P.SHEET_SURFACE_LIGHT,
    P.SHEET_SURFACE_DARK
  ),
  "surface-hover": color(
    "#efedea",
    "#1d293d",
    "A hovered or pressed surface",
    P.SHEET_SURFACE_HOVER_LIGHT,
    P.SHEET_SURFACE_HOVER_DARK
  ),
  border: color(
    "#eceae7",
    "#1d293d",
    "A rule or a card's edge, only where it separates",
    P.SHEET_BORDER_LIGHT,
    P.SHEET_BORDER_DARK
  ),
  "border-strong": color(
    "#78716c",
    "#62748e",
    "A control's boundary, visible in both schemes",
    P.SHEET_BORDER_STRONG_LIGHT,
    P.SHEET_BORDER_STRONG_DARK
  ),
  text: color("#1c1917", "#f1f5f9", "The main text", P.SHEET_TEXT_LIGHT, P.SHEET_TEXT_DARK),
  "text-muted": color(
    "#57534e",
    "#90a1b9",
    "Secondary text",
    P.SHEET_TEXT_MUTED_LIGHT,
    P.SHEET_TEXT_MUTED_DARK
  ),
  accent: color(
    "#1d4ed8",
    "#51a2ff",
    "Interactive emphasis: links, focus, selected item and unread mark",
    P.SHEET_ACCENT_LIGHT,
    P.SHEET_ACCENT_DARK
  ),
  primary: color(
    "#155dfc",
    "#155dfc",
    "Interactive emphasis on the primary action",
    P.SHEET_PRIMARY
  ),
  "on-primary": color("#ffffff", "#ffffff", "Text on the primary action", P.WHITE),
  attention: color(
    "#c2410c",
    "#ffb86a",
    "Only what waits on the reader",
    P.SHEET_ATTENTION_LIGHT,
    P.SHEET_ATTENTION_DARK
  ),
  "attention-tint": color(
    "#fff7ed",
    "#441306",
    "The one fill behind what waits on the reader",
    P.SHEET_ATTENTION_TINT_LIGHT,
    P.SHEET_ATTENTION_TINT_DARK
  ),
  danger: color(
    "#b91c1c",
    "#ff6467",
    "Only what is wrong now: failed, blocked, P0, Blocking",
    P.SHEET_DANGER_LIGHT,
    P.SHEET_DANGER_DARK
  ),
  success: color(
    "#166534",
    "#05df72",
    "Done, approved, passed",
    P.SHEET_SUCCESS_LIGHT,
    P.SHEET_SUCCESS_DARK
  ),
  progress: color(
    "#806800",
    "#ffb900",
    "Work in progress, review and running",
    P.SHEET_PROGRESS_LIGHT,
    P.SHEET_PROGRESS_DARK
  ),
  merged: color(
    "#7c3aed",
    "#a684ff",
    "A merged pull request",
    P.SHEET_MERGED_LIGHT,
    P.SHEET_MERGED_DARK
  ),
} as const satisfies Readonly<
  Record<
    (typeof SHEET_COLOR_ROLES)[number],
    {
      readonly light: string;
      readonly dark: string;
      readonly job: string;
      readonly pair: ColorPair;
    }
  >
>;

export const TEXT_STYLES = {
  "type-title": { fontSize: 20, lineHeight: 28, weights: [600] },
  "type-body": { fontSize: 14, lineHeight: 20, weights: [400, 500] },
  "type-prose": { fontSize: 14, lineHeight: 22, weights: [400] },
  "type-meta": { fontSize: 12, lineHeight: 16, weights: [400, 600] },
} as const;

export const SPACE_SCALE = { 1: 4, 2: 8, 3: 12, 4: 16, 6: 24, 8: 32 } as const;
export const CORNER_RADII = { control: 6, card: 8, full: 9999 } as const;
export const SIZES = {
  controlFine: 28,
  controlCoarse: 36,
  touchTarget: 44,
  mark: 16,
  markStroke: 1.5,
  avatar: 20,
  slot: 20,
  indent: 28,
  statusPlaceHeight: 40,
  statusPlaceMinWidth: 180,
  contentEdge: 16,
  contentEdgeNarrow: 12,
  contentNarrow: 512,
  rowNarrow: 900,
  checkboxMark: 16,
  checkboxRadius: 2,
  checkboxTouchRow: 44,
} as const;
export const LAYERS = { popup: 400, modal: 500, popupInModal: 600, notice: 700 } as const;
export const FOCUS_RING = { width: 2, color: "accent", offset: 2, insetOffset: -4 } as const;
export const POPUP_SHAPE = {
  surface: "surface",
  border: "border",
  borderWidth: 1,
  radius: 8,
  shadow: {
    light: "0 8px 24px color-mix(in srgb, var(--color-backdrop) 12%, transparent)",
    dark: "0 8px 24px color-mix(in srgb, var(--color-backdrop) 40%, transparent)",
  },
} as const;

/** A colour-role foreground/background pair checked in both light and dark schemes. */
export interface SheetContrastPair {
  readonly foreground: (typeof SHEET_COLOR_ROLES)[number];
  readonly background: (typeof SHEET_COLOR_ROLES)[number];
  readonly minRatio: 4.5 | 3;
}

/** Twenty-five role pairs, checked in each scheme: fifty sheet contrast measurements. */
export const SHEET_CONTRAST_PAIRS: readonly SheetContrastPair[] = [
  ...(["text", "text-muted", "accent", "danger", "success", "progress", "merged"] as const).flatMap(
    (foreground) =>
      (["bg", "surface", "surface-hover"] as const).map((background) => ({
        foreground,
        background,
        minRatio: 4.5 as const,
      }))
  ),
  { foreground: "attention", background: "attention-tint", minRatio: 4.5 },
  { foreground: "on-primary", background: "primary", minRatio: 4.5 },
  { foreground: "border-strong", background: "bg", minRatio: 3 },
  { foreground: "border-strong", background: "surface", minRatio: 3 },
];
