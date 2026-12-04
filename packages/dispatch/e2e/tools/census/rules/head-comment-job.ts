/** Job: a module of the harness can repeat what Playwright or bun test already does, and neither
 *  says so, so this rule names each module whose head comment does not state its own job.
 *
 *  The rule reads the code files and shell files under e2e/__tests__ (its fixtures included) and
 *  e2e/tools, and the browser reporters, `e2e/*-reporter.ts`. An item is such a file whose first
 *  comment, before any code, holds no line that starts `Job:` whose words to the end of its
 *  paragraph, `Job:` not counted, number at least `minimumReasonWords` by `reasonWords` (both of
 *  `e2e/reason-comments.ts`). A `#!` line, a `"use strict"` and blank lines may come before the
 *  comment; a comment after an import is no head comment; `//` lines (or `#` lines) on lines one
 *  after another are one comment, and a blank line of the comment ends a paragraph. Its content
 *  is the file's path.
 */

import * as ts from "typescript";

import { minimumReasonWords, reasonWords } from "../../../reason-comments";
import { type CensusFile, isCodeFile, isShellFile, parseCode, perFile, type Rule } from "../rule";

const e2eTests = "packages/dispatch/e2e/__tests__/";
const e2eTools = "packages/dispatch/e2e/tools/";
const reporter = /^packages\/dispatch\/e2e\/[^/]+-reporter\.ts$/;

/** The lines of a comment's text with its markers taken off: `/**`, `/*`, `//`, the `*` a block
 *  comment's later lines begin with, and the closing `*\/`. */
function commentLines(comment: string): string[] {
  return comment.split("\n").map((line) =>
    line
      .trim()
      .replace(/^(?:\/\*+|\/\/+|\*+(?!\/))/, "")
      .replace(/\*+\/$/, "")
      .trim()
  );
}

/** The first comment of a code file, before any code, as its lines; none where code comes first. */
function codeHead(file: CensusFile): string[] | undefined {
  const source = parseCode(file);
  let ranges = ts.getLeadingCommentRanges(file.text, 0) ?? [];
  const [first] = source.statements;
  if (
    ranges.length === 0 &&
    first !== undefined &&
    ts.isExpressionStatement(first) &&
    ts.isStringLiteral(first.expression) &&
    first.expression.text === "use strict"
  ) {
    ranges = ts.getLeadingCommentRanges(file.text, first.end) ?? [];
  }
  const [head, ...rest] = ranges;
  if (head === undefined) return undefined;
  const lineOf = (position: number): number => source.getLineAndCharacterOfPosition(position).line;
  const comment = [head];
  // `//` lines one after another are one comment.
  for (const range of head.kind === ts.SyntaxKind.SingleLineCommentTrivia ? rest : []) {
    const last = comment.at(-1) ?? head;
    if (range.kind !== ts.SyntaxKind.SingleLineCommentTrivia) break;
    if (lineOf(range.pos) !== lineOf(last.pos) + 1) break;
    comment.push(range);
  }
  return comment.flatMap((range) => commentLines(file.text.slice(range.pos, range.end)));
}

/** The first comment of a shell file, after its `#!` line and blank lines, as its lines. */
function shellHead(text: string): string[] | undefined {
  const lines = text.split("\n");
  let at = lines[0]?.startsWith("#!") ? 1 : 0;
  while (at < lines.length && lines[at]?.trim() === "") at += 1;
  const comment: string[] = [];
  for (; at < lines.length; at += 1) {
    const line = lines[at]?.trim() ?? "";
    if (!line.startsWith("#")) break;
    comment.push(line.replace(/^#+/, "").trim());
  }
  return comment.length === 0 ? undefined : comment;
}

/** Whether a comment's lines hold a line that starts `Job:` whose paragraph runs long enough. */
function statesJob(lines: readonly string[]): boolean {
  return lines.some((line, index) => {
    if (!line.startsWith("Job:")) return false;
    const paragraph = [line.slice("Job:".length)];
    for (const next of lines.slice(index + 1)) {
      if (next === "") break;
      paragraph.push(next);
    }
    return reasonWords(paragraph.join(" ")).length >= minimumReasonWords;
  });
}

export const rule: Rule = {
  id: "head-comment-job",
  summary: "a harness module whose head comment states no job of its own, by its path",
  reads: ["e2e", "shell"],
  counts: false,
  find: perFile((file) => {
    const inSet =
      reporter.test(file.path) ||
      ((file.path.startsWith(e2eTests) || file.path.startsWith(e2eTools)) &&
        (isCodeFile(file.path) || isShellFile(file.path)));
    if (!inSet) return [];
    const head = isShellFile(file.path) ? shellHead(file.text) : codeHead(file);
    return head !== undefined && statesJob(head) ? [] : [file.path];
  }),
};
