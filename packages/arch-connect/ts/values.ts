import ts from "typescript";

export const hole = "\u0000";
const segmentHole = "\u0001";
const maxChoices = 12;
export type Value =
  | string
  | number
  | boolean
  | undefined
  | Value[]
  | ObjectValue
  | Choice
  | Unknown;
interface ObjectValue {
  fields: Map<string, Value>;
  open?: Unknown;
}
interface Choice {
  choices: Value[];
}
interface Unknown {
  reason: string;
  singleSegment?: true;
}

export function hasHole(text: string): boolean {
  return text.includes(hole) || text.includes(segmentHole);
}

export function encodePathSegment(text: string): string {
  return text
    .split(/([\u0000\u0001])/)
    .map((part) => (hasHole(part) ? segmentHole : encodeURIComponent(part)))
    .join("");
}

function scalarType(type: ts.Type): boolean {
  if (type.isUnion()) return type.types.every(scalarType);
  return (
    (type.flags &
      (ts.TypeFlags.NumberLike | ts.TypeFlags.BigIntLike | ts.TypeFlags.BooleanLike)) !==
    0
  );
}

export function options(value: Value): Value[] {
  return typeof value === "object" && "choices" in value ? value.choices : [value];
}

export function alternatives(values: Value[]): Value {
  const distinct = [...new Set(values.flatMap(options))];
  if (distinct.length > maxChoices) return { reason: "too many possible values" };
  return distinct.length === 1 ? distinct[0] : { choices: distinct };
}

export function texts(value: Value): string[] {
  return options(value).map((option) => {
    if (typeof option === "string" || typeof option === "number" || typeof option === "boolean")
      return String(option);
    return typeof option === "object" && "singleSegment" in option ? segmentHole : hole;
  });
}

export function concatenate(left: Value, right: Value): Value {
  return alternatives(texts(left).flatMap((first) => texts(right).map((second) => first + second)));
}

export function member(value: Value, key: string): Value {
  return alternatives(
    options(value).map((option) => {
      if (Array.isArray(option)) return option[Number(key)];
      if (typeof option === "object" && "fields" in option)
        return option.fields.has(key) ? option.fields.get(key) : option.open;
      if (typeof option === "object" && "reason" in option) return option;
      return undefined;
    })
  );
}

export function requestMethod(init: Value, given: boolean): { method: Value; how?: string } {
  if (!given)
    return { method: "GET", how: "no request options are given, so the request is a GET" };
  let defaulted = false;
  const method = alternatives(
    options(init).map((option): Value => {
      if (typeof option === "object" && "fields" in option) {
        if (option.fields.has("method")) {
          return (
            option.fields.get("method") ?? {
              reason:
                "the request options' method key evaluates to undefined, which the generator cannot tell from a value it does not read",
            }
          );
        }
        if (option.open) return option.open;
        defaulted = true;
        return "GET";
      }
      if (typeof option === "object" && "reason" in option) return option;
      return {
        reason: `the request options evaluate to ${JSON.stringify(option) ?? "undefined"}, not to an object this evaluation knows`,
      };
    })
  );
  return defaulted
    ? { method, how: "the request options set no method, so the request is a GET" }
    : { method };
}

export function recordValues(value: Value): Value[] {
  return typeof value === "object" && "fields" in value ? [...value.fields.values()] : [];
}

export function unknownReason(value: Value): string | undefined {
  for (const option of options(value)) {
    if (typeof option === "object" && "reason" in option) return option.reason;
  }
  return undefined;
}

export function unwrap(expression: ts.Expression): ts.Expression {
  while (
    ts.isParenthesizedExpression(expression) ||
    ts.isAsExpression(expression) ||
    ts.isTypeAssertionExpression(expression) ||
    ts.isNonNullExpression(expression) ||
    ts.isSatisfiesExpression(expression) ||
    ts.isAwaitExpression(expression)
  ) {
    expression = expression.expression;
  }
  return expression;
}

export function symbolAt(checker: ts.TypeChecker, node: ts.Node): ts.Symbol | undefined {
  let symbol = checker.getSymbolAtLocation(node);
  if (symbol && (symbol.flags & ts.SymbolFlags.Alias) !== 0)
    symbol = checker.getAliasedSymbol(symbol);
  return symbol;
}

