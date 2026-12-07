import { readFileSync } from "node:fs";

// The guard reads the installed palette so new Tailwind families need no edits here.
const tailwindThemePath = Bun.resolveSync("tailwindcss/theme.css", import.meta.dir);
const tailwindTheme = readFileSync(tailwindThemePath, "utf8");
const families = new Set<string>();
for (const [, family] of tailwindTheme.matchAll(/^\s*--color-([a-z][a-z0-9-]*)-\d+\s*:/gm)) {
  if (family !== undefined) families.add(family);
}
if (families.size === 0) {
  throw new Error(`No Tailwind colour families found in ${tailwindThemePath}`);
}
export const COLOR_FAMILIES = [...families];

/** A bracketed value can name a colour directly with a hex value, a CSS colour function,
 * Tailwind's `color:` hint or a colour keyword. A length, image, gradient or shadow that
 * contains a colour does not count. */
const ARBITRARY_COLOR =
  /\[(?:(?:#|color:|(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark|device-cmyk|contrast-color)\()[^\]\s]*|(?<keyword>[a-z][a-z-]*))\]/i;

const HINTED_PROPERTY = /\(color:--[^():\s]+\)/;
const UNHINTED_PROPERTY = /(?:\(--[^():\s]+\)|\[var\(--[^\]\s]*\])/;
const SHADOW_PREFIX = /(?:(?:inset|drop|text)-)?shadow/;

// Without a `color:` hint, a shadow custom property supplies the whole shadow. Match it first
// so that a property name that looks like a colour utility is not scanned on its own.
export const RAW_COLOR_PATTERN = new RegExp(
  `\\b(?:(?<shadowValue>${SHADOW_PREFIX.source}-${UNHINTED_PROPERTY.source})|` +
    `(?:text|bg|border(?:-[xysetrbl])?|(?:inset-)?ring(?:-offset)?|placeholder|divide|outline|caret|accent|decoration|from|via|to|fill|stroke|${SHADOW_PREFIX.source})-` +
    `(?:(?:(?:${COLOR_FAMILIES.join("|")})-\\d{2,3}|white|black|transparent)\\b|` +
    `${ARBITRARY_COLOR.source}|${HINTED_PROPERTY.source}|${UNHINTED_PROPERTY.source}))`,
  "i"
);

/** A matched shadow value is not a colour, and a bracketed word must be a CSS colour keyword. */
export function isColorUtilityMatch(match: RegExpExecArray): boolean {
  if (match.groups?.shadowValue !== undefined) return false;
  const keyword = match.groups?.keyword;
  return keyword === undefined || Bun.color(keyword, "hex") !== null;
}

/** Whether one utility names a raw Tailwind colour. */
export function isRawColorUtility(utility: string): boolean {
  const match = RAW_COLOR_PATTERN.exec(utility);
  return match !== null && isColorUtilityMatch(match);
}
