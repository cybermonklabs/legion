import { typedBlockOpening } from "./dispatch-block-ref";

import { constructEnd, HTML_CLOSERS, type HTMLReader, type QuotedLine } from "./code-ranges-html";
import {
  ASTERISK,
  BACKSLASH,
  BACKTICK,
  BYTE_ORDER_MARK,
  CARET,
  CLOSE_BRACKET,
  CLOSE_PAREN,
  COLON,
  DIGIT_NINE,
  DIGIT_ZERO,
  EQUALS,
  GREATER_THAN,
  HYPHEN,
  type Indent,
  indentOf,
  isASCIIPunctuation,
  isBlank,
  isBlankLabel,
  isSpaceAt,
  LESS_THAN,
  type Line,
  lineEnd,
  moveTo,
  NUMBER_SIGN,
  nextLine,
  OPEN_BRACKET,
  PERIOD,
  PLUS,
  runEnd,
  SPACE,
  skip,
  TAB,
  TILDE,
  takeQuoteMarker,
  UNDERSCORE,
} from "./code-ranges-lines";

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

const MAX_BLOCK_NESTING = 100;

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

function holdsQuoteMarker(text: string, at: number, end: number): boolean {
  for (let index = at; index < end; index += 1) {
    if (text.charCodeAt(index) === GREATER_THAN) {
      return true;
    }
  }
  return false;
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
