/**
 * The list keys of a textarea, on the caret's line, as GitHub's and Slack's comment boxes act:
 * the newline key reads only its own line, and Tab and Shift-Tab read the lines above it only to
 * find one level of indent. No key parses Markdown; the text agrees with the document editor when
 * it is rendered, not on each key press.
 *
 * A list item line starts, after its indent and any quote markers `>`, with a list marker (`-`,
 * `*`, `+`, or one to nine digits and `.` or `)`) and then a space, a tab or the line's end. Its
 * list markers may be several, one item in another on the same line, and a task box after the
 * last of them counts with them. A thematic break (`- - -`, `* * *`) is no list item line.
 */

/** Replace `text` for `start`..`end` of the box's text. */
export interface LineEdit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
}

/** The newline key's edit and the caret it leaves. */
export interface NewlineEdit extends LineEdit {
  readonly caret: number;
}

/** Tab's or Shift-Tab's edit, and where an offset of the text before it stands after it. */
export interface TabEdit extends LineEdit {
  readonly map: (offset: number) => number;
}

// CommonMark's tab stop, by which an indent that holds tabs is measured.
const TAB_STOP = 4;

// Past this many columns after a list marker, CommonMark reads the words as indented code, so an
// item's content stands one column after its marker.
const MOST_MARKER_SPACES = 4;

const LIST_MARKER = /^(?:[-*+]|(\d{1,9})[.)])(?=[ \t]|$)/;
const TASK_BOX = /^\[[ xX]\](?=[ \t]|$)/;
const THEMATIC_BREAK = /^([-*_])(?:[ \t]*\1){2,}[ \t]*$/;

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
  /** Where the line's quote markers, with the indent before each and one space after it, end. */
  readonly quoteEnd: number;
  readonly quotes: number;
  /** Where the indent after the quote markers ends. */
  readonly indentEnd: number;
  /** That indent's width in columns. */
  readonly indent: number;
  /** Whether nothing but spaces and tabs follows the quote markers. */
  readonly blank: boolean;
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
  let quotes = 0;
  for (;;) {
    const at = skipSpaces(text, quoteEnd, end);
    if (text[at] !== ">") break;
    quotes++;
    quoteEnd = text[at + 1] === " " ? at + 2 : at + 1;
  }
  const indentEnd = skipSpaces(text, quoteEnd, end);
  const indent = column(text, start, indentEnd) - column(text, start, quoteEnd);
  const markers: Marker[] = [];
  let words = indentEnd;
  while (words < end && !THEMATIC_BREAK.test(text.slice(words, end))) {
    const marker = LIST_MARKER.exec(text.slice(words, end));
    if (marker === null) break;
    const markerEnd = words + marker[0].length;
    const after = skipSpaces(text, markerEnd, end);
    markers.push({ after, digits: marker[1], end: markerEnd, start: words });
    words = after;
  }
  let box: Line["box"];
  if (markers.length > 0 && TASK_BOX.test(text.slice(words, end))) {
    box = { after: skipSpaces(text, words + 3, end), start: words };
    words = box.after;
  }
  return {
    blank: indentEnd === end,
    box,
    end,
    indent,
    indentEnd,
    markers,
    quoteEnd,
    quotes,
    start,
    words,
  };
}

/** The line before `line`, or none above the first. */
function lineAbove(text: string, line: Line): Line | undefined {
  return line.start === 0 ? undefined : readLine(text, lineStart(text, line.start - 1));
}

/** The newline key with the selection `start`..`end`: with the caret on a list item line with
 *  words, from the start of its words on, a new line below with the line's indent, quote markers
 *  and list markers, the last marker counted on and its task box empty, and the outer markers
 *  written as spaces of their width; with the caret on a list item line that holds only its
 *  markers, the line emptied but for its quote markers. Undefined, the browser's own newline, for
 *  a selection, on any other line, with the caret in the line's indent or markers, and where
 *  counting on passes nine digits. */
