/** The measure of a reason comment, shared by the source scans of the browser suite that ask a
 *  writer to say, on the line above, why a line of code stands where it does; and the walk of the
 *  suite's files that a scan of the whole suite reads.
 *
 * It holds how many words a reason runs to (`minimumReasonWords`, `reasonWords`), how the
 * comments that end above a line are read as one reason (`reasonEndingAbove`, and
 * `reasonAboveCall` for a call), the half of a refusal that says a reason is too short
 * (`shortReason`), and which files of the `e2e` directory are the suite (`suiteFiles`).
 * `e2e/row-limits.ts` reads the reason above a wall-clock limit of `e2e/__tests__` by it, and
 * `e2e/zero-wait-probes.ts` the reason above a probe whose answer decides a path. Their tests,
 * `e2e/__tests__/row-limits.test.ts` and `e2e/__tests__/zero-wait-probes.test.ts`, import it too,
 * so a test holds a scan to the same constant the scan reads; and
 * `e2e/__tests__/fixtures/row-limits.fixture.ts` imports `minimumReasonWords` only as a name a
 * planted limit is stated by. Two rules of the test census import it as well:
 * `e2e/tools/census/rules/head-comment-job.ts` counts the words of a module's `Job:` line by it,
 * and `e2e/tools/census/rules/source-text-read.ts` reads the declaration above a read of source
 * by `reasonEndingAbove` and counts its words the same way. One module holds the measure, so the
 * suite holds one measure of a reason and not two.
 *
 * THE MEASURE. A line carries a reason when a comment ends on the line directly above it and runs
 * to at least `minimumReasonWords` words.
 *
 * - The line directly above, and nowhere else. A sentence further up the file, or beside the
 *   constant a number is named by, is a sentence the next reader of the line does not see; the
 *   scan reads the one line a writer cannot miss. A blank line between the comment and the line
 *   breaks it, since that comment belongs to whatever stands above the gap.
 * - A comment trailing the code on the same line does not count. One form, read one way, leaves
 *   room for a sentence rather than for the half a line that is left after the code.
 * - The word count is what a bare `// wait` runs into: it, `// settle`, `// give it a moment` and
 *   `// 300` are refused by the same measure, because none of them says what the line is for or
 *   why it is enough. Eight words is not a test of prose - no scan can judge that - it is the
 *   length at which a writer has to name something outside the line itself. A reason that passes
 *   it and still says nothing is a review's to catch, and a reason worth writing runs well past it.
 * - For a call, the line is the CALL's, not its statement's. A call on a later line of a bigger
 *   expression carries whatever stands above that line and nothing of the statement's own
 *   comment, so a call written where no reason can stand above it is refused until it is given a
 *   line.
 *
 * WHAT IS READ. `suiteFiles` lists every `.ts` file under the `e2e` directory except two sets.
 * `__tests__` holds this layer's own tests and the controls they plant, and a fixture there is
 * written to be refused. `harness-*.ts` is the run's starter: it launches the processes a run
 * needs and reaches their ports against deadlines it owns, answerable to no page, where a scan of
 * the suite reads what a row or a helper does to the product under test. What is left is the
 * specs and the helpers they import alike, since a row reaches a line of a helper as surely as a
 * line of its own spec.
 *
 * `suiteFiles` reads the file system and everything else here is pure over its arguments: no
 * environment, no network, no database and no server, so any process may call it.
 */

import * as ts from "typescript";

import { sourceFiles } from "../web/src/__tests__/source-files";

/** How many words a reason must run to. See THE MEASURE above for what this measure is for and
 *  what it cannot do. A word is a run of non-space characters holding a letter, so `// 300` is
 *  none. */
export const minimumReasonWords = 8;

/** The files `suiteFiles` never reads, as their directory or their name says: `node_modules`
 *  as Playwright's own default ignores it, `test-results` because that is the config's
 *  `outputDir` and holds traces and videos rather than source, `__tests__` because this layer's
 *  own tests and their planted controls are not the suite, and `harness-*.ts` for the reason
 *  WHAT IS READ gives - the run's starter is no row's and no helper's. */
const skippedDirectories = new Set(["__tests__", "node_modules", "test-results"]);
const skippedFile = /^harness-.*\.ts$/;

