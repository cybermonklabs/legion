import ts from "typescript";
import { type FunctionBody, hasBody } from "./values";

type Call = ts.CallExpression | ts.NewExpression;
export interface CallSite {
  call: Call;
  from: ts.Node;
}
export interface Calls {
  sites: readonly CallSite[];
  otherwise: boolean;
}
export interface Cut {
  nodes: readonly ts.Node[];
  branch: ts.Node;
  test: ts.Expression;
  setAt?: Call;
}

interface Arm {
  nodes: ts.Node[];
  select: (value: unknown) => boolean | undefined;
}
interface Branch {
  site: ts.Node;
  test: ts.Expression;
  arms: Arm[];
}
interface Scope {
  bind: Map<
    ts.Symbol,
    { argument: ts.Expression | undefined; scope: Scope | undefined; element?: ts.BindingElement }
  >;
}
interface Known {
  value: unknown;
}
class Shaped {
  constructor(
    readonly object?: { literal: ts.ObjectLiteralExpression; scope: Scope | undefined },
    readonly instance?: ts.ClassLikeDeclaration,
    readonly type?: ts.Type
  ) {}
}

function strip(node: ts.Expression): ts.Expression {
  while (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isNonNullExpression(node)
  ) {
    node = node.expression;
  }
  return node;
}
const truthy = (value: unknown) => value instanceof Shaped || Boolean(value);
const sure = (known: Known | undefined) =>
  known && !(known.value instanceof Shaped && known.value.type) ? known : undefined;
function exits(statement: ts.Statement | undefined): boolean {
  if (!statement) return false;
  if (ts.isReturnStatement(statement) || ts.isThrowStatement(statement)) return true;
  return (
    ts.isBlock(statement) &&
    statement.statements.length > 0 &&
    exits(statement.statements[statement.statements.length - 1])
  );
}
function following(statement: ts.Statement): ts.Statement[] {
  const parent = statement.parent;
  return ts.isBlock(parent)
    ? parent.statements.slice(parent.statements.indexOf(statement) + 1)
    : [];
}
function memberName(name: ts.PropertyName): string | undefined {
  return ts.isIdentifier(name) || ts.isStringLiteralLike(name) ? name.text : undefined;
}

