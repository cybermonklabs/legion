import ts from "typescript";

const number = (group: number) => `(?=([-+]?(?:\\d+\\.?\\d*|\\.\\d+)(?:[eE][-+]?\\d+)?))\\${group}`;
const PATH_DATA = new RegExp(
  `^\\s*[Mm]\\s*${number(1)}(?:\\s*,\\s*|\\s+|(?=[-+.]))${number(2)}[MmZzLlHhVvCcSsQqTtAaEe\\d\\s,.+-]*$`
);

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
