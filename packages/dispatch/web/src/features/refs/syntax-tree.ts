import type { SyntaxFacts, SyntaxTree } from "@legion/proof-editor/headless";

/** A place in a text a syntax tree names: its line and column, from 1, and its UTF-16 offset. */
export interface SyntaxPoint {
  readonly line: number;
  readonly column: number;
  readonly offset?: number;
}

/** One node of a syntax tree the engine read (`MarkdownEngine.syntax`), as far as a reader of a
 *  fact of the syntax walks it: its mdast type, where it stands in the text, the facts the parse
 *  recorded beside it (`SyntaxFacts`), what it holds, and the fields of mdast's own that a
 *  reader asks: a code block's language, a list's order and an item's task box. A node the
 *  parse's plugins made carries no position. */
export interface SyntaxNode {
  readonly type: string;
  readonly position?: { readonly start: SyntaxPoint; readonly end: SyntaxPoint };
  readonly data?: SyntaxFacts;
  readonly children?: readonly SyntaxNode[];
  readonly lang?: string | null;
  readonly ordered?: boolean | null;
  readonly checked?: boolean | null;
}

/** The root of `tree` as `SyntaxNode` reads it. */
export function syntaxRoot(tree: SyntaxTree): SyntaxNode {
  return tree as unknown as SyntaxNode;
}

/** Calls `visit` on every node under `node`, in document order, each before what it holds;
 *  `visit` answering false skips what the node holds. */
export function walkSyntax(
  node: SyntaxNode,
  visit: (node: SyntaxNode) => boolean | undefined
): void {
  for (const child of node.children ?? []) {
    if (visit(child) !== false) walkSyntax(child, visit);
  }
}
