// One syntax-tree pass for every source read by bun_timeouts.py. The compiler comes
// from the repository's pinned Bazel target, not a globally installed parser.
const { createHash } = require("node:crypto");
const fs = require("node:fs");
const ts = require(process.argv[2]);
const hooks = new Set(["beforeAll", "beforeEach", "afterEach", "afterAll"]);
const roots = new Set([...hooks, "test", "it", "describe", "setDefaultTimeout", "jest"]);
const retry = new Set(["retry", "repeat", "repeats"]);

function syntax(file, text) {
  const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
  const program = ts.createProgram(
    [file],
    { noLib: true, noResolve: true, allowJs: true },
    {
      getSourceFile: (name) => (name === file ? source : undefined),
      getDefaultLibFileName: () => "",
      writeFile: () => {},
      getCurrentDirectory: () => "",
      getDirectories: () => [],
      fileExists: (name) => name === file,
      readFile: (name) => (name === file ? text : undefined),
      getCanonicalFileName: (name) => name,
      useCaseSensitiveFileNames: () => true,
      getNewLine: () => "\n",
    }
  );
  return { source, types: program.getTypeChecker() };
}

function inlineFunction(node) {
  return node && (ts.isArrowFunction(node) || ts.isFunctionExpression(node));
}

function literalString(node) {
  return node && ts.isStringLiteralLike(node) ? node.text : null;
}

function memberName(node) {
  if (ts.isPropertyAccessExpression(node)) return node.name.text;
  if (ts.isElementAccessExpression(node)) return literalString(ts.skipOuterExpressions(node.argumentExpression));
  return null;
}

function outerUse(node) {
  while (node.parent?.expression === node && ts.skipOuterExpressions(node.parent) !== node.parent)
    node = node.parent;
  return node;
}

function callUsing(node) {
  const use = outerUse(node);
  return use.parent && ts.isCallExpression(use.parent) && use.parent.expression === use ? use.parent : null;
}

function valueImport(node, symbol) {
  if (!ts.isIdentifier(node)) return null;
  const binding = symbol(node)?.declarations?.[0];
  if (!binding || binding.isTypeOnly) return null;
  if (ts.isImportEqualsDeclaration(binding)) {
    const ref = binding.moduleReference;
    const module = ts.isExternalModuleReference(ref) ? literalString(ref.expression) : null;
    return module === null ? null : [module, null];
  }
  const clause = ts.isImportClause(binding) ? binding :
    ts.isImportSpecifier(binding) ? binding.parent.parent :
    ts.isNamespaceImport(binding) ? binding.parent : null;
  if (!clause || clause.isTypeOnly) return null;
  const module = literalString(clause.parent.moduleSpecifier);
  if (module === null) return null;
  return [module, ts.isImportSpecifier(binding) ? (binding.propertyName ?? binding.name).text :
    ts.isImportClause(binding) ? "default" : null];
}

function typeOnly(node) {
  return (ts.isTypeNode(node) && (!ts.isExpressionWithTypeArguments(node) || ts.isPartOfTypeNode(node))) ||
    ts.isInterfaceDeclaration(node) || ts.isTypeAliasDeclaration(node);
}

const consoleMethods = new Set(["log", "error", "warn", "info", "debug"]);
const bunMethods = new Set(["file", "sleep", "sleepSync"]);
const bunFileMethods = new Set(["arrayBuffer", "bytes", "exists", "json", "stream", "text"]);

function forwardingCall(body) {
  if (ts.isBlock(body)) {
    const statements = body.statements.filter((statement) => !ts.isVariableStatement(statement) &&
      !ts.isFunctionDeclaration(statement) && !ts.isEmptyStatement(statement) && !typeOnly(statement));
    if (statements.length !== 1) return null;
    const statement = statements[0];
    if (!ts.isExpressionStatement(statement) && !ts.isReturnStatement(statement)) return null;
    body = statement.expression;
  }
  if (!body) return null;
  let expr = ts.skipOuterExpressions(body);
  if (ts.isAwaitExpression(expr)) expr = ts.skipOuterExpressions(expr.expression);
  return ts.isCallExpression(expr) ? expr : null;
}

