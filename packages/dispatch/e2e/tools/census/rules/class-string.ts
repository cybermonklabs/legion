/** Job: bun test passes a test that pins a whole class string, which fails on every restyle and
 *  checks no behaviour a user sees, so this rule names each test that compares one.
 *
 *  An item is a test that compares a whole class value with a string. One side reads the whole
 *  value: `.className`, `getAttribute("class")`, `classList.value` or `classList.toString()`,
 *  directly; through a variable of the test that such a read sets or fills (`read[name] = …`);
 *  or through a function of the same file whose body makes such a read, called or handed to the
 *  call. The other side is a string or template literal, directly or through a `const` of the test
 *  or of the file (a record or a list of strings included). The comparison is `toBe`, `toEqual`,
 *  `toStrictEqual` or `toMatchObject` on an `expect` of the reading side, or `===`, `==`, `!==` or
 *  `!=` anywhere in the test's body, a callback of `every` or `some` included. A test that holds
 *  `toHaveAttribute("class", …)` or `toHaveClass(…, { exact: true })` is an item too. A one-token
 *  class is a whole class value. A membership check (`classList.contains`, `toContain`,
 *  `includes`, `toHaveClass` without `exact`) is none. Its content is the test's titles.
 */

import * as ts from "typescript";

import {
  calleeName,
  constValue,
  forEachNode,
  forEachNodeOfTest,
  isCodeFile,
  literalText,
  parseCode,
  perFile,
  type Rule,
  someNode,
  testCalls,
  titlesOf,
  withoutWrappers,
} from "../rule";

const wholeMatchers = new Set(["toBe", "toEqual", "toStrictEqual", "toMatchObject"]);
const chainModifiers = new Set(["not", "resolves", "rejects"]);
const equalities = new Set([
  ts.SyntaxKind.EqualsEqualsEqualsToken,
  ts.SyntaxKind.EqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsToken,
]);

/** What a file and one of its tests give a comparison to resolve its names against. */
type Scope = {
  /** The names of the file's functions whose body reads a whole class value. */
  readonly readers: ReadonlySet<string>;
  /** Each variable of the test, by name: its initializer and each value assigned into it. */
  readonly variables: ReadonlyMap<string, readonly ts.Expression[]>;
};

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

/** The names of the functions of a file, declared or bound to a variable, whose body reads a
 *  whole class value, or calls or hands on a function of the file that does. */
function readersOf(source: ts.SourceFile): ReadonlySet<string> {
  const bodies = new Map<string, ts.Node>();
  forEachNode(source, (node) => {
    if (ts.isFunctionDeclaration(node) && node.name !== undefined && node.body !== undefined) {
      bodies.set(node.name.text, node.body);
    } else if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.initializer !== undefined &&
      (ts.isArrowFunction(node.initializer) || ts.isFunctionExpression(node.initializer))
    ) {
      bodies.set(node.name.text, node.initializer.body);
    }
  });
  const readers = new Set<string>();
  let grew = true;
  while (grew) {
    grew = false;
    for (const [name, body] of bodies) {
      if (readers.has(name)) continue;
      const reads = someNode(
        body,
        (node) => isClassRead(node) || (ts.isIdentifier(node) && readers.has(node.text))
      );
      if (reads) {
        readers.add(name);
        grew = true;
      }
    }
  }
  return readers;
}

/** Each variable a test declares, with its initializer and every value its body assigns into it:
 *  `x = v`, `x[k] = v`, `x.k = v` and `x.push(v)`. */