export function propertyName(node: ts.Node): string | undefined {
  if (
    ts.isIdentifier(node) ||
    ts.isPrivateIdentifier(node) ||
    ts.isStringLiteralLike(node) ||
    ts.isNumericLiteral(node)
  )
    return node.text;
  return undefined;
}

export type Invocation = ts.CallExpression | ts.NewExpression;
export function refName(expression: ts.Expression): string | undefined {
  expression = unwrap(expression);
  if (ts.isPropertyAccessExpression(expression)) return expression.name.text;
  if (ts.isElementAccessExpression(expression)) return propertyName(expression.argumentExpression);
  return propertyName(expression);
}

export type FunctionBody = ts.FunctionLikeDeclaration & { body: ts.ConciseBody };
export function hasBody(node: ts.Node | undefined): node is FunctionBody {
  return node !== undefined && ts.isFunctionLike(node) && "body" in node && node.body !== undefined;
}

export function enclosing(node: ts.Node): FunctionBody | undefined {
  for (let parent = node.parent; parent; parent = parent.parent) {
    if (hasBody(parent)) return parent;
  }
  return undefined;
}

export function functionName(fn: FunctionBody | undefined): string {
  if (!fn) return "<module>";
  const name = fn.name ?? (fn.parent as ts.NamedDeclaration).name;
  if (name) {
    const owner = fn.parent;
    if (ts.isClassLike(owner) && owner.name) return `${owner.name.text}.${name.getText()}`;
    return name.getText();
  }
  const line = fn.getSourceFile().getLineAndCharacterOfPosition(fn.getStart()).line + 1;
  return `${functionName(enclosing(fn))} callback at ${line}`;
}

export function returnExpressions(fn: FunctionBody): ts.Expression[] {
  if (!ts.isBlock(fn.body)) return [fn.body];
  const result: ts.Expression[] = [];
  function visit(node: ts.Node) {
    if (ts.isFunctionLike(node)) return;
    if (ts.isReturnStatement(node) && node.expression) result.push(node.expression);
    ts.forEachChild(node, visit);
  }
  visit(fn.body);
  return result;
}

export class Deferred {
  constructor(readonly expression: ts.Expression | undefined) {}
}
export type Environment = ReadonlyMap<ts.Declaration, Value | Deferred>;
export interface Evaluation {
  value: Value;
  facts: string[];
}

export class Resolver {
  constructor(
    readonly checker: ts.TypeChecker,
    private readonly locate: (n: ts.Node) => string,
    readonly implementations: ReadonlyMap<ts.Declaration, readonly FunctionBody[]>,
    readonly assignments: ReadonlyMap<ts.Declaration, readonly ts.Expression[]>
  ) {}

