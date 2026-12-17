import { boundBlockNesting } from "@legion/proof-editor/block-nesting";
import { TEXTAREA_BLOCK_EXTENSIONS } from "@legion/proof-editor/textarea-block-reading";
import { fromMarkdown, type Options, type Transform } from "mdast-util-from-markdown";
import { parse, postprocess, preprocess } from "micromark";

/**
 * The one parse of a box's Markdown that the list keys read: micromark's events, with the columns
 * the parser gives each item, the pieces each line holds before its block's content, and the
 * line arithmetic every reading of them shares. The box's reading of its whole text is built on
 * it (`boxBlocks`).
 */

boundBlockNesting();

export type Block = Parameters<Transform>[0]["children"][number];
export type Item = Extract<Block, { type: "listItem" }>;

export type List = Extract<Block, { type: "list" }>;

/** A node of a paragraph's words: text, or a mark, picture, tag or line break around or among
 *  them. */
export type Inline = Extract<Block, { type: "paragraph" }>["children"][number];

/** The fence of the code block whose place starts at `code` in `text`, three or more backticks or
 *  tildes; undefined for indented code, whose place starts at its indent, where no fence stands. */
export function codeFence(text: string, code: number): string | undefined {
  return /^(`{3,}|~{3,})/.exec(text.slice(code, lineEndAt(text, code)))?.[0];
}

/** The blocks micromark reads in `markdown` with the box's extensions, tables included, with no
 *  probe and no item columns: the newline key judges the text it writes with them, as the box
 *  reads every block of a text. */
export function markdownBlocks(markdown: string): readonly Block[] {
  return fromMarkdown(markdown, TEXTAREA_BLOCK_EXTENSIONS).children;
}

/** The words of the paragraph among `blocks`, or inside the blocks that hold blocks, that starts
 *  at `at`, and whether it opens the marker line of `item`, the item that holds `blocks`. */
export function paragraphAt(
  blocks: readonly Block[],
  at: number,
  item: Block | undefined
): { readonly words: readonly Inline[]; readonly opensItem: boolean } | undefined {
  for (const [index, block] of blocks.entries()) {
    if (block.type === "paragraph" && block.position?.start.offset === at) {
      const line = item?.position?.start.line;
      return {
        opensItem: index === 0 && line === block.position.start.line,
        words: block.children,
      };
    }
    const inner =
      block.type !== "paragraph" && "children" in block
        ? paragraphAt(
            block.children as readonly Block[],
            at,
            block.type === "listItem" ? block : undefined
          )
        : undefined;
    if (inner !== undefined) return inner;
  }
  return undefined;
}

type DocumentEntry = ReturnType<typeof parse>["constructs"]["document"][string];
type Construct = Exclude<DocumentEntry, unknown[] | undefined>;
type Resolver = NonNullable<Construct["resolve"]>;
type Event = Parameters<Resolver>[0][number];
type Tokenizer = Parameters<Resolver>[1];
type Token = Event[1];
type Chunks = Parameters<Tokenizer["write"]>[0];

/** A part of a line before its block's content, as micromark reads it (`sourceLine`): a quote's
 *  `>` (`quote`), an item's number and marker (`list`), a footnote definition's label with the
 *  blanks before it, its colon and the blanks after them, on the definition's first line (`label`),
 *  kept as written, which a new line of the definition writes as the four columns of a later line,
 *  as no later line takes the label's indent, or a run of spaces and tabs (`space`). A run is the
 *  blank a quote takes after its `>` (`quoteSpace`), the columns an open item takes on a later line
 *  (`itemIndent`), the indent of an HTML block's first line, which micromark reads as part of the
 *  block (`html`), the four columns a footnote's definition takes on a later line (`footnote`), or
 *  any other: the indent before a container or a leaf, a leaf's own included, and the blanks after
 *  a marker. `start` and `end` are its bytes in the text: where two pieces share a tab, the first
 *  holds the tab and the second's columns hold no byte. `bytes` is what they hold. `width`, of a
 *  marker, is the columns from its start to its item's content, as the parser sets them, and of
 *  any other piece its own columns. */
export interface PrefixPiece {
  readonly kind: "quote" | "list" | "label" | "space";
  readonly role?: "quoteSpace" | "itemIndent" | "html" | "footnote";
  readonly start: number;
  readonly end: number;
  readonly bytes: string;
  /** An HTML indent's characters in the block's value: unlike `bytes`, they include the virtual
   *  spaces of a tab whose byte a container took. */
  readonly valueLength?: number;
  readonly column: number;
  readonly columns: number;
  readonly width: number;
}

/** A line of the text as the box reads it (`sourceLine`): where it starts and ends, its pieces
 *  before its block's content, in order, where that content starts and its column, the columns of a
 *  tab that its last piece cuts and the content holds (`remainder`), and whether code or an HTML
 *  block holds the line (`verbatim`). Leading blanks inside an inline code token are content,
 *  not structural pieces; `codeBlanks` measures them without making the shared writer move them.
 *  Its `columnsAt` counts columns before a source byte offset, including any virtual columns of
 *  a tab that the containers cut, so a caret before the first word has an exact code column. */
export interface SourceLine {
  readonly start: number;
  readonly end: number;
  readonly pieces: readonly PrefixPiece[];
  readonly contentStart: number;
  readonly contentColumn: number;
  readonly remainder: number;
  readonly verbatim: boolean;
  readonly codeBlanks?: {
    readonly end: number;
    readonly columns: number;
    readonly columnsAt: (offset: number) => number;
  };
}

/** The box's reading of a text (`textarea-list-box-reading.ts`): its blocks, each line's pieces
 *  before its block's content, micromark's own tree and the lines of the box's own empty items. */
export interface Reading {
  readonly blocks: readonly Block[];
  readonly lines: ReadonlyMap<number, SourceLine>;
  /** The blocks as micromark reads them, before `blocks` takes in the box's own empty items. */
  readonly tree: readonly Block[];
  /** Where each line starts that `blocks` reads as a chain of empty items under an item's words
   *  and `tree` does not. */
  readonly chains: ReadonlySet<number>;
}

/** The columns `chunks` span: micromark reads a tab as its own code and one virtual space for each
 *  further column it reaches, so each code is one column. */
function chunkColumns(chunks: Chunks): number {
  let width = 0;
  for (const chunk of chunks) width += typeof chunk === "string" ? chunk.length : 1;
  return width;
}

/** The columns of the indent micromark read right before the marker whose prefix is `prefix`,
 *  which a list's state counts with the marker. */
function indentBefore(events: readonly Event[], prefix: Token): number {
  let at = events.length - 1;
  while (at >= 0 && !(events[at][0] === "enter" && events[at][1] === prefix)) at--;
  for (at--; at >= 0 && events[at][0] === "enter"; at--) {
    const { type } = events[at][1];
    if (type !== "listOrdered" && type !== "listUnordered") break;
  }
  const before = events[at];
  return before?.[0] === "exit" && before[1].type === "linePrefix"
    ? chunkColumns(before[2].sliceStream(before[1]))
    : 0;
}

/** The list construct, and its continuation, with `observe` as a resolver that changes no event
 *  and runs as either succeeds: one wrapped construct for each construct it is given. */
function listObserver(observe: Resolver) {
  const wrapped = new Map<Construct, Construct>();
  return (construct: Construct): Construct => {
    if (construct.name !== "list") return construct;
    const kept = wrapped.get(construct);
    if (kept !== undefined) return kept;
    const continuation = construct.continuation;
    if (continuation === undefined) throw new Error("The list tokenizer has no continuation");
    const observed: Construct = {
      ...construct,
      continuation: { ...continuation, resolve: observe },
      resolve: observe,
    };
    wrapped.set(construct, observed);
    return observed;
  };
}

/** A resolver that keeps in `widths` the columns from each item's marker to its content, by the
 *  token of the marker's prefix, and hands `seen` the tokenizer it runs in: the document's, where
 *  micromark reads lists. */
function widthObserver(widths: WeakMap<Token, number>, seen?: (tokenizer: Tokenizer) => void) {
  const observe: Resolver = (events, context) => {
    seen?.(context);
    const size = context.containerState?.size;
    for (const [kind, token] of events) {
      if (kind === "enter" && token.type === "listItemPrefix" && size !== undefined) {
        widths.set(token, size - indentBefore(context.events, token));
      }
    }
    return events;
  };
  return observe;
}

/** micromark's events for `text`, read with `extensions`, the box's own where none are given
 *  (`TEXTAREA_BLOCK_EXTENSIONS`), and the columns from each item's marker to its content, by the
 *  token of the marker's prefix. The parser holds those columns only in its list's state, which
 *  the list's next item overwrites, so the list construct and its continuation, which go on
 *  tokenizing as they do, get a resolver that changes no event and runs as either succeeds. A
 *  token of a lookahead the parser takes back is kept too, but no event holds it. */
export function readEvents(
  text: string,
  extensions: Options["extensions"] = TEXTAREA_BLOCK_EXTENSIONS.extensions
) {
  const parser = parse({ extensions });
  const widths = new WeakMap<Token, number>();
  const observeList = listObserver(widthObserver(widths));
  const document = parser.constructs.document;
  for (const code of Object.keys(document)) {
    const entry = document[code];
    document[code] = Array.isArray(entry)
      ? entry.map(observeList)
      : entry === undefined
        ? undefined
        : observeList(entry);
  }
  const events = postprocess(parser.document().write(preprocess()(text, undefined, true)));
  return { events, widths };
}

/** micromark's own list constructs, by the code each starts at. */
const LISTS = Object.entries(parse().constructs.document).flatMap(([code, entry]) => {
  const lists = (Array.isArray(entry) ? entry : entry === undefined ? [] : [entry]).filter(
    (construct) => construct.name === "list"
  );
  return lists.length === 0 ? [] : [[code, lists] as const];
});

/** One parse of `source` as the box reads it (`TEXTAREA_BLOCK_EXTENSIONS`): its blocks, and the
 *  events and item columns of that same parse (`readEvents`), which `readLines` reads, so a key
 *  that reads a text reads it once and not twice. The observed list goes in as an extension, which
 *  micromark tries before its own list, so its own runs only where the observed one fails as it
 *  would. The events are the document tokenizer's: micromark finishes them in place, and
 *  `fromMarkdown` compiles the blocks from them without changing them (its patch puts the items'
 *  events in a copy). A text with no list runs no resolver, so it is parsed once more for its
 *  events. */
export function readSource(source: string): SourceRead {
  const widths = new WeakMap<Token, number>();
  let document: Tokenizer | undefined;
  const observeList = listObserver(widthObserver(widths, (tokenizer) => (document ??= tokenizer)));
  const blocks = fromMarkdown(source, {
    ...TEXTAREA_BLOCK_EXTENSIONS,
    extensions: [
      ...(TEXTAREA_BLOCK_EXTENSIONS.extensions ?? []),
      {
        document: Object.fromEntries(LISTS.map(([code, lists]) => [code, lists.map(observeList)])),
      },
    ],
  }).children;
  endEmptyItems(source, blocks);
  if (document === undefined) {
    return { blocks, ...readEvents(source) };
  }
  return { blocks, events: document.events, widths };
}

/** Ends each item of `nodes` that holds nothing on its marker line. micromark ends such an item
 *  only once it has read the prefix a footnote's definition takes on the next line, and so would
 *  end it inside that line. GFM's own reading keeps that end, which changes no block's type,
 *  holder or list there; the keys read an item's lines up to its end (`blockEnd`), and would read
 *  that line as the empty item's. */
function endEmptyItems(source: string, nodes: readonly Block[]): void {
  for (const node of nodes) {
    if (!("children" in node)) continue;
    const children = node.children as readonly Block[];
    const { start, end } = node.position ?? {};
    if (
      node.type === "listItem" &&
      children.length === 0 &&
      start !== undefined &&
      end !== undefined
    ) {
      const lineEnd = lineEndAt(source, start.offset ?? 0);
      if ((end.offset ?? 0) > lineEnd) {
        end.offset = lineEnd;
        end.line = start.line;
        end.column = start.column + lineEnd - (start.offset ?? 0);
      }
    }
    endEmptyItems(source, children);
  }
}

/** One parse of a text as the box reads it (`readSource`): its blocks, micromark's events and
 *  the columns from each item's marker to its content, by the token of the marker's prefix. */
export interface SourceRead {
  readonly blocks: Block[];
  readonly events: Event[];
  readonly widths: WeakMap<Token, number>;
}

/** A token's leading blanks in micromark's chunks, with source bytes and serialized characters
 *  counted separately because virtual columns of a cut tab have no source byte. */
function leadingBlanks(chunks: Chunks, byteLimit = Number.POSITIVE_INFINITY) {
  let columns = 0;
  let bytes = 0;
  for (const chunk of chunks) {
    if (typeof chunk === "string") {
      const blanks = Math.min(/^ */.exec(chunk)?.[0].length ?? 0, byteLimit - bytes);
      columns += blanks;
      bytes += blanks;
      if (blanks < chunk.length) break;
    } else if (chunk === -2 || chunk === -1) {
      if (chunk === -2 && bytes >= byteLimit) break;
      columns++;
      if (chunk === -2) bytes++;
    } else break;
  }
  let virtual = 0;
  while (chunks[virtual] === -1) virtual++;
  return { bytes, columns, valueLength: bytes + virtual };
}

/** What each line of `text` holds as micromark read `source` in `read`: `text` itself, or `text`
 *  with probes put in, whose offsets `original` maps back onto `text` and whose own lines
 *  `inserted` tells apart (`withProbes`). */
export function readLines(
  text: string,
  read: Pick<SourceRead, "events" | "widths">,
  source = text,
  original: (offset: number) => number = (offset) => offset,
  inserted: (offset: number) => boolean = () => false
): Reading["lines"] {
  const { events, widths } = read;
  const starts = [0];
  for (let at = source.indexOf("\n"); at !== -1; at = source.indexOf("\n", at + 1)) {
    starts.push(at + 1);
  }
  interface Facts {
    readonly pieces: PrefixPiece[];
    last?: { readonly index: number; readonly end: number };
    remainder: number;
    verbatim: boolean;
    codeBlanks?: SourceLine["codeBlanks"];
    /** The line's last piece where it is the indent before a block, and where that starts. */
    indent?: { readonly piece: PrefixPiece; readonly start: Token["start"] };
  }
  const facts = new Map<number, Facts>();
  const lineFacts = (line: number) => {
    const start = starts[line - 1];
    if (inserted(start)) return undefined;
    const key = original(start);
    const found = facts.get(key);
    if (found !== undefined) return found;
    const made: Facts = { pieces: [], remainder: 0, verbatim: false };
    facts.set(key, made);
    return made;
  };
  let prefix: Token | undefined;
  for (let index = 0; index < events.length; index++) {
    const [kind, token, context] = events[index];
    if (kind !== "enter") continue;
    const { type } = token;
    if (type === "listItemPrefix") prefix = token;
    if (type === "codeTextData") {
      const found = lineFacts(token.start.line);
      const contentStart = found?.pieces.at(-1)?.end ?? original(starts[token.start.line - 1]);
      if (found !== undefined && original(token.start.offset) === contentStart) {
        const chunks = context.sliceStream(token);
        const blanks = leadingBlanks(chunks);
        if (blanks.columns > 0) {
          found.codeBlanks = {
            columns: blanks.columns,
            columnsAt: (offset) =>
              leadingBlanks(chunks, Math.max(0, offset - contentStart)).columns,
            end: original(token.start.offset + blanks.bytes),
          };
        }
      }
    }
    if (type === "codeFenced" || type === "codeIndented" || type === "htmlFlow") {
      const endsAtLine = token.end.offset === starts[token.end.line - 1];
      const last = token.end.line - (endsAtLine && token.end.line > token.start.line ? 1 : 0);
      for (let line = token.start.line; line <= last; line++) {
        const found = lineFacts(line);
        if (found !== undefined) found.verbatim = true;
      }
    }
    const label = type === "gfmFootnoteDefinitionLabel" ? labelEnd(events, index) : undefined;
    const role =
      type === "blockQuotePrefixWhitespace"
        ? "quoteSpace"
        : type === "listItemIndent"
          ? "itemIndent"
          : type === "htmlFlow"
            ? "html"
            : type === "gfmFootnoteDefinitionIndent"
              ? "footnote"
              : undefined;
    const space =
      role !== undefined || type === "linePrefix" || type === "listItemPrefixWhitespace";
    const marker = type === "listItemMarker" && prefix !== undefined ? prefix : undefined;
    if (!space && marker === undefined && label === undefined && type !== "blockQuoteMarker") {
      continue;
    }
    const found = lineFacts((marker?.start ?? token.start).line);
    if (found === undefined) continue;
    // A definition's label takes the blanks before it as its own: a later line of the definition
    // takes its four columns from where the label's container starts, whatever the label's indent.
    const blanks =
      label !== undefined &&
      found.pieces.at(-1) === found.indent?.piece &&
      found.indent?.piece.end === original(token.start.offset)
        ? found.indent
        : undefined;
    if (blanks !== undefined) found.pieces.pop();
    const start = blanks?.start ?? marker?.start ?? token.start;
    const stop = label ?? token.end;
    let end = stop.offset;
    let columns = chunkColumns(context.sliceStream({ end: stop, start }));
    let valueLength: number | undefined;
    if (role === "html") {
      const indent = leadingBlanks(context.sliceStream(token));
      if (indent.columns === 0) continue;
      columns = indent.columns;
      end = start.offset + indent.bytes;
      valueLength = indent.valueLength;
    }
    const previous = found.pieces.at(-1);
    const column = previous === undefined ? 0 : previous.column + previous.columns;
    const width = marker === undefined ? columns : widths.get(marker);
    if (width === undefined) throw new Error("The parser gave a list marker no content column");
    const piece: PrefixPiece = {
      bytes: source.slice(start.offset, end),
      column,
      columns,
      end: original(end),
      kind:
        marker !== undefined ? "list" : label !== undefined ? "label" : space ? "space" : "quote",
      role,
      start: original(start.offset),
      valueLength,
      width,
    };
    found.pieces.push(piece);
    found.indent = type === "linePrefix" ? { piece, start } : undefined;
    found.last = role === "html" ? undefined : { end, index };
  }
  // The content after a tab the last piece cuts starts with that tab's virtual spaces.
  for (const found of facts.values()) {
    if (found.last === undefined) continue;
    for (let index = found.last.index + 1; index < events.length; index++) {
      const [kind, token, context] = events[index];
      if (kind !== "enter" || token.start.offset < found.last.end) continue;
      if (token.start.offset > found.last.end) break;
      const chunks = context.sliceStream(token);
      if (chunks.length === 0) continue;
      while (chunks[found.remainder] === -1) found.remainder++;
      break;
    }
  }
  const lines = new Map<number, SourceLine>();
  for (let start = 0; ; ) {
    const found = facts.get(start);
    const pieces = found?.pieces ?? [];
    const last = pieces.at(-1);
    lines.set(start, {
      codeBlanks: found?.codeBlanks,
      contentColumn: last === undefined ? 0 : last.column + last.columns,
      contentStart: last?.end ?? start,
      end: lineEndAt(text, start),
      pieces,
      remainder: found?.remainder ?? 0,
      start,
      verbatim: found?.verbatim ?? false,
    });
    const next = text.indexOf("\n", start);
    if (next === -1) break;
    start = next + 1;
  }
  return lines;
}

/** Where the label of a footnote's definition whose event is at `index` ends, with the colon right
 *  after it and the blanks the colon takes; undefined where no colon follows it. */
function labelEnd(events: readonly Event[], index: number): Token["end"] | undefined {
  let end = events[index][1].end;
  let colon = false;
  for (let at = index + 1; at < events.length; at++) {
    const [kind, token] = events[at];
    if (kind !== "enter" || token.start.offset < end.offset) continue;
    if (token.start.offset > end.offset) break;
    if (!colon && token.type === "definitionMarker") colon = true;
    else if (!colon || token.type !== "gfmFootnoteDefinitionWhitespace") break;
    end = token.end;
  }
  return colon ? end : undefined;
}

/** The columns a footnote's definition takes on each line after its first, before its blocks. */
const FOOTNOTE_INDENT = 4;

/** Whether `piece` is the prefix a footnote's definition takes on a line: its label on its first
 *  line, or its indent on a later one. */
export function footnotePrefix(piece: PrefixPiece): boolean {
  return piece.kind === "label" || piece.role === "footnote";
}

/** Whether `piece` is a blank that a holder owns, never an item's indent: the blank a quote takes
 *  after its `>`, or a footnote definition's indent on a later line. */
export function holderBlank(piece: PrefixPiece): boolean {
  return piece.role === "quoteSpace" || piece.role === "footnote";
}

/** The first `quotes` quotes of `line`, each with the blank it takes, and the prefixes of the
 *  first `definitions` footnote definitions (`footnotePrefix`), which hold their blocks past them as
 *  a quote does: those that hold the item the caller reads the line for, as a definition later on
 *  the line is a block of that item. Where they end in the line (`prefixEnd`) and the column there
 *  (`baseColumn`), how many quotes and definitions the line holds of them (`quotes`,
 *  `definitions`), whether the last quote takes no blank (`needsQuoteSpace`), and the columns past
 *  them to the line's next marker, quote or label or, where none, its content (`indent`). */
export function lineView(line: SourceLine, quotes: number, definitions: number) {
  let prefixEnd = 0;
  let baseColumn = 0;
  let count = 0;
  let held = 0;
  let needsQuoteSpace = false;
  for (let index = 0; index < line.pieces.length; index++) {
    const piece = line.pieces[index];
    if (footnotePrefix(piece)) {
      if (held === definitions) break;
      held++;
      prefixEnd = piece.end - line.start;
      baseColumn = piece.column + piece.columns;
      needsQuoteSpace = false;
      continue;
    }
    if (piece.kind !== "quote") continue;
    if (count === quotes) break;
    const blank = line.pieces[index + 1];
    const end = blank?.role === "quoteSpace" ? blank : piece;
    count++;
    prefixEnd = end.end - line.start;
    baseColumn = end.column + end.columns;
    needsQuoteSpace = end === piece;
  }
  const next = line.pieces.find(
    (piece) => piece.kind !== "space" && piece.start >= line.start + prefixEnd
  );
  const column = next?.column ?? line.contentColumn;
  return {
    baseColumn,
    definitions: held,
    indent: column - baseColumn,
    needsQuoteSpace,
    prefixEnd,
    quotes: count,
  };
}

/** What goes before a marker at `to` on a new line of `line`'s containers, from the pieces that
 *  start at `from` on: each quote's `>` as written, a footnote definition's prefix as the four
 *  columns of its later lines, so that no new line starts another definition, and every other
 *  piece before `to` as spaces of its columns. A quote takes the first blank after it as its own,
 *  so one that has none on `line`, as `>` right before a marker, gets a space before the spaces of
 *  the pieces after it, which keep their columns past its content. A piece that starts at `to` is
 *  past it even where it holds no byte: the columns of a tab after a quote's blank are counted in
 *  the indent the caller writes after this lead, and so is the blank of a last quote that has
 *  none. */
export function sourceLead(line: SourceLine, to: number, from = line.start): string {
  let lead = "";
  for (const [index, piece] of line.pieces.entries()) {
    if (piece.start >= to) break;
    if (piece.start < from) continue;
    if (piece.kind === "label") {
      lead += " ".repeat(FOOTNOTE_INDENT);
      continue;
    }
    if (piece.kind !== "quote") {
      lead += " ".repeat(piece.columns);
      continue;
    }
    const next = line.pieces[index + 1];
    const blank =
      next !== undefined && next.start < to && next.kind !== "quote" && next.role !== "quoteSpace";
    lead += blank ? `${piece.bytes} ` : piece.bytes;
  }
  return lead;
}

/** Whether `line`, read alone at a block's start with no indent read as code, holds two list
 *  markers: only the line of an item that opens with its sublist's marker does, so typing on any
 *  other line reads no more than that line (`listTypingEdit`). */
export function holdsTwoMarkers(line: string): boolean {
  const extensions = [
    ...(TEXTAREA_BLOCK_EXTENSIONS.extensions ?? []),
    { disable: { null: ["codeIndented"] } },
  ];
  // Markers stand in the line's lead of quotes, markers, numbers and blanks, each read by the
  // character after it, and a thematic break that would take them needs a line of nothing else:
  // the lead and its first other character read the same markers as the whole line, but for a
  // `[`, which can open a footnote's definition that holds the markers after it.
  const other = line.search(/[^ \t>*+\-_0-9.)]/);
  const lead = other === -1 || line[other] === "[" ? line : line.slice(0, other + 1);
  let markers = 0;
  for (const [kind, token] of readEvents(lead, extensions).events) {
    if (kind === "enter" && token.type === "listItemMarker") markers++;
  }
  return markers > 1;
}

/** Where the line that holds `offset` starts. Offset 0 takes a case of its own: `lastIndexOf`
 *  reads a negative start as 0, so it would find a line break that opens `text`. */
export function lineStart(text: string, offset: number): number {
  return offset === 0 ? 0 : text.lastIndexOf("\n", offset - 1) + 1;
}

/** Where the line that holds `offset` ends: before its line break, the CR of a CR LF with it, or
 *  at the end of `text`. */
export function lineEndAt(text: string, offset: number): number {
  const newline = text.indexOf("\n", offset);
  const end = newline === -1 ? text.length : newline;
  return text[end - 1] === "\r" ? end - 1 : end;
}

/** The starts of the lines of `text` from the one that holds `from` through the one that holds
 *  `to`. */
export function linesBetween(text: string, from: number, to: number): number[] {
  const lines: number[] = [];
  for (let at = lineStart(text, from); at <= to; ) {
    lines.push(at);
    const next = text.indexOf("\n", at) + 1;
    if (next === 0) break;
    at = next;
  }
  return lines;
}

/** Where the line break that ends the line of the last character before `end` in `text` stands,
 *  or the end of `text` where no line break follows: past any blanks after a block's end. */
export function lineBreakAfter(text: string, end: number): number {
  const at = text.indexOf("\n", Math.max(end - 1, 0));
  return at === -1 ? text.length : at;
}

/** Content put after a bare marker, at `at`, so that CommonMark shows the marker's list context. */
export interface Probe {
  readonly at: number;
  readonly text: string;
}

/** `text` with each probe, in order of `at`, put in, and how an offset of that source maps back
 *  onto `text`: an offset inside a probe reads as the place the probe was put. */
export function withProbes(text: string, probes: readonly Probe[]) {
  const pieces: string[] = [];
  const starts: number[] = [];
  const shifts: number[] = [];
  let copied = 0;
  let added = 0;
  for (const probe of probes) {
    pieces.push(text.slice(copied, probe.at), probe.text);
    starts.push(probe.at + added);
    added += probe.text.length;
    shifts.push(added);
    copied = probe.at;
  }
  pieces.push(text.slice(copied));
  const original = (offset: number) => {
    const index = countBefore(starts, offset, false) - 1;
    if (index === -1) return offset;
    return Math.max(probes[index].at, offset - shifts[index]);
  };
  // The probes go in at rising offsets, so their spans in the source stand in order, apart: only
  // the last one that starts at or before `offset` can hold it.
  const inserted = (offset: number) => {
    const index = countBefore(starts, offset, true) - 1;
    return index !== -1 && offset < starts[index] + probes[index].text.length;
  };
  return { inserted, original, source: pieces.join("") };
}

/** How many of `rising`, numbers in rising order, stand before `offset`, or at it too where
 *  `inclusive`. */
export function countBefore(rising: readonly number[], offset: number, inclusive: boolean): number {
  let low = 0;
  let high = rising.length;
  while (low < high) {
    const mid = (low + high) >>> 1;
    if (rising[mid] < offset || (inclusive && rising[mid] === offset)) low = mid + 1;
    else high = mid;
  }
  return low;
}

/** A place in the source a block was read from, as `fromMarkdown` writes it. */
type Point = NonNullable<Block["position"]>["start"];

/** A node of a tree `fromMarkdown` reads, as far as `probedBlocks` rewrites its place. */
interface Placed {
  position?: { start: Point; end: Point };
  readonly children?: readonly Placed[];
}

/** `text` with `probes` put in (`withProbes`), read as the box reads it (`readSource`), with each
 *  node's place written back as the place in `text` it stands at: its offset, and its line and
 *  column there, so the blocks read as `text`'s own. A probe puts in a blank line, which holds no
 *  node (`sourceReading`). The read keeps the source and the maps between its offsets and
 *  `text`'s, for its line pieces (`readLines`). */
export function probedBlocks(text: string, probes: readonly Probe[]): ProbedRead {
  const { inserted, original, source } = withProbes(text, probes);
  const read = readSource(source);
  const blocks = read.blocks;
  const lineStarts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) {
    lineStarts.push(at + 1);
  }
  const place = (point: Point): Point => {
    const offset = original(point.offset ?? 0);
    const line = countBefore(lineStarts, offset, true) - 1;
    return { column: offset - lineStarts[line] + 1, line: line + 1, offset };
  };
  const visit = (node: Placed) => {
    if (node.position !== undefined) {
      node.position = { end: place(node.position.end), start: place(node.position.start) };
    }
    for (const child of node.children ?? []) visit(child);
  };
  for (const block of blocks) visit(block);
  return { ...read, inserted, original, source };
}

/** A parse of a text with probes put in (`probedBlocks`), with the source it read and the maps
 *  between that source's offsets and the text's (`withProbes`). */
export interface ProbedRead extends SourceRead {
  readonly source: string;
  readonly original: (offset: number) => number;
  readonly inserted: (offset: number) => boolean;
}

/** Whether `line`, a line's text from its first marker or its content on, holds only list markers,
 *  one or more, that CommonMark, reading them alone at the start of a block, takes as a chain of
 *  list items, each holding only the next, the last holding nothing: the empty items Tab writes
 *  for an item it nests under an item's words, or for an item whose sublist opens with an empty
 *  item on its marker line (`- - `), whichever markers they are. A line that CommonMark reads
 *  otherwise even alone, as a thematic break (`- - -`) or as code after a marker and five spaces,
 *  is none. */
export function emptyItemChain(line: string): boolean {
  // Any character but a marker's and a blank is words, or opens a block, in the innermost item.
  if (/[^ \t\-+*0-9.)]/.test(line)) return false;
  let blocks: readonly Block[] = fromMarkdown(line).children;
  for (;;) {
    const list = blocks.length === 1 ? blocks[0] : undefined;
    if (list?.type !== "list" || list.children.length !== 1) return false;
    blocks = list.children[0].children;
    if (blocks.length === 0) return true;
  }
}
