/** Job: bun test passes a web test whose every expect asks only whether a mock was called, so
 *  this rule names each such test, which checks no behaviour a user of the page sees.
 *
 *  An item is a test (`test`, `it` and their modifiers, `.each(rows)` included) that holds at
 *  least one `expect`, each of which is a mock-call expect: its chain ends in a mock-call matcher
 *  (`toHaveBeenCalled`, `toHaveBeenCalledWith`, `toHaveReturned` and the rest below), with or
 *  without `.not`, `.resolves` or `.rejects` before it; or its subject, the argument of the
 *  `expect`, reads a mock's record (`.mock.calls`, `.mock.results`, `.mock.lastCall` or
 *  `.mock.instances`) anywhere in it, whatever its matcher (`expect(save.mock.calls).toEqual(…)`,
 *  `expect(search.mock.calls.map(…)).toEqual(…)`). An `expect` of what a mock returned, used as
 *  data, reads no record. An `expect.soft(…)` is an `expect` as `expect(…)` is, so a soft expect
 *  of either kind is one of them and one of any other kind keeps the test from being an item.
 *  The `expect` calls counted are those of the test's own body, the callbacks in it (`waitFor`)
 *  included, and none of a test nested in it or of a helper it calls. Its content is the test's
 *  titles (`titlesOf`).
 */

import * as ts from "typescript";

import {
  chainModifiers,
  forEachNodeOfTest,
  isCodeFile,
  parseCode,
  perFile,
  type Rule,
  someNode,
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

/** The members of a mock's `mock` that record its calls. */
const mockRecords = new Set(["calls", "results", "lastCall", "instances"]);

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

/** Whether an `expect(…)` call's subject reads a mock's record, as `save.mock.calls` does. */
function readsMockRecord(expectCall: ts.CallExpression): boolean {
  const [subject] = expectCall.arguments;
  return (
    subject !== undefined &&
    someNode(
      subject,
      (node) =>
        ts.isPropertyAccessExpression(node) &&
        mockRecords.has(node.name.text) &&
        ts.isPropertyAccessExpression(node.expression) &&
        node.expression.name.text === "mock"
    )
  );
}

export const rule: Rule = {
  id: "mock-only",
  summary:
    "a web test each of whose expect calls ends in a mock-call matcher or reads a mock's record, by its titles",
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
      const mockCallsOnly = expects.every(
        (call) => endsInMockMatcher(call) || readsMockRecord(call)
      );
      if (expects.length > 0 && mockCallsOnly) {
        items.push(titlesOf(test) ?? "");
      }
    }
    return items;
  }),
};
