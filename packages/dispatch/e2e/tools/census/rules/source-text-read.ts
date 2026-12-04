/** Job: bun test passes a test that reads a TypeScript file as text to learn what the code does,
 *  so this rule names each such read that its writer has not declared a check of how source is
 *  written.
 *
 *  An item is a call of `readFileSync`, `readFile` or `Bun.file` whose first argument is a path
 *  that ends in a string or template literal ending in `.ts`, `.tsx`, `.mts` or `.cts`: the literal
 *  itself; the last argument of `join` or `resolve`; the first of `fileURLToPath`, `new URL` or
 *  `pathToFileURL`; the right side of a `+`; a template's text after its last `${}` (or, where
 *  that is empty, the last `${}`); either branch of a `?:`; or any of these through the `const`
 *  the name of the path binds in the file, followed as far as the consts go. Its content is the
 *  call's text. A comment or a string that names such a read is no call; a path of another kind
 *  (`package.json`, a `.json` fixture) is none, and so is a path the file does not build of
 *  literals (a parameter, a loop's variable, a property, a call of a function of its own).
 *
 *  A test that checks how source is written, and not what the code does, declares it on the line
 *  directly above the read: a comment that starts `census: checks how source is written:` and
 *  whose words after that, by `reasonWords` of `e2e/reason-comments.ts`, number at least
 *  `minimumReasonWords`. Such a read is none. The comment is read as `reasonEndingAbove` reads a
 *  reason: the unbroken run of comments that ends on the line above the call's first line, so a
 *  read that stands inside a longer statement takes its comment on the line above its own.
 */

import * as ts from "typescript";

import { minimumReasonWords, reasonEndingAbove, reasonWords } from "../../../reason-comments";
import {
  calleeName,
  constValue,
  forEachNode,
  isCodeFile,
  literalText,
  oneLine,
  parseCode,
  perFile,
  type Rule,
  withoutWrappers,
} from "../rule";

const declaration = "census: checks how source is written:";
const sourceEndings = [".ts", ".tsx", ".mts", ".cts"];
/** The calls whose path ends in their last argument, and those whose path is their first. */
const pathJoins = new Set(["join", "resolve"]);
const pathWrappers = new Set(["fileURLToPath", "URL", "pathToFileURL"]);

/** Whether a call reads a file: `readFileSync`, `readFile` (bare or of a module) or `Bun.file`. */
function isRead(call: ts.CallExpression): boolean {
  const callee = call.expression;
  if (ts.isIdentifier(callee)) return callee.text === "readFileSync" || callee.text === "readFile";
  if (!ts.isPropertyAccessExpression(callee)) return false;
  const name = callee.name.text;
  if (name === "readFileSync" || name === "readFile") return true;
  return name === "file" && ts.isIdentifier(callee.expression) && callee.expression.text === "Bun";
}

/** The literal texts a path can end in, as its expression builds it of literals; none where a
 *  part of the path comes from something the file does not write as a literal. */
function pathEnds(expression: ts.Expression, followed: Set<ts.Expression>): string[] {
  const at = withoutWrappers(expression);
  const text = literalText(at);
  if (text !== undefined) return [text];
  if (ts.isTemplateExpression(at)) {
    const last = at.templateSpans.at(-1);
    if (last === undefined) return [];
    return last.literal.text === "" ? pathEnds(last.expression, followed) : [last.literal.text];
  }
  if (ts.isBinaryExpression(at) && at.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    return pathEnds(at.right, followed);
  }
  if (ts.isConditionalExpression(at)) {
    return [...pathEnds(at.whenTrue, followed), ...pathEnds(at.whenFalse, followed)];
  }
  if (ts.isCallExpression(at) || ts.isNewExpression(at)) {
    const name = calleeName(at) ?? "";
    const part = pathJoins.has(name)
      ? at.arguments?.at(-1)
      : pathWrappers.has(name)
        ? at.arguments?.[0]
        : undefined;
    return part === undefined ? [] : pathEnds(part, followed);
  }
  if (!ts.isIdentifier(at)) return [];
  const value = constValue(at);
  if (value === undefined || followed.has(value)) return [];
  followed.add(value);
  return pathEnds(value, followed);
}

function namesSource(path: ts.Expression): boolean {
  return pathEnds(path, new Set()).some((end) =>
    sourceEndings.some((ending) => end.endsWith(ending))
  );
}

/** Whether the comment directly above the read declares that its test checks how source is
 *  written, in at least `minimumReasonWords` words after the declaration. */
function isDeclared(call: ts.CallExpression, source: ts.SourceFile): boolean {
  const lineOf = (node: ts.Node): number =>
    source.getLineAndCharacterOfPosition(node.getStart(source)).line;
  const line = lineOf(call);
  // The comment above the call's line is the leading trivia of the outermost node that starts on
  // that line: `const text = readFileSync(…)` carries it on its statement, not on the call.
  let first: ts.Node = call;
  while (!ts.isSourceFile(first.parent) && lineOf(first.parent) === line) first = first.parent;
  const ranges = ts.getLeadingCommentRanges(source.getFullText(), first.getFullStart()) ?? [];
  const reason = reasonEndingAbove(source, ranges, line);
  return (
    reason.startsWith(declaration) &&
    reasonWords(reason.slice(declaration.length)).length >= minimumReasonWords
  );
}

export const rule: Rule = {
  id: "source-text-read",
  summary: "a read of a .ts, .tsx, .mts or .cts file as text in a test, by the read's text",
  reads: ["web-tests", "web-support", "e2e", "proof-editor-tests"],
  counts: false,
  find: perFile((file) => {
    if (!isCodeFile(file.path)) return [];
    const source = parseCode(file);
    const reads: string[] = [];
    forEachNode(source, (node) => {
      if (!ts.isCallExpression(node) || !isRead(node)) return;
      const [path] = node.arguments;
      if (path === undefined || !namesSource(path)) return;
      if (!isDeclared(node, source)) reads.push(oneLine(node.getText(source)));
    });
    return reads;
  }),
};