function dispatchAnalysis(source, types) {
  const symbol = (node) => types.getSymbolAtLocation(node);
  const memo = new Map();
  let writes;
  let globalWrites;
  function collectWrites(node) {
    if (ts.isIdentifier(node) && ts.isAssignmentTarget(node)) {
      const binding = ts.isShorthandPropertyAssignment(node.parent) ?
        types.getShorthandAssignmentValueSymbol(node.parent) : symbol(node);
      if (binding) writes.add(types.getExportSymbolOfSymbol(binding));
      else globalWrites.add(node.text);
    }
    if ((ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) && ts.isAssignmentTarget(node)) {
      const root = ts.skipOuterExpressions(node.expression);
      if (ts.isIdentifier(root) && !symbol(root)) globalWrites.add(root.text);
    }
    ts.forEachChild(node, collectWrites);
  }
  function ensureWrites() {
    if (writes) return;
    writes = new Set();
    globalWrites = new Set();
    collectWrites(source);
  }
  function unchanged(name) {
    if (name === undefined) return true;
    ensureWrites();
    const binding = symbol(name);
    return binding !== undefined && !writes.has(types.getExportSymbolOfSymbol(binding));
  }
  function fixedBuiltin(node, name) {
    if (!ts.isIdentifier(node) || node.text !== name || symbol(node)) return false;
    ensureWrites();
    return !globalWrites.has(name);
  }
  function bunExpectation(node) {
    while (memberName(node) !== null) node = ts.skipOuterExpressions(node.expression);
    if (!ts.isCallExpression(node)) return false;
    const callee = ts.skipOuterExpressions(node.expression);
    const imported = valueImport(callee, symbol);
    if (imported?.[0] === "bun:test" && imported[1] === "expect") return true;
    if (memberName(callee) !== "expect") return false;
    const namespace = valueImport(ts.skipOuterExpressions(callee.expression), symbol);
    return namespace?.[0] === "bun:test" && namespace[1] === null;
  }
  function fixedRuntimeCall(receiver, member) {
    if (consoleMethods.has(member) && fixedBuiltin(receiver, "console")) return true;
    if (bunMethods.has(member) && fixedBuiltin(receiver, "Bun")) return true;
    if (bunExpectation(receiver)) return true;
    if (!bunFileMethods.has(member) || !ts.isCallExpression(receiver)) return false;
    const file = ts.skipOuterExpressions(receiver.expression);
    return memberName(file) === "file" && fixedBuiltin(ts.skipOuterExpressions(file.expression), "Bun");
  }
  function target(node, seen = new Set()) {
    node = ts.skipOuterExpressions(node);
    if (inlineFunction(node)) return analyze(node);
    if (ts.isIdentifier(node)) {
      const binding = symbol(node);
      if (!binding || seen.has(binding)) return null;
      const imported = valueImport(node, symbol);
      if (imported) return imported[1] === null ? null : [imported];
      const decl = binding.valueDeclaration;
      if (!decl || !unchanged(node)) return null;
      if (ts.isFunctionDeclaration(decl) && decl.body) return analyze(decl);
      if (ts.isFunctionExpression(decl)) return analyze(decl);
      if (ts.isVariableDeclaration(decl) && decl.parent.flags & ts.NodeFlags.Const && decl.initializer) {
        const initializer = ts.skipOuterExpressions(decl.initializer);
        if (inlineFunction(initializer)) return analyze(initializer);
        if (!ts.isIdentifier(initializer)) return null;
        seen.add(binding);
        return target(initializer, seen);
      }
      return null;
    }
    const member = memberName(node);
    if (member === null) return null;
    const receiver = ts.skipOuterExpressions(node.expression);
    if (fixedRuntimeCall(receiver, member)) return [];
    const imported = valueImport(receiver, symbol);
    return imported?.[1] === null ? [[imported[0], member]] : null;
  }
  function analyze(fn) {
    if (memo.has(fn)) return memo.get(fn);
    memo.set(fn, null);
    if (source.parseDiagnostics.length || !fn.body) return null;
    const call = forwardingCall(fn.body);
    const result = call ? target(call.expression) : [];
    memo.set(fn, result);
    return result;
  }
  // What a literal callback can run: its own text, the fixed local functions it reaches, and the
  // modules of the imported bindings it names. Null when a name it reads is not a fixed function
  // (a mutable or data binding), so the caller compares the whole entry instead.
  function bodyInputs(callback) {
    const parts = [callback.getText(source)];
    const modules = new Set();
    const seen = new Set();
    let whole = source.parseDiagnostics.length > 0;
    function free(root) {
      function walk(node) {
        if (whole || typeOnly(node)) return;
        if (ts.isIdentifier(node)) {
          if ((ts.isPropertyAccessExpression(node.parent) || ts.isQualifiedName(node.parent)) &&
              node.parent.name === node) return;
          if (!ts.isShorthandPropertyAssignment(node.parent) && ts.isDeclarationName(node)) return;
          if (ts.isLabeledStatement(node.parent) || ts.isBreakOrContinueStatement(node.parent)) return;
          const binding = ts.isShorthandPropertyAssignment(node.parent) ?
            types.getShorthandAssignmentValueSymbol(node.parent) : symbol(node);
          if (!binding) {
            ensureWrites();
            if (globalWrites.has(node.text)) whole = true;
            else parts.push(`global:${node.text}`);
            return;
          }
          const decl = binding.valueDeclaration ?? binding.declarations?.[0];
          if (!decl) {
            whole = true;
            return;
          }
          if (decl.getSourceFile() === source && decl.pos >= root.pos && decl.end <= root.end) return;
          if (seen.has(binding)) return;
          seen.add(binding);
          const imported = valueImport(node, (item) => item === node ? binding : symbol(item));
          if (imported) {
            modules.add(imported[0]);
            parts.push(`import:${JSON.stringify(imported)}`);
            return;
          }
          if (!unchanged(node)) {
            whole = true;
            return;
          }
          if (ts.isFunctionDeclaration(decl) && decl.body) {
            parts.push(decl.getText(source));
            free(decl);
            return;
          }
          if (ts.isVariableDeclaration(decl) && decl.parent.flags & ts.NodeFlags.Const && decl.initializer &&
              inlineFunction(ts.skipOuterExpressions(decl.initializer))) {
            parts.push(decl.getText(source));
            free(decl.initializer);
            return;
          }
          whole = true;
          return;
        }
        ts.forEachChild(node, walk);
      }
      walk(root);
    }
    free(callback);
    return whole ? null : { text: JSON.stringify(parts), modules: [...modules].sort() };
  }
  return { analyze, unchanged, bodyInputs };
}

