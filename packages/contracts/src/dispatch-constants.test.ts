import { expect, test } from "bun:test";
import { readFileSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import ts from "typescript";

/**
 * `dispatch-constants.ts` is the module the Dispatch dashboard imports its plain values from
 * without loading zod. One value import of a module that builds a schema, or of a module that
 * imports one, brings zod back into the browser's first download, and nothing else would say so:
 * every import still compiles and every value still reads the same. So this test follows the
 * module's value imports, module by module, and fails naming each chain that ends at `zod`. A
 * type-only import or re-export is erased by the build and loads nothing, so it is not followed.
 */

const ZOD = /^zod(\/|$)/u;

/** The specifier of each import and re-export of `text` that loads its module when `text` runs:
 *  all of them but `import type`, `export type`, and an import or re-export whose every
 *  specifier is a type. */
function valueSpecifiers(fileName: string, text: string): string[] {
  const source = ts.createSourceFile(fileName, text, ts.ScriptTarget.Latest);
  const specifiers: string[] = [];
  for (const statement of source.statements) {
    if (ts.isImportDeclaration(statement)) {
      const clause = statement.importClause;
      const named = clause?.namedBindings;
      if (clause?.isTypeOnly) continue;
      if (clause?.name === undefined && named !== undefined && ts.isNamedImports(named)) {
        if (named.elements.length > 0 && named.elements.every((element) => element.isTypeOnly)) {
          continue;
        }
      }
    } else if (ts.isExportDeclaration(statement)) {
      const named = statement.exportClause;
      if (statement.isTypeOnly) continue;
      if (named !== undefined && ts.isNamedExports(named)) {
        if (named.elements.length > 0 && named.elements.every((element) => element.isTypeOnly)) {
          continue;
        }
      }
    } else {
      continue;
    }
    const specifier = statement.moduleSpecifier;
    if (specifier !== undefined && ts.isStringLiteral(specifier)) specifiers.push(specifier.text);
  }
  return specifiers;
}

/** The file a relative specifier of `from` names, as the bundler resolves it. */
function resolveModule(from: string, specifier: string): string {
  const path = resolve(dirname(from), specifier);
  const file = [path, `${path}.ts`, `${path}.tsx`, join(path, "index.ts")].find(
    (candidate) => statSync(candidate, { throwIfNoEntry: false })?.isFile() === true
  );
  if (file === undefined) {
    throw new Error(`${relative(import.meta.dir, from)} imports ${specifier}, which names no file`);
  }
  return file;
}

/** Each chain of value imports from `entry` that the walk cannot clear, through the first path
 *  it reaches each module by: one that ends at `zod`, as `a.ts -> b.ts -> zod`, or at any other
 *  package, as `a.ts -> pkg (not followed)`. Only relative imports are followed, and a package
 *  the walk does not read may load zod, as `@legion/contracts` does. `read` gives a module's
 *  text, so a row can walk text of its own. */
function zodChains(
  entry: string,
  read: (file: string) => string = (file) => readFileSync(file, "utf8")
): string[] {
  const seen = new Set<string>();
  const chains: string[] = [];
  const visit = (file: string, ancestors: readonly string[]): void => {
    if (seen.has(file)) return;
    seen.add(file);
    if (!/\.tsx?$/u.test(file)) return;
    const chain = [...ancestors, relative(import.meta.dir, file)];
    for (const specifier of valueSpecifiers(file, read(file))) {
      if (ZOD.test(specifier)) {
        chains.push([...chain, specifier].join(" -> "));
      } else if (specifier.startsWith("./") || specifier.startsWith("../")) {
        visit(resolveModule(file, specifier), chain);
      } else {
        chains.push(`${[...chain, specifier].join(" -> ")} (not followed)`);
      }
    }
  };
  visit(entry, []);
  return chains;
}

test("dispatch-constants.ts reaches no zod through its value imports", () => {
  expect(zodChains(join(import.meta.dir, "dispatch-constants.ts"))).toEqual([]);
});

test("the walk names the chain to zod of a module that builds a schema", () => {
  expect(zodChains(join(import.meta.dir, "dispatch-api-core.ts"))).toContain(
    "dispatch-api-core.ts -> zod"
  );
});

test("the walk names a value import of a package, which it does not follow", () => {
  const text = [
    'import type { DispatchEventType } from "@legion/contracts";',
    'import { DISPATCH_EVENT_TYPES } from "@legion/contracts";',
  ].join("\n");
  expect(zodChains(join(import.meta.dir, "probe.ts"), () => text)).toEqual([
    "probe.ts -> @legion/contracts (not followed)",
  ]);
});

test("a type-only import or re-export loads nothing, and every other one loads its module", () => {
  const text = [
    'import type { A } from "./import-type";',
    'import { type B, type C } from "./every-import-specifier-a-type";',
    'export type { D } from "./export-type";',
    'export { type E } from "./every-export-specifier-a-type";',
    'import { F, type G } from "./one-value";',
    'import H from "./default";',
    'import * as I from "./namespace";',
    'import "./side-effect";',
    'export * from "./star";',
    'export { J } from "./re-export";',
    'import { z } from "zod/v4";',
  ].join("\n");
  expect(valueSpecifiers("probe.ts", text)).toEqual([
    "./one-value",
    "./default",
    "./namespace",
    "./side-effect",
    "./star",
    "./re-export",
    "zod/v4",
  ]);
});