export function settler(checker: ts.TypeChecker) {
  const ownParameters = (fn: FunctionBody) =>
    new Set(
      fn.parameters
        .map((parameter) => checker.getSymbolAtLocation(parameter.name))
        .filter((symbol) => symbol !== undefined)
    );
  const reads = (expression: ts.Node, test: (symbol: ts.Symbol) => boolean): boolean => {
    let found = false;
    const look = (node: ts.Node) => {
      if (found || hasBody(node)) return;
      if (ts.isIdentifier(node)) {
        const symbol = checker.getSymbolAtLocation(node);
        found = symbol !== undefined && test(symbol);
      }
      ts.forEachChild(node, look);
    };
    look(expression);
    return found;
  };
  const isParameter = (symbol: ts.Symbol) => {
    const declaration = symbol.valueDeclaration;
    return (
      declaration !== undefined &&
      (ts.isParameter(declaration) ||
        (ts.isBindingElement(declaration) && ts.isParameter(declaration.parent.parent)))
    );
  };
  const assigned = new Map<ts.Symbol, boolean>();
  const constant = (symbol: ts.Symbol): ts.Expression | undefined => {
    const declaration = symbol.valueDeclaration;
    if (
      !declaration ||
      !ts.isVariableDeclaration(declaration) ||
      !(ts.getCombinedNodeFlags(declaration) & ts.NodeFlags.Const)
    )
      return undefined;
    if (!assigned.has(symbol)) {
      let found = false;
      const look = (node: ts.Node) => {
        if (found) return;
        if (ts.isIdentifier(node) && checker.getSymbolAtLocation(node) === symbol) {
          let at: ts.Node = node;
          while (
            ts.isPropertyAccessExpression(at.parent) ||
            ts.isElementAccessExpression(at.parent)
          )
            at = at.parent;
          const op =
            ts.isBinaryExpression(at.parent) && at.parent.left === at
              ? at.parent.operatorToken.kind
              : undefined;
          found =
            op !== undefined &&
            op >= ts.SyntaxKind.FirstAssignment &&
            op <= ts.SyntaxKind.LastAssignment;
        }
        ts.forEachChild(node, look);
      };
      look(declaration.getSourceFile());
      assigned.set(symbol, found);
    }
    return assigned.get(symbol) ? undefined : declaration.initializer;
  };
  const literal = (node: ts.Expression): Known | undefined => {
    if (ts.isStringLiteralLike(node)) return { value: node.text };
    if (ts.isNumericLiteral(node)) return { value: Number(node.text) };
    if (node.kind === ts.SyntaxKind.TrueKeyword) return { value: true };
    if (node.kind === ts.SyntaxKind.FalseKeyword) return { value: false };
    if (node.kind === ts.SyntaxKind.NullKeyword) return { value: null };
    if (ts.isIdentifier(node) && node.text === "undefined") return { value: undefined };
    return undefined;
  };
  const ofType = (type: ts.Type): Known | undefined => {
    if (type.isStringLiteral() || type.isNumberLiteral()) return { value: type.value };
    if (type.flags & ts.TypeFlags.Object && !type.getCallSignatures().length)
      return { value: new Shaped(undefined, undefined, type) };
    return undefined;
  };
  const classesOf = (node: ts.Expression) => {
    let symbol = checker.getSymbolAtLocation(node);
    if (symbol && symbol.flags & ts.SymbolFlags.Alias) symbol = checker.getAliasedSymbol(symbol);
    return (symbol?.declarations ?? []).filter(ts.isClassLike);
  };
  const member = (value: unknown, name: string, depth: number): Known | undefined => {
    if (!(value instanceof Shaped)) return undefined;
    if (value.object) {
      let result: Known | undefined = { value: undefined };
      for (const property of value.object.literal.properties) {
        if (ts.isSpreadAssignment(property)) result = undefined;
        else if (property.name && memberName(property.name) === name) {
          result = ts.isPropertyAssignment(property)
            ? evaluate(property.initializer, value.object.scope, depth + 1)
            : ts.isShorthandPropertyAssignment(property)
              ? evaluate(property.name, value.object.scope, depth + 1)
              : undefined;
        }
      }
      return result;
    }
    const property = value.type?.getProperty(name);
    return property && ofType(checker.getTypeOfSymbol(property));
  };
  const has = (value: unknown, name: string): boolean | undefined => {
    if (!(value instanceof Shaped) || !value.object) return undefined;
    let result: boolean | undefined = false;
    for (const property of value.object.literal.properties) {
      if (ts.isSpreadAssignment(property)) result = result || undefined;
      else if (property.name && memberName(property.name) === name) result = true;
    }
    return result;
  };
  const evaluate = (
    expression: ts.Expression,
    scope: Scope | undefined,
    depth = 0
  ): Known | undefined => {
    const node = strip(expression);
    const fixed = literal(node);
    if (fixed) return fixed;
    if (ts.isIdentifier(node)) {
      const symbol = checker.getSymbolAtLocation(node);
      const bound = symbol && scope?.bind.get(symbol);
      if (bound) {
        const whole = bound.argument
          ? evaluate(bound.argument, bound.scope, depth + 1)
          : { value: undefined };
        if (!bound.element) return whole;
        const got =
          whole &&
          member(
            whole.value,
            memberName(bound.element.propertyName ?? (bound.element.name as ts.Identifier))!,
            depth
          );
        return got && got.value === undefined && bound.element.initializer
          ? evaluate(bound.element.initializer, undefined, depth + 1)
          : got;
      }
      const initializer = symbol && constant(symbol);
      return (
        (initializer && evaluate(initializer, undefined, depth + 1)) ??
        ofType(checker.getTypeAtLocation(node))
      );
    }
    if (ts.isObjectLiteralExpression(node)) return { value: new Shaped({ literal: node, scope }) };
    if (ts.isNewExpression(node)) {
      const classes = classesOf(node.expression);
      return classes.length === 1 ? { value: new Shaped(undefined, classes[0]) } : undefined;
    }
    if (ts.isPrefixUnaryExpression(node) && node.operator === ts.SyntaxKind.ExclamationToken) {
      const known = sure(evaluate(node.operand, scope, depth + 1));
      return known && { value: !truthy(known.value) };
    }
    if (ts.isTypeOfExpression(node)) {
      const known = evaluate(node.expression, scope, depth + 1);
      return known && !(known.value instanceof Shaped) ? { value: typeof known.value } : undefined;
    }
    if (ts.isPropertyAccessExpression(node)) {
      const base = evaluate(node.expression, scope, depth + 1);
      return base && member(base.value, node.name.text, depth);
    }
    if (!ts.isBinaryExpression(node)) return undefined;
    const op = node.operatorToken.kind;
    if (op === ts.SyntaxKind.InKeyword) {
      const key = literal(strip(node.left));
      const target = evaluate(node.right, scope, depth + 1);
      const found = key && target ? has(target.value, String(key.value)) : undefined;
      return found === undefined ? undefined : { value: found };
    }
    if (op === ts.SyntaxKind.InstanceOfKeyword) {
      const target = evaluate(node.left, scope, depth + 1);
      if (!target) return undefined;
      if (!(target.value instanceof Shaped)) return { value: false };
      const cls = target.value.instance;
      if (!cls) return undefined;
      return classesOf(node.right).includes(cls)
        ? { value: true }
        : cls.heritageClauses?.length
          ? undefined
          : { value: false };
    }
    const equality = [
      ts.SyntaxKind.EqualsEqualsEqualsToken,
      ts.SyntaxKind.ExclamationEqualsEqualsToken,
      ts.SyntaxKind.EqualsEqualsToken,
      ts.SyntaxKind.ExclamationEqualsToken,
    ];
    if (equality.includes(op)) {
      const left = sure(evaluate(node.left, scope, depth + 1));
      const right = sure(evaluate(node.right, scope, depth + 1));
      if (!left || !right) return undefined;
      const objects = [left.value, right.value].filter((value) => value instanceof Shaped).length;
      if (objects === 2) return undefined;
      const strict =
        op === ts.SyntaxKind.EqualsEqualsEqualsToken ||
        op === ts.SyntaxKind.ExclamationEqualsEqualsToken;
      // biome-ignore lint/suspicious/noDoubleEquals: the test's own loose equality
      const equal = strict ? left.value === right.value : left.value == right.value;
      return {
        value:
          op === ts.SyntaxKind.EqualsEqualsEqualsToken || op === ts.SyntaxKind.EqualsEqualsToken
            ? equal
            : !equal,
      };
    }
    if (
      op === ts.SyntaxKind.AmpersandAmpersandToken ||
      op === ts.SyntaxKind.BarBarToken ||
      op === ts.SyntaxKind.QuestionQuestionToken
    ) {
      const left = sure(evaluate(node.left, scope, depth + 1));
      if (!left) return undefined;
      const stop =
        op === ts.SyntaxKind.AmpersandAmpersandToken
          ? !truthy(left.value)
          : op === ts.SyntaxKind.BarBarToken
            ? truthy(left.value)
            : left.value !== undefined && left.value !== null;
      return stop ? left : evaluate(node.right, scope, depth + 1);
    }
    return undefined;
  };

  const branchMemo = new Map<FunctionBody, Branch[]>();
  const branchesOf = (fn: FunctionBody): Branch[] => {
    const known = branchMemo.get(fn);
    if (known) return known;
    const found: Branch[] = [];
    branchMemo.set(fn, found);
    const add = (site: ts.Node, test: ts.Expression, arms: Arm[]) => {
      if (reads(test, isParameter)) found.push({ site, test, arms });
    };
    const walk = (node: ts.Node): void => {
      if (node !== fn && (hasBody(node) || ts.isClassLike(node))) return;
      if (ts.isIfStatement(node)) {
        const after = following(node);
        add(node, node.expression, [
          {
            nodes: [node.thenStatement, ...(exits(node.elseStatement) ? after : [])],
            select: truthy,
          },
          {
            nodes: [
              ...(node.elseStatement ? [node.elseStatement] : []),
              ...(exits(node.thenStatement) ? after : []),
            ],
            select: (value) => !truthy(value),
          },
        ]);
      } else if (ts.isConditionalExpression(node)) {
        add(node, node.condition, [
          { nodes: [node.whenTrue], select: truthy },
          { nodes: [node.whenFalse], select: (value) => !truthy(value) },
        ]);
      } else if (ts.isBinaryExpression(node)) {
        const op = node.operatorToken.kind;
        if (op === ts.SyntaxKind.AmpersandAmpersandToken)
          add(node, node.left, [{ nodes: [node.right], select: truthy }]);
        else if (op === ts.SyntaxKind.BarBarToken)
          add(node, node.left, [{ nodes: [node.right], select: (value) => !truthy(value) }]);
        else if (op === ts.SyntaxKind.QuestionQuestionToken) {
          add(node, node.left, [
            { nodes: [node.right], select: (value) => value === undefined || value === null },
          ]);
        }
      } else if (ts.isSwitchStatement(node)) {
        const clauses = node.caseBlock.clauses;
        const cases = clauses.map((clause) =>
          ts.isCaseClause(clause) ? literal(strip(clause.expression)) : undefined
        );
        const matches = (index: number, value: unknown) =>
          cases[index] ? cases[index].value === value : undefined;
        add(
          node,
          node.expression,
          clauses.map(
            (clause, index): Arm => ({
              nodes: [...clause.statements],
              select: (value) => {
                if (ts.isDefaultClause(clause)) {
                  const each = cases.map((_, at) =>
                    ts.isDefaultClause(clauses[at]) ? false : matches(at, value)
                  );
                  return !each.includes(true);
                }
                for (
                  let at = index;
                  at === index || (at >= 0 && !clauses[at].statements.length);
                  at--
                ) {
                  const match = matches(at, value);
                  if (match !== false) return match;
                }
                return false;
              },
            })
          )
        );
      }
      ts.forEachChild(node, walk);
    };
    walk(fn.body);
    return found;
  };

  const callScopes = new WeakMap<Scope, Call>();
  const bindCall = (fn: FunctionBody, call: Call, scope: Scope | undefined): Scope => {
    const bind: Scope["bind"] = new Map();
    const args = call.arguments ?? [];
    const spread = args.findIndex(ts.isSpreadElement);
    fn.parameters.forEach((parameter, index) => {
      if (parameter.dotDotDotToken || (spread >= 0 && index >= spread)) return;
      const argument = args[index];
      const value = argument
        ? { argument, scope }
        : { argument: parameter.initializer, scope: undefined };
      if (ts.isObjectBindingPattern(parameter.name)) {
        for (const element of parameter.name.elements) {
          const symbol = checker.getSymbolAtLocation(element.name);
          if (symbol && !element.dotDotDotToken) bind.set(symbol, { ...value, element });
        }
        return;
      }
      const symbol = checker.getSymbolAtLocation(parameter.name);
      if (symbol) bind.set(symbol, value);
    });
    const made = { bind };
    callScopes.set(made, call);
    return made;
  };
  const contexts = (
    fn: FunctionBody,
    calls: (fn: FunctionBody) => Calls,
    depth: number,
    budget: { left: number }
  ): (Scope | undefined)[] => {
    const { sites, otherwise } = calls(fn);
    const out: (Scope | undefined)[] = otherwise || !sites.length ? [undefined] : [];
    for (const { call, from } of sites) {
      if (budget.left-- <= 0) return [...out, undefined];
      const own = hasBody(from) && depth < 3 ? ownParameters(from) : new Set<ts.Symbol>();
      const passes = (call.arguments ?? []).some((argument) =>
        own.has(checker.getSymbolAtLocation(strip(argument))!)
      );
      for (const scope of passes
        ? contexts(from as FunctionBody, calls, depth + 1, budget)
        : [undefined])
        out.push(bindCall(fn, call, scope));
    }
    return out;
  };

  const cuts = (fn: FunctionBody, calls: (fn: FunctionBody) => Calls): Cut[] => {
    const branches = branchesOf(fn);
    if (!branches.length) return [];
    const scopes = contexts(fn, calls, 0, { left: 32 });
    const result: Cut[] = [];
    for (const branch of branches) {
      const values = scopes.map((scope) => sure(evaluate(branch.test, scope)));
      for (const arm of branch.arms) {
        if (!arm.nodes.length) continue;
        const chosen = values.map((known) => (known ? arm.select(known.value) : undefined));
        if (chosen.includes(true) || chosen.includes(undefined)) continue;
        const bound = scopes.find((scope) => scope !== undefined);
        const setAt = bound ? callScopes.get(bound) : undefined;
        result.push({
          nodes: arm.nodes,
          branch: branch.site,
          test: branch.test,
          ...(setAt ? { setAt } : {}),
        });
      }
    }
    return result;
  };
  return { cuts };
}
