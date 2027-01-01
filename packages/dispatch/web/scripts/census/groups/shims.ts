// The census group `shims`: each tracked TypeScript file of packages/dispatch and
// packages/proof-editor whose every statement forwards another module, other than an entry file
// that a package's `exports` map names. A re-export-only file adds a path to a module without a
// module, so an importer imports the module that declares the name instead.
//
// A file is re-export-only when it has at least one statement and each statement is one of:
// `export { … } from`, `export type { … } from`, `export * from`, `export * as <name> from`,
// `export import <name> = require("…")`, `export = require("…")`, `module.exports = require("…")`,
// `module.exports.<name> = require("…")` and `exports.<name> = require("…")`. An entry file is one
// that a non-null string target with no `*` names, under a key with no `*`, directly, in a
// condition object at any depth or in a fallback array. The group reads no subpath pattern: a key
// or target with `*` is a hit that names the package.json and the key.
//
// A chunk facade is no hit either: a file that a production file of its package loads with a
// dynamic `import()`, and that no production file imports statically (an import, export-from or
// import-equals statement, or a require() call). Importers are the TypeScript and JavaScript files,
// and a relative name resolves to one file in TypeScript's order. A facade groups modules into one
// lazily loaded chunk of the web build, so deleting it changes what the build emits. A test's
// static import does not keep a file from being a facade.
//
// One named file passes with its owner (INFRA-7727 v28 R8): web/src/api/types.ts, owner
// INFRA-7737, while INFRA-7737's parts move its importers to @legion/contracts. The pass fails the
// run when that path does not exist, so INFRA-7737's last part, which deletes the file, removes it.
import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import ts from "typescript";
import { PACKAGES, TEST_FILE, trackedFiles } from "../../tree-files";
import type { CensusGroup, CensusHit } from "../census";

const TYPESCRIPT_FILE = /\.(?:ts|tsx|mts|cts)$/;
// The files that can import a module: TypeScript and JavaScript.
const SCRIPT_FILE = /\.(?:ts|tsx|mts|cts|js|jsx|mjs|cjs)$/;
// The files TypeScript tries for a relative name, in its order: a JavaScript extension maps to its
// TypeScript sources first, then the name with each extension, then the directory's index file.
const EXTENSION_SOURCES: Record<string, string[]> = {
  ".js": [".ts", ".tsx", ".d.ts", ".js", ".jsx"],
  ".jsx": [".tsx", ".d.ts", ".jsx"],
  ".mjs": [".mts", ".d.mts", ".mjs"],
  ".cjs": [".cts", ".d.cts", ".cjs"],
};
const NAME_SUFFIXES = [".ts", ".tsx", ".d.ts", ".js", ".jsx"];
const OWNED_PASS = { path: "packages/dispatch/web/src/api/types.ts", owner: "INFRA-7737" };

function isRequire(expression: ts.Expression): boolean {
  if (!ts.isCallExpression(expression) || expression.questionDotToken || expression.typeArguments) {
    return false;
  }
  const [argument] = expression.arguments;
  return (
    ts.isIdentifier(expression.expression) &&
    expression.expression.text === "require" &&
    expression.arguments.length === 1 &&
    argument !== undefined &&
    ts.isStringLiteral(argument)
  );
}

function isModuleExports(expression: ts.Expression): boolean {
  return (
    ts.isPropertyAccessExpression(expression) &&
    !expression.questionDotToken &&
    ts.isIdentifier(expression.expression) &&
    expression.expression.text === "module" &&
    expression.name.text === "exports"
  );
}

function isCommonJsExport(left: ts.Expression): boolean {
  if (!ts.isPropertyAccessExpression(left) || left.questionDotToken) return false;
  return (
    isModuleExports(left) ||
    isModuleExports(left.expression) ||
    (ts.isIdentifier(left.expression) && left.expression.text === "exports")
  );
}

export function isReExport(statement: ts.Statement): boolean {
  if (ts.isExportDeclaration(statement)) {
    return (
      statement.moduleSpecifier !== undefined &&
      ts.isStringLiteral(statement.moduleSpecifier) &&
      (!statement.isTypeOnly ||
        (statement.exportClause !== undefined && ts.isNamedExports(statement.exportClause)))
    );
  }
  if (ts.isImportEqualsDeclaration(statement)) {
    const { moduleReference } = statement;
    return (
      !statement.isTypeOnly &&
      statement.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.ExportKeyword) ===
        true &&
      ts.isExternalModuleReference(moduleReference) &&
      ts.isStringLiteral(moduleReference.expression)
    );
  }
  if (ts.isExportAssignment(statement)) {
    return statement.isExportEquals === true && isRequire(statement.expression);
  }
  if (!ts.isExpressionStatement(statement) || !ts.isBinaryExpression(statement.expression)) {
    return false;
  }
  const { left, operatorToken, right } = statement.expression;
  return (
    operatorToken.kind === ts.SyntaxKind.EqualsToken && isCommonJsExport(left) && isRequire(right)
  );
}

// The text of a module name written as a string or a template with no substitution.
function moduleName(node: ts.Node | undefined): string | undefined {
  return node !== undefined && ts.isStringLiteralLike(node) ? node.text : undefined;
}

