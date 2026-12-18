import ts from "typescript";

/** A path number in capture group `group`, read whole: the lookahead and the backreference keep
 *  `-1.5` from splitting into `-1` and `.5`. */
const number = (group: number) => `(?=([-+]?(?:\\d+\\.?\\d*|\\.\\d+)(?:[eE][-+]?\\d+)?))\\${group}`;
/** SVG path data, as a `d` attribute or a table of icon paths holds it: a moveto with its pair of
 *  numbers, then only path commands and numbers. A class string such as `m-5 h-10 z-50` or
 *  `m-1.5` has no pair after its `m`, so it is none. */
const PATH_DATA = new RegExp(
  `^\\s*[Mm]\\s*${number(1)}(?:\\s*,\\s*|\\s+|(?=[-+.]))${number(2)}[MmZzLlHhVvCcSsQqTtAaEe\\d\\s,.+-]*$`
);

/** The ranges of a script's text that draw no class, sorted by start: its comments, and strings
 *  of SVG path data, whose commands (`h12`, `h-12`) read as class names. */
export function inertRanges(source: ts.SourceFile): [number, number][] {
  const text = source.text;
  const ranges = new Map<number, number>();
  const visit = (node: ts.Node) => {
    const at = node.getFullStart();
    for (const comment of [
      ...(ts.getLeadingCommentRanges(text, at) ?? []),
      ...(ts.getTrailingCommentRanges(text, at) ?? []),
    ]) {
      ranges.set(comment.pos, comment.end);
    }
    if (
      (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) &&
      PATH_DATA.test(node.text)
    ) {
      ranges.set(node.getStart(source), node.end);
    }
    for (const child of node.getChildren(source)) visit(child);
  };
  visit(source);
  return [...ranges].sort((a, b) => a[0] - b[0]);
}

/** Whether `position` lies in one of `ranges`, sorted by start and not overlapping. */
export function within(ranges: readonly (readonly [number, number])[], position: number): boolean {
  let low = 0;
  let high = ranges.length - 1;
  while (low <= high) {
    const middle = (low + high) >> 1;
    const [start, end] = ranges[middle] as readonly [number, number];
    if (position < start) high = middle - 1;
    else if (position >= end) low = middle + 1;
    else return true;
  }
  return false;
}
