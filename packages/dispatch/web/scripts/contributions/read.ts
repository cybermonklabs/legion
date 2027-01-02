// Reads the contributions of one file by parsing it with the TypeScript parser: the literal fields of
// the object literals it exports, and its imports. It runs no contribution code.

import { posix } from "node:path";
import type * as TypeScript from "typescript";
import type { Contribution, ContributionImport, ContributionKind, LiteralValue } from "./kind";

export type TS = typeof TypeScript;

function unwrap(ts: TS, node: TypeScript.Expression): TypeScript.Expression {
  let current = node;
  while (
    ts.isParenthesizedExpression(current) ||
    ts.isAsExpression(current) ||
    ts.isSatisfiesExpression(current) ||
    ts.isTypeAssertionExpression(current)
  ) {
    current = current.expression;
  }
  return current;
}

function literalValue(ts: TS, node: TypeScript.Expression): LiteralValue | undefined {
  const value = unwrap(ts, node);
  if (ts.isStringLiteral(value) || ts.isNoSubstitutionTemplateLiteral(value)) return value.text;
  if (ts.isNumericLiteral(value)) return Number(value.text);
  if (
    ts.isPrefixUnaryExpression(value) &&
    value.operator === ts.SyntaxKind.MinusToken &&
    ts.isNumericLiteral(value.operand)
  ) {
    return -Number(value.operand.text);
  }
  if (value.kind === ts.SyntaxKind.TrueKeyword) return true;
  if (value.kind === ts.SyntaxKind.FalseKeyword) return false;
  if (value.kind === ts.SyntaxKind.NullKeyword) return null;
  if (ts.isBinaryExpression(value) && value.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    const left = literalValue(ts, value.left);
    const right = literalValue(ts, value.right);
    return typeof left === "string" && typeof right === "string" ? left + right : undefined;
  }
  if (ts.isArrayLiteralExpression(value)) {
    const items: LiteralValue[] = [];
    for (const element of value.elements) {
      if (ts.isSpreadElement(element)) return undefined;
      const item = literalValue(ts, element);
      if (item === undefined) return undefined;
      items.push(item);
    }
    return items;
  }
  return undefined;
}

function propertyName(ts: TS, name: TypeScript.PropertyName): string | undefined {
  if (ts.isIdentifier(name) || ts.isStringLiteral(name) || ts.isNumericLiteral(name))
    return name.text;
  if (
    ts.isComputedPropertyName(name) &&
    (ts.isStringLiteralLike(name.expression) || ts.isNumericLiteral(name.expression))
  ) {
    return name.expression.text;
  }
  return undefined;
}

function lastIndexOf<T>(items: readonly T[], keep: (item: T) => boolean): number {
  for (let at = items.length - 1; at >= 0; at -= 1) {
    if (keep(items[at] as T)) return at;
  }
  return -1;
}

function readFields(
  ts: TS,
  kind: ContributionKind,
  where: string,
  object: TypeScript.ObjectLiteralExpression,
  errors: string[]
): Record<string, LiteralValue> {
  const fields: Record<string, LiteralValue> = {};
  const properties = object.properties;
  // A spread, or a computed name the script cannot read, may set any field.
  const lastUnread = lastIndexOf(
    properties,
    (property) =>
      ts.isSpreadAssignment(property) ||
      (property.name !== undefined && propertyName(ts, property.name) === undefined)
  );
  for (const [field, need] of Object.entries(kind.fields ?? {})) {
    // The object takes the last property of a name, and a spread after that property sets each
    // name that the spread object has.
    const at = lastIndexOf(
      properties,
      (candidate) => candidate.name !== undefined && propertyName(ts, candidate.name) === field
    );
    if (at < lastUnread) {
      errors.push(
        `${where}: ${field} may come from a spread or a computed name, which the script cannot read`
      );
      continue;
    }
    const property = properties[at];
    if (property === undefined) {
      if (need === "required") errors.push(`${where}: no ${field}`);
      continue;
    }
    const value = ts.isPropertyAssignment(property)
      ? literalValue(ts, property.initializer)
      : undefined;
    if (value === undefined) {
      errors.push(
        `${where}: ${field} is not a literal, so the script cannot read it without running the file`
      );
      continue;
    }
    fields[field] = value;
  }
  return fields;
}

function isExported(ts: TS, statement: TypeScript.Statement): boolean {
  return (
    ts.canHaveModifiers(statement) &&
    (ts.getModifiers(statement) ?? []).some((m) => m.kind === ts.SyntaxKind.ExportKeyword)
  );
}

function exportedConsts(ts: TS, source: TypeScript.SourceFile): TypeScript.VariableDeclaration[] {
  const declarations: TypeScript.VariableDeclaration[] = [];
  for (const statement of source.statements) {
    if (!ts.isVariableStatement(statement) || !isExported(ts, statement)) continue;
    if ((statement.declarationList.flags & ts.NodeFlags.Const) === 0) continue;
    declarations.push(...statement.declarationList.declarations);
  }
  return declarations;
}

