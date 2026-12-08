/** Lexical binding identity and written module origins, sharing one checker per census run. */
import { posix } from "node:path";
import ts from "typescript";
import { literal, unwrapped } from "./syntax";
import type { Signal } from "./table";

export type Origin = { module: string; name: string };
export interface ModuleContext {
  sources: Map<string, ts.SourceFile>;
  canonical: Set<string>;
}
export interface ModuleIdentity {
  checker: ts.TypeChecker;
  origin(input: ts.Node | undefined, seen?: Set<ts.Node>): Origin | undefined;
}

export { moduleKey, named, resolved };

/** Whether `binding` is a name one of `signals` lists ("*" lists every name of its module). */
function named(signals: Signal[], binding: Origin): boolean {
  return signals.some(
    (listed) =>
      listed.module === binding.module &&
      (listed.names === "*" || listed.names.includes(binding.name))
  );
}
function moduleKey(path: string): string {
  return path.replace(/\.(?:[cm]?[jt]sx?)$/, "");
}
function resolved(file: string, specifier: string): string {
  return moduleKey(
    specifier.startsWith(".") ? posix.join(posix.dirname(file), specifier) : specifier
  );
}
/** Resolve syntax bindings, not local spellings. The checker supplies lexical identity (so a
 *  shadowed parameter is not its file's import); this reader follows only written module paths. */
export function moduleIdentity({ sources, canonical }: ModuleContext): ModuleIdentity {
  const host = ts.createCompilerHost({ noLib: true, noResolve: true });
  host.getSourceFile = (file) => sources.get(file);
  const checker = ts
    .createProgram(
      [...sources.keys()],
      { noLib: true, noResolve: true, jsx: ts.JsxEmit.Preserve },
      host
    )
    .getTypeChecker();
  const byModule = new Map([...sources].map(([file, source]) => [moduleKey(file), source]));
  const moduleOf = (node: ts.Node, specifier: string): string =>
    resolved(node.getSourceFile().fileName, specifier);
  const imported = (node: ts.Node, specifier: string, name: string, seen: Set<ts.Node>): Origin => {
    const module = moduleOf(node, specifier);
    const base = { module, name };
    if (canonical.has(module) || name === "*") return base;
    const source = byModule.get(module) ?? byModule.get(`${module}/index`);
    if (!source || seen.has(source)) return base;
    seen.add(source);
    for (const statement of source.statements) {
      if (
        ts.isExportDeclaration(statement) &&
        statement.moduleSpecifier &&
        ts.isStringLiteralLike(statement.moduleSpecifier)
      ) {
        const clause = statement.exportClause;
        if (!clause) {
          const found = imported(statement, statement.moduleSpecifier.text, name, new Set(seen));
          if (found.module !== module) return found;
        } else if (ts.isNamedExports(clause)) {
          const item = clause.elements.find((item) => item.name.text === name);
          if (item)
            return imported(
              statement,
              statement.moduleSpecifier.text,
              (item.propertyName ?? item.name).text,
              seen
            );
        } else if (clause.name.text === name)
          return imported(statement, statement.moduleSpecifier.text, "*", seen);
      } else if (
        ts.isExportDeclaration(statement) &&
        statement.exportClause &&
        ts.isNamedExports(statement.exportClause)
      ) {
        const item = statement.exportClause.elements.find((item) => item.name.text === name);
        if (item) return origin(item.propertyName ?? item.name, seen) ?? base;
      } else if (name === "default" && ts.isExportAssignment(statement))
        return origin(statement.expression, seen) ?? base;
    }
    return base;
  };
  const origin = (input: ts.Node | undefined, seen = new Set<ts.Node>()): Origin | undefined => {
    if (!input || seen.has(input)) return undefined;
    seen.add(input);
    const inner = unwrapped(input);
    if (inner !== input) return origin(inner, seen);
    if (ts.isPropertyAccessExpression(input) || ts.isElementAccessExpression(input)) {
      const owner = origin(input.expression, seen);
      const name = ts.isPropertyAccessExpression(input)
        ? input.name.text
        : literal(input.argumentExpression);
      return owner?.name === "*" && name
        ? imported(
            input,
            owner.module.startsWith("@")
              ? owner.module
              : posix
                  .relative(posix.dirname(input.getSourceFile().fileName), owner.module)
                  .replace(/^(?!\.)/, "./"),
            name,
            seen
          )
        : owner;
    }
    if (
      ts.isCallExpression(input) &&
      (input.expression.kind === ts.SyntaxKind.ImportKeyword ||
        (ts.isIdentifier(input.expression) && input.expression.text === "require"))
    ) {
      const specifier = literal(input.arguments[0]);
      return specifier ? { module: moduleOf(input, specifier), name: "*" } : undefined;
    }
    if (!ts.isIdentifier(input)) return undefined;
    const declaration = checker.getSymbolAtLocation(input)?.declarations?.[0];
    if (!declaration) return undefined;
    if (ts.isImportSpecifier(declaration)) {
      const statement = declaration.parent.parent.parent;
      if (ts.isImportDeclaration(statement) && ts.isStringLiteralLike(statement.moduleSpecifier))
        return imported(
          declaration,
          statement.moduleSpecifier.text,
          (declaration.propertyName ?? declaration.name).text,
          seen
        );
    } else if (ts.isNamespaceImport(declaration) || ts.isImportClause(declaration)) {
      const statement = ts.isNamespaceImport(declaration)
        ? declaration.parent.parent
        : declaration.parent;
      if (ts.isImportDeclaration(statement) && ts.isStringLiteralLike(statement.moduleSpecifier))
        return imported(
          declaration,
          statement.moduleSpecifier.text,
          ts.isNamespaceImport(declaration) ? "*" : "default",
          seen
        );
    } else if (
      ts.isImportEqualsDeclaration(declaration) &&
      ts.isExternalModuleReference(declaration.moduleReference)
    ) {
      const specifier = literal(declaration.moduleReference.expression);
      if (specifier) return { module: moduleOf(declaration, specifier), name: "*" };
    } else if (ts.isVariableDeclaration(declaration)) return origin(declaration.initializer, seen);
    else if (ts.isBindingElement(declaration) && ts.isObjectBindingPattern(declaration.parent)) {
      const owner = declaration.parent.parent;
      if (ts.isVariableDeclaration(owner)) {
        const found = origin(owner.initializer, seen);
        if (found?.name === "*")
          return {
            module: found.module,
            name: (declaration.propertyName ?? declaration.name).getText(),
          };
      }
    }
    return undefined;
  };
  return { checker, origin };
}
