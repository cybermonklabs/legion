export interface CodeRange {
  readonly start: number;
  readonly end: number;
  readonly block: boolean;
}

export interface TextExtent {
  readonly wholeText?: boolean;
}

interface Container {
  readonly quote: boolean;
  readonly content: number;
  readonly listType: number;
  readonly nest: number;
}

interface Scan {
  at: number;
  column: number;
  content: number;
  listType: number;
}

const BACKTICK = 0x60;
const BACKSLASH = 0x5c;
const TILDE = 0x7e;
const SPACE = 0x20;
const TAB = 0x09;
const CARRIAGE_RETURN = 0x0d;
const GREATER_THAN = 0x3e;
const NUMBER_SIGN = 0x23;
const HYPHEN = 0x2d;
const PLUS = 0x2b;
const ASTERISK = 0x2a;
const UNDERSCORE = 0x5f;
const PERIOD = 0x2e;
const CLOSE_PAREN = 0x29;
const DIGIT_ZERO = 0x30;
const DIGIT_NINE = 0x39;
const EQUALS = 0x3d;
const OPEN_BRACKET = 0x5b;
const CLOSE_BRACKET = 0x5d;
const CARET = 0x5e;
const COLON = 0x3a;
const LESS_THAN = 0x3c;
const SLASH = 0x2f;
const QUESTION_MARK = 0x3f;
const EXCLAMATION_MARK = 0x21;
const LINE_FEED = 0x0a;
const QUOTATION_MARK = 0x22;
const APOSTROPHE = 0x27;
const AT_SIGN = 0x40;
const DELETE = 0x7f;
const BYTE_ORDER_MARK = 0xfeff;

const TAB_WIDTH = 4;

const MAX_BLOCK_NESTING = 100;

function lineEnd(text: string, at: number): number {
  const broken = text.indexOf("\n", at);
  if (broken < 0) {
    return text.length;
  }
  return broken > at && text.charCodeAt(broken - 1) === CARRIAGE_RETURN ? broken - 1 : broken;
}

function nextLine(text: string, end: number): number {
  if (end >= text.length) {
    return text.length;
  }
  return text.charCodeAt(end) === CARRIAGE_RETURN ? end + 2 : end + 1;
}

function runEnd(text: string, at: number, end: number, character: number): number {
  let past = at;
  while (past < end && text.charCodeAt(past) === character) {
    past += 1;
  }
  return past;
}

function isBlank(text: string, at: number, end: number): boolean {
  for (let index = at; index < end; index += 1) {
    const character = text.charCodeAt(index);
    if (character !== SPACE && character !== TAB) {
      return false;
    }
  }
  return true;
}

function indentEnd(text: string, at: number, end: number, column: number, scan: Scan): void {
  let past = at;
  let reached = column;
  while (past < end) {
    const character = text.charCodeAt(past);
    if (character === SPACE) {
      reached += 1;
    } else if (character === TAB) {
      reached += TAB_WIDTH - (reached % TAB_WIDTH);
    } else {
      break;
    }
    past += 1;
  }
  scan.at = past;
  scan.column = reached;
}

/** Reads into `scan` where the spaces and tabs starting at `at` reach column `want`, and the
 *  column there: the indentation a container takes off a line, the rest of it being the line's
 *  own. A tab is never split, so one straddling `want` lands past it. */
function indentTo(
  text: string,
  at: number,
  end: number,
  column: number,
  want: number,
  scan: Scan
): void {
  let past = at;
  let reached = column;
  while (past < end && reached < want) {
    const character = text.charCodeAt(past);
    if (character === SPACE) {
      reached += 1;
    } else if (character === TAB) {
      reached += TAB_WIDTH - (reached % TAB_WIDTH);
    } else {
      break;
    }
    past += 1;
  }
  scan.at = past;
  scan.column = reached;
}

/** Reads into `scan` where the content of the block quote whose `>` stands at `marker`, in
 *  column `column`, begins and the column there: past the marker and past the one space or tab
 *  that may follow it, which the quote takes as its own. */
