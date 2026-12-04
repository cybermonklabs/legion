/** Job: bun test and Playwright report a row that a source file's absence skips as skipped, not
 *  failed, so this rule names each test skipped on whether a source file exists.
 *
 *  An item is a `test.skip`, `it.skip` or `.skipIf` call whose condition, its first argument,
 *  holds an `existsSync` call whose argument holds a literal naming a `.ts` or `.tsx` path or
 *  `web/src`; directly, or through `const`s of the file, at most three names deep, as a gate set at
 *  the top of a spec and read in a row far below it is. Its content is the titles (`titlesOf`) of
 *  the test the call skips: the test whose body holds it, or the test or describe that a
 *  `.skipIf(…)` modifies. The `existsSync` is named as the file writes it, bare or as a member of
 *  any object, or as the export `existsSync` of `node:fs` or `fs` under any local name or through
 *  a namespace (`importOf`): `import { existsSync as holds }` makes `holds(…)` one, and a
 *  function of the file's own named `holds` is none. A skip on another path (a program's,
 *  `/usr/bin/zsh`) and an `existsSync` outside a skip are none.
 */

import * as ts from "typescript";

import {
  calleeName,
  forEachNode,
  importOf,
  isCodeFile,
  isDescribeCall,
  isTestCall,
  literalText,
  oneLine,
  parseCode,
  perFile,
  type Rule,
  resolveConst,
  someNode,
  titlesOf,
} from "../rule";

/** How many `const` names deep a condition, or the argument of its `existsSync`, is followed. */
const constSteps = 3;
const fsModules = new Set(["node:fs", "fs"]);

/** Whether an identifier stands where a value is read, so it may name a `const`: not the name
 *  after a dot, of a property in an object literal, or of a declaration. */
function isValueReference(identifier: ts.Identifier): boolean {
  const parent = identifier.parent;
  if (ts.isPropertyAccessExpression(parent)) return parent.expression === identifier;
  if (ts.isShorthandPropertyAssignment(parent)) return true;
  return !("name" in parent) || parent.name !== identifier;
}

/** Whether `root` holds a node `accepts` takes, among its own nodes or those of the value of a
 *  `const` a name in it binds (`resolveConst`), followed at most `constSteps` names deep. */
function holdsThroughConsts(root: ts.Node, accepts: (node: ts.Node) => boolean): boolean {
  const followed = new Set<ts.Expression>();
  const holds = (node: ts.Node, left: number): boolean =>
    someNode(node, (inner) => {
      if (accepts(inner)) return true;
      if (left <= 0 || !ts.isIdentifier(inner) || !isValueReference(inner)) return false;
      const value = resolveConst(inner, 1);
      if (value === inner || followed.has(value)) return false;
      followed.add(value);
      return holds(value, left - 1);
    });
  return holds(root, constSteps);
}

/** Whether a call is `test.skip(…)`, `it.skip(…)` or a `.skipIf(…)` of any receiver. */
function isSkip(call: ts.CallExpression): boolean {
  const callee = call.expression;
  if (!ts.isPropertyAccessExpression(callee)) return false;
  if (callee.name.text === "skipIf") return true;
  return (
    callee.name.text === "skip" &&
    ts.isIdentifier(callee.expression) &&
    (callee.expression.text === "test" || callee.expression.text === "it")
  );
}

/** Whether a literal names a source path: a `.ts` or `.tsx` file, or a path under `web/src`. */
function namesSourcePath(node: ts.Node): boolean {
  const texts = ts.isTemplateExpression(node)
    ? [node.head.text, ...node.templateSpans.map((span) => span.literal.text)]
    : [literalText(node)].filter((text) => text !== undefined);
  const end = texts.at(-1);
  return (
    texts.some((text) => text.includes("web/src")) ||
    (end !== undefined && (end.endsWith(".ts") || end.endsWith(".tsx")))
  );
}

/** Whether a call is of `existsSync`: by that name, or as the export of an fs module the file
 *  imports under any local name. */
function isExists(call: ts.CallExpression): boolean {
  if (calleeName(call) === "existsSync") return true;
  const imported = importOf(call.expression);
  return imported?.name === "existsSync" && fsModules.has(imported.module);
}

/** Whether a node is an `existsSync` call whose argument holds a literal naming a source path. */
function gatesOnSource(node: ts.Node): boolean {
  return (
    ts.isCallExpression(node) &&
    isExists(node) &&
    node.arguments.some((argument) => holdsThroughConsts(argument, namesSourcePath))
  );
}

export const rule: Rule = {
  id: "source-skip",
  summary: "a test skipped on whether a source file exists, by the skipped test's titles",
  reads: ["e2e", "web-tests", "web-support", "proof-editor-tests"],
  counts: false,
  find: perFile((file) => {
    if (!isCodeFile(file.path)) return [];
    const source = parseCode(file);
    const skips: string[] = [];
    forEachNode(source, (node) => {
      if (!ts.isCallExpression(node) || !isSkip(node)) return;
      const [condition] = node.arguments;
      if (condition === undefined || !holdsThroughConsts(condition, gatesOnSource)) return;
      // `test.skipIf(c)("title", fn)`: the skip is the callee of the test it modifies.
      const parent = node.parent;
      const skipped =
        ts.isCallExpression(parent) &&
        parent.expression === node &&
        (isTestCall(parent) || isDescribeCall(parent))
          ? parent
          : node;
      skips.push(titlesOf(skipped) ?? oneLine(node.getText(source)));
    });
    return skips;
  }),
};
