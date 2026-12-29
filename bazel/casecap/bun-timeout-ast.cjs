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
  const writes = [];
  const calls = [];
  const problems = [];
  let computedNames = false;
  const occurrence = new Map();
  const lineOf = (node) => source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  const simple = (node) =>
    node && (ts.isIdentifier(node) || ts.isStringLiteral(node)) ? node.text : null;
  const literalTitle = (node) =>
    node && (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) ? node.text : null;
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
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken)
      writes.push(node);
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
  const assignedMembers = new Map();
  function memberName(node) {
    if (ts.isPropertyAccessExpression(node)) return node.name.text;
    return ts.isElementAccessExpression(node) ? literalTitle(node.argumentExpression) : null;
  }
  function memberBindings(node, assigning = false) {
    const property = ts.isPropertyAccessExpression(node);
    if (!property && !ts.isElementAccessExpression(node)) return [];
    const member = property ? node.name : node.argumentExpression;
    const name = memberName(node);
    if (name === null) return types.getPropertiesOfType(types.getTypeAtLocation(node.expression));
    const binding = symbol(member);
    if (binding) return [binding];
    const path = [name];
    let base = node.expression;
    while (!ts.isIdentifier(base)) {
      if (ts.isParenthesizedExpression(base)) {
        base = base.expression;
        continue;
      }
      const part = memberName(base);
      if (part === null) return [];
      path.unshift(part);
      base = base.expression;
    }
    const receiver = symbol(base);
    if (!receiver) return [];
    const key = JSON.stringify(path);
    let properties = assignedMembers.get(receiver);
    if (assigning) {
      properties ??= new Map();
      if (!properties.has(key)) properties.set(key, {});
      assignedMembers.set(receiver, properties);
    }
    const assigned = properties?.get(key);
    return assigned ? [assigned] : [];
  }
  const memberWrites = new Map();
  for (const { left, right } of writes) {
    for (const binding of memberBindings(left, true)) {
      const values = memberWrites.get(binding) ?? [];
      values.push(right);
      memberWrites.set(binding, values);
    }
  }
  function* resolveCallbacks(node, references = new Set(), escaped = false) {
    while (node) {
      if (ts.isParenthesizedExpression(node)) {
        node = node.expression;
        continue;
      }
      if (ts.isArrowFunction(node) || ts.isFunctionExpression(node)) {
        yield { callback: node, references, escaped };
        return;
      }
      if (references.has(node)) return;
      references.add(node);
      if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) {
        for (const binding of memberBindings(node)) {
          const declaration = binding.valueDeclaration;
          if (declaration && ts.isObjectLiteralExpression(declaration.parent)) {
            const memberReferences = new Set(references);
            memberReferences.add(declaration.name);
            if (ts.isMethodDeclaration(declaration) && declaration.body)
              yield { callback: declaration, references: memberReferences, escaped: true };
            else if (ts.isPropertyAssignment(declaration))
              yield* resolveCallbacks(declaration.initializer, memberReferences, true);
            else if (ts.isShorthandPropertyAssignment(declaration))
              yield* resolveCallbacks(declaration.name, new Set(references), true);
          }
          for (const value of memberWrites.get(binding) ?? [])
            yield* resolveCallbacks(value, new Set(references), true);
        }
        return;
      }
      if (!ts.isIdentifier(node)) return;
      const binding = ts.isShorthandPropertyAssignment(node.parent)
        ? types.getShorthandAssignmentValueSymbol(node.parent)
        : symbol(node);
      const declaration = binding?.valueDeclaration;
      if (!declaration) return;
      references.add(declaration.name);
      escaped ||= Boolean(ts.getCombinedModifierFlags(declaration) & ts.ModifierFlags.Export);
      if (ts.isFunctionDeclaration(declaration) && declaration.body) {
        yield { callback: declaration, references, escaped };
        return;
      }
      node = initializer(node);
    }
  }
  const registrations = new Map();
  const inlineSuites = new Map();
  const suiteSites = new Map();
  const suiteOccurrences = new Map();
  const runtimeTitleOccurrences = new Map();
  const callers = new Map();
  const unresolvedCalls = [];
  const escapedCallbacks = new Set();
  const reassignedCallbacks = new Set();
  const callbackReferences = new Set();
  const callbackBindings = new Map();
  const callbackNames = new Set();
  let runtimeSuiteOrdinal = 0;
  function enclosingFunction(node) {
    let owner = node.parent;
    while (owner && !(ts.isFunctionLike(owner) && owner.body)) owner = owner.parent;
    return owner;
  }
  for (const node of callNodes) {
    const api = registrationApi(node);
    if (api) registrations.set(node, api);
    const described = api?.split(".")[0] === "describe";
    const title = described ? literalTitle(node.arguments[0]) : null;
    let suite = null;
    if (described) {
      const owner = enclosingFunction(node) ?? source;
      const ordinal = (suiteOccurrences.get(owner) ?? 0) + 1;
      suiteOccurrences.set(owner, ordinal);
      suiteSites.set(node, [title, ordinal]);
      runtimeSuiteOrdinal += 1;
      const titleOrdinal = (runtimeTitleOccurrences.get(title) ?? 0) + 1;
      runtimeTitleOccurrences.set(title, titleOrdinal);
      if (title !== null && !api.split(".").includes("each"))
        suite = [title, runtimeSuiteOrdinal, titleOrdinal];
    }
    if (api && !described) continue;
    const expression = described ? node.arguments[callbackIndex(node.arguments)] : node.expression;
    const counted = new Set();
    let resolved = false;
    for (const { callback, references, escaped } of resolveCallbacks(expression)) {
      resolved = true;
      if (described && references.size === 0) inlineSuites.set(callback, api === "describe");
      if (escaped || (described && suite === null)) escapedCallbacks.add(callback);
      if ((!described || suite !== null) && !counted.has(callback)) {
        const uses = callers.get(callback) ?? [];
        uses.push({ node, suite });
        callers.set(callback, uses);
        counted.add(callback);
      }
      for (const use of references) {
        callbackReferences.add(use);
        if (!ts.isIdentifier(use)) continue;
        const binding = symbol(use);
        if (binding) {
          callbackBindings.set(binding, callback);
          callbackNames.add(use.text);
        }
      }
    }
    if (!resolved) unresolvedCalls.push({ node, suite });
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
    if (ts.isTypeNode(node)) return;
    if (ts.isIdentifier(node) && callbackNames.has(node.text) && !callbackReferences.has(node)) {
      const binding = ts.isShorthandPropertyAssignment(node.parent)
        ? types.getShorthandAssignmentValueSymbol(node.parent)
        : symbol(node);
      const callback = callbackBindings.get(binding);
      if (callback) {
        escapedCallbacks.add(callback);
        if (ts.isAssignmentTarget(node)) reassignedCallbacks.add(callback);
      }
    }
    ts.forEachChild(node, findOtherUses);
  }
  if (callbackBindings.size) findOtherUses(source);
  const unresolved = { scopes: [], unknown: true };
  const knownRoot = { scopes: [[]], unknown: false };
  const noCallers = { scopes: [], unknown: false };
  const callerScopes = new Map();
  const visiting = new Set();
  function scopesAt(node) {
    const owner = enclosingFunction(node);
    if (!owner) return knownRoot;
    if (callerScopes.has(owner)) return callerScopes.get(owner);
    const uses = callers.get(owner);
    if (!uses || reassignedCallbacks.has(owner) || visiting.has(owner)) return unresolved;
    visiting.add(owner);
    const scopes = [];
    let unknown = escapedCallbacks.has(owner);
    for (const { node: caller, suite } of uses) {
      const parent = scopesAt(caller);
      unknown ||= parent.unknown;
      for (const scope of parent.scopes) {
        scopes.push(suite === null ? scope : [...scope, suite]);
      }
    }
    visiting.delete(owner);
    const result = { scopes, unknown };
    if (!unknown) callerScopes.set(owner, result);
    return result;
  }
  const functionOccurrences = new Map();
  function opaqueFunctionPath(context) {
    if (context === null) return [];
    if (!context.parts) {
      const { node, enclosing } = context;
      const parents = opaqueFunctionPath(enclosing);
      const name =
        simple(node.name) ?? (ts.isVariableDeclaration(node.parent) ? simple(node.parent.name) : null);
      const owner = ts.isFunctionDeclaration(node) && node.parent === source
        ? name
        : [ts.SyntaxKind[node.kind], name];
      const key = JSON.stringify([parents, owner]);
      const ordinal = (functionOccurrences.get(key) ?? 0) + 1;
      functionOccurrences.set(key, ordinal);
      context.parts = [...parents, [owner, ordinal]];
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

  function inspect(node, scopes = [], directScope = source, context = null, placement = []) {
    const inspectWithinScope = (child) => inspect(child, scopes, directScope, context, placement);
    if (ts.isFunctionLike(node) && node.body) {
      if (inlineSuites.has(node)) {
        const block = inlineSuites.get(node) ? node.body : null;
        return ts.forEachChild(node, (child) => inspect(child, scopes, block, context, placement));
      }
      const opaque = { node, enclosing: context };
      return ts.forEachChild(node, (child) => inspect(child, scopes, null, opaque, placement));
    }
    if (!ts.isCallExpression(node)) return ts.forEachChild(node, inspectWithinScope);
    const api = registrations.get(node);
    if (!api) {
      if (!callee(node.expression) &&
          ["test", "it", "describe"].includes(simple(node.expression)) && !symbol(node.expression))
        computedNames = true;
      return ts.forEachChild(node, inspectWithinScope);
    }
    const [root] = api.split(".");
    const [title] = node.arguments;
    const callbackSlot = callbackIndex(node.arguments);
    const optionsSlot = callbackSlot === 2 ? 1 : callbackSlot + 1;
    const titleText = literalTitle(title);
    const label = titleText ?? title?.getText(source) ?? "";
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
    const each = api.split(".").includes("each");
    if ((kind === "row" || kind === "describe") && (each || titleText === null)) computedNames = true;
    const table = kind === "row" && each;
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
      node.arguments.forEach((arg, index) => {
        if (index === callbackSlot)
          inspect(arg, [...scopes, label], directScope, context, [...placement, suiteSites.get(node)]);
        else inspectWithinScope(arg);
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
    const key = JSON.stringify([kind, ...identity]);
    const ordinal = (occurrence.get(key) ?? 0) + 1;
    occurrence.set(key, ordinal);
    const raw = spreadRaw ?? operand?.getText(source) ?? null;
    const literal = spreadRaw === undefined ? literalOf(operand) : null;
    const resolved = spreadRaw === undefined ? resolvedOf(operand) : null;
    const scope = kind === "row" || kind === "hook" ? scopesAt(node) : noCallers;
    calls.push({
      kind,
      table,
      key: JSON.stringify([...identity, ordinal]),
      id: [file, ...scopes, label],
      registrationName: kind === "hook" ? root : kind === "row" && !table ? titleText : null,
      callerScopes: scope.scopes.map((suite) => suite.map(([title]) => title)),
      callerSites: scope.scopes,
      suitePlacement: JSON.stringify(placement),
      unknownCaller: scope.unknown,
      registrationContext,
      directStatement,
      raw,
      literal,
      resolved,
      preloadMode: kind === "default" ? preloadMode(node) : null,
      map: kind === "hook" ? hookMap(operand) : null,
      line: lineOf(node),
    });
    node.arguments.forEach(inspectWithinScope);
  }
  inspect(source);
  const unresolvedSites = [];
  if (calls.some((call) => call.kind === "row" && call.unknownCaller)) {
    for (const { node, suite } of unresolvedCalls) {
      for (const scope of scopesAt(node).scopes) {
        unresolvedSites.push([suite === null ? scope : [...scope, suite], node.getText(source)]);
      }
    }
  }
  return {
    calls,
    problems,
    unresolvedSites,
    staticRows: computedNames
      ? null
      : calls.filter((call) => call.kind === "row").map((call) => call.id),
  };
}

process.stdout.write(
  JSON.stringify(
    Object.fromEntries(Object.entries(input).map(([key, [file, text]]) => [key, scan(file, text)]))
  )
);
