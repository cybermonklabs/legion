const [tsPath, fileName] = process.argv.slice(2);
const mod = await import(tsPath);
const ts = mod.default ?? mod;
const text = await Bun.stdin.text();

const options = { target: ts.ScriptTarget.ES2022, noResolve: true, noLib: true };
const host = ts.createCompilerHost(options);
host.getSourceFile = (name, version) =>
  name === fileName ? ts.createSourceFile(name, text, version, true) : undefined;
host.fileExists = (name) => name === fileName;
host.readFile = (name) => (name === fileName ? text : undefined);
const program = ts.createProgram([fileName], options, host);
const checker = program.getTypeChecker();
const sf = program.getSourceFile(fileName);

const Assumed = { adapter: "postgres", options: undefined };

const Unknown = Symbol("unknown");

const calls = new Map();
const assignments = new Map();
function index(node) {
  if (ts.isCallExpression(node)) {
    const sym = symbolOf(node.expression);
    if (sym) calls.set(sym, [...(calls.get(sym) ?? []), node]);
  }
  if (
    ts.isBinaryExpression(node) &&
    node.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
    ts.isPropertyAccessExpression(node.left) &&
    node.left.expression.kind === ts.SyntaxKind.ThisKeyword
  ) {
    const key = node.left.name.getText(sf);
    assignments.set(key, [...(assignments.get(key) ?? []), node.right]);
  }
  ts.forEachChild(node, index);
}

function symbolOf(node) {
  let sym = checker.getSymbolAtLocation(node);
  if (sym && sym.flags & ts.SymbolFlags.Alias) sym = checker.getAliasedSymbol(sym);
  return sym;
}

const known = (...vs) => vs.every((v) => v !== Unknown);

function evaluate(node, env, depth) {
  if (depth > 60) return Unknown;
  const next = (n) => evaluate(n, env, depth + 1);
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) return node.text;
  if (ts.isNumericLiteral(node)) return Number(node.text);
  if (node.kind === ts.SyntaxKind.TrueKeyword) return true;
  if (node.kind === ts.SyntaxKind.FalseKeyword) return false;
  if (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isSatisfiesExpression(node)
  ) {
    return next(node.expression);
  }
  if (ts.isTemplateExpression(node)) {
    let out = node.head.text;
    for (const span of node.templateSpans) {
      const v = next(span.expression);
      if (!known(v) || v === undefined) return Unknown;
      out += String(v) + span.literal.text;
    }
    return out;
  }
  if (ts.isPrefixUnaryExpression(node) && node.operator === ts.SyntaxKind.ExclamationToken) {
    const v = next(node.operand);
    return known(v) ? !v : Unknown;
  }
  if (ts.isConditionalExpression(node)) {
    const c = next(node.condition);
    return known(c) ? next(c ? node.whenTrue : node.whenFalse) : Unknown;
  }
  if (ts.isBinaryExpression(node)) {
    const op = node.operatorToken.kind;
    if (op === ts.SyntaxKind.QuestionQuestionToken) {
      const l = next(node.left);
      return !known(l) ? Unknown : l === undefined || l === null ? next(node.right) : l;
    }
    const l = next(node.left);
    const r = next(node.right);
    if (!known(l, r)) return Unknown;
    switch (op) {
      case ts.SyntaxKind.PlusToken:
        return typeof l === "string" || typeof r === "string"
          ? String(l) + String(r)
          : typeof l === "number" && typeof r === "number"
            ? l + r
            : Unknown;
      case ts.SyntaxKind.EqualsEqualsEqualsToken:
        return l === r;
      case ts.SyntaxKind.ExclamationEqualsEqualsToken:
        return l !== r;
      case ts.SyntaxKind.AmpersandAmpersandToken:
        return l && r;
      case ts.SyntaxKind.BarBarToken:
        return l || r;
    }
    return Unknown;
  }
  if (ts.isIdentifier(node)) {
    if (node.text === "undefined") return undefined;
    const sym = symbolOf(node);
    if (!sym) return Unknown;
    if (env.has(sym)) return env.get(sym);
    const decl = sym.valueDeclaration;
    if (!decl) return Unknown;
    if (
      ts.isVariableDeclaration(decl) &&
      decl.initializer &&
      ts.getCombinedNodeFlags(decl) & ts.NodeFlags.Const
    ) {
      return next(decl.initializer);
    }
    if (ts.isParameter(decl)) return parameter(decl, depth);
    return Unknown;
  }
  if (ts.isPropertyAccessExpression(node)) {
    const name = node.name.getText(sf);
    if (node.expression.kind === ts.SyntaxKind.ThisKeyword) {
      if (name === "#adapter") return Assumed.adapter;
      const set = assignments.get(name) ?? [];
      return set.length === 1 ? next(set[0]) : Unknown;
    }
    const base = symbolOf(node.expression);
    const decl = base?.valueDeclaration;
    if (decl && ts.isParameter(decl) && decl.name.getText(sf) === "options") return Assumed.options;
    return Unknown;
  }
  if (ts.isElementAccessExpression(node) && ts.isObjectLiteralExpression(node.expression)) {
    const key = next(node.argumentExpression);
    if (typeof key !== "string") return Unknown;
    for (const p of node.expression.properties) {
      if (ts.isPropertyAssignment(p) && p.name.getText(sf) === key) return next(p.initializer);
    }
    return Unknown;
  }
  if (ts.isCallExpression(node)) {
    if (
      ts.isPropertyAccessExpression(node.expression) &&
      node.expression.name.text === "replaceAll" &&
      node.arguments.length === 2
    ) {
      const s = next(node.expression.expression);
      const a = next(node.arguments[0]);
      const b = next(node.arguments[1]);
      return typeof s === "string" && typeof a === "string" && typeof b === "string"
        ? s.replaceAll(a, b)
        : Unknown;
    }
    const fn = functionOf(symbolOf(node.expression));
    const body = fn && returned(fn);
    if (!body) return Unknown;
    const bound = new Map(env);
    fn.parameters.forEach((p, i) => {
      const ps = symbolOf(p.name);
      if (ps)
        bound.set(
          ps,
          i < node.arguments.length
            ? next(node.arguments[i])
            : p.initializer
              ? next(p.initializer)
              : undefined
        );
    });
    return evaluate(body, bound, depth + 1);
  }
  return Unknown;
}

