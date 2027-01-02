const FRONT_MATTER_FENCE = /^---[ \t]*$/;

const BYTE_ORDER_MARK = "\uFEFF";

export interface TypedOpenerFrame {
  readonly colons: number;
  readonly name: string;
}

export interface BlockReading<F extends TypedOpenerFrame> {
  readonly frontMatter: boolean;
  readonly wholeText: boolean;
  readonly bodies: boolean;
  readonly typedOpener: (text: string) => F | undefined;
}

export interface AskBlockLines<F extends TypedOpenerFrame> {
  readonly opener: string;
  readonly frame: F;
  readonly body: readonly string[];
  readonly line: number;
  readonly end: number | undefined;
  readonly contained: boolean;
}

type ReadAskBlock<F extends TypedOpenerFrame> = AskBlockLines<F> & { end: number | undefined };

export function readAskBlocks<F extends TypedOpenerFrame>(
  lines: readonly string[],
  reading: BlockReading<F>
): AskBlockLines<F>[] {
  const text = reading.wholeText ? withoutLeadingMark(lines) : lines;
  const frontMatter = reading.frontMatter ? frontMatterEnd(text) : { end: 0, unclosed: false };
  const scan: BlockScan<F> = {
    lines: text.slice(frontMatter.end),
    offset: frontMatter.end,
    index: 0,
    opened: [],
    typedOpener: reading.typedOpener,
    bodies: reading.bodies,
    asks: [],
    emptyItemWithBlankLines: false,
    skipList: false,
    unclosedFrontMatter: frontMatter.unclosed,
  };
  const document: ScanBlock = {
    kind: "document",
    parent: undefined,
    previous: undefined,
    children: 0,
    last: undefined,
  };
  for (const [index, text] of scan.lines.entries()) {
    scan.index = index;
    readScanLine(scan, document, new ScanLine(text));
  }
  return scan.asks;
}

function withoutLeadingMark(lines: readonly string[]): readonly string[] {
  const first = lines[0];
  return first?.startsWith(BYTE_ORDER_MARK) === true
    ? [first.slice(BYTE_ORDER_MARK.length), ...lines.slice(1)]
    : lines;
}

function frontMatterEnd(lines: readonly string[]): { end: number; unclosed: boolean } {
  if (!FRONT_MATTER_FENCE.test(lines[0] ?? "")) return { end: 0, unclosed: false };
  const close = lines.findIndex((line, index) => index > 0 && FRONT_MATTER_FENCE.test(line));
  return close < 0 ? { end: 0, unclosed: true } : { end: close + 1, unclosed: false };
}

interface BlockScan<F extends TypedOpenerFrame = TypedOpenerFrame> {
  readonly lines: readonly string[];
  readonly offset: number;
  index: number;
  readonly opened: ScanBlock[];
  readonly typedOpener: (text: string) => F | undefined;
  readonly bodies: boolean;
  readonly asks: ReadAskBlock<F>[];
  emptyItemWithBlankLines: boolean;
  skipList: boolean;
  readonly unclosedFrontMatter: boolean;
}

interface ScanBlockBase {
  readonly parent: ScanBlock | undefined;
  readonly previous: ScanBlock | undefined;
  children: number;
  last: ScanBlock | undefined;
}

type ScanBlock =
  | (ScanBlockBase & { readonly kind: "document" | "quote" | "footnote" | "leaf" })
  | (ScanBlockBase & {
      readonly kind: "paragraph";
      lastLine: number;
      table: boolean;
    })
  | (ScanBlockBase & {
      readonly kind: "code";
      lastLine: number;
      readonly blankBefore: boolean;
    })
  | (ScanBlockBase & { readonly kind: "list"; readonly marker: string })
  | (ScanBlockBase & {
      readonly kind: "item";
      readonly offset: number;
    })
  | (ScanBlockBase & {
      readonly kind: "typed";
      readonly fence: number;
      readonly indent: number;
      readonly body: string[] | undefined;
      readonly ask: { end: number | undefined } | undefined;
    })
  | (ScanBlockBase & { readonly kind: "fence"; readonly char: string; readonly length: number })
  | (ScanBlockBase & { readonly kind: "html"; readonly closes: Closes });

type Continuation = "close" | "continue" | "children";

function nextColumn(column: number, char: string): number {
  return char === "\t" ? column + 4 - (column % 4) : column + 1;
}

class ScanLine {
  readonly text: string;
  #pos = 0;
  #start = 0;
  #column = 0;

