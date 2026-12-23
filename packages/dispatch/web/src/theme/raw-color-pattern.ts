import { readFileSync } from "node:fs";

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

const ARBITRARY_COLOR =
  /\[(?:(?:#|color:|(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark|device-cmyk|contrast-color)\()[^\]\s]*|(?<keyword>[a-z][a-z-]*))\]/i;

const HINTED_PROPERTY = /\(color:--[^():\s]+\)/;
const UNHINTED_PROPERTY = /(?:\(--[^():\s]+\)|\[var\(--[^\]\s]*\])/;
const SHADOW_PREFIX = /(?:(?:inset|drop|text)-)?shadow/;

export const RAW_COLOR_PATTERN = new RegExp(
  `\\b(?:(?<shadowValue>${SHADOW_PREFIX.source}-${UNHINTED_PROPERTY.source})|` +
    `(?:text|bg|border(?:-[xysetrbl])?|(?:inset-)?ring(?:-offset)?|placeholder|divide|outline|caret|accent|decoration|from|via|to|fill|stroke|${SHADOW_PREFIX.source})-` +
    `(?:(?:(?:${COLOR_FAMILIES.join("|")})-\\d{2,3}|white|black|transparent)\\b|` +
    `${ARBITRARY_COLOR.source}|${HINTED_PROPERTY.source}|${UNHINTED_PROPERTY.source}))`,
  "i"
);

export function isColorUtilityMatch(match: RegExpExecArray): boolean {
  if (match.groups?.shadowValue !== undefined) return false;
  const keyword = match.groups?.keyword;
  return keyword === undefined || Bun.color(keyword, "hex") !== null;
}

export function isRawColorUtility(utility: string): boolean {
  const match = RAW_COLOR_PATTERN.exec(utility);
  return match !== null && isColorUtilityMatch(match);
}
