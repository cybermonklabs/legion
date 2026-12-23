import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { type ColorPair, PAGE_COLORS } from "./classes";
import { oklchToSrgb8 } from "./contrast";
import { type CssBlock, ruleDeclarations, topLevelBlocks, withoutComments } from "./css-source";
import type { Swatch } from "./palette";

type DesignRow = readonly [token: string, light: string, dark?: string];

const DESIGN: readonly DesignRow[] = [
  ["--color-page-paper", "#ffffff", "#020618"],
  ["--color-page-ink", "#1c1917", "#f1f5f9"],
  ["--color-page-words", "#292524", "#e2e8f0"],
  ["--color-page-muted", "#57534e", "#cad5e2"],
  ["--color-page-quiet", "#78716c", "#90a1b9"],
  ["--color-page-line", "#eceae7", "#1d293d"],
  ["--color-page-hair", "#ddd8cf", "#314158"],
  ["--color-page-pane", "#fafaf9", "#0f172b"],
  ["--color-page-mark", "#efedea", "#1d293d"],
  ["--color-page-guide", "#e7e5e4", "#1d293d"],
  ["--color-page-bullet", "#a8a29e", "#62748e"],
  ["--color-page-question", "#2563eb", "#51a2ff"],
  ["--color-page-question-tint", "#eff6ff", "#162456"],
  ["--color-page-person", "#1c1917", "#f1f5f9"],
  ["--color-page-person-tint", "#f6eedf", "#292524"],
  ["--color-page-decision", "#7c3aed", "#a684ff"],
  ["--color-page-decision-tint", "#f5f3ff", "#2f0d68"],
  ["--color-page-statement", "#0f766e", "#00d5be"],
  ["--color-page-statement-tint", "#f0fdfa", "#022f2e"],
  ["--color-page-check", "#4338ca", "#7c86ff"],
  ["--color-page-check-tint", "#eef2ff", "#1e1a4d"],
  ["--color-page-step", "#b45309", "#ffb900"],
  ["--color-page-step-tint", "#fffbeb", "#461901"],
  ["--color-page-child", "#db2777", "#fb64b6"],
  ["--color-page-child-text", "#c6005c", "#fb64b6"],
  ["--color-page-child-tint", "#fdf2f8", "#510424"],
  ["--color-page-lens", "#a21caf", "#ed6aff"],
  ["--color-page-lens-tint", "#fdf4ff", "#4b004f"],
  ["--color-page-agent", "#64748b", "#90a1b9"],
  ["--color-page-issue", "#44403c", "#d6d3d1"],
  ["--color-page-waiting", "#ea580c", "#ff8904"],
  ["--color-page-waiting-tint", "#fff7ed", "#441306"],
  ["--color-page-waiting-text", "#c2410c", "#ffb86a"],
  ["--color-page-passed", "#15803d", "#05df72"],
  ["--color-page-failed", "#b91c1c", "#ff6467"],
  ["--color-page-not-run", "#6b7280", "#99a1af"],
  ["--color-page-in-progress", "#1d4ed8", "#51a2ff"],
  ["--color-icon-rail", "#0b1324"],
  ["--color-icon-rail-text", "#cbd5e1"],
  ["--color-icon-rail-accent", "#38bdf8"],
  ["--color-icon-rail-active", "#1f2636"],
];

const LIGHT = new Map(DESIGN.map(([token, light]) => [token, light] as const));
const DARK = new Map(
  DESIGN.flatMap(([token, , dark]) => (dark === undefined ? [] : [[token, dark] as const]))
);

const STYLES_CSS_PATH = join(import.meta.dir, "..", "styles.css");
const stylesCss = readFileSync(STYLES_CSS_PATH, "utf8");

const TOKEN_NAME_PATTERN = /^--color-(?:page-|icon-rail)/;

function tokenDeclarations(block: CssBlock): (readonly [name: string, value: string])[] {
  return ruleDeclarations(block.body)
    .filter(({ property }) => TOKEN_NAME_PATTERN.test(property))
    .map(({ property, value }) => [property, value] as const);
}

function differences(
  scheme: "light" | "dark",
  blockName: string,
  blocks: readonly CssBlock[],
  expected: ReadonlyMap<string, string>
): string[] {
  const holders = blocks.map(tokenDeclarations).filter((declarations) => declarations.length > 0);
  if (holders.length === 0) {
    return [
      `styles.css has no ${blockName} block that declares a --color-page- or --color-icon-rail token`,
    ];
  }
  const problems: string[] = [];
  if (holders.length > 1) {
    problems.push(
      `styles.css declares the ${scheme} tokens in ${holders.length} ${blockName} blocks, the design has them in one`
    );
  }
  const found = new Map<string, string[]>();
  for (const [name, value] of holders.flat()) {
    found.set(name, [...(found.get(name) ?? []), value]);
  }
  for (const [name, value] of expected) {
    const values = found.get(name) ?? [];
    if (values.length === 0) {
      problems.push(`${name} (${scheme}): missing, the design has ${value}`);
    } else if (values.length > 1) {
      problems.push(
        `${name} (${scheme}): declared ${values.length} times (${values.join(", ")}), the design has ${value}`
      );
    } else if (values[0] !== value) {
      problems.push(`${name} (${scheme}): found ${values[0]}, the design has ${value}`);
    }
  }
  for (const [name, values] of found) {
    if (!expected.has(name)) {
      problems.push(
        `${name} (${scheme}): found ${values.join(", ")}, the design has no ${scheme} value for it`
      );
    }
  }
  return problems;
}

const topLevel = topLevelBlocks(withoutComments(stylesCss));
const themeBlocks = topLevel.filter((block) => /^@theme(?:\s|$)/.test(block.prelude));
const darkRootBlocks = topLevel
  .filter((block) => /^@media\s*\(\s*prefers-color-scheme\s*:\s*dark\s*\)$/.test(block.prelude))
  .flatMap((media) => topLevelBlocks(media.body))
  .filter((rule) => rule.prelude === ":root");

function hexOf(swatch: Swatch): string {
  const channels = oklchToSrgb8(swatch.oklch).map((channel) => channel.toString(16));
  return `#${channels.map((channel) => channel.padStart(2, "0")).join("")}`;
}

function paletteDifferences(): string[] {
  const problems: string[] = [];
  const pageColors: Readonly<Partial<Record<string, ColorPair>>> = PAGE_COLORS;
  for (const [token, light, dark] of DESIGN) {
    const key = token.slice("--color-".length);
    const colors = pageColors[key];
    if (colors === undefined) {
      problems.push(`${token}: PAGE_COLORS has no "${key}", the design has ${light}`);
      continue;
    }
    for (const [scheme, swatch, value] of [
      ["light", colors.light, light],
      ["dark", colors.dark, dark ?? light],
    ] as const) {
      const rendered = hexOf(swatch);
      if (rendered !== value) {
        problems.push(
          `${token} (${scheme}): PAGE_COLORS gives ${swatch.name}, which is ${rendered}, the design has ${value}`
        );
      }
    }
  }
  for (const key of Object.keys(PAGE_COLORS)) {
    if (!LIGHT.has(`--color-${key}`)) {
      problems.push(`PAGE_COLORS has "${key}", which the design has no --color-${key} token for`);
    }
  }
  return problems;
}

test("every colour token of the new page has the value of the approved design", () => {
  const problems = [
    ...differences("light", "`@theme`", themeBlocks, LIGHT),
    ...differences("dark", "`@media (prefers-color-scheme: dark) { :root }`", darkRootBlocks, DARK),
    ...paletteDifferences(),
  ];
  expect(problems).toEqual([]);
});
