// One syntax-tree pass for every source read by bun_timeouts.py. The compiler comes
// from the repository's pinned Bazel target, not a globally installed parser.
const fs = require("node:fs");
const ts = require(process.argv[2]);
const input = JSON.parse(fs.readFileSync(0, "utf8"));
const hooks = new Set(["beforeAll", "beforeEach", "afterEach", "afterAll"]);
const roots = new Set([...hooks, "test", "it", "describe", "setDefaultTimeout", "jest"]);
const globals = new Set([...roots, "mock", "vi"]);
const mockApis = new Set(["mock.module", "jest.mock", "vi.mock"]);
const mockRoots = new Set(["mock", "jest", "vi"]);
const unknownMock = (api) => /^(?:mock|jest|vi)\.unknown(?:\.|$)/.test(api ?? "");
const loaderApi = (api) => /^bun\.(?:plugin|unknown)(?:\.|$)/.test(api ?? "");
const retry = new Set(["retry", "repeat", "repeats"]);
const globalObjects = new Set(["globalThis", "global", "self"]);
const computedBun = "computed-bun";
function memberAlias(value, member) {
  if (value === "*") return member === "default" ? "*" : (member ?? "unknown");
  return `${value === computedBun ? "bun" : value}.${member ?? "unknown"}`;
}

