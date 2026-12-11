/** Lexical binding identity and written module origins, sharing one checker per census run. */
import { posix } from "node:path";
import ts from "typescript";
import { fieldOf, literal, unwrapped } from "./syntax";
import type { Signal } from "./table";

/** A binding's written module and the name it has there. `mutable` marks a binding whose chain
 *  passes a `let` or `var`, or a binding element of one: the file can write such a name again,
 *  so where it is read it may hold something other than what the chain reaches. */
export type Origin = { module: string; name: string; mutable?: true };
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
/** Whether the file can write a variable again: any variable but a `const` (a `let`, a `var`, a
 *  catch clause's). */
function writable(declaration: ts.VariableDeclaration): boolean {
  return !(
    ts.isVariableDeclarationList(declaration.parent) &&
    (declaration.parent.flags & ts.NodeFlags.Const) !== 0
  );
}
/** `found`, marked mutable where the chain to it passed a variable the file can write again. */
function carried(found: Origin | undefined, mutable: boolean | undefined): Origin | undefined {
  return found && mutable ? { ...found, mutable: true } : found;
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
  const imported = (module: string, name: string, seen: Set<ts.Node>): Origin => {
    const base = { module, name };
    if (canonical.has(module) || name === "*") return base;
    return exported(module, name, seen) ?? base;
  };
  /** Only a written export establishes membership for a star; a direct import still keeps
   *  its written origin when its target is absent or cannot be followed. */
  const exported = (module: string, name: string, seen: Set<ts.Node>): Origin | undefined => {
    const source = byModule.get(module) ?? byModule.get(`${module}/index`);
    if (!source || seen.has(source)) return undefined;
    seen.add(source);
    const base = { module, name };
    const own = checker
      .getSymbolAtLocation(source)
      ?.exports?.has(ts.escapeLeadingUnderscores(name));
    if (canonical.has(module) && own) return base;
    // Explicit exports and declarations win regardless of where the stars are written.
    for (const statement of source.statements) {
      if (
        ts.isExportDeclaration(statement) &&
        statement.moduleSpecifier &&
        ts.isStringLiteralLike(statement.moduleSpecifier)
      ) {
        const clause = statement.exportClause;
        if (clause && ts.isNamedExports(clause)) {
          const item = clause.elements.find((item) => item.name.text === name);
          if (item)
            return imported(
              moduleOf(statement, statement.moduleSpecifier.text),
              (item.propertyName ?? item.name).text,
              seen
            );
        } else if (clause && clause.name.text === name)
          return imported(moduleOf(statement, statement.moduleSpecifier.text), "*", seen);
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
    if (own) return base;
    if (name === "default") return undefined;
    for (const statement of source.statements) {
      if (
        ts.isExportDeclaration(statement) &&
        !statement.exportClause &&
        statement.moduleSpecifier &&
        ts.isStringLiteralLike(statement.moduleSpecifier)
      ) {
        const found = exported(
          moduleOf(statement, statement.moduleSpecifier.text),
          name,
          new Set(seen)
        );
        if (found) return canonical.has(module) ? base : found;
      }
    }
    return undefined;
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
        ? carried(imported(owner.module, name, seen), owner.mutable)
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
    const symbol =
      ts.isShorthandPropertyAssignment(input.parent) && input.parent.name === input
        ? checker.getShorthandAssignmentValueSymbol(input.parent)
        : checker.getSymbolAtLocation(input);
    const declaration = symbol?.declarations?.[0];
    if (!declaration) return undefined;
    if (ts.isImportSpecifier(declaration)) {
      const statement = declaration.parent.parent.parent;
      if (ts.isImportDeclaration(statement) && ts.isStringLiteralLike(statement.moduleSpecifier))
        return imported(
          moduleOf(declaration, statement.moduleSpecifier.text),
          (declaration.propertyName ?? declaration.name).text,
          seen
        );
    } else if (ts.isNamespaceImport(declaration) || ts.isImportClause(declaration)) {
      const statement = ts.isNamespaceImport(declaration)
        ? declaration.parent.parent
        : declaration.parent;
      if (ts.isImportDeclaration(statement) && ts.isStringLiteralLike(statement.moduleSpecifier))
        return imported(
          moduleOf(declaration, statement.moduleSpecifier.text),
          ts.isNamespaceImport(declaration) ? "*" : "default",
          seen
        );
    } else if (
      ts.isImportEqualsDeclaration(declaration) &&
      ts.isExternalModuleReference(declaration.moduleReference)
    ) {
      const specifier = literal(declaration.moduleReference.expression);
      if (specifier) return { module: moduleOf(declaration, specifier), name: "*" };
    } else if (ts.isVariableDeclaration(declaration))
      return carried(origin(declaration.initializer, seen), writable(declaration));
    else if (ts.isBindingElement(declaration) && ts.isObjectBindingPattern(declaration.parent)) {
      const owner = declaration.parent.parent;
      if (ts.isVariableDeclaration(owner)) {
        const found = origin(owner.initializer, seen);
        // A computed key names a member only where it is a literal, as an element access's does.
        const key = declaration.propertyName;
        const name =
          key && ts.isComputedPropertyName(key)
            ? literal(key.expression)
            : fieldOf(key ?? declaration.name);
        if (found?.name === "*" && name)
          return carried(imported(found.module, name, seen), found.mutable || writable(owner));
      }
    }
    return undefined;
  };
  return { checker, origin };
}
