import * as ts from "typescript";

export function stripComments(source: string, fileName: string): string {
  const file = ts.createSourceFile(fileName, source, {
    jsDocParsingMode: ts.JSDocParsingMode.ParseNone,
    languageVersion: ts.ScriptTarget.Latest,
  });
  const trivia = ts.createScanner(ts.ScriptTarget.Latest, false);
  const comments: { pos: number; end: number }[] = [];
  const visit = (node: ts.Node): void => {
    if (!ts.isToken(node)) {
      for (const child of node.getChildren(file)) visit(child);
      return;
    }
    if (node.kind === ts.SyntaxKind.JsxText || node.kind === ts.SyntaxKind.JsxTextAllWhiteSpaces) {
      return;
    }
    trivia.setText(source, node.pos, node.getStart(file) - node.pos);
    for (let kind = trivia.scan(); kind !== ts.SyntaxKind.EndOfFileToken; kind = trivia.scan()) {
      if (
        kind === ts.SyntaxKind.SingleLineCommentTrivia ||
        kind === ts.SyntaxKind.MultiLineCommentTrivia
      ) {
        comments.push({ end: trivia.getTokenEnd(), pos: trivia.getTokenStart() });
      }
    }
  };
  visit(file);
  let stripped = "";
  let kept = 0;
  for (const { pos, end } of comments) {
    stripped += source.slice(kept, pos) + source.slice(pos, end).replace(/[^\n]/g, " ");
    kept = end;
  }
  return stripped + source.slice(kept);
}
