/** Whether declared values are on the sheet's scales, judged on the value that renders: a class's
 *  compiled value (its theme fallbacks taken out) or a stylesheet's own. */

/** The value's parts at its top level, split at whitespace outside parentheses. */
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

/** A value every property may take, which names no length of its own. */
const GLOBAL = /^(inherit|initial|unset|revert|revert-layer)$/;

/** The spacing steps, in Tailwind units of 4 px: 4, 8, 12, 16, 24 and 32 px. */
const SPACING_STEPS = new Set([0, 1, 2, 3, 4, 6, 8]);
const SPACING_PIXELS = new Set([0, 4, 8, 12, 16, 24, 32]);

/** `calc(X * var(--tw-space-x-reverse))` and its complement, which `space-x-*` and `space-y-*`
 *  write around their step, as the step. */
function withoutSpaceReverse(part: string): string {
  return part
    .replace(/^calc\((.+) \* calc\(1 - var\(--tw-space-[xy]-reverse\)\)\)$/, "$1")
    .replace(/^calc\((.+) \* var\(--tw-space-[xy]-reverse\)\)$/, "$1");
}

function spacingPartOnScale(raw: string, inset: boolean, margin: boolean): boolean {
  const part = withoutSpaceReverse(raw.replace(/\s+/g, " "));
  // Tailwind writes the first step as the token itself, `var(--spacing)`.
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
  // An inset may take a share of its container: a percentage or a fraction of one, as `top-full`
  // and `left-1/2` write it, and their negatives.
  return inset && /%/.test(part) && /^[\d\s./*()%calc+-]+$/.test(part);
}

const INSET_PROPERTY = /^(inset(-.+)?|top|right|bottom|left)$/;
const SPACING_PROPERTY =
  /^(margin|padding|scroll-margin|scroll-padding)(-.+)?$|^(row-|column-)?gap$|^inset(-.+)?$|^(top|right|bottom|left)$/;

/** Whether `property` is one the spacing scale governs. */
export const isSpacingProperty = (property: string) => SPACING_PROPERTY.test(property);

/** Whether each part of a spacing declaration's value is a step of the scale: 0, 1 px, 4, 8, 12,
 *  16, 24 or 32 px (as a step, a `--spacing()` or pixels), the indent, `auto` for a margin or an
 *  inset, a share of the container for an inset, or a safe-area `env()` with no other fallback. */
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

/** The type properties, without the `--tw-*` ones Tailwind writes beside them. */
export const isTypeProperty = (property: string) =>
  /^(font|font-size|font-weight|line-height|letter-spacing|text-transform)$/.test(property);

/** Whether a type declaration's value is on the sheet's type scale: meta 12/16, body 14/20, prose
 *  14/22 and title 20/28, at weight 400, 500 or 600, no letter spacing and no uppercase. */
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
      // The `font` shorthand sets a size and a line height: only a keyword or a token's text
      // passes.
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

/** Whether each corner of a radius declaration is on the sheet's scale: none, 2, 6 or 8 px. */
export const radiusOnScale = (value: string) =>
  GLOBAL.test(value.trim()) ||
  value
    .split("/")
    .flatMap((side) => valueParts(side))
    .every((part) => CORNERS.has(part));

const SIZE_PROPERTY =
  /^(min-|max-)?(width|height|inline-size|block-size)$|^(min-|max-)?(inline|block)-size$/;
const MIN_WIDTH = /^min-(width|inline-size)$/;

/** Whether `property` sets a box's width or height. */
export const isSizeProperty = (property: string) => SIZE_PROPERTY.test(property);

/** The sheet's fixed lengths for a box, in px: 0, the 1 px border, the spacing steps (4, 8, 12,
 *  16, 24, 32), the 16 px mark, the 20 px avatar and slot, the 28 px indent and control, the 36 px
 *  coarse control, the 40 px status place and the 44 px target. A minimum width may also be the
 *  status place's 180 px. */
const SHEET_LENGTHS = new Set([0, 1, 4, 8, 12, 16, 20, 24, 28, 32, 36, 40, 44]);
const SHEET_MIN_WIDTHS = new Set([180]);

/** CSS pixels in one of each absolute unit. */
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
/** A share of the page's room, or a length that follows the text: a percentage, a viewport or
 *  container unit, a fraction or an em. */
const ROOM =
  /%|\d(vw|vh|dvh|svh|lvh|dvw|svw|lvw|vi|vb|vmin|vmax|cqw|cqh|cqi|cqb|fr|em|ex|ch|lh)\b/i;
/** A safe-area inset, a measurement of the device, with no fallback but 0. */
const SAFE_AREA = /^env\(safe-area-inset-(top|right|bottom|left)(, ?0(px)?)?\)$/;

/** The fallback of a `var()` that is the whole value: null for one with no fallback, and
 *  undefined where the value is no lone `var()`. */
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

/** The px a fixed length renders, or undefined where the value takes its length from the page's
 *  room or from the text, is a safe-area inset, or is a keyword. A lone custom property, with no
 *  fallback, is judged where it is defined (`hiddenLength`), and one with a fallback by its
 *  fallback. A fixed length that no single form below reads (a `calc()` that holds an absolute
 *  length, beside a custom property or not) is NaN: fixed, and on no scale. */
export function fixedPixels(value: string): number | undefined {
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

/** Whether a width or height is a fixed length off the sheet, however it is written: a step
 *  (`w-80`), an arbitrary value (`w-[137px]`, `w-[calc(var(--spacing)*80)]`) or a stylesheet's
 *  own length. A share of the page's room, a container size, an em and a keyword are none. */
export function sizeOffSheet(property: string, value: string): boolean {
  const pixels = fixedPixels(value);
  if (pixels === undefined) return false;
  const length = Math.abs(pixels);
  return !(SHEET_LENGTHS.has(length) || (MIN_WIDTH.test(property) && SHEET_MIN_WIDTHS.has(length)));
}

/** A custom property one of Tailwind's scales or the sheet's layers reads. */
export const isScaleToken = (property: string) =>
  /^--(spacing|radius|text|leading|font-weight|font|tracking|layer|color)(-|$)/.test(property);

/** Whether a custom property holds a fixed length, which a size or a space can read through
 *  `var()` and so hide from the rules: a px or rem length but 0 and 1 px. The scale tokens, which
 *  the token rule holds, are none; so is a `--tw-*` property where Tailwind writes it from a
 *  utility (`fromUtility`), but not one an author writes. */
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
