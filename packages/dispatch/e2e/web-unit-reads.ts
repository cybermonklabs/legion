import { dirname, isAbsolute, join, resolve } from "node:path";
import type * as TypeScript from "typescript";

const FILE_MODULE = /^(?:node:)?fs(?:\/promises)?$/;
const PROCESS_MODULE = /^(?:node:)?child_process$/;
const LISTS = ["readdir", "readdirSync", "opendir", "opendirSync"];
const READS = [
  "access",
  "accessSync",
  "copyFile",
  "copyFileSync",
  "cp",
  "cpSync",
  "createReadStream",
  "exists",
  "existsSync",
  "lstat",
  "lstatSync",
  "open",
  "openSync",
  "readFile",
  "readFileSync",
  "readlink",
  "readlinkSync",
  "realpath",
  "realpathSync",
  "stat",
  "statSync",
];

export const MAY_READ_FILES =
  /["'](?:node:)?(?:fs(?:\/promises)?|child_process)["']|\bBun\s*\.\s*(?:(?:file|Glob|spawn(?:Sync)?)\b|\$)|\bnew\s+Glob\s*\(/;

type Path = { readonly path: string; readonly listing: boolean } | "outside";

type Read = { readonly path: string; readonly listing: boolean } | { readonly unresolved: string };

export function workspaceName(specifier: string): string {
  return specifier
    .split("/")
    .slice(0, specifier.startsWith("@") ? 2 : 1)
    .join("/");
}

/** Paths passed to the module's filesystem APIs. A computed suffix below a fixed root is a directory read. */
export function fileReads(
  ts: typeof TypeScript,
  source: string,
  path: string,
  cwd: string,
  workspaces: ReadonlyMap<string, string>
): Read[] {
  const file = ts.createSourceFile(
    path,
    source,
    ts.ScriptTarget.Latest,
    true,
    path.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  const here = dirname(path);
  const results: Read[] = [];
  const constants = new Map<string, TypeScript.Expression>();
  const fsCalls = new Map<string, string>();
  const processes = new Set<string>();
  const namespaces = new Map<string, string>();
  const globs = new Set(["Glob", "Bun.Glob"]);

  function bindModule(
    module: string,
    namespace: string | undefined,
    local: string,
    original: string
  ): void {
    if (FILE_MODULE.test(module) || PROCESS_MODULE.test(module)) {
      if (namespace !== undefined) namespaces.set(namespace, module);
      else if (FILE_MODULE.test(module)) fsCalls.set(local, original);
      else processes.add(local);
    }
    if (module === "bun" && original === "Glob") globs.add(local);
  }

  for (const statement of file.statements) {
    if (ts.isImportDeclaration(statement) && ts.isStringLiteral(statement.moduleSpecifier)) {
      const from = statement.moduleSpecifier.text;
      const clause = statement.importClause;
      if (!clause || clause.isTypeOnly) continue;
      if (clause.name) bindModule(from, clause.name.text, "", "");
      const names = clause.namedBindings;
      if (names && ts.isNamespaceImport(names)) bindModule(from, names.name.text, "", "");
      if (names && ts.isNamedImports(names)) {
        for (const item of names.elements) {
          if (!item.isTypeOnly) {
            bindModule(from, undefined, item.name.text, (item.propertyName ?? item.name).text);
          }
        }
      }
    }
    if (!ts.isVariableStatement(statement)) continue;
    for (const { name, initializer } of statement.declarationList.declarations) {
      if (
        initializer &&
        ts.isIdentifier(name) &&
        statement.declarationList.flags & ts.NodeFlags.Const
      ) {
        constants.set(name.text, initializer);
      }
      if (
        !initializer ||
        !ts.isCallExpression(initializer) ||
        initializer.expression.getText(file) !== "require"
      ) {
        continue;
      }
      const module = initializer.arguments[0];
      if (!module || !ts.isStringLiteral(module)) continue;
      if (ts.isIdentifier(name)) bindModule(module.text, name.text, "", "");
      if (ts.isObjectBindingPattern(name)) {
        for (const item of name.elements) {
          if (ts.isIdentifier(item.name)) {
            bindModule(
              module.text,
              undefined,
              item.name.text,
              item.propertyName?.getText(file) ?? item.name.text
            );
          }
        }
      }
    }
  }

  function unwrap(input: TypeScript.Expression | undefined): TypeScript.Expression | undefined {
    let seen: Set<string> | undefined;
    while (input !== undefined) {
      if (
        ts.isParenthesizedExpression(input) ||
        ts.isNonNullExpression(input) ||
        ts.isAsExpression(input)
      ) {
        input = input.expression;
      } else if (ts.isIdentifier(input) && constants.has(input.text)) {
        seen ??= new Set();
        if (seen.has(input.text)) return undefined;
        seen.add(input.text);
        input = constants.get(input.text);
      } else {
        return input;
      }
    }
    return undefined;
  }

  function literal(input: TypeScript.Expression | undefined): string | undefined {
    const node = unwrap(input);
    return node && (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node))
      ? node.text
      : undefined;
  }

  function pathOf(input: TypeScript.Expression | undefined, depth = 0): Path | undefined {
    const node = unwrap(input);
    if (!node || depth > 32) return undefined;
    const nested = (arg: TypeScript.Expression | undefined) => pathOf(arg, depth + 1);
    const text = literal(node);
    if (text !== undefined) {
      return isAbsolute(text) || text.includes("://")
        ? "outside"
        : { path: resolve(cwd, text), listing: false };
    }
    const spelling = node.getText(file);
    if (spelling === "import.meta.dir" || spelling === "import.meta.dirname") {
      return { path: here, listing: false };
    }
    if (
      ts.isNewExpression(node) &&
      node.expression.getText(file) === "URL" &&
      node.arguments?.length === 2
    ) {
      const [first, second] = node.arguments;
      const base =
        second?.getText(file) === "import.meta.url" ? { path, listing: false } : nested(second);
      if (base === undefined || base === "outside") return base;
      const value = literal(first);
      if (value !== undefined) {
        return isAbsolute(value) || value.includes("://")
          ? "outside"
          : { path: join(dirname(base.path), value), listing: base.listing };
      }
      if (first && ts.isTemplateExpression(first)) {
        const head = first.head.text;
        return {
          path: join(dirname(base.path), head.slice(0, head.lastIndexOf("/") + 1)),
          listing: true,
        };
      }
      return undefined;
    }
    if (!ts.isCallExpression(node)) return undefined;
    const name = node.expression.getText(file);
    if (["Bun.resolveSync", "require.resolve", "import.meta.resolve"].includes(name)) {
      const specifier = literal(node.arguments[0]);
      if (specifier === undefined) return undefined;
      if (isAbsolute(specifier)) return "outside";
      if (specifier.startsWith(".")) {
        const base =
          name === "Bun.resolveSync" ? nested(node.arguments[1]) : { path: here, listing: false };
        if (base === undefined || base === "outside") return base;
        return { path: join(base.path, specifier), listing: base.listing };
      }
      const dir = workspaces.get(workspaceName(specifier));
      return dir === undefined ? "outside" : { path: dir, listing: true };
    }
    if (["fileURLToPath", "pathToFileURL"].includes(name)) return nested(node.arguments[0]);
    const method = ts.isPropertyAccessExpression(node.expression)
      ? node.expression.name.text
      : name;
    if ((method !== "join" && method !== "resolve") || !node.arguments.length) return undefined;
    const base = nested(node.arguments[0]);
    if (base === undefined || base === "outside") return base;
    const parts: string[] = [];
    for (const argument of node.arguments.slice(1)) {
      const part = literal(argument);
      if (part === undefined) return { path: join(base.path, ...parts), listing: true };
      parts.push(part);
    }
    return {
      path: (method === "resolve" ? resolve : join)(base.path, ...parts),
      listing: base.listing,
    };
  }

  function unresolved(node: TypeScript.Node): void {
    const { line } = file.getLineAndCharacterOfPosition(node.getStart(file));
    results.push({ unresolved: `line ${line + 1}: ${node.getText(file).slice(0, 120)}` });
  }

  function visit(node: TypeScript.Node): void {
    if (ts.isImportDeclaration(node) || ts.isTypeNode(node) || ts.isBindingElement(node)) return;
    if (ts.isCallExpression(node)) {
      const property = ts.isPropertyAccessExpression(node.expression) ? node.expression : undefined;
      const receiver = property?.expression;
      const member = property?.name.text;
      const namespace = receiver && namespaces.get(receiver.getText(file));
      const callee =
        namespace && FILE_MODULE.test(namespace)
          ? member
          : fsCalls.get(node.expression.getText(file));
      const glob = unwrap(receiver);
      const isScan =
        (member === "scan" || member === "scanSync") &&
        glob !== undefined &&
        ts.isNewExpression(glob) &&
        globs.has(glob.expression.getText(file));
      const isListing = (callee !== undefined && LISTS.includes(callee)) || isScan;
      const isFile =
        (callee !== undefined && READS.includes(callee)) ||
        node.expression.getText(file) === "Bun.file";
      const writesOnly =
        (callee === "open" || callee === "openSync") &&
        /^[wa]x?$/.test(literal(node.arguments[1]) ?? "");
      if (isListing || (isFile && !writesOnly)) {
        let argument: TypeScript.Expression | undefined = node.arguments[0];
        if (isScan && argument && ts.isObjectLiteralExpression(argument)) {
          const option = argument.properties.find((item) => item.name?.getText(file) === "cwd");
          argument = option && ts.isPropertyAssignment(option) ? option.initializer : undefined;
        }
        const result =
          isScan && argument === undefined ? { path: cwd, listing: true } : pathOf(argument);
        if (result === undefined) unresolved(node);
        else if (result !== "outside") {
          results.push({ path: result.path, listing: isListing || result.listing });
        }
      }
    }
    if (
      ts.isIdentifier(node) &&
      (namespaces.has(node.text) || fsCalls.has(node.text) || processes.has(node.text)) &&
      fsCalls.get(node.text) !== "constants"
    ) {
      const parent = node.parent;
      const direct = ts.isCallExpression(parent) && parent.expression === node;
      const member =
        namespaces.has(node.text) &&
        ts.isPropertyAccessExpression(parent) &&
        parent.expression === node &&
        (parent.name.text === "constants" ||
          (ts.isCallExpression(parent.parent) && parent.parent.expression === parent));
      const declaration = ts.isVariableDeclaration(parent) && parent.name === node;
      const propertyName = ts.isPropertyAccessExpression(parent) && parent.name === node;
      if (!direct && !member && !declaration && !propertyName) unresolved(parent);
    }
    if (
      ts.isPropertyAccessExpression(node) &&
      node.getText(file) === "Bun.file" &&
      !(ts.isCallExpression(node.parent) && node.parent.expression === node)
    ) {
      unresolved(node);
    }
    // A dynamically imported filesystem module leaves no bindings this pass can check.
    if (
      ts.isCallExpression(node) &&
      node.expression.kind === ts.SyntaxKind.ImportKeyword &&
      node.arguments[0] &&
      (FILE_MODULE.test(literal(node.arguments[0]) ?? "") ||
        PROCESS_MODULE.test(literal(node.arguments[0]) ?? ""))
    ) {
      unresolved(node);
    }
    ts.forEachChild(node, visit);
  }
  visit(file);
  return results;
}
