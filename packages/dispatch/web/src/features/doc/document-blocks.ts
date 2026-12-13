import type { MarkdownEngine } from "../refs/markdown-engine";
import { type SyntaxNode, syntaxRoot } from "../refs/syntax-tree";

/**
 * The blocks of a document as the one parser reads them (`MarkdownEngine.syntax`), with the
 * document's policies, as the server reads a stored version: where each top-level block runs, what
 * kind it is, and which decision blocks it holds. The change view's split (`splitBlocks`) and the
 * cut of decision blocks (`decision-blocks.ts`) both read these, so they see the same blocks: a
 * decision block written as an example inside a code fence is code, a colon run nested in a
 * decision block does not end it, and a block nothing closes is no block of its own.
 */

/** A syntax node a directive is, with the name mdast gives it. */
interface DirectiveNode extends SyntaxNode {
  readonly name?: string;
}

/** Whether `node` is a decision block: a container directive named `ask`. */
export function isDecisionBlock(node: SyntaxNode): boolean {
  return node.type === "containerDirective" && (node as DirectiveNode).name === "ask";
}

/** Whether the directive `node` was closed: its closing fence is a line after its content, so
 *  it ends on a later line than its content does, past that line's first column. One nothing
 *  closes runs to the end of its container: where its content ends, or at the start of the line
 *  after the text's last line break. */
export function closedDirective(node: SyntaxNode): boolean {
  const end = node.position?.end;
  const start = node.position?.start.line;
  const last = node.children?.at(-1)?.position?.end.line ?? start;
  return end !== undefined && last !== undefined && end.line > last && end.column > 1;
}

/** The text's lines, without the line breaks between them: the line of index `n` is mdast's line
 *  `n + 1`. A text that ends in a line break holds no line after it. */
export function textLines(markdown: string): string[] {
  const endsWithNewline = markdown.endsWith("\n");
  return (endsWithNewline ? markdown.slice(0, -1) : markdown).split("\n");
}

/** What a reader sees a block as. `other` is a quote, a callout, a thematic break or raw HTML. */
export type BlockKind = "heading" | "paragraph" | "list" | "table" | "code" | "ask" | "other";

/** One unit a reader sees, its `source` the block's own lines exactly as they stand. */
export interface DocumentBlock {
  source: string;
  kind: BlockKind;
}

/** The kind of block `node`, a top-level node of the syntax tree, is. */
function kindOf(node: SyntaxNode): BlockKind {
  switch (node.type) {
    case "heading":
    case "paragraph":
    case "list":
    case "table":
    case "code":
      return node.type;
    default:
      return isDecisionBlock(node) && closedDirective(node) ? "ask" : "other";
  }
}

/**
 * `markdown` cut into the units a reader sees, as `engine` reads them: a heading, a paragraph, a
 * whole list, a whole table, a code block, a decision block, or another block (`BlockKind`), each
 * a top-level block of the syntax tree. A fenced code block and a decision block are kept whole
 * whatever they hold - an `:::ask` example written inside a code fence is code, and a nested
 * colon run inside a decision block does not end it.
 *
 * A block's `source` is its own lines, exactly as they stand, and the blank lines between two
 * blocks belong to neither: joining every `source` with the one blank line the renderer writes
 * between blocks (`\n\n`) gives a stored version back. The lines a refused directive is drawn
 * as stand at no position the parse recorded, so each run of such lines between two blocks is
 * one `other` block of its own, and no line is lost. None where the parser refuses the text.
 */
export function splitBlocks(engine: MarkdownEngine, markdown: string): DocumentBlock[] {
  const tree = engine.syntax(markdown);
  if (tree === undefined) return [];
  const lines = textLines(markdown);
  const blocks: DocumentBlock[] = [];
  let next = 0;
  /** The lines from `next` up to `to` that no block holds, as one block, less their blank ends. */
  const leftOver = (to: number) => {
    const left = lines.slice(next, to);
    while (left.length > 0 && left[0]?.trim() === "") left.shift();
    while (left.length > 0 && left.at(-1)?.trim() === "") left.pop();
    if (left.length > 0) blocks.push({ kind: "other", source: left.join("\n") });
  };
  for (const node of syntaxRoot(tree).children ?? []) {
    const start = node.position?.start.line;
    const end = node.position?.end.line;
    if (start === undefined || end === undefined) continue;
    leftOver(start - 1);
    blocks.push({ kind: kindOf(node), source: lines.slice(start - 1, end).join("\n") });
    next = end;
  }
  leftOver(lines.length);
  return blocks;
}
