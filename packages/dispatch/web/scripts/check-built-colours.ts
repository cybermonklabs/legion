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
type Palette = Readonly<Record<string, string>>;
const PAGE_PALETTE: Palette = {
  accent: "page-ink",
  "attention-text": "page-waiting-text",
  "attention-tint": "page-waiting-tint",
  "badge-danger-ink": "page-paper",
  "badge-danger-raised": "page-failed",
  bg: "page-paper",
  border: "page-line",
  "border-choice": "page-quiet",
  "border-strong": "page-hair",
  danger: "page-failed",
  disclosure: "page-quiet",
  "empty-state": "page-quiet",
  "ink-muted-strong": "page-muted",
  link: "page-ink",
  "on-primary": "page-paper",
  primary: "page-ink",
  success: "page-passed",
  surface: "page-paper",
  "surface-hover": "page-mark",
  "surface-muted-strong": "page-mark",
  "surface-recessed": "page-paper",
  text: "page-ink",
  "text-disabled": "page-quiet",
  "text-muted": "page-muted",
  "warning-line": "page-waiting",
};
const RAIL_PALETTE: Palette = {
  accent: "rail-accent",
  bg: "rail",
  border: "rail-raised",
  "border-choice": "rail-ink-muted",
  "border-strong": "rail-raised",
  danger: "rail-danger",
  disclosure: "rail-ink-secondary",
  "empty-state": "rail-ink-muted",
  link: "rail-accent",
  "link-hover": "rail-accent-hover",
  "on-primary": "rail",
  primary: "rail-badge",
  surface: "rail",
  "surface-hover": "rail-raised",
  "surface-recessed": "rail",
  text: "rail-ink",
  "text-disabled": "rail-ink-muted",
  "text-muted": "rail-ink-secondary",
};
const ICON_RAIL_PALETTE: Palette = {
  accent: "icon-rail-accent",
  bg: "icon-rail",
  border: "icon-rail-active",
  "border-choice": "icon-rail-text",
  "border-strong": "icon-rail-active",
  danger: "rail-danger",
  disclosure: "icon-rail-text",
  "empty-state": "icon-rail-text",
  link: "icon-rail-accent",
  "on-primary": "icon-rail",
  primary: "icon-rail-accent",
  surface: "icon-rail",
  "surface-hover": "icon-rail-active",
  "surface-recessed": "icon-rail",
  text: "icon-rail-text",
  "text-disabled": "icon-rail-text",
  "text-muted": "icon-rail-text",
};
const LIST_ROW_PALETTE: Palette = {
  "block-meta-ink": "ink-muted-strong",
  "ink-muted": "ink-muted-strong",
};
const POINTED_ROW_PALETTE: Palette = { "surface-hover": "surface-muted-strong" };
const OPEN_IN_ROW_PALETTE: Palette = { "ink-muted": "ink-muted", "surface-hover": "surface-hover" };
const CHIP_IN_ROW_PALETTE: Palette = { "surface-hover": "surface-hover" };
const APP_ROLES = "the app's colours, kept for the parts inside the page";
type Expect = (role: string, colour: string) => readonly [property: string, value: string];
const ownColour: Expect = (role, colour) => [`--color-${role}`, `var(--color-${colour})`];
const appColour: Expect = (role) => [`--color-${role}`, `var(--app-${role})`];
const PALETTE_RULES: Readonly<Record<string, readonly [palette: Palette, expect: Expect]>> = {
  "[data-palette=page]": [PAGE_PALETTE, ownColour],
  "[data-palette=page]>:not([data-palette=page])": [PAGE_PALETTE, appColour],
  "[data-palette=rail]": [RAIL_PALETTE, ownColour],
  "[data-palette=icon-rail]": [ICON_RAIL_PALETTE, ownColour],
  "[data-list-row]": [LIST_ROW_PALETTE, ownColour],
  "@media(hover:hover){[data-list-row]:hover": [POINTED_ROW_PALETTE, ownColour],
  "[data-list-row][role=listbox]": [OPEN_IN_ROW_PALETTE, appColour],
  "[data-list-row][data-chip]:not([data-palette])": [CHIP_IN_ROW_PALETTE, appColour],
  [APP_ROLES]: [
    { ...PAGE_PALETTE, ...OPEN_IN_ROW_PALETTE },
    (role) => [`--app-${role}`, `var(--color-${role})`],
  ],
};

function paletteRule(path: readonly string[]): string | undefined {
  const rule = path.map((prelude) => prelude.replace(/[\s"]/g, "")).join("{");
  return rule in PALETTE_RULES ? rule : undefined;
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
  return Object.entries(PALETTE_RULES).flatMap(([rule, [palette, expect]]) => {
    const values = declared.get(rule) ?? new Map<string, string>();
    const expected = new Map(Object.entries(palette).map(([role, colour]) => expect(role, colour)));
    return [...new Set([...expected.keys(), ...values.keys()])]
      .filter((property) => values.get(property) !== expected.get(property))
      .map(
        (property) =>
          `${rule} ${property}: expected ${expected.get(property) ?? "nothing"}, got ${values.get(property) ?? "nothing"}`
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
if (names.length !== 196)
  throw new Error(`Expected 196 preserved colour roles, got ${names.length}`);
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
  console.log(`the new issue page: ${Object.keys(PAGE_PALETTE).length} of its own roles match`);
  console.log(`the navigation column: ${Object.keys(RAIL_PALETTE).length} of its own roles match`);
  console.log(`the icon rail: ${Object.keys(ICON_RAIL_PALETTE).length} of its own roles match`);
  console.log("a list's row: its quiet inks and its hover ground match");
} else {
  console.error(differences.join("\n"));
  process.exitCode = 1;
}