function quoteContent(text: string, marker: number, end: number, column: number, scan: Scan): void {
  const past = marker + 1;
  const reached = column + 1;
  if (past < end) {
    const character = text.charCodeAt(past);
    if (character === SPACE) {
      scan.at = past + 1;
      scan.column = reached + 1;
      return;
    }
    if (character === TAB) {
      scan.at = past + 1;
      scan.column = reached + TAB_WIDTH - (reached % TAB_WIDTH);
      return;
    }
  }
  scan.at = past;
  scan.column = reached;
}

function listMarker(
  text: string,
  marker: number,
  end: number,
  column: number,
  paragraph: boolean,
  scan: Scan
): boolean {
  let past = marker;
  const character = text.charCodeAt(marker);
  if (character === HYPHEN || character === PLUS || character === ASTERISK) {
    past += 1;
  } else {
    while (past < end) {
      const digit = text.charCodeAt(past);
      if (digit < DIGIT_ZERO || digit > DIGIT_NINE) {
        break;
      }
      past += 1;
    }
    if (past === marker || past - marker > 9 || past >= end) {
      return false;
    }
    const delimiter = text.charCodeAt(past);
    if (delimiter !== PERIOD && delimiter !== CLOSE_PAREN) {
      return false;
    }
    if (paragraph && (past - marker !== 1 || text.charCodeAt(marker) !== DIGIT_ZERO + 1)) {
      return false;
    }
    past += 1;
  }
  const width = column + past - marker;
  scan.listType = text.charCodeAt(past - 1);
  indentEnd(text, past, end, width, scan);
  const spaces = scan.at;
  const spacesColumn = scan.column;
  if (spaces >= end) {
    if (paragraph) {
      return false;
    }
    scan.at = past;
    scan.column = width;
    scan.content = width + 1;
    return true;
  }
  if (spaces === past) {
    return false;
  }
  if (spacesColumn - width > 4 && text.charCodeAt(past) === SPACE) {
    scan.at = past + 1;
    scan.column = width + 1;
    scan.content = width + 1;
    return true;
  }
  scan.at = spaces;
  scan.column = spacesColumn;
  scan.content = spacesColumn;
  return true;
}

function isThematicBreak(text: string, from: number, end: number): boolean {
  const character = text.charCodeAt(from);
  if (character !== HYPHEN && character !== UNDERSCORE && character !== ASTERISK) {
    return false;
  }
  let count = 0;
  for (let at = from; at < end; at += 1) {
    const current = text.charCodeAt(at);
    if (current === character) {
      count += 1;
    } else if (current !== SPACE && current !== TAB) {
      return false;
    }
  }
  return count >= 3;
}

function isATXHeading(text: string, from: number, end: number): boolean {
  const at = runEnd(text, from, end, NUMBER_SIGN);
  if (at === from || at - from > 6) {
    return false;
  }
  if (at >= end) {
    return true;
  }
  const character = text.charCodeAt(at);
  return character === SPACE || character === TAB;
}

function isSetextUnderline(text: string, from: number, end: number): boolean {
  if (from >= end) {
    return false;
  }
  const character = text.charCodeAt(from);
  if (character !== EQUALS && character !== HYPHEN) {
    return false;
  }
  const at = runEnd(text, from, end, character);
  return isBlank(text, at, end);
}

function footnoteDefinition(text: string, from: number, end: number): number | undefined {
  if (
    from + 1 >= end ||
    text.charCodeAt(from) !== OPEN_BRACKET ||
    text.charCodeAt(from + 1) !== CARET
  ) {
    return undefined;
  }
  let at = from + 2;
  while (at < end && text.charCodeAt(at) !== CLOSE_BRACKET) {
    const character = text.charCodeAt(at);
    if (character === OPEN_BRACKET || character === SPACE || character === TAB) {
      return undefined;
    }
    at += 1;
  }
  if (at >= end || at === from + 2 || at + 1 >= end || text.charCodeAt(at + 1) !== COLON) {
    return undefined;
  }
  at += 2;
  const after = at < end ? text.charCodeAt(at) : 0;
  return after === SPACE || after === TAB ? at + 1 : at;
}

