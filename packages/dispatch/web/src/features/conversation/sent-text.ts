/** Columns of indent before a line's first character that is neither a space nor a tab, a tab
 *  reaching the next multiple of four, as CommonMark counts them. */
function indentColumns(line: string): number {
  let columns = 0;
  for (const char of line) {
    if (char === " ") columns += 1;
    else if (char === "\t") columns += 4 - (columns % 4);
    else break;
  }
  return columns;
}

/** `text` as a box sends it, without the whitespace Markdown ignores: the blank lines before its
 *  first words, the whitespace after its last, and an indent of fewer than four columns before
 *  its first words. An indent of four columns or more, a tab's among them, stays, because it makes
 *  the first line indented code. */
export function sentText(text: string): string {
  const trimmed = text.trimEnd();
  const words = trimmed.length - trimmed.trimStart().length;
  const line = trimmed.lastIndexOf("\n", words - 1) + 1;
  return indentColumns(trimmed.slice(line, words)) >= 4
    ? trimmed.slice(line)
    : trimmed.slice(words);
}
