/** Job: bun test passes a test that builds its expected text with the product's own note of a
 *  stopped write, so this rule names each such call outside the note's own test.
 *
 *  An item is a call whose callee is named `stoppedWriteNote`, in a web test, a web test support
 *  file, a file of `e2e` or a proof-editor test. Its content is the call's text. A comment or a
 *  string that names the note, and an import with no call, are none. The note's own test,
 *  `web/src/features/writes/keyed-write.test.ts`, is skipped by its exact path, so a file of the
 *  same name elsewhere is read.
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
} from "../rule";

const notesOwnTest = "packages/dispatch/web/src/features/writes/keyed-write.test.ts";

export const rule: Rule = {
  id: "stopped-write-note",
  summary: "a call of the product's stopped-write note in a test, by its text",
  reads: ["web-tests", "web-support", "e2e", "proof-editor-tests"],
  counts: false,
  find: perFile((file) => {
    if (file.path === notesOwnTest || !isCodeFile(file.path)) return [];
    const source = parseCode(file);
    const calls: string[] = [];
    forEachNode(source, (node) => {
      if (ts.isCallExpression(node) && calleeName(node) === "stoppedWriteNote") {
        calls.push(oneLine(node.getText(source)));
      }
    });
    return calls;
  }),
};
