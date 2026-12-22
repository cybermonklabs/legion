/**
 * The newline key of a textarea in a list, as GitHub's and Slack's comment boxes act: it reads
 * only the caret's line and parses no Markdown; the text agrees with the document editor when it
 * is rendered, not on each key press.
 *
 * A list item line starts, after its indent and any quote markers `>`, with a list marker (`-`,
 * `*`, `+`, or one to nine digits and `.` or `)`) and then a space, a tab or the line's end. Its
 * list markers may be several, one item in another on the same line, and a task box after the
 * last of them counts with them. A thematic break (`- - -`, `* * *`) is no list item line.
 */

/** The newline key's edit, `text` for `start`..`end` of the box's text, and the caret it leaves. */
export interface NewlineEdit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
  readonly caret: number;
}

// CommonMark's tab stop, by which the columns of outer list markers are measured.
const TAB_STOP = 4;

// A quote marker stands after at most this many spaces; with more, CommonMark reads indented code.
const MOST_QUOTE_INDENT = 3;

// Sticky, so each reads at a place of the text and copies none of the line.
const LIST_MARKER = /(?:[-*+]|(\d{1,9})[.)])(?=[ \t\n]|$)/y;
const TASK_BOX = /\[[ xX]\](?=[ \t\n]|$)/y;

interface Marker {
  readonly start: number;
  readonly end: number;
  /** Where the spaces and tabs after the marker end. */
  readonly after: number;
  /** A numbered marker's digits. */
  readonly digits?: string;
}

interface Line {
  readonly start: number;
  readonly end: number;
  /** Where the line's quote markers end: each `>` after at most three spaces, with one space or
   *  tab after it. */
  readonly quoteEnd: number;
  /** Where the indent after the quote markers ends. */
  readonly indentEnd: number;
  /** None on a line that is no list item line. */
  readonly markers: readonly Marker[];
  readonly box?: { readonly start: number; readonly after: number };
  /** Where the words after the markers and the task box start: the line's end where it has none. */
  readonly words: number;
}

function isSpace(char: string | undefined): boolean {
  return char === " " || char === "\t";
}

function skipSpaces(text: string, at: number, end: number): number {
  let next = at;
  while (next < end && isSpace(text[next])) next++;
  return next;
}

/** Where on the line `from`..`end` a thematic break can start: the line ends with three or more of
 *  one of `-`, `*` and `_`, with only spaces and tabs among them, so a break starts at that
 *  character anywhere from the run's start, `first`, to the third of them from the end, `last`.
 *  Read once from the line's end, so a line of many markers costs one pass. */
function breakStarts(
  text: string,
  from: number,
  end: number
): { readonly char: string; readonly first: number; readonly last: number } | undefined {
  let at = end;
  while (at > from && isSpace(text[at - 1])) at--;
  const char = text[at - 1];
  if (char !== "-" && char !== "*" && char !== "_") return undefined;
  let count = 0;
  let last = -1;
  for (; at > from && (text[at - 1] === char || isSpace(text[at - 1])); at--) {
    if (text[at - 1] === char) {
      count++;
      if (count === 3) last = at - 1;
    }
  }
  return count < 3 ? undefined : { char, first: at, last };
}

/** The column at `to` of the line that starts at `from`. */
function column(text: string, from: number, to: number): number {
  let at = 0;
  for (let index = from; index < to; index++) {
    at = text[index] === "\t" ? at + TAB_STOP - (at % TAB_STOP) : at + 1;
  }
  return at;
}

function lineStart(text: string, offset: number): number {
  return text.lastIndexOf("\n", offset - 1) + 1;
}

function readLine(text: string, start: number): Line {
  const newline = text.indexOf("\n", start);
  const end = newline === -1 ? text.length : newline;
  let quoteEnd = start;
  for (;;) {
    let at = quoteEnd;
    while (at < quoteEnd + MOST_QUOTE_INDENT && text[at] === " ") at++;
    if (text[at] !== ">") break;
    quoteEnd = isSpace(text[at + 1]) ? at + 2 : at + 1;
  }
  const indentEnd = skipSpaces(text, quoteEnd, end);
  const markers: Marker[] = [];
  const thematic = breakStarts(text, indentEnd, end);
  let words = indentEnd;
  while (words < end) {
    if (
      thematic !== undefined &&
      text[words] === thematic.char &&
      words >= thematic.first &&
      words <= thematic.last
    ) {
      break;
    }
    LIST_MARKER.lastIndex = words;
    const marker = LIST_MARKER.exec(text);
    if (marker === null) break;
    const markerEnd = words + marker[0].length;
    const after = skipSpaces(text, markerEnd, end);
    markers.push({ after, digits: marker[1], end: markerEnd, start: words });
    words = after;
  }
  let box: Line["box"];
  TASK_BOX.lastIndex = words;
  if (markers.length > 0 && words < end && TASK_BOX.test(text)) {
    box = { after: skipSpaces(text, words + 3, end), start: words };
    words = box.after;
  }
  return { box, end, indentEnd, markers, quoteEnd, start, words };
}

/** The newline key with the selection `start`..`end`. With the caret on a list item line with
 *  words, from the start of its words on: a new line below with the line's quote markers and
 *  indent, its outer list markers written as spaces of their width, and its last marker repeated,
 *  a number counted on and padded with zeros to at least its old number of digits, and a task box
 *  written empty. With the caret on a list item line that holds only its markers: the line
 *  emptied but for its quote markers, and the caret on a new line below that starts with them, so
 *  that words typed there are a paragraph after the list. Undefined, the browser's own newline,
 *  for a selection, on any other line, with the caret in the line's indent or markers, and where
 *  counting on passes nine digits. */
export function listLineNewline(text: string, start: number, end: number): NewlineEdit | undefined {
  if (start !== end) return undefined;
  const caret = start;
  const line = readLine(text, lineStart(text, caret));
  const last = line.markers.at(-1);
  if (last === undefined || caret < line.words) return undefined;
  if (line.words === line.end) {
    const below = `\n${text.slice(line.start, line.quoteEnd)}`;
    return {
      caret: line.quoteEnd + below.length,
      end: line.end,
      start: line.quoteEnd,
      text: below,
    };
  }
  let marker = text.slice(last.start, last.end);
  if (last.digits !== undefined) {
    const next = String(Number(last.digits) + 1).padStart(last.digits.length, "0");
    if (next.length > 9) return undefined;
    marker = next + marker.slice(-1);
  }
  const outer = column(text, line.start, last.start) - column(text, line.start, line.indentEnd);
  const box = line.box === undefined ? "" : `[ ]${text.slice(line.box.start + 3, line.box.after)}`;
  const inserted = `\n${text.slice(line.start, line.indentEnd)}${" ".repeat(outer)}${marker}${text.slice(last.end, last.after)}${box}`;
  return { caret: caret + inserted.length, end: caret, start: caret, text: inserted };
}
