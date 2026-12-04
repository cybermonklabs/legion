/** Job: bun test passes a web test whose every expect asks only whether a mock was called, so
 *  this rule names each such test, which checks no behaviour a user of the page sees.
 *
 *  An item is a test (`test`, `it` and their modifiers, `.each(rows)` included) that holds at
 *  least one `expect`, each of whose chains ends in a mock-call matcher (`toHaveBeenCalled`,
 *  `toHaveBeenCalledWith`, `toHaveReturned` and the rest below), with or without `.not`,
 *  `.resolves` or `.rejects` before it. An `expect.soft(…)` is an `expect` as `expect(…)` is, so
 *  a soft expect that ends in a mock-call matcher is one of them and one that ends in any other
 *  matcher keeps the test from being an item. The `expect` calls counted are those of the test's
 *  own body, the callbacks in it (`waitFor`) included, and none of a test nested in it or of a
 *  helper it calls. Its content is the test's titles (`titlesOf`).
 */

import * as ts from "typescript";

import {
  chainModifiers,
  forEachNodeOfTest,
  isCodeFile,
  parseCode,
  perFile,
  type Rule,
  testCalls,
  titlesOf,
} from "../rule";

const mockMatchers = new Set([
  "toHaveBeenCalled",
  "toHaveBeenCalledTimes",
  "toHaveBeenCalledWith",
  "toHaveBeenLastCalledWith",
  "toHaveBeenNthCalledWith",
  "toHaveBeenCalledOnce",
  "toBeCalled",
  "toBeCalledWith",
  "toBeCalledTimes",
  "toHaveReturned",
  "toHaveReturnedTimes",
  "toHaveReturnedWith",
  "toHaveLastReturnedWith",
  "toHaveNthReturnedWith",
]);

/** Whether a call is an `expect`: `expect(…)` or `expect.soft(…)`. */
function isExpect(call: ts.CallExpression): boolean {
  const callee = call.expression;
  if (ts.isIdentifier(callee)) return callee.text === "expect";
  return (
    ts.isPropertyAccessExpression(callee) &&
    callee.name.text === "soft" &&
    ts.isIdentifier(callee.expression) &&
    callee.expression.text === "expect"
  );
}

/** Whether an `expect(…)` call's chain ends in a call of a mock-call matcher. */
function endsInMockMatcher(expectCall: ts.CallExpression): boolean {
  let chain: ts.Node = expectCall;
  while (ts.isPropertyAccessExpression(chain.parent) && chain.parent.expression === chain) {
    const access = chain.parent;
    if (!chainModifiers.has(access.name.text)) {
      return (
        mockMatchers.has(access.name.text) &&
        ts.isCallExpression(access.parent) &&
        access.parent.expression === access
      );
    }
    chain = access;
  }
  return false;
}

export const rule: Rule = {
  id: "mock-only",
  summary: "a web test each of whose expect calls ends in a mock-call matcher, by its titles",
  reads: ["web-tests"],
  counts: false,
  find: perFile((file) => {
    if (!isCodeFile(file.path)) return [];
    const items: string[] = [];
    for (const test of testCalls(parseCode(file))) {
      const expects: ts.CallExpression[] = [];
      forEachNodeOfTest(test, (node) => {
        if (ts.isCallExpression(node) && isExpect(node)) expects.push(node);
      });
      if (expects.length > 0 && expects.every(endsInMockMatcher)) {
        items.push(titlesOf(test) ?? "");
      }
    }
    return items;
  }),
};
