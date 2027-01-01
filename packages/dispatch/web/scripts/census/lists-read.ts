// What the count files of the census group `lists` (groups/lists.ts) share: reading a tracked
// file as TypeScript, the names a file imports, and the line of a node.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import ts from "typescript";

// The file at path of the tree at repoRoot, parsed; it throws where the tree does not track it, so
// a count file that names a file the tree lacks reports UNKNOWN, not 0.
export function readSource(
  repoRoot: string,
  tracked: ReadonlySet<string>,
  path: string
): ts.SourceFile {
  if (!tracked.has(path)) throw new Error(`${path} is not in the tree`);
  return ts.createSourceFile(
    path,
    readFileSync(join(repoRoot, path), "utf8"),
    ts.ScriptTarget.Latest
  );
}

export function lineOf(source: ts.SourceFile, node: ts.Node): number {
  return source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
}

export interface ImportedName {
  readonly module: string;
  // The name the module exports, or "default".
  readonly name: string;
  readonly node: ts.Node;
}

// The names that the import declarations of source take, each with its module.
export function importedNames(source: ts.SourceFile): ImportedName[] {
  const names: ImportedName[] = [];
  for (const statement of source.statements) {
    if (!ts.isImportDeclaration(statement) || !ts.isStringLiteral(statement.moduleSpecifier))
      continue;
    const module = statement.moduleSpecifier.text;
    const clause = statement.importClause;
    if (clause?.name !== undefined) names.push({ module, name: "default", node: clause.name });
    const bindings = clause?.namedBindings;
    if (bindings === undefined || !ts.isNamedImports(bindings)) continue;
    for (const element of bindings.elements) {
      names.push({ module, name: (element.propertyName ?? element.name).text, node: element });
    }
  }
  return names;
}

// Every module name that source imports, exports from, or loads with `import("…")`, with its node.
export function moduleNames(source: ts.SourceFile): { module: string; node: ts.Node }[] {
  const found: { module: string; node: ts.Node }[] = [];
  const visit = (node: ts.Node): void => {
    if (
      (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) &&
      node.moduleSpecifier !== undefined &&
      ts.isStringLiteral(node.moduleSpecifier)
    ) {
      found.push({ module: node.moduleSpecifier.text, node });
    } else if (
      ts.isCallExpression(node) &&
      node.expression.kind === ts.SyntaxKind.ImportKeyword &&
      node.arguments[0] !== undefined &&
      ts.isStringLiteral(node.arguments[0])
    ) {
      found.push({ module: node.arguments[0].text, node });
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return found;
}
