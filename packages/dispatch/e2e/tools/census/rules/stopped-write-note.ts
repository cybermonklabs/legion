/** Job: bun test passes a test that builds its expected text with the product's own note of a
 *  stopped write, so this rule names each such call outside the note's own test.
 *
 *  An item is a call of the note, in a web test, a web test support file, a file of `e2e` or a
 *  proof-editor test: a call whose callee is named `stoppedWriteNote`, bare or as a member, or a
 *  call of the export `stoppedWriteNote` of the note's module under any local name or through a
 *  namespace (`importOf`), `import { stoppedWriteNote as noteOf }` making `noteOf(…)` a call of it.
 *  The note's module is one whose specifier, resolved from the file's own directory where it is
 *  relative, ends `writes/keyed-write`, with or without an extension. Its content is the call's
 *  text. A comment or a string that names the note, an import with no call, and a call of an
 *  export of that name from another module under another local name are none. The note's own
 *  test, `web/src/features/writes/keyed-write.test.ts`, is skipped by its exact path, so a file of
 *  the same name elsewhere is read.
 */

import { posix } from "node:path";
import * as ts from "typescript";

import {
  calleeName,
  forEachNode,
  importOf,
  isCodeFile,
  oneLine,
  parseCode,
  perFile,
  type Rule,
} from "../rule";

const notesOwnTest = "packages/dispatch/web/src/features/writes/keyed-write.test.ts";
const noteName = "stoppedWriteNote";
/** A path of the note's module: it ends `writes/keyed-write`, with or without an extension. */
const noteModule = /(?:^|\/)writes\/keyed-write(?:\.[cm]?[jt]sx?)?$/;

/** Whether a call calls the note: by its name, or as the export of its module the file imports. */
function callsNote(call: ts.CallExpression, path: string): boolean {
  if (calleeName(call) === noteName) return true;
  const imported = importOf(call.expression);
  if (imported === undefined || imported.name !== noteName) return false;
  const module = imported.module.startsWith(".")
    ? posix.join(posix.dirname(path), imported.module)
    : imported.module;
  return noteModule.test(module);
}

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
      if (ts.isCallExpression(node) && callsNote(node, file.path)) {
        calls.push(oneLine(node.getText(source)));
      }
    });
    return calls;
  }),
};
