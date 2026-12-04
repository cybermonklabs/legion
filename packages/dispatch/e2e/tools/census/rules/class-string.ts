/** Job: bun test passes a test that pins a whole class string, which fails on every restyle and
 *  checks no behaviour a user sees, so this rule names each test that compares one.
 *
 *  An item is a test that compares a whole class value with an expression that pins one. The
 *  comparison is `toBe`, `toEqual`, `toStrictEqual` or `toMatchObject`, with or without `.not`,
 *  `.resolves` or `.rejects`, between the value of an `expect` and the matcher's argument, or
 *  `===`, `==`, `!==` or `!=` anywhere in the test's body, its callbacks included.
 *
 *  One side reads a whole class value: `.className`, `getAttribute("class")`, `classList.value` or
 *  `classList.toString()`, directly; through a variable of the test that such a read sets or
 *  fills (`x = …`, `x[k] = …`, `x.k = …`, `x.push(…)`), an element of a list of them included
 *  (`x[0]`, a name that an array destructuring or a `for … of` takes from one); through a call of
 *  a function of the same file whose return value reads one, the list it fills and returns
 *  included, or such a function handed to a call (`items.map(classOf)`); through a `map` or
 *  `flatMap` whose callback returns one, a `filter` or `find` of a list of them, or a string
 *  built around one (a template or a `+` that holds it, as a recorded markup
 *  `<span class="${el.getAttribute("class")}">` does); or through the first parameter of a
 *  callback of an array method (`filter`, `map`, `flatMap`, `every`, `some`, `find`,
 *  `findIndex`, `forEach`) called on such a value, as `box` of
 *  `boxesAbove(item).filter((box) => box !== "contents")` is.
 *
 *  The other side is any expression but one that pins no class string: `null`, `undefined`, a
 *  boolean literal, an asymmetric matcher of `expect` (`expect.arrayContaining(…)`,
 *  `expect.any(…)` and the rest, a membership or a type check), a list or a record of nothing but
 *  those (`[]` and `{}` among them), and another whole class value, since two elements' classes
 *  compared with each other pin no string. So a literal, a constant, a property of a constant or
 *  of an import, a call such as `classes.get(what)`, or a list of them counts, and no import
 *  needs resolving.
 *
 *  A test that holds `toHaveAttribute("class", …)` or `toHaveClass(…, { exact: true })` is an
 *  item too. A one-token class is a whole class value. A membership check (`classList.contains`,
 *  `toContain`, `includes`, `toHaveClass` without `exact`) is none, and so is
 *  `getAttribute("class")).toBeNull()`, which compares the value with nothing. Its content is the
 *  test's titles.
 */

import * as ts from "typescript";

import {
  bindsName,
  chainModifiers,
  equalities,
  forEachNode,
  forEachNodeOfTest,
  isCodeFile,
  isFunction,
  literalText,
  parseCode,
  perFile,
  type Rule,
  testCalls,
  titlesOf,
  withoutWrappers,
} from "../rule";

const wholeMatchers = new Set(["toBe", "toEqual", "toStrictEqual", "toMatchObject"]);
/** The array methods whose callback's first parameter is each element of the array. */
const arrayMethods = new Set([
  "filter",
  "map",
  "flatMap",
  "every",
  "some",
  "find",
  "findIndex",
  "forEach",
]);

/** Each variable of a test or a function, by name: its initializer and each value assigned into
 *  it. */
type Variables = ReadonlyMap<string, readonly ts.Expression[]>;

/** What a file and one of its tests or functions give a comparison to resolve its names against. */
type Scope = {
  /** The names of the file's functions whose return value reads a whole class value. */
  readonly readers: ReadonlySet<string>;
  readonly variables: Variables;
};

/** A function of a file that a name can call: a declaration, an arrow or a function expression. */
type FunctionNode = ts.FunctionDeclaration | ts.ArrowFunction | ts.FunctionExpression;

