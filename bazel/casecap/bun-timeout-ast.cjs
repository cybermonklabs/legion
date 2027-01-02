// One syntax-tree pass for every source read by bun_timeouts.py. The compiler comes
// from the repository's pinned Bazel target, not a globally installed parser.
const { createHash } = require("node:crypto");
const fs = require("node:fs");
const ts = require(process.argv[2]);
const input = JSON.parse(fs.readFileSync(0, "utf8"));
const hooks = new Set(["beforeAll", "beforeEach", "afterEach", "afterAll"]);
const roots = new Set([...hooks, "test", "it", "describe", "setDefaultTimeout", "jest"]);
const retry = new Set(["retry", "repeat", "repeats"]);
const factories = new Set([
  "each",
  "if",
  "skipIf",
  "todoIf",
  "failingIf",
  "serialIf",
  "concurrentIf",
]);
const registrationModifiers = new Set([
  ...factories,
  "skip",
  "only",
  "todo",
  "serial",
  "concurrent",
  "failing",
]);
const jestHelpers = new Set([
  "advanceTimersByTime",
  "advanceTimersToNextTimer",
  "clearAllMocks",
  "clearAllTimers",
  "fn",
  "getTimerCount",
  "isFakeTimers",
  "mock",
  "now",
  "resetAllMocks",
  "restoreAllMocks",
  "runAllTimers",
  "runOnlyPendingTimers",
  "setSystemTime",
  "spyOn",
  "useFakeTimers",
  "useRealTimers",
]);
const computedMember = "<computed>";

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
  const calls = [];
  const problems = [];
  for (const diagnostic of program.getSyntacticDiagnostics(source)) {
    const place =
      diagnostic.start === undefined
        ? file
        : `${file}:${source.getLineAndCharacterOfPosition(diagnostic.start).line + 1}`;
    problems.push(
      `${place}: TypeScript cannot read this file (TS${diagnostic.code}: ` +
        `${ts.flattenDiagnosticMessageText(diagnostic.messageText, " ")}), so the Bun registrations ` +
        "of this file are unknown and this comparison reads none of them"
    );
  }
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
        (ts.isIdentifier(expr.expression) &&
          expr.expression.text === "require" &&
          !symbol(expr.expression)))
    ) {
      return simple(expr.arguments[0]);
    }
  }
  function elementName(argument) {
    if (!argument) return null;
    const key = ts.skipOuterExpressions(argument);
    const value = initializer(key);
    const name = value ? ts.skipOuterExpressions(value) : key;
    return ts.isStringLiteralLike(name) ? name.text : null;
  }
  function callee(expr) {
    return calleeBinding(expr)?.name;
  }
  function calleeBinding(expr) {
    if (directModule(expr) === "bun:test") return { name: "*" };
    if (ts.isIdentifier(expr)) return aliases.get(symbol(expr));
    if (ts.isPropertyAccessExpression(expr) || ts.isElementAccessExpression(expr)) {
      const binding = calleeBinding(expr.expression);
      if (!binding?.name) return undefined;
      const { name: left, computedNamespace } = binding;
      const right = ts.isPropertyAccessExpression(expr)
        ? expr.name.text
        : elementName(expr.argumentExpression);
      if (right === null && left !== "*" && !roots.has(left.split(".")[0])) return undefined;
      const member = right === null || right.includes(".") ? computedMember : right;
      return {
        name: left === "*" ? member : `${left}.${member}`,
        computedNamespace:
          computedNamespace ||
          (left === "*" &&
            ts.isElementAccessExpression(expr) &&
            !ts.isStringLiteralLike(expr.argumentExpression)),
      };
    }
    if (ts.isCallExpression(expr)) {
      const binding = calleeBinding(expr.expression);
      if (!factories.has(binding?.name?.split(".").at(-1))) return binding;
      return binding.factoryApplied ? undefined : { ...binding, factoryApplied: true };
    }
    if (
      ts.isParenthesizedExpression(expr) ||
      ts.isAsExpression(expr) ||
      ts.isSatisfiesExpression(expr) ||
      ts.isNonNullExpression(expr) ||
      ts.isTypeAssertionExpression(expr)
    )
      return calleeBinding(expr.expression);
    return undefined;
  }
  function setterIn(node) {
    return ts.isCallExpression(node) &&
      ["setDefaultTimeout", "jest.setTimeout"].includes(callee(node.expression))
      ? node
      : ts.forEachChild(node, setterIn);
  }
  function modifierArguments(node) {
    const head = ts.skipOuterExpressions(node.expression);
    return ts.isCallExpression(head) ? head.arguments : [];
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
            aliases.set(symbol(item.name), { name: "caseHookTimeout" });
        }
      }
      if (
        name === "./test-limit" &&
        node.importClause?.namedBindings &&
        ts.isNamedImports(node.importClause.namedBindings)
      ) {
        for (const item of node.importClause.namedBindings.elements) {
          const builtin = simple(item.propertyName ?? item.name);
          if (builtin === "rowWithLimit") aliases.set(symbol(item.name), { name: builtin });
        }
      }
      if (name === "@legion/test-fixtures/deadline" && !node.importClause?.isTypeOnly) {
        const binding = node.importClause?.namedBindings;
        if (binding && ts.isNamedImports(binding)) {
          for (const item of binding.elements) {
            if (!item.isTypeOnly && simple(item.propertyName ?? item.name) === "isParallelWorker") {
              aliases.set(symbol(item.name), { name: "isParallelWorker" });
            }
          }
        }
      }
      if (name === "bun:test" && !node.importClause?.isTypeOnly) {
        const binding = node.importClause?.namedBindings;
        if (binding && ts.isNamespaceImport(binding))
          aliases.set(symbol(binding.name), { name: "*" });
        if (binding && ts.isNamedImports(binding)) {
          for (const item of binding.elements)
            if (!item.isTypeOnly)
              aliases.set(symbol(item.name), { name: simple(item.propertyName ?? item.name) });
        }
      }
    }
    if (ts.isVariableDeclaration(node) && node.initializer) binds.push(node);
    ts.forEachChild(node, collect);
  }
  collect(source);
  for (const node of binds) {
    const value = calleeBinding(node.initializer);
    if (!value?.name) continue;
    if (ts.isIdentifier(node.name)) {
      aliases.set(symbol(node.name), value);
    } else if (ts.isObjectBindingPattern(node.name)) {
      for (const item of node.name.elements) {
        if (!ts.isIdentifier(item.name)) continue;
        const property = simple(item.propertyName ?? item.name);
        aliases.set(symbol(item.name), {
          name: value.name === "*" ? property : `${value.name}.${property}`,
        });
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

  // `dirty` says that an enclosing describe's name is one the code computes, so no name under
  // it is the literal registration of a case.
  const digest = (text) => createHash("sha256").update(text).digest("hex");
  function bunImport(expr) {
    const declaration = ts.isIdentifier(expr) && symbol(expr)?.declarations?.[0];
    if (!declaration) return null;
    const statement = ts.isImportSpecifier(declaration)
      ? declaration.parent.parent.parent
      : ts.isNamespaceImport(declaration)
        ? declaration.parent.parent
        : null;
    if (
      !statement ||
      !ts.isImportDeclaration(statement) ||
      simple(statement.moduleSpecifier) !== "bun:test" ||
      statement.importClause?.isTypeOnly ||
      declaration.isTypeOnly
    )
      return null;
    return ts.isNamespaceImport(declaration)
      ? "*"
      : simple(declaration.propertyName ?? declaration.name);
  }
  function plainCallee(expr) {
    const own = bunImport(expr);
    if (own && own !== "*") return own;
    if (ts.isPropertyAccessExpression(expr) && ts.isIdentifier(expr.name)) {
      const left = bunImport(expr.expression);
      if (left === "*") return expr.name.text;
      if (left === "jest") return `jest.${expr.name.text}`;
      if ((left === "test" || left === "it") && expr.name.text === "each") return `${left}.each`;
    }
    return null;
  }
  function plainHead(node) {
    const head = node.expression;
    if (!ts.isCallExpression(head)) return plainCallee(head);
    const name = plainCallee(head.expression);
    if (!/^(?:test|it)\.each$/.test(name ?? "") || head.arguments.length !== 1) return null;
    let table = head.arguments[0];
    while (
      ts.isAsExpression(table) ||
      ts.isParenthesizedExpression(table) ||
      ts.isSatisfiesExpression(table)
    )
      table = table.expression;
    return ts.isArrayLiteralExpression(table) && !table.elements.some(ts.isSpreadElement)
      ? name
      : null;
  }
  const returns = (node) =>
    ts.isReturnStatement(node) || (!ts.isFunctionLike(node) && !!ts.forEachChild(node, returns));
  const named = (node) => {
    const parent = node.parent;
    return (
      ((ts.isPropertyAccessExpression(parent) || ts.isQualifiedName(parent)) &&
        (parent.name ?? parent.right) === node) ||
      ((ts.isPropertyAssignment(parent) ||
        ts.isPropertyDeclaration(parent) ||
        ts.isMethodDeclaration(parent) ||
        ts.isGetAccessorDeclaration(parent) ||
        ts.isSetAccessorDeclaration(parent) ||
        ts.isPropertySignature(parent) ||
        ts.isMethodSignature(parent) ||
        ts.isEnumMember(parent)) &&
        parent.name === node) ||
      (ts.isBindingElement(parent) && parent.propertyName === node) ||
      ts.isLabeledStatement(parent) ||
      ts.isBreakOrContinueStatement(parent)
    );
  };
  const assigned = new Set();
  function markAssigned(target) {
    const own = ts.isIdentifier(target)
      ? symbol(target)
      : ts.isShorthandPropertyAssignment(target)
        ? types.getShorthandAssignmentValueSymbol(target)
        : undefined;
    if (own) assigned.add(own);
    else if (ts.isPropertyAssignment(target)) markAssigned(target.initializer);
    else if (ts.isArrayLiteralExpression(target)) target.elements.forEach(markAssigned);
    else if (ts.isObjectLiteralExpression(target)) target.properties.forEach(markAssigned);
    else if (ts.isBinaryExpression(target)) markAssigned(target.left);
    else if (target.expression) markAssigned(target.expression);
  }
  function assignments(node) {
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind >= ts.SyntaxKind.FirstAssignment &&
      node.operatorToken.kind <= ts.SyntaxKind.LastAssignment
    )
      markAssigned(node.left);
    if (
      (ts.isPrefixUnaryExpression(node) || ts.isPostfixUnaryExpression(node)) &&
      (node.operator === ts.SyntaxKind.PlusPlusToken ||
        node.operator === ts.SyntaxKind.MinusMinusToken)
    )
      markAssigned(node.operand);
    if (ts.isDeleteExpression(node)) markAssigned(node.expression);
    if (
      (ts.isForOfStatement(node) || ts.isForInStatement(node)) &&
      !ts.isVariableDeclarationList(node.initializer)
    )
      markAssigned(node.initializer);
    ts.forEachChild(node, assignments);
  }
  function topStatement(declaration) {
    let node = declaration;
    while (
      ts.isBindingElement(node) ||
      ts.isObjectBindingPattern(node) ||
      ts.isArrayBindingPattern(node)
    )
      node = node.parent;
    if (ts.isVariableDeclaration(node)) node = node.parent.parent;
    return (ts.isVariableStatement(node) ||
      ts.isFunctionDeclaration(node) ||
      ts.isClassDeclaration(node)) &&
      node.parent === source
      ? node
      : null;
  }
  // The top-level declarations that the call's own arguments read, outside its callbacks, and
  // the ones those declarations read in turn: a moved call matches only where each is the same
  // text and nothing assigns to it. Null where an argument reads a name that is neither imported
  // nor declared once at the top of the file and never assigned.
  function bindingsOf(node, operands) {
    const roots = [];
    const inside = (declaration) =>
      roots.some((root) => declaration.pos >= root.pos && declaration.end <= root.end);
    const refused = (child, direct) => {
      if (ts.isTypeNode(child) || (direct && ts.isFunctionLike(child))) return false;
      if (ts.isIdentifier(child) && !named(child)) {
        const own = ts.isShorthandPropertyAssignment(child.parent)
          ? types.getShorthandAssignmentValueSymbol(child.parent)
          : symbol(child);
        const declarations = own?.declarations ?? [];
        if (!declarations.length) return direct;
        if (declarations.length > 1) return true;
        const [declaration] = declarations;
        if (
          ts.isImportSpecifier(declaration) ||
          ts.isNamespaceImport(declaration) ||
          ts.isImportClause(declaration)
        )
          return false;
        const statement = topStatement(declaration);
        if (statement && assigned.has(own)) return true;
        if (inside(declaration)) return false;
        if (!statement) return true;
        roots.push(statement);
        return !!ts.forEachChild(statement, (grand) => refused(grand, false) || undefined);
      }
      return !!ts.forEachChild(child, (grand) => refused(grand, direct) || undefined);
    };
    const read = operands ?? [...node.arguments, ...modifierArguments(node)];
    return read.some((argument) => refused(argument, true)) ? null : roots;
  }
  const stops = (statement) => {
    if (ts.isThrowStatement(statement) || ts.isReturnStatement(statement)) return true;
    const call = ts.isExpressionStatement(statement) && ts.skipParentheses(statement.expression);
    if (!call || !ts.isCallExpression(call)) return false;
    const target = ts.skipParentheses(call.expression);
    if (!ts.isPropertyAccessExpression(target) && !ts.isElementAccessExpression(target))
      return false;
    const owner = ts.skipParentheses(target.expression);
    const name = ts.isPropertyAccessExpression(target)
      ? target.name.text
      : ts.isStringLiteralLike(target.argumentExpression)
        ? target.argumentExpression.text
        : null;
    return (
      ts.isIdentifier(owner) &&
      ((owner.text === "process" && ["exit", "kill", "abort"].includes(name)) ||
        (owner.text === "Bun" && name === "exit"))
    );
  };
  // Whether the file hands Bun's default setter on as a value, so that no scan sees what it sets.
  const setters = new Set(["setDefaultTimeout", "jest.setTimeout", "jest", "*"]);
  let setterValue = false;
  function exposed(node) {
    if (
      ts.isIdentifier(node) &&
      ts.isShorthandPropertyAssignment(node.parent) &&
      node.parent.name === node
    )
      return aliases.get(types.getShorthandAssignmentValueSymbol(node.parent))?.name;
    if (ts.isIdentifier(node) && ts.isExportSpecifier(node.parent))
      return aliases.get(types.getExportSpecifierLocalTargetSymbol(node.parent))?.name;
    return callee(node);
  }
  function exposes(node) {
    if (setterValue || ts.isTypeNode(node) || ts.isImportDeclaration(node)) return;
    if (
      (ts.isIdentifier(node) ||
        ts.isPropertyAccessExpression(node) ||
        ts.isElementAccessExpression(node)) &&
      !(
        ts.isIdentifier(node) &&
        (named(node) ||
          ((ts.isVariableDeclaration(node.parent) || ts.isBindingElement(node.parent)) &&
            node.parent.name === node))
      ) &&
      setters.has(exposed(node))
    ) {
      const parent = node.parent;
      setterValue = !(
        (ts.isCallExpression(parent) ||
          ts.isPropertyAccessExpression(parent) ||
          ts.isElementAccessExpression(parent)) &&
        parent.expression === node
      );
    }
    ts.forEachChild(node, exposes);
  }
  function plainOf(node, api) {
    for (;;) {
      if ((api !== null && plainHead(node) !== api) || !ts.isExpressionStatement(node.parent))
        return false;
      const block = node.parent.parent;
      const statements = block.statements ?? [];
      if (statements.slice(0, statements.indexOf(node.parent)).some(stops)) return false;
      if (ts.isSourceFile(block)) return true;
      const scope = block.parent;
      if (
        !ts.isBlock(block) ||
        !(ts.isArrowFunction(scope) || ts.isFunctionExpression(scope)) ||
        scope.body !== block ||
        scope.parameters.length ||
        scope.asteriskToken ||
        scope.modifiers?.length ||
        returns(block)
      )
        return false;
      const parent = scope.parent;
      if (
        !ts.isCallExpression(parent) ||
        parent.arguments.length !== 2 ||
        parent.arguments[1] !== scope ||
        !(
          ts.isStringLiteral(parent.arguments[0]) ||
          ts.isNoSubstitutionTemplateLiteral(parent.arguments[0])
        )
      )
        return false;
      node = parent;
      api = "describe";
    }
  }
  const transparent = (node) =>
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isTypeAssertionExpression(node);
  function calledAtOnce(node) {
    let current = node;
    while (transparent(current.parent)) current = current.parent;
    const parent = current.parent;
    if (ts.isCallExpression(parent)) return parent.expression === current;
    return (
      ts.isPropertyAccessExpression(parent) &&
      registrationModifiers.has(parent.name.text) &&
      calledAtOnce(parent)
    );
  }
  const helperNodes = new Map();
  const helperSymbols = new Map();
  function findHelpers(node) {
    let fn;
    let name;
    if (ts.isFunctionDeclaration(node) && node.name && node.body) {
      fn = node;
      name = node.name;
    } else if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.initializer &&
      node.parent.flags & ts.NodeFlags.Const
    ) {
      const value = ts.skipOuterExpressions(node.initializer);
      if (ts.isArrowFunction(value) || ts.isFunctionExpression(value)) {
        fn = value;
        name = node.name;
      }
    }
    if (fn) {
      helperNodes.set(fn, `${name.text}@${fn.getStart(source)}`);
      const own = symbol(name);
      if (own) helperSymbols.set(own, fn);
    }
    ts.forEachChild(node, findHelpers);
  }
  findHelpers(source);
  function moduleRef(statement, name) {
    const module = simple(statement.moduleSpecifier);
    return module &&
      !/^(?:node|bun):|^bun$/.test(module) &&
      !statement.importClause?.isTypeOnly
      ? { module, name }
      : null;
  }
  function refOf(own, depth = 0) {
    if (!own || depth > 8) return null;
    const fn = helperSymbols.get(own);
    if (fn) return { local: helperNodes.get(fn) };
    const declaration = own.declarations?.[0];
    if (!declaration) return null;
    if (ts.isImportSpecifier(declaration) && !declaration.isTypeOnly)
      return moduleRef(
        declaration.parent.parent.parent,
        simple(declaration.propertyName ?? declaration.name)
      );
    if (ts.isImportClause(declaration)) return moduleRef(declaration.parent, "default");
    if (
      ts.isVariableDeclaration(declaration) &&
      declaration.parent.flags & ts.NodeFlags.Const &&
      declaration.initializer
    )
      return helperRef(declaration.initializer, depth + 1);
    return null;
  }
  function helperRef(expr, depth = 0) {
    const inner = ts.skipOuterExpressions(expr);
    if (ts.isIdentifier(inner)) return refOf(symbol(inner), depth);
    if (ts.isPropertyAccessExpression(inner) && ts.isIdentifier(inner.expression)) {
      const declaration = symbol(inner.expression)?.declarations?.[0];
      if (declaration && ts.isNamespaceImport(declaration))
        return moduleRef(declaration.parent.parent, inner.name.text);
    }
    return null;
  }
  function ownerOf(node) {
    for (let parent = node.parent; parent; parent = parent.parent) {
      if (!ts.isFunctionLike(parent)) continue;
      if (helperNodes.has(parent)) return parent;
      let outer = parent;
      while (transparent(outer.parent)) outer = outer.parent;
      const call = outer.parent;
      if (!ts.isCallExpression(call)) return null;
      if (call.expression === outer) continue;
      const name = calleeBinding(call.expression)?.name?.split(".")[0];
      if (name !== "describe" && roots.has(name)) return null;
    }
    return source;
  }
  function paramIndex(expr, fn) {
    if (!fn || fn === source || !expr) return -1;
    const inner = ts.skipOuterExpressions(expr);
    const own = ts.isShorthandPropertyAssignment(inner)
      ? types.getShorthandAssignmentValueSymbol(inner)
      : ts.isIdentifier(inner)
        ? symbol(inner)
        : undefined;
    const declaration = own?.valueDeclaration;
    return declaration &&
      ts.isParameter(declaration) &&
      declaration.parent === fn &&
      ts.isIdentifier(declaration.name) &&
      !declaration.dotDotDotToken
      ? fn.parameters.indexOf(declaration)
      : -1;
  }
  function partOf(expr, fn) {
    if (!expr) return { text: "" };
    if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr))
      return { literal: expr.text };
    const index = paramIndex(expr, fn);
    return index >= 0 ? { param: index } : { text: expr.getText(source) };
  }
  function scopesWithin(node, fn) {
    const parts = [];
    for (let parent = node.parent; parent && parent !== fn; parent = parent.parent) {
      if (!ts.isFunctionLike(parent)) continue;
      let outer = parent;
      while (transparent(outer.parent)) outer = outer.parent;
      const call = outer.parent;
      const api = ts.isCallExpression(call) && call.expression !== outer
        ? calleeBinding(call.expression)?.name
        : undefined;
      if (api?.split(".")[0] !== "describe") continue;
      const [title] = call.arguments;
      parts.unshift(
        title && (api.split(".").includes("each") || title === outer)
          ? { text: title.getText(source) }
          : partOf(title, fn)
      );
    }
    return parts;
  }
  function guardOf(expr, fn, fixed) {
    if (!expr) return { inherit: true };
    const index = paramIndex(expr, fn);
    if (index >= 0) return { param: index };
    const inner = ts.skipOuterExpressions(expr);
    if (ts.isIdentifier(inner) && inner.text === "undefined" && !symbol(inner)?.valueDeclaration)
      return { inherit: true };
    const raw = expr.getText(source);
    const value = fixed ? resolvedOf(inner) : literalOf(inner);
    if (value !== null && value > 0 && value < 2 ** 32) return { value, raw };
    const bindings = ts.isFunctionLike(inner) ? null : bindingsOf(fn, [expr]);
    return {
      opaque: ts.isFunctionLike(inner) ? "a function" : raw,
      resolved: resolvedOf(inner),
      rawText:
        bindings === null
          ? null
          : digest([expr, ...bindings].map((part) => part.getText(source)).join("\0")),
    };
  }
  function argumentOf(argument, fn) {
    if (ts.isSpreadElement(argument)) return { spread: argument.getText(source) };
    const index = paramIndex(argument, fn);
    if (index >= 0) return { param: index };
    if (ts.isStringLiteral(argument) || ts.isNoSubstitutionTemplateLiteral(argument))
      return { title: argument.text };
    const inner = ts.skipOuterExpressions(argument);
    if (ts.isFunctionLike(inner)) return { raw: "a function", guard: { opaque: "a function" } };
    let guard;
    if (ts.isObjectLiteralExpression(inner)) {
      const props = inner.properties.filter((prop) => simple(prop.name) === "timeout");
      const unread = inner.properties.some((prop) => !simple(prop.name));
      const [prop] = props;
      guard =
        unread || props.length > 1
          ? { opaque: argument.getText(source) }
          : !prop
            ? { inherit: true }
            : ts.isPropertyAssignment(prop)
              ? guardOf(prop.initializer, fn, false)
              : ts.isShorthandPropertyAssignment(prop)
                ? guardOf(prop, fn, false)
                : { opaque: argument.getText(source) };
    } else {
      guard = guardOf(argument, fn, false);
    }
    return { raw: argument.getText(source), guard };
  }
  const functions = new Map();
  const sites = [];
  function registrations(fn) {
    if (!functions.has(fn)) functions.set(fn, []);
    return functions.get(fn);
  }
  function helperCall(node, scopes, dirty) {
    const callee = helperRef(node.expression);
    const owner = callee && ownerOf(node);
    if (!owner) return;
    const fn = owner === source ? null : owner;
    const args = node.arguments.map((argument) => argumentOf(argument, fn));
    if (fn) {
      registrations(fn).push({
        kind: "call",
        order: node.getStart(source),
        scopes: scopesWithin(node, fn),
        callee,
        args,
      });
      return;
    }
    const bindings = bindingsOf(node);
    sites.push({
      callee,
      args,
      scopes,
      computed: dirty,
      line: lineOf(node),
      order: node.getStart(source),
      text: digest([node, ...(bindings ?? [])].map((part) => part.getText(source)).join("\0")),
      plain: bindings !== null && plainOf(node, null),
    });
  }
  function helperRow(node, title, operand, spreadRaw, table, label) {
    const owner = ownerOf(node);
    if (!owner || owner === source) return;
    registrations(owner).push({
      kind: "row",
      order: node.getStart(source),
      scopes: scopesWithin(node, owner),
      title: table ? { text: label } : partOf(title, owner),
      guard:
        spreadRaw === undefined ? guardOf(operand, owner, true) : { opaque: spreadRaw },
    });
  }
  function exportsOf() {
    const exported = Object.create(null);
    const stars = [];
    const marked = (node, kind) => node.modifiers?.some((modifier) => modifier.kind === kind);
    for (const statement of source.statements) {
      if (
        ts.isFunctionDeclaration(statement) &&
        helperNodes.has(statement) &&
        marked(statement, ts.SyntaxKind.ExportKeyword)
      ) {
        const name = marked(statement, ts.SyntaxKind.DefaultKeyword)
          ? "default"
          : statement.name.text;
        exported[name] = { local: helperNodes.get(statement) };
      } else if (
        ts.isVariableStatement(statement) &&
        marked(statement, ts.SyntaxKind.ExportKeyword)
      ) {
        for (const declaration of statement.declarationList.declarations) {
          const ref = ts.isIdentifier(declaration.name) && refOf(symbol(declaration.name));
          if (ref) exported[declaration.name.text] = ref;
        }
      } else if (ts.isExportDeclaration(statement) && !statement.isTypeOnly) {
        if (!statement.exportClause) {
          const module = statement.moduleSpecifier && simple(statement.moduleSpecifier);
          if (module && module !== "bun:test") stars.push(module);
          continue;
        }
        if (!ts.isNamedExports(statement.exportClause)) continue;
        for (const item of statement.exportClause.elements) {
          if (item.isTypeOnly) continue;
          const ref = statement.moduleSpecifier
            ? moduleRef(statement, (item.propertyName ?? item.name).text)
            : refOf(types.getExportSpecifierLocalTargetSymbol(item));
          if (ref) exported[item.name.text] = ref;
        }
      } else if (ts.isExportAssignment(statement) && !statement.isExportEquals) {
        const ref = helperRef(statement.expression);
        if (ref) exported.default = ref;
      }
    }
    return { exports: exported, stars };
  }
  function inspect(node, scopes = [], dirty = false) {
    if (!ts.isCallExpression(node))
      return ts.forEachChild(node, (child) => inspect(child, scopes, dirty));
    const binding = calleeBinding(node.expression);
    const api = binding?.name;
    const [root, ...members] = api?.split(".") ?? [];
    const modifier = members[0];
    if (
      !api &&
      ["test", "it", "describe"].includes(simple(node.expression)) &&
      !symbol(node.expression)
    ) {
      computedNames = true;
    }
    const unresolved = root === computedMember || members.includes(computedMember);
    if (binding?.computedNamespace || unresolved) {
      if (unresolved) computedNames = true;
      problems.push(`${file}:${lineOf(node)}: computed Bun test method is not allowed`);
    }
    if (!roots.has(root) || (root === "jest" && jestHelpers.has(modifier))) {
      if (!api) helperCall(node, scopes, dirty);
      return ts.forEachChild(node, (child) => inspect(child, scopes, dirty));
    }
    if (
      members.length &&
      !unresolved &&
      api !== "jest.setTimeout" &&
      !(
        ["test", "it", "describe"].includes(root) &&
        members.every((member) => registrationModifiers.has(member))
      )
    ) {
      problems.push(
        `${file}:${lineOf(node)}: unknown Bun test method: ${node.expression.getText(source).replace(/\s+/g, " ")}`
      );
      return ts.forEachChild(node, (child) => inspect(child, scopes, dirty));
    }
    if (factories.has(members.at(-1)) && !binding.factoryApplied) {
      if (!calledAtOnce(node)) {
        computedNames = true;
        problems.push(
          `${file}:${lineOf(node)}: call ${node.getText(source).replace(/\s+/g, " ")} where it is made: this scan cannot follow it further`
        );
      }
      return ts.forEachChild(node, (child) => inspect(child, scopes, dirty));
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
    if (!kind) return ts.forEachChild(node, (child) => inspect(child, scopes, dirty));
    const computedName =
      (kind === "row" || kind === "describe") &&
      (members.includes("each") ||
        !title ||
        !(ts.isStringLiteral(title) || ts.isNoSubstitutionTemplateLiteral(title)));
    if (computedName) {
      computedNames = true;
    }
    const table = kind === "row" && members.includes("each");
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
    const modifiers = modifierArguments(node);
    modifiers.forEach((arg) => {
      inspect(arg, scopes, dirty);
    });
    const setter = setterIn(node.expression);
    if (setter)
      problems.push(
        `${file}:${lineOf(setter)}: set the Bun default in a statement of its own, not in a modifier's arguments`
      );
    if (kind === "describe") {
      if (operand)
        problems.push(
          `${file}:${lineOf(node)}: put timeouts on the Bun hook or case, not describe`
        );
      node.arguments.forEach((arg, index) => {
        inspect(
          arg,
          index === callbackSlot ? [...scopes, label] : scopes,
          index === callbackSlot ? dirty || computedName : dirty
        );
      });
      return;
    }
    // The ordinal is the site's position within this describe path and hook phase.
    // Changing the callback must not create a new allowance or lose the old one.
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
    const bindings = bindingsOf(node);
    const operandBindings = operand && spreadRaw === undefined ? bindingsOf(node, [operand]) : null;
    const rawText =
      operand && spreadRaw === undefined && operandBindings !== null
        ? digest([operand, ...operandBindings].map((part) => part.getText(source)).join("\0"))
        : null;
    calls.push({
      kind,
      table,
      // Whether this call's own name, or an enclosing describe's, is one the code computes: a
      // case the source does not name literally is no literal registration of that case.
      computed: computedName || dirty,
      key: JSON.stringify([...identity, ordinal]),
      id: [file, ...scopes, label],
      raw,
      literal,
      resolved,
      preloadMode: kind === "default" ? preloadMode(node) : null,
      map: kind === "hook" ? hookMap(operand) : null,
      line: lineOf(node),
      order: node.getStart(source),
      text: digest([node, ...(bindings ?? [])].map((part) => part.getText(source)).join("\0")),
      rawText,
      plain:
        (api === root || api === "jest.setTimeout" || (kind === "row" && api === `${root}.each`)) &&
        bindings !== null &&
        plainOf(node, api),
    });
    if (kind === "row") helperRow(node, title, operand, spreadRaw, table, label);
    node.arguments.forEach((arg) => {
      inspect(arg, scopes, dirty);
    });
  }
  assignments(source);
  exposes(source);
  inspect(source);
  return {
    calls,
    problems,
    setterValue,
    // Whether any name of this file is one the code computes. The rows below are the ones the
    // source does name literally, which a file with a computed name beside them still has: only
    // the computed name is left out, not every literal name beside it.
    computedNames,
    staticRows: calls
      .filter((call) => call.kind === "row" && !call.computed)
      .map((call) => call.id),
    helpers: {
      functions: Object.fromEntries(
        [...functions].map(([fn, found]) => [
          helperNodes.get(fn),
          {
            defaults: fn.parameters.map((parameter) =>
              parameter.initializer ? guardOf(parameter.initializer, null, true) : null
            ),
            registrations: found.sort((left, right) => left.order - right.order),
          },
        ])
      ),
      ...exportsOf(),
      sites,
    },
  };
}

process.stdout.write(
  JSON.stringify(
    Object.fromEntries(Object.entries(input).map(([key, [file, text]]) => [key, scan(file, text)]))
  )
);
