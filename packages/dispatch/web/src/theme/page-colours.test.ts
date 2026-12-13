import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  type CssBlock,
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks/css-source";
import { stylesheetSources } from "@legion/design/checks/stylesheet-sources";
import type { ColorPair } from "@legion/design/theme/classes";
import { oklchToSrgb8 } from "@legion/design/theme/contrast";
import type { Swatch } from "@legion/design/theme/palette";
import { FEATURE_COLORS } from "./classes";

/** The navigation rail remains fixed-dark in both schemes, independently of the sheet canvas. */

type DesignRow = readonly [token: string, light: string, dark?: string];

const DESIGN: readonly DesignRow[] = [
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

/** A declaration of either prefix that the table does not hold fails the test. */
const TOKEN_NAME_PATTERN = /^--color-icon-rail/;

/** Every rail colour declaration in this block. */
function tokenDeclarations(block: CssBlock): (readonly [name: string, value: string])[] {
  return ruleDeclarations(block.body)
    .filter(({ property }) => TOKEN_NAME_PATTERN.test(property))
    .map(({ property, value }) => [property, value] as const);
}

/**
 * One line for each way the token declarations of `blocks` differ from `expected`, one column of
 * the table. The design's tokens of one scheme are in one block, so a second block that declares
 * any of them is a difference too.
 */
function differences(
  scheme: "light" | "dark",
  blockName: string,
  blocks: readonly CssBlock[],
  expected: ReadonlyMap<string, string>
): string[] {
  const holders = blocks.map(tokenDeclarations).filter((declarations) => declarations.length > 0);
  if (holders.length === 0 && expected.size === 0) return [];
  if (holders.length === 0) {
    return [
      `styles.css has no ${blockName} block that declares a --color-icon-rail token`,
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
/** The file's other dark `:root`, the pre-hydration fallback's `color` and `background`, declares
 * no token, so `differences` passes over it. */
const darkRootBlocks = topLevel
  .filter((block) => /^@media\s*\(\s*prefers-color-scheme\s*:\s*dark\s*\)$/.test(block.prelude))
  .flatMap((media) => topLevelBlocks(media.body))
  .filter((rule) => rule.prelude === ":root");

/** `#rrggbb` of `swatch`, by the palette's own conversion, as `styles-css-pin.test.ts` reads it. */
function hexOf(swatch: Swatch): string {
  const channels = oklchToSrgb8(swatch.oklch).map((channel) => channel.toString(16));
  return `#${channels.map((channel) => channel.padStart(2, "0")).join("")}`;
}

/** Holds the rail's registered contrast swatches to the colours actually declared by its owner. */
function paletteDifferences(): string[] {
  const problems: string[] = [];
  const railColors: Readonly<Partial<Record<string, ColorPair>>> = FEATURE_COLORS;
  for (const [token, light, dark] of DESIGN) {
    const key = token.slice("--color-".length);
    const colors = railColors[key];
    if (colors === undefined) {
      problems.push(`${token}: FEATURE_COLORS has no "${key}", the design has ${light}`);
      continue;
    }
    for (const [scheme, swatch, value] of [
      ["light", colors.light, light],
      ["dark", colors.dark, dark ?? light],
    ] as const) {
      const rendered = hexOf(swatch);
      if (rendered !== value) {
        problems.push(
          `${token} (${scheme}): FEATURE_COLORS gives ${swatch.name}, which is ${rendered}, the design has ${value}`
        );
      }
    }
  }
  for (const key of Object.keys(FEATURE_COLORS).filter((name) => name.startsWith("icon-rail"))) {
    if (!LIGHT.has(`--color-${key}`)) {
      problems.push(`FEATURE_COLORS has "${key}", which the rail has no --color-${key} token for`);
    }
  }
  return problems;
}

test("every fixed-dark icon-rail token retains its declared value in both schemes", () => {
  const problems = [
    ...differences("light", "`@theme`", themeBlocks, LIGHT),
    ...differences("dark", "`@media (prefers-color-scheme: dark) { :root }`", darkRootBlocks, DARK),
    ...paletteDifferences(),
  ];
  expect(problems).toEqual([]);
});

test("the fixed-dark icon rail is owned by Dispatch's stylesheet, not a package sheet", () => {
  const sources = stylesheetSources(STYLES_CSS_PATH);
  const declarations = sources.flatMap(({ path, text }) => {
    const blocks = topLevelBlocks(withoutComments(text));
    const light = blocks.filter((block) => /^@theme(?:\s|$)/.test(block.prelude));
    const dark = blocks
      .filter((block) => /^@media\s*\(\s*prefers-color-scheme\s*:\s*dark\s*\)$/.test(block.prelude))
      .flatMap((block) => topLevelBlocks(block.body))
      .filter((block) => block.prelude === ":root");
    return [
      ...light.flatMap((block) =>
        tokenDeclarations(block).map(([token, value]) => ({ path, scheme: "light", token, value }))
      ),
      ...dark.flatMap((block) =>
        tokenDeclarations(block).map(([token, value]) => ({ path, scheme: "dark", token, value }))
      ),
    ];
  });
  expect(declarations.filter(({ path }) => path !== STYLES_CSS_PATH)).toEqual([]);
  expect(
    declarations
      .filter(({ scheme }) => scheme === "light")
      .map(({ token, value }) => [token, value])
      .sort()
  ).toEqual([...LIGHT].sort());
  expect(
    declarations
      .filter(({ scheme }) => scheme === "dark")
      .map(({ token, value }) => [token, value])
      .sort()
  ).toEqual([...DARK].sort());
});
