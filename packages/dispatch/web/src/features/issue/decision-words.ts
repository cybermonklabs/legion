import { closedDirective } from "../doc/document-blocks";
import { loadedEngine } from "../refs/engine-state";
import type { MarkdownEngine } from "../refs/markdown-engine";
import { type SyntaxNode, syntaxRoot } from "../refs/syntax-tree";

/** A syntax node a directive is, with the name mdast gives it. */
interface DirectiveNode extends SyntaxNode {
  readonly name?: string;
}

/**
 * The markdown of a decision's own content: its words without the lines that open and close its
 * block. A decision's text reads as its one `decision` block, and where that block's content
 * stands is the one parser's reading of the text (`engine`): from the first line of the content
 * to the line of the closing fence, or to the end of the text where nothing closes it. A text
 * that is no such block is its own words already, and so is every text until the engine has
 * loaded; its callers draw again once it loads.
 */
export function ownWords(
  text: string,
  engine: MarkdownEngine | undefined = loadedEngine()
): string {
  const tree = engine?.syntax(text);
  const block: DirectiveNode | undefined =
    tree === undefined ? undefined : syntaxRoot(tree).children?.[0];
  if (
    block?.type !== "containerDirective" ||
    block.name !== "decision" ||
    block.position?.start.offset !== 0
  ) {
    return text;
  }
  const first = block.children?.[0]?.position?.start;
  const end = block.position.end;
  if (first?.offset === undefined || end.offset === undefined) return "";
  // From the start of the content's first line, to the start of the closing fence's line.
  const from = first.offset - (first.column - 1);
  return text.slice(from, closedDirective(block) ? end.offset - (end.column - 1) : undefined);
}