/** Whether an expression is itself a read of an element's whole class value. */
function isClassRead(node: ts.Node): boolean {
  if (ts.isPropertyAccessExpression(node)) {
    if (node.name.text === "className") return true;
    const owner = node.expression;
    return (
      node.name.text === "value" &&
      ts.isPropertyAccessExpression(owner) &&
      owner.name.text === "classList"
    );
  }
  if (!ts.isCallExpression(node) || !ts.isPropertyAccessExpression(node.expression)) return false;
  const [first] = node.arguments;
  const method = node.expression.name.text;
  if (method === "getAttribute") return first !== undefined && literalText(first) === "class";
  const owner = node.expression.expression;
  return (
    method === "toString" &&
    node.arguments.length === 0 &&
    ts.isPropertyAccessExpression(owner) &&
    owner.name.text === "classList"
  );
}

/** The values a function returns: an arrow's expression body, or each `return` of its own body. */
function returnsOf(fn: FunctionNode): ts.Expression[] {
  const body = fn.body;
  if (body === undefined) return [];
  if (!ts.isBlock(body)) return [body];
  const values: ts.Expression[] = [];
  const walk = (node: ts.Node): void => {
    if (ts.isFunctionLike(node)) return;
    if (ts.isReturnStatement(node) && node.expression !== undefined) values.push(node.expression);
    ts.forEachChild(node, walk);
  };
  ts.forEachChild(body, walk);
  return values;
}

/** Each variable declared among the nodes `walk` visits, with its initializer and every value
 *  those nodes assign into it: `x = v`, `x[k] = v`, `x.k = v` and `x.push(v)`. A name that an
 *  array destructuring takes from a value, or a `for … of` from the list it walks, takes that
 *  value, as an element of it. */
function variablesOf(walk: (visit: (node: ts.Node) => void) => void): Variables {
  const values = new Map<string, ts.Expression[]>();
  const declared = new Set<string>();
  const assigned: [string, ts.Expression][] = [];
  const rootName = (target: ts.Expression): string | undefined => {
    let at = withoutWrappers(target);
    while (ts.isElementAccessExpression(at) || ts.isPropertyAccessExpression(at)) {
      at = withoutWrappers(at.expression);
    }
    return ts.isIdentifier(at) ? at.text : undefined;
  };
  const declare = (name: ts.BindingName, value: ts.Expression | undefined): void => {
    if (ts.isIdentifier(name)) {
      declared.add(name.text);
      if (value !== undefined) assigned.push([name.text, value]);
    } else if (ts.isArrayBindingPattern(name)) {
      for (const element of name.elements) {
        if (!ts.isOmittedExpression(element)) declare(element.name, value);
      }
    }
  };
  walk((node) => {
    if (ts.isVariableDeclaration(node)) {
      const loop = node.parent.parent;
      const walked =
        ts.isForOfStatement(loop) && loop.initializer === node.parent ? loop.expression : undefined;
      declare(node.name, node.initializer ?? walked);
    } else if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.EqualsToken
    ) {
      const name = rootName(node.left);
      if (name !== undefined) assigned.push([name, node.right]);
    } else if (ts.isCallExpression(node) && ts.isPropertyAccessExpression(node.expression)) {
      const name =
        node.expression.name.text === "push" ? rootName(node.expression.expression) : undefined;
      if (name !== undefined) for (const value of node.arguments) assigned.push([name, value]);
    }
  });
  for (const [name, value] of assigned) {
    if (!declared.has(name)) continue;
    const known = values.get(name);
    if (known === undefined) values.set(name, [value]);
    else known.push(value);
  }
  return values;
}

/** How the nearest function around an identifier that takes a parameter of its name binds it:
 *  with the value an array method is called on where the name is the first parameter of that
 *  method's callback (`items` of `items.filter((item) => …)`), and with none for any other
 *  parameter. Nothing where no function around the identifier takes a parameter of its name. */
function parameterOf(
  identifier: ts.Identifier
): { receiver: ts.Expression | undefined } | undefined {
  for (let at: ts.Node = identifier.parent; !ts.isSourceFile(at); at = at.parent) {
    if (!ts.isFunctionLike(at)) continue;
    const parameter = at.parameters.find((each) => bindsName(each.name, identifier.text));
    if (parameter === undefined) continue;
    const call = at.parent;
    const callback =
      parameter === at.parameters[0] &&
      ts.isIdentifier(parameter.name) &&
      ts.isCallExpression(call) &&
      call.arguments[0] === at &&
      ts.isPropertyAccessExpression(call.expression) &&
      arrayMethods.has(call.expression.name.text);
    return { receiver: callback ? call.expression.expression : undefined };
  }
  return undefined;
}

