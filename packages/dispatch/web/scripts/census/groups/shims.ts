import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import ts from "typescript";
import { trackedFiles } from "../../tree-files";
import type { CensusGroup } from "../census";

const packages = ["packages/dispatch", "packages/proof-editor"];
const typescriptFile = /\.(?:ts|tsx|mts|cts)$/;

function isRequire(expression: ts.Expression): boolean {
  if (!ts.isCallExpression(expression) || expression.questionDotToken || expression.typeArguments) {
    return false;
  }
  const { expression: callee, arguments: args } = expression;
  const [argument] = args;
  return (
    ts.isIdentifier(callee) &&
    callee.text === "require" &&
    args.length === 1 &&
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
  if (
    !ts.isPropertyAccessExpression(left) ||
    left.questionDotToken ||
    !ts.isIdentifier(left.name)
  ) {
    return false;
  }
  return (
    isModuleExports(left) ||
    isModuleExports(left.expression) ||
    (ts.isIdentifier(left.expression) && left.expression.text === "exports")
  );
}

function isReExport(statement: ts.Statement): boolean {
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
      moduleReference.expression !== undefined &&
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

/** Collect the literal targets relative to their own manifest and record unsupported patterns. */
function readExports(
  exports: unknown,
  manifest: string,
  entryFiles: Set<string>,
  patternKeys: Set<string>
): void {
  const directory = posix.dirname(manifest);
  function visit(target: unknown, key: string): void {
    if (key.includes("*")) {
      patternKeys.add(key);
    } else if (typeof target === "string") {
      if (target.includes("*")) patternKeys.add(key);
      else entryFiles.add(posix.join(directory, target));
    } else if (Array.isArray(target)) {
      for (const fallback of target) visit(fallback, key);
    } else if (target !== null && typeof target === "object") {
      for (const [condition, value] of Object.entries(target)) {
        if (condition.includes("*")) patternKeys.add(condition);
        else visit(value, key);
      }
    }
  }
  if (exports !== null && typeof exports === "object" && !Array.isArray(exports)) {
    for (const [key, target] of Object.entries(exports)) visit(target, key);
  } else {
    visit(exports, ".");
  }
}

export default {
  name: "shims",
  async run(repoRoot) {
    const paths = await trackedFiles(repoRoot, packages);
    const entryFiles = new Set<string>();
    const hits: { path: string; detail: string }[] = [];
    for (const path of paths) {
      if (!path.endsWith("/package.json")) continue;
      const manifest: { exports?: unknown } = JSON.parse(
        readFileSync(join(repoRoot, path), "utf8")
      );
      const patternKeys = new Set<string>();
      readExports(manifest.exports, path, entryFiles, patternKeys);
      for (const key of patternKeys) {
        hits.push({ path, detail: `unsupported exports pattern in key ${JSON.stringify(key)}` });
      }
    }

    let filesRead = 0;
    for (const path of paths) {
      if (!typescriptFile.test(path) || entryFiles.has(path)) continue;
      const text = readFileSync(join(repoRoot, path), "utf8");
      const { statements } = ts.createSourceFile(path, text, ts.ScriptTarget.Latest);
      filesRead++;
      if (statements.length > 0 && statements.every(isReExport)) {
        hits.push({ path, detail: "file contains only re-exports" });
      }
    }
    return { filesRead, hits, counts: { hits: hits.length } };
  },
} satisfies CensusGroup;
