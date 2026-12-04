/** Job: bun test cannot count how many web tests replace the api module's calls with a spy, so
 *  this rule counts each such call in every web test and web test support file.
 *
 *  An item is a call whose callee is named `spyOn` (`spyOn(…)`, `vi.spyOn(…)`, `jest.spyOn(…)`)
 *  and whose first argument, past type assertions and parentheses, is the identifier `api`,
 *  wherever the call stands and however many lines it runs over. A spy named in a comment or a
 *  string is no call. The census keeps one count for each file, so `find` returns one item for
 *  each call and `items.ts` counts them by file.
 */

import * as ts from "typescript";

import {
  calleeName,
  forEachNode,
  isCodeFile,
  oneLine,
  parseCode,
  perFile,
  type Rule,
  withoutWrappers,
} from "../rule";

export const rule: Rule = {
  id: "spyon-api",
  summary: "the calls of a file whose callee is named spyOn and whose first argument is api",
  reads: ["web-tests", "web-support"],
  counts: true,
  find: perFile((file) => {
    if (!isCodeFile(file.path)) return [];
    const source = parseCode(file);
    const calls: string[] = [];
    forEachNode(source, (node) => {
      if (!ts.isCallExpression(node) || calleeName(node) !== "spyOn") return;
      const [first] = node.arguments;
      if (first === undefined) return;
      const target = withoutWrappers(first);
      if (ts.isIdentifier(target) && target.text === "api") {
        calls.push(oneLine(node.getText(source)));
      }
    });
    return calls;
  }),
};