/** Whether an expression's value is a whole class value, or holds one unchanged: a read, a
 *  variable of the test a read fills or an element of one, a function of the file that returns
 *  one, a callback's parameter bound to one, or a list, record, `map`, `filter`, fallback, `+` or
 *  template built of them (`<span class="${el.className}">`, a markup that pins the class). */
function reads(expression: ts.Expression, scope: Scope, followed: Set<string>): boolean {
  const at = withoutWrappers(expression);
  if (isClassRead(at)) return true;
  if (ts.isConditionalExpression(at)) {
    return reads(at.whenTrue, scope, followed) || reads(at.whenFalse, scope, followed);
  }
  if (ts.isTemplateExpression(at)) {
    return at.templateSpans.some((span) => reads(span.expression, scope, followed));
  }
  if (ts.isBinaryExpression(at)) {
    switch (at.operatorToken.kind) {
      case ts.SyntaxKind.QuestionQuestionToken:
      case ts.SyntaxKind.BarBarToken:
        return reads(at.left, scope, followed);
      case ts.SyntaxKind.PlusToken:
        return reads(at.left, scope, followed) || reads(at.right, scope, followed);
      default:
        return false;
    }
  }
  if (ts.isArrayLiteralExpression(at)) {
    return at.elements.some((element) =>
      reads(ts.isSpreadElement(element) ? element.expression : element, scope, followed)
    );
  }
  if (ts.isObjectLiteralExpression(at)) {
    return at.properties.some(
      (property) =>
        (ts.isPropertyAssignment(property) && reads(property.initializer, scope, followed)) ||
        (ts.isShorthandPropertyAssignment(property) && reads(property.name, scope, followed)) ||
        (ts.isSpreadAssignment(property) && reads(property.expression, scope, followed))
    );
  }
  if (ts.isElementAccessExpression(at)) return reads(at.expression, scope, followed);
  if (ts.isCallExpression(at)) {
    const reader = (node: ts.Node) => ts.isIdentifier(node) && scope.readers.has(node.text);
    if (reader(at.expression) || at.arguments.some(reader)) return true;
    if (!ts.isPropertyAccessExpression(at.expression)) return false;
    const method = at.expression.name.text;
    if (method === "filter" || method === "find") {
      return reads(at.expression.expression, scope, followed);
    }
    const [callback] = at.arguments;
    return (
      (method === "map" || method === "flatMap") &&
      callback !== undefined &&
      isFunction(callback) &&
      returnsOf(callback).some((value) => reads(value, scope, followed))
    );
  }
  if (!ts.isIdentifier(at)) return false;
  const parameter = parameterOf(at);
  if (parameter !== undefined) {
    return parameter.receiver !== undefined && reads(parameter.receiver, scope, followed);
  }
  if (followed.has(at.text)) return false;
  followed.add(at.text);
  return (scope.variables.get(at.text) ?? []).some((value) => reads(value, scope, followed));
}

/** The names of the functions of a file, declared or bound to a variable, whose return value
 *  reads a whole class value: the read itself, a list the function fills with reads and returns,
 *  or a call of another such function. */
function readersOf(source: ts.SourceFile): ReadonlySet<string> {
  const functions: { name: string; returns: ts.Expression[]; variables: Variables }[] = [];
  const add = (name: string, fn: FunctionNode): void => {
    const returns = returnsOf(fn);
    if (returns.length === 0) return;
    functions.push({ name, returns, variables: variablesOf((visit) => forEachNode(fn, visit)) });
  };
  forEachNode(source, (node) => {
    if (ts.isFunctionDeclaration(node) && node.name !== undefined) {
      add(node.name.text, node);
    } else if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.initializer !== undefined &&
      isFunction(node.initializer)
    ) {
      add(node.name.text, node.initializer);
    }
  });
  const readers = new Set<string>();
  for (let grew = true; grew; ) {
    grew = false;
    for (const { name, returns, variables } of functions) {
      if (readers.has(name)) continue;
      const scope: Scope = { readers, variables };
      if (returns.some((value) => reads(value, scope, new Set()))) {
        readers.add(name);
        grew = true;
      }
    }
  }
  return readers;
}

