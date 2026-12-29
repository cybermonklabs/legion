export interface NewlineEdit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
  readonly caret: number;
}

const TAB_STOP = 4;

const MOST_QUOTE_INDENT = 3;

const LIST_MARKER = /(?:[-*+]|(\d{1,9})[.)])(?=[ \t\n]|$)/y;
const TASK_BOX = /\[[ xX]\](?=[ \t\n]|$)/y;

interface Marker {
  readonly start: number;
  readonly end: number;
  readonly after: number;
  readonly digits?: string;
}

interface Line {
  readonly start: number;
  readonly end: number;
  readonly quoteEnd: number;
  readonly indentEnd: number;
  readonly markers: readonly Marker[];
  readonly box?: { readonly start: number; readonly after: number };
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
