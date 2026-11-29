import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import * as ts from "typescript";

// The dashboard parses nothing with a contracts schema, so its bundle carries no zod. Building the
// package's schemas was about half of the entry chunk's evaluation, ahead of the Evals tab's first
// paint: leaving them out took the built entry's import, timed in Node with happy-dom, from a
// median 154.9 ms to 75.0 ms, and its profile's time in zod from 59.3 ms to none
// (dispatch://INFRA-2918, T33). Rollup cannot drop one schema of a module it keeps (a chained
// `.optional()` is a call it cannot prove pure), but the package declares `"sideEffects": false`,
// so it leaves out each module none of whose exports the bundle reads. This holds the dashboard's
// reads to modules that import no zod: each value the dashboard and the proof editor (whose
// source vite.config.ts bundles) import from the package, followed through every value the module
// that defines it imports in turn.

const packages = join(import.meta.dir, "../../..");
const contracts = join(packages, "contracts");
const contractsSource = join(contracts, "src");
const trees = [join(packages, "dispatch/web/src"), join(packages, "proof-editor/src")];

/** A source the dashboard's build never bundles: a test, a test's helper or fixture. */
const notBundled = /(\.test\.tsx?$|\/__tests__\/|\/tests\/|fixture)/;

interface ContractsModule {
  importsZod: boolean;
  /** Each value name the module exports: declared here, or another module's name it passes on. */
  exports: Map<string, { file: string; name: string } | "here">;
  /** The modules whose every export it passes on (`export * from`). */
  passesOn: string[];
  /** Each value it imports from another module of the package. */
  imports: { file: string; name: string }[];
  /** The modules of the package it imports whole (`import * as`), which reads every export. */
  importsWhole: string[];
}

const contractsModules = new Map<string, ContractsModule>();

function relativeFile(from: string, specifier: string): string {
  const path = join(dirname(from), specifier);
  return path.endsWith(".ts") || path.endsWith(".json") ? path : `${path}.ts`;
}

function sourceOf(path: string): ts.SourceFile {
  return ts.createSourceFile(path, readFileSync(path, "utf8"), ts.ScriptTarget.Latest, true);
}

function isExported(statement: ts.Statement): boolean {
  return (
    ts.canHaveModifiers(statement) &&
    (ts.getModifiers(statement)?.some((m) => m.kind === ts.SyntaxKind.ExportKeyword) ?? false)
  );
}

function contractsModule(file: string): ContractsModule {
  const known = contractsModules.get(file);
  if (known !== undefined) return known;
  const parsed: ContractsModule = {
    importsZod: false,
    exports: new Map(),
    passesOn: [],
    imports: [],
    importsWhole: [],
  };
  contractsModules.set(file, parsed);
  const imported = new Map<string, { file: string; name: string }>();
  for (const statement of sourceOf(file).statements) {
    if (ts.isImportDeclaration(statement)) {
      const from = (statement.moduleSpecifier as ts.StringLiteral).text;
      const clause = statement.importClause;
      // `import "zod"` binds nothing, and still loads zod.
      if (clause === undefined) {
        if (from === "zod") parsed.importsZod = true;
        continue;
      }
      if (clause.isTypeOnly) continue;
      const named = clause.namedBindings;
      const whole = named !== undefined && ts.isNamespaceImport(named);
      const values =
        named !== undefined && ts.isNamedImports(named)
          ? named.elements.filter((element) => !element.isTypeOnly)
          : [];
      if (from === "zod" && (values.length > 0 || clause.name !== undefined || whole)) {
        parsed.importsZod = true;
      }
      if (!from.startsWith(".")) continue;
      if (whole) parsed.importsWhole.push(relativeFile(file, from));
      for (const element of values) {
        const one = {
          file: relativeFile(file, from),
          name: (element.propertyName ?? element.name).text,
        };
        imported.set(element.name.text, one);
        parsed.imports.push(one);
      }
    } else if (ts.isExportDeclaration(statement)) {
      if (statement.isTypeOnly) continue;
      const from =
        statement.moduleSpecifier === undefined
          ? undefined
          : relativeFile(file, (statement.moduleSpecifier as ts.StringLiteral).text);
      const clause = statement.exportClause;
      if (clause === undefined) {
        if (from !== undefined) parsed.passesOn.push(from);
        continue;
      }
      if (!ts.isNamedExports(clause)) continue;
      for (const element of clause.elements) {
        if (element.isTypeOnly) continue;
        const local = (element.propertyName ?? element.name).text;
        const passed =
          from === undefined ? (imported.get(local) ?? "here") : { file: from, name: local };
        parsed.exports.set(element.name.text, passed);
      }
    } else if (isExported(statement)) {
      if (ts.isVariableStatement(statement)) {
        for (const declaration of statement.declarationList.declarations) {
          if (ts.isIdentifier(declaration.name)) parsed.exports.set(declaration.name.text, "here");
        }
      } else if (
        (ts.isFunctionDeclaration(statement) || ts.isClassDeclaration(statement)) &&
        statement.name !== undefined
      ) {
        parsed.exports.set(statement.name.text, "here");
      }
    }
  }
  return parsed;
}

/** The module that declares the value `name` that `file` exports, or undefined for a type. */
function definingModule(file: string, name: string): string | undefined {
  const parsed = contractsModule(file);
  const exported = parsed.exports.get(name);
  if (exported === "here") return file;
  if (exported !== undefined) return definingModule(exported.file, exported.name);
  for (const next of parsed.passesOn) {
    const found = definingModule(next, name);
    if (found !== undefined) return found;
  }
  return undefined;
}

/** The modules whose values a namespace import of `file` reads: `file`, each module that declares
 *  a value it passes on by name, and, through each `export *`, every module that one passes on. */
