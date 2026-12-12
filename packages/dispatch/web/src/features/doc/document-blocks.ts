import { type MarkdownEngine, type SyntaxNode, syntaxRoot } from "../refs/markdown-engine";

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
 *  its last line is past the last line its content holds. One nothing closes runs to the end of
 *  its container, ending where its content does. */
export function closedDirective(node: SyntaxNode): boolean {
  const end = node.position?.end.line;
  const start = node.position?.start.line;
  const last = node.children?.at(-1)?.position?.end.line ?? start;
  return end !== undefined && last !== undefined && end > last;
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
 * between blocks (`\n\n`) gives a stored version back. None where the parser refuses the text.
 */
export function splitBlocks(engine: MarkdownEngine, markdown: string): DocumentBlock[] {
  const tree = engine.syntax(markdown);
  if (tree === undefined) return [];
  const lines = textLines(markdown);
  return (syntaxRoot(tree).children ?? []).flatMap((node) => {
    const start = node.position?.start.line;
    const end = node.position?.end.line;
    if (start === undefined || end === undefined) return [];
    return [{ kind: kindOf(node), source: lines.slice(start - 1, end).join("\n") }];
  });
}
