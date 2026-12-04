/** Job: bun test runs a row under whatever timeout the row states for itself and cannot say which
 *  rows state one, so this rule names each row guard of its own in web/src and e2e/__tests__.
 *
 *  An item is a test (`test`, `it` and their forms, as `namesTest` reads them, its body a function
 *  or a name) whose call carries a timeout: an options object holding `timeout` before its body,
 *  or a third argument after its body that is no function and no options object without `timeout`
 *  (`test(title, fn, 90_000)`, `test(title, { timeout }, fn)`, `test.each(rows)(title, fn, ms)`,
 *  `it.skipIf(c)(title, fn, ms)`); its content is the test's titles, as `titlesOf` gives them.
 *  And an item is each call of `rowLimit` (bare, of a module, or under the name an import gives it)
 *  that does not stand in such a test's timeout, so a test whose timeout is a `rowLimit` call is
 *  one item; its content is the call's text. A hook's timeout (`beforeAll(fn, 5000)`) is none. The
 *  rule reads every code file of web/src and those under e2e/__tests__, its fixtures included.
 */

import * as ts from "typescript";

import {
  forEachNode,
  isCodeFile,
  isTestCall,
  literalText,
  namesTest,
  oneLine,
  parseCode,
  perFile,
  type Rule,
  titlesOf,
  withoutWrappers,
} from "../rule";

const webSource = "packages/dispatch/web/src/";
const e2eTests = "packages/dispatch/e2e/__tests__/";

/** The names a file calls `rowLimit` by: its own, and each an import of it gives. */
function rowLimitNames(source: ts.SourceFile): Set<string> {
  const names = new Set(["rowLimit"]);
  for (const statement of source.statements) {
    if (!ts.isImportDeclaration(statement)) continue;
    const bindings = statement.importClause?.namedBindings;
    if (bindings === undefined || !ts.isNamedImports(bindings)) continue;
    for (const element of bindings.elements) {
      if ((element.propertyName ?? element.name).text === "rowLimit") names.add(element.name.text);
    }
  }
  return names;
}

/** Whether an argument is an options object that holds `timeout`. */
function holdsTimeout(argument: ts.Expression): boolean {
  const at = withoutWrappers(argument);
  return (
    ts.isObjectLiteralExpression(at) &&
    at.properties.some(
      (property) =>
        property.name !== undefined &&
        (ts.isIdentifier(property.name) || ts.isStringLiteral(property.name)) &&
        property.name.text === "timeout"
    )
  );
}

/** The argument that carries a test's timeout, where its call carries one: options before its
 *  body that hold `timeout`, or a third argument after its body that is no function and no options
 *  object without `timeout`. */
function timeoutOf(test: ts.CallExpression): ts.Expression | undefined {
  const [, second, third] = test.arguments;
  if (second !== undefined && ts.isObjectLiteralExpression(withoutWrappers(second))) {
    return holdsTimeout(second) ? second : undefined;
  }
  if (third === undefined) return undefined;
  const at = withoutWrappers(third);
  if (ts.isArrowFunction(at) || ts.isFunctionExpression(at)) return undefined;
  return !ts.isObjectLiteralExpression(at) || holdsTimeout(at) ? third : undefined;
}

/** A test's titles. `titlesOf` names a test by a body that is a function; for a test whose body
 *  is a name, it gives the describes' titles, and the test's own title goes after them. */
function testTitles(test: ts.CallExpression, source: ts.SourceFile): string {
  const titles = titlesOf(test);
  if (isTestCall(test) && titles !== undefined) return titles;
  const [title] = test.arguments;
  const own = title === undefined ? "" : (literalText(title) ?? title.getText(source));
  return oneLine(titles === undefined ? own : `${titles} > ${own}`);
}

export const rule: Rule = {
  id: "row-guard",
  summary: "a test's own timeout, by its titles, or a rowLimit call outside one, by its text",
  reads: ["web-code", "e2e"],
  counts: false,
  find: perFile((file) => {
    if (!isCodeFile(file.path)) return [];
    if (!file.path.startsWith(webSource) && !file.path.startsWith(e2eTests)) return [];
    const source = parseCode(file);
    const names = rowLimitNames(source);
    const timeouts = new Set<ts.Node>();
    const guards: string[] = [];
    forEachNode(source, (node) => {
      if (!ts.isCallExpression(node)) return;
      if (namesTest(node)) {
        const timeout = timeoutOf(node);
        if (timeout === undefined) return;
        timeouts.add(timeout);
        guards.push(testTitles(node, source));
        return;
      }
      const callee = node.expression;
      const isRowLimit = ts.isIdentifier(callee)
        ? names.has(callee.text)
        : ts.isPropertyAccessExpression(callee) && callee.name.text === "rowLimit";
      if (!isRowLimit) return;
      // The walk reaches a test before its arguments, so its timeout is in `timeouts` by now.
      for (let at: ts.Node | undefined = node; at !== undefined; at = at.parent) {
        if (timeouts.has(at)) return;
      }
      guards.push(oneLine(node.getText(source)));
    });
    return guards;
  }),
};
