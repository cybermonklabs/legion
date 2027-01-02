import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { collectTypeScriptSources } from "@legion/design/checks";
import * as ts from "typescript";

const FEATURES_PATH = "packages/dispatch/web/src/features";
const TABLE_PACKAGE = /^@tanstack\/(?:react-table|table-core)(?:\/|$)/;

function runtimeSpecifier(node: ts.Node): ts.Expression | undefined {
  if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) {
    const isImport = ts.isImportDeclaration(node);
    const clause = isImport ? node.importClause : node;
    if (clause?.isTypeOnly) return;

    const bindings = isImport ? node.importClause?.namedBindings : node.exportClause;
    const hasDefaultImport = isImport && node.importClause?.name !== undefined;
    if (
      !hasDefaultImport &&
      bindings &&
      (ts.isNamedImports(bindings) || ts.isNamedExports(bindings)) &&
      bindings.elements.length > 0 &&
      bindings.elements.every((element) => element.isTypeOnly)
    ) {
      return;
    }
    return node.moduleSpecifier;
  }
  if (ts.isImportEqualsDeclaration(node) && !node.isTypeOnly) {
    const reference = node.moduleReference;
    if (ts.isExternalModuleReference(reference)) return reference.expression;
  }
  if (ts.isCallExpression(node)) {
    const callee = node.expression;
    if (
      callee.kind === ts.SyntaxKind.ImportKeyword ||
      (ts.isIdentifier(callee) && callee.text === "require")
    ) {
      return node.arguments[0];
    }
  }
}

function tableDependencies(path: string, text: string): string[] {
  const file = ts.createSourceFile(path, text, ts.ScriptTarget.Latest);
  const violations: string[] = [];
  function visit(node: ts.Node): void {
    const specifier = runtimeSpecifier(node);
    if (specifier && ts.isStringLiteralLike(specifier) && TABLE_PACKAGE.test(specifier.text)) {
      const { line } = file.getLineAndCharacterOfPosition(node.getStart(file));
      violations.push(
        `${path}:${line + 1} loads ${specifier.text} at runtime. Use components/DataTable.tsx.`
      );
    }
    ts.forEachChild(node, visit);
  }
  visit(file);
  return violations;
}

test("features use the shared table instead of loading TanStack at runtime", () => {
  const files = collectTypeScriptSources(join(import.meta.dir, "../features"), FEATURES_PATH);
  expect(files.length, `No TypeScript sources found under ${FEATURES_PATH}`).toBeGreaterThan(0);
  const violations = files.flatMap(([path, file]) =>
    tableDependencies(path, readFileSync(file, "utf8"))
  );
  expect(violations.sort()).toEqual([]);
});
