import { readFileSync } from "node:fs";
import { join } from "node:path";
import * as ts from "typescript";
import type { ThemeTokenDeclaration } from "../checks/built-css-tokens";
import {
  alphaSlash,
  classStringsOf,
  type FunctionBranches,
  variantsOf,
} from "../checks/class-strings";
import { COLOR_FAMILIES } from "../checks/raw-color-pattern";
import { oklchToSrgb8 } from "../theme/contrast";
import type { Swatch } from "../theme/palette";

export type LightBlock = Exclude<ThemeTokenDeclaration["block"], "dark :root">;

/** The prefixes of Tailwind's colour utilities, the longer of two that share a start first. */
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

/** The values a colour prefix takes that are no colour, by prefix: a width, a style, a size. */
const NON_COLOUR_VALUES: Readonly<Record<string, RegExp>> = {
  bg: /^(?:none|fixed|local|scroll|auto|cover|contain|center|top|bottom|left|right|(?:left|right)-(?:top|bottom)|repeat(?:-x|-y|-round|-space)?|no-repeat|clip-(?:border|padding|content|text)|origin-(?:border|padding|content)|blend-[a-z-]+|linear-.+|radial(?:-.+)?|conic(?:-.+)?)$/,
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

/** A bracketed value that names a colour: a hex value, a colour function or Tailwind's `color:`
 *  hint (`raw-color-pattern.ts`'s rule). */
const ARBITRARY_COLOUR =
  /^\[(?:#|color:|(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark|device-cmyk|contrast-color)\()/i;

const PALETTE_SHADE = new RegExp(`^(?:(?:${COLOR_FAMILIES.join("|")})-\\d{2,3}|white|black)$`);

/** CSS Color 4's system colours, which name the colour the browser draws in forced colours. */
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

/** How a colour value resolves: through a table of `classes.ts`, `token` naming its `THEME_COLORS`
 *  or `THEME_TINTS` key, or as a colour keyword the theme allows; or not, as a palette shade or a
 *  literal does. */
interface Resolution extends SwatchNames {
  readonly resolved: boolean;
  readonly token?: string;
}

export interface ColourTables {
  readonly page: ReadonlyMap<string, SwatchNames>;
  readonly theme: ReadonlyMap<string, SwatchNames>;
  readonly tints: ReadonlySet<string>;
}

/** The colour `value` names after a colour prefix, or `undefined` where it names none. */
function resolveColour(
  prefix: string,
  value: string,
  tables: ColourTables
): Resolution | undefined {
  const theme = tables.theme.get(value);
  if (theme !== undefined) return { ...theme, resolved: true, token: value };
  const page = tables.page.get(value);
  if (page !== undefined) return { ...page, resolved: true };
  if (tables.tints.has(value)) return { dark: value, light: value, resolved: true, token: value };
  if (/^(?:transparent|current|inherit)$/.test(value)) {
    return { dark: value, light: value, resolved: true };
  }
  const keyword = /^\[([a-z][a-z-]*)\]$/i.exec(value)?.[1];
  if (keyword !== undefined && SYSTEM_COLOURS.has(keyword.toLowerCase())) {
    return { dark: keyword, light: keyword, resolved: true };
  }
  const literal =
    PALETTE_SHADE.test(value) ||
    ARBITRARY_COLOUR.test(value) ||
    value.startsWith("(color:") ||
    (keyword !== undefined && Bun.color(keyword, "hex") !== null) ||
    (!SHADOW_PREFIXES.has(prefix) && (value.startsWith("(--") || value.startsWith("[var(--")));
  return literal ? { dark: value, light: value, resolved: false } : undefined;
}

/** A value and its alpha (`slate-950/50`), the alpha after a `/` outside brackets. */
function alphaOf(value: string): { alpha: string; value: string } {
  const slash = alphaSlash(value);
  return slash === -1
    ? { alpha: "", value }
    : { alpha: value.slice(slash + 1), value: value.slice(0, slash) };
}

/** What a colour-prefixed utility is: a colour, a value that is none (a width, a style, a size,
 *  a bracketed length or image), or neither, which a check that must read every colour refuses
 *  rather than passes over. */
type UtilityReading =
  | {
      readonly alpha: string;
      readonly kind: "colour";
      readonly property: string;
      readonly resolution: Resolution;
    }
  | { readonly kind: "none" }
  | { readonly kind: "unknown" };

function readUtility(utility: string, tables: ColourTables): UtilityReading {
  const bare = utility.replace(/^!|!$/g, "").replace(/^-/, "");
  const candidates = COLOUR_PREFIXES.filter((prefix) => bare.startsWith(`${prefix}-`));
  for (const prefix of candidates) {
    const { alpha, value } = alphaOf(bare.slice(prefix.length + 1));
    const resolution = resolveColour(prefix, value, tables);
    if (resolution !== undefined) return { alpha, kind: "colour", property: prefix, resolution };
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
  return candidates.length === 0 || candidates.some(isNone)
    ? { kind: "none" }
    : { kind: "unknown" };
}

/**
 * The colours of one class string: one entry per variant chain (less `dark:`) and property, with
 * the swatch it draws in each scheme (a `dark:` utility's own, else the one a token carries for
 * the dark scheme) and its alpha; each utility that names no colour of the tables; and each
 * `THEME_COLORS` or `THEME_TINTS` token it reads.
 */
export function colourEntries(
  classString: string,
  tables: ColourTables
): { entries: string[]; tokens: string[]; unresolved: string[] } {
  const groups = new Map<
    string,
    { alphas: Set<string>; dark: string[]; light: string[]; lightDark: string[] }
  >();
  const tokens: string[] = [];
  const unresolved: string[] = [];
  for (const token of classString.split(/\s+/).filter(Boolean)) {
    const { utility, variants } = variantsOf(token);
    const reading = readUtility(utility, tables);
    if (reading.kind === "none") continue;
    if (reading.kind === "unknown") {
      unresolved.push(token);
      continue;
    }
    const { alpha, property, resolution } = reading;
    if (!resolution.resolved) unresolved.push(token);
    if (resolution.token !== undefined) tokens.push(resolution.token);
    const important = /^!|!$/.test(utility) ? "!" : "";
    const chain = variants.filter((variant) => variant !== "dark");
    const key = `${[...chain, property].join(":")}${important}`;
    const group = groups.get(key) ?? { alphas: new Set(), dark: [], light: [], lightDark: [] };
    groups.set(key, group);
    if (alpha !== "") group.alphas.add(alpha);
    if (variants.includes("dark")) {
      group.dark.push(resolution.dark);
    } else {
      group.light.push(resolution.light);
      group.lightDark.push(resolution.dark);
    }
  }
  const entries = [...groups].map(([key, { alphas, dark, light, lightDark }]) => {
    const alpha = alphas.size === 0 ? "" : `@${[...alphas].join("|")}`;
    const darkNames = dark.length > 0 ? dark : lightDark;
    return `${key}=${light.join("+") || "(none)"}/${darkNames.join("+")}${alpha}`;
  });
  return { entries: entries.sort(), tokens, unresolved };
}
function bindingNames(name: ts.BindingName): string[] {
  if (ts.isIdentifier(name)) return [name.text];
  return name.elements.flatMap((element) =>
    ts.isOmittedExpression(element) ? [] : bindingNames(element.name)
  );
}

/** Each name `fileName` exports: its exported variables, functions, classes, interfaces, types
 *  and enums, and each name an `export { … }` declaration names. */
export function exportedNames(fileName: string, directory: string): Set<string> {
  const file = ts.createSourceFile(
    fileName,
    readFileSync(join(directory, fileName), "utf8"),
    ts.ScriptTarget.Latest
  );
  const names = new Set<string>();
  for (const statement of file.statements) {
    if (ts.isExportDeclaration(statement)) {
      const clause = statement.exportClause;
      if (clause !== undefined && ts.isNamedExports(clause)) {
        for (const element of clause.elements) names.add(element.name.text);
      } else if (clause !== undefined) {
        names.add(clause.name.text);
      }
      continue;
    }
    const exported =
      ts.canHaveModifiers(statement) &&
      (ts.getModifiers(statement) ?? []).some(({ kind }) => kind === ts.SyntaxKind.ExportKeyword);
    if (!exported) continue;
    if (ts.isVariableStatement(statement)) {
      for (const { name } of statement.declarationList.declarations) {
        for (const one of bindingNames(name)) names.add(one);
      }
    } else if (
      (ts.isFunctionDeclaration(statement) ||
        ts.isClassDeclaration(statement) ||
        ts.isInterfaceDeclaration(statement) ||
        ts.isTypeAliasDeclaration(statement) ||
        ts.isEnumDeclaration(statement)) &&
      statement.name !== undefined
    ) {
      names.add(statement.name.text);
    }
  }
  return names;
}
export interface SwatchNames {
  readonly dark: string;
  readonly light: string;
}

export function tokenProblemsIn(TOKEN_DECLARATIONS: readonly ThemeTokenDeclaration[]) {
  /**
   * One line for each way `styles.css` differs from `--color-<token>: <light>` declared once in
   * `block`, and `--color-<token>: <dark>` declared once in the dark scheme's `:root`, or not there
   * at all for a token with no dark value.
   */
  function tokenProblems(
    token: string,
    block: LightBlock,
    light: string,
    dark: string | undefined
  ): string[] {
    const name = `--color-${token}`;
    const problems: string[] = [];
    const lights = TOKEN_DECLARATIONS.filter(
      (one) => one.property === name && one.block !== "dark :root"
    );
    const darks = TOKEN_DECLARATIONS.filter(
      (one) => one.property === name && one.block === "dark :root"
    );
    const [first] = lights;
    if (first === undefined) {
      problems.push(`${name}: no light declaration, the table has ${light} in ${block}`);
    } else if (lights.length > 1) {
      problems.push(
        `${name}: declared ${lights.length} times (${lights.map((one) => `${one.value} in ${one.block}`).join(", ")}), the table has ${light} in ${block}`
      );
    } else if (first.block !== block || first.value !== light) {
      problems.push(
        `${name}: ${first.value} in ${first.block}, the table has ${light} in ${block}`
      );
    }
    if (dark === undefined) {
      if (darks.length > 0) {
        problems.push(
          `${name} (dark): ${darks.map(({ value }) => value).join(", ")}, the table has no dark value for it`
        );
      }
    } else if (darks.length !== 1 || darks[0]?.value !== dark) {
      const found = darks.length === 0 ? "missing" : darks.map(({ value }) => value).join(", ");
      problems.push(`${name} (dark): ${found}, the table has ${dark}`);
    }
    return problems;
  }
  return tokenProblems;
}

/** Resolve role aliases in each scheme before comparing a token with its expected swatch.
 *  An alias inherits its target's dark value without repeating its own declaration. */
export function swatchTokenProblemsIn(
  declarations: readonly ThemeTokenDeclaration[],
  swatches: readonly Swatch[]
) {
  const byName = new Map(swatches.map((swatch) => [swatch.name, swatch]));
  const hexOf = (swatch: Swatch): string =>
    `#${oklchToSrgb8(swatch.oklch)
      .map((byte) => byte.toString(16).padStart(2, "0"))
      .join("")}`;
  function resolve(token: string, scheme: "light" | "dark", seen = new Set<string>()): string {
    if (seen.has(token)) return `cyclic alias ${token}`;
    seen.add(token);
    const rows = declarations.filter((row) => row.property === `--color-${token}`);
    const dark = rows.find((row) => row.block === "dark :root");
    const row =
      scheme === "dark" && dark !== undefined
        ? dark
        : rows.find((one) => one.block !== "dark :root");
    if (row === undefined) {
      const swatch = byName.get(token);
      return swatch === undefined ? `unknown token ${token}` : hexOf(swatch);
    }
    const alias = /^var\(--color-([\w-]+)\)$/.exec(row.value);
    return alias === null
      ? (Bun.color(row.value, "hex") ?? row.value)
      : resolve(alias[1], scheme, seen);
  }
  return (token: string, block: LightBlock, light: string, dark = light): string[] => {
    const problems: string[] = [];
    const rows = declarations.filter((row) => row.property === `--color-${token}`);
    const lights = rows.filter((row) => row.block !== "dark :root");
    if (lights.length !== 1 || lights[0]?.block !== block)
      problems.push(`${token}: expected one light declaration in ${block}`);
    if (rows.filter((row) => row.block === "dark :root").length > 1)
      problems.push(`${token}: duplicate dark declarations`);
    for (const [scheme, name] of [
      ["light", light],
      ["dark", dark],
    ] as const) {
      const swatch = byName.get(name);
      const actual = resolve(token, scheme);
      if (swatch === undefined || actual !== hexOf(swatch))
        problems.push(`${token} (${scheme}): ${actual}, expected swatch ${name}`);
    }
    return problems;
  };
}

/** Every class string of each module, with its labelled function branches. */
export function exportClassStrings(
  modules: readonly (readonly [
    string,
    Readonly<Record<string, unknown>>,
    FunctionBranches | undefined,
  ])[]
): [path: string, classes: string][] {
  return modules.flatMap(([file, module, branches]) =>
    classStringsOf(module, branches).map(([path, value]): [string, string] => [
      `${file} › ${path}`,
      value,
    ])
  );
}
/** The swatch names of a `ColorPair`, or `undefined` for anything else. */
export function swatchNames(value: unknown): SwatchNames | undefined {
  if (typeof value !== "object" || value === null || !("light" in value) || !("dark" in value)) {
    return undefined;
  }
  const name = (swatch: unknown): unknown =>
    typeof swatch === "object" && swatch !== null && "name" in swatch ? swatch.name : undefined;
  const light = name(value.light);
  const dark = name(value.dark);
  return typeof light === "string" && typeof dark === "string" ? { dark, light } : undefined;
}
