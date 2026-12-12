/** Lexical binding identity and written module origins, sharing one checker per census run. */
import { posix } from "node:path";
import ts from "typescript";
import { fieldOf, literal, unwrapped } from "./syntax";
import type { Signal } from "./table";

/** A binding's written module and the name it has there. `mutable` marks a binding whose chain
 *  passes a `let` or `var`, or a binding element of one: the file can write such a name again,
 *  so where it is read it may hold something other than what the chain reaches. */
export type Origin = { module: string; name: string; mutable?: true };
type WrittenFunction =
  | ts.FunctionDeclaration
  | ts.FunctionExpression
  | ts.ArrowFunction
  | ts.MethodDeclaration;
type WrittenValue = ts.Node | Origin;
type ExportTarget = Origin & { node?: ts.Node };
export interface ModuleContext {
  sources: Map<string, ts.SourceFile>;
  canonical: Set<string>;
}
export interface ModuleIdentity {
  checker: ts.TypeChecker;
  origin(input: ts.Node | undefined, seen?: Set<ts.Node>): Origin | undefined;
  reaches(
    input: ts.Node | undefined,
    test: (binding: Origin) => boolean,
    seen?: Set<ts.Node>
  ): boolean;
  functionOf(input: ts.Node | undefined, seen?: Set<ts.Node>): WrittenFunction | undefined;
}

export { moduleKey, named, resolved, runtimeRequire, symbolAt };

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
/** The symbol a name stands for: for a shorthand property (`{label}`), the variable it reads,
 *  never the property; for the local name of an `export {name}` that names no module, the local
 *  it exports, never the export. */
function symbolAt(checker: ts.TypeChecker, name: ts.Identifier): ts.Symbol | undefined {
  const parent = name.parent;
  return ts.isShorthandPropertyAssignment(parent) && parent.name === name
    ? checker.getShorthandAssignmentValueSymbol(parent)
    : ts.isExportSpecifier(parent) &&
        !parent.parent.parent.moduleSpecifier &&
        (parent.propertyName ?? parent.name) === name
      ? checker.getExportSpecifierLocalTargetSymbol(parent)
      : checker.getSymbolAtLocation(name);
}
/** Whether a declaration is ambient: in a declaration file, or under a `declare` modifier. */
function ambient(declaration: ts.Declaration): boolean {
  return (
    declaration.getSourceFile().isDeclarationFile ||
    ts.findAncestor(
      declaration,
      (node) =>
        ts.canHaveModifiers(node) &&
        ts
          .getModifiers(node)
          ?.some((modifier) => modifier.kind === ts.SyntaxKind.DeclareKeyword) === true
    ) !== undefined
  );
}
/** Whether a callee is the runtime's `require`: spelled `require`, and resolving to no
 *  declaration of the program's code (none, or only ones in a declaration file or under
 *  `declare`), as the runtime's does. A function, variable, parameter or import of the file named
 *  `require` is none, so a call of it loads no module. */
