import { BLANK_LINE, closingFenceAfter, codeFenceEnd } from "../../lib/document-blocks";

export function cutDecisionBlocks(markdown: string): string {
  const endsWithNewline = markdown.endsWith("\n");
  const lines = (endsWithNewline ? markdown.slice(0, -1) : markdown).split("\n");
  const kept: string[] = [];
  let i = 0;
  while (i < lines.length) {
    const codeEnd = codeFenceEnd(lines, i);
    if (codeEnd !== undefined) {
      kept.push(...lines.slice(i, codeEnd + 1));
      i = codeEnd + 1;
      continue;
    }
    const end = closingFenceAfter(lines, i);
    if (end === undefined) {
      kept.push(lines[i]);
      i += 1;
      continue;
    }
    const next = end + 1;
    if (next < lines.length) {
      i = BLANK_LINE.test(lines[next]) ? next + 1 : next;
      continue;
    }
    if (kept.length > 0 && BLANK_LINE.test(kept[kept.length - 1])) kept.pop();
    i = next;
  }
  const cut = kept.join("\n");
  return endsWithNewline && cut !== "" ? `${cut}\n` : cut;
}
