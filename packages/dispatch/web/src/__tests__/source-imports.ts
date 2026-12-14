import { posix } from "node:path";
import ts from "typescript";

export function relativeImport(node: ts.Node): string | undefined {
  let specifier: ts.Expression | undefined;
  if (ts.isImportDeclaration(node) && !node.importClause?.isTypeOnly) {
    specifier = node.moduleSpecifier;
  } else if (ts.isExportDeclaration(node) && !node.isTypeOnly) {
    specifier = node.moduleSpecifier;
  } else if (
    ts.isCallExpression(node) &&
    (node.expression.kind === ts.SyntaxKind.ImportKeyword ||
      (ts.isIdentifier(node.expression) && node.expression.text === "require"))
  ) {
    specifier = node.arguments[0];
  }
  if (specifier && ts.isStringLiteralLike(specifier) && /^\.\.?\//.test(specifier.text)) {
    return specifier.text;
  }
  return undefined;
}

export function resolveRelative(
  file: string,
  specifier: string,
  files: { has(name: string): boolean }
): string | undefined {
  const path = posix.join(posix.dirname(file), specifier).replace(/\/$/, "");
  const typed = path.replace(/\.jsx?$/i, (extension) => (extension.length === 4 ? ".tsx" : ".ts"));
  return [path, typed, `${path}.ts`, `${path}.tsx`, `${path}/index.ts`, `${path}/index.tsx`].find(
    (name) => files.has(name)
  );
}
