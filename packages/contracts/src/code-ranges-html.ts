import {
  APOSTROPHE,
  AT_SIGN,
  CARRIAGE_RETURN,
  COLON,
  DELETE,
  EQUALS,
  EXCLAMATION_MARK,
  GREATER_THAN,
  HYPHEN,
  isASCIIAlphanumeric,
  isASCIILetter,
  LESS_THAN,
  LINE_FEED,
  PERIOD,
  PLUS,
  QUESTION_MARK,
  QUOTATION_MARK,
  SLASH,
  SPACE,
  TAB,
  UNDERSCORE,
} from "./code-ranges-lines";

export interface QuotedLine {
  readonly start: number;
  readonly text: number;
}

const COMMENT_CLOSER = 0;
const INSTRUCTION_CLOSER = 1;
const CDATA_CLOSER = 2;
const DECLARATION_CLOSER = 3;
export const HTML_CLOSERS = ["-->", "?>", "]]>", ">"] as const;
type CloserKind =
  | typeof COMMENT_CLOSER
  | typeof INSTRUCTION_CLOSER
  | typeof CDATA_CLOSER
  | typeof DECLARATION_CLOSER;

const EMAIL_SYMBOLS = new Set(Array.from(".!#$%&'*+/=?^_`{|}~-", (symbol) => symbol.charCodeAt(0)));

const ATTRIBUTE_NAME_SYMBOLS = new Set(Array.from("_.:-", (symbol) => symbol.charCodeAt(0)));

const UNQUOTED_VALUE_ENDS = new Set(Array.from(" \t\n\r\"'=<>`", (symbol) => symbol.charCodeAt(0)));

export interface HTMLReader {
  readonly text: string;
  readonly quoted: readonly QuotedLine[];
  readonly searchedFrom: number[];
  readonly found: number[];
}

export function constructEnd(html: HTMLReader, at: number, to: number): number {
  const { text } = html;
  const autolink = autolinkEnd(text, at, to);
  if (autolink >= 0) {
    return autolink;
  }
  if (at + 2 >= to) {
    return -1;
  }
  const next = text.charCodeAt(at + 1);
  if (isASCIILetter(next)) {
    return openTagEnd(html, at + 2, to);
  }
  if (next === SLASH) {
    return isASCIILetter(text.charCodeAt(at + 2)) ? closingTagEnd(html, at + 3, to) : -1;
  }
  if (next === QUESTION_MARK) {
    return closerEnd(html, INSTRUCTION_CLOSER, at + 2, to);
  }
  if (next !== EXCLAMATION_MARK) {
    return -1;
  }
  if (at + 4 <= to && text.startsWith("--", at + 2)) {
    return closerEnd(html, COMMENT_CLOSER, at + 2, to);
  }
  if (at + 9 <= to && text.startsWith("[CDATA[", at + 2)) {
    return closerEnd(html, CDATA_CLOSER, at + 9, to);
  }
  if (isASCIILetter(text.charCodeAt(at + 2))) {
    return closerEnd(html, DECLARATION_CLOSER, at + 3, to);
  }
  return -1;
}

function openTagEnd(html: HTMLReader, from: number, to: number): number {
  const { text } = html;
  let at = tagNameEnd(text, from, to);
  for (;;) {
    const space = tagSpaceEnd(html, at, to);
    if (space >= to) {
      return -1;
    }
    const character = text.charCodeAt(space);
    if (character === GREATER_THAN) {
      return space + 1;
    }
    if (character === SLASH) {
      return space + 1 < to && text.charCodeAt(space + 1) === GREATER_THAN ? space + 2 : -1;
    }
    if (
      space === at ||
      !(isASCIILetter(character) || character === UNDERSCORE || character === COLON)
    ) {
      return -1;
    }
    at = space + 1;
    while (
      at < to &&
      (isASCIIAlphanumeric(text.charCodeAt(at)) || ATTRIBUTE_NAME_SYMBOLS.has(text.charCodeAt(at)))
    ) {
      at += 1;
    }
    const equals = tagSpaceEnd(html, at, to);
    if (equals >= to || text.charCodeAt(equals) !== EQUALS) {
      continue;
    }
    const value = tagSpaceEnd(html, equals + 1, to);
    if (value >= to) {
      return -1;
    }
    const quote = text.charCodeAt(value);
    if (quote === QUOTATION_MARK || quote === APOSTROPHE) {
      let closing = value + 1;
      while (closing < to && text.charCodeAt(closing) !== quote) {
        closing += 1;
      }
      if (closing >= to) {
        return -1;
      }
      at = closing + 1;
    } else {
      at = value;
      while (at < to && !UNQUOTED_VALUE_ENDS.has(text.charCodeAt(at))) {
        at += 1;
      }
      if (at === value) {
        return -1;
      }
    }
  }
}