function matchContainers(
  text: string,
  at: number,
  end: number,
  stack: readonly Container[],
  scan: Scan
): number {
  let content = at;
  let column = 0;
  let matched = 0;
  while (matched < stack.length) {
    const open = stack[matched];
    if (open.quote) {
      indentEnd(text, content, end, column, scan);
      const marker = scan.at;
      if (marker >= end || scan.column - column > 3 || text.charCodeAt(marker) !== GREATER_THAN) {
        break;
      }
      quoteContent(text, marker, end, scan.column, scan);
      content = scan.at;
      column = scan.column;
      matched += 1;
      continue;
    }
    if (isBlank(text, content, end)) {
      matched += 1;
      continue;
    }
    indentTo(text, content, end, column, open.content, scan);
    if (scan.column < open.content) {
      break;
    }
    content = scan.at;
    column = scan.column;
    matched += 1;
  }
  scan.at = content;
  scan.column = column;
  return matched;
}

function fenceOpener(
  text: string,
  at: number,
  end: number
): { character: number; width: number } | undefined {
  const character = text.charCodeAt(at);
  if (character !== BACKTICK && character !== TILDE) {
    return undefined;
  }
  const past = runEnd(text, at, end, character);
  if (past - at < 3) {
    return undefined;
  }
  if (character === BACKTICK) {
    const stray = text.indexOf("`", past);
    if (stray >= 0 && stray < end) {
      return undefined;
    }
  }
  return { character, width: past - at };
}

function closesFence(
  text: string,
  at: number,
  end: number,
  character: number,
  width: number
): boolean {
  const past = runEnd(text, at, end, character);
  return past - at >= width && isBlank(text, past, end);
}

interface Blocks {
  blocks: CodeRange[];
  breaks: number[];
  quoted: QuotedLine[];
}

