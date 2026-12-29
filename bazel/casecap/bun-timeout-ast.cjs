// One syntax-tree pass for every source read by bun_timeouts.py. The compiler comes
// from the repository's pinned Bazel target, not a globally installed parser.
const fs = require("node:fs");
const ts = require(process.argv[2]);
const input = JSON.parse(fs.readFileSync(0, "utf8"));
const hooks = new Set(["beforeAll", "beforeEach", "afterEach", "afterAll"]);
const roots = new Set([...hooks, "test", "it", "describe", "setDefaultTimeout", "jest"]);
const retry = new Set(["retry", "repeat", "repeats"]);

function scan(file, text, positions = []) {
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
  let hasDirectEval = false;
  const starts = source.getLineStarts();
  const wanted = positions.flatMap(([line, column]) => {
    const offset = starts[line - 1] + column - 1;
    return offset < (starts[line] ?? text.length) ? [[offset, `${line}:${column}`]] : [];
  });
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
  function anchor(node, context, timeoutSlot = -1, callbackSlot = -1, eager = false) {
    const start = node.getStart(source);
    const match = wanted.filter(([position]) => position >= start && position < node.expression.end);
    if (!match.length) return;
    const prefix = [file, context, syntax(node.expression)];
    const args = node.arguments.flatMap((arg, index) => index === timeoutSlot ? [] : [syntax(arg)]);
    const address = JSON.stringify([...prefix, args]);
    const callback = callbackSlot >= 0 ? callbackIdentity(node.arguments[callbackSlot], eager) : null;
    const phaseAddress = callback && JSON.stringify([...prefix, node.arguments.flatMap((arg, index) =>
      index === timeoutSlot ? [] : [index === callbackSlot ? callback : syntax(arg)])]);
    for (const [, key] of match) {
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
    if (wanted.length && ts.isCallExpression(node) && simple(ts.skipParentheses(node.expression)) === "eval")
      hasDirectEval = true;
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
  function closureIdentity(callback) {
    const captures = [];
    let ambiguous = false;
    function visit(node) {
      const binding = ts.isIdentifier(node) && valueSymbol(node);
      const declaration = binding?.valueDeclaration;
      if (declaration && (declaration.pos < callback.pos || declaration.end > callback.end)) {
        let scope = declaration;
        while (scope && !ts.isBlockScope(scope, scope.parent)) scope = scope.parent;
        if (scope !== source) {
          const value = ts.isVariableDeclaration(declaration) && declaration.parent.flags & ts.NodeFlags.Const &&
            declaration.initializer && ts.skipOuterExpressions(declaration.initializer);
          if (!value || callbackWrites.has(binding) ||
              !(ts.isStringLiteral(value) || ts.isNumericLiteral(value) || ts.isNoSubstitutionTemplateLiteral(value) ||
                [ts.SyntaxKind.TrueKeyword, ts.SyntaxKind.FalseKeyword, ts.SyntaxKind.NullKeyword].includes(value.kind))) {
            ambiguous = true;
            return;
          }
          captures.push([node.text, syntax(value)]);
        }
      }
      ts.forEachChild(node, visit);
    }
    visit(callback);
    return ambiguous ? null : ["function", syntax(callback), captures];
  }
  function callbackIdentity(argument, eager, seen = new Set()) {
    if (!argument) return null;
    const value = ts.skipOuterExpressions(argument);
    if (ts.isArrowFunction(value) || ts.isFunctionExpression(value)) return closureIdentity(value);
    if (!ts.isIdentifier(value)) return null;
    const binding = symbol(value);
    const declaration = binding?.valueDeclaration;
    if (!declaration || seen.has(binding) || binding.declarations.length !== 1) return null;
    const writes = callbackWrites.get(binding) ?? [];
    if (ts.isFunctionDeclaration(declaration) && declaration.parent === source) {
      return !hasDirectEval && !writes.length ? closureIdentity(declaration) : null;
    }
    if (!ts.isVariableDeclaration(declaration) || !ts.isIdentifier(declaration.name) ||
        !ts.isVariableStatement(declaration.parent.parent) || declaration.parent.parent.parent !== source ||
        declaration.end > value.getStart(source)) return null;
    const mutable = !!(declaration.parent.flags & ts.NodeFlags.Let);
    if (!(declaration.parent.flags & (ts.NodeFlags.Const | ts.NodeFlags.Let)) ||
        (mutable && hasDirectEval) || (writes.length && (!mutable || !eager))) return null;
    // A mutable alias has a known value only along a straight-line module execution.
    let selected = declaration.initializer;
    for (const write of writes) {
      const assignment = write.parent;
      if (!ts.isBinaryExpression(assignment) || assignment.left !== write ||
          assignment.operatorToken.kind !== ts.SyntaxKind.EqualsToken ||
          !ts.isExpressionStatement(assignment.parent) || assignment.parent.parent !== source) return null;
      if (assignment.end < value.getStart(source)) selected = assignment.right;
    }
    seen.add(binding);
    const identity = callbackIdentity(selected, true, seen);
    return identity && selected && !ts.isIdentifier(ts.skipOuterExpressions(selected))
      ? ["binding", declaration.name.text, identity] : identity;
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
    const phaseSlot = kind === "row" ? callbackSlot : kind === "hook" ? 0 : -1;
    const atModule = ts.isExpressionStatement(node.parent) && node.parent.parent === source;
    anchor(node, context, kind === "describe" ? -1 : slot, phaseSlot, atModule);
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
    anchors: Object.fromEntries([...anchors].map(([key, value]) => [key, value.address])),
    phaseAnchors: Object.fromEntries([...anchors].flatMap(([key, value]) =>
      value.phaseAddress ? [[key, value.phaseAddress]] : [])),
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
    Object.fromEntries(Object.entries(input).map(([key, [file, text, positions]]) => [key, scan(file, text, positions)]))
  )
);
