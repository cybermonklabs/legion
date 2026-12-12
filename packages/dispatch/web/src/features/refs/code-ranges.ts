import { loadedEngine } from "./engine-state";
import type { MarkdownEngine } from "./markdown-engine";
import { syntaxRoot, walkSyntax } from "./syntax-tree";

/**
 * Where a text writes code, read from the one parser's syntax tree (`MarkdownEngine.syntax`),
 * which the server reads the same text with: a fenced code block from its opening fence through
 * its closing one, an indented code block, and a code span with its backticks. A draft sitting in
 * a textarea and the one reader of what a text cites (`text-references.ts`) ask here, since
 * neither has a document of the text to ask; a rendered body masks code by what the engine built
 * (`RefLink.tsx`).
 *
 * It reads the text as the server's display read of a document does: soft breaks as spaces, raw
 * HTML as written, and typed blocks read-only, so a fence line inside a block of HTML is the
 * HTML's text and no code, as a reader is shown it.
 */

/** A half-open range of a text, `[start, end)`, and whether it is a fenced or an indented code
 *  block rather than a code span, as the server's `text.CodeRange` marks it where it places the
 *  range, so a reader that wants one of the two tells them apart without working it out again. */
export interface CodeRange {
  readonly start: number;
  readonly end: number;
  readonly block: boolean;
}

/**
 * Every code context of `text`, in order and none inside another, read by `engine`; none where
 * no engine has loaded or the parser refuses the text, so a caller that must know where code
 * stands warms the engine before it asks (`warmMarkdownRenderer`). Read them with `isInCode`.
 */
export function codeRanges(
  text: string,
  engine: MarkdownEngine | undefined = loadedEngine()
): CodeRange[] {
  const tree = engine?.syntax(text);
  if (tree === undefined) return [];
  const ranges: CodeRange[] = [];
  walkSyntax(syntaxRoot(tree), (node) => {
    if (node.type !== "code" && node.type !== "inlineCode") return true;
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start !== undefined && end !== undefined) {
      ranges.push({ block: node.type === "code", end, start });
    }
    return false;
  });
  return ranges;
}

/** Whether the character at `offset` sits in one of `ranges`, which `codeRanges` wrote in order:
 *  the reference whose first character it is was written in a code context. A binary search, so
 *  a body of many spans costs a reference no more than a body of few. */
export function isInCode(ranges: readonly CodeRange[], offset: number): boolean {
  let low = 0;
  let high = ranges.length - 1;
  while (low <= high) {
    const middle = (low + high) >> 1;
    const range = ranges[middle];
    if (range.end <= offset) {
      low = middle + 1;
    } else if (range.start > offset) {
      high = middle - 1;
    } else {
      return true;
    }
  }
  return false;
}
