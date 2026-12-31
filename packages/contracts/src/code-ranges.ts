import { typedBlockOpening } from "./dispatch-block-ref";

export interface CodeRange {
  readonly start: number;
  readonly end: number;
  readonly block: boolean;
}

export interface TextExtent {
  readonly wholeText?: boolean;
}

type Child = "none" | "other" | "quote" | "list";

interface Container {
  readonly quote: boolean;
  readonly colons: number;
  readonly offset: number;
  readonly listType: number;
  readonly nest: number;
  readonly quotes: number;
  empty: boolean;
  last: Child;
}

const BLANK_ROW = 0;
const QUOTE_ROW = 1;
const TEXT_ROW = 2;

interface Reader {
  stack: Container[];
  last: Child;
  paragraph: boolean;
  table: boolean;
  emptyThenBlank: boolean;
  row: number;
  before: number;
  readonly code: { live: boolean; holdsLists: boolean; depth: number; since: number };
}

interface Line {
  readonly text: string;
  readonly end: number;
  at: number;
  start: number;
  column: number;
  written: number;
  writtenColumn: number;
}

interface Indent {
  readonly width: number;
  readonly at: number;
  readonly column: number;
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

function isMarkdownSpace(character: number): boolean {
  return (
    character === SPACE ||
    character === TAB ||
    character === LINE_FEED ||
    character === CARRIAGE_RETURN
  );
}

function isBlankLabel(text: string, at: number, end: number): boolean {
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

function isSpaceAt(text: string, at: number, end: number): boolean {
  const character = at < end ? text.charCodeAt(at) : 0;
  return character === SPACE || character === TAB;
}

function indentOf(line: Line): Indent {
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

function skip(line: Line, columns: number): void {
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

function moveTo(line: Line, at: number): void {
  while (line.at < at) {
    line.start = nextColumn(line.start, line.text.charCodeAt(line.at));
    line.at += 1;
  }
  line.column = line.start;
}

function takeQuoteMarker(line: Line, { at, column }: Indent): void {
  line.at = at + 1;
  line.start = column + 1;
  line.column = column + 1;
  if (isSpaceAt(line.text, line.at, line.end)) {
    skip(line, 1);
  }
}

interface ListMarker {
  readonly end: number;
  readonly empty: boolean;
  readonly interrupts: boolean;
}

function readListMarker(text: string, at: number, end: number): ListMarker | undefined {
  let past = at;
  let one = true;
  const character = text.charCodeAt(at);
  if (character !== HYPHEN && character !== PLUS && character !== ASTERISK) {
    while (
      past < end &&
      text.charCodeAt(past) >= DIGIT_ZERO &&
      text.charCodeAt(past) <= DIGIT_NINE
    ) {
      past += 1;
    }
    if (past === at || past - at > 9 || past >= end) {
      return undefined;
    }
    const delimiter = text.charCodeAt(past);
    if (delimiter !== PERIOD && delimiter !== CLOSE_PAREN) {
      return undefined;
    }
    one = past - at === 1 && character === DIGIT_ZERO + 1;
  }
  past += 1;
  if (past < end && !isSpaceAt(text, past, end)) {
    return undefined;
  }
  const empty = isBlank(text, past, end);
  return { empty, end: past, interrupts: one && !empty };
}

function writtenEnd(text: string, at: number, end: number): number {
  let past = end;
  while (past > at && isSpaceAt(text, past - 1, end)) {
    past -= 1;
  }
  return past;
}

function writtenStart(text: string, at: number, end: number): number {
  let from = at;
  while (isSpaceAt(text, from, end)) {
    from += 1;
  }
  return from;
}

function barFrom(text: string, at: number, end: number): number {
  let bar = at;
  while (bar < end && text.charAt(bar) !== "|") {
    bar += 1;
  }
  return bar;
}

function isTableDelimiterRow(text: string, from: number, to: number): boolean {
  let at = writtenStart(text, from, to);
  let end = writtenEnd(text, at, to);
  if (barFrom(text, at, end) === end) {
    return false;
  }
  at += text.charAt(at) === "|" ? 1 : 0;
  end -= end > at && text.charAt(end - 1) === "|" ? 1 : 0;
  for (;;) {
    const cellEnd = barFrom(text, at, end);
    let hyphen = writtenStart(text, at, cellEnd);
    hyphen += text.charCodeAt(hyphen) === COLON ? 1 : 0;
    let past = runEnd(text, hyphen, cellEnd, HYPHEN);
    if (past === hyphen) {
      return false;
    }
    past += past < cellEnd && text.charCodeAt(past) === COLON ? 1 : 0;
    if (!isBlank(text, past, cellEnd)) {
      return false;
    }
    if (cellEnd === end) {
      return true;
    }
    at = cellEnd + 1;
  }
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

function isASCIIPunctuation(character: number): boolean {
  return character > SPACE && character < DELETE && !isASCIIAlphanumeric(character);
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
    if (character === OPEN_BRACKET) {
      return undefined;
    }
    if (character === BACKSLASH && at + 1 < end && isASCIIPunctuation(text.charCodeAt(at + 1))) {
      at += 1;
    }
    at += 1;
  }
  if (at + 1 >= end || text.charCodeAt(at + 1) !== COLON || isBlankLabel(text, from + 2, at)) {
    return undefined;
  }
  at += 2;
  let past = at;
  while (isSpaceAt(text, past, end)) {
    past += 1;
  }
  return past < end ? past : at;
}

function frontMatterEnd(text: string): { past: number; unclosed: boolean } {
  let unclosed = false;
  for (let at = 0; at < text.length; ) {
    const end = lineEnd(text, at);
    const next = nextLine(text, end);
    if (text.startsWith("---", at) && at + 3 <= end && isBlank(text, at + 3, end)) {
      if (at > 0) {
        return { past: next, unclosed: false };
      }
      unclosed = true;
    } else if (at === 0) {
      return { past: 0, unclosed: false };
    }
    at = next;
  }
  return { past: 0, unclosed };
}

function readRow(text: string, at: number, end: number): number {
  let row = BLANK_ROW;
  for (let index = at; index < end; index += 1) {
    if (text.charCodeAt(index) === GREATER_THAN) {
      row = QUOTE_ROW;
    } else if (!isSpaceAt(text, index, end)) {
      return TEXT_ROW;
    }
  }
  return row;
}

function isClosingColons(text: string, at: number, end: number, opened: number): boolean {
  const past = runEnd(text, at, end, COLON);
  return past - at >= opened && isBlank(text, past, end);
}

function hold(reader: Reader, depth: number, child: Child): void {
  if (depth === 0) {
    reader.last = child;
    return;
  }
  const parent = reader.stack[depth - 1];
  if (parent === undefined) {
    return;
  }
  parent.last = child;
  parent.empty = false;
}

function openContainer(
  reader: Reader,
  depth: number,
  child: Child,
  opened: Omit<Container, "quotes">
): void {
  reader.stack.length = depth;
  hold(reader, depth, child);
  reader.stack.push({
    ...opened,
    quotes: quotesWithin(reader, depth) + (opened.quote ? 1 : 0),
  });
}

function quotesWithin(reader: Reader, depth: number): number {
  return reader.stack[depth - 1]?.quotes ?? 0;
}

function refusesList(reader: Reader, matched: number, depth: number, open: boolean): boolean {
  if (!open) {
    return false;
  }
  if (reader.paragraph) {
    return depth === matched || !reader.table;
  }
  const { code } = reader;
  if (!code.live || code.depth !== matched || code.holdsLists) {
    return false;
  }
  return code.since === BLANK_ROW || (depth === matched && code.since === QUOTE_ROW);
}

function continuesItem(
  reader: Reader,
  open: Container,
  line: Line,
  indent: Indent
): "item" | "list" | undefined {
  const marker = indent.width <= 3 ? readListMarker(line.text, indent.at, line.end) : undefined;
  const short = indent.width < open.offset;
  let continues = false;
  if (marker !== undefined && (short || open.empty)) {
    continues =
      line.text.charCodeAt(marker.end - 1) === open.listType &&
      !isThematicBreak(line.text, indent.at, line.end);
  } else if (!short) {
    continues = !reader.emptyThenBlank;
  }
  if (!continues && (short || !open.empty || reader.before !== TEXT_ROW)) {
    return undefined;
  }
  return marker !== undefined && (short || (open.empty && reader.emptyThenBlank)) ? "list" : "item";
}

function matchContainers(reader: Reader, line: Line): { matched: number; sameList: boolean } {
  let matched = 0;
  for (; matched < reader.stack.length; matched += 1) {
    const open = reader.stack[matched];
    if (open === undefined) {
      break;
    }
    const indent = indentOf(line);
    const blank = indent.at >= line.end;
    if (blank && quotesWithin(reader, matched) === quotesWithin(reader, reader.stack.length)) {
      reader.emptyThenBlank ||= reader.stack[reader.stack.length - 1]?.empty ?? false;
      return { matched: reader.stack.length, sameList: false };
    }
    if (open.quote) {
      if (indent.width > 3 || blank || line.text.charCodeAt(indent.at) !== GREATER_THAN) {
        break;
      }
      takeQuoteMarker(line, indent);
    } else if (open.colons > 0) {
      if (indent.width <= 3 && isClosingColons(line.text, indent.at, line.end, open.colons)) {
        moveTo(line, line.end);
        break;
      }
      if (!blank) {
        skip(line, Math.min(indent.width, open.offset));
      }
    } else if (blank) {
      if (open.listType !== 0) {
        reader.emptyThenBlank ||= open.empty;
        skip(line, Math.min(indent.width, open.offset));
      }
    } else if (open.listType === 0) {
      if (indent.width < open.offset) {
        break;
      }
      skip(line, open.offset);
    } else {
      const continues = continuesItem(reader, open, line, indent);
      if (continues !== "item") {
        return { matched, sameList: continues === "list" };
      }
      skip(line, Math.min(indent.width, open.offset));
    }
  }
  return { matched, sameList: false };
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
  const reader: Reader = {
    before: BLANK_ROW,
    code: { depth: 0, holdsLists: false, live: false, since: BLANK_ROW },
    emptyThenBlank: false,
    last: "none",
    paragraph: false,
    row: BLANK_ROW,
    stack: [],
    table: false,
  };
  let fence: { character: number; width: number } | undefined;
  let indentedOpen = false;
  let start = 0;
  let last = 0;
  const { past: from, unclosed } = frontMatterEnd(text);
  if (from > 0) {
    breaks.push(from);
  }

  for (let at = from; at < text.length; ) {
    const end = lineEnd(text, at);
    const next = nextLine(text, end);
    reader.before = reader.row;
    reader.row = readRow(text, at, end);
    const line: Line = { at, column: 0, end, start: 0, text, written: 0, writtenColumn: 0 };
    const { matched, sameList } = matchContainers(reader, line);
    const open = matched === reader.stack.length;
    let indent = indentOf(line);

    if (fence !== undefined) {
      if (open) {
        if (indent.width <= 3 && closesFence(text, indent.at, end, fence.character, fence.width)) {
          blocks.push({ block: true, end: next, start });
          fence = undefined;
        }
        at = next;
        continue;
      }
      blocks.push({ block: true, end: at, start });
      fence = undefined;
    } else if (indentedOpen) {
      if (open) {
        if (indent.at >= end) {
          reader.code.since = Math.max(reader.code.since, reader.row);
          at = next;
          continue;
        }
        if (indent.width >= 4) {
          reader.code.since = BLANK_ROW;
          last = next;
          at = next;
          continue;
        }
      }
      blocks.push({ block: true, end: last, start });
      indentedOpen = false;
    }

    let depth = matched;
    let around = reader.stack[matched - 1]?.nest ?? 0;
    let continues = reader.paragraph;
    let thematic = false;
    let alone = false;
    while (indent.at < end && indent.width <= 3) {
      if (continues && open && depth === matched && isSetextUnderline(text, indent.at, end)) {
        alone = true;
        break;
      }
      const held = unclosed && depth === 0;
      if (text.charCodeAt(indent.at) === GREATER_THAN) {
        if (held || around + 1 > MAX_BLOCK_NESTING) {
          break;
        }
        around += 1;
        openContainer(reader, depth, "quote", {
          colons: 0,
          empty: false,
          last: "none",
          listType: 0,
          nest: around,
          offset: 0,
          quote: true,
        });
        depth += 1;
        takeQuoteMarker(line, indent);
        continues = false;
        indent = indentOf(line);
        continue;
      }
      if (isThematicBreak(text, indent.at, end)) {
        thematic = true;
        break;
      }
      const note = footnoteDefinition(text, indent.at, end);
      if (note !== undefined) {
        if (held) {
          break;
        }
        openContainer(reader, depth, "other", {
          colons: 0,
          empty: false,
          last: "none",
          listType: 0,
          nest: reader.stack[depth - 1]?.nest ?? 0,
          offset: 4,
          quote: false,
        });
        around = 0;
        depth += 1;
        moveTo(line, note);
        continues = false;
        indent = indentOf(line);
        continue;
      }
      if (text.charCodeAt(indent.at) === COLON) {
        const opening = typedBlockOpening(text.slice(indent.at, writtenEnd(text, indent.at, end)));
        if (opening !== undefined && !held && around < MAX_BLOCK_NESTING) {
          alone = true;
          openContainer(reader, depth, "other", {
            colons: opening.colons,
            empty: false,
            last: "none",
            listType: 0,
            nest: around + 1,
            offset: indent.width,
            quote: false,
          });
          depth += 1;
          moveTo(line, end);
          indent = indentOf(line);
        }
        break;
      }
      const marker = readListMarker(text, indent.at, end);
      const sibling = sameList && depth === matched;
      if (
        marker === undefined ||
        held ||
        (!sibling && !marker.interrupts && refusesList(reader, matched, depth, open))
      ) {
        break;
      }
      const nest = sibling ? (reader.stack[depth]?.nest ?? 0) : around + 2;
      if (!sibling && nest > MAX_BLOCK_NESTING) {
        break;
      }
      around = nest;
      const outer = line.column;
      moveTo(line, marker.end);
      const { width } = indentOf(line);
      const spacing = marker.empty || width > 4 ? 1 : width;
      openContainer(reader, depth, "list", {
        colons: 0,
        empty: marker.empty,
        last: "none",
        listType: text.charCodeAt(marker.end - 1),
        nest,
        offset: line.column - outer + spacing,
        quote: false,
      });
      reader.emptyThenBlank = false;
      depth += 1;
      if (!marker.empty) {
        skip(line, spacing);
      }
      continues = false;
      indent = indentOf(line);
    }

    let ends = depth > matched;
    let heading = false;
    let prose = false;
    if (alone) {
      ends = true;
      heading = true;
    } else if (indent.at >= end || thematic) {
      ends = true;
    } else if (indent.width >= 4 && !continues) {
      indentedOpen = true;
      start = at;
      last = next;
    } else if (indent.width <= 3) {
      const opener = fenceOpener(text, indent.at, end);
      if (opener !== undefined) {
        fence = opener;
        start = at;
      } else if (isATXHeading(text, indent.at, end)) {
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
    const lazy = prose && continues;
    if (lazy && holdsQuoteMarker(text, at, line.at)) {
      quoted.push({ start: at, text: line.at });
    }
    if (!lazy) {
      reader.stack.length = depth;
    }
    if (indent.at >= end) {
      reader.code.live &&= depth === matched && depth >= reader.code.depth;
      reader.code.since = Math.max(reader.code.since, reader.row);
    } else if (indentedOpen) {
      const before = depth === 0 ? reader.last : (reader.stack[depth - 1]?.last ?? "none");
      reader.code.live = true;
      reader.code.depth = depth;
      reader.code.since = BLANK_ROW;
      reader.code.holdsLists =
        before === "list" || (before === "quote" && reader.before !== BLANK_ROW);
      hold(reader, depth, "other");
    } else if (lazy) {
      reader.table ||= isTableDelimiterRow(text, line.at, end);
    } else {
      reader.code.live = false;
      reader.table = false;
      hold(reader, depth, "other");
    }
    reader.paragraph = prose;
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

function lastBacktickRuns(text: string, from: number, to: number): Map<number, number> {
  const last = new Map<number, number>();
  for (let at = text.indexOf("`", from); at >= 0 && at < to; ) {
    const end = runEnd(text, at, to, BACKTICK);
    last.set(end - at, at);
    at = text.indexOf("`", end);
  }
  return last;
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
type CloserKind =
  | typeof COMMENT_CLOSER
  | typeof INSTRUCTION_CLOSER
  | typeof CDATA_CLOSER
  | typeof DECLARATION_CLOSER;

const EMAIL_SYMBOLS = new Set(Array.from(".!#$%&'*+/=?^_`{|}~-", (symbol) => symbol.charCodeAt(0)));

const ATTRIBUTE_NAME_SYMBOLS = new Set(Array.from("_.:-", (symbol) => symbol.charCodeAt(0)));

const UNQUOTED_VALUE_ENDS = new Set(Array.from(" \t\n\r\"'=<>`", (symbol) => symbol.charCodeAt(0)));

interface HTMLReader {
  readonly text: string;
  readonly quoted: readonly QuotedLine[];
  readonly searchedFrom: number[];
  readonly found: number[];
}

function isASCIILetter(character: number): boolean {
  return (character >= 0x61 && character <= 0x7a) || (character >= 0x41 && character <= 0x5a);
}

function isASCIIAlphanumeric(character: number): boolean {
  return isASCIILetter(character) || (character >= DIGIT_ZERO && character <= DIGIT_NINE);
}

function constructEnd(html: HTMLReader, at: number, to: number): number {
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

function appendParagraphSpans(
  html: HTMLReader,
  from: number,
  to: number,
  found: CodeRange[]
): void {
  const { text } = html;
  let lastRuns: Map<number, number> | undefined;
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
    const closer =
      lastRuns !== undefined && (lastRuns.get(width) ?? -1) < opener
        ? -1
        : nextBacktickRun(text, opener, to, width);
    if (closer < 0) {
      lastRuns ??= lastBacktickRuns(text, opener, to);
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
    const at = breaks[middle];
    if (at !== undefined && at <= from) {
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
  for (let index = breakAfter(breaks, from); ; index++) {
    const at = breaks[index];
    if (at === undefined || at >= to) {
      break;
    }
    appendParagraphSpans(html, start, at, found);
    start = at;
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
    if (range === undefined) {
      break;
    }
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