function exportingModules(file: string, seen = new Set<string>()): string[] {
  if (seen.has(file)) return [];
  seen.add(file);
  const parsed = contractsModule(file);
  return [
    file,
    ...[...parsed.exports.values()].flatMap((exported) =>
      exported === "here" ? [] : [definingModule(exported.file, exported.name) ?? exported.file]
    ),
    ...parsed.passesOn.flatMap((next) => exportingModules(next, seen)),
  ];
}

/** Each chain of reads from the value `name` that `file` declares to a module of the package that
 *  imports zod, as the names it passes through, each with its module; none where no read reaches
 *  one. */
function zodChains(file: string, name: string): string[][] {
  const chains: string[][] = [];
  const seen = new Set<string>();
  const queue = [{ file, path: [`${name} (${relative(contractsSource, file)})`] }];
  for (let next = queue.shift(); next !== undefined; next = queue.shift()) {
    if (seen.has(next.file) || !next.file.endsWith(".ts")) continue;
    seen.add(next.file);
    const parsed = contractsModule(next.file);
    if (parsed.importsZod) {
      chains.push(next.path);
      continue;
    }
    for (const one of parsed.imports) {
      const defining = definingModule(one.file, one.name) ?? one.file;
      queue.push({
        file: defining,
        path: [...next.path, `${one.name} (${relative(contractsSource, defining)})`],
      });
    }
    for (const whole of parsed.importsWhole) {
      for (const exporting of exportingModules(whole)) {
        queue.push({
          file: exporting,
          path: [...next.path, `* (${relative(contractsSource, exporting)})`],
        });
      }
    }
  }
  return chains;
}

/** The source file each specifier of the package resolves to, from its `exports` map. */
const subpathFiles = new Map(
  Object.entries(
    JSON.parse(readFileSync(join(contracts, "package.json"), "utf8")).exports as Record<
      string,
      { types: string }
    >
  ).map(([subpath, target]) => [
    subpath === "." ? "@legion/contracts" : `@legion/contracts/${subpath.slice(2)}`,
    join(contracts, target.types),
  ])
);

/** Each value of the package a bundled source reads: who reads it, and which module declares it. */
function dashboardReads(): { reader: string; name: string; file: string }[] {
  const reads: { reader: string; name: string; file: string }[] = [];
  for (const tree of trees) {
    for (const entry of readdirSync(tree, { recursive: true, encoding: "utf8" })) {
      const path = join(tree, entry);
      if (!/\.tsx?$/.test(path) || notBundled.test(path)) continue;
      for (const statement of sourceOf(path).statements) {
        if (!ts.isImportDeclaration(statement)) continue;
        const from = (statement.moduleSpecifier as ts.StringLiteral).text;
        if (from !== "@legion/contracts" && !from.startsWith("@legion/contracts/")) continue;
        const clause = statement.importClause;
        if (clause === undefined || clause.isTypeOnly) continue;
        const file = subpathFiles.get(from);
        const reader = relative(packages, path);
        if (file === undefined) throw new Error(`${reader} imports ${from}, which no export names`);
        const named = clause.namedBindings;
        if (named !== undefined && ts.isNamespaceImport(named)) {
          reads.push({ reader, name: `* as ${named.name.text}`, file });
          continue;
        }
        for (const element of named !== undefined && ts.isNamedImports(named)
          ? named.elements
          : []) {
          if (element.isTypeOnly) continue;
          const name = (element.propertyName ?? element.name).text;
          const defining = definingModule(file, name);
          if (defining !== undefined) reads.push({ reader, name, file: defining });
        }
      }
    }
  }
  return reads;
}

test("the dashboard reads no value of a contracts module that imports zod", () => {
  // The walk reads the package's zod imports as written, so it finds a module that builds schemas.
  expect(contractsModule(join(contractsSource, "dispatch-api-core.ts")).importsZod).toBe(true);
  const reads = dashboardReads();
  expect(reads.length).toBeGreaterThan(0);
  const refused: string[] = [];
  for (const read of reads) {
    if (read.name.startsWith("* as ")) {
      refused.push(`${read.reader} imports ${read.name}, which keeps every module of the package`);
      continue;
    }
    for (const chain of zodChains(read.file, read.name)) {
      refused.push(`${read.reader} reads ${chain.join(", which reads ")}, which imports zod`);
    }
  }
  expect(refused).toEqual([]);
});

describe("the walk of a module's imports", () => {
  const fixtures = temporaryDirectory("contracts-without-zod-");

  /** Writes `text` as the fixture module `name`, and returns its path. */
  function fixture(name: string, text: string): string {
    const path = join(fixtures, name);
    writeFileSync(path, text);
    return path;
  }

  test("a namespace or a bare import of zod is an import of zod", () => {
    const namespace = fixture("namespace.ts", 'import * as z from "zod";\nexport const a = z;\n');
    const bare = fixture("bare.ts", 'import "zod";\nexport const b = 1;\n');
    const typed = fixture("typed.ts", 'import type { z } from "zod";\nexport const c = 1;\n');
    expect(contractsModule(namespace).importsZod).toBe(true);
    expect(contractsModule(bare).importsZod).toBe(true);
    expect(contractsModule(typed).importsZod).toBe(false);
  });

  test("a namespace import of a module reads every value it exports or passes on", () => {
    fixture("schemas.ts", 'import { z } from "zod";\nexport const schema = z.string();\n');
    fixture("passes.ts", 'export * from "./schemas";\n');
    const whole = fixture("whole.ts", 'import * as m from "./passes";\nexport const d = m;\n');
    const chains = zodChains(whole, "d");
    expect(chains).toHaveLength(1);
    expect(chains[0]?.at(-1)).toEndWith("schemas.ts)");
  });
});
