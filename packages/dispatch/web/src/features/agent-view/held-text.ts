/**
 * The words of a Markdown text as a held turn draws them (`HeldTurn`): every word its formatted
 * body shows, line breaks kept, without the marks that format them. One pass over the text, line
 * by line, with no parse: a parse costs about 3.6 ms per KB, and a page of earlier turns lands
 * two hundred messages at once. A fenced block keeps its lines as written and loses its fences;
 * outside one, a line loses its heading, quote and list marks and a rule its line, a code span
 * its backticks, and emphasis, a link, a picture and an escape their marks. A comment draws none
 * of its words, over as many lines as it runs. A mark that opens nothing stays, as the formatted
 * body draws it.
 */
export function heldWords(markdown: string): string {
  const lines = markdown.split("\n");
  const kept: string[] = [];
  let fence: string | undefined;
  let comment = false;
  for (const whole of lines) {
    let line = whole;
    if (comment) {
      const end = line.indexOf(COMMENT_CLOSE);
      if (end < 0) {
        kept.push("");
        continue;
      }
      comment = false;
      line = line.slice(end + COMMENT_CLOSE.length);
    }
    const fenceMark = FENCE.exec(line)?.[1];
    if (fence !== undefined) {
      if (
        fenceMark !== undefined &&
        fenceMark[0] === fence[0] &&
        fenceMark.length >= fence.length
      ) {
        fence = undefined;
      } else {
        kept.push(line);
      }
      continue;
    }
    if (fenceMark !== undefined) {
      fence = fenceMark;
      continue;
    }
    const opened = line.lastIndexOf(COMMENT_OPEN);
    if (opened >= 0 && !line.includes(COMMENT_CLOSE, opened)) {
      comment = true;
      line = line.slice(0, opened);
    }
    kept.push(RULE.test(line) ? "" : inlineWords(blockWords(line)));
  }
  return kept.join("\n");
}

/** A fence's opening or closing line, its mark of three or more backticks or tildes. */
const FENCE = /^ {0,3}(`{3,}|~{3,})/;

/** A thematic break, or a setext heading's underline: no words of its own. */
const RULE = /^ {0,3}(?:([-*_])(?:[ \t]*\1){2,}|=+)[ \t]*$/;

const HEADING = /^ {0,3}#{1,6}(?:[ \t]+|$)/;
const HEADING_CLOSE = /[ \t]+#+[ \t]*$/;
const QUOTE = /^ {0,3}>[ \t]?/;
const BULLET = /^([ \t]*)[-*+](?:[ \t]+|$)(?:\[[ xX]\][ \t]+)?/;

/** `line` without the marks that make it a heading, a quote or an item of a list, its indent
 *  kept. */
function blockWords(line: string): string {
  let rest = line;
  while (QUOTE.test(rest)) rest = rest.replace(QUOTE, "");
  if (HEADING.test(rest)) return rest.replace(HEADING, "").replace(HEADING_CLOSE, "");
  return rest.replace(BULLET, "$1");
}

/** A code span: a run of backticks, the code, and a run of as many. */
const CODE_SPAN = /(`+)(.+?)\1(?!`)/g;

/** `line` with its code spans' code as written and the marks of the rest of it taken out. */
function inlineWords(line: string): string {
  let words = "";
  let from = 0;
  for (const span of line.matchAll(CODE_SPAN)) {
    words += proseWords(line.slice(from, span.index)) + span[2];
    from = span.index + span[0].length;
  }
  return words + proseWords(line.slice(from));
}

const COMMENT_OPEN = "<!--";
const COMMENT_CLOSE = "-->";
const COMMENT = /<!--.*?-->/g;
// Each mark below is one no backslash escapes; the escapes go last.
const PICTURE_OR_LINK = /(?<!\\)!?\[([^\]]*)\]\([^)\s]*(?:[ \t]+"[^"]*")?\)/g;
const AUTOLINK = /(?<!\\)<([a-z][a-z0-9+.-]*:[^\s<>]*)>/gi;
const STRONG = /(?<!\\)(\*\*|__)(?=\S)(.+?)(?<=[^\s\\])\1/g;
const EMPHASIS = /(?<!\\)\*(?=[^\s*])(.+?)(?<=[^\s*\\])\*/g;
const ESCAPE = /\\([!-/:-@[-`{-~])/g;

/** Prose without its marks. */
function proseWords(prose: string): string {
  return prose
    .replace(COMMENT, "")
    .replace(PICTURE_OR_LINK, "$1")
    .replace(AUTOLINK, "$1")
    .replace(STRONG, "$2")
    .replace(EMPHASIS, "$1")
    .replace(ESCAPE, "$1");
}