function scan(file, text, external = {}, wanted = [], wrappers = {}, wantedWrappers = []) {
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
  const symbol = (node) =>
    node && ts.isShorthandPropertyAssignment(node.parent) && node.parent.name === node
      ? types.getShorthandAssignmentValueSymbol(node.parent)
      : types.getSymbolAtLocation(node);
  const aliases = new Map();
  const binds = [];
  const calls = [];
  const problems = [];
  let computedNames = false;
  const occurrence = new Map();
  const assigned = new Map();
  const invoked = new Map();
  const references = new Map();
  const written = new Set();
  let directEval = false;
  const namedImports = [];
  const unmodeledImports = new Set();
  const callNodes = [];
  const loaderMembers = [];
  const dynamicLoads = [];
  const loadNodes = new Set();
  const mocks = [];
  const virtualModules = [];
  let transformsModules = false;
  const sites = [];
  const index = (map, key, node) => key && map.set(key, [...(map.get(key) ?? []), node]);
  const lineOf = (node) => source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  const simple = (node) =>
    node && (ts.isIdentifier(node) || ts.isStringLiteral(node)) ? node.text : null;
  const literalText = (node) =>
    node && (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node))
      ? node.text
      : null;
  const propertyAccess = (node) =>
    ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node);
  const memberName = (node) =>
    ts.isPropertyAccessExpression(node) ? node.name.text : literalText(node.argumentExpression);
  function outerUse(node) {
    let outer = node;
    while (outer.parent && ts.skipOuterExpressions(outer.parent) === node) outer = outer.parent;
    return outer;
  }
  function directModule(expr) {
    if (expr && ts.isAwaitExpression(expr)) expr = expr.expression;
    if (
      expr &&
      ts.isCallExpression(expr) &&
      expr.arguments.length === 1 &&
      (expr.expression.kind === ts.SyntaxKind.ImportKeyword ||
        simple(expr.expression) === "require")
    ) {
      return literalText(expr.arguments[0]);
    }
  }
  function callee(expr) {
    expr = ts.skipOuterExpressions(expr);
    const module = directModule(expr);
    if (module === "bun:test") return "*";
    if (module === "bun") return "bun";
    if (ts.isIdentifier(expr)) {
      const name = symbol(expr);
      return name
        ? aliases.get(name)
        : expr.text === "Bun"
          ? "bun"
          : globals.has(expr.text)
            ? expr.text
            : undefined;
    }
    if (propertyAccess(expr)) {
      const receiver = ts.skipOuterExpressions(expr.expression);
      const member = memberName(expr);
      if (
        ts.isIdentifier(receiver) &&
        !symbol(receiver)?.declarations?.length &&
        globalObjects.has(receiver.text)
      )
        return member === "Bun" ? "bun" : member === null ? computedBun : undefined;
      const left = callee(expr.expression);
      return left ? memberAlias(left, member) : undefined;
    }
    if (ts.isCallExpression(expr)) {
      const api = callee(expr.expression);
      return api === "bun.jest" ? "*" : api;
    }
  }
  function collect(node) {
    if (ts.isImportDeclaration(node)) {
      const name = simple(node.moduleSpecifier);
      const clause = node.importClause;
      const bindings = clause?.namedBindings;
      if (!clause?.isTypeOnly) {
        if (!clause || clause.name || (bindings && ts.isNamespaceImport(bindings)))
          unmodeledImports.add(name);
        if (bindings && ts.isNamedImports(bindings)) {
          for (const item of bindings.elements)
            if (!item.isTypeOnly) namedImports.push([name, (item.propertyName ?? item.name).text]);
        }
      }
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
      if (name === "bun" && clause && !clause.isTypeOnly) {
        if (clause.name) aliases.set(symbol(clause.name), "bun");
        if (bindings && ts.isNamespaceImport(bindings)) aliases.set(symbol(bindings.name), "bun");
        if (bindings && ts.isNamedImports(bindings)) {
          for (const item of bindings.elements)
            if (!item.isTypeOnly && simple(item.propertyName ?? item.name) === "plugin")
              aliases.set(symbol(item.name), "bun.plugin");
        }
      }
      if (name === "bun:test" && clause && !clause.isTypeOnly) {
        if (clause.name) aliases.set(symbol(clause.name), "*");
        if (bindings && ts.isNamespaceImport(bindings)) aliases.set(symbol(bindings.name), "*");
        if (bindings && ts.isNamedImports(bindings)) {
          for (const item of bindings.elements)
            if (!item.isTypeOnly)
              aliases.set(
                symbol(item.name),
                memberAlias("*", simple(item.propertyName ?? item.name))
              );
        }
      }
      if (name && Object.hasOwn(wrappers, name) && !node.importClause?.isTypeOnly) {
        const binding = node.importClause?.namedBindings;
        for (const item of binding && ts.isNamedImports(binding) ? binding.elements : []) {
          const key = (item.propertyName ?? item.name).text;
          if (!item.isTypeOnly && Object.hasOwn(wrappers[name], key))
            aliases.set(symbol(item.name), wrappers[name][key]);
        }
      }
    }
    if (ts.isExportDeclaration(node) && !node.isTypeOnly && node.moduleSpecifier)
      unmodeledImports.add(simple(node.moduleSpecifier));
    if (ts.isCallExpression(node)) {
      const target = node.expression;
      callNodes.push(node);
      if (ts.isIdentifier(target) && target.text === "eval") directEval = true;
    }
    if (propertyAccess(node) && ["require", "createRequire"].includes(memberName(node)))
      loaderMembers.push(node);
    if (ts.isVariableDeclaration(node) && node.initializer) binds.push(node);
    if (
      ts.isBinaryExpression(node) &&
      ts.isIdentifier(node.left) &&
      node.operatorToken.kind >= ts.SyntaxKind.FirstAssignment &&
      node.operatorToken.kind <= ts.SyntaxKind.LastAssignment
    )
      index(assigned, symbol(node.left), node.right);
    if (ts.isCallExpression(node) && ts.isIdentifier(node.expression))
      index(invoked, symbol(node.expression), node);
    if (ts.isIdentifier(node) && ts.isAssignmentTarget(node)) written.add(symbol(node));
    if (ts.isIdentifier(node)) index(references, symbol(node), node);
    ts.forEachChild(node, collect);
  }
  collect(source);
  function createRequire(expr) {
    if (ts.isIdentifier(expr)) {
      const [module, name] = importOf(symbol(expr)) ?? [];
      return (module === "node:module" || module === "module") && name === "createRequire";
    }
    if (!propertyAccess(expr) || memberName(expr) !== "createRequire") return false;
    const receiver = ts.skipOuterExpressions(expr.expression);
    const [module] = importOf(symbol(receiver)) ?? [];
    return ["node:module", "module"].includes(module ?? directModule(receiver));
  }
  const importMeta = (expr) =>
    ts.isMetaProperty(expr) && expr.keywordToken === ts.SyntaxKind.ImportKeyword;
  function loader(expr, seen) {
    expr = ts.skipOuterExpressions(expr);
    if (expr.kind === ts.SyntaxKind.ImportKeyword || simple(expr) === "require") return "local";
    if (propertyAccess(expr) && memberName(expr) === "require") {
      const receiver = ts.skipOuterExpressions(expr.expression);
      return importMeta(receiver) || simple(receiver) === "module" ? "local" : "unknown";
    }
    if (ts.isCallExpression(expr) && createRequire(ts.skipOuterExpressions(expr.expression))) {
      const [anchor] = expr.arguments;
      return anchor &&
        propertyAccess(anchor) &&
        memberName(anchor) === "url" &&
        importMeta(anchor.expression)
        ? "local"
        : "unknown";
    }
    if (ts.isIdentifier(expr) && (seen?.size ?? 0) < 32) {
      const name = symbol(expr);
      const value = initializer(expr);
      if (value && !seen?.has(name)) {
        seen ??= new Set();
        seen.add(name);
        const kind = loader(value, seen);
        if (kind) return written.has(name) ? "unknown" : kind;
      }
    }
  }
  function recordLoaderUse(node, allowAlias) {
    const outer = outerUse(node);
    const parent = outer.parent;
    if (ts.isCallExpression(parent) && parent.expression === outer) return;
    if (
      allowAlias &&
      ts.isVariableDeclaration(parent) &&
      parent.initializer === outer &&
      ts.isIdentifier(parent.name) &&
      initializer(parent.name) === outer &&
      !written.has(symbol(parent.name))
    )
      return;
    dynamicLoads.push([null, null]);
    loadNodes.add(node);
  }
  for (const member of loaderMembers)
    if (loader(member) || createRequire(member)) recordLoaderUse(member, !createRequire(member));
  for (const call of callNodes) {
    const target = ts.skipOuterExpressions(call.expression);
    const kind = loader(target);
    if (createRequire(target)) {
      loadNodes.add(call);
      recordLoaderUse(call, true);
    }
    if (!kind) continue;
    loadNodes.add(call);
    const [argument] = call.arguments;
    const fixed =
      argument && ts.isIdentifier(argument) && !written.has(symbol(argument))
        ? initializer(argument)
        : undefined;
    const specifier = kind === "local" ? (literalText(argument) ?? literalText(fixed)) : null;
    let outer = outerUse(call);
    if (outer.parent && ts.isAwaitExpression(outer.parent)) outer = outerUse(outer.parent);
    const binding =
      ts.isVariableDeclaration(outer.parent) &&
      outer.parent.initializer === outer &&
      ts.isObjectBindingPattern(outer.parent.name)
        ? outer.parent.name
        : null;
    const names = binding?.elements.map((item) =>
      item.dotDotDotToken || item.initializer ? null : simple(item.propertyName ?? item.name)
    );
    dynamicLoads.push([specifier, names?.every((name) => name !== null) ? names : null]);
  }
  for (const uses of references.values()) {
    const [use] = uses;
    if (!(createRequire(use) || loader(use))) continue;
    for (const reference of uses) {
      if (ts.isDeclarationName(reference) || ts.isTypeNode(reference.parent)) continue;
      recordLoaderUse(reference, !createRequire(reference));
    }
  }
  function bindPattern(name, value, unread) {
    if (ts.isIdentifier(name)) {
      const key = symbol(name);
      if (!key || aliases.has(key)) return false;
      aliases.set(key, value);
      return true;
    }
    const root = value.split(".")[0];
    if (
      root !== "*" &&
      root !== "unknown" &&
      root !== "bun" &&
      root !== computedBun &&
      !roots.has(root) &&
      !mockRoots.has(root)
    )
      return false;
    if (root === "bun" && value !== "bun" && !loaderApi(value)) return false;
    if (!ts.isObjectBindingPattern(name)) {
      transformsModules ||= root === "bun" || root === computedBun;
      unread.set(name, "a Bun registration is used as a value, so its timeout is UNKNOWN");
      return false;
    }
    let updated = false;
    for (const item of name.elements) {
      const property = item.propertyName ?? item.name;
      const member = ts.isComputedPropertyName(property)
        ? literalText(property.expression)
        : simple(property);
      if (item.dotDotDotToken && name.elements.length === 1 && !item.initializer) {
        updated = bindPattern(item.name, value, unread) || updated;
      } else if (item.dotDotDotToken || member === null || item.initializer) {
        unread.set(item, "computed Bun registration or mock binding is UNKNOWN");
        transformsModules ||= root === "bun" || root === computedBun;
      } else {
        updated = bindPattern(item.name, memberAlias(value, member), unread) || updated;
      }
    }
    return updated;
  }
  function bindAliases() {
    const unread = new Map();
    for (let updated = true; updated; ) {
      updated = false;
      for (const node of binds) {
        const value = callee(node.initializer);
        if (value) updated = bindPattern(node.name, value, unread) || updated;
      }
    }
    return unread;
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
  function importOf(name) {
    const declaration = name?.declarations?.[0];
    if (!declaration) return null;
    if (ts.isImportSpecifier(declaration)) {
      const clause = declaration.parent.parent;
      if (declaration.isTypeOnly || clause.isTypeOnly) return null;
      return [
        clause.parent.moduleSpecifier.text,
        (declaration.propertyName ?? declaration.name).text,
      ];
    }
    if (ts.isImportClause(declaration) || ts.isNamespaceImport(declaration))
      return [ts.findAncestor(declaration, ts.isImportDeclaration).moduleSpecifier.text, null];
    return null;
  }
  const externalValue = (specifier, name) =>
    name !== null && Object.hasOwn(external, specifier) && Object.hasOwn(external[specifier], name)
      ? external[specifier][name]
      : undefined;
  function resolvedOf(operand) {
    let steps = 256;
    const needs = new Map();
    const reads = new Map();
    function value(node, scope) {
      if (!node || --steps < 0) return undefined;
      const literal = literalOf(node);
      if (literal !== null) return literal;
      if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) return node.text;
      if (ts.isParenthesizedExpression(node) || ts.isAsExpression(node))
        return value(node.expression, scope);
      if (ts.isBinaryExpression(node)) {
        const left = value(node.left, scope);
        const right = value(node.right, scope);
        if (typeof left !== "number" || typeof right !== "number") return undefined;
        if (node.operatorToken.kind === ts.SyntaxKind.AsteriskToken) return left * right;
        if (node.operatorToken.kind === ts.SyntaxKind.PlusToken) return left + right;
        return undefined;
      }
      if (ts.isPropertyAccessExpression(node) && node.name.text === "length") {
        const target = value(node.expression, scope);
        return Array.isArray(target) || typeof target === "string" ? target.length : undefined;
      }
      if (ts.isIdentifier(node)) {
        const name = symbol(node);
        if (scope.has(name)) return scope.get(name);
        const imported = importOf(name);
        if (!imported) return value(initializer(node), scope);
        const known = externalValue(...imported);
        if (imported[1] !== null) reads.set(JSON.stringify(imported), imported);
        if (known === undefined && imported[1] !== null)
          needs.set(JSON.stringify(imported), imported);
        return known;
      }
      if (ts.isCallExpression(node)) return helperCall(node, scope);
      return undefined;
    }
    function helperCall(node, scope) {
      const fn = ts.isIdentifier(node.expression) && symbol(node.expression);
      if (directEval || fn?.declarations?.length !== 1 || written.has(fn)) return undefined;
      const declaration = fn.valueDeclaration;
      const helper =
        declaration && ts.isFunctionDeclaration(declaration)
          ? declaration
          : initializer(node.expression);
      if (
        !helper?.body ||
        !(
          ts.isFunctionDeclaration(helper) ||
          ts.isArrowFunction(helper) ||
          ts.isFunctionExpression(helper)
        ) ||
        helper.asteriskToken ||
        helper.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.AsyncKeyword)
      )
        return undefined;
      const result = ts.isBlock(helper.body) ? returned(helper.body) : helper.body;
      const args = [];
      for (const argument of node.arguments) {
        const item = ts.isSpreadElement(argument) ? undefined : value(argument, scope);
        if (item === undefined) return undefined;
        args.push(item);
      }
      const inner = new Map(scope);
      for (const [position, parameter] of helper.parameters.entries()) {
        if (!ts.isIdentifier(parameter.name) || written.has(symbol(parameter.name)))
          return undefined;
        let bound = parameter.dotDotDotToken ? args.slice(position) : args[position];
        if (bound === undefined && parameter.initializer)
          bound = value(parameter.initializer, inner);
        if (bound === undefined) return undefined;
        inner.set(symbol(parameter.name), bound);
      }
      return value(result, inner);
    }
    function returned(body) {
      const statements = body.statements;
      const last = statements[statements.length - 1];
      const constants = statements
        .slice(0, -1)
        .every(
          (statement) =>
            ts.isVariableStatement(statement) &&
            statement.declarationList.flags & ts.NodeFlags.Const
        );
      return constants && last && ts.isReturnStatement(last) ? last.expression : undefined;
    }
    const result = value(operand, new Map());
    return {
      value: typeof result === "number" ? result : null,
      needs: [...needs.values()],
      reads: [...reads.values()],
    };
  }
  const exported = (name) =>
    name?.declarations?.some((item) => ts.getCombinedModifierFlags(item) & ts.ModifierFlags.Export);
  function reachOf(...operands) {
    const modules = new Set();
    const seen = new Set();
    let escapes = false;
    function visit(node) {
      if (!node || seen.has(node)) return;
      seen.add(node);
      if (ts.isCallExpression(node) && directModule(node)) modules.add(directModule(node));
      if (ts.isIdentifier(node)) {
        const name = symbol(node);
        for (const declaration of name?.declarations ?? []) {
          const imported = importOf(name);
          if (imported) modules.add(imported[0]);
          const holder = ts.findAncestor(
            declaration,
            (item) =>
              ts.isVariableDeclaration(item) || ts.isParameter(item) || ts.isFunctionLike(item)
          );
          if (holder && ts.isVariableDeclaration(holder)) visit(holder.initializer);
          else if (holder && ts.isParameter(holder)) {
            visit(holder.initializer);
            const owner = holder.parent;
            const at = owner.parameters.indexOf(holder);
            const named =
              owner.name ??
              (ts.isVariableDeclaration(owner.parent) ? owner.parent.name : undefined);
            const fn = named && symbol(named);
            escapes ||=
              !fn ||
              exported(fn) ||
              (references.get(fn) ?? []).some(
                (ref) =>
                  ref !== named &&
                  !(ts.isCallExpression(ref.parent) && ref.parent.expression === ref)
              );
            for (const call of invoked.get(fn) ?? [])
              call.arguments.slice(at, holder.dotDotDotToken ? undefined : at + 1).forEach(visit);
          } else if (holder && ts.isFunctionLike(holder)) visit(holder.body);
        }
        (assigned.get(name) ?? []).forEach(visit);
      }
      ts.forEachChild(node, visit);
    }
    operands.forEach(visit);
    return { modules: [...modules].sort(), escapes };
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

  function inertValue(node) {
    return (
      !!node &&
      (literalText(node) !== null ||
        ts.isNumericLiteral(node) ||
        node.kind === ts.SyntaxKind.TrueKeyword ||
        node.kind === ts.SyntaxKind.FalseKeyword ||
        node.kind === ts.SyntaxKind.NullKeyword ||
        ts.isArrowFunction(node) ||
        ts.isFunctionExpression(node) ||
        (ts.isObjectLiteralExpression(node) &&
          node.properties.every(
            (prop) =>
              ts.isPropertyAssignment(prop) &&
              simple(prop.name) !== null &&
              inertValue(prop.initializer)
          )))
    );
  }
  function objectPluginModules(node) {
    const [options] = node.arguments;
    if (node.arguments.length !== 1 || !ts.isObjectLiteralExpression(options)) return;
    const setups = options.properties.filter((prop) => simple(prop.name) === "setup");
    if (
      setups.length !== 1 ||
      options.properties.some(
        (prop) =>
          prop !== setups[0] &&
          !(
            ts.isPropertyAssignment(prop) &&
            simple(prop.name) === "name" &&
            literalText(prop.initializer) !== null
          )
      )
    )
      return;
    const setup = setups[0];
    if (!ts.isMethodDeclaration(setup) || !setup.body) return;
    if (!setup.parameters.length && !setup.body.statements.length) return [];
    if (
      setup.parameters.length !== 1 ||
      !ts.isIdentifier(setup.parameters[0].name) ||
      setup.parameters[0].initializer ||
      setup.parameters[0].dotDotDotToken
    )
      return;
    const builder = symbol(setup.parameters[0].name);
    if (!builder) return;
    const modules = [];
    for (const statement of setup.body.statements) {
      if (!ts.isExpressionStatement(statement) || !ts.isCallExpression(statement.expression))
        return;
      const { expression, arguments: args } = statement.expression;
      if (
        args.length !== 2 ||
        !propertyAccess(expression) ||
        memberName(expression) !== "module" ||
        !ts.isIdentifier(expression.expression) ||
        symbol(expression.expression) !== builder
      )
        return;
      const name = literalText(args[0]);
      if (
        name === null ||
        name.startsWith(".") ||
        name === "bun" ||
        !/^(?:@[\w.-]+\/)?[\w.-]+(?:\/[\w.-]+)*$/.test(name) ||
        !ts.isArrowFunction(args[1]) ||
        args[1].parameters.length ||
        args[1].modifiers?.length
      )
        return;
      const body = ts.skipOuterExpressions(args[1].body);
      if (
        !ts.isObjectLiteralExpression(body) ||
        !inertValue(body) ||
        body.properties.length !== 2 ||
        !body.properties.some(
          (prop) => simple(prop.name) === "loader" && literalText(prop.initializer) === "object"
        ) ||
        !body.properties.some(
          (prop) =>
            simple(prop.name) === "exports" && ts.isObjectLiteralExpression(prop.initializer)
        )
      )
        return;
      modules.push(name);
    }
    return modules;
  }

  function inspect(node, scopes = []) {
    if (!ts.isCallExpression(node)) return ts.forEachChild(node, (child) => inspect(child, scopes));
    const api = callee(node.expression);
    if (loaderApi(api)) {
      const modules = api === "bun.plugin" ? objectPluginModules(node) : undefined;
      if (modules) virtualModules.push(...modules);
      else transformsModules = true;
    }
    if (mockApis.has(api)) mocks.push(literalText(node.arguments[0]));
    else if (unknownMock(api) || api === "unknown") mocks.push(null);
    if (api === "unknown")
      problems.push(`${file}:${lineOf(node)}: computed Bun registration or mock is UNKNOWN`);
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
      api.split(".").some((part) => part === "apply" || part === "call" || part === "bind") ||
      (modifier &&
        /^(?:each|if|skipIf|todoIf|failingIf|serialIf|concurrentIf)$/.test(modifier) &&
        !ts.isCallExpression(node.expression))
    ) {
      return ts.forEachChild(node, (child) => inspect(child, scopes));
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
    if (!kind) return ts.forEachChild(node, (child) => inspect(child, scopes));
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
      let hidden = false;
      for (const prop of operand.properties) {
        const key = simple(prop.name);
        if (retry.has(key))
          problems.push(`${file}:${lineOf(prop)}: Bun retries/repeats are not allowed`);
        if (!key) {
          hidden = true;
          problems.push(
            `${file}:${lineOf(prop)}: computed or spread Bun test options are not allowed`
          );
        }
        if (key === "timeout") {
          if (found) problems.push(`${file}:${lineOf(prop)}: duplicate Bun timeout property`);
          found = ts.isPropertyAssignment(prop) ? prop.initializer : prop.name;
        }
      }
      if (!hidden) operand = found;
    }
    if (kind === "describe") {
      if (operand)
        problems.push(
          `${file}:${lineOf(node)}: put timeouts on the Bun hook or case, not describe`
        );
      node.arguments.forEach((arg, index) => {
        inspect(arg, index === callbackSlot ? [...scopes, label] : scopes);
      });
      return;
    }
    if (api.split(".").includes("unknown"))
      problems.push(`${file}:${lineOf(node)}: computed Bun test method is not allowed`);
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
    const {
      value: resolved,
      needs,
      reads,
    } = spreadRaw === undefined ? resolvedOf(operand) : { value: null, needs: [], reads: [] };
    const map = kind === "hook" ? hookMap(operand) : null;
    const record = {
      kind,
      table,
      key: JSON.stringify([...identity, ordinal]),
      id: [file, ...scopes, label],
      raw,
      literal,
      resolved,
      needs,
      reads,
      reach: [],
      escapes: false,
      passthrough: false,
      preloadMode: kind === "default" ? preloadMode(node) : null,
      map,
      line: lineOf(node),
    };
    if (raw !== null && resolved === null && map === null) {
      const reached = spreadCall
        ? reachOf(spreadCall.expression, ...spreadCall.arguments.slice(1))
        : reachOf(spread?.expression ?? operand);
      record.reach = reached.modules;
      record.escapes = reached.escapes;
    }
    calls.push(record);
    sites.push({
      record,
      root,
      inner: ts.findAncestor(node.parent, ts.isFunctionLike),
      through:
        spreadRaw === undefined && map === null
          ? throughOf(node, slot, kind === "row" && callbackSlot !== 0 ? 0 : null, operand)
          : undefined,
    });
    node.arguments.forEach((arg) => {
      inspect(arg, scopes);
    });
  }
  function throughOf(node, slot, titleSlot, operand) {
    if (!operand || node.arguments[slot] !== operand || !ts.isIdentifier(operand)) return undefined;
    const name = symbol(operand);
    const parameter = name?.valueDeclaration;
    if (!parameter || !ts.isParameter(parameter) || parameter.initializer || written.has(name))
      return undefined;
    const owner = parameter.parent;
    if (
      ts.findAncestor(node.parent, ts.isFunctionLike) !== owner ||
      owner.parameters.indexOf(parameter) !== slot
    )
      return undefined;
    if (titleSlot === null) return owner;
    const title = node.arguments[titleSlot];
    const declared = title && ts.isIdentifier(title) ? symbol(title)?.valueDeclaration : undefined;
    return declared?.parent === owner && owner.parameters.indexOf(declared) === titleSlot
      ? owner
      : undefined;
  }
  const outer = (node) => {
    let up = node.parent;
    while (
      up &&
      (ts.isParenthesizedExpression(up) ||
        ts.isAsExpression(up) ||
        ts.isSatisfiesExpression(up) ||
        ts.isTypeAssertionExpression(up))
    )
      up = up.parent;
    return up;
  };
  function namedSymbol(fn) {
    if (ts.isFunctionDeclaration(fn)) return fn.name && symbol(fn.name);
    const holder = outer(fn);
    return holder &&
      ts.isVariableDeclaration(holder) &&
      ts.isIdentifier(holder.name) &&
      holder.parent.flags & ts.NodeFlags.Const
      ? symbol(holder.name)
      : undefined;
  }
  function factoryOf(fn) {
    const property = outer(fn);
    if (!property || !ts.isPropertyAssignment(property)) return undefined;
    const object = property.parent;
    const holder = outer(object);
    const factory =
      holder && ts.isReturnStatement(holder)
        ? ts.findAncestor(holder, ts.isFunctionLike)
        : holder && ts.isArrowFunction(holder)
          ? holder
          : undefined;
    const name = factory && namedSymbol(factory);
    return name ? [name, simple(property.name)] : undefined;
  }
  function eachOf(fn) {
    const maker = outer(fn);
    const assignment = maker && ts.isArrowFunction(maker) ? outer(maker) : undefined;
    return assignment &&
      ts.isBinaryExpression(assignment) &&
      assignment.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
      ts.isPropertyAccessExpression(assignment.left) &&
      assignment.left.name.text === "each" &&
      ts.isIdentifier(assignment.left.expression)
      ? symbol(assignment.left.expression)
      : undefined;
  }
  function runInspect() {
    calls.length = 0;
    problems.length = 0;
    mocks.length = 0;
    virtualModules.length = 0;
    sites.length = 0;
    transformsModules = false;
    occurrence.clear();
    computedNames = false;
    const unread = bindAliases();
    if (unread.size) {
      computedNames = true;
      mocks.push(null);
      for (const [node, problem] of unread) problems.push(`${file}:${lineOf(node)}: ${problem}`);
    }
    inspect(source);
  }
  runInspect();
  function wrapperAliases() {
    const owners = new Map();
    for (const site of sites) {
      if (!site.inner) continue;
      const entry = owners.get(site.inner) ?? { roots: new Set(), clean: true };
      owners.set(site.inner, entry);
      if (site.through === site.inner) entry.roots.add(site.root);
      else if (
        site.record.raw !== null &&
        site.record.resolved === null &&
        site.record.map === null
      )
        entry.clean = false;
    }
    const passing = (fn) => {
      const entry = owners.get(fn);
      return entry?.clean && entry.roots.size === 1 ? [...entry.roots][0] : undefined;
    };
    const named = new Map();
    const factories = new Map();
    const eaches = [];
    for (const fn of owners.keys()) {
      const root = passing(fn);
      const name = namedSymbol(fn);
      const factory = factoryOf(fn);
      const each = eachOf(fn);
      if (name && root) named.set(name, [root, fn]);
      else if (factory) {
        const [maker, property] = factory;
        const valid = (factories.get(maker) ?? true) && roots.has(property) && root === property;
        factories.set(maker, valid && Boolean(root));
      } else if (each && root) eaches.push([each, root, fn]);
    }
    const result = new Map();
    for (const [name, [root]] of named) result.set(name, root);
    for (const [maker, valid] of factories) if (valid && !result.has(maker)) result.set(maker, "*");
    const exempt = new Map();
    for (const [name, [, fn]] of named) exempt.set(fn, name);
    for (const fn of owners.keys()) {
      const factory = factoryOf(fn);
      if (factory && result.get(factory[0]) === "*") exempt.set(fn, factory[0]);
    }
    for (const [name, root, fn] of eaches) if (result.get(name) === root) exempt.set(fn, name);
    return { result, exempt };
  }
  let { result: localWrappers, exempt } = wrapperAliases();
  if ([...localWrappers].some(([name, alias]) => aliases.get(name) !== alias)) {
    for (const [name, alias] of localWrappers) aliases.set(name, alias);
    runInspect();
    ({ result: localWrappers, exempt } = wrapperAliases());
  }
  function safeBunReceiver(use, receiver) {
    if (!ts.isCallExpression(use)) return false;
    if (callee(use.expression) === "spyOn" && use.arguments[0] === receiver) {
      const member = literalText(use.arguments[1]);
      return member !== null && member !== "plugin" && member !== "jest";
    }
    const target = use.expression;
    if (
      !propertyAccess(target) ||
      memberName(target) !== "apply" ||
      use.arguments[1] !== receiver ||
      !ts.isIdentifier(target.expression) ||
      target.expression.text !== "Reflect" ||
      symbol(target.expression)
    )
      return false;
    const fn = use.arguments[0];
    return (
      !(ts.isIdentifier(fn) && written.has(symbol(fn))) &&
      ["bun.spawn", "bun.spawnSync"].includes(callee(fn))
    );
  }

  const valueOrdinals = new Map();
  function valueUses(node) {
    if (
      propertyAccess(node) &&
      (memberName(node) === null || ["module", "mock", "plugin"].includes(memberName(node)))
    ) {
      const api = callee(node);
      const outer = outerUse(node);
      const called = ts.isCallExpression(outer.parent) && outer.parent.expression === outer;
      if (loaderApi(api) && !called) transformsModules = true;
      if ((mockApis.has(api) || unknownMock(api)) && !called) mocks.push(null);
    }
    const reference =
      ts.isIdentifier(node) &&
      !ts.findAncestor(node, ts.isTypeNode) &&
      (ts.isShorthandPropertyAssignment(node.parent) ||
        (ts.isExpressionNode(node) &&
          !(ts.isPropertyAccessExpression(node.parent) && node.parent.name === node)));
    const binding = reference
      ? callee(node)
      : propertyAccess(node) && memberName(node) === "Bun" && callee(node) === "bun"
        ? "bun"
        : undefined;
    if (
      mockApis.has(binding) ||
      mockRoots.has(binding) ||
      loaderApi(binding) ||
      binding === "bun"
    ) {
      const outer = outerUse(node);
      const use = outer.parent;
      const called = ts.isCallExpression(use) && use.expression === outer;
      const readMember = propertyAccess(use) && use.expression === outer;
      const aliased = ts.isVariableDeclaration(use) && use.initializer === outer;
      if (
        (loaderApi(binding) && !called) ||
        (binding === "bun" &&
          !readMember &&
          !aliased &&
          !ts.isTypeOfExpression(use) &&
          !safeBunReceiver(use, outer))
      )
        transformsModules = true;
      if (
        (mockApis.has(binding) || mockRoots.has(binding)) &&
        !called &&
        !(mockRoots.has(binding) && (readMember || aliased || ts.isTypeOfExpression(use)))
      )
        mocks.push(null);
    }
    if (binding) {
      let chain = node;
      const members = [];
      while (
        (ts.isPropertyAccessExpression(chain.parent) ||
          ts.isElementAccessExpression(chain.parent)) &&
        chain.parent.expression === chain
      ) {
        members.push(memberName(chain.parent));
        chain = chain.parent;
      }
      const api = callee(chain);
      const root = api?.split(".")[0];
      const registration =
        api === "*" ||
        (binding === "*" && members[0] === null) ||
        (roots.has(root) &&
          (root !== "jest" || api === "jest" || api.startsWith("jest.setTimeout")));
      const parent = chain.parent;
      const called = ts.isCallExpression(parent) && parent.expression === chain;
      const allowed =
        (called &&
          !members.some(
            (part) => part === null || part === "apply" || part === "call" || part === "bind"
          )) ||
        (ts.isVariableDeclaration(parent) && parent.initializer === chain) ||
        ts.isTypeOfExpression(parent) ||
        (chain !== node && ts.isAssignmentTarget(chain));
      if (registration && !allowed) {
        const ordinal = (valueOrdinals.get(node.text) ?? 0) + 1;
        valueOrdinals.set(node.text, ordinal);
        problems.push(
          `${file}: ${node.text} (use ${ordinal}): a Bun registration is used as a value, so its timeout is UNKNOWN`
        );
      }
    }
    ts.forEachChild(node, valueUses);
  }
  valueUses(source);
  const exportNames = (name) => [
    ...(exported(name) ? [name.name] : []),
    ...(references.get(name) ?? [])
      .filter((ref) => ts.isExportSpecifier(ref.parent))
      .map((ref) => ref.parent.name.text),
  ];
  for (const site of sites) {
    const name = exempt.get(site.through);
    if (name) {
      site.record.passthrough = true;
      site.record.wrapperExports = exportNames(name);
    }
  }
  const primitiveType = (type) =>
    !!type &&
    ((ts.isUnionTypeNode(type) && type.types.every(primitiveType)) ||
      (ts.isLiteralTypeNode(type) && type.literal.kind === ts.SyntaxKind.NullKeyword) ||
      [
        ts.SyntaxKind.BooleanKeyword,
        ts.SyntaxKind.NumberKeyword,
        ts.SyntaxKind.StringKeyword,
        ts.SyntaxKind.UndefinedKeyword,
        ts.SyntaxKind.VoidKeyword,
      ].includes(type.kind));
  const primitiveParameter = ({ type }) =>
    primitiveType(type) || (type && ts.isArrayTypeNode(type) && primitiveType(type.elementType));
  const literalConstant = (node) =>
    !!node &&
    (literalText(node) !== null ||
      ts.isNumericLiteral(node) ||
      [ts.SyntaxKind.TrueKeyword, ts.SyntaxKind.FalseKeyword, ts.SyntaxKind.NullKeyword].includes(
        node.kind
      ));
  const trustedImport = (name) => ["node:fs", "node:path"].includes(importOf(name)?.[0]);
  const independent = new Map();
  function independentFunction(fn) {
    if (independent.has(fn)) return independent.get(fn);
    independent.set(fn, false);
    if (
      !fn.body ||
      !primitiveType(fn.type) ||
      !fn.parameters.every(primitiveParameter) ||
      (fn.name && written.has(symbol(fn.name)))
    )
      return false;
    function safe(node) {
      if (loadNodes.has(node)) return false;
      if (ts.isTypeNode(node)) return true;
      if (ts.isCallExpression(node) || ts.isNewExpression(node)) {
        const target = ts.skipOuterExpressions(node.expression);
        if (ts.isIdentifier(target)) {
          const name = symbol(target);
          const decl = name?.valueDeclaration;
          if (
            !(target.text === "Error" && !name?.declarations?.length && ts.isNewExpression(node)) &&
            !(
              trustedImport(name) ||
              (decl && ts.isFunctionDeclaration(decl) && independentFunction(decl))
            )
          )
            return false;
        } else if (
          !propertyAccess(target) ||
          !memberName(target) ||
          ["constructor", "prototype", "call", "apply", "bind"].includes(memberName(target))
        ) {
          return false;
        }
      }
      if (
        ts.isIdentifier(node) &&
        ts.isExpressionNode(node) &&
        !ts.isDeclarationName(node) &&
        !(ts.isPropertyAccessExpression(node.parent) && node.parent.name === node) &&
        !ts.isMetaProperty(node.parent)
      ) {
        const name = symbol(node);
        const decl = name?.valueDeclaration;
        const api = aliases.get(name);
        if (localWrappers.has(name) || (api && !/^bun\.spawnSync(?:\.|$)/.test(api))) return false;
        if (!name?.declarations?.length) {
          const use = node.parent;
          const member = propertyAccess(use) && use.expression === node && memberName(use);
          if (
            !(
              node.text === "undefined" ||
              (node.text === "Bun" && member === "spawnSync") ||
              (node.text === "process" && member === "env") ||
              (node.text === "console" && member === "warn") ||
              (node.text === "Error" && ts.isNewExpression(use) && use.expression === node)
            )
          )
            return false;
        } else if (
          !trustedImport(name) &&
          !(
            decl &&
            (ts.isParameter(decl) ||
              (ts.isFunctionDeclaration(decl) && independentFunction(decl)) ||
              (ts.isVariableDeclaration(decl) &&
                (ts.findAncestor(decl, ts.isFunctionLike) ||
                  (decl.parent.flags & ts.NodeFlags.Const &&
                    !written.has(name) &&
                    literalConstant(decl.initializer)))))
          )
        ) {
          return false;
        }
      }
      return !ts.forEachChild(node, (child) => !safe(child));
    }
    const proven =
      fn.parameters.every((param) => !param.initializer || safe(param.initializer)) &&
      safe(fn.body);
    independent.set(fn, proven);
    return proven;
  }
  const independentExports = [];
  if (localWrappers.size) {
    for (const statement of source.statements) {
      if (ts.isFunctionDeclaration(statement) && statement.name) {
        const name = symbol(statement.name);
        const names = name ? exportNames(name) : [];
        if (
          names.length &&
          name.declarations?.length === 1 &&
          !written.has(name) &&
          (references.get(name) ?? []).every((use) => {
            if (use === statement.name || ts.isExportSpecifier(use.parent)) return true;
            const outer = outerUse(use);
            return ts.isCallExpression(outer.parent) && outer.parent.expression === outer;
          }) &&
          independentFunction(statement)
        )
          independentExports.push(...names);
      }
    }
  }

  const wrappersOut = {};
  for (const [name, alias] of localWrappers)
    for (const exportName of exportNames(name))
      if (wantedWrappers.includes(exportName)) wrappersOut[exportName] = alias;
  const importedCallees = [];
  for (const name of invoked.keys()) {
    const imported = importOf(name);
    if (imported && imported[1] !== null && imported[0] !== "bun:test")
      importedCallees.push(imported);
  }
  const exports = {};
  const reexport = (specifier, name) => {
    const value = externalValue(specifier, name);
    return {
      value: value ?? null,
      needs: value === undefined ? [[specifier, name]] : [],
      reads: [[specifier, name]],
    };
  };
  for (const statement of source.statements) {
    if (
      ts.isVariableStatement(statement) &&
      statement.declarationList.flags & ts.NodeFlags.Const &&
      statement.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.ExportKeyword)
    ) {
      for (const declaration of statement.declarationList.declarations) {
        if (ts.isIdentifier(declaration.name) && wanted.includes(declaration.name.text))
          exports[declaration.name.text] = resolvedOf(declaration.initializer);
      }
    }
    if (
      !ts.isExportDeclaration(statement) ||
      statement.isTypeOnly ||
      !statement.exportClause ||
      !ts.isNamedExports(statement.exportClause)
    )
      continue;
    for (const item of statement.exportClause.elements) {
      if (item.isTypeOnly || !wanted.includes(item.name.text)) continue;
      const local = (item.propertyName ?? item.name).text;
      if (statement.moduleSpecifier) {
        exports[item.name.text] = reexport(statement.moduleSpecifier.text, local);
        continue;
      }
      const target = types.getExportSpecifierLocalTargetSymbol(item);
      const from = importOf(target);
      const declaration = target?.valueDeclaration;
      exports[item.name.text] =
        from && from[1] !== null
          ? reexport(...from)
          : !from &&
              declaration &&
              ts.isVariableDeclaration(declaration) &&
              declaration.parent.flags & ts.NodeFlags.Const
            ? resolvedOf(declaration.initializer)
            : { value: null, needs: [], reads: [] };
    }
  }
  return {
    calls,
    problems,
    exports,
    mocks,
    virtualModules,
    transformsModules,
    wrappers: wrappersOut,
    independentExports,
    importedCallees,
    namedImports,
    unmodeledImports: [...unmodeledImports],
    dynamicLoads,
    staticRows: computedNames
      ? null
      : calls.filter((call) => call.kind === "row").map((call) => call.id),
  };
}

process.stdout.write(
  JSON.stringify(
    Object.fromEntries(
      Object.entries(input).map(
        ([key, [file, text, external, wanted, wrappers, wantedWrappers]]) => [
          key,
          scan(file, text, external, wanted, wrappers, wantedWrappers),
        ]
      )
    )
  )
);