const fsModules = new Set(["fs", "fs/promises", "node:fs", "node:fs/promises"]);
const fileReaders = new Set([
  "access", "accessSync", "createReadStream", "exists", "existsSync", "lstat", "lstatSync",
  "open", "openSync", "readFile", "readFileSync", "readlink", "readlinkSync", "realpath", "realpathSync",
  "stat", "statSync",
]);
const unboundedReaders = new Set(["openAsBlob", "opendir", "opendirSync", "readdir", "readdirSync", "watch", "watchFile"]);
const processModules = new Set(["process", "node:process"]);
const unsafeProcessMembers = new Set(["chdir", "getBuiltinModule", "dlopen"]);
const unsafeGlobals = new Set(["eval", "fetch", "Function", "Worker", "Deno", "globalThis", "global", "module"]);
const bunValues = new Set(["env", "main", "revision", "version"]);
const unsafeModules = new Set([
  "bun", "bun:ffi", "bun:sqlite", "child_process", "module", "vm", "wasi", "worker_threads",
  "node:child_process", "node:module", "node:sqlite", "node:vm", "node:wasi", "node:worker_threads",
]);

function ownershipInputs(file, text) {
  const { source, types } = syntax(file, text);
  const symbol = (node) => types.getSymbolAtLocation(node);
  const valueSymbol = (node) => ts.isShorthandPropertyAssignment(node.parent) ?
    types.getShorthandAssignmentValueSymbol(node.parent) : symbol(node);
  const modules = new Set();
  const reads = new Set();
  const exported = new Map();
  let open = source.parseDiagnostics.length > 0;
  function edge(node, escapes = false) {
    const specifier = literalString(node);
    if (specifier === null) {
      open = true;
      return;
    }
    modules.add(specifier);
    if (unsafeModules.has(specifier) ||
        (escapes && (fsModules.has(specifier) || processModules.has(specifier)))) open = true;
  }
  function readPath(call) {
    const arg = call?.arguments[0];
    const path = arg ? literalString(ts.skipOuterExpressions(arg)) : null;
    if (path === null) open = true;
    else reads.add(path);
  }
  function staticMember(node) {
    const use = outerUse(node);
    return use.parent?.expression === use && memberName(use.parent) !== null ? use.parent : null;
  }
  function reference(node) {
    if (ts.isImportDeclaration(node.parent) || ts.isImportSpecifier(node.parent) ||
        ts.isImportClause(node.parent) || ts.isNamespaceImport(node.parent) ||
        ts.isImportEqualsDeclaration(node.parent) ||
        (!ts.isShorthandPropertyAssignment(node.parent) && ts.isDeclarationName(node))) return;
    if (ts.isPropertyAccessExpression(node.parent) && node.parent.name === node) return;
    const imported = valueImport(node, valueSymbol);
    const member = staticMember(node);
    const name = member && memberName(member);
    if (imported && fsModules.has(imported[0])) {
      if (imported[1] === null || imported[1] === "default") {
        const method = name === "promises" ? staticMember(member) : member;
        if (method && fileReaders.has(memberName(method))) readPath(callUsing(method));
        else open = true;
      } else if (fileReaders.has(imported[1])) readPath(callUsing(node));
      else open = true;
    } else if (imported && processModules.has(imported[0])) {
      if (unsafeProcessMembers.has(imported[1]) ||
          ((imported[1] === "default" || imported[1] === null) && (!member || unsafeProcessMembers.has(name))))
        open = true;
    } else if (node.text === "require") {
      const call = callUsing(node);
      if (call?.arguments.length === 1 && !valueSymbol(node))
        edge(ts.skipOuterExpressions(call.arguments[0]), true);
      else open = true;
    } else if (node.text === "Bun") {
      if (!member || valueSymbol(node) || ts.isWriteAccess(member)) open = true;
      else if (name === "file") readPath(callUsing(member));
      else if (!bunMethods.has(name) && !bunValues.has(name)) open = true;
    } else if (node.text === "process" && !valueSymbol(node)) {
      if (!member || unsafeProcessMembers.has(name)) open = true;
    } else if ((unsafeGlobals.has(node.text) || fileReaders.has(node.text) || unboundedReaders.has(node.text)) &&
        !valueSymbol(node)) open = true;
  }
  function captureExport(name, binding, fn) {
    if (name !== undefined) exported.set(name, exported.has(name) ? null : { binding, fn });
  }
  function visit(node) {
    if (typeOnly(node)) return;
    if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) {
      const clause = node.importClause ?? node.exportClause;
      const bindings = clause?.namedBindings ?? clause;
      if (node.isTypeOnly || clause?.isTypeOnly || (!clause?.name && bindings?.elements?.length &&
          bindings.elements.every((item) => item.isTypeOnly))) return;
      if (node.moduleSpecifier) edge(node.moduleSpecifier, ts.isExportDeclaration(node));
      else if (ts.isImportDeclaration(node)) open = true;
      else if (bindings && ts.isNamedExports(bindings)) {
        for (const specifier of bindings.elements) {
          if (specifier.isTypeOnly) continue;
          const local = types.getExportSpecifierLocalTargetSymbol(specifier);
          const imported = valueImport(specifier.propertyName ?? specifier.name, () => local);
          if (imported && (fsModules.has(imported[0]) || processModules.has(imported[0]))) open = true;
        }
      }
      return;
    }
    if (ts.isImportEqualsDeclaration(node)) {
      if (node.isTypeOnly) return;
      if (ts.isExternalModuleReference(node.moduleReference)) edge(node.moduleReference.expression);
      else open = true;
      return;
    }
    if (node.kind === ts.SyntaxKind.ImportKeyword || ts.isWithStatement(node) ||
        (ts.isMetaProperty(node) && memberName(node.parent) !== "url")) open = true;
    const member = memberName(node);
    if (fileReaders.has(member) || unboundedReaders.has(member)) {
      const receiver = ts.skipOuterExpressions(node.expression);
      const base = memberName(receiver) === "promises" ? ts.skipOuterExpressions(receiver.expression) : receiver;
      if (!fsModules.has(valueImport(base, symbol)?.[0])) open = true;
    }
    if (ts.isIdentifier(node)) reference(node);
    if (node.parent === source && node.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.ExportKeyword)) {
      if (ts.isFunctionDeclaration(node) && node.body) {
        const name = node.modifiers.some((modifier) => modifier.kind === ts.SyntaxKind.DefaultKeyword) ?
          "default" : node.name?.text;
        captureExport(name, node.name, node);
      } else if (ts.isVariableStatement(node) && (node.declarationList.flags & ts.NodeFlags.Const)) {
        for (const decl of node.declarationList.declarations) {
          if (!ts.isIdentifier(decl.name) || !decl.initializer) continue;
          const fn = ts.skipOuterExpressions(decl.initializer);
          if (inlineFunction(fn)) captureExport(decl.name.text, decl.name, fn);
        }
      }
    }
    ts.forEachChild(node, visit);
  }
  visit(source);
  const functions = Object.create(null);
  if (!open && exported.size) {
    const dispatch = dispatchAnalysis(source, types);
    for (const name of [...exported.keys()].sort()) {
      const entry = exported.get(name);
      if (!entry || !dispatch.unchanged(entry.binding)) continue;
      const imports = dispatch.analyze(entry.fn);
      if (imports !== null) functions[name] = imports;
    }
  }
  return { modules: [...modules].sort(), reads: [...reads].sort(), open, functions };
}