  constructor(text: string) {
    this.text = text;
  }

  get column(): number {
    return this.#column;
  }

  columnAt(index: number): number {
    let column = this.#start;
    for (let at = this.#pos; at < index; at++) column = nextColumn(column, this.text.charAt(at));
    return column;
  }

  #afterSpaces(index: number): number {
    let end = index;
    while (end < this.text.length && (this.text[end] === " " || this.text[end] === "\t")) end++;
    return end;
  }

  spacesAt(index: number): number {
    return this.columnAt(this.#afterSpaces(index)) - this.columnAt(index);
  }

  indent(): { width: number; at: number } {
    const at = this.#afterSpaces(this.#pos);
    return { width: this.columnAt(at) - this.#column, at };
  }

  blank(): boolean {
    return this.indent().at === this.text.length;
  }

  skip(columns: number): void {
    this.#column += columns;
    while (this.#pos < this.text.length) {
      const next = nextColumn(this.#start, this.text.charAt(this.#pos));
      if (next > this.#column) return;
      this.#pos++;
      this.#start = next;
    }
  }

  advanceTo(index: number): void {
    this.#start = this.columnAt(index);
    this.#pos = index;
    this.#column = this.#start;
  }

  takeAll(): void {
    this.#pos = this.text.length;
    this.#start = this.#column;
  }

  tabbedBefore(index: number): boolean {
    const from = this.#column > this.#start ? this.#pos + 1 : this.#pos;
    return this.text.slice(from, Math.max(from, index)).includes("\t");
  }

  rest(): string {
    if (this.#pos < this.text.length && this.#start < this.#column) {
      return (
        " ".repeat(this.columnAt(this.#pos + 1) - this.#column) + this.text.slice(this.#pos + 1)
      );
    }
    return this.text.slice(this.#pos);
  }
}

function readScanLine(scan: BlockScan, document: ScanBlock, line: ScanLine): void {
  if (scan.opened.length === 0) {
    if (!line.blank()) openScanBlocks(scan, document, line);
    return;
  }
  const lastIndex = scan.opened.length - 1;
  for (let index = 0; index <= lastIndex; index++) {
    const block = scan.opened[index] as ScanBlock;
    if (block.kind !== "paragraph") {
      const continuation = continueScanBlock(scan, block, line);
      if (continuation === "children" && index === lastIndex) {
        openScanBlocks(scan, block, line);
        return;
      }
      if (continuation !== "close") continue;
    }
    if (openScanBlocks(scan, scan.opened[index - 1] ?? document, line) !== "paragraph") {
      scan.opened.splice(index, lastIndex - index + 1);
    }
    return;
  }
}

function openScanBlocks(
  scan: BlockScan,
  parent: ScanBlock,
  line: ScanLine
): "opened" | "paragraph" | "none" {
  const continuable = scan.opened.at(-1)?.kind === "paragraph";
  let result: "opened" | "none" = "none";
  for (let into = parent; ; ) {
    const { width, at } = line.indent();
    if (at === line.text.length) break;
    const char = line.text.charAt(at);
    const interrupting = continuable && result === "none";
    let opened: { block: ScanBlock; children: boolean } | undefined;
    for (const parser of SCAN_PARSERS) {
      if (parser.triggers !== undefined && !parser.triggers.includes(char)) continue;
      if (interrupting && !parser.interrupts) continue;
      if (width > 3 && !parser.indented) continue;
      opened = parser.open(scan, into, line, width, at, interrupting);
      if (opened !== undefined) break;
    }
    if (opened === undefined) break;
    into.children++;
    into.last = opened.block;
    scan.opened.push(opened.block);
    result = "opened";
    if (!opened.children) break;
    into = opened.block;
  }
  const last = scan.opened.at(-1);
  if (result === "none" && last?.kind === "paragraph" && !line.blank()) {
    if (TABLE_DELIMITER_ROW.test(line.rest())) last.table = true;
    last.lastLine = scan.index;
    return "paragraph";
  }
  return result;
}

interface ScanParser {
  readonly triggers?: string;
  readonly interrupts: boolean;
  readonly indented: boolean;
  open(
    scan: BlockScan,
    parent: ScanBlock,
    line: ScanLine,
    width: number,
    at: number,
    interrupting: boolean
  ): { block: ScanBlock; children: boolean } | undefined;
}

function under(parent: ScanBlock): ScanBlockBase {
  return { parent, previous: parent.last, children: 0, last: undefined };
}

function leafAt(parent: ScanBlock, line: ScanLine): { block: ScanBlock; children: boolean } {
  line.takeAll();
  return { block: { kind: "leaf", ...under(parent) }, children: false };
}

function frontMatterHolds(scan: BlockScan, parent: ScanBlock): boolean {
  return scan.unclosedFrontMatter && parent.kind === "document";
}

function contained(block: ScanBlock | undefined): boolean {
  for (let node = block; node !== undefined; node = node.parent) {
    if (node.kind === "quote" || node.kind === "item" || node.kind === "footnote") return true;
  }
  return false;
}

type Closes = (line: string) => boolean;

const holding =
  (mark: string): Closes =>
  (line) =>
    line.includes(mark);

const blankCloses: Closes = (line) => /^[ \t\r\n]*$/.test(line);

const rawElementCloses: Closes = (line) => /<\/(?:script|pre|style|textarea)>/i.test(line);

const RAW_ELEMENT_OPENS = /^<(?:script|pre|style|textarea)(?:[\t\n\f\r ].*|>.*|\/>.*|)$/is;

const HTML_ATTRIBUTES =
  "(?:[\\r \\t]+[a-zA-Z_:][a-zA-Z0-9:._-]*(?:[\\r \\t]*=[\\r \\t]*(?:[^\"'=<>`\\x00-\\x20]+|'[^']*'|\"[^\"]*\"))?)*";

const LONE_TAG_OPENS = new RegExp(`^<(/ *)?([a-zA-Z]+[a-zA-Z0-9\\-]*)(${HTML_ATTRIBUTES}) */?> *$`);

const ELEMENT_OPENS = /^<(?:\/ *)?([a-zA-Z]+[a-zA-Z0-9-]*)(?: .*|>.*|\/>.*|)$/s;

const HTML_BLOCK_ELEMENTS = new Set(
  (
    "address article aside base basefont blockquote body caption center col colgroup dd details " +
    "dialog dir div dl dt fieldset figcaption figure footer form frame frameset h1 h2 h3 h4 h5 h6 " +
    "head header hr html iframe legend li link main menu menuitem meta nav noframes ol optgroup " +
    "option p param search section summary table tbody td tfoot th thead title tr track ul"
  ).split(" ")
);

function htmlBlockCloses(text: string, inParagraph: boolean): Closes | undefined {
  const line = text.endsWith("\r") ? text.slice(0, -1) : text;
  if (line.length < 2 || !line.startsWith("<")) return undefined;
  if (RAW_ELEMENT_OPENS.test(line)) return rawElementCloses;
  if (line.startsWith("<!--")) return holding("-->");
  if (line[1] === "?") return holding("?>");
  if (line.startsWith("<![CDATA[")) return holding("]]>");
  if (line[1] === "!") return /^[A-Za-z]/.test(line.charAt(2)) ? holding(">") : undefined;
  const element = ELEMENT_OPENS.exec(line)?.[1]?.toLowerCase();
  if (element !== undefined && HTML_BLOCK_ELEMENTS.has(element)) return blankCloses;
  const tag = LONE_TAG_OPENS.exec(line);
  if (tag === null) return undefined;
  const [, slash, written = "", attributes] = tag;
  const name = written.toLowerCase();
  if (HTML_BLOCK_ELEMENTS.has(name)) return blankCloses;
  const closingWithAttributes = slash === "/" && attributes !== "";
  if (inParagraph || name === "script" || name === "style" || name === "pre") return undefined;
  return closingWithAttributes ? undefined : blankCloses;
}

const SCAN_PARSERS: readonly ScanParser[] = [
  {
    triggers: "-=",
    interrupts: true,
    indented: false,
    open(scan, parent, line, _width, at) {
      const last = scan.opened.at(-1);
      if (last?.kind !== "paragraph" || last.parent !== parent) return undefined;
      return setextUnderline(line.text.slice(at)) ? leafAt(parent, line) : undefined;
    },
  },
  {
    triggers: "-*_",
    interrupts: true,
    indented: false,
    open: (_scan, parent, line, _width, at) =>
      thematicBreak(line.text.slice(at)) ? leafAt(parent, line) : undefined,
  },
  {
    triggers: "-+*0123456789",
    interrupts: true,
    indented: false,
    open(scan, parent, line) {
      const last = scan.opened.at(-1);
      if (last?.kind === "list" || scan.skipList) {
        scan.skipList = false;
        return undefined;
      }
      const marker = listMarker(line);
      if (marker === undefined || frontMatterHolds(scan, parent)) return undefined;
      if (marker.empty || (marker.number !== undefined && marker.number !== "1")) {
        if (last?.kind === "paragraph" && last.parent === parent) return undefined;
        if (interruptsOpenBlock(scan, parent)) return undefined;
      }
      scan.emptyItemWithBlankLines = false;
      return { block: { kind: "list", marker: marker.char, ...under(parent) }, children: true };
    },
  },
  {
    triggers: "-+*0123456789",
    interrupts: true,
    indented: false,
    open(scan, parent, line) {
      if (parent.kind !== "list") return undefined;
      const previous = parent.last?.kind === "item" ? parent.last.offset : 0;
      const marker = listMarker(line);
      if (marker === undefined || marker.indent - previous > 3) return undefined;
      scan.emptyItemWithBlankLines = false;
      const after = line.spacesAt(marker.end);
      const spacing = marker.empty || after > 4 ? 1 : after;
      const offset = line.columnAt(marker.end) - line.column + spacing;
      const item: ScanBlock = { kind: "item", offset, ...under(parent) };
      if (marker.empty) return { block: item, children: false };
      line.advanceTo(marker.end);
      line.skip(spacing);
      return { block: item, children: true };
    },
  },
  {
    interrupts: false,
    indented: true,
    open(scan, parent, line, width) {
      if (width < 4) return undefined;
      line.skip(4);
      const previous = scan.lines[scan.index - 1];
      const block: ScanBlock = {
        kind: "code",
        lastLine: scan.index,
        blankBefore: previous === undefined || /^[ \t]*$/.test(previous),
        ...under(parent),
      };
      return { block, children: false };
    },
  },
  {
    triggers: "#",
    interrupts: true,
    indented: false,
    open: (_scan, parent, line, _width, at) =>
      /^#{1,6}(?:[ \t]|$)/.test(line.text.slice(at)) ? leafAt(parent, line) : undefined,
  },
  {
    triggers: "`~",
    interrupts: true,
    indented: false,
    open(_scan, parent, line, _width, at) {
      const char = line.text.charAt(at);
      const length = runOf(line.text, at, char);
      if (length < 3) return undefined;
      if (char === "`" && line.text.slice(at + length).includes("`")) return undefined;
      line.takeAll();
      return { block: { kind: "fence", char, length, ...under(parent) }, children: false };
    },
  },
  {
    triggers: ">",
    interrupts: true,
    indented: false,
    open: (scan, parent, line) =>
      !frontMatterHolds(scan, parent) && quoteMarker(line)
        ? { block: { kind: "quote", ...under(parent) }, children: true }
        : undefined,
  },
  {
    triggers: ":",
    interrupts: true,
    indented: false,
    open: (scan, parent, line, _width, at) =>
      refusedDirective(scan, line.text.slice(at)) ? leafAt(parent, line) : undefined,
  },
  {
    triggers: ":",
    interrupts: true,
    indented: false,
    open(scan, parent, line, width, at) {
      const text = line.text.slice(at);
      const frame = scan.typedOpener(text);
      if (frame === undefined || frontMatterHolds(scan, parent)) return undefined;
      let body: string[] | undefined;
      let ask: ReadAskBlock<TypedOpenerFrame> | undefined;
      if (frame.name === "ask") {
        body = scan.bodies ? [] : undefined;
        ask = {
          opener: text,
          frame,
          body: body ?? [],
          line: scan.offset + scan.index,
          end: undefined,
          contained: contained(parent),
        };
        scan.asks.push(ask);
      }
      line.takeAll();
      const block: ScanBlock = {
        kind: "typed",
        fence: frame.colons,
        indent: width,
        body,
        ask,
        ...under(parent),
      };
      return { block, children: true };
    },
  },
  {
    triggers: "[",
    interrupts: true,
    indented: false,
    open(scan, parent, line, _width, at) {
      const label = footnoteLabelEnd(line.text, at);
      if (label === undefined || frontMatterHolds(scan, parent)) return undefined;
      const content = line.text.slice(label).search(/[^ \t]/);
      line.advanceTo(content < 0 ? label : label + content);
      return { block: { kind: "footnote", ...under(parent) }, children: true };
    },
  },
  {
    triggers: "<",
    interrupts: true,
    indented: false,
    open(_scan, parent, line, _width, at, interrupting) {
      if (line.tabbedBefore(at)) return undefined;
      const text = line.text.slice(at);
      const closes = htmlBlockCloses(text, interrupting);
      if (closes === undefined) return undefined;
      if (closes(text)) return leafAt(parent, line);
      line.takeAll();
      return { block: { kind: "html", closes, ...under(parent) }, children: false };
    },
  },
  {
    interrupts: false,
    indented: false,
    open: (scan, parent, line) => {
      const block: ScanBlock = {
        kind: "paragraph",
        lastLine: scan.index,
        table: false,
        ...under(parent),
      };
      line.takeAll();
      return { block, children: false };
    },
  },
];

function interruptsOpenBlock(scan: BlockScan, parent: ScanBlock): boolean {
  let previous = parent.last;
  const opensContainers = previous === undefined;
  let node: ScanBlock | undefined = parent;
  while (previous === undefined && node !== undefined && node.kind !== "document") {
    previous = node.previous;
    node = node.parent;
  }
  if (previous?.kind === "paragraph") {
    return opensContainers && !previous.table && scan.index - previous.lastLine <= 1;
  }
  if (previous?.kind !== "code") return false;
  if (previous.previous?.kind === "list") return false;
  if (previous.previous?.kind === "quote" && !previous.blankBefore) return false;
  return scan.lines
    .slice(previous.lastLine + 1, scan.index)
    .every((row) => /^[ \t]*$/.test(row) || (!opensContainers && /^[ \t>]*$/.test(row)));
}

const TABLE_DELIMITER_ROW =
  /^(?=.*\|)[ \t]*(?:\|[ \t]*)?:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*(?:\|[ \t]*)?$/;

function continueScanBlock(scan: BlockScan, block: ScanBlock, line: ScanLine): Continuation {
  switch (block.kind) {
    case "quote":
      return quoteMarker(line) ? "children" : "close";
    case "list":
      return continueList(scan, block, line);
    case "item":
      return continueItem(scan, block, line);
    case "footnote": {
      if (line.blank()) return "children";
      const { width } = line.indent();
      if (width < 4) return "close";
      line.skip(4);
      return "children";
    }
    case "typed": {
      const { width, at } = line.indent();
      if (width < 4 && at < line.text.length && fenceColons(line.text.slice(at)) >= block.fence) {
        if (block.ask !== undefined) block.ask.end = scan.offset + scan.index;
        line.takeAll();
        return "close";
      }
      if (at < line.text.length) line.skip(Math.min(width, block.indent));
      block.body?.push(line.rest());
      return "children";
    }
    case "fence": {
      const { width, at } = line.indent();
      if (width < 4) {
        const length = runOf(line.text, at, block.char);
        if (length >= block.length && /^[ \t]*$/.test(line.text.slice(at + length))) {
          line.takeAll();
          return "close";
        }
      }
      line.takeAll();
      return "continue";
    }
    case "html": {
      const closes = block.closes(line.rest());
      line.takeAll();
      return closes ? "close" : "continue";
    }
    case "code": {
      if (line.blank()) return "continue";
      if (line.indent().width < 4) return "close";
      block.lastLine = scan.index;
      line.takeAll();
      return "continue";
    }
    default:
      return block.kind === "document" ? "children" : "close";
  }
}

function continueList(
  scan: BlockScan,
  list: ScanBlock & { kind: "list" },
  line: ScanLine
): Continuation {
  const last = list.last;
  if (line.blank()) {
    if (last === undefined || last.children === 0) scan.emptyItemWithBlankLines = true;
    return "children";
  }
  const { width, at } = line.indent();
  const continuation = continueListAt(scan, list, line, width, at);
  const before = scan.lines[scan.index - 1] ?? "";
  if (
    continuation === "close" &&
    last?.kind === "item" &&
    last.children === 0 &&
    width >= last.offset &&
    !/^[ \t>]*$/.test(before)
  ) {
    return "children";
  }
  return continuation;
}

function continueListAt(
  scan: BlockScan,
  list: ScanBlock & { kind: "list" },
  line: ScanLine,
  width: number,
  at: number
): Continuation {
  const last = list.last;
  const lastIsEmpty = last === undefined || last.children === 0;
  const offset = last?.kind === "item" ? last.offset : 0;
  if (width < offset || lastIsEmpty) {
    if (width < 4) {
      const marker = listMarker(line);
      if (marker !== undefined && marker.indent - offset < 4) {
        if (marker.char !== list.marker) return "close";
        const fromMarker = line.text.slice(at);
        const heading = scan.opened.at(-1)?.kind === "paragraph" && setextUnderline(fromMarker);
        if (thematicBreak(fromMarker) && !heading) return "close";
        return "children";
      }
    }
    if (!lastIsEmpty) return "close";
  }
  if (lastIsEmpty && width < offset) return "close";
  if (scan.emptyItemWithBlankLines) return "close";
  return "children";
}

function continueItem(
  scan: BlockScan,
  item: ScanBlock & { kind: "item" },
  line: ScanLine
): Continuation {
  const { width } = line.indent();
  if (line.blank()) {
    line.skip(Math.min(width, item.offset));
    return "children";
  }
  const isEmpty = item.children === 0 && scan.emptyItemWithBlankLines;
  if ((isEmpty || width < item.offset) && width < 4) {
    if (listMarker(line) !== undefined) {
      scan.skipList = true;
      return "close";
    }
    if (!isEmpty) return "close";
  }
  line.skip(Math.min(width, item.offset));
  return "children";
}

interface ListMarker {
  readonly indent: number;
  readonly end: number;
  readonly char: string;
  readonly number: string | undefined;
  readonly empty: boolean;
}

function listMarker(line: ScanLine): ListMarker | undefined {
  const { width, at } = line.indent();
  if (width > 3) return undefined;
  const { text } = line;
  const first = text.charAt(at);
  let end = at;
  let number: string | undefined;
  if (first === "-" || first === "*" || first === "+") {
    end = at + 1;
  } else {
    while (end < text.length && end - at <= 9 && /[0-9]/.test(text.charAt(end))) end++;
    const delimiter = text.charAt(end);
    if (end === at || end - at > 9 || (delimiter !== "." && delimiter !== ")")) return undefined;
    number = text.slice(at, end);
    end++;
  }
  const after = text.charAt(end);
  if (end < text.length && after !== " " && after !== "\t") return undefined;
  return {
    indent: width,
    end,
    char: text.charAt(end - 1),
    number,
    empty: /^[ \t]*$/.test(text.slice(end)),
  };
}

function quoteMarker(line: ScanLine): boolean {
  const { width, at } = line.indent();
  if (width > 3 || line.text.charAt(at) !== ">") return false;
  line.advanceTo(at + 1);
  const next = line.text.charAt(at + 1);
  if (next === " " || next === "\t") line.skip(1);
  return true;
}

const ASCII_PUNCTUATION = /^[\x21-\x2f\x3a-\x40\x5b-\x60\x7b-\x7e]$/;

function footnoteLabelEnd(text: string, at: number): number | undefined {
  if (!text.startsWith("[^", at)) return undefined;
  let close = at + 2;
  for (; close < text.length && text[close] !== "]"; close++) {
    if (text[close] === "[") return undefined;
    if (text[close] === "\\" && ASCII_PUNCTUATION.test(text.charAt(close + 1))) close++;
  }
  if (text.charAt(close + 1) !== ":" || /^[ \t\r]*$/.test(text.slice(at + 2, close))) {
    return undefined;
  }
  return close + 2;
}

function refusedDirective(scan: BlockScan, text: string): boolean {
  if (text.startsWith(":::")) return text !== ":::" && scan.typedOpener(text) === undefined;
  if (text.startsWith("::")) return directiveNameChar(text.charAt(2));
  return text.startsWith(":") && directiveNameChar(text.charAt(1)) && text.includes("{");
}

function thematicBreak(text: string): boolean {
  const marks = text.replace(/[ \t]/g, "");
  return marks.length >= 3 && /^(?:\*+|-+|_+)$/.test(marks);
}

function setextUnderline(text: string): boolean {
  return /^(?:=+|-+)[ \t]*$/.test(text);
}

let fenceCharactersRead = 0;

export function fenceColonsReads(): number {
  return fenceCharactersRead;
}

function fenceColons(text: string): number {
  let read = 0;
  let start = 0;
  for (; start < text.length; start++) {
    read++;
    if (text[start] !== " " && text[start] !== "\t") break;
  }
  let end = text.length;
  for (; end > start; end--) {
    read++;
    if (text[end - 1] !== " " && text[end - 1] !== "\t") break;
  }
  let colons = start;
  for (; colons < end; colons++) {
    read++;
    if (text[colons] !== ":") break;
  }
  fenceCharactersRead += read;
  return colons === end && end > start ? end - start : 0;
}

export function runOf(text: string, index: number, char: string): number {
  let end = index;
  while (text.charAt(end) === char) end++;
  return end - index;
}

export function directiveNameChar(char: string): boolean {
  return /^[A-Za-z0-9_-]$/.test(char);
}
