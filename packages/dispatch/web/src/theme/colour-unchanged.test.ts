import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { ruleDeclarations, topLevelBlocks, withoutComments } from "@legion/design/checks";
import baseline from "./fixtures/colours-main.json";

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

const fixtures = new URL("./fixtures/", import.meta.url);
const built = process.env.DISPATCH_BUILT_COLOUR_CSS;
const css = built
  ? readFileSync(built, "utf8")
  : ["built-theme-light.css", "built-theme-dark.css"]
      .map((file) => readFileSync(new URL(file, fixtures), "utf8"))
      .join("\n");
type Colours = Readonly<Record<string, readonly string[]>>;
const frozen: Colours = baseline.values;
const fallback: Colours = baseline.fallback;
const modernValues = declarations(css, true);
const fallbackValues = declarations(css, false);

for (const [index, scheme] of (["light", "dark"] as const).entries()) {
  test(`the built ${scheme} theme keeps every Header colour and package role`, () => {
    const names = Object.keys(frozen);
    expect(names).toHaveLength(284);
    const differences: string[] = [];
    for (const [mode, values, expectedOverrides] of [
      ["modern", modernValues, {}],
      ["fallback", fallbackValues, fallback],
    ] as const) {
      const current = values[index];
      if (!current) throw new Error(`missing scheme ${scheme}`);
      expect(current.size).toBeGreaterThanOrEqual(names.length);
      const overrides: Colours = expectedOverrides;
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
    }
    expect(differences).toEqual([]);
  });
}