function codeBlocks(text: string): Blocks {
  const blocks: CodeRange[] = [];
  const breaks: number[] = [];
  const quoted: QuotedLine[] = [];
  const scan: Scan = { at: 0, column: 0, content: 0, listType: 0 };
  const stack: Container[] = [];
  let paragraph = false;
  let fence: { character: number; width: number } | undefined;
  let indentedOpen = false;
  let start = 0;
  let last = 0;

  for (let at = 0; at < text.length; ) {
    const end = lineEnd(text, at);
    const next = nextLine(text, end);
    const matched = matchContainers(text, at, end, stack, scan);
    let content = scan.at;
    let column = scan.column;
    indentEnd(text, content, end, column, scan);
    let indent = scan.at;
    let reached = scan.column;

    if (fence !== undefined) {
      if (matched === stack.length) {
        if (reached - column <= 3 && closesFence(text, indent, end, fence.character, fence.width)) {
          blocks.push({ block: true, end: next, start });
          fence = undefined;
        }
        at = next;
        continue;
      }
      blocks.push({ block: true, end: at, start });
      fence = undefined;
    } else if (indentedOpen) {
      if (matched === stack.length) {
        if (indent >= end) {
          at = next;
          continue;
        }
        if (reached - column >= 4) {
          last = next;
          at = next;
          continue;
        }
      }
      blocks.push({ block: true, end: last, start });
      indentedOpen = false;
    }

    let depth = matched;
    let around = matched > 0 ? stack[matched - 1].nest : 0;
    let thematic = false;
    let setext = false;
    while (indent < end && reached - column <= 3) {
      if (
        paragraph &&
        depth === matched &&
        matched === stack.length &&
        isSetextUnderline(text, indent, end)
      ) {
        setext = true;
        break;
      }
      if (text.charCodeAt(indent) === GREATER_THAN) {
        if (around + 1 > MAX_BLOCK_NESTING) {
          break;
        }
        around += 1;
        stack.length = depth;
        stack.push({ content: 0, listType: 0, nest: around, quote: true });
        depth += 1;
        quoteContent(text, indent, end, reached, scan);
        content = scan.at;
        column = scan.column;
        paragraph = false;
        indentEnd(text, content, end, column, scan);
        indent = scan.at;
        reached = scan.column;
        continue;
      }
      if (isThematicBreak(text, indent, end)) {
        thematic = true;
        break;
      }
      const note = footnoteDefinition(text, indent, end);
      if (note !== undefined) {
        stack.length = depth;
        stack.push({
          content: column + 4,
          listType: 0,
          nest: depth > 0 ? stack[depth - 1].nest : 0,
          quote: false,
        });
        around = 0;
        depth += 1;
        content = note;
        column = reached + (note - indent);
        paragraph = false;
        indentEnd(text, content, end, column, scan);
        indent = scan.at;
        reached = scan.column;
        continue;
      }
      if (!listMarker(text, indent, end, reached, paragraph && matched === stack.length, scan)) {
        break;
      }
      const open = depth === matched && depth < stack.length ? stack[depth] : undefined;
      let nest = around + 2;
      if (open !== undefined && open.listType === scan.listType) {
        nest = open.nest;
      } else if (nest > MAX_BLOCK_NESTING) {
        break;
      }
      around = nest;
      const itemContent = scan.at;
      const itemColumn = scan.column;
      stack.length = depth;
      stack.push({ content: scan.content, listType: scan.listType, nest, quote: false });
      depth += 1;
      content = itemContent;
      column = itemColumn;
      paragraph = false;
      indentEnd(text, content, end, column, scan);
      indent = scan.at;
      reached = scan.column;
    }

    let ends = depth > matched;
    let heading = false;
    let prose = false;
    if (setext) {
      ends = true;
      heading = true;
    } else if (indent >= end || thematic) {
      ends = true;
    } else if (reached - column >= 4 && !paragraph) {
      indentedOpen = true;
      start = at;
      last = next;
    } else if (reached - column <= 3) {
      const opener = fenceOpener(text, indent, end);
      if (opener !== undefined) {
        fence = opener;
        start = at;
      } else if (isATXHeading(text, indent, end)) {
        ends = true;
        heading = true;
      } else {
        prose = true;
      }
    } else {
      prose = true;
    }
    if (ends) {
      breaks.push(at);
    }
    if (heading) {
      breaks.push(next);
    }
    if (prose && paragraph && depth === matched && holdsQuoteMarker(text, at, content)) {
      quoted.push({ start: at, text: content });
    }
    if (!prose || !paragraph || depth > matched) {
      stack.length = depth;
    }
    paragraph = prose;
    at = next;
  }

  if (fence !== undefined) {
    blocks.push({ block: true, end: text.length, start });
  } else if (indentedOpen) {
    blocks.push({ block: true, end: last, start });
  }
  return { blocks, breaks, quoted };
}

function nextBacktickRun(text: string, from: number, to: number, width: number): number {
  for (let at = from; at < to; ) {
    const found = text.indexOf("`", at);
    if (found < 0 || found >= to) {
      return -1;
    }
    at = runEnd(text, found, to, BACKTICK);
    if (at - found === width) {
      return found;
    }
  }
  return -1;
}

interface QuotedLine {
  readonly start: number;
  readonly text: number;
}

function holdsQuoteMarker(text: string, at: number, end: number): boolean {
  for (let index = at; index < end; index += 1) {
    if (text.charCodeAt(index) === GREATER_THAN) {
      return true;
    }
  }
  return false;
}

const COMMENT_CLOSER = 0;
const INSTRUCTION_CLOSER = 1;
const CDATA_CLOSER = 2;
const DECLARATION_CLOSER = 3;
const HTML_CLOSERS = ["-->", "?>", "]]>", ">"] as const;

const EMAIL_SYMBOLS = new Set(Array.from(".!#$%&'*+/=?^_`{|}~-", (symbol) => symbol.charCodeAt(0)));

const ATTRIBUTE_NAME_SYMBOLS = new Set(Array.from("_.:-", (symbol) => symbol.charCodeAt(0)));

const UNQUOTED_VALUE_ENDS = new Set(Array.from(" \t\n\r\"'=<>`", (symbol) => symbol.charCodeAt(0)));

export interface HTMLReader {
  readonly text: string;
  readonly quoted: readonly QuotedLine[];
  readonly searchedFrom: number[];
  readonly found: number[];
}

