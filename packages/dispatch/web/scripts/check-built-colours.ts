import { readFileSync } from "node:fs";
import { join } from "node:path";
import { linkedStylesheets } from "../../../design/checks/built-css-tokens";
import {
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "../../../design/checks/css-source";
import baseline from "../src/theme/fixtures/colours-main.json";

function declarations(
  css: string,
  modern: boolean
): [light: Map<string, string>, dark: Map<string, string>] {
  const light = new Map<string, string>();
  const overrides = new Map<string, string>();
  function readRoots(body: string, values: Map<string, string>) {
    for (const rule of topLevelBlocks(body)) {
      const selector = rule.prelude.replace(/\s/g, "");
      if (modern && selector.startsWith("@supports(color:color-mix(")) {
        readRoots(rule.body, values);
      }
      if (selector !== ":root" && selector !== ":root,:host") continue;
      for (const { property, value } of ruleDeclarations(rule.body)) {
        if (property.startsWith("--color-")) values.set(property, value);
      }
    }
  }
  for (const block of topLevelBlocks(withoutComments(css))) {
    if (block.prelude === "@layer theme") readRoots(block.body, light);
    if (block.prelude.replace(/\s/g, "") === "@media(prefers-color-scheme:dark)") {
      readRoots(block.body, overrides);
    }
  }
  return [light, new Map([...light, ...overrides])];
}

const ROOT = /^(:root|:root,:host)$/;
const PAGE_PALETTE: Readonly<Record<string, string>> = {
  accent: "page-ink",
  bg: "page-paper",
  border: "page-line",
  "border-choice": "page-quiet",
  "border-strong": "page-hair",
  danger: "page-failed",
  "empty-state": "page-quiet",
  link: "page-ink",
  "on-primary": "page-paper",
  primary: "page-ink",
  success: "page-passed",
  surface: "page-paper",
  "surface-hover": "page-mark",
  "surface-recessed": "page-paper",
  text: "page-ink",
  "text-disabled": "page-quiet",
  "text-muted": "page-muted",
};
const DECISION_PALETTE: Readonly<Record<string, string>> = {
  "border-strong": "page-decision",
  "on-primary": "page-paper",
  primary: "page-decision",
  surface: "page-paper",
  "surface-hover": "page-mark",
  text: "page-decision",
};
const APP_ROLES = "the app's colours, kept for the parts inside the page";

function expected(
  palette: Readonly<Record<string, string>>,
  declaration: (role: string, colour: string) => readonly [property: string, value: string]
): ReadonlyMap<string, string> {
  return new Map(Object.entries(palette).map(([role, colour]) => declaration(role, colour)));
}

const PALETTE_RULES: Readonly<Record<string, ReadonlyMap<string, string>>> = {
  "[data-palette=page]": expected(PAGE_PALETTE, (role, colour) => [
    `--color-${role}`,
    `var(--color-${colour})`,
  ]),
  "[data-palette=page-decision]": expected(DECISION_PALETTE, (role, colour) => [
    `--color-${role}`,
    `var(--color-${colour})`,
  ]),
  "[data-palette=page]>:not([data-palette=page])": expected(PAGE_PALETTE, (role) => [
    `--color-${role}`,
    `var(--app-${role})`,
  ]),
  [APP_ROLES]: expected(PAGE_PALETTE, (role) => [`--app-${role}`, `var(--color-${role})`]),
};

function paletteRule(path: readonly string[]): string | undefined {
  const [rule = "", ...inner] = path.map((prelude) => prelude.replace(/[\s"]/g, ""));
  return inner.length === 0 && rule in PALETTE_RULES ? rule : undefined;
}

function paletteDifferences(css: string): string[] {
  const declared = new Map<string, Map<string, string>>();
  function note(rule: string, property: string, value: string) {
    const values = declared.get(rule) ?? new Map<string, string>();
    if (values.has(property)) values.set(property, `${values.get(property)}, then ${value}`);
    else values.set(property, value);
    declared.set(rule, values);
  }
  function read(body: string, path: readonly string[]) {
    for (const block of topLevelBlocks(body)) {
      const at = [...path, block.prelude];
      const rule = paletteRule(at);
      for (const { property, value } of ruleDeclarations(block.body)) {
        if (property.startsWith("--app-")) note(APP_ROLES, property, value);
        if (rule && property.startsWith("--color-")) note(rule, property, value);
      }
      if (topLevelBlocks(block.body).length > 0) read(block.body, at);
    }
  }
  read(css, []);
  return Object.entries(PALETTE_RULES).flatMap(([rule, wanted]) => {
    const values = declared.get(rule) ?? new Map<string, string>();
    return [...new Set([...wanted.keys(), ...values.keys()])]
      .filter((property) => values.get(property) !== wanted.get(property))
      .map(
        (property) =>
          `${rule} ${property}: expected ${wanted.get(property) ?? "nothing"}, got ${values.get(property) ?? "nothing"}`
      );
  });
}

function readsAsTheme(path: readonly string[]): boolean {
  const [outer, ...inner] = path.map((prelude) => prelude.replace(/\s/g, ""));
  if (outer === "@media(prefers-color-scheme:dark)") {
    return inner.length === 1 && inner[0] === ":root";
  }
  if (outer !== "@layertheme") return false;
  const rules = inner[0]?.startsWith("@supports(color:color-mix(") ? inner.slice(1) : inner;
  return rules.length === 1 && ROOT.test(rules[0] ?? "");
}

function strayColours(css: string, path: readonly string[] = []): string[] {
  return topLevelBlocks(css).flatMap(({ body, prelude }) => {
    const at = [...path, prelude];
    const direct = topLevelBlocks(body).reduce(
      (rest, nested) => rest.replace(`{${nested.body}}`, ";"),
      body
    );
    const own =
      readsAsTheme(at) || paletteRule(at)
        ? []
        : ruleDeclarations(direct)
            .filter(({ property }) => property.startsWith("--color-"))
            .map(({ property }) => `${property}: declared in ${at.join(" > ")}, outside the theme`);
    return [...own, ...strayColours(body, at)];
  });
}

function resolve(
  values: ReadonlyMap<string, string>,
  name: string,
  scheme: number,
  path: readonly string[] = []
): string {
  if (path.includes(name)) throw new Error(`cyclic reference: ${[...path, name].join(" -> ")}`);
  const value = values.get(name);
  if (!value) throw new Error(`missing ${name}`);
  const expanded = value.replace(/var\((--[\w-]+)\)/g, (_, ref: string) =>
    resolve(values, ref, scheme, [...path, name])
  );
  const pair = /^light-dark\(([^,]+),([^,]+)\)$/.exec(expanded);
  return pair?.[scheme + 1]?.trim() ?? expanded;
}

const dist = process.argv[2];
if (!dist) throw new Error("Pass the production Dispatch web/dist directory");
const buildSite = "https://dispatch.invalid";
const stylesheets = linkedStylesheets(readFileSync(join(dist, "index.html"), "utf8"));
if (stylesheets.length === 0) throw new Error("The production index links no stylesheet");
const css = stylesheets
  .map((href) => {
    const url = new URL(href, buildSite);
    if (url.origin !== buildSite) throw new Error(`Expected a local built stylesheet: ${href}`);
    return readFileSync(join(dist, url.pathname.slice(1)), "utf8");
  })
  .join("\n");
type Colours = Readonly<Record<string, readonly string[]>>;
const frozen: Colours = baseline.values;
const fallback: Colours = baseline.fallback;
const modernValues = declarations(css, true);
const fallbackValues = declarations(css, false);

const names = Object.keys(frozen);
if (names.length !== 200)
  throw new Error(`Expected 200 preserved colour roles, got ${names.length}`);
const differences = [
  ...strayColours(withoutComments(css)),
  ...paletteDifferences(withoutComments(css)),
];
for (const [index, scheme] of (["light", "dark"] as const).entries()) {
  for (const [mode, values, expectedOverrides] of [
    ["modern", modernValues, {}],
    ["fallback", fallbackValues, fallback],
  ] as const) {
    const current = values[index];
    if (!current) throw new Error(`Missing scheme ${scheme}`);
    const overrides: Colours = expectedOverrides;
    const before = differences.length;
    for (const name of new Set([...names, ...current.keys()])) {
      const expected = (overrides[name] ?? frozen[name])?.[index];
      if (frozen[name] !== undefined && expected === undefined) {
        differences.push(`${scheme} ${name} (${mode}): missing frozen value`);
        continue;
      }
      try {
        const actual = resolve(current, name, index);
        if (expected !== undefined && actual !== expected) {
          differences.push(`${scheme} ${name} (${mode}): expected ${expected}, got ${actual}`);
        }
      } catch (error) {
        differences.push(`${scheme} ${name} (${mode}): ${String(error)}`);
      }
    }
    if (differences.length === before) {
      console.log(`emitted ${scheme} (${mode}): ${names.length} preserved colour roles match`);
    }
  }
}
if (differences.length === 0) {
  console.log(
    `the new issue page: ${Object.keys(PAGE_PALETTE).length} of its own roles match, and ${Object.keys(DECISION_PALETTE).length} of a decision`
  );
} else {
  console.error(differences.join("\n"));
  process.exitCode = 1;
}