/** Every `.ts` file of the suite under `directory`, relative to it and sorted: the specs and the
 *  helpers they import alike, since a row reaches a line of either. */
export function suiteFiles(directory: string): string[] {
  return sourceFiles(directory, {
    directory: (name) => !skippedDirectories.has(name),
    file: (name) => name.endsWith(".ts") && !skippedFile.test(name),
  });
}

/** The statement a call stands in: the ancestor whose own parent holds a list of statements. A
 *  reason is written above that statement's first line, which is the call's own line whenever the
 *  call is a statement of its own and some earlier line otherwise. */
function statementOf(call: ts.CallExpression): ts.Node {
  let node: ts.Node = call;
  while (
    node.parent !== undefined &&
    !ts.isBlock(node.parent) &&
    !ts.isSourceFile(node.parent) &&
    !ts.isModuleBlock(node.parent) &&
    !ts.isCaseClause(node.parent) &&
    !ts.isDefaultClause(node.parent)
  ) {
    node = node.parent;
  }
  return node;
}

/** One comment's words, its markers taken off: `//`, `/*`, the `*` a block comment's later lines
 *  begin with, and the closing `*\/`. */
function commentText(source: string): string {
  return source
    .split("\n")
    .map((line) =>
      line
        .replace(/^\s*(\/\/+|\/\*+|\*+)/, "")
        .replace(/\*+\/\s*$/, "")
        .trim()
    )
    .join(" ")
    .trim();
}

/** The words of a reason: the runs of non-space characters that hold a letter, so a line that is
 *  only a number or an arrow counts for nothing. */
export function reasonWords(reason: string): string[] {
  return reason.split(/\s+/).filter((word) => /[A-Za-z]/.test(word));
}

/** The half of a refusal that says a reason is too short, where it is: what the reason says, how
 *  many words it runs to against `minimumReasonWords`, and that a line that short names `subject`
 *  rather than saying why it is `purpose`. Nothing where the reason runs long enough. It is
 *  exported because `e2e/row-limits.ts` and `e2e/zero-wait-probes.ts` refuse a short reason in
 *  these words. */
export function shortReason(reason: string, subject: string, purpose: string): string | undefined {
  const words = reasonWords(reason);
  if (words.length >= minimumReasonWords) return undefined;
  return (
    `under "${reason}", which is ${words.length} ` +
    `${words.length === 1 ? "word" : "words"} where the rule asks for ` +
    `${minimumReasonWords}: a line that short names ${subject} rather than saying why it is ` +
    purpose
  );
}

/** The reason the comments of `ranges` state above `line`: every comment of the unbroken run that
 *  ends on the line directly above it, read as one sentence. A run is unbroken when each comment
 *  ends on the line before the next one begins, so `//` lines written together are one reason and
 *  a blank line between them ends it. `ranges` are in the order they stand in the file. It is
 *  exported because `e2e/row-limits.ts` and `e2e/tools/census/rules/source-text-read.ts` read a
 *  reason by this measure. */
export function reasonEndingAbove(
  sourceFile: ts.SourceFile,
  ranges: readonly ts.CommentRange[],
  line: number
): string {
  const text = sourceFile.getFullText();
  const lineOf = (position: number): number =>
    sourceFile.getLineAndCharacterOfPosition(position).line;
  const reason: string[] = [];
  let endsOn = line - 1;
  for (let index = ranges.length - 1; index >= 0; index -= 1) {
    const range = ranges[index];
    if (lineOf(range.end - 1) !== endsOn) break;
    reason.unshift(commentText(text.slice(range.pos, range.end)));
    endsOn = lineOf(range.pos) - 1;
  }
  return reason.join(" ").trim();
}

/** The reason that stands above `call`: the comments before its statement, read by
 *  `reasonEndingAbove` against the line the call's first token stands on. It is exported because
 *  `e2e/zero-wait-probes.ts` reads a probe's reason by this measure. */
export function reasonAboveCall(call: ts.CallExpression): string {
  const sourceFile = call.getSourceFile();
  const line = sourceFile.getLineAndCharacterOfPosition(call.getStart(sourceFile)).line;
  const text = sourceFile.getFullText();
  const ranges = ts.getLeadingCommentRanges(text, statementOf(call).getFullStart()) ?? [];
  return reasonEndingAbove(sourceFile, ranges, line);
}