function variablesOf(test: ts.CallExpression): ReadonlyMap<string, readonly ts.Expression[]> {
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
  forEachNodeOfTest(test, (node) => {
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name)) {
      declared.add(node.name.text);
      if (node.initializer !== undefined) assigned.push([node.name.text, node.initializer]);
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

/** Whether an expression's value is a whole class value, or holds one unchanged: a read, a
 *  variable of the test a read fills, a function of the file that reads, or a list, record,
 *  `map` or fallback built of them. */
function reads(expression: ts.Expression, scope: Scope, followed: Set<string>): boolean {
  const at = withoutWrappers(expression);
  if (isClassRead(at)) return true;
  if (ts.isConditionalExpression(at)) {
    return reads(at.whenTrue, scope, followed) || reads(at.whenFalse, scope, followed);
  }
  if (ts.isBinaryExpression(at)) {
    const fallback =
      at.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken ||
      at.operatorToken.kind === ts.SyntaxKind.BarBarToken;
    return fallback && reads(at.left, scope, followed);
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
  if (ts.isCallExpression(at)) {
    const reader = (node: ts.Node) => ts.isIdentifier(node) && scope.readers.has(node.text);
    if (reader(at.expression) || at.arguments.some(reader)) return true;
    const [callback] = at.arguments;
    return (
      calleeName(at) === "map" &&
      callback !== undefined &&
      (ts.isArrowFunction(callback) || ts.isFunctionExpression(callback)) &&
      returnsOf(callback).some((value) => reads(value, scope, followed))
    );
  }
  if (ts.isIdentifier(at) && !followed.has(at.text)) {
    followed.add(at.text);
    return (scope.variables.get(at.text) ?? []).some((value) => reads(value, scope, followed));
  }
  return false;
}

/** The values a function returns: an arrow's expression body, or each `return` of its own body. */
function returnsOf(callback: ts.ArrowFunction | ts.FunctionExpression): ts.Expression[] {
  if (!ts.isBlock(callback.body)) return [callback.body];
  const values: ts.Expression[] = [];
  const walk = (node: ts.Node): void => {
    if (ts.isFunctionLike(node)) return;
    if (ts.isReturnStatement(node) && node.expression !== undefined) values.push(node.expression);
    ts.forEachChild(node, walk);
  };
  ts.forEachChild(callback.body, walk);
  return values;
}

/** Whether an expression is a string, or holds strings: a literal, a conditional or a `+` of one,
 *  a list or a record of them, a variable of the test or the `const` a name binds (`constValue`)
 *  holding them, or a property of one of those (`RECORDED.outside[state]`). */
function isString(expression: ts.Expression, scope: Scope, followed: Set<string>): boolean {
  const at = withoutWrappers(expression);
  if (literalText(at) !== undefined || ts.isTemplateExpression(at)) return true;
  if (ts.isConditionalExpression(at)) {
    return isString(at.whenTrue, scope, followed) || isString(at.whenFalse, scope, followed);
  }
  if (ts.isBinaryExpression(at)) {
    return (
      at.operatorToken.kind === ts.SyntaxKind.PlusToken &&
      (isString(at.left, scope, followed) || isString(at.right, scope, followed))
    );
  }
  if (ts.isArrayLiteralExpression(at)) {
    return at.elements.some(
      (element) => !ts.isSpreadElement(element) && isString(element, scope, followed)
    );
  }
  if (ts.isObjectLiteralExpression(at)) {
    return at.properties.some(
      (property) =>
        ts.isPropertyAssignment(property) && isString(property.initializer, scope, followed)
    );
  }
  if (ts.isPropertyAccessExpression(at) || ts.isElementAccessExpression(at)) {
    return isString(at.expression, scope, followed);
  }
  if (ts.isIdentifier(at) && !followed.has(at.text)) {
    followed.add(at.text);
    const fromConst = constValue(at);
    const values = scope.variables.get(at.text) ?? (fromConst === undefined ? [] : [fromConst]);
    return values.some((value) => isString(value, scope, followed));
  }
  return false;
}

/** Whether `read` reads a whole class value and `text` is a string that reads none. */
function comparesClassWithString(read: ts.Expression, text: ts.Expression, scope: Scope): boolean {
  return (
    reads(read, scope, new Set()) &&
    isString(text, scope, new Set()) &&
    !reads(text, scope, new Set())
  );
}

/** The value an `expect(…)` chain ending at `matcher` was called on, past `.not`, `.resolves`
 *  and `.rejects`. */
function expectedValue(matcher: ts.PropertyAccessExpression): ts.Expression | undefined {
  let at = matcher.expression;
  while (ts.isPropertyAccessExpression(at) && chainModifiers.has(at.name.text)) at = at.expression;
  if (!ts.isCallExpression(at) || !ts.isIdentifier(at.expression)) return undefined;
  return at.expression.text === "expect" ? at.arguments[0] : undefined;
}

/** Whether a node of a test's body compares a whole class value with a string. */
function comparesWholeClass(node: ts.Node, scope: Scope): boolean {
  if (ts.isBinaryExpression(node) && equalities.has(node.operatorToken.kind)) {
    return (
      comparesClassWithString(node.left, node.right, scope) ||
      comparesClassWithString(node.right, node.left, scope)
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
      return value !== undefined && comparesClassWithString(value, first, scope);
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
      const scope: Scope = { readers, variables: variablesOf(test) };
      let compares = false;
      forEachNodeOfTest(test, (node) => {
        compares ||= comparesWholeClass(node, scope);
      });
      if (compares) items.push(titlesOf(test) ?? "");
    }
    return items;
  }),
};
