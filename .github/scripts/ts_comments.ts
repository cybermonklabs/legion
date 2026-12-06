// The comments of a TypeScript or JavaScript file as TypeScript's own parser finds them, for the
// two checks that read comments apart from code: .github/scripts/ci_citations_code.ts and
// .github/scripts/check-biome-tree-sleeps.ts.
//
// A scanner alone cannot tell a regular expression from a division, the `}` that resumes a
// template from one that closes a block, or JSX text from code: the parser rescans each of those
// from what it has already read. Every comment is trivia before some token, the end-of-file token
// included, so the comments are the comment ranges of each token's trivia, up to where that token
// starts: TypeScript calls the ones on the line of the token before trailing and the rest
// leading, and both are read. JSDoc nodes are skipped, as their text is the comment itself. So
// the text of a string, a template or a regular expression is never read as a comment.
import ts from "typescript";

/** Each comment of the parsed file, as its start and end, in the order of the file. `token`, where
 *  given, is called with each token the walk reaches, a JSDoc node's aside, so that a caller that
 *  reads the tokens too walks the file once. */
export function commentRanges(
  file: ts.SourceFile,
  token?: (node: ts.Node) => void
): [number, number][] {
  const text = file.text;
  // Comment start to comment end: one comment is read from the trivia of one token only, but the
  // trailing and the leading ranges of a token are read apart.
  const comments = new Map<number, number>();
  const visit = (node: ts.Node): void => {
    if (node.kind >= ts.SyntaxKind.FirstJSDocNode && node.kind <= ts.SyntaxKind.LastJSDocNode) {
      return;
    }
    const children = node.getChildren(file);
    if (children.length > 0) {
      for (const child of children) {
        visit(child);
      }
      return;
    }
    token?.(node);
    const start = node.getStart(file);
    const ranges = [
      ...(ts.getTrailingCommentRanges(text, node.pos) ?? []),
      ...(ts.getLeadingCommentRanges(text, node.pos) ?? []),
    ];
    for (const range of ranges) {
      if (range.end <= start) {
        comments.set(range.pos, range.end);
      }
    }
  };
  visit(file);
  return [...comments].sort((a, b) => a[0] - b[0]);
}
