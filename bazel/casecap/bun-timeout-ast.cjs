// One syntax-tree pass for every source read by bun_timeouts.py. The compiler comes
// from the repository's pinned Bazel target, not a globally installed parser.
const fs = require("node:fs");
const ts = require(process.argv[2]);
const input = JSON.parse(fs.readFileSync(0, "utf8"));
const hooks = new Set(["beforeAll", "beforeEach", "afterEach", "afterAll"]);
const roots = new Set([...hooks, "test", "it", "describe", "setDefaultTimeout", "jest"]);
const retry = new Set(["retry", "repeat", "repeats"]);

function scan(file, text) {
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
  const types = program.getTypeChecker();
  const symbol = (node) => types.getSymbolAtLocation(node);
  const aliases = new Map();
  const binds = [];
  const callNodes = [];
  const calls = [];
  const problems = [];
  let computedNames = false;
  const occurrence = new Map();
  const lineOf = (node) => source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  const simple = (node) =>
    node && (ts.isIdentifier(node) || ts.isStringLiteral(node)) ? node.text : null;
  function directModule(expr) {
    if (expr && ts.isAwaitExpression(expr)) expr = expr.expression;
    if (
      expr &&
      ts.isCallExpression(expr) &&
      expr.arguments.length === 1 &&
      (expr.expression.kind === ts.SyntaxKind.ImportKeyword ||
        simple(expr.expression) === "require")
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
    return directModule(expr) === "bun:test" ? "*" : undefined;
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
    if (ts.isVariableDeclaration(node) && node.initializer) binds.push(node);
    if (ts.isCallExpression(node)) callNodes.push(node);
    ts.forEachChild(node, collect);
  }
  collect(source);
  for (let updated = true; updated; ) {
    updated = false;
    for (const node of binds) {
      const value = callee(node.initializer);
      if (!value) continue;
      for (const [name, key] of ts.isObjectBindingPattern(node.name)
        ? node.name.elements.map((item) => [
            item.name,
            value === "*"
              ? simple(item.propertyName ?? item.name)
              : `${value}.${simple(item.propertyName ?? item.name)}`,
          ])
        : [[node.name, value]]) {
        if (!ts.isIdentifier(name) || aliases.has(symbol(name))) continue;
        aliases.set(symbol(name), key);
        updated = true;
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
  function registrationApi(node) {
    const api = callee(node.expression);
    const [root, modifier] = api?.split(".") ?? [];
    if (
      roots.has(root) &&
      !(
        modifier &&
        /^(?:each|if|skipIf|todoIf|failingIf|serialIf|concurrentIf)$/.test(modifier) &&
        !ts.isCallExpression(node.expression)
      )
    )
      return api;
  }
  function callbackIndex([title, body, third]) {
    const isFunction = (argument) =>
      argument &&
      (ts.isArrowFunction(argument) ||
        ts.isFunctionExpression(argument) ||
        (ts.isIdentifier(argument) &&
          types.getSignaturesOfType(types.getTypeAtLocation(argument), ts.SignatureKind.Call)
            .length > 0));
    return isFunction(title) ? 0 : !isFunction(body) && isFunction(third) ? 2 : 1;
  }
  function resolveCallback(node) {
    const references = new Set();
    let exported = false;
    while (node) {
      if (ts.isParenthesizedExpression(node)) {
        node = node.expression;
        continue;
      }
      if (ts.isArrowFunction(node) || ts.isFunctionExpression(node))
        return { callback: node, references, exported };
      if (!ts.isIdentifier(node) || references.has(node)) return;
      const declaration = symbol(node)?.valueDeclaration;
      if (!declaration) return;
      references.add(node);
      references.add(declaration.name);
      exported ||= Boolean(ts.getCombinedModifierFlags(declaration) & ts.ModifierFlags.Export);
      if (ts.isFunctionDeclaration(declaration) && declaration.body)
        return { callback: declaration, references, exported };
      node = initializer(node);
    }
  }
  const registrations = new Map();
  const describeCallbacks = new Map();
  const namedCallbacks = new Set();
  const escapedCallbacks = new Set();
  const callbackReferences = new Set();
  const callbackBindings = new Map();
  const callbackNames = new Set();
  for (const node of callNodes) {
    const api = registrationApi(node);
    if (!api) continue;
    registrations.set(node, api);
    if (api.split(".")[0] !== "describe") continue;
    const found = resolveCallback(node.arguments[callbackIndex(node.arguments)]);
    if (!found) continue;
    const { callback, references, exported } = found;
    const inline = references.size === 0;
    describeCallbacks.set(node, { callback, inline });
    if (inline) continue;
    namedCallbacks.add(callback);
    if (exported) escapedCallbacks.add(callback);
    for (const use of references) {
      callbackReferences.add(use);
      callbackBindings.set(symbol(use), callback);
      callbackNames.add(use.text);
    }
  }
  function findOtherUses(node) {
    if (ts.isExportSpecifier(node)) {
      const declaration = node.parent.parent;
      if (!node.isTypeOnly && !declaration.isTypeOnly && !declaration.moduleSpecifier) {
        const callback = callbackBindings.get(types.getExportSpecifierLocalTargetSymbol(node));
        if (callback) escapedCallbacks.add(callback);
      }
      return;
    }
    if (ts.isIdentifier(node) && callbackNames.has(node.text) && !callbackReferences.has(node)) {
      const binding = ts.isShorthandPropertyAssignment(node.parent)
        ? types.getShorthandAssignmentValueSymbol(node.parent)
        : symbol(node);
      const callback = callbackBindings.get(binding);
      if (callback) escapedCallbacks.add(callback);
    }
    ts.forEachChild(node, findOtherUses);
  }
  if (namedCallbacks.size) findOtherUses(source);
  const activeCallbacks = new Set();
  const functionContexts = new Map();
  const functionOccurrences = new Map();
  function functionContext(node, enclosing) {
    const contexts = functionContexts.get(node) ?? new Map();
    functionContexts.set(node, contexts);
    if (!contexts.has(enclosing)) contexts.set(enclosing, { node, enclosing });
    return contexts.get(enclosing);
  }
  function opaqueFunctionPath(context) {
    if (context === null) return [];
    if (!context.parts) {
      const { node, enclosing } = context;
      const parents = opaqueFunctionPath(enclosing);
      const name =
        simple(node.name) ?? (ts.isVariableDeclaration(node.parent) ? simple(node.parent.name) : null);
      const key = JSON.stringify([parents, name]);
      const ordinal = (functionOccurrences.get(key) ?? 0) + 1;
      functionOccurrences.set(key, ordinal);
      context.parts = [...parents, [name, ordinal]];
    }
    return context.parts;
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
  function preloadMode(node) {
    if (!ts.isExpressionStatement(node.parent)) return null;
    const container = node.parent.parent;
    if (container === source) return "always";
    const guard = ts.isBlock(container) ? container.parent : container;
    const branch = guard === container ? node.parent : container;
    if (!ts.isIfStatement(guard) || guard.parent !== source || guard.thenStatement !== branch)
      return null;
    const condition = guard.expression;
    return ts.isCallExpression(condition) &&
      condition.arguments.length === 0 &&
      callee(condition.expression) === "isParallelWorker"
      ? "parallel"
      : null;
  }

  function inspect(node, scopes = [], directScope = source, context = null) {
    const inspectWithinScope = (child) => inspect(child, scopes, directScope, context);
    if (ts.isFunctionLike(node) && node.body) {
      if (namedCallbacks.has(node) && !escapedCallbacks.has(node)) return;
      const opaque = functionContext(node, context);
      return ts.forEachChild(node, (child) => inspect(child, scopes, null, opaque));
    }
    if (!ts.isCallExpression(node)) return ts.forEachChild(node, inspectWithinScope);
    const api = registrations.get(node);
    if (!api) {
      if (["test", "it", "describe"].includes(simple(node.expression)) && !symbol(node.expression))
        computedNames = true;
      return ts.forEachChild(node, inspectWithinScope);
    }
    const [root] = api.split(".");
    const [title] = node.arguments;
    const callbackSlot = callbackIndex(node.arguments);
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
    if (!kind) return ts.forEachChild(node, inspectWithinScope);
    if (
      (kind === "row" || kind === "describe") &&
      (api.split(".").includes("each") ||
        !title ||
        !(ts.isStringLiteral(title) || ts.isNoSubstitutionTemplateLiteral(title)))
    ) {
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
      if (operand)
        problems.push(
          `${file}:${lineOf(node)}: put timeouts on the Bun hook or case, not describe`
        );
      const found = describeCallbacks.get(node);
      if (!found) computedNames = true;
      node.arguments.forEach((arg, index) => {
        if (index !== callbackSlot || !found) return inspectWithinScope(arg);
        const { callback, inline } = found;
        if (activeCallbacks.has(callback)) {
          computedNames = true;
          return;
        }
        activeCallbacks.add(callback);
        const suite = [...scopes, label];
        const block = inline && api === "describe" ? callback.body : null;
        ts.forEachChild(callback, (child) => inspect(child, suite, block, context));
        activeCallbacks.delete(callback);
      });
      return;
    }
    if (api.split(".").includes("unknown"))
      problems.push(`${file}:${lineOf(node)}: computed Bun test method is not allowed`);
    const directStatement =
      ts.isExpressionStatement(node.parent) && node.parent.parent === directScope;
    const identity =
      kind === "hook" || kind === "default"
        ? [...scopes, root]
        : table
          ? [...scopes, label, "each"]
          : [...scopes, label];
    const registrationContext = context === null ? null : JSON.stringify(opaqueFunctionPath(context));
    const key = JSON.stringify([kind, registrationContext, kind === "hook" && directStatement, ...identity]);
    const ordinal = (occurrence.get(key) ?? 0) + 1;
    occurrence.set(key, ordinal);
    const raw = spreadRaw ?? operand?.getText(source) ?? null;
    const literal = spreadRaw === undefined ? literalOf(operand) : null;
    const resolved = spreadRaw === undefined ? resolvedOf(operand) : null;
    calls.push({
      kind,
      table,
      key: JSON.stringify([...identity, ordinal]),
      id: context === null ? [file, ...scopes, label] : null,
      registrationContext,
      directStatement,
      raw,
      literal,
      resolved,
      preloadMode: kind === "default" ? preloadMode(node) : null,
      map: kind === "hook" ? hookMap(operand) : null,
      line: lineOf(node),
    });
    if (kind === "row" && context !== null) computedNames = true;
    node.arguments.forEach(inspectWithinScope);
  }
  inspect(source);
  return {
    calls,
    problems,
    staticRows: computedNames || escapedCallbacks.size
      ? null
      : calls.filter((call) => call.kind === "row").map((call) => call.id),
  };
}

process.stdout.write(
  JSON.stringify(
    Object.fromEntries(Object.entries(input).map(([key, [file, text]]) => [key, scan(file, text)]))
  )
);