export function paragraphHTMLReader(text: string): HTMLReader {
  return {
    found: HTML_CLOSERS.map(() => -1),
    quoted: [],
    searchedFrom: HTML_CLOSERS.map(() => -1),
    text,
  };
}

function isASCIILetter(character: number): boolean {
  return (character >= 0x61 && character <= 0x7a) || (character >= 0x41 && character <= 0x5a);
}

function isASCIIAlphanumeric(character: number): boolean {
  return isASCIILetter(character) || (character >= DIGIT_ZERO && character <= DIGIT_NINE);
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

function closerEnd(html: HTMLReader, kind: number, from: number, to: number): number {
  const found = closer(html, kind, from);
  const end = found + HTML_CLOSERS[kind].length;
  return found < 0 || end > to ? -1 : end;
}

function closer(html: HTMLReader, kind: number, from: number): number {
  const searched = html.searchedFrom[kind];
  const previous = html.found[kind];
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
    if (quoted[middle].start < offset) {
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
  return index >= 0 && offset < html.quoted[index].text;
}

export function autolinkEnd(text: string, at: number, to: number): number {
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

function appendParagraphSpans(
  html: HTMLReader,
  from: number,
  to: number,
  found: CodeRange[]
): void {
  const { text } = html;
  for (let at = from; at < to; ) {
    const character = text.charCodeAt(at);
    if (character === BACKSLASH) {
      at += 2;
      continue;
    }
    if (character === LESS_THAN) {
      const end = constructEnd(html, at, to);
      at = end > at ? end : at + 1;
      continue;
    }
    if (character !== BACKTICK) {
      at += 1;
      continue;
    }
    const opener = runEnd(text, at, to, BACKTICK);
    const width = opener - at;
    const closer = nextBacktickRun(text, opener, to, width);
    if (closer < 0) {
      at = opener;
      continue;
    }
    found.push({ block: false, end: closer + width, start: at });
    at = closer + width;
  }
}

function breakAfter(breaks: readonly number[], from: number): number {
  let low = 0;
  let high = breaks.length;
  while (low < high) {
    const middle = (low + high) >> 1;
    if (breaks[middle] <= from) {
      low = middle + 1;
    } else {
      high = middle;
    }
  }
  return low;
}

function appendCodeSpans(
  html: HTMLReader,
  from: number,
  to: number,
  breaks: readonly number[],
  found: CodeRange[]
): void {
  let start = from;
  for (let index = breakAfter(breaks, from); index < breaks.length && breaks[index] < to; index++) {
    appendParagraphSpans(html, start, breaks[index], found);
    start = breaks[index];
  }
  appendParagraphSpans(html, start, to, found);
}

export function codeRanges(text: string, { wholeText = false }: TextExtent = {}): CodeRange[] {
  const mark = wholeText ? leadingMarkLength(text) : 0;
  if (mark === 0) {
    return readCodeRanges(text);
  }
  return readCodeRanges(text.slice(mark)).map((range) => ({
    block: range.block,
    end: range.end + mark,
    start: range.start + mark,
  }));
}

export function leadingMarkLength(text: string): number {
  return text.charCodeAt(0) === BYTE_ORDER_MARK ? 1 : 0;
}

function readCodeRanges(text: string): CodeRange[] {
  const { blocks, breaks, quoted } = codeBlocks(text);
  const html: HTMLReader = {
    found: HTML_CLOSERS.map(() => -1),
    quoted,
    searchedFrom: HTML_CLOSERS.map(() => -1),
    text,
  };
  const ranges: CodeRange[] = [];
  let at = 0;
  for (const block of blocks) {
    appendCodeSpans(html, at, block.start, breaks, ranges);
    ranges.push(block);
    at = block.end;
  }
  appendCodeSpans(html, at, text.length, breaks, ranges);
  return ranges;
}

export function isInCode(ranges: readonly CodeRange[], offset: number): boolean {
  let low = 0;
  let high = ranges.length - 1;
  while (low <= high) {
    const middle = (low + high) >> 1;
    const range = ranges[middle];
    if (range.end <= offset) {
      low = middle + 1;
    } else if (range.start > offset) {
      high = middle - 1;
    } else {
      return true;
    }
  }
  return false;
}
