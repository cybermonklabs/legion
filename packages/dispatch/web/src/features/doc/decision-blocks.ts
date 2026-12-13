import type { MarkdownEngine } from "../refs/markdown-engine";
import { syntaxRoot, walkSyntax } from "../refs/syntax-tree";
import { closedDirective, isDecisionBlock, textLines } from "./document-blocks";

/**
 * `markdown` with every decision block cut out, on lines, so two versions of a document that
 * differ only in their decision blocks - an answer recorded in a block's attributes, a block
 * added or removed - cut to the same text, and a diff of the two shows only what changed
 * outside them.
 *
 * Where each block stands is the one parser's reading of the text (`engine`, the document's
 * policies): a block runs over the lines from its opening fence through its closing fence,
 * wherever it stands - at the top level, inside a blockquote, a list item or another typed block
 * - and a typed block it holds goes with it. A block no later line closes is left as it is, and
 * a fenced code block is text whatever it spells. The one blank line after the closing fence goes
 * with it, or the one before the opening fence when the block ends the document, so the text
 * around it closes up as if the block had never been written; a line is blank where it holds
 * nothing but white space and the quote prefixes the parser read on it. Its fixtures are
 * `packages/contracts/fixtures/decision-blocks`, which the Go server's tests also read as text
 * `pmdoc.Render` writes back byte for byte. The split the change view reads (`splitBlocks`) reads
 * the same blocks. The text as it stands where the parser refuses it.
 */
export function cutDecisionBlocks(engine: MarkdownEngine, markdown: string): string {
  const tree = engine.syntax(markdown);
  if (tree === undefined) return markdown;
  const root = syntaxRoot(tree);
  const lines = textLines(markdown);
  // Each line's start, so a quote prefix the parser read is placed on its line.
  const starts: number[] = [];
  let offset = 0;
  for (const line of lines) {
    starts.push(offset);
    offset += line.length + 1;
  }
  const blank = (index: number): boolean => {
    const line = lines[index];
    if (line === undefined) return false;
    let rest = line;
    for (const prefix of [...(root.data?.quotePrefixes ?? [])].reverse()) {
      const at = prefix.start - (starts[index] ?? 0);
      if (at < 0 || at >= line.length) continue;
      rest = rest.slice(0, at) + rest.slice(prefix.end - (starts[index] ?? 0));
    }
    return rest.trim() === "";
  };
  const cut: { first: number; last: number }[] = [];
  walkSyntax(root, (node) => {
    if (!isDecisionBlock(node) || !closedDirective(node)) return true;
    const start = node.position?.start.line;
    const end = node.position?.end.line;
    if (start !== undefined && end !== undefined) cut.push({ first: start - 1, last: end - 1 });
    return false;
  });
  // The index of each line kept, in order.
  const kept: number[] = [];
  const keep = (from: number, to: number) => {
    for (let index = from; index < to; index += 1) kept.push(index);
  };
  let i = 0;
  for (const { first, last } of cut) {
    keep(i, first);
    const next = last + 1;
    if (next < lines.length) {
      i = blank(next) ? next + 1 : next;
      continue;
    }
    const before = kept.at(-1);
    if (before !== undefined && blank(before)) kept.pop();
    i = next;
  }
  keep(i, lines.length);
  const text = kept.map((index) => lines[index]).join("\n");
  return markdown.endsWith("\n") && text !== "" ? `${text}\n` : text;
}