export function listLineNewline(text: string, start: number, end: number): NewlineEdit | undefined {
  if (start !== end) return undefined;
  const caret = start;
  const line = readLine(text, lineStart(text, caret));
  const last = line.markers.at(-1);
  if (last === undefined || caret < line.words) return undefined;
  if (line.words === line.end) {
    return { caret: line.quoteEnd, end: line.end, start: line.quoteEnd, text: "" };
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

/** The columns a child of `line`'s item stands in from its marker: the marker and the spaces after
 *  it, or the marker and one space where more spaces start indented code or no words follow. */
function contentWidth(text: string, line: Line): number {
  const [first] = line.markers;
  const marker = first.end - first.start;
  const spaces = column(text, line.start, first.after) - column(text, line.start, first.end);
  return first.after === line.end || spaces > MOST_MARKER_SPACES ? marker + 1 : marker + spaces;
}

/** Tab on a list item line: the nearest list item line above it with the same indent and quote
 *  markers, past blank lines and deeper lines, before any line with less indent or fewer quote
 *  markers, is its earlier sibling. Undefined where the line is its list's first. */
function earlierSibling(text: string, line: Line): Line | undefined {
  for (let above = lineAbove(text, line); above !== undefined; above = lineAbove(text, above)) {
    if (above.quotes < line.quotes) return undefined;
    if (above.quotes > line.quotes || above.blank || above.indent > line.indent) continue;
    if (above.indent < line.indent) return undefined;
    if (above.markers.length > 0) return above;
  }
  return undefined;
}

/** Shift-Tab on an indented list item line: the indent of the nearest list item line above it with
 *  less indent and the same quote markers, or none. */
function parentIndent(text: string, line: Line): string {
  for (let above = lineAbove(text, line); above !== undefined; above = lineAbove(text, above)) {
    if (above.quotes < line.quotes) return "";
    if (above.quotes > line.quotes || above.blank) continue;
    if (above.indent < line.indent && above.markers.length > 0) {
      return text.slice(above.quoteEnd, above.indentEnd);
    }
  }
  return "";
}

interface Change {
  readonly at: number;
  readonly remove: number;
  readonly insert: string;
}

function tabChange(text: string, line: Line, outdent: boolean): Change | undefined {
  if (!outdent) {
    const sibling = earlierSibling(text, line);
    if (sibling === undefined) return undefined;
    return { at: line.indentEnd, insert: " ".repeat(contentWidth(text, sibling)), remove: 0 };
  }
  if (line.indent === 0) return undefined;
  const at = line.quoteEnd;
  return { at, insert: parentIndent(text, line), remove: line.indentEnd - at };
}

/** Tab, or Shift-Tab where `outdent`, on each list item line from `start`'s to `end`'s (a
 *  selection's last line only where it holds more than the line's start), each by the text before
 *  the key: Tab indents a line by its earlier sibling's content width, so CommonMark reads it as
 *  that item's child, and Shift-Tab takes it back to its parent's indent. A line keeps its
 *  markers, task box and words, and no other line changes. Undefined, the browser's own Tab, where
 *  no line of the range is a list item line; an edit that changes nothing where none moves. */
export function listLineTab(
  text: string,
  start: number,
  end: number,
  outdent: boolean
): TabEdit | undefined {
  const last = end > start && lineStart(text, end) === end ? end - 1 : end;
  const changes: Change[] = [];
  let listed = false;
  for (let line = readLine(text, lineStart(text, start)); ; ) {
    if (line.markers.length > 0) {
      listed = true;
      const change = tabChange(text, line, outdent);
      if (change !== undefined) changes.push(change);
    }
    if (line.end >= last || line.end === text.length) break;
    line = readLine(text, line.end + 1);
  }
  if (!listed) return undefined;
  if (changes.length === 0) return { end: start, map: (offset) => offset, start, text: "" };
  let replaced = "";
  let cursor = changes[0].at;
  for (const change of changes) {
    replaced += text.slice(cursor, change.at) + change.insert;
    cursor = change.at + change.remove;
  }
  return { end: cursor, map: (offset) => mapThrough(changes, offset), start: changes[0].at, text: replaced };
}

/** Where `offset` stands after `changes`: moved with the text after each change, and inside a
 *  replaced indent kept within its replacement. */
function mapThrough(changes: readonly Change[], offset: number): number {
  let shift = 0;
  for (const change of changes) {
    if (offset < change.at) break;
    if (offset >= change.at + change.remove) {
      shift += change.insert.length - change.remove;
      continue;
    }
    return change.at + shift + Math.min(offset - change.at, change.insert.length);
  }
  return offset + shift;
}
