function valueParts(value: string): string[] {
  const parts: string[] = [];
  let depth = 0;
  let part = "";
  for (const character of value.trim()) {
    if (character === "(") depth += 1;
    if (character === ")") depth -= 1;
    if (/\s/.test(character) && depth === 0) {
      if (part !== "") parts.push(part);
      part = "";
    } else part += character;
  }
  if (part !== "") parts.push(part);
  return parts;
}

const GLOBAL = /^(inherit|initial|unset|revert|revert-layer)$/;

const SPACING_STEPS = new Set([0, 1, 2, 3, 4, 6, 8]);
const SPACING_PIXELS = new Set([0, 4, 8, 12, 16, 24, 32]);

function withoutSpaceReverse(part: string): string {
  return part
    .replace(/^calc\((.+) \* calc\(1 - var\(--tw-space-[xy]-reverse\)\)\)$/, "$1")
    .replace(/^calc\((.+) \* var\(--tw-space-[xy]-reverse\)\)$/, "$1");
}

function spacingPartOnScale(raw: string, inset: boolean, margin: boolean): boolean {
  const part = withoutSpaceReverse(raw.replace(/\s+/g, " "));
  if (part === "var(--spacing)") return true;
  if (GLOBAL.test(part) || /^-?(0|1px|0px)$/.test(part) || part === "calc(1px * -1)") return true;
  if (part === "auto") return inset || margin;
  if (/^(calc\()?var\(--spacing-indent\)( \* -1\))?$/.test(part)) return true;
  const step = /^calc\(var\(--spacing\) \* (-?\d+(?:\.\d+)?)\)$/.exec(part)?.[1];
  if (step !== undefined) return SPACING_STEPS.has(Math.abs(Number(step)));
  const fn = /^-?--spacing\((\d+(?:\.\d+)?)\)$/.exec(part)?.[1];
  if (fn !== undefined) return SPACING_STEPS.has(Number(fn));
  const pixels = /^-?(\d+(?:\.\d+)?)px$/.exec(part)?.[1];
  if (pixels !== undefined) return SPACING_PIXELS.has(Number(pixels));
  if (/^env\(safe-area-inset-(top|right|bottom|left)(, ?0(px)?)?\)$/.test(part)) return true;
  return inset && /%/.test(part) && /^[\d\s./*()%calc+-]+$/.test(part);
}

const INSET_PROPERTY = /^(inset(-.+)?|top|right|bottom|left)$/;
const SPACING_PROPERTY =
  /^(margin|padding|scroll-margin|scroll-padding)(-.+)?$|^(row-|column-)?gap$|^inset(-.+)?$|^(top|right|bottom|left)$/;

export const isSpacingProperty = (property: string) => SPACING_PROPERTY.test(property);

export function spacingOnScale(property: string, value: string): boolean {
  const inset = INSET_PROPERTY.test(property);
  const margin = /^margin/.test(property);
  return valueParts(value).every((part) => spacingPartOnScale(part, inset, margin));
}

const FONT_SIZES = new Set([
  "var(--text-xs)",
  "var(--text-sm)",
  "var(--text-xl)",
  "12px",
  "14px",
  "20px",
  "0.75rem",
  "0.875rem",
  "1.25rem",
]);
const LINE_HEIGHTS = new Set([
  "var(--text-xs--line-height)",
  "var(--text-sm--line-height)",
  "var(--text-xl--line-height)",
  "var(--leading-prose)",
  "var(--tw-leading)",
  "16px",
  "20px",
  "22px",
  "28px",
]);
const FONT_WEIGHTS = new Set([
  "var(--font-weight-normal)",
  "var(--font-weight-medium)",
  "var(--font-weight-semibold)",
  "var(--tw-font-weight)",
  "normal",
  "400",
  "500",
  "600",
]);

export const isTypeProperty = (property: string) =>
  /^(font|font-size|font-weight|line-height|letter-spacing|text-transform)$/.test(property);

export function typeOnScale(property: string, value: string): boolean {
  const text = value.trim().replace(/\s+/g, " ");
  if (GLOBAL.test(text)) return true;
  switch (property) {
    case "font-size":
      return FONT_SIZES.has(text);
    case "line-height":
      return LINE_HEIGHTS.has(text);
    case "font-weight":
      return FONT_WEIGHTS.has(text);
    case "letter-spacing":
      return /^(normal|0|0px|0em)$/.test(text);
    case "text-transform":
      return text !== "uppercase";
    default:
      return /^var\(--[\w-]+\)$/.test(text);
  }
}

const CORNERS = new Set([
  "0",
  "0px",
  "var(--radius-xs)",
  "var(--radius-md)",
  "var(--radius-lg)",
  "2px",
  "6px",
  "8px",
]);

export const radiusOnScale = (value: string) =>
  GLOBAL.test(value.trim()) ||
  value
    .split("/")
    .flatMap((side) => valueParts(side))
    .every((part) => CORNERS.has(part));

const SIZE_PROPERTY =
  /^(min-|max-)?(width|height|inline-size|block-size)$|^(min-|max-)?(inline|block)-size$/;
const MIN_WIDTH = /^min-(width|inline-size)$/;

export const isSizeProperty = (property: string) => SIZE_PROPERTY.test(property);

const SHEET_LENGTHS = new Set([0, 1, 4, 8, 12, 16, 20, 24, 28, 32, 36, 40, 44]);
const SHEET_MIN_WIDTHS = new Set([180]);

const PIXELS_PER: Readonly<Record<string, number>> = {
  px: 1,
  rem: 16,
  pt: 96 / 72,
  pc: 16,
  in: 96,
  cm: 96 / 2.54,
  mm: 96 / 25.4,
  q: 96 / 101.6,
};
const ABSOLUTE_LENGTH = /(?<![\w-])-?\d*\.?\d+(px|rem|pt|pc|cm|mm|in|q)\b/i;
const ROOM =
  /%|\d(vw|vh|dvh|svh|lvh|dvw|svw|lvw|vi|vb|vmin|vmax|cqw|cqh|cqi|cqb|fr|em|ex|ch|lh)\b/i;
const SAFE_AREA = /^env\(safe-area-inset-(top|right|bottom|left)(, ?0(px)?)?\)$/;

function varFallback(text: string): string | null | undefined {
  const open = /^var\( ?--[\w-]+ ?(,|\))/.exec(text);
  if (open === null) return undefined;
  let depth = 0;
  for (let at = 3; at < text.length; at += 1) {
    if (text[at] === "(") depth += 1;
    if (text[at] === ")" && --depth === 0 && at !== text.length - 1) return undefined;
  }
  return open[1] === ")" ? null : text.slice(open[0].length, -1).trim();
}

function fixedPixels(value: string): number | undefined {
  const text = value.trim().replace(/\s+/g, " ");
  if (ROOM.test(text) || SAFE_AREA.test(text)) return undefined;
  if (/^-?0(px)?$/.test(text)) return 0;
  if (text === "var(--spacing)") return 4;
  if (text === "var(--spacing-indent)") return 28;
  const fallback = varFallback(text);
  if (fallback === null) return undefined;
  if (fallback !== undefined) return fixedPixels(fallback);
  const step =
    /^calc\(var\(--spacing\) ?\* ?(-?\d*\.?\d+)\)$/.exec(text)?.[1] ??
    /^calc\((-?\d*\.?\d+) ?\* ?var\(--spacing\)\)$/.exec(text)?.[1] ??
    /^--spacing\((-?\d*\.?\d+)\)$/.exec(text)?.[1];
  if (step !== undefined) return 4 * Number(step);
  const length = /^(-?\d*\.?\d+)(px|rem|pt|pc|cm|mm|in|q)$/i.exec(text);
  if (length !== null) {
    return Number(length[1]) * (PIXELS_PER[(length[2] as string).toLowerCase()] ?? Number.NaN);
  }
  return ABSOLUTE_LENGTH.test(text) || /var\(--spacing/.test(text) ? Number.NaN : undefined;
}

export function sizeOffSheet(property: string, value: string): boolean {
  const pixels = fixedPixels(value);
  if (pixels === undefined) return false;
  const length = Math.abs(pixels);
  return !(SHEET_LENGTHS.has(length) || (MIN_WIDTH.test(property) && SHEET_MIN_WIDTHS.has(length)));
}

export const isScaleToken = (property: string) =>
  /^--(spacing|radius|text|leading|font-weight|font|tracking|layer|color)(-|$)/.test(property);

export function hiddenLength(property: string, value: string, fromUtility: boolean): boolean {
  if (
    !property.startsWith("--") ||
    (fromUtility && property.startsWith("--tw-")) ||
    isScaleToken(property)
  ) {
    return false;
  }
  const pixels = fixedPixels(value);
  return pixels !== undefined && ![0, 1].includes(Math.abs(pixels));
}