  evaluate(
    expression: ts.Expression | undefined,
    incoming?: (node: ts.Declaration) => readonly ts.Expression[],
    known: Environment = new Map(),
    unresolved?: Set<ts.ParameterDeclaration>
  ): Evaluation {
    const facts = new Set<string>();
    const active = new Set<ts.Node>();
    const following = new Set<ts.Declaration>();
    let remaining = 20_000;
    const checker = this.checker;
    const external = (node: ts.Node) => node.getSourceFile().isDeclarationFile;
    const evidence = (node: ts.Node, label: string) => {
      if (facts.size < 8 && !external(node)) facts.add(`${label} at ${this.locate(node)}`);
    };
    const evaluate = (expr: ts.Expression | undefined, env: Environment): Value => {
      if (expr === undefined) return undefined;
      if (--remaining < 0) return { reason: "value evaluation exceeded its limit" };
      expr = unwrap(expr);
      if (active.has(expr) || active.size > 36)
        return { reason: "recursive or deeply nested value" };
      active.add(expr);
      try {
        return read(expr, env);
      } finally {
        active.delete(expr);
      }
    };
    const readFunction = (fn: FunctionBody, args: Value[], env: Environment): Value => {
      evidence(
        fn,
        fn.name?.getText() ?? (fn.parent as ts.NamedDeclaration).name?.getText() ?? "path builder"
      );
      const bindings = new Map(env);
      fn.parameters.forEach((param, index) => {
        bindings.set(param, args[index] ?? evaluate(param.initializer, bindings));
      });
      if (known.size && ts.isBlock(fn.body)) {
        const statements = fn.body.statements;
        if (
          statements.every(
            (stmt) =>
              ts.isReturnStatement(stmt) ||
              (ts.isIfStatement(stmt) &&
                !stmt.elseStatement &&
                ts.isReturnStatement(stmt.thenStatement))
          )
        ) {
          const results: Value[] = [];
          for (const statement of statements) {
            if (ts.isReturnStatement(statement)) {
              results.push(evaluate(statement.expression, bindings));
              break;
            }
            if (!ts.isIfStatement(statement) || !ts.isReturnStatement(statement.thenStatement))
              continue;
            const condition = evaluate(statement.expression, bindings);
            if (condition !== false)
              results.push(evaluate(statement.thenStatement.expression, bindings));
            if (condition === true) break;
          }
          return alternatives(results);
        }
      }
      return alternatives(returnExpressions(fn).map((result) => evaluate(result, bindings)));
    };
    const declared = (declaration: ts.Declaration, env: Environment): Value => {
      if (env.has(declaration)) {
        const bound = env.get(declaration);
        return bound instanceof Deferred ? evaluate(bound.expression, known) : bound;
      }
      if (external(declaration)) return undefined;
      if (
        incoming &&
        (ts.isParameter(declaration) || ts.isPropertySignature(declaration)) &&
        !following.has(declaration) &&
        following.size < 9 &&
        remaining > 0
      ) {
        const sources = incoming(declaration);
        if (sources.length > 0 && sources.length <= 100) {
          following.add(declaration);
          try {
            const variants = sources.flatMap((source) => options(evaluate(source, env)));
            const useful = variants.filter(
              (value) => value !== undefined && unknownReason(value) === undefined
            );
            if (useful.length) {
              evidence(sources[0], "argument or property initializer");
              return alternatives(useful);
            }
          } finally {
            following.delete(declaration);
          }
        }
      }
      const writes = this.assignments.get(declaration) ?? [];
      if (ts.isVariableDeclaration(declaration) || ts.isPropertyDeclaration(declaration)) {
        if (writes.length === 1 && !declaration.initializer) return evaluate(writes[0], env);
        if (writes.length) return { reason: `assignments to ${declaration.name.getText()}` };
        if (declaration.initializer) {
          if (ts.isStringLiteralLike(unwrap(declaration.initializer)))
            evidence(declaration, declaration.name.getText());
          return evaluate(declaration.initializer, env);
        }
      }
      if (ts.isBindingElement(declaration)) {
        const parent = declaration.parent.parent;
        if (ts.isVariableDeclaration(parent) || ts.isParameter(parent)) {
          const key = ts.isArrayBindingPattern(declaration.parent)
            ? String(declaration.parent.elements.indexOf(declaration))
            : propertyName(declaration.propertyName ?? declaration.name);
          if (key !== undefined) {
            return member(declared(parent, env), key) ?? evaluate(declaration.initializer, env);
          }
        }
      }
      if (ts.isParameter(declaration)) {
        unresolved?.add(declaration);
        return {
          reason: `parameter ${declaration.name.getText()}`,
          ...(scalarType(checker.getTypeAtLocation(declaration)) ? { singleSegment: true } : {}),
        };
      }
      if (ts.isPropertyAssignment(declaration)) return evaluate(declaration.initializer, env);
      if (ts.isShorthandPropertyAssignment(declaration)) {
        const value = checker.getShorthandAssignmentValueSymbol(declaration)?.valueDeclaration;
        return value === undefined ? undefined : declared(value, env);
      }
      if (ts.isEnumMember(declaration)) return checker.getConstantValue(declaration);
      if (ts.isGetAccessor(declaration) && hasBody(declaration))
        return readFunction(declaration, [], env);
      return undefined;
    };
    const read = (expr: ts.Expression, env: Environment): Value => {
      if (ts.isStringLiteralLike(expr)) return expr.text;
      if (ts.isNumericLiteral(expr)) return Number(expr.text);
      if (expr.kind === ts.SyntaxKind.TrueKeyword) return true;
      if (expr.kind === ts.SyntaxKind.FalseKeyword) return false;
      if (ts.isTemplateExpression(expr)) {
        let value: Value = expr.head.text;
        for (const span of expr.templateSpans) {
          value = concatenate(
            concatenate(value, evaluate(span.expression, env)),
            span.literal.text
          );
        }
        return value;
      }
      if (ts.isBinaryExpression(expr)) {
        const op = expr.operatorToken.kind;
        const left = evaluate(expr.left, env);
        if (op === ts.SyntaxKind.PlusToken) return concatenate(left, evaluate(expr.right, env));
        if (
          known.size &&
          (op === ts.SyntaxKind.EqualsEqualsEqualsToken ||
            op === ts.SyntaxKind.ExclamationEqualsEqualsToken)
        ) {
          const right = evaluate(expr.right, env);
          const equal = op === ts.SyntaxKind.EqualsEqualsEqualsToken;
          const plain = (value: Value) =>
            value === undefined || (typeof value !== "object" && !texts(value).some(hasHole));
          if (plain(left) && plain(right)) return equal ? left === right : left !== right;
          const made = (value: Value) =>
            Array.isArray(value) || (typeof value === "object" && "fields" in value);
          if ((left === undefined && made(right)) || (right === undefined && made(left)))
            return !equal;
        }
        if (
          known.size &&
          (op === ts.SyntaxKind.AmpersandAmpersandToken || op === ts.SyntaxKind.BarBarToken)
        ) {
          const right = evaluate(expr.right, env);
          if (op === ts.SyntaxKind.AmpersandAmpersandToken) {
            if (left === false || right === false) return false;
            if (left === true && right === true) return true;
          } else {
            if (left === true || right === true) return true;
            if (left === false && right === false) return false;
          }
          return { reason: "runtime condition" };
        }
        if (op === ts.SyntaxKind.QuestionQuestionToken || op === ts.SyntaxKind.BarBarToken) {
          return alternatives([left, evaluate(expr.right, env)]);
        }
      }
      if (ts.isConditionalExpression(expr)) {
        const condition = evaluate(expr.condition, env);
        if (typeof condition === "boolean")
          return evaluate(condition ? expr.whenTrue : expr.whenFalse, env);
        return alternatives([evaluate(expr.whenTrue, env), evaluate(expr.whenFalse, env)]);
      }
      if (ts.isArrayLiteralExpression(expr)) {
        let paths: Value[][] = [[]];
        for (const element of expr.elements) {
          if (!ts.isSpreadElement(element)) {
            const item = evaluate(element, env);
            paths = paths.map((items) => [...items, item]);
            continue;
          }
          const variants = options(evaluate(element.expression, env));
          if (!variants.every(Array.isArray) || paths.length * variants.length > maxChoices) {
            return { reason: `array spread ${element.expression.getText()}` };
          }
          paths = paths.flatMap((items) => variants.map((variant) => [...items, ...variant]));
        }
        return alternatives(paths);
      }
      if (ts.isObjectLiteralExpression(expr)) {
        const fields = new Map<string, Value>();
        let open: Unknown | undefined;
        for (const field of expr.properties) {
          if (ts.isSpreadAssignment(field)) {
            const spread = unwrap(field.expression);
            const sources =
              ts.isBinaryExpression(spread) &&
              spread.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken
                ? [undefined, ...options(evaluate(spread.right, env))]
                : options(evaluate(field.expression, env));
            const objects = sources.filter(
              (source): source is ObjectValue => typeof source === "object" && "fields" in source
            );
            if (objects.length < sources.filter((source) => source !== undefined).length) {
              open = {
                reason: `spread of ${field.expression.getText().replace(/\s+/g, " ").slice(0, 120)}`,
              };
              for (const name of fields.keys()) fields.set(name, open);
              continue;
            }
            const names = new Set(objects.flatMap((source) => [...source.fields.keys()]));
            for (const name of names) {
              fields.set(
                name,
                alternatives(
                  sources.map((source) =>
                    typeof source === "object" && "fields" in source && source.fields.has(name)
                      ? source.fields.get(name)
                      : ((source as ObjectValue | undefined)?.open ??
                        (fields.has(name) ? fields.get(name) : open))
                  )
                )
              );
            }
            const unknown = objects.find((source) => source.open)?.open;
            if (unknown) open = unknown;
          } else if (field.name) {
            const key = propertyName(field.name);
            if (key !== undefined) fields.set(key, declared(field, env));
          }
        }
        return open ? { fields, open } : { fields };
      }
      if (
        ts.isIdentifier(expr) &&
        expr.text === "undefined" &&
        !symbolAt(checker, expr)?.declarations?.length
      )
        return undefined;
      if (
        ts.isIdentifier(expr) ||
        ts.isPropertyAccessExpression(expr) ||
        ts.isElementAccessExpression(expr)
      ) {
        const access = !ts.isIdentifier(expr);
        const nameExpression = ts.isPropertyAccessExpression(expr)
          ? expr.name
          : ts.isElementAccessExpression(expr)
            ? expr.argumentExpression
            : expr;
        const keyValue = ts.isElementAccessExpression(expr)
          ? evaluate(nameExpression, env)
          : propertyName(nameExpression);
        const key =
          typeof keyValue === "number"
            ? String(keyValue)
            : typeof keyValue === "string"
              ? keyValue
              : undefined;
        if (
          access &&
          key !== undefined &&
          ts.isPropertyAccessExpression(expr.expression) &&
          expr.expression.name.text === "env" &&
          ts.isIdentifier(expr.expression.expression) &&
          expr.expression.expression.text === "process"
        ) {
          return { reason: `environment variable ${key}` };
        }
        if (
          known.size &&
          access &&
          key !== undefined &&
          expr.expression.kind !== ts.SyntaxKind.ThisKeyword
        ) {
          const receiver = evaluate(expr.expression, env);
          if (typeof receiver === "object" && "fields" in receiver) return member(receiver, key);
        }
        const symbol = ts.isElementAccessExpression(expr)
          ? key === undefined
            ? undefined
            : checker.getPropertyOfType(checker.getTypeAtLocation(expr.expression), key)
          : symbolAt(checker, nameExpression);
        for (const declaration of symbol?.declarations ?? []) {
          if (
            ts.isParameter(declaration) &&
            env.has(declaration) &&
            env.get(declaration) === undefined
          )
            return undefined;
          const value = declared(declaration, env);
          if (value !== undefined) return value;
        }
        let unknown: Value;
        if (access && key !== undefined && expr.expression.kind !== ts.SyntaxKind.ThisKeyword) {
          const value = member(evaluate(expr.expression, env), key);
          if (
            value !== undefined &&
            !options(value).every((option) => typeof option === "object" && "reason" in option)
          )
            return value;
          unknown = value;
        }
        const type = checker.getTypeAtLocation(expr);
        if (type.isStringLiteral() || type.isNumberLiteral()) return type.value;
        if (unknown !== undefined) return unknown;
      }
      if (ts.isCallExpression(expr) || ts.isNewExpression(expr)) {
        const head = unwrap(expr.expression);
        const name = refName(head);
        const arg = expr.arguments?.[0];
        if (known.size && ts.isPropertyAccessExpression(head) && name === "includes") {
          const expected = evaluate(arg, env);
          const items = evaluate(head.expression, env);
          if (Array.isArray(items) && typeof expected === "string" && !hasHole(expected)) {
            if (items.includes(expected)) return true;
            if (items.every((item) => typeof item === "string" && !hasHole(item))) return false;
          }
        }
        const builtin = ts.isPropertyAccessExpression(head) ? head.name : head;
        if (
          (name === "String" || name === "encodeURIComponent") &&
          symbolAt(checker, builtin)?.declarations?.every(external)
        ) {
          const value = evaluate(arg, env);
          return alternatives(
            name === "String" ? texts(value) : texts(value).map(encodePathSegment)
          );
        }
        if (ts.isPropertyAccessExpression(head) && (name === "join" || name === "map")) {
          const values = options(evaluate(head.expression, env));
          const callback = arg && unwrap(arg);
          if (name === "map" && hasBody(callback) && values.every(Array.isArray)) {
            return alternatives(
              values.map((items) => items.map((item) => readFunction(callback, [item], env)))
            );
          }
          const separator = arg === undefined ? "," : evaluate(arg, env);
          if (name === "join" && values.every(Array.isArray) && typeof separator === "string") {
            return alternatives(
              values.map((items) =>
                items.reduce<Value>(
                  (value, item, index) =>
                    concatenate(value, index === 0 ? item : concatenate(separator, item)),
                  ""
                )
              )
            );
          }
        }
        if (
          ts.isPropertyAccessExpression(head) &&
          (name === "toString" || name === "href") &&
          checker.getTypeAtLocation(head.expression).getSymbol()?.name === "URL"
        ) {
          return evaluate(head.expression, env);
        }
        if (
          ts.isPropertyAccessExpression(head) &&
          name === "replace" &&
          arg &&
          ts.isRegularExpressionLiteral(arg) &&
          arg.text === "/^http/" &&
          expr.arguments?.[1] &&
          ts.isStringLiteralLike(expr.arguments[1]) &&
          expr.arguments[1].text === "ws"
        ) {
          return alternatives(
            texts(evaluate(head.expression, env)).map((text) => text.replace(/^http/, "ws"))
          );
        }
        const replacement = expr.arguments?.[1] && unwrap(expr.arguments[1]);
        if (
          ts.isPropertyAccessExpression(head) &&
          name === "replace" &&
          arg &&
          ts.isRegularExpressionLiteral(arg) &&
          hasBody(replacement)
        ) {
          const receivers = options(evaluate(head.expression, env));
          const slash = arg.text.lastIndexOf("/");
          let pattern: RegExp | undefined;
          try {
            pattern = new RegExp(arg.text.slice(1, slash), arg.text.slice(slash + 1));
          } catch {
            pattern = undefined;
          }
          if (pattern && receivers.every((value) => typeof value === "string" && !hasHole(value))) {
            const regex = pattern;
            return alternatives(
              (receivers as string[]).map((text) => {
                const matches = regex.global
                  ? [...text.matchAll(regex)]
                  : [text.match(regex)].filter((match) => match !== null);
                let value: Value = "";
                let last = 0;
                for (const match of matches) {
                  const index = match.index ?? 0;
                  const strings: Value[] = [...match].map((part) => part);
                  value = concatenate(value, text.slice(last, index));
                  value = concatenate(
                    value,
                    readFunction(replacement, [...strings, index, text], env)
                  );
                  last = index + match[0].length;
                }
                return concatenate(value, text.slice(last));
              })
            );
          }
        }
        if (
          ts.isPropertyAccessExpression(head) &&
          (name === "toUpperCase" || name === "toLowerCase") &&
          !arg
        ) {
          const receivers = options(evaluate(head.expression, env));
          if (receivers.every((value) => typeof value === "string")) {
            return alternatives(
              (receivers as string[]).map((text) =>
                name === "toUpperCase" ? text.toUpperCase() : text.toLowerCase()
              )
            );
          }
        }
        if (ts.isNewExpression(expr) && name === "URL" && arg) {
          const input = evaluate(arg, env);
          const base = evaluate(expr.arguments?.[1], env);
          return alternatives(
            options(input).map((value) => {
              if (typeof value !== "string") return value;
              if (typeof base === "string" && !hasHole(base) && !hasHole(value)) {
                return URL.parse(value, base)?.href ?? value;
              }
              if (expr.arguments?.[1] && !value.startsWith("/") && !value.includes("://"))
                return `/${value}`;
              return value;
            })
          );
        }
        const declaration = checker.getResolvedSignature(expr)?.declaration;
        if (
          ts.isNewExpression(expr) &&
          declaration?.getSourceFile().isDeclarationFile &&
          declaration.getSourceFile().fileName.includes("/node_modules/openid-client/") &&
          ts.isClassDeclaration(declaration.parent) &&
          declaration.parent.name?.text === "Configuration"
        ) {
          return evaluate(arg, env);
        }
        const functions =
          declaration &&
          (hasBody(declaration) ? [declaration] : this.implementations.get(declaration));
        if (functions?.length) {
          const args = (expr.arguments ?? []).map((arg) => evaluate(arg, env));
          return alternatives(
            functions.filter((fn) => !external(fn)).map((fn) => readFunction(fn, args, env))
          );
        }
      }
      return {
        reason: expr.getText().replace(/\s+/g, " ").slice(0, 160),
        ...(scalarType(checker.getTypeAtLocation(expr)) ? { singleSegment: true } : {}),
      };
    };
    return { value: evaluate(expression, known), facts: [...facts] };
  }
}