function functionOf(sym) {
  const decl = sym?.valueDeclaration;
  if (!decl) return undefined;
  if (ts.isFunctionDeclaration(decl)) return decl;
  if (
    ts.isVariableDeclaration(decl) &&
    decl.initializer &&
    (ts.isArrowFunction(decl.initializer) || ts.isFunctionExpression(decl.initializer))
  ) {
    return decl.initializer;
  }
  return undefined;
}

function returned(fn) {
  const body = fn.body;
  if (!body) return undefined;
  if (!ts.isBlock(body)) return body;
  const stmts = body.statements;
  return stmts.length === 1 && ts.isReturnStatement(stmts[0]) ? stmts[0].expression : undefined;
}

function parameter(decl, depth) {
  if (decl.name.getText(sf) === "adapter") return Assumed.adapter;
  const fn = decl.parent;
  if (!ts.isFunctionDeclaration(fn) || !fn.name) return Unknown;
  const sym = symbolOf(fn.name);
  const sites = (sym && calls.get(sym)) ?? [];
  if (sites.length !== 1) return Unknown;
  const arg = sites[0].arguments[fn.parameters.indexOf(decl)];
  if (!arg) return decl.initializer ? evaluate(decl.initializer, new Map(), depth + 1) : undefined;
  return evaluate(arg, new Map(), depth + 1);
}

function combining(node) {
  return (
    ts.isStringLiteral(node) ||
    ts.isNoSubstitutionTemplateLiteral(node) ||
    ts.isTemplateExpression(node) ||
    ts.isConditionalExpression(node) ||
    ts.isParenthesizedExpression(node) ||
    (ts.isBinaryExpression(node) &&
      [ts.SyntaxKind.PlusToken, ts.SyntaxKind.QuestionQuestionToken].includes(
        node.operatorToken.kind
      ))
  );
}
function partOfLarger(node) {
  const p = node.parent;
  if (!p) return false;
  if (ts.isTemplateSpan(p)) return true;
  if (ts.isConditionalExpression(p)) return node !== p.condition;
  return combining(p);
}

const out = [];
function emit(node) {
  if (ts.isConditionalExpression(node)) {
    const c = evaluate(node.condition, new Map(), 0);
    if (known(c)) emit(c ? node.whenTrue : node.whenFalse);
    return;
  }
  if (ts.isParenthesizedExpression(node)) return emit(node.expression);
  const v = evaluate(node, new Map(), 0);
  if (typeof v === "string")
    out.push({ line: sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1, text: v });
}
function visit(node) {
  if (combining(node) && !partOfLarger(node)) emit(node);
  ts.forEachChild(node, visit);
}
index(sf);
visit(sf);
console.log(JSON.stringify(out));
