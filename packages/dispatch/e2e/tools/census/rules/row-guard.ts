/** Job: bun test runs a row under whatever timeout the row states for itself and cannot say which
 *  rows state one, so this rule names each row guard of its own in web/src and e2e/__tests__.
 *
 *  A row is a call, its title first and no function, whose callee is reached from `test`, `it`,
 *  `xtest` or `xit` through members and calls, any member and any call: `test.only(…)`,
 *  `test.skip(…)`, `test.skipIf(x)(…)`, `test.each(x)(…)` and a modifier Bun adds later. It is
 *  reached from the bare name, as `bun test` declares each as a global, and from each name a file
 *  binds one to: an export of `bun:test` under the name an import or a destructuring of an
 *  `import()` or a `require` gives it (`test as row`), a member of a name bound to the module
 *  (`bun.test`), and a `const` bound to any of those, followed through the scopes around it as far
 *  as `constSteps` names (`const only = test.only`).
 *
 *  An item is a row whose call carries a timeout: an options object holding `timeout` before its
 *  body, written there or the value of a `const` named there, or a third argument after its body
 *  that is no function and no options object without `timeout` (`test(title, fn, 90_000)`,
 *  `test(title, { timeout }, fn)`, `test(title, options, fn)`, `test.each(rows)(title, fn, ms)`,
 *  `it.skipIf(c)(title, fn, ms)`); its content is the row's titles, as `titlesOf` gives them for
 *  a test it reads, else the describes' titles and then the row's own. And an item is each call of
 *  `rowLimit` (bare, of a module, or under the name an import gives it) that does not stand in
 *  such a row's timeout, so a row whose timeout is a `rowLimit` call is one item; its content is
 *  the call's text. A hook's timeout (`beforeAll(fn, 5000)`) is none. The rule reads every code
 *  file of web/src and those under e2e/__tests__, its fixtures included.
 */

import * as ts from "typescript";

import { e2eTestsPrefix, webSrcPrefix } from "../files";
import {
  constValue,
  forEachNode,
  importOf,
  isCodeFile,
  isFunction,
  isTestCall,
  literalText,
  oneLine,
  parseCode,
  perFile,
  type Rule,
  resolveConst,
  titlesOf,
  withoutWrappers,
} from "../rule";

/** The export names a row is declared by: `bun:test`'s one function under `test` and `it`, and its
 *  skipped twin under `xtest` and `xit`. */
const rowNames = new Set(["test", "it", "xtest", "xit"]);
const testModule = "bun:test";
/** How many `const` names deep a callee or an options argument is followed. */
const constSteps = 8;

/** Whether a callee is reached from a row name through members and calls, as the head comment
 *  says: walked down to its root, a call to its own callee and a member to its object, and past
 *  each `const` that names it. */
function reachesRow(callee: ts.Expression): boolean {
  let at = withoutWrappers(callee);
  let steps = constSteps;
  for (;;) {
    if (ts.isIdentifier(at) && rowNames.has(at.text)) return true;
    const imported = importOf(at);
    if (imported !== undefined) {
      return imported.module === testModule && rowNames.has(imported.name);
    }
    if (ts.isPropertyAccessExpression(at) || ts.isCallExpression(at)) {
      at = withoutWrappers(at.expression);
      continue;
    }
    const value = ts.isIdentifier(at) && steps > 0 ? constValue(at) : undefined;
    if (value === undefined) return false;
    at = withoutWrappers(value);
    steps -= 1;
  }
}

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

/** The argument that carries a row's timeout, where its call carries one: options before its body
 *  that hold `timeout`, written there or the value of a `const` named there, or a third argument
 *  after its body that is no function and no options object without `timeout`. */
function timeoutOf(row: ts.CallExpression): ts.Expression | undefined {
  const [, second, third] = row.arguments;
  const options = second === undefined ? undefined : resolveConst(second, constSteps);
  if (options !== undefined && ts.isObjectLiteralExpression(options)) {
    return holdsTimeout(options) ? second : undefined;
  }
  if (third === undefined) return undefined;
  const at = withoutWrappers(third);
  if (isFunction(at)) return undefined;
  return !ts.isObjectLiteralExpression(at) || holdsTimeout(at) ? third : undefined;
}

/** A row's titles. `titlesOf` names a test that `isTestCall` reads; for another row (a body that
 *  is a name, or a callee reached through a name the file binds), it gives the describes' titles,
 *  and the row's own title goes after them. */
function rowTitles(row: ts.CallExpression, source: ts.SourceFile): string {
  const titles = titlesOf(row);
  if (isTestCall(row) && titles !== undefined) return titles;
  const [title] = row.arguments;
  const own = title === undefined ? "" : (literalText(title) ?? title.getText(source));
  return oneLine(titles === undefined ? own : `${titles} > ${own}`);
}

export const rule: Rule = {
  id: "row-guard",
  summary: "a row's own timeout, by its titles, or a rowLimit call outside one, by its text",
  reads: ["web-code", "e2e"],
  counts: false,
  find: perFile((file) => {
    if (!isCodeFile(file.path)) return [];
    if (!file.path.startsWith(webSrcPrefix) && !file.path.startsWith(e2eTestsPrefix)) return [];
    const source = parseCode(file);
    const names = rowLimitNames(source);
    const timeouts = new Set<ts.Node>();
    const guards: string[] = [];
    forEachNode(source, (node) => {
      if (!ts.isCallExpression(node)) return;
      const [title] = node.arguments;
      if (title !== undefined && !isFunction(title) && reachesRow(node.expression)) {
        const timeout = timeoutOf(node);
        if (timeout === undefined) return;
        timeouts.add(timeout);
        guards.push(rowTitles(node, source));
        return;
      }
      const callee = node.expression;
      const isRowLimit = ts.isIdentifier(callee)
        ? names.has(callee.text)
        : ts.isPropertyAccessExpression(callee) && callee.name.text === "rowLimit";
      if (!isRowLimit) return;
      // The walk reaches a row before its arguments, so its timeout is in `timeouts` by now.
      for (let at: ts.Node | undefined = node; at !== undefined; at = at.parent) {
        if (timeouts.has(at)) return;
      }
      guards.push(oneLine(node.getText(source)));
    });
    return guards;
  }),
};