function scan(file, text, positions = []) {
  const { source, types } = syntax(file, text);
  const dispatch = dispatchAnalysis(source, types);
  const symbol = (node) => types.getSymbolAtLocation(node);
  const valueSymbol = (node) => ts.isShorthandPropertyAssignment(node.parent) && node.parent.name === node
    ? types.getShorthandAssignmentValueSymbol(node.parent) : symbol(node);
  const aliases = new Map();
  const binds = [];
  const calls = [];
  const problems = [];
  let computedNames = false;
  const literalTimeouts = new Set();
  let hasLiteralCallbacks = false;
  const occurrence = new Map();
  const suitePositions = new Map();
  const functionPositions = new Map();
  const bindingWrites = new Set();
  const lineOf = (node) => source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  const simple = (node) =>
    node && (ts.isIdentifier(node) || ts.isStringLiteral(node)) ? node.text : null;
  function nextOrdinal(table, key) {
    const count = (table.get(key) ?? 0) + 1;
    table.set(key, count);
    return count;
  }
  function directModule(expr) {
    if (expr && ts.isAwaitExpression(expr)) expr = expr.expression;
    if (
      expr &&
      ts.isCallExpression(expr) &&
      expr.arguments.length === 1 &&
      expr.expression.kind === ts.SyntaxKind.ImportKeyword
    ) {
      return simple(expr.arguments[0]);
    }
  }
  function callee(expr) {
    if (directModule(expr) === "bun:test") return "*";
    if (ts.isIdentifier(expr)) return aliases.get(symbol(expr));
    if (ts.isPropertyAccessExpression(expr) || ts.isElementAccessExpression(expr)) {
      const left = callee(expr.expression);
      const right = simple(expr.name ?? expr.argumentExpression);
      return left
        ? left === "*"
          ? (right ?? "unknown")
          : `${left}.${right ?? "unknown"}`
        : undefined;
    }
    if (ts.isCallExpression(expr)) return callee(expr.expression);
    if (ts.isParenthesizedExpression(expr)) return callee(expr.expression);
    return undefined;
  }
  function collect(node) {
    if (ts.isImportDeclaration(node)) {
      const name = simple(node.moduleSpecifier);
      if (
        name &&
        /(?:^|\/)bazel\/bun\/case-hook(?:\.ts)?$/.test(name) &&
        node.importClause?.namedBindings &&
        ts.isNamedImports(node.importClause.namedBindings)
      ) {
        for (const item of node.importClause.namedBindings.elements) {
          if (simple(item.propertyName ?? item.name) === "caseHookTimeout")
            aliases.set(symbol(item.name), "caseHookTimeout");
        }
      }
      if (
        name === "./test-limit" &&
        node.importClause?.namedBindings &&
        ts.isNamedImports(node.importClause.namedBindings)
      ) {
        for (const item of node.importClause.namedBindings.elements) {
          const builtin = simple(item.propertyName ?? item.name);
          if (builtin === "rowWithLimit") aliases.set(symbol(item.name), builtin);
        }
      }
      if (name === "@legion/test-fixtures/deadline" && !node.importClause?.isTypeOnly) {
        const binding = node.importClause?.namedBindings;
        if (binding && ts.isNamedImports(binding)) {
          for (const item of binding.elements) {
            if (!item.isTypeOnly && simple(item.propertyName ?? item.name) === "isParallelWorker") {
              aliases.set(symbol(item.name), "isParallelWorker");
            }
          }
        }
      }
      if (name === "bun:test" && !node.importClause?.isTypeOnly) {
        const binding = node.importClause?.namedBindings;
        if (binding && ts.isNamespaceImport(binding)) aliases.set(symbol(binding.name), "*");
        if (binding && ts.isNamedImports(binding)) {
          for (const item of binding.elements)
            if (!item.isTypeOnly)
              aliases.set(symbol(item.name), simple(item.propertyName ?? item.name));
        }
      }
    }
    if (positions.length && ts.isIdentifier(node) && ts.isWriteAccess(node)) bindingWrites.add(valueSymbol(node));
    if (ts.isVariableDeclaration(node) && node.initializer) binds.push(node);
    ts.forEachChild(node, collect);
  }
  collect(source);
  for (const node of binds) {
    const value = callee(node.initializer);
    if (!value) continue;
    if (ts.isIdentifier(node.name)) {
      aliases.set(symbol(node.name), value);
    } else if (ts.isObjectBindingPattern(node.name)) {
      for (const item of node.name.elements) {
        if (!ts.isIdentifier(item.name)) continue;
        const property = simple(item.propertyName ?? item.name);
        aliases.set(symbol(item.name), value === "*" ? property : `${value}.${property}`);
      }
    }
  }
  function initializer(operand) {
    const declaration = ts.isIdentifier(operand) && symbol(operand)?.valueDeclaration;
    return declaration &&
      ts.isVariableDeclaration(declaration) &&
      declaration.parent.flags & ts.NodeFlags.Const
      ? declaration.initializer
      : undefined;
  }
  function singleParameter(fn) {
    if (fn.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.AsyncKeyword) ||
        fn.asteriskToken || fn.parameters.length !== 1) return null;
    const [param] = fn.parameters;
    return ts.isIdentifier(param.name) && !param.initializer && !param.dotDotDotToken ? param.name : null;
  }

  function literalOf(node) {
    if (!node || !ts.isNumericLiteral(node)) return null;
    const raw = node.getText(source);
    return /^[0-9][0-9_]*$/.test(raw) ? Number(raw.replaceAll("_", "")) : null;
  }
  function resolvedOf(node, remaining = 8) {
    if (!node || !remaining) return null;
    const literal = literalOf(node);
    if (literal !== null) return literal;
    if (ts.isParenthesizedExpression(node) || ts.isAsExpression(node))
      return resolvedOf(node.expression, remaining - 1);
    if (ts.isBinaryExpression(node)) {
      const left = resolvedOf(node.left, remaining - 1);
      const right = resolvedOf(node.right, remaining - 1);
      if (left === null || right === null) return null;
      if (node.operatorToken.kind === ts.SyntaxKind.AsteriskToken) return left * right;
      if (node.operatorToken.kind === ts.SyntaxKind.PlusToken) return left + right;
    }
    return resolvedOf(initializer(node), remaining - 1);
  }
  function sourcePosition(node) {
    const { line, character } = source.getLineAndCharacterOfPosition(node.getStart(source));
    return [line + 1, character + 1];
  }
  function statementCall(statement) {
    return statement && ts.isExpressionStatement(statement) && ts.isCallExpression(statement.expression)
      ? statement.expression : null;
  }
  function namedImport(node) {
    const spec = ts.isIdentifier(node) && symbol(node)?.declarations?.[0];
    if (!spec || !ts.isImportSpecifier(spec) || spec.isTypeOnly || spec.parent.parent.isTypeOnly) return null;
    const declaration = spec.parent.parent.parent;
    const module = ts.isImportDeclaration(declaration) && simple(declaration.moduleSpecifier);
    return module ? [module, (spec.propertyName ?? spec.name).text] : null;
  }
  function leadingImport() {
    const call = statementCall(source.statements.find((statement) => !ts.isImportDeclaration(statement) &&
      !ts.isInterfaceDeclaration(statement) && !ts.isTypeAliasDeclaration(statement)));
    if (!call || call.arguments.length !== 1 || ts.isSpreadElement(call.arguments[0])) return null;
    const binding = namedImport(call.expression);
    if (!binding) return null;
    const argument = ts.skipOuterExpressions(call.arguments[0]);
    return { binding, caller: sourcePosition(call), number: resolvedOf(argument), constant: namedImport(argument) };
  }
  function phaseExports() {
    const constants = Object.create(null);
    const functions = Object.create(null);
    for (const statement of source.statements) {
      if (!statement.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.ExportKeyword) ||
          statement.modifiers.some((modifier) => modifier.kind === ts.SyntaxKind.DefaultKeyword)) continue;
      if (ts.isVariableStatement(statement) && statement.declarationList.flags & ts.NodeFlags.Const) {
        for (const declaration of statement.declarationList.declarations) {
          if (ts.isIdentifier(declaration.name) && !bindingWrites.has(symbol(declaration.name)))
            constants[declaration.name.text] = resolvedOf(declaration.initializer);
        }
      } else if (ts.isFunctionDeclaration(statement) && statement.name && statement.body) {
        const param = singleParameter(statement);
        const [first, ...remaining] = statement.body.statements;
        const setter = statementCall(first);
        const setterImport = setter && namedImport(setter.expression);
        if (!param || bindingWrites.has(symbol(param)) || bindingWrites.has(symbol(statement.name)) ||
            setterImport?.[0] !== "bun:test" || setterImport[1] !== "setDefaultTimeout" ||
            setter.arguments.length !== 1 ||
            !ts.isIdentifier(setter.arguments[0]) || symbol(setter.arguments[0]) !== symbol(param)) continue;
        const next = remaining.find((item) => !ts.isVariableStatement(item) ||
          item.declarationList.declarations.some((decl) => !ts.isIdentifier(decl.name) || decl.initializer));
        const hook = statementCall(next);
        const hookImport = hook && namedImport(hook.expression);
        if (hookImport?.[0] === "bun:test" && hooks.has(hookImport[1]))
          functions[statement.name.text] = {
            setter: sourcePosition(setter), hook: sourcePosition(hook), name: hookImport[1],
          };
      }
    }
    return { constants, functions };
  }

  function hookMap(operand) {
    if (!operand) return null;
    const call = initializer(operand) ?? operand;
    if (
      !ts.isCallExpression(call) ||
      callee(call.expression) !== "caseHookTimeout" ||
      call.arguments.length !== 1
    )
      return null;
    const [argument] = call.arguments;
    if (!ts.isObjectLiteralExpression(argument)) return null;
    const limits = Object.create(null);
    for (const prop of argument.properties) {
      const key = simple(prop.name);
      const value = ts.isPropertyAssignment(prop) ? literalOf(prop.initializer) : null;
      if (
        !key?.startsWith("//") ||
        value === null ||
        value < 1 ||
        value >= 2 ** 32 ||
        Object.hasOwn(limits, key)
      )
        return null;
      limits[key] = value;
    }
    return limits;
  }
  function preloadMode(node, directScope, phase) {
    if (!ts.isExpressionStatement(node.parent)) return null;
    const container = node.parent.parent;
    if (container === directScope && phase.count === 1 && phase.scopes.length === 1) return "suite";
    if (container === source) return "always";
    const guard = ts.isBlock(container) ? container.parent : container;
    const branch = guard === container ? node.parent : container;
    if (!ts.isIfStatement(guard) || guard.parent !== source) return null;
    const condition = ts.skipParentheses(guard.expression);
    if (condition.kind === ts.SyntaxKind.TrueKeyword)
      return guard.thenStatement === branch ? "always" : null;
    if (condition.kind === ts.SyntaxKind.FalseKeyword)
      return guard.elseStatement === branch ? "always" : null;
    return guard.thenStatement === branch &&
      ts.isCallExpression(condition) &&
      condition.arguments.length === 0 &&
      callee(condition.expression) === "isParallelWorker"
      ? "parallel"
      : null;
  }

  function statementExecution(node, scope) {
    let statement = node.parent;
    if (!scope || !ts.isExpressionStatement(statement)) return null;
    while (statement.parent !== scope) {
      const branch = ts.isBlock(statement.parent) ? statement.parent : statement;
      const guard = branch.parent;
      if (!ts.isIfStatement(guard) || (branch !== guard.thenStatement && branch !== guard.elseStatement))
        return null;
      const condition = ts.skipParentheses(guard.expression);
      if (condition.kind !== ts.SyntaxKind.TrueKeyword && condition.kind !== ts.SyntaxKind.FalseKeyword)
        return null;
      if ((condition.kind === ts.SyntaxKind.TrueKeyword) !== (branch === guard.thenStatement)) return 0;
      statement = guard;
    }
    return 1;
  }

  function tableRegistration(node) {
    const factory = node.expression;
    if (!ts.isCallExpression(factory) || factory.arguments.length !== 1 ||
        !callee(factory.expression)?.endsWith(".each"))
      return null;
    const rows = ts.skipOuterExpressions(factory.arguments[0]);
    if (!ts.isArrayLiteralExpression(rows) || rows.elements.some(ts.isSpreadElement)) return null;
    // Bun reports the closing parenthesis of the table factory as the registration site.
    const { line, character } = source.getLineAndCharacterOfPosition(factory.end - 1);
    return { site: [line + 1, character + 1], count: rows.elements.length };
  }

  function phaseExecution(containerCount, statementCount) {
    if (containerCount === 0 || statementCount === 0) return 0;
    return containerCount === 1 ? statementCount : null;
  }

  function directBunCall(node, api) {
    const imported = namedImport(node.expression);
    return !node.questionDotToken && imported?.[0] === "bun:test" && imported[1] === api;
  }

  // `test.skipIf(<condition>)(...)` written on the bun:test import itself. The condition decides
  // only whether the case runs, never which callback or timeout it takes. Bun reports the closing
  // parenthesis of `skipIf(...)` as the registration site. A stored `skipIf` alias is no such call.
  function inlineSkipIf(node, api) {
    const factory = node.expression;
    if (node.questionDotToken || !ts.isCallExpression(factory) || factory.questionDotToken ||
        factory.arguments.length !== 1 || ts.isSpreadElement(factory.arguments[0])) return null;
    const member = factory.expression;
    if (!ts.isPropertyAccessExpression(member) || member.questionDotToken || member.name.text !== "skipIf") return null;
    const imported = namedImport(member.expression);
    if (imported?.[0] !== "bun:test" || !["test", "it"].includes(imported[1]) || api !== `${imported[1]}.skipIf`)
      return null;
    const { line, character } = source.getLineAndCharacterOfPosition(factory.end - 1);
    return [line + 1, character + 1];
  }

  function lexicalPath(node) {
    const path = [];
    while (node !== source) {
      let index = 0;
      const found = ts.forEachChild(node.parent, (child) => {
        if (child === node) return true;
        index++;
      });
      if (!found) return null;
      path.push(index);
      node = node.parent;
    }
    return path.reverse();
  }

  function registrationContext() {
    if (!hasLiteralCallbacks || source.parseDiagnostics.length) return null;
    const transformed = ts.transform(source, [(context) => (root) => {
      function visit(node) {
        const next = ts.visitEachChild(node, visit, context);
        if (!literalTimeouts.has(node)) return next;
        return ts.factory.updateCallExpression(next, next.expression, next.typeArguments, next.arguments.slice(0, -1));
      }
      return ts.visitNode(root, visit);
    }]);
    const normalized = ts.createPrinter().printFile(transformed.transformed[0]);
    transformed.dispose();
    return createHash("sha256").update(normalized).digest("hex");
  }

  // `dirty` says that an enclosing describe's name is one the code computes, so no name under
  // it is the literal registration of a case.
  function inspect(node, scopes = [], dirty = false, placement = [], context = [], directScope = source,
    phase = { count: 1, scopes: [], literalScopes: true }) {
    const within = (child) => inspect(child, scopes, dirty, placement, context, directScope, phase);
    if (ts.isFunctionLike(node) && node.body) {
      const name = simple(node.name) ??
        (ts.isVariableDeclaration(node.parent) ? simple(node.parent.name) : null);
      const declaration = ts.isFunctionDeclaration(node) && node.parent === source
        ? name : [ts.SyntaxKind[node.kind], name];
      const ordinal = nextOrdinal(functionPositions, JSON.stringify([context, declaration]));
      const nested = [...context, [declaration, ordinal]];
      return ts.forEachChild(node, (child) =>
        inspect(child, scopes, dirty, placement, nested, null,
          { count: null, scopes: phase.scopes, literalScopes: false }));
    }
    if (!ts.isCallExpression(node)) return ts.forEachChild(node, within);
    const api = callee(node.expression);
    const [root, modifier] = api?.split(".") ?? [];
    if (
      !api &&
      ["test", "it", "describe"].includes(simple(node.expression)) &&
      !symbol(node.expression)
    ) {
      computedNames = true;
    }
    if (
      !roots.has(root) ||
      (modifier &&
        /^(?:each|if|skipIf|todoIf|failingIf|serialIf|concurrentIf)$/.test(modifier) &&
        !ts.isCallExpression(node.expression))
    ) {
      return ts.forEachChild(node, within);
    }
    const [title, body, third] = node.arguments;
    const isFunction = (argument) =>
      argument &&
      (ts.isArrowFunction(argument) ||
        ts.isFunctionExpression(argument) ||
        (ts.isIdentifier(argument) &&
          types.getSignaturesOfType(types.getTypeAtLocation(argument), ts.SignatureKind.Call)
            .length > 0));
    const callbackSlot = isFunction(title) ? 0 : !isFunction(body) && isFunction(third) ? 2 : 1;
    const optionsSlot = callbackSlot === 2 ? 1 : callbackSlot + 1;
    const label =
      title && (ts.isStringLiteral(title) || ts.isNoSubstitutionTemplateLiteral(title))
        ? title.text
        : (title?.getText(source) ?? "");
    const kind = hooks.has(root)
      ? "hook"
      : root === "setDefaultTimeout" || api === "jest.setTimeout"
        ? "default"
        : root === "test" || root === "it"
          ? "row"
          : root === "describe"
            ? "describe"
            : null;
    if (!kind) {
      return ts.forEachChild(node, within);
    }
    const computedName =
      (kind === "row" || kind === "describe") &&
      (api.split(".").includes("each") ||
        !title ||
        !(ts.isStringLiteral(title) || ts.isNoSubstitutionTemplateLiteral(title)));
    if (computedName) {
      computedNames = true;
    }
    const table = kind === "row" && api.split(".").includes("each");
    const slot = kind === "hook" ? 1 : kind === "default" ? 0 : optionsSlot;
    let operand = node.arguments[slot];
    const spread = node.arguments.find(ts.isSpreadElement);
    const spreadCall =
      spread &&
      ts.isCallExpression(spread.expression) &&
      callee(spread.expression.expression) === "rowWithLimit"
        ? spread.expression
        : undefined;
    const spreadRaw = spreadCall
      ? `rowWithLimit(${spreadCall.arguments
          .slice(1)
          .map((wait) => wait.getText(source))
          .join(", ")})`
      : spread?.getText(source);
    if (operand && ts.isObjectLiteralExpression(operand)) {
      let found;
      for (const prop of operand.properties) {
        const key = simple(prop.name);
        if (retry.has(key))
          problems.push(`${file}:${lineOf(prop)}: Bun retries/repeats are not allowed`);
        if (!key)
          problems.push(
            `${file}:${lineOf(prop)}: computed or spread Bun test options are not allowed`
          );
        if (key === "timeout") {
          if (found) problems.push(`${file}:${lineOf(prop)}: duplicate Bun timeout property`);
          found = ts.isPropertyAssignment(prop) ? prop.initializer : prop;
        }
      }
      operand = found;
    }
    if (kind === "describe") {
      const { line, character } = source.getLineAndCharacterOfPosition(node.getStart(source));
      const count = phaseExecution(phase.count, api === "describe" ? statementExecution(node, directScope) : null);
      const literalScopes = phase.literalScopes && !computedName && directBunCall(node, "describe") &&
        inlineFunction(node.arguments[callbackSlot]) && !spread;
      const suitePhase = { count, scopes: [...phase.scopes, [line + 1, character + 1]], literalScopes };
      if (operand)
        problems.push(
          `${file}:${lineOf(node)}: put timeouts on the Bun hook or case, not describe`
        );
      const ordinal = nextOrdinal(suitePositions, JSON.stringify([context, placement]));
      node.arguments.forEach((arg, index) => {
        if (index !== callbackSlot || !ts.isFunctionLike(arg) || !arg.body) {
          within(arg);
          return;
        }
        ts.forEachChild(arg, (child) => {
          if (child === arg.body)
            inspect(child, [...scopes, label], dirty || computedName, [...placement, [label, ordinal]],
              context, arg.body, suitePhase);
          else within(child);
        });
      });
      return;
    }
    if (api.split(".").includes("unknown"))
      problems.push(`${file}:${lineOf(node)}: computed Bun test method is not allowed`);
    // Static timeout checks track positions within each describe path and hook phase.
    const identity =
      kind === "hook" || kind === "default"
        ? [...scopes, root]
        : table
          ? [...scopes, label, "each"]
          : [...scopes, label];
    const key = JSON.stringify([kind, ...identity]);
    const ordinal = (occurrence.get(key) ?? 0) + 1;
    occurrence.set(key, ordinal);
    const raw = spreadRaw ?? operand?.getText(source) ?? null;
    const literal = spreadRaw === undefined ? literalOf(operand) : null;
    const resolved = spreadRaw === undefined ? resolvedOf(operand) : null;
    const scopeCall = kind === "hook" && scopes.length ? directScope?.parent?.parent : null;
    const scopePosition = scopeCall && ts.isCallExpression(scopeCall)
      ? source.getLineAndCharacterOfPosition(scopeCall.getStart(source))
      : null;
    const phaseCalls = phaseExecution(phase.count, statementExecution(node, directScope));
    const callback = kind === "hook" ? title : node.arguments[callbackSlot];
    const skipIfSite = kind === "row" ? inlineSkipIf(node, api) : null;
    const directLiteral = (kind === "hook" || kind === "row") && phase.literalScopes && phaseCalls === 1 &&
      !computedName && !spread && (directBunCall(node, api) || skipIfSite !== null) && inlineFunction(callback);
    const path = directLiteral ? lexicalPath(node) : null;
    const literalCallback = path === null ? null : [kind === "hook" ? root : label, callback.getText(source), path];
    const importedDispatch = literalCallback === null ? null : dispatch.analyze(callback);
    if (path !== null) {
      hasLiteralCallbacks = true;
      if (operand && node.arguments.at(-1) === operand && ts.isNumericLiteral(ts.skipOuterExpressions(operand)))
        literalTimeouts.add(node);
    }
    calls.push({
      kind,
      table,
      // Whether this call's own name, or an enclosing describe's, is one the code computes: a
      // case the source does not name literally is no literal registration of that case.
      computed: computedName || dirty,
      key: JSON.stringify([...identity, ordinal]),
      id: [file, ...scopes, label],
      phaseRegistration: {
        calls: phaseCalls,
        scopes: phase.scopes,
        table: table ? tableRegistration(node) : null,
      },
      registrationContext: context.length ? JSON.stringify(context) : null,
      suitePlacement: JSON.stringify(placement),
      scopeSite: scopePosition ? [scopePosition.line + 1, scopePosition.character + 1] : null,
      directStatement: ts.isExpressionStatement(node.parent) && node.parent.parent === directScope,
      literalCallback,
      ...(literalCallback === null ? {} : {
        dispatch: importedDispatch === null,
        ...(importedDispatch?.length ? { importedDispatch } : {}),
        bodyInputs: dispatch.bodyInputs(callback),
      }),
      raw,
      literal,
      resolved,
      preloadMode: kind === "default" ? preloadMode(node, directScope, phase) : null,
      map: kind === "hook" ? hookMap(operand) : null,
      line: skipIfSite?.[0] ?? lineOf(node),
      column: skipIfSite?.[1] ?? source.getLineAndCharacterOfPosition(node.getStart(source)).character + 1,
    });
    node.arguments.forEach((arg) => within(arg));
  }
  inspect(source);
  return {
    calls,
    problems,
    literalContext: registrationContext(),
    leadingImport: positions.length ? leadingImport() : null,
    phaseExports: positions.length ? phaseExports() : null,
    // Whether any name of this file is one the code computes. The rows below are the ones the
    // source does name literally, which a file with a computed name beside them still has: only
    // the computed name is left out, not every literal name beside it.
    computedNames,
    staticRows: calls
      .filter((call) => call.kind === "row" && !call.computed)
      .map((call) => call.id),
  };
}

function answers(input, ownership) {
  return Object.fromEntries(Object.entries(input).map(([key, [file, text, positions]]) =>
    [key, ownership ? ownershipInputs(file, text) : scan(file, text, positions)]));
}

// The tests load this file once through bun-ast-server.cjs and ask it for many batches.
if (require.main === module)
  process.stdout.write(JSON.stringify(
    answers(JSON.parse(fs.readFileSync(0, "utf8")), process.argv[3] === "--ownership-inputs")));
else module.exports = { answers };
