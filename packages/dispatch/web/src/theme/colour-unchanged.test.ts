import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { ruleDeclarations, topLevelBlocks, withoutComments } from "./css-source";
import baseline from "./fixtures/colours-main.json";

function declarations(css: string): [light: Map<string, string>, dark: Map<string, string>] {
  const light = new Map<string, string>();
  const overrides = new Map<string, string>();
  function readRoots(body: string, values: Map<string, string>) {
    for (const rule of topLevelBlocks(body)) {
      const selector = rule.prelude.replace(/\s/g, "");
      if (rule.prelude.startsWith("@supports (color:")) readRoots(rule.body, values);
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
  path: readonly string[] = []
): string {
  if (path.includes(name)) throw new Error(`cyclic reference: ${[...path, name].join(" -> ")}`);
  const value = values.get(name);
  if (!value) throw new Error(`missing ${name}`);
  return value.replace(/var\((--[\w-]+)\)/g, (_, ref: string) =>
    resolve(values, ref, [...path, name])
  );
}

const fixtures = new URL("./fixtures/", import.meta.url);
const built = process.env.DISPATCH_BUILT_COLOUR_CSS;
const css = built
  ? readFileSync(built, "utf8")
  : ["built-theme-light.css", "built-theme-dark.css"]
      .map((file) => readFileSync(new URL(file, fixtures), "utf8"))
      .join("\n");
const values = declarations(css);

for (const [index, scheme] of ["light", "dark"].entries()) {
  test(`the built ${scheme} theme keeps every main colour`, () => {
    const current = values[index];
    if (!current) throw new Error(`missing scheme ${scheme}`);
    const differences: string[] = [];
    expect(Object.keys(baseline)).toHaveLength(254);
    for (const name of new Set([...Object.keys(baseline), ...current.keys()])) {
      const expected = (baseline as Record<string, readonly string[]>)[name]?.[index];
      try {
        const actual = resolve(current, name);
        if (expected !== undefined && actual !== expected) {
          differences.push(`${scheme} ${name}: expected ${expected}, got ${actual}`);
        }
      } catch (error) {
        differences.push(`${scheme} ${name}: ${String(error)}`);
      }
    }
    expect(differences).toEqual([]);
  });
}
