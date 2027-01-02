/** The lines that mark a block in Markdown, which a one-line reading leaves out. Its own module
 *  so that a reader of one line does not load the whole row. */
const DIRECTIVE_LINE = /^[ \t]*:{3,}(?:[a-z_][^\n]*)?[ \t]*$\n?/gmu;

export function withoutDirectiveLines(text: string): string {
  return text.includes(":::") ? text.replace(DIRECTIVE_LINE, "") : text;
}
