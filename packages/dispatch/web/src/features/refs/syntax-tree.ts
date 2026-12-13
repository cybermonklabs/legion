import type { SyntaxFacts, SyntaxTree } from "@legion/proof-editor/headless";

import type { MarkdownEngine } from "./markdown-engine";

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

/** How much of a text a reader is handed, as the server tells a whole stored text from a piece
 *  cut from inside one. */
export interface TextExtent {
  /** Whether the text is a whole stored text read from its start - a document's markdown, a
   *  comment's or a message's body, a draft, a stored field - whose one leading U+FEFF the
   *  server's reader drops as a byte order mark. Absent or false, the text is a piece - a block of
   *  the editor, a run of rendered text nodes, a line - in which a leading U+FEFF is its first
   *  character, as the server reads it where the piece stands inside its whole text. */
  readonly wholeText?: boolean;
}

/** How many code units the one U+FEFF, a byte order mark, that `text` may start with takes: 1
 *  where `text` starts with it, which a reader of a whole text drops before its first line, and
 *  0 where it does not. A second mark after it is text, so it counts nothing here. */
export function leadingMarkLength(text: string): number {
  return text.charCodeAt(0) === 0xfeff ? 1 : 0;
}

/** `piece`, a text cut from inside a whole text, spelled so that a reader of a whole text reads
 *  it as the piece, as the server spells one: where it starts with U+FEFF, with one line feed
 *  before it. The engine reads every text it is handed as a whole text and drops a U+FEFF at its
 *  first character as a byte order mark, so a piece handed to it as it stands would lose a
 *  character the server reads as content: `\uFEFF# Why` would draw a heading where the server
 *  reads a paragraph, and a key right after the character would be drawn bare and linked where
 *  another block cites it. Behind the line feed, which opens no block, the character stands at no
 *  text's start, so the parse keeps it and the piece's first line still starts with it. A read of
 *  the spelling's references, as a whole text or a piece, finds what a read of the piece as a
 *  piece finds. */
export function pieceMarkdown(piece: string): string {
  return leadingMarkLength(piece) === 0 ? piece : `\n${piece}`;
}

/** A text's syntax tree as `textSyntax` reads it: its root, `source`, the text its offsets count
 *  into, and `shift`, what an offset into `source` adds to stand at the same character of the
 *  text read. */
export interface TextSyntax {
  readonly root: SyntaxNode;
  readonly source: string;
  readonly shift: number;
}

/**
 * The syntax tree `engine` reads `text` into, read as `extent` says. The engine reads every text
 * it is handed as a whole text: it drops one U+FEFF the text starts with before it counts the
 * offsets its tree names (micromark's preprocess). So a whole text is read as it stands, and where
 * it starts with the mark, `source` is the text past it and each offset is one short of its
 * character. A piece is read as `pieceMarkdown` spells it, so a U+FEFF it starts with is the first
 * line's first character, as the server reads it where the piece stands; `source` is then that
 * spelling, and each offset is one past its character. Undefined where the parser refuses the
 * text.
 */
export function textSyntax(
  engine: MarkdownEngine,
  text: string,
  { wholeText = false }: TextExtent = {}
): TextSyntax | undefined {
  const source = wholeText ? text.slice(leadingMarkLength(text)) : pieceMarkdown(text);
  const tree = engine.syntax(wholeText ? text : source);
  if (tree === undefined) return undefined;
  return { root: syntaxRoot(tree), shift: text.length - source.length, source };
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
