import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join } from "node:path";
import {
  COLOR_FAMILIES,
  classStringsOf,
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks";
import typography from "@tailwindcss/typography";
import { compile } from "tailwindcss";

import { SHELL_CLASS_FUNCTION_BRANCHES } from "./class-strings";
import * as classes from "./classes";
import * as shellClasses from "./shell-classes";

const COLOUR_PREFIXES: readonly string[] = [
  "border-x",
  "border-y",
  "border-s",
  "border-e",
  "border-t",
  "border-r",
  "border-b",
  "border-l",
  "border",
  "ring-offset",
  "inset-ring",
  "ring",
  "inset-shadow",
  "drop-shadow",
  "text-shadow",
  "shadow",
  "outline",
  "divide",
  "placeholder",
  "decoration",
  "caret",
  "accent",
  "fill",
  "stroke",
  "from",
  "via",
  "to",
  "bg",
  "text",
];

const SHADOW_PREFIXES: ReadonlySet<string> = new Set([
  "shadow",
  "inset-shadow",
  "drop-shadow",
  "text-shadow",
]);

const NON_COLOUR_VALUES: Readonly<Record<string, RegExp>> = {
  bg: /^(?:none|fixed|local|scroll|auto|cover|contain|center|top|bottom|left|right|(?:left|right)-(?:top|bottom)|repeat(?:-x|-y|-round|-space)?|no-repeat|clip-(?:border|padding|content|text)|origin-(?:border|padding|content)|blend-[a-z-]+|size-.+|position-.+|linear-.+|radial(?:-.+)?|conic(?:-.+)?)$/,
  border: /^(?:solid|dashed|dotted|double|hidden|none|collapse|separate|spacing-.+|[xysetrbl])$/,
  decoration: /^(?:solid|double|dotted|dashed|wavy|auto|from-font|clone|slice)$/,
  divide: /^(?:[xy](?:-reverse|-\d+)?|solid|dashed|dotted|double|none)$/,
  fill: /^none$/,
  from: /^\d+%$/,
  outline: /^(?:none|hidden|solid|dashed|dotted|double|offset-.+)$/,
  ring: /^inset$/,
  shadow: /^(?:2xs|xs|sm|md|lg|xl|2xl|none|inner)$/,
  stroke: /^none$/,
  text: /^(?:xs|sm|base|lg|xl|[2-9]xl|left|center|right|justify|start|end|wrap|nowrap|balance|pretty|ellipsis|clip)$/,
  to: /^\d+%$/,
  via: /^\d+%$/,
};

const ARBITRARY_COLOUR =
  /^\[(?:#|color:|(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark|device-cmyk|contrast-color)\()/i;

const PALETTE_SHADE = new RegExp(`^(?:(?:${COLOR_FAMILIES.join("|")})-\\d{2,3}|white|black)$`);

const SYSTEM_COLOURS: ReadonlySet<string> = new Set([
  "accentcolor",
  "accentcolortext",
  "activetext",
  "buttonborder",
  "buttonface",
  "buttontext",
  "canvas",
  "canvastext",
  "field",
  "fieldtext",
  "graytext",
  "highlight",
  "highlighttext",
  "linktext",
  "mark",
  "marktext",
  "selecteditem",
  "selecteditemtext",
  "visitedtext",
]);

const COLOUR_NAMES: ReadonlySet<string> = new Set([
  ...Object.keys(classes.THEME_COLORS),
  ...Object.keys(classes.PAGE_COLORS),
  ...classes.THEME_TINTS,
]);

function colourIsResolved(prefix: string, value: string): boolean | undefined {
  if (COLOUR_NAMES.has(value)) return true;
  if (/^(?:transparent|current|inherit)$/.test(value)) return true;
  const keyword = /^\[([a-z][a-z-]*)\]$/i.exec(value)?.[1];
  if (keyword !== undefined && SYSTEM_COLOURS.has(keyword.toLowerCase())) return true;
  const literal =
    PALETTE_SHADE.test(value) ||
    ARBITRARY_COLOUR.test(value) ||
    value.startsWith("(color:") ||
    (keyword !== undefined && Bun.color(keyword, "hex") !== null) ||
    (!SHADOW_PREFIXES.has(prefix) && (value.startsWith("(--") || value.startsWith("[var(--")));
  return literal ? false : undefined;
}

function utilityOf(token: string): string {
  let depth = 0;
  let start = 0;
  for (let at = 0; at < token.length; at++) {
    const char = token[at];
    if (char === "[" || char === "(") depth++;
    else if (char === "]" || char === ")") depth--;
    else if (char === ":" && depth === 0) {
      start = at + 1;
    }
  }
  return token.slice(start);
}

function withoutAlpha(value: string): string {
  const opening = value[0];
  const close =
    opening === "[" ? value.lastIndexOf("]") : opening === "(" ? value.lastIndexOf(")") : -1;
  const slash = value.indexOf("/", close + 1);
  return slash === -1 ? value : value.slice(0, slash);
}

function hasUnresolvedColour(utility: string): boolean {
  const bare = utility.replace(/^!|!$/g, "").replace(/^-/, "");
  const candidates = COLOUR_PREFIXES.filter((prefix) => bare.startsWith(`${prefix}-`));
  for (const prefix of candidates) {
    const value = withoutAlpha(bare.slice(prefix.length + 1));
    const resolved = colourIsResolved(prefix, value);
    if (resolved !== undefined) return !resolved;
  }
  const isNone = (prefix: string): boolean => {
    const value = bare.slice(prefix.length + 1);
    const group = prefix.startsWith("border")
      ? "border"
      : SHADOW_PREFIXES.has(prefix)
        ? "shadow"
        : prefix.replace("-offset", "");
    return (
      /^\d+(?:\.\d+)?$/.test(value) ||
      value.startsWith("[") ||
      value.startsWith("(") ||
      (NON_COLOUR_VALUES[group]?.test(value) ?? false)
    );
  };
  return candidates.length !== 0 && !candidates.some(isNone);
}

const MODULES = [
  ["shell-classes.ts", shellClasses, SHELL_CLASS_FUNCTION_BRANCHES],
  ["classes.ts", classes, undefined],
] as const;

function exportClassStrings(): [path: string, classes: string][] {
  return MODULES.flatMap(([file, module, branches]) =>
    classStringsOf(module, branches).map(([path, value]): [string, string] => [
      `${file} › ${path}`,
      value,
    ])
  );
}

function unpinnedFunctionExports(): string[] {
  return MODULES.flatMap(([file, module, branches]) =>
    Object.entries(module)
      .filter(([name, value]) => typeof value === "function" && branches?.[name] === undefined)
      .map(([name]) => `${file} › ${name}: a function export with no branches pinned to read it`)
  );
}

test("the compiled theme gives contrast to registered pairs and document links, and a distinct colour to each presence slot", async () => {
  const base = join(import.meta.dir, "..");
  const compiler = await compile(readFileSync(join(base, "styles.css"), "utf8"), {
    base,
    async loadModule(id, from) {
      if (id !== "@tailwindcss/typography") throw new Error(`No module loader for ${id}`);
      const path = createRequire(join(from, "package.json")).resolve(id);
      return { base: dirname(path), module: typography, path };
    },
    async loadStylesheet(id, from) {
      const path = createRequire(join(from, "package.json")).resolve(
        id === "tailwindcss" ? "tailwindcss/index.css" : id
      );
      return { base: dirname(path), content: readFileSync(path, "utf8"), path };
    },
  });
  const roles = new Map<classes.ColorPair, string>(
    Object.entries({ ...classes.THEME_COLORS, ...classes.PAGE_COLORS }).map(([role, pair]) => [
      pair,
      `--color-${role}`,
    ])
  );
  const name = (pair: classes.ColorPair): string => {
    const role = roles.get(pair);
    if (role === undefined) throw new Error(`No CSS role for ${pair.light.name}/${pair.dark.name}`);
    return role;
  };
  const pairs = classes.CONTRAST_CHECKS.map(
    ({ description, foreground, background, minRatio }) => ({
      background: name(background),
      description,
      foreground: name(foreground),
      minRatio,
    })
  );
  const documentLink = "--color-prose-link";
  const documentBackgrounds = [
    "--color-canvas",
    "--color-surface",
    "--color-page-paper",
    "--color-callout-success",
    "--color-surface-muted",
  ];
  const candidates = new Set<string>([
    `text-${documentLink.slice("--color-".length)}`,
    ...documentBackgrounds.map((background) => `bg-${background.slice("--color-".length)}`),
  ]);
  for (const { background, foreground } of pairs) {
    candidates.add(`bg-${background.slice("--color-".length)}`);
    candidates.add(`text-${foreground.slice("--color-".length)}`);
  }
  expect(pairs.length).toBeGreaterThan(0);
  const colors = builtColorValues(compiler.build([...candidates]));
  expect(colors.dark.size).toBeGreaterThan(0);
  const presence = [1, 2, 3, 4, 5, 6].map((slot) => `--color-presence-${slot}`);
  for (const scheme of ["light", "dark"] as const) {
    const drawn = presence.map((token) => tokenRgb(colors, scheme, token).join(","));
    expect(new Set(drawn).size, `${scheme}: each presence slot draws its own colour`).toBe(
      presence.length
    );
  }
  const failures: string[] = [];
  for (const scheme of ["light", "dark"] as const) {
    for (const { background, description, foreground, minRatio } of pairs) {
      const ratio = contrastRatioSrgb(
        tokenRgb(colors, scheme, foreground),
        tokenRgb(colors, scheme, background)
      );
      if (ratio < minRatio) failures.push(`${scheme}: ${description}: ${ratio} below ${minRatio}`);
    }
    for (const background of documentBackgrounds) {
      const ratio = contrastRatioSrgb(
        tokenRgb(colors, scheme, documentLink),
        tokenRgb(colors, scheme, background)
      );
      if (ratio < 4.5) failures.push(`${scheme}: document links on ${background}: ${ratio}`);
    }
  }
  expect(failures).toEqual([]);
});

type ColorScheme = "light" | "dark";
type BuiltColorValues = Record<ColorScheme, Map<string, string>>;
type Rgb8 = readonly [number, number, number];

function builtColorValues(css: string): BuiltColorValues {
  const colors = { dark: new Map<string, string>(), light: new Map<string, string>() };
  for (const block of topLevelBlocks(withoutComments(css))) {
    const prelude = block.prelude.replace(/\s+/g, " ");
    let scheme: ColorScheme;
    if (prelude === "@layer theme") scheme = "light";
    else if (/^@media ?\( ?prefers-color-scheme ?: ?dark ?\)$/.test(prelude)) scheme = "dark";
    else continue;
    for (const rule of topLevelBlocks(block.body)) {
      if (!/^:root(?:,:host)?$/.test(rule.prelude.replace(/\s+/g, ""))) continue;
      for (const { property, value } of ruleDeclarations(rule.body)) {
        if (property.startsWith("--color-")) colors[scheme].set(property, value);
      }
    }
  }
  return colors;
}

function luminance([r, g, b]: Rgb8): number {
  const linearize = (channel8: number) => {
    const channel = channel8 / 255;
    return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * linearize(r) + 0.7152 * linearize(g) + 0.0722 * linearize(b);
}

function contrastRatioSrgb(a: Rgb8, b: Rgb8): number {
  const luminanceA = luminance(a);
  const luminanceB = luminance(b);
  return (Math.max(luminanceA, luminanceB) + 0.05) / (Math.min(luminanceA, luminanceB) + 0.05);
}

function tokenRgb(css: BuiltColorValues, scheme: ColorScheme, name: string): Rgb8 {
  const seen = new Set<string>();
  while (!seen.has(name)) {
    seen.add(name);
    const value = (scheme === "dark" ? css.dark.get(name) : undefined) ?? css.light.get(name);
    if (value === undefined) throw new Error(`${scheme}: no compiled colour ${name}`);
    const alias = /^var\(\s*(--[\w-]+)\s*\)$/.exec(value)?.[1];
    if (alias !== undefined) {
      name = alias;
      continue;
    }
    const rgba = Bun.color(value, "[rgba]");
    if (rgba === null || rgba[3] !== 255) {
      throw new Error(`${scheme}: cannot read ${name} (${value}) as an opaque colour`);
    }
    return [rgba[0], rgba[1], rgba[2]];
  }
  throw new Error(`${scheme}: cyclic colour ${name}`);
}

test("every colour utility in exported class strings resolves", () => {
  const problems = unpinnedFunctionExports();
  for (const [path, classString] of exportClassStrings()) {
    const unresolved = classString
      .split(/\s+/)
      .filter((token) => hasUnresolvedColour(utilityOf(token)));
    if (unresolved.length > 0) {
      problems.push(
        `${path}: ${unresolved.join(", ")} name no THEME_COLORS, PAGE_COLORS or THEME_TINTS token`
      );
    }
  }
  expect(problems).toEqual([]);
});
