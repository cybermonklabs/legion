// One syntax-tree pass for every source read by bun_timeouts.py. The compiler comes
// from the repository's pinned Bazel target, not a globally installed parser.
const fs = require("node:fs");
const ts = require(process.argv[2]);
const input = JSON.parse(fs.readFileSync(0, "utf8"));
const hooks = new Set(["beforeAll", "beforeEach", "afterEach", "afterAll"]);
const roots = new Set([...hooks, "test", "it", "describe", "setDefaultTimeout", "jest"]);
const retry = new Set(["retry", "repeat", "repeats"]);

function moduleFacts(file, text) {
  const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
  const edges = new Set();
  const dynamic = [];
  const exported = [];
  const imported = Object.create(null);
  const localAliases = Object.create(null);
  const opaque = new Set();
  const moduleName = (node) => node && ts.isStringLiteralLike(node) ? node.text : null;
  function visit(node) {
    if (ts.isImportDeclaration(node) && !node.importClause?.isTypeOnly) {
      const clause = node.importClause;
      const from = moduleName(node.moduleSpecifier);
      if (clause?.name) imported[clause.name.text] = [from, "default"];
      const binding = clause?.namedBindings;
      if (binding && ts.isNamespaceImport(binding)) imported[binding.name.text] = [from, "*"];
      let runtime = !clause || Boolean(clause.name);
      if (binding && ts.isNamespaceImport(binding)) runtime = true;
      if (binding && ts.isNamedImports(binding)) {
        runtime ||= !binding.elements.length;
        for (const item of binding.elements) {
          if (item.isTypeOnly) continue;
          imported[item.name.text] = [from, (item.propertyName ?? item.name).text];
          runtime = true;
        }
      }
      if (runtime && from !== null) edges.add(from);
    } else if (ts.isExportDeclaration(node) && !node.isTypeOnly) {
      const from = moduleName(node.moduleSpecifier);
      const clause = node.exportClause;
      let runtime = !clause || ts.isNamespaceExport(clause);
      if (!clause) exported.push(["*", "*", from]);
      else if (ts.isNamespaceExport(clause)) exported.push([clause.name.text, "*", from]);
      else {
        runtime = !clause.elements.length;
        for (const item of clause.elements) {
          if (item.isTypeOnly) continue;
          exported.push([item.name.text, (item.propertyName ?? item.name).text, from]);
          runtime = true;
        }
      }
      if (runtime && from !== null) edges.add(from);
    } else if (ts.isExportAssignment(node)) {
      const name = ts.isIdentifier(node.expression) ? node.expression.text : "default";
      exported.push(["default", name, null]);
      if (name === "default" && !ts.isFunctionExpression(node.expression) && !ts.isArrowFunction(node.expression)) {
        opaque.add(name);
      }
    } else if (ts.isCallExpression(node) && (
      node.expression.kind === ts.SyntaxKind.ImportKeyword ||
      (ts.isIdentifier(node.expression) && node.expression.text === "require")
    )) {
      const from = moduleName(node.arguments[0]);
      if (from === null) dynamic.push(node.getText(source));
      else edges.add(from);
    }
    ts.forEachChild(node, visit);
  }
  for (const statement of source.statements) {
    const modifiers = ts.getCombinedModifierFlags(statement);
    const isExported = modifiers & ts.ModifierFlags.Export;
    const isDefault = modifiers & ts.ModifierFlags.Default;
    if (ts.isFunctionDeclaration(statement) || ts.isClassDeclaration(statement)) {
      if (isExported) {
        const name = statement.name?.text ?? "default";
        exported.push([isDefault ? "default" : name, name, null]);
      }
    } else if (ts.isVariableStatement(statement)) {
      for (const declaration of statement.declarationList.declarations) {
        if (!ts.isIdentifier(declaration.name)) continue;
        const name = declaration.name.text;
        if (isExported) exported.push([name, name, null]);
        const value = declaration.initializer;
        const constant = statement.declarationList.flags & ts.NodeFlags.Const;
        if (constant && value && ts.isIdentifier(value)) {
          localAliases[name] = value.text;
        } else if (!constant || !value || (!ts.isFunctionExpression(value) && !ts.isArrowFunction(value))) {
          opaque.add(name);
        }
      }
    }
  }
  visit(source);
  return { edges: [...edges], dynamic, exported, imported, localAliases, opaque: [...opaque] };
}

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
    if (ts.isVariableDeclaration(node) && node.initializer) binds.push(node);
    if (ts.isCallExpression(node)) callNodes.push(node);
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken)
      writes.push(node);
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
  function runtimeTarget(node) {
    while (node && (ts.isParenthesizedExpression(node) || ts.isNonNullExpression(node))) {
      node = node.expression;
    }
    return node;
  }
  function memberReceiver(node) {
    if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) return node.expression;
    if (!ts.isBindingElement(node) || node.dotDotDotToken || !ts.isObjectBindingPattern(node.parent)) return;
    const owner = node.parent.parent;
    if (ts.isBindingElement(owner)) return owner;
    if (ts.isVariableDeclaration(owner) && owner.parent.flags & ts.NodeFlags.Const) return owner.initializer;
  }
  function memberName(node) {
    if (ts.isPropertyAccessExpression(node)) return node.name.text;
    let key = ts.isBindingElement(node) ? (node.propertyName ?? node.name) : node.argumentExpression;
    if (ts.isBindingElement(node) && ts.isIdentifier(key)) return key.text;
    if (key && ts.isComputedPropertyName(key)) key = key.expression;
    key = runtimeTarget(key);
    const seen = new Set();
    while (key && !seen.has(key)) {
      seen.add(key);
      const name = literalTitle(key);
      if (name !== null) return name;
      if (ts.isNumericLiteral(key)) return String(Number(key.text));
      key = runtimeTarget(initializer(key));
    }
    return null;
  }
  function returnedReceiver(call) {
    const callee = runtimeTarget(call.expression);
    if (!ts.isIdentifier(callee) || call.arguments.length) return;
    const binding = symbol(callee);
    if (!binding || identifierWrites.has(binding)) return;
    const declaration = binding.valueDeclaration;
    const fn = declaration && ts.isFunctionDeclaration(declaration) ? declaration : initializer(callee);
    if (!fn || !ts.isFunctionLike(fn) || !fn.body || fn.parameters.length || fn.asteriskToken ||
        ts.getCombinedModifierFlags(fn) & ts.ModifierFlags.Async) return;
    const body = fn.body;
    const value = ts.isBlock(body)
      ? (body.statements.length === 1 && ts.isReturnStatement(body.statements[0]) ? body.statements[0].expression : undefined)
      : body;
    const target = runtimeTarget(value);
    if (target && ts.isIdentifier(target)) return target;
  }
  function memberPath(node, seen = new Set()) {
    node = runtimeTarget(node);
    if (!node) return;
    if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node) || ts.isBindingElement(node)) {
      const receiver = memberPath(memberReceiver(node), seen);
      if (receiver) return [receiver[0], [...receiver[1], memberName(node)]];
    } else if (ts.isCallExpression(node)) {
      return memberPath(returnedReceiver(node), seen);
    } else if (ts.isIdentifier(node)) {
      const binding = symbol(node);
      if (!binding || seen.has(binding)) return;
      seen.add(binding);
      const declaration = binding.valueDeclaration;
      const value = declaration && ts.isBindingElement(declaration) ? declaration : initializer(node);
      if (value) {
        const receiver = memberPath(value, seen);
        if (receiver) return receiver;
      }
      return [binding, []];
    }
  }
  const memberWrites = new Map();
  const identifierWrites = new Map();
  for (const write of writes) {
    const left = runtimeTarget(write.left);
    if (ts.isIdentifier(left)) {
      const binding = symbol(left);
      if (binding) {
        const values = identifierWrites.get(binding) ?? [];
        values.push(write);
        identifierWrites.set(binding, values);
      }
    }
  }
  for (const write of writes) {
    const left = runtimeTarget(write.left);
    if (ts.isPropertyAccessExpression(left) || ts.isElementAccessExpression(left)) {
      const receiver = memberPath(left);
      if (!receiver) continue;
      const [binding, path] = receiver;
      const properties = memberWrites.get(binding) ?? [];
      properties.push({ path, write });
      memberWrites.set(binding, properties);
    }
  }
  function scopedWrites(node, evidence) {
    const receiver = memberPath(node);
    if (!receiver) return [];
    const [binding, path] = receiver;
    const candidates = [];
    for (const { path: written, write } of memberWrites.get(binding) ?? []) {
      const overlap = path.slice(0, written.length).every(
        (part, index) => part === null || written[index] === null || part === written[index],
      );
      if (!overlap || written.length > path.length) continue;
      evidence.writes.add(write);
      evidence.possible ||= path.includes(null) || written.includes(null) || written.length < path.length;
      if (written.length === path.length) candidates.push(write.right);
      else evidence.unbounded = true;
    }
    evidence.possible ||= candidates.length > 1;
    return candidates;
  }
  function literalMembers(node) {
    const receiver = memberPath(node);
    if (!receiver) return [];
    const [binding, path] = receiver;
    const declaration = binding.valueDeclaration;
    let values = [declaration?.initializer];
    for (let index = 0; index < path.length; index++) {
      const members = [];
      for (const value of values) {
        const object = runtimeTarget(value);
        if (!object || !ts.isObjectLiteralExpression(object)) continue;
        for (const property of object.properties) {
          if (path[index] === null || simple(property.name) === path[index]) members.push(property);
        }
      }
      if (index === path.length - 1) return members;
      values = members.map((member) => member.initializer);
    }
    return [];
  }
  function* resolveCallbacks(node, evidence, references = new Set(), escaped = false) {
    if (evidence.runtime) node = runtimeTarget(node);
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
      if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node) || ts.isBindingElement(node)) {
        const base = memberReceiver(node);
        if (!base) return;
        const name = memberName(node);
        const receiver = types.getTypeAtLocation(base);
        const properties = name === null
          ? types.getPropertiesOfType(receiver)
          : [types.getPropertyOfType(receiver, name)];
        const declarations = new Set([
          ...literalMembers(node),
          ...properties.map((binding) => binding?.valueDeclaration),
        ]);
        evidence.possible ||= name === null;
        for (const declaration of declarations) {
          if (!declaration || !ts.isObjectLiteralExpression(declaration.parent)) continue;
          const memberReferences = new Set(references);
          memberReferences.add(declaration.name);
          if (ts.isMethodDeclaration(declaration) && declaration.body)
            yield { callback: declaration, references: memberReferences, escaped: true };
          else if (ts.isPropertyAssignment(declaration))
            yield* resolveCallbacks(declaration.initializer, evidence, memberReferences, true);
          else if (ts.isShorthandPropertyAssignment(declaration))
            yield* resolveCallbacks(declaration.name, evidence, new Set(references), true);
        }
        if (ts.isBindingElement(node) && node.initializer) {
          evidence.possible = true;
          yield* resolveCallbacks(node.initializer, evidence, new Set(references), true);
        }
        for (const value of scopedWrites(node, evidence)) {
          yield* resolveCallbacks(value, evidence, new Set(references), true);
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
      }
      const assignments = identifierWrites.get(binding);
      if (assignments) {
        evidence.possible = true;
        for (const write of assignments) references.add(write.left);
        for (const write of assignments) {
          evidence.writes.add(write);
          yield* resolveCallbacks(write.right, evidence, new Set(references), true);
        }
        if (ts.isVariableDeclaration(declaration) && declaration.initializer) {
          yield* resolveCallbacks(declaration.initializer, evidence, references, true);
        }
        return;
      }
      node = ts.isBindingElement(declaration) ? declaration : initializer(node);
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
    const evidence = { runtime: !described, writes: new Set(), possible: false, unbounded: false };
    const targets = [...resolveCallbacks(expression, evidence)];
    for (const { callback, references, escaped } of targets) {
      if (described && references.size === 0) inlineSuites.set(callback, api === "describe");
      if (escaped || evidence.possible || (described && suite === null)) escapedCallbacks.add(callback);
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
    if (!targets.length || evidence.possible || evidence.unbounded) {
      unresolvedCalls.push({ node, suite, expression, evidence, unbounded: !targets.length || evidence.unbounded });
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
  const registrationOwners = new Set();
  function selectionEvidence(expression, reachingWrites) {
    const nodes = new Set();
    const branches = new Map();
    function include(node) {
      if (!node || nodes.has(node)) return;
      nodes.add(node);
      visit(node);
    }
    function visit(node) {
      if (ts.isTypeNode(node)) return;
      if (ts.isIdentifier(node)) {
        const binding = symbol(node);
        const declaration = binding?.valueDeclaration;
        if (declaration && ts.isVariableDeclaration(declaration)) include(declaration.initializer);
        if (declaration && ts.isBindingElement(declaration)) include(memberReceiver(declaration));
        if (declaration && ts.isFunctionDeclaration(declaration) && !registrationOwners.has(declaration)) {
          include(declaration);
        }
        for (const write of identifierWrites.get(binding) ?? []) include(write);
      }
      ts.forEachChild(node, visit);
    }
    for (const write of reachingWrites) {
      include(write);
      const arms = [];
      for (let child = write, parent = write.parent; parent; child = parent, parent = parent.parent) {
        if (ts.isIfStatement(parent)) {
          include(parent.expression);
          arms.push(child === parent.elseStatement ? "else" : "then");
        } else if (ts.isConditionalExpression(parent)) {
          include(parent.condition);
          arms.push(child === parent.whenFalse ? "false" : "true");
        } else if (ts.isIterationStatement(parent, false) || ts.isSwitchStatement(parent)) {
          include(parent.condition ?? parent.expression);
        } else if (ts.isCaseClause(parent)) {
          include(parent.expression);
        } else if (ts.isFunctionLike(parent) || parent === source) {
          break;
        } else if (ts.isBinaryExpression(parent) && child === parent.right &&
            [ts.SyntaxKind.AmpersandAmpersandToken, ts.SyntaxKind.BarBarToken, ts.SyntaxKind.QuestionQuestionToken]
              .includes(parent.operatorToken.kind)) {
          include(parent.left);
        }
      }
      if (arms.length) branches.set(write, arms);
    }
    if (expression) visit(expression);
    return JSON.stringify([...nodes].sort((left, right) => left.pos - right.pos)
      .map((node) => branches.has(node) ? [node.getText(source), branches.get(node)] : node.getText(source)));
  }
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
  function routeOwners(node, seen = new Set()) {
    const owner = enclosingFunction(node);
    if (!owner || seen.has(owner)) return [];
    seen.add(owner);
    const names = [];
    if (ts.isFunctionDeclaration(owner) && owner.parent === source) {
      names.push(owner.name?.text ?? "default");
    } else if (ts.isVariableDeclaration(owner.parent) && owner.parent.parent.parent.parent === source) {
      const name = simple(owner.parent.name);
      if (name !== null) names.push(name);
    }
    for (const { node: caller } of callers.get(owner) ?? []) {
      names.push(...routeOwners(caller, seen));
    }
    seen.delete(owner);
    return names;
  }
  function* importedTargets(expression, seen = new Set()) {
    const node = runtimeTarget(expression);
    if (!node || seen.has(node)) return;
    seen.add(node);
    const module = ts.isAwaitExpression(node) ? node.expression : node;
    if (ts.isCallExpression(module) && (
      module.expression.kind === ts.SyntaxKind.ImportKeyword || simple(module.expression) === "require"
    )) {
      yield [literalTitle(module.arguments[0]) ?? "", "*"];
    } else if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node) || ts.isBindingElement(node)) {
      for (const receiver of importedTargets(memberReceiver(node), seen)) {
        if (receiver[1] === "*") yield [receiver[0], memberName(node) ?? "*"];
      }
    } else if (ts.isConditionalExpression(node)) {
      yield* importedTargets(node.whenTrue, seen);
      yield* importedTargets(node.whenFalse, seen);
    } else if (ts.isIdentifier(node)) {
      const binding = symbol(node);
      const declaration = binding?.declarations?.[0];
      if (!declaration) return;
      if (ts.isImportSpecifier(declaration)) {
        const clause = declaration.parent.parent;
        if (!declaration.isTypeOnly && !clause.isTypeOnly) {
          yield [simple(clause.parent.moduleSpecifier), (declaration.propertyName ?? declaration.name).text];
        }
      } else if (ts.isNamespaceImport(declaration)) {
        if (!declaration.parent.isTypeOnly) yield [simple(declaration.parent.parent.moduleSpecifier), "*"];
      } else if (ts.isImportClause(declaration)) {
        if (!declaration.isTypeOnly) yield [simple(declaration.parent.moduleSpecifier), "default"];
      } else if (ts.isVariableDeclaration(declaration)) {
        yield* importedTargets(declaration.initializer, seen);
        for (const write of identifierWrites.get(binding) ?? []) {
          yield* importedTargets(write.right, seen);
        }
      } else if (ts.isBindingElement(declaration)) {
        yield* importedTargets(declaration, seen);
      }
    }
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

  function inspect(node, scopes = [], directScope = source, context = null, placement = [], dirty = false) {
    const inspectWithinScope = (child) => inspect(child, scopes, directScope, context, placement, dirty);
    if (ts.isFunctionLike(node) && node.body) {
      if (inlineSuites.has(node)) {
        const block = inlineSuites.get(node) ? node.body : null;
        return ts.forEachChild(node, (child) => inspect(child, scopes, block, context, placement, dirty));
      }
      const opaque = { node, enclosing: context };
      return ts.forEachChild(node, (child) => inspect(child, scopes, null, opaque, placement, dirty));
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
    const computedName = (kind === "row" || kind === "describe") && (each || titleText === null);
    if (computedName) computedNames = true;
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
          inspect(arg, [...scopes, label], directScope, context, [...placement, suiteSites.get(node)], dirty || computedName);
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
    if (kind === "row" || kind === "hook") registrationOwners.add(enclosingFunction(node));
    calls.push({
      kind,
      table,
      // Whether this call's own name, or an enclosing describe's, is one the code computes: a
      // case the source does not name literally is no literal registration of that case.
      computed: computedName || dirty,
      key: JSON.stringify([...identity, ordinal]),
      id: [file, ...scopes, label],
      registrationName: kind === "hook" ? root : kind === "row" && !table ? titleText : null,
      callerScopes: scope.scopes.map((suite) => suite.map(([title]) => title)),
      callerSites: scope.scopes,
      routeOwners: kind === "row" || kind === "hook" ? routeOwners(node) : [],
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
    for (const { node, suite, expression, evidence, unbounded } of unresolvedCalls) {
      const scopes = scopesAt(node).scopes;
      if (!scopes.length) continue;
      const selection = selectionEvidence(expression, evidence.writes);
      for (const scope of scopes) {
        unresolvedSites.push([
          suite === null ? scope : [...scope, suite], node.getText(source), selection, unbounded,
        ]);
      }
    }
  }
  const importedCalls = [];
  for (const { node, suite, expression, evidence } of unresolvedCalls) {
    const scopes = scopesAt(node).scopes;
    const owners = routeOwners(node);
    if (!scopes.length && !owners.length) continue;
    const targets = [...new Map(
      [...importedTargets(expression)].filter(([from]) => from !== "bun:test")
        .map((target) => [JSON.stringify(target), target]),
    ).values()];
    if (!targets.length) continue;
    importedCalls.push({
      targets,
      owners,
      scopes: scopes.map((scope) => suite === null ? scope : [...scope, suite]),
      expression: expression.getText(source),
      evidence: selectionEvidence(expression, evidence.writes),
      name: literalTitle(node.arguments[0]),
      line: lineOf(node),
    });
  }
  return {
    calls,
    problems,
    unresolvedSites,
    importedCalls,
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
    Object.fromEntries(Object.entries(input).map(([key, [file, text]]) => [
      key, (process.argv[3] === "module-facts" ? moduleFacts : scan)(file, text),
    ]))
  )
);
