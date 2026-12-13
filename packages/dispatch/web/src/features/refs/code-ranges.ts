import { loadedEngine } from "./engine-state";
import type { MarkdownEngine } from "./markdown-engine";
import { type TextExtent, textSyntax, walkSyntax } from "./syntax-tree";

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
 *
 * A code block runs over whole lines, as the server's `text.ReadSyntax` places one: from the start
 * of the line its first character stands on, containers' markers included, to past the line
 * ending of its last line. A code span runs from its opening backticks through its closing ones.
 *
 * A whole text (`TextExtent.wholeText`) is read past the one U+FEFF, a byte order mark, it may
 * start with, as the browser's reader and the server read one, so a fence, an indented line or a
 * container's marker on the line behind the mark opens what it opens at the text's start, and no
 * range holds the mark. A piece keeps a U+FEFF it starts with as its first character, so a line
 * behind it opens nothing there (`textSyntax`). Each range is an offset into `text` as given.
 */
export function codeRanges(
  text: string,
  extent: TextExtent = {},
  engine: MarkdownEngine | undefined = loadedEngine()
): CodeRange[] {
  const syntax = engine === undefined ? undefined : textSyntax(engine, text, extent);
  if (syntax === undefined) return [];
  const { root, shift, source } = syntax;
  const ranges: CodeRange[] = [];
  walkSyntax(root, (node) => {
    if (node.type !== "code" && node.type !== "inlineCode") return true;
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start !== undefined && end !== undefined) {
      ranges.push(
        node.type === "code"
          ? {
              block: true,
              end: lineEndOf(source, end) + shift,
              start: lineStartOf(source, start) + shift,
            }
          : { block: false, end: end + shift, start: start + shift }
      );
    }
    return false;
  });
  return ranges;
}

/** The start of the line `offset` stands on: past the last line ending before it. */
function lineStartOf(text: string, offset: number): number {
  let at = offset;
  while (at > 0 && text.charAt(at - 1) !== "\n" && text.charAt(at - 1) !== "\r") at -= 1;
  return at;
}

/** Past the line ending right at `offset`, where one is, a CR LF counting as one, and `offset`
 *  itself where none is. */
function lineEndOf(text: string, offset: number): number {
  if (text.charAt(offset) === "\n") return offset + 1;
  if (text.charAt(offset) === "\r")
    return text.charAt(offset + 1) === "\n" ? offset + 2 : offset + 1;
  return offset;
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