/** Whether a callee is a member of `expect` or of `expect.not`: an asymmetric matcher. */
function isAsymmetricMatcher(callee: ts.Expression): boolean {
  if (!ts.isPropertyAccessExpression(callee)) return false;
  let owner = callee.expression;
  if (ts.isPropertyAccessExpression(owner) && owner.name.text === "not") owner = owner.expression;
  return ts.isIdentifier(owner) && owner.text === "expect";
}

/** Whether an expression pins no class string: `null`, `undefined`, a boolean literal, an
 *  asymmetric matcher of `expect`, or a list or a record of nothing but those (`[]`, `{}`). */
function pinsNothing(expression: ts.Expression): boolean {
  const at = withoutWrappers(expression);
  switch (at.kind) {
    case ts.SyntaxKind.NullKeyword:
    case ts.SyntaxKind.TrueKeyword:
    case ts.SyntaxKind.FalseKeyword:
      return true;
  }
  if (ts.isIdentifier(at)) return at.text === "undefined";
  if (ts.isArrayLiteralExpression(at)) {
    return at.elements.every((element) => !ts.isSpreadElement(element) && pinsNothing(element));
  }
  if (ts.isObjectLiteralExpression(at)) {
    return at.properties.every(
      (property) => ts.isPropertyAssignment(property) && pinsNothing(property.initializer)
    );
  }
  return ts.isCallExpression(at) && isAsymmetricMatcher(at.expression);
}

/** Whether `read` reads a whole class value and `other` pins a class string and reads none. */
function comparesClass(read: ts.Expression, other: ts.Expression, scope: Scope): boolean {
  return reads(read, scope, new Set()) && !pinsNothing(other) && !reads(other, scope, new Set());
}

/** The value an `expect(…)` chain ending at `matcher` was called on, past `.not`, `.resolves`
 *  and `.rejects`. */
function expectedValue(matcher: ts.PropertyAccessExpression): ts.Expression | undefined {
  let at = matcher.expression;
  while (ts.isPropertyAccessExpression(at) && chainModifiers.has(at.name.text)) at = at.expression;
  if (!ts.isCallExpression(at) || !ts.isIdentifier(at.expression)) return undefined;
  return at.expression.text === "expect" ? at.arguments[0] : undefined;
}

/** Whether a node of a test's body compares a whole class value with what pins a class string. */
function comparesWholeClass(node: ts.Node, scope: Scope): boolean {
  if (ts.isBinaryExpression(node) && equalities.has(node.operatorToken.kind)) {
    return (
      comparesClass(node.left, node.right, scope) || comparesClass(node.right, node.left, scope)
    );
  }
  if (!ts.isCallExpression(node) || !ts.isPropertyAccessExpression(node.expression)) return false;
  const matcher = node.expression;
  const [first, second] = node.arguments;
  switch (matcher.name.text) {
    case "toHaveAttribute":
      return first !== undefined && second !== undefined && literalText(first) === "class";
    case "toHaveClass":
      return node.arguments.some(
        (argument) =>
          ts.isObjectLiteralExpression(argument) &&
          argument.properties.some(
            (property) =>
              ts.isPropertyAssignment(property) &&
              ts.isIdentifier(property.name) &&
              property.name.text === "exact" &&
              property.initializer.kind === ts.SyntaxKind.TrueKeyword
          )
      );
    default: {
      if (!wholeMatchers.has(matcher.name.text) || first === undefined) return false;
      const value = expectedValue(matcher);
      return (
        value !== undefined &&
        (comparesClass(value, first, scope) || comparesClass(first, value, scope))
      );
    }
  }
}

export const rule: Rule = {
  id: "class-string",
  summary: "a test that compares a whole class value with a string, by its titles",
  reads: ["web-tests", "web-support", "e2e", "proof-editor-tests"],
  counts: false,
  find: perFile((file) => {
    if (!isCodeFile(file.path)) return [];
    const source = parseCode(file);
    const readers = readersOf(source);
    const items: string[] = [];
    for (const test of testCalls(source)) {
      const scope: Scope = {
        readers,
        variables: variablesOf((visit) => forEachNodeOfTest(test, visit)),
      };
      let compares = false;
      forEachNodeOfTest(test, (node) => {
        compares ||= comparesWholeClass(node, scope);
      });
      if (compares) items.push(titlesOf(test) ?? "");
    }
    return items;
  }),
};
