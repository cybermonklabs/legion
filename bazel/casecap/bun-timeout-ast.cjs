// One syntax-tree pass for every source read by bun_timeouts.py. The compiler comes
// from the repository's pinned Bazel target, not a globally installed parser.
const fs = require("node:fs");
const ts = require(process.argv[2]);
const input = JSON.parse(fs.readFileSync(0, "utf8"));
const hooks = new Set(["beforeAll", "beforeEach", "afterEach", "afterAll"]);
const roots = new Set([...hooks, "test", "it", "describe", "setDefaultTimeout", "jest"]);
const retry = new Set(["retry", "repeat", "repeats"]);

function scan(file, text, positions = [], changed = false) {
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
  const valueSymbol = (node) => ts.isShorthandPropertyAssignment(node.parent) && node.parent.name === node
    ? types.getShorthandAssignmentValueSymbol(node.parent) : symbol(node);
  const aliases = new Map();
  const binds = [];
  const calls = [];
  const problems = [];
  let computedNames = false;
  const occurrence = new Map();
  const suitePositions = new Map();
  const functionPositions = new Map();
  const anchors = new Map();
  const callbackWrites = new Map();
  const starts = source.getLineStarts();
  const wanted = positions.flatMap(([line, column]) => {
    const offset = starts[line - 1] + column - 1;
    return offset < (starts[line] ?? text.length) ? [[offset, `${line}:${column}`]] : [];
  }).sort(([left], [right]) => left - right);
  const lineOf = (node) => source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  const simple = (node) =>
    node && (ts.isIdentifier(node) || ts.isStringLiteral(node)) ? node.text : null;
  function nextOrdinal(table, key) {
    const count = (table.get(key) ?? 0) + 1;
    table.set(key, count);
    return count;
  }
  function syntax(node) {
    const scanner = ts.createScanner(ts.ScriptTarget.Latest, true, ts.LanguageVariant.Standard, node.getText(source));
    const tokens = [];
    while (scanner.scan() !== ts.SyntaxKind.EndOfFileToken) tokens.push(scanner.getTokenText());
    return tokens;
  }
  function anchor(node, context, timeoutSlot = -1, callbackSlot = -1) {
    const start = node.getStart(source);
    let low = 0;
    let high = wanted.length;
    while (low < high) {
      const middle = (low + high) >>> 1;
      if (wanted[middle][0] < start) low = middle + 1;
      else high = middle;
    }
    if (low === wanted.length || wanted[low][0] >= node.expression.end) return;
    const prefix = [file, context, syntax(node.expression)];
    const args = node.arguments.flatMap((arg, index) => index === timeoutSlot ? [] : [syntax(arg)]);
    const address = JSON.stringify([...prefix, args]);
    const phaseAddress = callbackSlot >= 0 ? callbackProof(node, node.arguments[callbackSlot]) : null;
    for (let index = low; index < wanted.length && wanted[index][0] < node.expression.end; index++) {
      const [, key] = wanted[index];
      const previous = anchors.get(key);
      if (!previous || node.end - start < previous.size)
        anchors.set(key, { size: node.end - start, address, phaseAddress });
    }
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
    if (wanted.length && ts.isIdentifier(node) && ts.isWriteAccess(node)) {
      const binding = valueSymbol(node);
      const writes = callbackWrites.get(binding) ?? [];
      writes.push(node);
      callbackWrites.set(binding, writes);
    }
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
  const primitive = (node) => ts.isStringLiteral(node) || ts.isNumericLiteral(node) ||
    ts.isBigIntLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node) ||
    [ts.SyntaxKind.TrueKeyword, ts.SyntaxKind.FalseKeyword, ts.SyntaxKind.NullKeyword].includes(node.kind);
  const pureBinary = new Set([
    ts.SyntaxKind.PlusToken, ts.SyntaxKind.MinusToken, ts.SyntaxKind.AsteriskToken, ts.SyntaxKind.SlashToken,
    ts.SyntaxKind.PercentToken, ts.SyntaxKind.EqualsEqualsEqualsToken, ts.SyntaxKind.ExclamationEqualsEqualsToken,
    ts.SyntaxKind.LessThanToken, ts.SyntaxKind.LessThanEqualsToken, ts.SyntaxKind.GreaterThanToken,
    ts.SyntaxKind.GreaterThanEqualsToken, ts.SyntaxKind.AmpersandAmpersandToken, ts.SyntaxKind.BarBarToken,
    ts.SyntaxKind.QuestionQuestionToken,
  ]);
  const purePrefix = new Set([
    ts.SyntaxKind.PlusToken, ts.SyntaxKind.MinusToken, ts.SyntaxKind.ExclamationToken, ts.SyntaxKind.TildeToken,
  ]);
  function callbackProof(registration, argument) {
    if (!argument || namedImport(registration.expression)?.[0] !== "bun:test") return null;
    const declarations = new Map();
    const visiting = new Set();
    const point = registration.getStart(source);

    function bindingValue(reference, callable, intrinsicCall = false) {
      const binding = symbol(reference);
      const [declaration] = binding?.declarations ?? [];
      if (!declaration || binding.declarations.length !== 1 || visiting.has(binding) || visiting.size >= 16)
        return false;
      const imported = namedImport(reference);
      if (imported?.[0] === "bun:test") {
        if (!intrinsicCall || imported[1] !== "expect") return false;
        declarations.set(binding, declaration.parent.parent.parent.getText(source));
        return true;
      }
      const value = initializer(reference);
      if (!value || !ts.isVariableStatement(declaration.parent.parent) ||
          declaration.parent.parent.parent !== source || declaration.end > point || callbackWrites.has(binding))
        return false;
      visiting.add(binding);
      const expression = ts.skipOuterExpressions(value);
      const proved = callable ? callback(expression) :
        primitive(expression) || (ts.isIdentifier(expression) && bindingValue(expression, false));
      visiting.delete(binding);
      if (proved) declarations.set(binding, declaration.getText(source));
      return proved;
    }

    function body(node, fn) {
      if (primitive(node) || ts.isRegularExpressionLiteral(node)) return true;
      if (ts.isIdentifier(node)) {
        const declaration = symbol(node)?.valueDeclaration;
        return (declaration && ts.isVariableDeclaration(declaration) &&
          declaration.pos >= fn.pos && declaration.end <= fn.end) ||
          bindingValue(node, false);
      }
      if (ts.isBlock(node)) return node.statements.every((statement) => body(statement, fn));
      if (ts.isVariableStatement(node)) {
        const list = node.declarationList;
        return !!(list.flags & ts.NodeFlags.Const) && list.declarations.every((decl) =>
          ts.isIdentifier(decl.name) && decl.initializer && body(decl.initializer, fn));
      }
      if (ts.isExpressionStatement(node) || ts.isParenthesizedExpression(node) ||
          ts.isVoidExpression(node) || ts.isTypeOfExpression(node) || ts.isAwaitExpression(node))
        return body(node.expression, fn);
      if (ts.isReturnStatement(node)) return !node.expression || body(node.expression, fn);
      if (ts.isPrefixUnaryExpression(node)) return purePrefix.has(node.operator) && body(node.operand, fn);
      if (ts.isBinaryExpression(node))
        return pureBinary.has(node.operatorToken.kind) && body(node.left, fn) && body(node.right, fn);
      if (ts.isCallExpression(node))
        return !node.questionDotToken && ts.isIdentifier(node.expression) && bindingValue(node.expression, true, true) &&
          node.arguments.every((value) => body(value, fn));
      return false;
    }

    function callback(node) {
      const value = ts.skipOuterExpressions(node);
      if (ts.isIdentifier(value)) return bindingValue(value, true);
      return (ts.isArrowFunction(value) || ts.isFunctionExpression(value)) && !value.asteriskToken &&
        !value.parameters.length && body(value.body, value);
    }

    if (!callback(argument)) return null;
    const registrationImport = symbol(registration.expression).declarations[0].parent.parent.parent;
    return JSON.stringify([file, registration.getText(source), registrationImport.getText(source),
      [...declarations.values()].sort()]);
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
  function bunImportPath(expression) {
    if (ts.isIdentifier(expression)) {
      const [declaration] = symbol(expression)?.declarations ?? [];
      if (declaration && ts.isNamespaceImport(declaration) && !declaration.parent.isTypeOnly &&
          simple(declaration.parent.parent.moduleSpecifier) === "bun:test") return [];
      const imported = namedImport(expression);
      return imported?.[0] === "bun:test" ? [imported[1]] : null;
    }
    if (!ts.isPropertyAccessExpression(expression) || expression.questionDotToken) return null;
    const parts = bunImportPath(expression.expression);
    return parts && [...parts, expression.name.text];
  }
  function safeRegistrationArgument(node) {
    const value = ts.skipOuterExpressions(node);
    if (primitive(value) || resolvedOf(value) !== null) return true;
    if (ts.isArrayLiteralExpression(value))
      return value.elements.every((item) => ts.isOmittedExpression(item) || safeRegistrationArgument(item));
    if (ts.isObjectLiteralExpression(value))
      return value.properties.every((item) => ts.isPropertyAssignment(item) && simple(item.name) !== null &&
        safeRegistrationArgument(item.initializer));
    return false;
  }
  function writesOutsideFunction(node, fn) {
    if (ts.isDeleteExpression(node)) return true;
    if ((ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) && ts.isWriteAccess(node))
      return true;
    if (ts.isIdentifier(node) && ts.isWriteAccess(node)) {
      const declaration = valueSymbol(node)?.valueDeclaration;
      if (!declaration || declaration.pos < fn.pos || declaration.end > fn.end) return true;
    }
    return ts.forEachChild(node, (child) => writesOutsideFunction(child, fn)) === true;
  }
  function safeRegistration(call) {
    if (!call || call.questionDotToken) return false;
    const factory = ts.isCallExpression(call.expression) ? call.expression : null;
    if (factory?.questionDotToken) return false;
    const parts = bunImportPath(factory?.expression ?? call.expression);
    if (!parts?.length) return false;
    const [root, ...modifiers] = parts;
    if ((!modifiers.length && (hooks.has(root) || root === "setDefaultTimeout")) ||
        (root === "jest" && modifiers.length === 1 && modifiers[0] === "setTimeout")) {
      if (factory) return false;
    } else if (!["test", "it", "describe"].includes(root) ||
        modifiers.some((name) => !["each", "skip", "only", "todo"].includes(name)) ||
        (factory ? modifiers.at(-1) !== "each" || !factory.arguments.every(safeRegistrationArgument) :
          modifiers.includes("each"))) {
      return false;
    }
    return call.arguments.every((argument) => {
      let value = ts.skipOuterExpressions(argument);
      if (root !== "describe" && root !== "setDefaultTimeout" && root !== "jest" && ts.isIdentifier(value)) {
        const binding = symbol(value);
        const declaration = binding?.valueDeclaration;
        if (declaration && !callbackWrites.has(binding)) {
          if (ts.isFunctionDeclaration(declaration)) value = declaration;
          else if (declaration.end <= argument.getStart(source)) {
            const initial = initializer(value);
            const callback = initial && ts.skipOuterExpressions(initial);
            if (callback && (ts.isArrowFunction(callback) || ts.isFunctionExpression(callback))) value = callback;
          }
        }
      }
      if (!ts.isArrowFunction(value) && !ts.isFunctionExpression(value) && !ts.isFunctionDeclaration(value))
        return safeRegistrationArgument(value);
      if (writesOutsideFunction(value, value)) return false;
      if (root !== "describe") return root !== "setDefaultTimeout" && root !== "jest";
      if (value.parameters.some((parameter) => parameter.initializer || !ts.isIdentifier(parameter.name)))
        return false;
      return ts.isBlock(value.body) ? value.body.statements.every((item) => safeRegistration(statementCall(item))) :
        ts.isCallExpression(value.body) && safeRegistration(value.body);
    });
  }
  function topLevelStatements() {
    const statements = [];
    const sites = [];
    let point = 0;
    for (const statement of source.statements) {
      const start = statement.getStart(source);
      while (point < wanted.length && wanted[point][0] < start) point++;
      while (point < wanted.length && wanted[point][0] < statement.end) {
        const [offset, address] = wanted[point++];
        sites.push([address, [statements.length, offset - start]]);
      }
      statements.push([statement.getText(source), safeRegistration(statementCall(statement)),
        ts.isFunctionDeclaration(statement)]);
    }
    return { statements, sites: Object.fromEntries(sites) };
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
          if (ts.isIdentifier(declaration.name) && !callbackWrites.has(symbol(declaration.name)))
            constants[declaration.name.text] = resolvedOf(declaration.initializer);
        }
      } else if (ts.isFunctionDeclaration(statement) && statement.name && statement.body) {
        const param = singleParameter(statement);
        const [first, ...remaining] = statement.body.statements;
        const setter = statementCall(first);
        const setterImport = setter && namedImport(setter.expression);
        if (!param || callbackWrites.has(symbol(param)) || callbackWrites.has(symbol(statement.name)) ||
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

  // `dirty` says that an enclosing describe's name is one the code computes, so no name under
  // it is the literal registration of a case.
  function inspect(node, scopes = [], dirty = false, placement = [], context = [], directScope = source,
    phase = { count: 1, scopes: [] }) {
    const within = (child) => inspect(child, scopes, dirty, placement, context, directScope, phase);
    if (ts.isFunctionLike(node) && node.body) {
      const name = simple(node.name) ??
        (ts.isVariableDeclaration(node.parent) ? simple(node.parent.name) : null);
      const declaration = ts.isFunctionDeclaration(node) && node.parent === source
        ? name : [ts.SyntaxKind[node.kind], name];
      const ordinal = nextOrdinal(functionPositions, JSON.stringify([context, declaration]));
      const nested = [...context, [declaration, ordinal]];
      return ts.forEachChild(node, (child) =>
        inspect(child, scopes, dirty, placement, nested, null, { count: null, scopes: phase.scopes }));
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
      anchor(node, context);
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
      anchor(node, context);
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
    const direct = api === root && !computedName && !phase.scopes.length && statementExecution(node, source) === 1;
    const phaseSlot = direct ? (kind === "row" ? callbackSlot : kind === "hook" ? 0 : -1) : -1;
    anchor(node, context, kind === "describe" ? -1 : slot, phaseSlot);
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
      const suitePhase = { count, scopes: [...phase.scopes, [line + 1, character + 1]] };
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
    calls.push({
      kind,
      table,
      // Whether this call's own name, or an enclosing describe's, is one the code computes: a
      // case the source does not name literally is no literal registration of that case.
      computed: computedName || dirty,
      key: JSON.stringify([...identity, ordinal]),
      id: [file, ...scopes, label],
      phaseRegistration: {
        calls: phaseExecution(phase.count, statementExecution(node, directScope)),
        scopes: phase.scopes,
        table: table ? tableRegistration(node) : null,
      },
      registrationContext: context.length ? JSON.stringify(context) : null,
      suitePlacement: JSON.stringify(placement),
      scopeSite: scopePosition ? [scopePosition.line + 1, scopePosition.character + 1] : null,
      directStatement: ts.isExpressionStatement(node.parent) && node.parent.parent === directScope,
      hookCallback: kind === "hook" && title && !ts.isSpreadElement(title)
        ? syntax(ts.skipParentheses(title))
        : null,
      raw,
      literal,
      resolved,
      preloadMode: kind === "default" ? preloadMode(node) : null,
      map: kind === "hook" ? hookMap(operand) : null,
      line: lineOf(node),
      column: source.getLineAndCharacterOfPosition(node.getStart(source)).character + 1,
    });
    node.arguments.forEach((arg) => within(arg));
  }
  inspect(source);
  return {
    calls,
    problems,
    leadingImport: wanted.length ? leadingImport() : null,
    phaseExports: wanted.length ? phaseExports() : null,
    anchors: Object.fromEntries([...anchors].map(([key, value]) => [key, value.address])),
    phaseAnchors: Object.fromEntries([...anchors].flatMap(([key, value]) =>
      value.phaseAddress ? [[key, value.phaseAddress]] : [])),
    topLevel: changed && wanted.length ? topLevelStatements() : null,
    // Whether any name of this file is one the code computes. The rows below are the ones the
    // source does name literally, which a file with a computed name beside them still has: only
    // the computed name is left out, not every literal name beside it.
    computedNames,
    staticRows: calls
      .filter((call) => call.kind === "row" && !call.computed)
      .map((call) => call.id),
  };
}

process.stdout.write(
  JSON.stringify(
    Object.fromEntries(Object.entries(input).map(([key, [file, text, positions, changed]]) =>
      [key, scan(file, text, positions, changed)]))
  )
);
