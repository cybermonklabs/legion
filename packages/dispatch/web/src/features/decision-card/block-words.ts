import { loadedEngine } from "../refs/engine-state";
import type { MarkdownEngine } from "../refs/markdown-engine";
import { syntaxRoot } from "../refs/syntax-tree";

/**
 * The words of the name the batched reference read gives a target (`ReferenceTarget.name`).
 * The read names a document's block by its stored excerpt, which is the block's source: a typed
 * block is a directive, so its excerpt opens on the directive's line - its type and its
 * attributes - and, where the excerpt holds the whole block, ends on its closing fence. Both are
 * markup and no word of the block (R21), so they are left out: what is kept is the block's
 * content as the excerpt writes it, from its first line to its last, as the one parser (`engine`)
 * reads where the directive and its content stand. Any other name is left as the read gives it,
 * and so is every name until the engine has loaded: the page names a target by it
 * (`issue-page/target-naming.ts`, whose hosts draw again once it loads), and a card's statement
 * line reads it (`useStatementExcerpts`).
 */
export function blockWords(
  name: string,
  engine: MarkdownEngine | undefined = loadedEngine()
): string {
  const tree = engine?.syntax(name);
  const block = tree === undefined ? undefined : syntaxRoot(tree).children?.[0];
  if (block?.type !== "containerDirective" || block.position?.start.offset !== 0) return name;
  const content = block.children ?? [];
  const first = content[0]?.position?.start;
  const end = content.at(-1)?.position?.end.offset;
  if (first?.offset === undefined || end === undefined) return "";
  // From the start of the content's first line, so an indented first line keeps its indent.
  return name.slice(first.offset - (first.column - 1), end).trim();
}
