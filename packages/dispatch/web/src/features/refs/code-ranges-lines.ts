export interface Line {
  readonly text: string;
  readonly end: number;
  at: number;
  start: number;
  column: number;
  written: number;
  writtenColumn: number;
}

export interface Indent {
  readonly width: number;
  readonly at: number;
  readonly column: number;
}

export const BACKTICK = 0x60;
export const BACKSLASH = 0x5c;
export const TILDE = 0x7e;
export const SPACE = 0x20;
export const TAB = 0x09;
export const CARRIAGE_RETURN = 0x0d;
export const GREATER_THAN = 0x3e;
export const NUMBER_SIGN = 0x23;
export const HYPHEN = 0x2d;
export const PLUS = 0x2b;
export const ASTERISK = 0x2a;
export const UNDERSCORE = 0x5f;
export const PERIOD = 0x2e;
export const CLOSE_PAREN = 0x29;
export const DIGIT_ZERO = 0x30;
export const DIGIT_NINE = 0x39;
export const EQUALS = 0x3d;
export const OPEN_BRACKET = 0x5b;
export const CLOSE_BRACKET = 0x5d;
export const CARET = 0x5e;
export const COLON = 0x3a;
export const LESS_THAN = 0x3c;
export const SLASH = 0x2f;
export const QUESTION_MARK = 0x3f;
export const EXCLAMATION_MARK = 0x21;
export const LINE_FEED = 0x0a;
export const QUOTATION_MARK = 0x22;
export const APOSTROPHE = 0x27;
export const AT_SIGN = 0x40;
export const DELETE = 0x7f;
export const BYTE_ORDER_MARK = 0xfeff;

const TAB_WIDTH = 4;

export function lineEnd(text: string, at: number): number {
  const broken = text.indexOf("\n", at);
  if (broken < 0) {
    return text.length;
  }
  return broken > at && text.charCodeAt(broken - 1) === CARRIAGE_RETURN ? broken - 1 : broken;
}

export function nextLine(text: string, end: number): number {
  if (end >= text.length) {
    return text.length;
  }
  return text.charCodeAt(end) === CARRIAGE_RETURN ? end + 2 : end + 1;
}

export function runEnd(text: string, at: number, end: number, character: number): number {
  let past = at;
  while (past < end && text.charCodeAt(past) === character) {
    past += 1;
  }
  return past;
}

export function isBlank(text: string, at: number, end: number): boolean {
  for (let index = at; index < end; index += 1) {
    const character = text.charCodeAt(index);
    if (character !== SPACE && character !== TAB) {
      return false;
    }
  }
  return true;
}

function isMarkdownSpace(character: number): boolean {
  return (
    character === SPACE ||
    character === TAB ||
    character === LINE_FEED ||
    character === CARRIAGE_RETURN
  );
}

export function isBlankLabel(text: string, at: number, end: number): boolean {
  let from = at;
  while (from < end && isMarkdownSpace(text.charCodeAt(from))) {
    from += 1;
  }
  return from === end;
}

function utf8Width(unit: number): number {
  if (unit < 0x80) {
    return 1;
  }
  return unit < 0x800 || (unit >= 0xd800 && unit < 0xe000) ? 2 : 3;
}

function nextColumn(column: number, character: number): number {
  return character === TAB
    ? column + TAB_WIDTH - (column % TAB_WIDTH)
    : column + utf8Width(character);
}

export function isSpaceAt(text: string, at: number, end: number): boolean {
  const character = at < end ? text.charCodeAt(at) : 0;
  return character === SPACE || character === TAB;
}

export function indentOf(line: Line): Indent {
  if (line.at >= line.written) {
    line.written = line.at;
    line.writtenColumn = line.start;
    while (isSpaceAt(line.text, line.written, line.end)) {
      line.writtenColumn = nextColumn(line.writtenColumn, line.text.charCodeAt(line.written));
      line.written += 1;
    }
  }
  return {
    at: line.written,
    column: line.writtenColumn,
    width: line.writtenColumn - line.column,
  };
}

export function skip(line: Line, columns: number): void {
  line.column += columns;
  while (line.at < line.end) {
    const next = nextColumn(line.start, line.text.charCodeAt(line.at));
    if (next > line.column) {
      return;
    }
    line.at += 1;
    line.start = next;
  }
}

export function moveTo(line: Line, at: number): void {
  while (line.at < at) {
    line.start = nextColumn(line.start, line.text.charCodeAt(line.at));
    line.at += 1;
  }
  line.column = line.start;
}

export function takeQuoteMarker(line: Line, { at, column }: Indent): void {
  line.at = at + 1;
  line.start = column + 1;
  line.column = column + 1;
  if (isSpaceAt(line.text, line.at, line.end)) {
    skip(line, 1);
  }
}

export function isASCIIPunctuation(character: number): boolean {
  return character > SPACE && character < DELETE && !isASCIIAlphanumeric(character);
}

export function isASCIILetter(character: number): boolean {
  return (character >= 0x61 && character <= 0x7a) || (character >= 0x41 && character <= 0x5a);
}

export function isASCIIAlphanumeric(character: number): boolean {
  return isASCIILetter(character) || (character >= DIGIT_ZERO && character <= DIGIT_NINE);
}
