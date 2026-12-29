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
const PALETTE_SCOPE = ["[data-palette=page]", "[data-palette=page]>:not([data-palette=page])"];

function setsThePalette(path: readonly string[]): boolean {
  const [rule = "", ...inner] = path.map((prelude) => prelude.replace(/[\s"]/g, ""));
  return inner.length === 0 && PALETTE_SCOPE.includes(rule);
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
      readsAsTheme(at) || setsThePalette(at)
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
const differences = strayColours(withoutComments(css));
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
if (differences.length > 0) {
  console.error(differences.join("\n"));
  process.exitCode = 1;
}
