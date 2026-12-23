import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { templateExpressions } from "./css-source";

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
  if (match.groups?.["shadowValue"] !== undefined) return false;
  const keyword = match.groups?.["keyword"];
  return keyword === undefined || Bun.color(keyword, "hex") !== null;
}

export function isRawColorUtility(utility: string): boolean {
  const match = RAW_COLOR_PATTERN.exec(utility);
  return match !== null && isColorUtilityMatch(match);
}

export function collectTypeScriptSources(
  root: string,
  displayRoot: string,
  excludeAtRoot?: string
): (readonly [reportedPath: string, diskPath: string])[] {
  const files: (readonly [string, string])[] = [];
  function walk(dir: string, display: string): void {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (dir === root && entry.name === excludeAtRoot) continue;
      const path = join(dir, entry.name);
      const reported = join(display, entry.name);
      if (entry.isDirectory()) {
        walk(path, reported);
      } else if (/\.(ts|tsx)$/.test(entry.name) && !/\.test\.(ts|tsx)$/.test(entry.name)) {
        files.push([reported, path]);
      }
    }
  }
  walk(root, displayRoot);
  return files;
}

const RAW_COLOR_SCAN = new RegExp(RAW_COLOR_PATTERN, `${RAW_COLOR_PATTERN.flags}g`);

function* colorUtilityMatches(source: string): Iterable<RegExpExecArray> {
  for (const match of source.matchAll(RAW_COLOR_SCAN)) {
    if (isColorUtilityMatch(match)) yield match;
  }
}

interface Offender {
  readonly line: number;
  readonly text: string;
}

function lineAt(source: string, offset: number): number {
  let line = 1;
  for (let at = source.indexOf("\n"); at !== -1 && at < offset; at = source.indexOf("\n", at + 1)) {
    line++;
  }
  return line;
}

const SPLIT_STRING_JOIN = /\\\r?\n|["'`]\s*\+\s*["'`]/g;

export function rawColorOffenders(source: string): Offender[] {
  const found = Array.from(colorUtilityMatches(source), (match) => ({
    offset: match.index,
    text: match[0],
  }));
  const cuts: { readonly at: number; readonly length: number }[] = [];
  let joined = "";
  let from = 0;
  for (const join of source.matchAll(SPLIT_STRING_JOIN)) {
    joined += source.slice(from, join.index);
    cuts.push({ at: joined.length, length: join[0].length });
    from = join.index + join[0].length;
  }
  if (cuts.length > 0) {
    joined += source.slice(from);
    for (const match of colorUtilityMatches(joined)) {
      const end = match.index + match[0].length;
      if (cuts.some(({ at }) => match.index < at && at < end)) {
        const cut = cuts.filter(({ at }) => at <= match.index);
        found.push({
          offset: match.index + cut.reduce((sum, { length }) => sum + length, 0),
          text: match[0],
        });
      }
    }
  }
  return found
    .sort((a, b) => a.offset - b.offset)
    .map(({ offset, text }) => ({ line: lineAt(source, offset), text }));
}

export function dynamicClassOffenders(source: string): Offender[] {
  return templateExpressions(source).flatMap(({ start, end }) => {
    const before = source[start - 1] === "-";
    const after = source[end] === "-";
    if (!before && !after) {
      return [];
    }
    const expression = source.slice(start, end).replace(/\s+/g, " ");
    return [
      {
        line: lineAt(source, before ? start - 1 : start),
        text: `${before ? "-" : ""}${expression}${after ? "-" : ""}`,
      },
    ];
  });
}