function runtimeRequire(checker: ts.TypeChecker, callee: ts.Identifier): boolean {
  return (
    callee.text === "require" &&
    !checker.getSymbolAtLocation(callee)?.declarations?.some((declaration) => !ambient(declaration))
  );
}
/** Prefer a function's implementation to its overload signatures. */
function declarationWithBody(symbol: ts.Symbol | undefined): ts.Declaration | undefined {
  return (
    symbol?.declarations?.find(
      (item) => ts.isFunctionDeclaration(item) && item.body !== undefined
    ) ?? symbol?.declarations?.[0]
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
  const imported = (module: string, name: string, seen: Set<ts.Node>): Origin => {
    const base = { module, name };
    if (canonical.has(module) || name === "*") return base;
    return exported(module, name, seen) ?? base;
  };
  /** The written export target, before reading a local initializer. Both origin and fixed-name
   *  selection share these module routes, so a field read exported through a local keeps its
   *  selected value without changing origin's container semantics. */
  const exportTarget = (
    module: string,
    name: string,
    seen: Set<ts.Node>
  ): ExportTarget | undefined => {
    const source = byModule.get(module) ?? byModule.get(`${module}/index`);
    if (!source || seen.has(source)) return undefined;
    seen.add(source);
    const base = { module, name };
    const own = checker
      .getSymbolAtLocation(source)
      ?.exports?.get(ts.escapeLeadingUnderscores(name));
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
          if (item) {
            const target = {
              module: moduleOf(statement, statement.moduleSpecifier.text),
              name: (item.propertyName ?? item.name).text,
            };
            return canonical.has(target.module)
              ? target
              : (exportTarget(target.module, target.name, seen) ?? target);
          }
        } else if (clause && clause.name.text === name)
          return { module: moduleOf(statement, statement.moduleSpecifier.text), name: "*" };
      } else if (
        ts.isExportDeclaration(statement) &&
        statement.exportClause &&
        ts.isNamedExports(statement.exportClause)
      ) {
        const item = statement.exportClause.elements.find((item) => item.name.text === name);
        if (item) return { ...base, node: item.propertyName ?? item.name };
      } else if (name === "default" && ts.isExportAssignment(statement))
        return { ...base, node: statement.expression };
    }
    if (own) {
      return { ...base, node: declarationWithBody(own) };
    }
    if (name === "default") return undefined;
    for (const statement of source.statements) {
      if (
        ts.isExportDeclaration(statement) &&
        !statement.exportClause &&
        statement.moduleSpecifier &&
        ts.isStringLiteralLike(statement.moduleSpecifier)
      ) {
        const found = exportTarget(
          moduleOf(statement, statement.moduleSpecifier.text),
          name,
          new Set(seen)
        );
        if (found) return canonical.has(module) ? base : found;
      }
    }
    return undefined;
  };
  /** Only a written export establishes membership for a star; a direct import still keeps
   *  its written origin when its target is absent or cannot be followed. */
  const exported = (module: string, name: string, seen: Set<ts.Node>): Origin | undefined => {
    const target = exportTarget(module, name, seen);
    if (!target) return undefined;
    const base = { module: target.module, name: target.name };
    const declaration = target.node;
    if (!declaration) return base;
    const value =
      (ts.isVariableDeclaration(declaration) || ts.isBindingElement(declaration)) &&
      ts.isIdentifier(declaration.name)
        ? declaration.name
        : declaration;
    return origin(value, seen) ?? base;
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
    // `import()` loads a module, and so does a call of the runtime's `require`.
    if (
      ts.isCallExpression(input) &&
      (input.expression.kind === ts.SyntaxKind.ImportKeyword ||
        (ts.isIdentifier(input.expression) && runtimeRequire(checker, input.expression)))
    ) {
      const specifier = literal(input.arguments[0]);
      return specifier ? { module: moduleOf(input, specifier), name: "*" } : undefined;
    }
    if (!ts.isIdentifier(input)) return undefined;
    const declaration = symbolAt(checker, input)?.declarations?.[0];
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
  /** Read an export without replacing its local initializer with that initializer's container.
   *  Module routes are shared with origin (`exportTarget`); canonical modules keep ownership. */
  const writtenExport = (
    module: string,
    name: string,
    seen: Set<ts.Node>,
    test?: (binding: Origin) => boolean
  ): WrittenValue | undefined => {
    const base = { module, name };
    if (test?.(base) || name === "*") return base;
    const target: ExportTarget | undefined = canonical.has(module)
      ? base
      : exportTarget(module, name, new Set<ts.Node>());
    if (!target) return base;
    if (test?.(target)) return target;
    if (canonical.has(target.module)) {
      if (test) return target;
      // Function selection still reads a canonical module's own declaration, not its re-exports.
      const source = byModule.get(target.module) ?? byModule.get(`${target.module}/index`);
      const symbol = source
        ? checker
            .getSymbolAtLocation(source)
            ?.exports?.get(ts.escapeLeadingUnderscores(target.name))
        : undefined;
      return written(declarationWithBody(symbol), seen);
    }
    return target.node ? written(target.node, seen, test) : target;
  };
  /** Select only the named member: the last fixed key of an object literal; on a class's static
   *  side its last static field, else its last static method, since fields initialize after
   *  methods. An unread spread or computed key written after the selected member can replace it,
   *  and so can a static block or computed static field written after a selected field, or
   *  anywhere beside a selected method; then nothing is selected. Getters and setters select no
   *  callee. No spread value, initialization or write is read. */
  const memberOf = (
    container: WrittenValue | undefined,
    name: string,
    seen: Set<ts.Node>,
    test?: (binding: Origin) => boolean
  ): WrittenValue | undefined => {
    if (!container) return undefined;
    if (!("kind" in container))
      return container.name === "*" ? writtenExport(container.module, name, seen, test) : undefined;
    let selected: ts.ObjectLiteralElementLike | ts.ClassElement | undefined;
    if (ts.isObjectLiteralExpression(container)) {
      for (let index = container.properties.length - 1; index >= 0; index--) {
        const member = container.properties[index];
        if (ts.isSpreadAssignment(member)) return undefined;
        const key = fieldOf(member.name);
        if (key === undefined) return undefined;
        if (key === name) {
          selected = member;
          break;
        }
      }
    } else if (ts.isClassDeclaration(container) || ts.isClassExpression(container)) {
      // Static initialization is a separate phase: even an earlier field replaces a method.
      for (let index = container.members.length - 1; index >= 0; index--) {
        const member = container.members[index];
        if (ts.isClassStaticBlockDeclaration(member)) return undefined;
        if (
          !ts.isPropertyDeclaration(member) ||
          (ts.getCombinedModifierFlags(member) & ts.ModifierFlags.Static) === 0
        )
          continue;
        const key = fieldOf(member.name);
        if (key === undefined) return undefined;
        if (key === name) return written(member.initializer, seen, test);
      }
      for (let index = container.members.length - 1; index >= 0; index--) {
        const member = container.members[index];
        if (
          ts.isPropertyDeclaration(member) ||
          (ts.getCombinedModifierFlags(member) & ts.ModifierFlags.Static) === 0
        )
          continue;
        const key = member.name && fieldOf(member.name);
        if (key === undefined) return undefined;
        if (key === name) {
          selected = member;
          break;
        }
      }
    }
    if (!selected) return undefined;
    if (ts.isMethodDeclaration(selected)) return selected.body ? selected : undefined;
    if (ts.isShorthandPropertyAssignment(selected)) return written(selected.name, seen, test);
    return ts.isPropertyAssignment(selected)
      ? written(selected.initializer, seen, test)
      : undefined;
  };
  /** A written value behind a fixed name. Imports/exports use the same module routes as origin,
   *  while local initializers retain their selected fields. Const object destructuring selects
   *  only its fixed key, including renamed and nested bindings. Rest/default bindings, mutable
   *  containers, accessors, instances, runtime-selected keys, call results and writes are unread.
   *  `test` retains a matching function binding instead of substituting its body.
   *  Entries leave the route on return, so revisiting a container at another fixed key is valid. */
  const written = (
    input: ts.Node | undefined,
    seen: Set<ts.Node>,
    test?: (binding: Origin) => boolean
  ): WrittenValue | undefined => {
    if (!input || seen.has(input)) return undefined;
    seen.add(input);
    try {
      const inner = unwrapped(input);
      if (inner !== input) return written(inner, seen, test);
      const binding = test && origin(inner);
      if (binding && test?.(binding)) return binding;
      if (
        ts.isFunctionDeclaration(inner) ||
        ts.isFunctionExpression(inner) ||
        ts.isArrowFunction(inner) ||
        ts.isObjectLiteralExpression(inner) ||
        ts.isClassDeclaration(inner) ||
        ts.isClassExpression(inner) ||
        (ts.isMethodDeclaration(inner) && inner.body !== undefined)
      )
        return inner;
      if (ts.isPropertyAccessExpression(inner) || ts.isElementAccessExpression(inner)) {
        const name = fieldOf(inner);
        return name !== undefined
          ? memberOf(written(inner.expression, seen, test), name, seen, test)
          : undefined;
      }
      if (
        ts.isCallExpression(inner) &&
        (inner.expression.kind === ts.SyntaxKind.ImportKeyword ||
          (ts.isIdentifier(inner.expression) && runtimeRequire(checker, inner.expression)))
      ) {
        const specifier = literal(inner.arguments[0]);
        return specifier ? { module: moduleOf(inner, specifier), name: "*" } : undefined;
      }
      if (ts.isIdentifier(inner)) {
        return written(declarationWithBody(symbolAt(checker, inner)), seen, test);
      }
      if (ts.isImportSpecifier(inner)) {
        const statement = inner.parent.parent.parent;
        if (ts.isImportDeclaration(statement) && ts.isStringLiteralLike(statement.moduleSpecifier))
          return writtenExport(
            moduleOf(inner, statement.moduleSpecifier.text),
            (inner.propertyName ?? inner.name).text,
            seen,
            test
          );
      } else if (ts.isNamespaceImport(inner) || ts.isImportClause(inner)) {
        const statement = ts.isNamespaceImport(inner) ? inner.parent.parent : inner.parent;
        if (ts.isImportDeclaration(statement) && ts.isStringLiteralLike(statement.moduleSpecifier))
          return writtenExport(
            moduleOf(inner, statement.moduleSpecifier.text),
            ts.isNamespaceImport(inner) ? "*" : "default",
            seen,
            test
          );
      } else if (
        ts.isImportEqualsDeclaration(inner) &&
        ts.isExternalModuleReference(inner.moduleReference)
      ) {
        const specifier = literal(inner.moduleReference.expression);
        if (specifier) return { module: moduleOf(inner, specifier), name: "*" };
      } else if (ts.isVariableDeclaration(inner))
        return writable(inner) ? undefined : written(inner.initializer, seen, test);
      else if (
        ts.isBindingElement(inner) &&
        ts.isObjectBindingPattern(inner.parent) &&
        !inner.dotDotDotToken &&
        !inner.initializer
      ) {
        const owner = inner.parent.parent;
        if ((ts.isVariableDeclaration(owner) && !writable(owner)) || ts.isBindingElement(owner)) {
          const name = inner.propertyName ?? (ts.isIdentifier(inner.name) ? inner.name : undefined);
          const key = name && fieldOf(name);
          return key !== undefined
            ? memberOf(
                written(ts.isVariableDeclaration(owner) ? owner.initializer : owner, seen, test),
                key,
                seen,
                test
              )
            : undefined;
        }
      } else if (ts.isExportSpecifier(inner) && !inner.parent.parent.moduleSpecifier)
        return written(inner.propertyName ?? inner.name, seen, test);
      else if (ts.isExportAssignment(inner)) return written(inner.expression, seen, test);
      return undefined;
    } finally {
      seen.delete(input);
    }
  };
  /** Whether the same fixed-name selection reaches an actual function binding that `test`
   *  accepts. Reading the body of a function is not a substitute for that binding's identity. */
  const reaches = (
    input: ts.Node | undefined,
    test: (binding: Origin) => boolean,
    seen = new Set<ts.Node>()
  ): boolean => {
    const value = written(input, seen, test);
    return value !== undefined && !("kind" in value) && test(value);
  };
  /** The selected written function or method, with no interpretation of its parameters or runs. */
  const functionOf = (
    input: ts.Node | undefined,
    seen = new Set<ts.Node>()
  ): WrittenFunction | undefined => {
    const value = written(input, seen);
    return value &&
      "kind" in value &&
      (ts.isFunctionDeclaration(value) ||
        ts.isFunctionExpression(value) ||
        ts.isArrowFunction(value) ||
        ts.isMethodDeclaration(value))
      ? value
      : undefined;
  };
  return { checker, origin, reaches, functionOf };
}
