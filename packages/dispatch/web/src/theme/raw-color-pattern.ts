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

/** A bracketed colour may be a hex value, a CSS colour function, a custom property, or a
 * keyword. Only values that start with one of those spellings count, not a length, image,
 * gradient or shadow that contains a colour. Tailwind's `color:` hint marks the value directly. */
const ARBITRARY_COLOR =
  /\[(?:(?:#|color:|var\(--|(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark|device-cmyk|contrast-color)\()[^\]\s]*|(?<keyword>[a-z][a-z-]*))\]/i;

/** The parenthesised shorthand also counts, unless a type hint marks a non-colour value. */
const CUSTOM_PROPERTY_COLOR = /\((?:color:)?--[^():\s]+\)/i;

export const RAW_COLOR_PATTERN = new RegExp(
  `\\b(?:text|bg|border(?:-[xysetrbl])?|(?:inset-)?ring(?:-offset)?|placeholder|divide|outline|caret|accent|decoration|from|via|to|fill|stroke|(?:(?:inset|drop|text)-)?shadow)-(?:` +
    `(?:(?:${COLOR_FAMILIES.join("|")})-\\d{2,3}|white|black|transparent)\\b|${ARBITRARY_COLOR.source}|${CUSTOM_PROPERTY_COLOR.source})`,
  "i"
);

/** A bare bracketed word counts only if CSS recognizes it as a colour keyword. */
export function isColorUtilityMatch(match: RegExpExecArray): boolean {
  const keyword = match.groups?.keyword;
  return keyword === undefined || Bun.color(keyword, "hex") !== null;
}

/** Whether one utility names a raw Tailwind colour. */
export function isRawColorUtility(utility: string): boolean {
  const match = RAW_COLOR_PATTERN.exec(utility);
  return match !== null && isColorUtilityMatch(match);
}