function closingTagEnd(html: HTMLReader, from: number, to: number): number {
  const at = tagSpaceEnd(html, tagNameEnd(html.text, from, to), to);
  return at < to && html.text.charCodeAt(at) === GREATER_THAN ? at + 1 : -1;
}

function tagNameEnd(text: string, from: number, to: number): number {
  let at = from;
  while (at < to && (isASCIIAlphanumeric(text.charCodeAt(at)) || text.charCodeAt(at) === HYPHEN)) {
    at += 1;
  }
  return at;
}

function tagSpaceEnd(html: HTMLReader, from: number, to: number): number {
  const { text } = html;
  let at = from;
  while (at < to) {
    const character = text.charCodeAt(at);
    if (character === SPACE || character === TAB || character === CARRIAGE_RETURN) {
      at += 1;
    } else if (character === LINE_FEED) {
      at = lineText(html, at + 1);
    } else {
      return at;
    }
  }
  return at;
}

function closerEnd(html: HTMLReader, kind: CloserKind, from: number, to: number): number {
  const found = closer(html, kind, from);
  const end = found + HTML_CLOSERS[kind].length;
  return found < 0 || end > to ? -1 : end;
}

function closer(html: HTMLReader, kind: CloserKind, from: number): number {
  // Each kind starts at -1, so a missing entry reads as a kind not searched yet.
  const searched = html.searchedFrom[kind] ?? -1;
  const previous = html.found[kind] ?? -1;
  if (searched >= 0 && searched <= from && (previous < 0 || from <= previous)) {
    return previous;
  }
  let found = -1;
  for (let at = from; ; ) {
    const index = html.text.indexOf(HTML_CLOSERS[kind], at);
    if (index < 0) {
      break;
    }
    if (kind !== DECLARATION_CLOSER || !isQuoteMarker(html, index)) {
      found = index;
      break;
    }
    at = index + 1;
  }
  html.searchedFrom[kind] = from;
  html.found[kind] = found;
  return found;
}

function quotedLineFrom(quoted: readonly QuotedLine[], offset: number): number {
  let low = 0;
  let high = quoted.length;
  while (low < high) {
    const middle = (low + high) >> 1;
    const line = quoted[middle];
    if (line !== undefined && line.start < offset) {
      low = middle + 1;
    } else {
      high = middle;
    }
  }
  return low;
}

function lineText(html: HTMLReader, start: number): number {
  const index = quotedLineFrom(html.quoted, start);
  const line = html.quoted[index];
  return line !== undefined && line.start === start ? line.text : start;
}

function isQuoteMarker(html: HTMLReader, offset: number): boolean {
  let index = quotedLineFrom(html.quoted, offset);
  if (html.quoted[index]?.start !== offset) {
    index -= 1;
  }
  const line = html.quoted[index];
  return line !== undefined && offset < line.text;
}

function autolinkEnd(text: string, at: number, to: number): number {
  let end = at + 1;
  while (end < to) {
    const character = text.charCodeAt(end);
    if (
      character <= SPACE ||
      character === LESS_THAN ||
      character === GREATER_THAN ||
      character === DELETE
    ) {
      break;
    }
    end += 1;
  }
  if (end >= to || text.charCodeAt(end) !== GREATER_THAN) {
    return -1;
  }
  return isURIAutolink(text, at + 1, end) || isEmailAutolink(text, at + 1, end) ? end + 1 : -1;
}

function isURIAutolink(text: string, from: number, to: number): boolean {
  if (from >= to || !isASCIILetter(text.charCodeAt(from))) {
    return false;
  }
  let at = from + 1;
  while (at < to) {
    const character = text.charCodeAt(at);
    if (
      !isASCIIAlphanumeric(character) &&
      character !== PLUS &&
      character !== PERIOD &&
      character !== HYPHEN
    ) {
      break;
    }
    at += 1;
  }
  return at < to && text.charCodeAt(at) === COLON && at - from >= 2 && at - from <= 32;
}

function isEmailAutolink(text: string, from: number, to: number): boolean {
  let at = from;
  while (at < to) {
    const character = text.charCodeAt(at);
    if (!isASCIIAlphanumeric(character) && !EMAIL_SYMBOLS.has(character)) {
      break;
    }
    at += 1;
  }
  if (at === from || at >= to || text.charCodeAt(at) !== AT_SIGN) {
    return false;
  }
  for (let label = at + 1; ; ) {
    let end = label;
    while (
      end < to &&
      (isASCIIAlphanumeric(text.charCodeAt(end)) || text.charCodeAt(end) === HYPHEN)
    ) {
      end += 1;
    }
    if (
      end === label ||
      end - label > 63 ||
      text.charCodeAt(label) === HYPHEN ||
      text.charCodeAt(end - 1) === HYPHEN
    ) {
      return false;
    }
    if (end === to) {
      return true;
    }
    if (text.charCodeAt(end) !== PERIOD) {
      return false;
    }
    label = end + 1;
  }
}