// The module names that source imports statically: each import, export-from and import-equals
// statement, and each require("…") call.
function staticImports(source: ts.SourceFile): string[] {
  const names: string[] = [];
  for (const statement of source.statements) {
    let name: string | undefined;
    if (ts.isImportDeclaration(statement) || ts.isExportDeclaration(statement)) {
      name = moduleName(statement.moduleSpecifier);
    } else if (
      ts.isImportEqualsDeclaration(statement) &&
      ts.isExternalModuleReference(statement.moduleReference)
    ) {
      name = moduleName(statement.moduleReference.expression);
    }
    if (name !== undefined) names.push(name);
  }
  const visit = (node: ts.Node): void => {
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "require" &&
      node.arguments.length === 1
    ) {
      const name = moduleName(node.arguments[0]);
      if (name !== undefined) names.push(name);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return names;
}

// The module names that source loads with `import("…")`.
function dynamicImports(source: ts.SourceFile): string[] {
  const names: string[] = [];
  const visit = (node: ts.Node): void => {
    if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) {
      const name = moduleName(node.arguments[0]);
      if (name !== undefined) names.push(name);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return names;
}

// The tracked file that the relative module name written in the file at from resolves to, tried in
// TypeScript's order, or undefined for a bare name or a name that resolves to no tracked file.
function resolveRelative(
  from: string,
  name: string,
  tracked: ReadonlySet<string>
): string | undefined {
  if (!name.startsWith(".")) return undefined;
  const written = posix.join(posix.dirname(from), name).replace(/\/$/, "");
  const extension = posix.extname(written);
  const stem = written.slice(0, written.length - extension.length);
  const candidates = [
    ...(EXTENSION_SOURCES[extension]?.map((suffix) => `${stem}${suffix}`) ?? []),
    ...(TYPESCRIPT_FILE.test(written) ? [written] : []),
    ...NAME_SUFFIXES.map((suffix) => `${written}${suffix}`),
    ...NAME_SUFFIXES.map((suffix) => `${written}/index${suffix}`),
  ];
  return candidates.find((candidate) => tracked.has(candidate));
}

const packageOf = (path: string): string | undefined =>
  PACKAGES.find((root) => path.startsWith(`${root}/`));

// The entry files that the exports map of the manifest at path names, and each key that holds or
// leads to a pattern.
function readExports(exports: unknown, manifest: string, entries: Set<string>): Set<string> {
  const directory = posix.dirname(manifest);
  const patterns = new Set<string>();
  function visit(target: unknown, key: string): void {
    if (key.includes("*")) {
      patterns.add(key);
    } else if (typeof target === "string") {
      if (target.includes("*")) patterns.add(key);
      else entries.add(posix.join(directory, target));
    } else if (Array.isArray(target)) {
      for (const fallback of target) visit(fallback, key);
    } else if (target !== null && typeof target === "object") {
      for (const [condition, value] of Object.entries(target)) {
        if (condition.includes("*")) patterns.add(condition);
        else visit(value, key);
      }
    }
  }
  if (exports !== null && typeof exports === "object" && !Array.isArray(exports)) {
    for (const [key, target] of Object.entries(exports)) visit(target, key);
  } else if (exports !== undefined) {
    visit(exports, ".");
  }
  return patterns;
}

export default {
  name: "shims",
  async run(repoRoot) {
    const paths = await trackedFiles(repoRoot, PACKAGES);
    const entries = new Set<string>();
    const hits: CensusHit[] = [];
    for (const path of paths) {
      if (!path.endsWith("/package.json") || path.includes("/node_modules/")) continue;
      const manifest: { exports?: unknown } = JSON.parse(
        readFileSync(join(repoRoot, path), "utf8")
      );
      for (const key of readExports(manifest.exports, path, entries)) {
        hits.push({
          path,
          detail: `the exports map holds the pattern key ${JSON.stringify(key)}, which this group does not read`,
        });
      }
    }
    let filesRead = 0;
    const tracked = new Set(paths);
    const reExportOnly: string[] = [];
    const loaded = new Set<string>();
    const imported = new Set<string>();
    for (const path of paths) {
      if (!SCRIPT_FILE.test(path)) continue;
      const production = !TEST_FILE.test(path);
      const typescript = TYPESCRIPT_FILE.test(path);
      if (!typescript && !production) continue;
      const text = readFileSync(join(repoRoot, path), "utf8");
      const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest);
      filesRead++;
      const { statements } = source;
      if (
        typescript &&
        !entries.has(path) &&
        statements.length > 0 &&
        statements.every(isReExport)
      ) {
        reExportOnly.push(path);
      }
      if (!production) continue;
      for (const name of staticImports(source)) {
        const target = resolveRelative(path, name, tracked);
        if (target !== undefined) imported.add(target);
      }
      const own = packageOf(path);
      for (const name of dynamicImports(source)) {
        const target = resolveRelative(path, name, tracked);
        if (target !== undefined && packageOf(target) === own) loaded.add(target);
      }
    }
    const facades: string[] = [];
    const notes: CensusHit[] = [];
    let passed = 0;
    for (const path of reExportOnly) {
      if (loaded.has(path) && !imported.has(path)) {
        facades.push(path);
        notes.push({
          path,
          detail: "a chunk facade: production code loads it only with import(), so it passes",
        });
        continue;
      }
      if (path === OWNED_PASS.path) {
        passed++;
        notes.push({
          path,
          detail: `re-exports only; it passes with the owner ${OWNED_PASS.owner} while that issue's parts move its importers`,
        });
        continue;
      }
      hits.push({
        path,
        detail:
          "every statement re-exports another module: import the module that declares each name, and delete this file",
      });
    }
    if (!tracked.has(OWNED_PASS.path)) {
      hits.push({
        path: OWNED_PASS.path,
        detail: `the pass with the owner ${OWNED_PASS.owner} names a file that does not exist: remove the pass from census/groups/shims.ts`,
      });
    }
    return {
      filesRead,
      hits,
      notes,
      counts: {
        "re-export-only files": reExportOnly.length - facades.length - passed,
        "chunk facades": facades.length,
        "passes with an owner": passed,
      },
    };
  },
} satisfies CensusGroup;