function importsOf(
  ts: TS,
  source: TypeScript.SourceFile
): { imports: ContributionImport[]; loads: number } {
  const imports: ContributionImport[] = [];
  const directory = posix.dirname(source.fileName);
  const add = (specifier: string, typeOnly: boolean) => {
    const resolved = specifier.startsWith(".")
      ? posix.normalize(posix.join(directory, specifier)).replace(/\.[cm]?[jt]sx?$/, "")
      : undefined;
    imports.push({ resolved, specifier, typeOnly });
  };
  for (const statement of source.statements) {
    if (ts.isImportDeclaration(statement) && ts.isStringLiteral(statement.moduleSpecifier)) {
      const clause = statement.importClause;
      const named = clause?.namedBindings;
      const typeOnly =
        clause !== undefined &&
        (clause.isTypeOnly ||
          (clause.name === undefined &&
            named !== undefined &&
            ts.isNamedImports(named) &&
            named.elements.length > 0 &&
            named.elements.every((element) => element.isTypeOnly)));
      add(statement.moduleSpecifier.text, typeOnly);
    } else if (
      ts.isExportDeclaration(statement) &&
      statement.moduleSpecifier !== undefined &&
      ts.isStringLiteral(statement.moduleSpecifier)
    ) {
      add(statement.moduleSpecifier.text, statement.isTypeOnly);
    } else if (
      ts.isImportEqualsDeclaration(statement) &&
      ts.isExternalModuleReference(statement.moduleReference) &&
      ts.isStringLiteral(statement.moduleReference.expression)
    ) {
      add(statement.moduleReference.expression.text, statement.isTypeOnly);
    }
  }
  let loads = 0;
  const visit = (node: TypeScript.Node): void => {
    if (
      ts.isCallExpression(node) &&
      (node.expression.kind === ts.SyntaxKind.ImportKeyword ||
        (ts.isIdentifier(node.expression) && node.expression.text === "require"))
    ) {
      loads += 1;
    } else if (
      ts.isImportTypeNode(node) &&
      ts.isLiteralTypeNode(node.argument) &&
      ts.isStringLiteral(node.argument.literal)
    ) {
      // `typeof import("module")` and `import("module").Name` in a type.
      add(node.argument.literal.text, true);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return { imports, loads };
}

/**
 * The errors for each value reference to the exported binding outside its declaration. Such a
 * reference could change the contribution after the literal that the script reads, and the script
 * runs no file to see it. A checker of this one file resolves each identifier, so a local binding
 * of the same name is not a reference. A reference inside a type (`typeof contributions`, a
 * computed key of a type literal or an interface) or a type-only export runs nothing. The
 * expression of an ExpressionWithTypeArguments runs, though the node is a type node: a class's
 * `extends` clause, or an instantiation expression (`f<T>`). In an interface's `extends` or a
 * class's `implements` that expression names a type, which the exported value is not, so no valid
 * file puts it there.
 */
function laterReferences(
  ts: TS,
  source: TypeScript.SourceFile,
  file: string,
  declaration: TypeScript.VariableDeclaration
): string[] {
  if (!ts.isIdentifier(declaration.name)) return [];
  const binding = declaration.name;
  const host: TypeScript.CompilerHost = {
    fileExists: (name) => name === file,
    getCanonicalFileName: (name) => name,
    getCurrentDirectory: () => "",
    getDefaultLibFileName: () => "lib.d.ts",
    getNewLine: () => "\n",
    getSourceFile: (name) => (name === file ? source : undefined),
    readFile: () => undefined,
    useCaseSensitiveFileNames: () => true,
    writeFile: () => undefined,
  };
  const checker = ts
    .createProgram({
      host,
      options: { noLib: true, noResolve: true, types: [] },
      rootNames: [file],
    })
    .getTypeChecker();
  const exported = (symbol: TypeScript.Symbol | undefined): TypeScript.Symbol | undefined =>
    symbol === undefined ? undefined : checker.getExportSymbolOfSymbol(symbol);
  // Unresolved, each identifier of the name counts: the check refuses more, never less.
  const target = exported(checker.getSymbolAtLocation(binding));
  // A type node holds no code that runs, except an ExpressionWithTypeArguments: an identifier in
  // its type arguments meets their own type node first.
  const runs = (node: TypeScript.Node): boolean => ts.isExpressionWithTypeArguments(node);
  const erased = (node: TypeScript.Node): boolean => {
    for (let at: TypeScript.Node | undefined = node.parent; at !== undefined; at = at.parent) {
      if (ts.isExportSpecifier(at)) return at.isTypeOnly || at.parent.parent.isTypeOnly;
      if (ts.isInterfaceDeclaration(at)) return true;
      if (ts.isTypeNode(at) && !runs(at)) return true;
    }
    return false;
  };
  const errors: string[] = [];
  const visit = (node: TypeScript.Node): void => {
    if (ts.isIdentifier(node) && node.text === binding.text && node !== binding) {
      const parent = node.parent;
      const symbol =
        ts.isShorthandPropertyAssignment(parent) && parent.name === node
          ? checker.getShorthandAssignmentValueSymbol(parent)
          : checker.getSymbolAtLocation(node);
      const refers = target === undefined || exported(symbol) === target;
      if (refers && !erased(node)) {
        const { line } = source.getLineAndCharacterOfPosition(node.getStart(source));
        errors.push(
          `${file}:${line + 1}: refers to ${binding.text} outside its declaration, so the file could change it after the literal that the script reads`
        );
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return errors;
}

export function readContributions(
  ts: TS,
  kind: ContributionKind,
  file: string,
  text: string,
  errors: string[]
): Contribution[] {
  const find = kind.find;
  if (find === undefined) return [];
  if ("call" in find && !text.includes(find.call)) return [];
  const source = ts.createSourceFile(
    file,
    text,
    ts.ScriptTarget.Latest,
    true,
    file.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  if (kind.refuseImport !== undefined) {
    const { imports, loads } = importsOf(ts, source);
    for (const imported of imports) {
      const refusal = kind.refuseImport(imported);
      if (refusal !== undefined) errors.push(`${file}: imports ${imported.specifier}: ${refusal}`);
    }
    if (loads > 0) errors.push(`${file}: loads a module at run time (import() or require())`);
  }
  const contributions: Contribution[] = [];
  if ("suffix" in find) {
    const declarations = exportedConsts(ts, source).filter(
      (declaration) =>
        ts.isIdentifier(declaration.name) &&
        (declaration.name.text === "contribution" || declaration.name.text === "contributions")
    );
    if (declarations.length !== 1) {
      errors.push(
        `${file}: exports ${declarations.length === 0 ? "neither" : "both"} contribution and contributions`
      );
      return [];
    }
    const declaration = declarations[0];
    const exportName = (declaration.name as TypeScript.Identifier).text;
    errors.push(...laterReferences(ts, source, file, declaration));
    const value = declaration.initializer && unwrap(ts, declaration.initializer);
    if (exportName === "contribution") {
      if (value === undefined || !ts.isObjectLiteralExpression(value)) {
        errors.push(`${file}: contribution is not an object literal`);
        return [];
      }
      const fields = readFields(ts, kind, file, value, errors);
      contributions.push({ exportName, fields, file, index: undefined });
    } else {
      if (value === undefined || !ts.isArrayLiteralExpression(value)) {
        errors.push(`${file}: contributions is not an array literal`);
        return [];
      }
      value.elements.forEach((element, index) => {
        const item = ts.isSpreadElement(element) ? undefined : unwrap(ts, element);
        if (item === undefined || !ts.isObjectLiteralExpression(item)) {
          errors.push(`${file}: contributions[${index}] is not an object literal`);
          return;
        }
        const fields = readFields(ts, kind, `${file}: contributions[${index}]`, item, errors);
        contributions.push({ exportName, fields, file, index });
      });
    }
    return contributions;
  }
  const followed = new Set<TypeScript.Node>();
  for (const declaration of exportedConsts(ts, source)) {
    const value = declaration.initializer && unwrap(ts, declaration.initializer);
    if (
      value === undefined ||
      !ts.isCallExpression(value) ||
      !ts.isIdentifier(value.expression) ||
      value.expression.text !== find.call ||
      !ts.isIdentifier(declaration.name)
    ) {
      continue;
    }
    followed.add(value.expression);
    const argument = value.arguments[0] && unwrap(ts, value.arguments[0]);
    const where = `${file}: ${declaration.name.text}`;
    if (argument === undefined || !ts.isObjectLiteralExpression(argument)) {
      errors.push(`${where}: the first argument of ${find.call} is not an object literal`);
      continue;
    }
    const fields = readFields(ts, kind, where, argument, errors);
    contributions.push({ exportName: declaration.name.text, fields, file, index: undefined });
  }
  const visit = (node: TypeScript.Node): void => {
    if (
      (ts.isIdentifier(node) || ts.isStringLiteralLike(node)) &&
      node.text === find.call &&
      !followed.has(node) &&
      !(ts.isImportSpecifier(node.parent) && node.parent.propertyName === undefined) &&
      !(ts.isFunctionDeclaration(node.parent) && node.parent.name === node)
    ) {
      const { line } = source.getLineAndCharacterOfPosition(node.getStart(source));
      const called = ts.isCallExpression(node.parent) && node.parent.expression === node;
      errors.push(
        called
          ? `${file}:${line + 1}: calls ${find.call} outside an exported top-level const`
          : `${file}:${line + 1}: refers to ${find.call} in a way that the script cannot follow: import it by its own name, and call it in an exported top-level const`
      );
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return contributions;
}
