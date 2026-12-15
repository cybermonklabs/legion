import { boundBlockNesting, maxBlockNesting } from "@legion/proof-editor/block-nesting";
import { fromMarkdown, type Options, type Transform } from "mdast-util-from-markdown";
import { gfmAutolinkLiteralFromMarkdown } from "mdast-util-gfm-autolink-literal";
import { gfmStrikethroughFromMarkdown } from "mdast-util-gfm-strikethrough";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { parse, postprocess, preprocess } from "micromark";
import { gfmAutolinkLiteral } from "micromark-extension-gfm-autolink-literal";
import { gfmStrikethrough } from "micromark-extension-gfm-strikethrough";
import { gfmTable } from "micromark-extension-gfm-table";

/**
 * How the list keys read a list's Markdown source: the whole text as the box reads it
 * (`boxBlocks`), which the read-back of `textarea-list-readback.ts` reads too, the item a
 * line or a caret stands in (`locateLine`, `caretLineItem`), how many quotes hold a place or a
 * block (`quotesAt`, `quoteCounts`), the item whose words a line goes on with (`continuedLine`)
 * or whose later paragraph a line opens (`laterParagraph`) and that item on its own line
 * (`ownLineItem`), where the Proof editor's caret enters an item from its marker line
 * (`itemPlace`), on the next line where the marker line holds none of its words (`openingWords`,
 * `wordsPlace`, `itemWordsPlace`), the task's box that opens an item's words there
 * (`markerLineBox`), a marker and its columns (`markerLine`, `marker`, `selectionMarker`), the
 * markers that read as a thematic break once nothing follows them (`endsBreakRun`), the probes
 * that show a bare marker's list context (`withProbes`), the lines of markers alone the box reads
 * as empty items under an item's words (`emptyItemChain`), the whole text as Dispatch's readers
 * read it, without those empty items (`readerBlocks`), the blank line inside a line's quotes
 * (`quotedBlankLine`), the lines that are no list item line (`blockLines`), and every line's
 * structural pieces and block content start (`sourceLine`). It plans no edit, but
 * names the shapes of the plans' edits (`SourceEdit`, `NewlineEdit`): the item moves both keys plan
 * with are in `textarea-list-move.ts`, the places in an item's words in `textarea-list-inline.ts`,
 * and each key's plan in `textarea-list-tab.ts`, `textarea-list-newline.ts` and
 * `textarea-list-typing.ts`.
 */

boundBlockNesting();

export type Block = Parameters<Transform>[0]["children"][number];
export type Item = Extract<Block, { type: "listItem" }>;

export type List = Extract<Block, { type: "list" }>;

/** A node of a paragraph's words: text, or a mark, picture, tag or line break around or among
 *  them. */
export type Inline = Extract<Block, { type: "paragraph" }>["children"][number];

/** CommonMark with GFM's tables: read by the newline key for the table rows the lines it moves can
 *  form (`textarea-list-newline.ts`), and part of the box's reading (`BOX_READING`). */
export const TABLES: Options = {
  extensions: [gfmTable()],
  mdastExtensions: [gfmTableFromMarkdown()],
};

/** CommonMark with GFM's tables (`TABLES`), strikethrough and bare web addresses: the one reading
 *  of the whole text (`boxBlocks`) that each list key plans in and the read-back of
 *  `textarea-list-readback.ts` reads, so both end an item where a table's rows end it. It reads
 *  each block with its kind, a table's rows as a table, the marks and units of an item's words as
 *  the Proof editor holds them (`splitMarks`, `unitEdge`), and a task's box as words, as the keys
 *  read it. The bare addresses' transform, which finds a few more of them in the text after the
 *  parse, is left out: it leaves the links it makes, and the text around them, with no place in
 *  the source. */
const BOX_READING: Options = {
  extensions: [gfmStrikethrough(), gfmAutolinkLiteral(), ...(TABLES.extensions ?? [])],
  mdastExtensions: [
    gfmStrikethroughFromMarkdown(),
    { ...gfmAutolinkLiteralFromMarkdown(), transforms: [] },
    ...(TABLES.mdastExtensions ?? []),
  ],
};

/** Whether `node`, a block of a list item, is words of the item as the list keys read them: a
 *  paragraph, or a heading whose underline is a line that holds a list marker alone. GFM reads
 *  `-` there as a setext underline, but the keys read the item's words above it as a paragraph and
 *  the marker as an empty item, as Tab writes it there (`emptyItemChain`). */
function itemWords(text: string, node: Block): boolean {
  if (node.type === "paragraph") return true;
  const end = node.position?.end.offset;
  if (node.type !== "heading" || end === undefined) return false;
  const line = sourceLine(text, end);
  return emptyItemChain(text.slice(line.contentStart, line.end));
}

/** Where each line of `text` that is no list item line starts: a list item line is a line of one
 *  of the item's own paragraphs (`itemWords`). Each line that GFM reads as part of another block
 *  inside an item is none: a heading, a quote, a table, code, indented or fenced, an HTML block, a
 *  thematic break or a link reference definition, also where the block starts on the item's
 *  marker line, as in `- # Title`, `- > a b`, `- ```js` or `- | a | b |`. A quote's lines before
 *  its first block are its own too, as the marker line of `- >` over `  > b`. A list inside such a
 *  quote holds items whose own paragraphs are list item lines, and a quote that holds a list keeps
 *  its items' paragraphs list item lines. Each block outside every item is no list item line
 *  either. On such a line the list keys do what they do outside a list, as the Proof editor's list
 *  Tab moves only the items whose own paragraphs a caret or a selection touches (`touchesParagraph`
 *  in `packages/proof-editor/src/list-tab.ts`), and its Tab in a table moves between cells. An
 *  empty item's marker line holds no block and is a list item line. Where `definitions`, as Tab
 *  and Shift+Tab read the lines, the marker line of an item whose first block is a reference
 *  definition that starts there is a list item line too: R2 moves a list item with its blocks
 *  wherever the caret stands in it, and names no definition among the blocks whose lines are
 *  none, while the newline key's list item line is a line of the item's own paragraph (R7).
 *  `blocks` are `text`'s own, as the box reads it (`boxBlocks`). */
export function blockLines(
  text: string,
  blocks: readonly Block[],
  definitions = false
): ReadonlySet<number> {
  const lines = new Set<number>();
  const visit = (nodes: readonly Block[], item: Item | undefined) => {
    for (const node of nodes) {
      if (node.type === "listItem") visit(node.children, node);
      else if (node.type === "list") visit(node.children, undefined);
      else if (node.type === "blockquote") {
        const first = node.children[0]?.position?.start.offset;
        const from = node.position?.start.offset;
        const to = first === undefined ? blockEnd(text, node) : lineStart(text, first) - 1;
        if (from !== undefined && to !== undefined) addLines(from, to);
        visit(node.children, undefined);
      } else if (item === undefined || !itemWords(text, node)) {
        const from = node.position?.start.offset;
        const to = blockEnd(text, node);
        if (from === undefined || to === undefined) continue;
        const ownLine =
          definitions &&
          item !== undefined &&
          node.type === "definition" &&
          node === item.children[0] &&
          node.position?.start.line === item.position?.start.line;
        if (!ownLine) {
          addLines(from, to);
          continue;
        }
        // A definition that goes on past the marker line keeps its later lines none.
        const next = text.indexOf("\n", from) + 1;
        if (next > 0 && next <= to) addLines(next, to);
      }
    }
  };
  const addLines = (from: number, to: number) => {
    for (let at = lineStart(text, from); at <= to; ) {
      lines.add(at);
      const newline = text.indexOf("\n", at);
      if (newline === -1) break;
      at = newline + 1;
    }
  };
  visit(blocks, undefined);
  return lines;
}

/** Where `node`, a block of `text`, ends: at the end of the last line that holds any of it, as
 *  the plan reads a block's lines from the lines it holds. micromark can end a block past that
 *  line: an unclosed fence or HTML block that a later item's marker ends at the start of that
 *  marker's line, and the item that holds it inside that marker (`- c` after an item whose fence
 *  is unclosed). So an item and a list end where their last block ends, an item that holds none
 *  at its own end, and any other block that micromark ends right at the start of a line ends at
 *  the end of the line before. A block's own last line of only spaces or tabs, as code that runs
 *  to its item's end holds, stays the block's. Undefined where the block has no place in the
 *  source. */
export function blockEnd(text: string, node: Block): number | undefined {
  if (node.type === "list" || node.type === "listItem") {
    const last = node.children.at(-1);
    if (last !== undefined) return blockEnd(text, last);
  }
  const start = node.position?.start.offset;
  const end = node.position?.end.offset;
  if (start === undefined || end === undefined) return undefined;
  return end > start && text[end - 1] === "\n" ? lineEndAt(text, end - 1) : end;
}

export interface Located {
  readonly item: Item;
  readonly previous: Item | undefined;
  readonly parent: Item | undefined;
  readonly list: List;
  /** The block right before `list` in the blocks that hold it, and the blocks after it there. */
  readonly before: Block | undefined;
  readonly after: readonly Block[];
  readonly quotes: number;
  readonly depth: number;
  /** How many of the quotes around `item` its line goes on with from earlier lines rather than
   *  opens: those that a blank line before the line keeps (`quotedBlankLine`). */
  readonly lineQuotes: number;
}

type ItemContext = Pick<Located, "depth" | "parent" | "quotes"> &
  (
    | {
        readonly kind: "item";
        readonly node: Item;
        readonly list: List;
        readonly previous: Item | undefined;
        readonly nodes: readonly Block[];
        readonly lineQuotes: number | undefined;
      }
    | { readonly kind: "quote"; readonly node: Extract<Block, { type: "blockquote" }> }
  );

function holdsOffset(node: Block, offset: number): boolean {
  const start = node.position?.start.offset;
  const end = node.position?.end.offset;
  return start !== undefined && end !== undefined && start <= offset && offset < end;
}

/** Quotes need contexts even where they hold no list item: a marker the raw reader treats as
 *  words can still stand inside them. A line lookup stops at its first item without building a
 *  tree map. */
function* itemContexts(
  nodes: readonly Block[],
  query: { readonly line?: number; readonly offset?: number },
  parent?: Item,
  quotes = 0,
  depth = 0,
  lineQuotes?: number
): Generator<ItemContext> {
  for (const node of nodes) {
    if (query.offset !== undefined && !holdsOffset(node, query.offset)) continue;
    if (node.type === "blockquote") {
      const opensHere = query.line !== undefined && node.position?.start.line === query.line;
      const outside = lineQuotes ?? (opensHere ? quotes : undefined);
      yield { depth: depth + 1, kind: "quote", node, parent: undefined, quotes: quotes + 1 };
      yield* itemContexts(node.children, query, undefined, quotes + 1, depth + 1, outside);
    }
    if (node.type === "list") {
      for (let index = 0; index < node.children.length; index++) {
        const item = node.children[index];
        if (query.offset !== undefined && !holdsOffset(item, query.offset)) continue;
        yield {
          depth: depth + 2,
          kind: "item",
          lineQuotes,
          list: node,
          node: item,
          nodes,
          parent,
          previous: node.children[index - 1],
          quotes,
        };
        yield* itemContexts(item.children, query, item, quotes, depth + 2);
        if (query.offset !== undefined) break;
      }
    }
    if (query.offset !== undefined) break;
  }
}

/** Uses CommonMark's containers, so code, thematic breaks and separate lists are not siblings. */
function locate(nodes: readonly Block[], line: number): Located | undefined {
  for (const context of itemContexts(nodes, { line })) {
    if (context.kind !== "item" || context.node.position?.start.line !== line) continue;
    const {
      depth,
      lineQuotes,
      list,
      nodes: siblings,
      node: item,
      parent,
      previous,
      quotes,
    } = context;
    return {
      after: siblings.slice(siblings.indexOf(list) + 1),
      before: siblings[siblings.indexOf(list) - 1],
      depth,
      item,
      lineQuotes: lineQuotes ?? quotes,
      list,
      parent,
      previous,
      quotes,
    };
  }
  return undefined;
}

/** How many quotes hold `offset` in the text whose blocks are `blocks`, as `locate` counts them
 *  (`itemContexts`): those around the innermost item or quote that holds it, that quote counted
 *  too, or none where no item or quote holds it. */
export function quotesAt(blocks: readonly Block[], offset: number): number {
  let quotes = 0;
  for (const context of itemContexts(blocks, { offset })) quotes = context.quotes;
  return quotes;
}

/** How many quotes hold each item and each quote of `blocks`, by where it starts, as `locate`
 *  counts them (`itemContexts`): a quote counts itself. */
export function quoteCounts(blocks: readonly Block[]): ReadonlyMap<number, number> {
  const counts = new Map<number, number>();
  for (const context of itemContexts(blocks, {})) {
    const at = context.node.position?.start.offset;
    if (at !== undefined) counts.set(at, context.quotes);
  }
  return counts;
}

/** The item that contains each item of `blocks`, by where their markers start, or undefined for an
 *  item in no other item: the nearest item around it, through any quote between them. A quote
 *  inside an item ends `Located`'s `parent`, but not this containment. */
function containingItems(blocks: readonly Block[]): ReadonlyMap<number, number | undefined> {
  const containers = new Map<number, number | undefined>();
  const open: { readonly at: number; readonly depth: number }[] = [];
  for (const context of itemContexts(blocks, {})) {
    while (open.length > 0 && open[open.length - 1].depth >= context.depth) open.pop();
    const at = context.node.position?.start.offset;
    if (context.kind !== "item" || at === undefined) continue;
    containers.set(at, open.at(-1)?.at);
    open.push({ at, depth: context.depth });
  }
  return containers;
}

type DocumentEntry = ReturnType<typeof parse>["constructs"]["document"][string];
type Construct = Exclude<DocumentEntry, unknown[] | undefined>;
type Resolver = NonNullable<Construct["resolve"]>;
type Event = Parameters<Resolver>[0][number];
type Tokenizer = Parameters<Resolver>[1];
type Token = Event[1];
type Chunks = Parameters<Tokenizer["write"]>[0];

/** A part of a line before its block's content, as micromark reads it (`sourceLine`): a quote's
 *  `>` (`quote`), an item's number and marker (`list`), or a run of spaces and tabs (`space`). A
 *  run is the blank a quote takes after its `>` (`quoteSpace`), the columns an open item takes on
 *  a later line (`itemIndent`), the indent of an HTML block's first line, which micromark reads as
 *  part of the block (`html`), or any other: the indent before a container or a leaf, a leaf's own
 *  included, and the blanks after a marker. `start` and `end` are its bytes in the text: where two
 *  pieces share a tab, the first holds the tab and the second's columns hold no byte. `bytes` is
 *  what they hold. `width`, of a marker, is the columns from its start to its item's content, as
 *  the parser sets them, and of any other piece its own columns. */
export interface PrefixPiece {
  readonly kind: "quote" | "list" | "space";
  readonly role?: "quoteSpace" | "itemIndent" | "html";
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

interface Reading {
  readonly blocks: readonly Block[];
  readonly lines: ReadonlyMap<number, SourceLine>;
  /** The blocks as micromark reads them, before `blocks` takes in the box's own empty items. */
  readonly tree: readonly Block[];
  /** Where each line starts that `blocks` reads as a chain of empty items under an item's words
   *  and `tree` does not. */
  readonly chains: ReadonlySet<number>;
}

/** The last readings made: a key reads its text many times while it plans, and its read-back
 *  reads the text it writes too. */
const readings = new Map<string, Reading>();
const KEPT_READINGS = 4;

/** Whether `emptyItemChain` holds for each line of the last text `sourceReading` read, by the line
 *  from its first marker or its content on: a key reads several texts that share most of their
 *  lines, and an outline repeats the same marker lines. Only the last text's are kept: they are
 *  slices of that text, which would otherwise stay held after the readings let it go. */
let lastChainLines: ReadonlyMap<string, boolean> = new Map();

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

/** micromark's events for `text`, read with `extensions`, and the columns from each item's marker
 *  to its content, by the token of the marker's prefix. The parser holds those columns only in its
 *  list's state, which the list's next item overwrites, so the list construct and its
 *  continuation, which go on tokenizing as they do, get a resolver that changes no event and runs
 *  as either succeeds. A token of a lookahead the parser takes back is kept too, but no event
 *  holds it. */
export function readEvents(text: string, extensions: Options["extensions"]) {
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

/** One parse of `source` as the box reads it (`BOX_READING`): its blocks, and the events and
 *  item columns of that same parse (`readEvents`), which `readLines` reads, so a key that reads a
 *  text reads it once and not twice. The observed list goes in as an extension, which micromark
 *  tries before its own list, so its own runs only where the observed one fails as it would. The
 *  events are the document tokenizer's: micromark finishes them in place, and `fromMarkdown`
 *  compiles the blocks from them without changing them (its patch puts the items' events in a
 *  copy). A text with no list runs no resolver, so it is parsed once more for its events. */
function readSource(source: string) {
  const widths = new WeakMap<Token, number>();
  let document: Tokenizer | undefined;
  const observeList = listObserver(widthObserver(widths, (tokenizer) => (document ??= tokenizer)));
  const blocks = fromMarkdown(source, {
    ...BOX_READING,
    extensions: [
      ...(BOX_READING.extensions ?? []),
      {
        document: Object.fromEntries(LISTS.map(([code, lists]) => [code, lists.map(observeList)])),
      },
    ],
  }).children;
  if (document === undefined) return { blocks, ...readEvents(source, BOX_READING.extensions) };
  return { blocks, events: document.events, widths };
}

type SourceRead = ReturnType<typeof readSource>;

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
function readLines(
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
    const role =
      type === "blockQuotePrefixWhitespace"
        ? "quoteSpace"
        : type === "listItemIndent"
          ? "itemIndent"
          : type === "htmlFlow"
            ? "html"
            : undefined;
    const space =
      role !== undefined || type === "linePrefix" || type === "listItemPrefixWhitespace";
    const marker = type === "listItemMarker" && prefix !== undefined ? prefix : undefined;
    if (!space && marker === undefined && type !== "blockQuoteMarker") continue;
    const start = marker?.start ?? token.start;
    let end = token.end.offset;
    let columns = chunkColumns(context.sliceStream({ end: token.end, start }));
    let valueLength: number | undefined;
    if (role === "html") {
      const indent = leadingBlanks(context.sliceStream(token));
      if (indent.columns === 0) continue;
      columns = indent.columns;
      end = start.offset + indent.bytes;
      valueLength = indent.valueLength;
    }
    const found = lineFacts(start.line);
    if (found === undefined) continue;
    const previous = found.pieces.at(-1);
    const column = previous === undefined ? 0 : previous.column + previous.columns;
    const width = marker === undefined ? columns : widths.get(marker);
    if (width === undefined) throw new Error("The parser gave a list marker no content column");
    found.pieces.push({
      bytes: source.slice(start.offset, end),
      column,
      columns,
      end: original(end),
      kind: marker !== undefined ? "list" : space ? "space" : "quote",
      role,
      start: original(start.offset),
      valueLength,
      width,
    });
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

/** Marker-only lines directly under an item's paragraph can supply empty sub-items that raw
 *  CommonMark absorbs into words or setext headings. Each such line is a candidate, and the box
 *  holds it as a chain of empty items only where it still belongs to an item, as its sublist, once
 *  a blank line (its probe) parts it from the paragraph above. A candidate that its probe would
 *  make code or take out of its item stays words, as CommonMark reads it, so its probe judges no
 *  other line: whatever stands above an item's words, a lazy line included, a chain under them
 *  stays a chain. Both block readings and the line pieces keep their offsets in the original
 *  text. */
function sourceReading(text: string): Reading {
  const kept = readings.get(text);
  if (kept !== undefined) return kept;
  const own = readSource(text);
  const tree = own.blocks;
  let lines = readLines(text, own);
  const raw = lines;
  const chainLines: {
    readonly at: number;
    readonly number: number;
    readonly probe: Probe;
    /** The column where the line's markers start, and the quotes before them. */
    readonly column: number;
    readonly quotes: number;
  }[] = [];
  const judged = new Map<string, boolean>();
  let number = 0;
  for (const line of lines.values()) {
    number++;
    const at = line.pieces.find((piece) => piece.kind === "list")?.start ?? line.contentStart;
    const tail = text.slice(at, line.end);
    const chain = judged.get(tail) ?? lastChainLines.get(tail) ?? emptyItemChain(tail);
    judged.set(tail, chain);
    if (!chain) continue;
    let quote = line.pieces.length - 1;
    while (quote >= 0 && (line.pieces[quote].kind !== "quote" || line.pieces[quote].end > at))
      quote--;
    const quotes = text.slice(line.start, line.pieces[quote]?.end ?? line.start);
    const before = line.pieces.filter((piece) => piece.end <= at);
    const last = before.at(-1);
    chainLines.push({
      at,
      column: last === undefined ? 0 : last.column + last.columns,
      number,
      probe: { at: line.start, text: `${quotes}\n` },
      quotes: before.filter((piece) => piece.kind === "quote").length,
    });
  }
  lastChainLines = judged;
  // Whether the candidate at `index` would leave the item whose words it goes on with in `blocks`,
  // or read as that item's code, once its probe goes before it: where it misses a quote marker the
  // item stands in or the item's content column, or starts four or more columns past it. Such a
  // line is no chain under those words. Where `blocks` holds the line's probe (`probed`), those
  // words are the ones that end right above it. An item that `text` holds no marker line of, as
  // one only a probe makes, is left to the reads.
  const apart = (blocks: readonly Block[], index: number, probed: boolean) => {
    const chain = chainLines[index];
    const above = chain.number - 1;
    const item = (
      probed
        ? itemBlockOnLine(
            blocks,
            above,
            (child) =>
              (child.type === "paragraph" || child.type === "heading") &&
              child.position?.end.line === above
          )
        : continuedItem(blocks, chain.number, false)
    )?.item.position?.start.offset;
    if (item === undefined) return false;
    const line = raw.get(lineStart(text, item));
    const marker = line?.pieces.find((piece) => piece.kind === "list" && piece.start === item);
    if (line === undefined || marker === undefined) return false;
    const quotes = line.pieces.filter(
      (piece) => piece.kind === "quote" && piece.end <= item
    ).length;
    if (chain.quotes < quotes) return true;
    const content = marker.column + marker.width - lineView(line, quotes).baseColumn;
    const own = raw.get(lineStart(text, chain.at));
    if (own === undefined) return false;
    const column = chain.column - lineView(own, quotes).baseColumn;
    return column < content || column >= content + 4;
  };
  // Each pass reads the held candidates' probes and settles the lines through the first one that
  // changed. A line that turns held settles only once a read with its own probe has kept it under
  // the words, and a line that turns unheld drops its probe from the reads that judge the lines
  // below it, also when no candidate stays held. A candidate that is `apart` in a read is never
  // held in it, so it costs no pass. Once a settled chain survives, its own marker-only items must
  // not split the batch of later chains. Quote boundaries still separate ownership, even inside a
  // chain's item.
  const held = chainLines.map(
    (chain, index) => underItemWords(tree, chain.number) && !apart(tree, index, false)
  );
  let read: readonly Block[] = tree;
  let allHeld: readonly Block[] | undefined;
  // A pass can probe exactly the candidates a trial's last read probed, and a reading of the text
  // with the same probes is the same reading, so each set of probes is read once, its line
  // pieces included.
  const probedReads = new Map<string, ProbedRead>();
  const probedRead = (probes: readonly Probe[]): ProbedRead => {
    const key = JSON.stringify(probes.map(({ at, text: line }) => [at, line]));
    let found = probedReads.get(key);
    if (found === undefined) {
      found = probedBlocks(text, probes);
      probedReads.set(key, found);
    }
    return found;
  };
  const probed = (probes: readonly Probe[]): readonly Block[] => probedRead(probes).blocks;
  for (let settled = 0; ; ) {
    const inRead = held.slice();
    const probes = chainLines.filter((_, index) => inRead[index]).map(({ probe }) => probe);
    read = allHeld ?? (probes.length === 0 ? tree : probed(probes));
    allHeld = undefined;
    let changed = -1;
    for (let index = settled; index < chainLines.length; index++) {
      const line = chainLines[index].number;
      const now =
        (inRead[index] ? afterItemWords(read, line) : underItemWords(read, line)) &&
        !apart(read, index, inRead[index]);
      if (now === held[index]) continue;
      held[index] = now;
      if (changed === -1) changed = index;
    }
    if (changed === -1) break;
    settled = held[changed] ? changed : changed + 1;
    if (settled === chainLines.length || !held.slice(0, settled).includes(true)) continue;
    // The trial probes every unsettled candidate but those that go on with words they would
    // leave in this read. Where its own read finds probed candidates `apart`, as one whose context
    // only the trial's earlier chains settle, it is read once more without their probes.
    let trial = new Set(
      chainLines.flatMap((_, index) =>
        (index < settled ? held[index] : inRead[index] || !apart(read, index, false)) ? [index] : []
      )
    );
    let all = probed([...trial].map((index) => chainLines[index].probe));
    const drop = [...trial].filter((index) => index >= settled && apart(all, index, true));
    if (drop.length > 0) {
      trial = new Set([...trial].filter((index) => !drop.includes(index)));
      all = probed([...trial].map((index) => chainLines[index].probe));
    }
    // A later candidate that the trial reading does not hold still joins the batch, as not held,
    // where the item of a candidate the batch holds contains it, through any quote between them
    // (`containingItems`): it is one of that chain's own items, which do not split the batch. So
    // does one that is `apart` there and whose probe the trial left out. Any other candidate the
    // trial reading does not hold ends the batch there.
    const containers = containingItems(all);
    const batched = new Set<number>();
    for (let index = 0; index < settled; index++) {
      if (held[index]) batched.add(chainLines[index].at);
    }
    let run = settled;
    let sameProbes = true;
    for (; run < chainLines.length; run++) {
      if (apart(all, run, trial.has(run))) {
        if (trial.has(run)) break;
        held[run] = false;
        continue;
      }
      const chain = chainLines[run];
      const now = afterItemWords(all, chain.number);
      if (!now) {
        let parent = containers.get(chain.at);
        while (parent !== undefined && !batched.has(parent)) parent = containers.get(parent);
        if (parent === undefined) break;
        sameProbes = false;
      } else {
        batched.add(chain.at);
      }
      held[run] = now;
    }
    if (run === settled) continue;
    settled = run;
    if (run === chainLines.length && sameProbes) allHeld = all;
  }
  const candidates = chainLines.filter((_, index) => held[index]);
  let blocks: readonly Block[] = tree;
  let chains: ReadonlySet<number> = new Set();
  if (candidates.length > 0) {
    const nested = nestedItems(read);
    const accepted = candidates.filter(({ at }) => nested.has(at));
    if (accepted.length > 0) {
      let probes = accepted.map(({ probe }) => probe);
      chains = new Set(probes.map(({ at }) => at));
      blocks = accepted.length === candidates.length ? read : probed(probes);
      // An item that Dispatch's readers start right after a line the box reads as indented code
      // starts there in the box too: a heading the box then drops, put before its line, ends that
      // code, as no blank line does for micromark.
      const freed = itemsAfterBoxCode(text, blocks, tree);
      if (freed.length > 0) {
        probes = [...probes, ...freed].sort((a, b) => a.at - b.at);
        const freedBlocks = [...probedRead(probes).blocks];
        dropHeadingsAt(freedBlocks, new Set(freed.map(({ at }) => at)));
        blocks = freedBlocks;
      }
      const final = probedRead(probes);
      lines = readLines(text, final, final.source, final.original, final.inserted);
    }
  }
  const reading = { blocks, chains, lines, tree };
  for (const old of readings.keys()) {
    if (readings.size < KEPT_READINGS) break;
    readings.delete(old);
  }
  readings.set(text, reading);
  return reading;
}

/** The probes that free each line where `blocks`, the box's reading of `text`, starts a paragraph
 *  right after indented code and `tree`, Dispatch's readers' reading, starts a list item: micromark
 *  starts no item that cannot interrupt a paragraph, as an empty one or one numbered other than 1,
 *  while it holds indented code open, blank lines between included. Each is an empty heading with
 *  the line's own quotes and indent, which ends the code and leaves the line in its blocks. */
function itemsAfterBoxCode(
  text: string,
  blocks: readonly Block[],
  tree: readonly Block[]
): Probe[] {
  const itemLines = new Set<number>();
  const items = (nodes: readonly Block[]) => {
    for (const node of nodes) {
      if (node.type === "listItem" && node.position !== undefined) {
        itemLines.add(node.position.start.line);
      }
      if (node.type === "list" || node.type === "listItem" || node.type === "blockquote") {
        items(node.children);
      }
    }
  };
  items(tree);
  const probes: Probe[] = [];
  const visit = (nodes: readonly Block[]) => {
    for (const [index, node] of nodes.entries()) {
      const code = nodes[index - 1];
      const start = node.position?.start;
      if (
        node.type === "paragraph" &&
        code?.type === "code" &&
        start?.offset !== undefined &&
        itemLines.has(start.line) &&
        !/^[ \t]*(?:`{3}|~{3})/.test(text.slice(code.position?.start.offset ?? 0))
      ) {
        const at = lineStart(text, start.offset);
        probes.push({ at, text: `${text.slice(at, start.offset)}#\n` });
      }
      if (node.type === "list" || node.type === "listItem" || node.type === "blockquote") {
        visit(node.children);
      }
    }
  };
  visit(blocks);
  return probes;
}

/** Takes out of `nodes`, at any depth, each empty heading that a probe put in at one of `ats`,
 *  which reads as no place of the text. */
function dropHeadingsAt(nodes: Block[], ats: ReadonlySet<number>): void {
  for (let index = nodes.length - 1; index >= 0; index--) {
    const node = nodes[index];
    const span = node.position;
    if (node.type === "heading" && span?.start.offset === span?.end.offset) {
      if (ats.has(span?.start.offset ?? -1)) nodes.splice(index, 1);
    } else if (node.type === "list" || node.type === "listItem" || node.type === "blockquote") {
      dropHeadingsAt(node.children, ats);
    }
  }
}

/** The line of `text` that holds `offset`, as the box reads it (`sourceReading`): the one reading
 *  of the columns of quotes, markers and indents that every key plans and writes with. */
export function sourceLine(text: string, offset: number): SourceLine {
  const line = sourceReading(text).lines.get(lineStart(text, offset));
  if (line === undefined) throw new Error("The box's reading holds no line at the offset");
  return line;
}

/** The first `quotes` quotes of `line`, each with the blank it takes: where they end in the line
 *  (`prefixEnd`) and the column there (`baseColumn`), how many the line holds (`quotes`), whether
 *  the last one takes no blank (`needsQuoteSpace`), and the columns past them to the line's next
 *  marker or, where none, its content (`indent`). */
export function lineView(line: SourceLine, quotes: number) {
  let prefixEnd = 0;
  let baseColumn = 0;
  let count = 0;
  let needsQuoteSpace = false;
  for (let index = 0; index < line.pieces.length && count < quotes; index++) {
    const piece = line.pieces[index];
    if (piece.kind !== "quote") continue;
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
  return { baseColumn, indent: column - baseColumn, needsQuoteSpace, prefixEnd, quotes: count };
}

/** What goes before a marker at `to` on a new line of `line`'s containers, from the pieces that
 *  start at `from` on: each quote's `>` as written, and every other piece before `to` as spaces of
 *  its columns. A quote takes the first blank after it as its own, so one that has none on `line`,
 *  as `>` right before a marker, gets a space before the spaces of the pieces after it, which keep
 *  their columns past its content. A piece that starts at `to` is past it even where it holds no
 *  byte: the columns of a tab after a quote's blank are counted in the indent the caller writes
 *  after this lead, and so is the blank of a last quote that has none. */
export function sourceLead(line: SourceLine, to: number, from = line.start): string {
  let lead = "";
  for (const [index, piece] of line.pieces.entries()) {
    if (piece.start >= to) break;
    if (piece.start < from) continue;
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

/** The marker `piece` of `line`, read inside its first `quotes` quotes. */
function readMarker(
  text: string,
  line: SourceLine,
  piece: PrefixPiece,
  quotes: number
): ListMarker {
  const index = line.pieces.indexOf(piece);
  const before = { ...line, pieces: line.pieces.slice(0, index) };
  const { baseColumn, needsQuoteSpace, prefixEnd } = lineView(before, quotes);
  let paddingEnd = piece.end;
  for (const after of line.pieces.slice(index + 1)) {
    if (after.kind !== "space") break;
    paddingEnd = after.end;
  }
  let blanks = index;
  while (blanks > 0 && line.pieces[blanks - 1].kind === "space") blanks--;
  const earlier = before.pieces.some((part) => part.kind === "list");
  return {
    at: piece.start,
    baseColumn,
    contentColumn: piece.column + piece.width,
    empty: /^(?:\[[ x]\][ \t]*)?$/.test(text.slice(paddingEnd, line.end)),
    end: line.end,
    indent: piece.column - baseColumn,
    indentEnd: piece.start - line.start,
    needsQuoteSpace,
    padding: text.slice(piece.end, paddingEnd),
    prefixEnd,
    split: earlier
      ? { prefix: sourceLead(line, line.start + prefixEnd), start: line.pieces[blanks].start }
      : undefined,
    token: piece.bytes,
    width: piece.width,
  };
}

/** An item's marker on its line, as the box reads it (`sourceLine`): where it starts (`at`) and
 *  its line ends (`end`), the marker itself (`token`) and the blanks after it (`padding`), the
 *  item's first `quotes` quotes, where they end in the line (`prefixEnd`), the column there
 *  (`baseColumn`) and whether the last takes no blank (`needsQuoteSpace`), the columns from there
 *  to the marker (`indent`), where the marker starts in its line (`indentEnd`), the columns from
 *  the marker to the item's content (`width`) and that content's column (`contentColumn`), as the
 *  parser sets them, and, where another item's marker comes before it on the line, where the
 *  blanks before it start and the quotes, written with spaces for the rest, that go before it on
 *  a line of its own (`split`). */
export interface ListMarker {
  readonly at: number;
  readonly baseColumn: number;
  readonly contentColumn: number;
  /** Whether the line holds nothing after its marker but maybe a task's box alone, `[ ]` or `[x]`:
   *  the empty item, or the empty task, that the Proof editor's own keys make there. `[X]` alone
   *  asks for no task in the editor (`taskFromBox`), which holds it as the item's words; GFM reads
   *  it as a task's box only before words on the next line (`openingWords`). */
  readonly empty: boolean;
  readonly end: number;
  readonly indent: number;
  readonly indentEnd: number;
  readonly needsQuoteSpace: boolean;
  readonly padding: string;
  readonly prefixEnd: number;
  readonly split?: { readonly start: number; readonly prefix: string };
  readonly token: string;
  readonly width: number;
}

/** The first marker of the line that starts at `start`, where only its first `quotes` quotes and
 *  blanks come before it. */
export function markerLine(
  text: string,
  start: number,
  quotes = Number.POSITIVE_INFINITY
): ListMarker | undefined {
  const line = sourceLine(text, start);
  let seen = 0;
  for (const piece of line.pieces) {
    if (piece.kind === "list") return readMarker(text, line, piece, quotes);
    if (piece.kind === "quote" && ++seen > quotes) return undefined;
  }
  return undefined;
}

/** The marker that starts at `at`, also one after another marker on its line, read inside its
 *  first `quotes` quotes. */
export function markerAt(
  text: string,
  at: number,
  quotes = Number.POSITIVE_INFINITY
): ListMarker | undefined {
  const line = sourceLine(text, at);
  const piece = line.pieces.find((part) => part.kind === "list" && part.start === at);
  return piece === undefined ? undefined : readMarker(text, line, piece, quotes);
}

/** Whether `line`, read alone at a block's start with no indent read as code, holds two list
 *  markers: only the line of an item that opens with its sublist's marker does, so typing on any
 *  other line reads no more than that line (`listTypingEdit`). */
export function holdsTwoMarkers(line: string): boolean {
  const extensions = [...(BOX_READING.extensions ?? []), { disable: { null: ["codeIndented"] } }];
  let markers = 0;
  for (const [kind, token] of readEvents(line, extensions).events) {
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

/** The marker of `item`, read on its own line inside `quotes` quotes: undefined where another
 *  item's marker comes before it on that line (`selectionMarker`). */
export function marker(text: string, item: Item, quotes: number) {
  const offset = item.position?.start.offset;
  if (offset === undefined) return undefined;
  const start = lineStart(text, offset);
  const result = markerLine(text, start, quotes);
  return result?.at === offset ? result : undefined;
}

/** Reads this node's marker even when outer list markers precede it on the same line.
 *  Those markers become continuation spaces, leaving the quotes and their content indentation.
 *  A lift separates the line at `split`; its other lines still move by their content columns. */
export function selectionMarker(text: string, item: Item, quotes: number): ListMarker | undefined {
  const at = item.position?.start.offset;
  return at === undefined ? undefined : markerAt(text, at, quotes);
}

/** A change of a box's text that a list edit is made of: `text` for `start`..`end`. */
export interface SourceEdit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
}

/** A list edit of a box's text that also puts the caret: `text` for `start`..`end`, and the
 *  caret's offset in the new text. The newline key (`listNewlineEdit`) and list typing
 *  (`listTypingEdit`) plan it, and `textarea-list-keys.ts` makes it. */
export interface NewlineEdit extends SourceEdit {
  readonly caret: number;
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
    let low = 0;
    let high = starts.length;
    while (low < high) {
      const mid = (low + high) >>> 1;
      if (starts[mid] < offset) low = mid + 1;
      else high = mid;
    }
    if (low === 0) return offset;
    const index = low - 1;
    return Math.max(probes[index].at, offset - shifts[index]);
  };
  const inserted = (offset: number) =>
    starts.some((start, index) => start <= offset && offset < start + probes[index].text.length);
  return { inserted, original, source: pieces.join("") };
}

/** The content a probe puts after the bare marker `candidate` reads: a space first where the marker
 *  has none after it, since CommonMark reads no marker in `-x`. */
export function probeAfter(candidate: ListMarker): Probe {
  return { at: candidate.end, text: candidate.padding === "" ? " x" : "x" };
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
function probedBlocks(text: string, probes: readonly Probe[]) {
  const { inserted, original, source } = withProbes(text, probes);
  const read = readSource(source);
  const blocks = read.blocks;
  const lineStarts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) {
    lineStarts.push(at + 1);
  }
  const place = (point: Point): Point => {
    const offset = original(point.offset ?? 0);
    let low = 0;
    let high = lineStarts.length - 1;
    while (low < high) {
      const mid = (low + high + 1) >>> 1;
      if (lineStarts[mid] <= offset) low = mid;
      else high = mid - 1;
    }
    return { column: offset - lineStarts[low] + 1, line: low + 1, offset };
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

type ProbedRead = ReturnType<typeof probedBlocks>;

/** The list item whose own line starts at `start` in `tree`, `text`'s own as the box reads it
 *  (`boxBlocks`), where the caller has already read it: a line of markers alone right under an
 *  item's words holds the chain of empty items the box reads there, so a caret past the first
 *  marker's start stands in the inner item (`caretItem`). */
function locateLine(
  text: string,
  start: number,
  tree: readonly Block[] = boxBlocks(text)
): Located | undefined {
  return locate(tree, text.slice(0, start).split("\n").length);
}

/** Where the paragraph `item` ends with ends; undefined where the item ends with another block,
 *  or with a paragraph that holds no more than a probe. */
export function endingParagraph(item: Item): number | undefined {
  const last = item.children.at(-1);
  const start = last?.type === "paragraph" ? last.position?.start.offset : undefined;
  const end = last?.position?.end.offset;
  if (start === undefined || end === undefined) return undefined;
  return start < end ? end : undefined;
}

/** Whether the line of the marker `head` opens right after a paragraph that ends at
 *  `paragraphEnd`. */
export function followsParagraph(text: string, head: ListMarker, paragraphEnd: number | undefined) {
  return (
    paragraphEnd !== undefined && text.indexOf("\n", paragraphEnd) + 1 === head.at - head.indentEnd
  );
}

/** Whether the item whose marker is `head` has nothing after its marker and stands on the line
 *  right after a paragraph that ends at `paragraphEnd` (`followsParagraph`). Such an item cannot
 *  interrupt the paragraph: CommonMark reads it as more of the paragraph's words, or under `-` as
 *  a setext underline. A task's box alone is words to CommonMark, so its item can interrupt it. */
export function continuesParagraph(
  text: string,
  head: ListMarker,
  paragraphEnd: number | undefined
): boolean {
  return followsParagraph(text, head, paragraphEnd) && blankStart(head);
}

/** The marker of the item after one marked `token` in its list: the same bullet, or the next
 *  number with the same delimiter; undefined after 999999999, the largest number CommonMark
 *  reads, where a ten-digit number would be no marker. */
export function nextMarker(token: string): string | undefined {
  if (!/^\d/.test(token)) return token;
  const next = Number(token.slice(0, -1)) + 1;
  return next > 999_999_999 ? undefined : `${next}${token.at(-1)}`;
}

/** Where GFM's words start in the paragraph that opens at `words`, read up to `end`: after a
 *  task's box and the space or tab after it, where words follow on the box's line, or after the
 *  line break and the next line's quotes and indent, where the box ends its line and the paragraph
 *  goes on past it before `end`; at `words` anywhere else. Given the paragraph's end, as
 *  `openingWords` gives it, that is where GFM's words start, and at `words` GFM reads the box as
 *  words, as CommonMark without GFM always does. Given the end of the box's line, as `itemPlace`
 *  gives it, only a box that words follow on that line is found: a box alone on its line before
 *  words on the next line is still a task's box to GFM, as `[X]` in `- [X]\n  words`, and
 *  `openingWords` reads it. */
export function afterTaskBox(text: string, words: number, end: number): number {
  const box = /\[[ xX]\](?:[ \t]*(\r?\n)|[ \t](?=[ \t]*[^ \t\r\n]))/y;
  box.lastIndex = words;
  const match = box.exec(text);
  if (match === null) return words;
  const after =
    match[1] === undefined ? box.lastIndex : sourceLine(text, box.lastIndex).contentStart;
  return after < end ? after : words;
}

/** The marker, on the marker line whose marker `head` reads, of the item whose place `offset`
 *  stands at (`itemPlace`): `head`'s, or, for an offset past the place after `head`'s marker and
 *  padding, inside the marker of an item on the same line, that inner item's, and so on inward. */
function placeMarker(text: string, head: ListMarker, offset: number): ListMarker {
  let item = head;
  let words = item.at + item.token.length + item.padding.length;
  while (!item.empty && offset > words) {
    const inner = markerAt(text, words);
    if (inner?.at !== words) break;
    item = inner;
    words = item.at + item.token.length + item.padding.length;
  }
  return item;
}

/** Where `offset`, on the marker line whose marker `head` reads, stands in the Proof editor: an
 *  offset before the item's words stands at their start, since the editor has no place in the
 *  indent, quote prefix, marker, padding or task box before them, where a box that words follow on
 *  its line is a task's (`afterTaskBox`): a box before words on the next line is `openingWords`'s.
 *  An offset past an item's place, inside the marker of an item on the same line, stands at that
 *  inner item's words (`placeMarker`). An empty item has one place, after its marker and box. An
 *  offset in or after the words stays where it is. */
export function itemPlace(text: string, head: ListMarker, offset: number): number {
  const item = placeMarker(text, head, offset);
  if (item.empty) return Math.max(offset, item.end);
  const words = item.at + item.token.length + item.padding.length;
  return Math.max(offset, afterTaskBox(text, words, item.end));
}

/** Whether `place`, on the marker line whose marker `head` reads, is the one place of an empty
 *  item that ends right there with no space or tab (`itemPlace`): the line's end, right after a
 *  bare marker or a task's box, `[ ]` or `[x]`. Words typed there would join the marker and make it
 *  no marker, as `*Zed` is, or join the box and make it no box, as `[x]Zed` is, so each key that
 *  leaves the caret there writes a space first: Tab and Shift+Tab (`spaceAfterMarker` in
 *  `textarea-list-tab.ts`) and the newline key, for a box it moves to the new item. */
export function needsSpaceAt(text: string, head: ListMarker, place: number): boolean {
  const item = placeMarker(text, head, place);
  return item.empty && place === item.end && !/[ \t]/.test(text[place - 1]);
}

/** Whether the marker line whose marker `head` reads holds nothing after its marker but maybe a
 *  task's box alone: an empty item's line (`empty`), or `[X]` alone, which GFM reads as a task's
 *  box where the item's words open on the next line, and as the item's words where they do not.
 *  Only such an item can open its words on a later line (`openingWords`). */
export function holdsBoxOrNothing(text: string, head: ListMarker): boolean {
  const words = head.at + head.token.length + head.padding.length;
  return head.empty || /^\[X\][ \t]*$/.test(text.slice(words, head.end));
}

/** The task's box that opens the words of the item whose marker `head` reads, with the blanks
 *  after it on the marker line, as GFM reads one and the Proof editor holds it; undefined where
 *  that line opens with none. It is `[ ]` or `[x]` alone on a blank marker line (`empty`), a box
 *  that words follow on its line after a space or a tab, or, where `wordsBelow`, as where the
 *  item's words open on the next line (`openingWords`), a box alone on the line, `[X]` included.
 *  `[X]` alone with no words below is the item's words. */
export function markerLineBox(
  text: string,
  head: ListMarker,
  wordsBelow: boolean
): string | undefined {
  const words = head.at + head.token.length + head.padding.length;
  const box = head.empty || wordsBelow ? /^\[[ xX]\][ \t]*/ : /^\[[ xX]\][ \t]+(?=[^ \t])/;
  return box.exec(text.slice(words, head.end))?.[0];
}

/** Where the words of `item`, whose marker `head` reads, start where its marker line holds none,
 *  a task's box aside (`holdsBoxOrNothing`), and its first paragraph goes on past that line: at
 *  that paragraph's start on the next line, or, after a box alone on the marker line, `[X]`
 *  included, where GFM's words start on the next line (`afterTaskBox`). The Proof editor holds
 *  those words as the item's first paragraph, and its caret has no place on the marker line before
 *  them. Undefined for any other item: one with words on its marker line, one that holds nothing
 *  more, a bare marker a probe fills (`probeAfter`), and one that opens with another block. */
export function openingWords(text: string, item: Item, head: ListMarker): number | undefined {
  const first = item.children[0];
  const start = first?.type === "paragraph" ? first.position?.start.offset : undefined;
  const end = first?.position?.end.offset;
  if (
    !holdsBoxOrNothing(text, head) ||
    start === undefined ||
    end === undefined ||
    end <= head.end
  ) {
    return undefined;
  }
  const words = head.at + head.token.length + head.padding.length;
  // In a task the paragraph CommonMark reads opens with the box, on the marker line.
  const opening = words < head.end && start === words ? afterTaskBox(text, words, end) : start;
  return opening > head.end ? opening : undefined;
}

/** The list item of `nodes` whose marker stands at `at`. */
function itemAt(nodes: readonly Block[], at: number): Item | undefined {
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined) continue;
    if (start > at || end < at) continue;
    if (node.type === "listItem" && start === at) return node;
    if (node.type === "blockquote" || node.type === "list" || node.type === "listItem") {
      const found = itemAt(node.children, at);
      if (found !== undefined) return found;
    }
  }
  return undefined;
}

/** Where a list Tab puts `offset`, on the marker line whose marker `head` reads: as `itemPlace`
 *  reads it, but at the start of the words of `item`, the item `head` marks, where its marker line
 *  holds none and its first paragraph goes on past it (`openingWords`). If blanks follow an
 *  empty non-task item's marker, its one place is one character past the marker: its content
 *  column after a space, or the column a tab reaches, a spelling the editor never writes. A bare
 *  marker keeps its end, where Tab writes the space the caret then goes past. */
export function wordsPlace(
  text: string,
  head: ListMarker,
  offset: number,
  item: Item | undefined
): number {
  const words = item === undefined ? undefined : openingWords(text, item, head);
  if (words !== undefined) return words;
  if (blankStart(head) && head.padding !== "") return head.at + head.token.length + 1;
  return itemPlace(text, head, offset);
}

/** `wordsPlace` of `offset` on the marker line whose marker `head` reads, for the item whose place
 *  `offset` stands at (`placeMarker`), which `tree` holds. Only an item whose marker line holds
 *  nothing after its marker but maybe a task's box can open its words on a later line
 *  (`holdsBoxOrNothing`). */
export function itemWordsPlace(
  text: string,
  head: ListMarker,
  offset: number,
  tree: readonly Block[]
): number {
  const item = placeMarker(text, head, offset);
  const node = holdsBoxOrNothing(text, item) ? itemAt(tree, item.at) : undefined;
  return wordsPlace(text, item, offset, node);
}

/** For each line an item starts on, whether the first item there in document order, the one
 *  `locate` finds, stands in another item. */
export function itemLines(
  nodes: readonly Block[],
  lines = new Map<number, boolean>(),
  inItem = false
): Map<number, boolean> {
  for (const node of nodes) {
    if (node.type === "blockquote") itemLines(node.children, lines, false);
    if (node.type !== "list") continue;
    for (const item of node.children) {
      const line = item.position?.start.line;
      if (line !== undefined && !lines.has(line)) lines.set(line, inItem);
      itemLines(item.children, lines, true);
    }
  }
  return lines;
}

/** The first list item of `nodes`, from the outside in, that spans the line `line` and holds right
 *  among its own blocks one that `words` takes, given its index there and the line the item's
 *  marker stands on, and that block: through the quotes and lists that span the line, and into an
 *  item that holds no such block. Undefined where a block other than a quote, a list or an item
 *  spans the line first. */
function itemBlockOnLine(
  nodes: readonly Block[],
  line: number,
  words: (block: Block, index: number, markerLine: number) => boolean
): { readonly item: Item; readonly words: Block } | undefined {
  for (const node of nodes) {
    const span = node.position;
    // Blocks side by side share no line: only the one that spans `line` can hold it.
    if (span === undefined || span.start.line > line || span.end.line < line) continue;
    if (node.type === "blockquote" || node.type === "list") {
      return itemBlockOnLine(node.children, line, words);
    }
    if (node.type !== "listItem") return undefined;
    const markerLine = span.start.line;
    const found = node.children.find((child, index) => words(child, index, markerLine));
    return found === undefined
      ? itemBlockOnLine(node.children, line, words)
      : { item: node, words: found };
  }
  return undefined;
}

/** The list item whose words the line `line` stands in after their first line, and the block of
 *  those words that holds it: a line of one of the item's own paragraphs, or the underline of its
 *  setext heading, after that block's first. CommonMark reads such a line as more of those words
 *  also where it looks like a list marker that cannot interrupt a paragraph, an empty item's or
 *  one numbered other than 1, and the Proof editor holds it as those words. Where `opening`, the
 *  first line of the item's first block counts too, where that block is a paragraph that starts
 *  after the item's marker line, which then holds nothing after its marker: those words are the
 *  item's own, which the editor holds as its first paragraph. Undefined where `line` is no such
 *  line. */
function continuedItem(
  nodes: readonly Block[],
  line: number,
  opening: boolean
): { readonly item: Item; readonly words: Block } | undefined {
  return itemBlockOnLine(
    nodes,
    line,
    (child, index, markerLine) =>
      (child.type === "paragraph" || child.type === "heading") &&
      child.position !== undefined &&
      (child.position.start.line < line ||
        (opening &&
          index === 0 &&
          child.type === "paragraph" &&
          child.position.start.line === line &&
          markerLine < line)) &&
      line <= child.position.end.line
  );
}

/** Whether `line`, a line's text from its first marker or its content on, holds only list markers,
 *  one or more, that CommonMark, reading them alone at the start of a block, takes as a chain of
 *  list items, each holding only the next, the last holding nothing: the empty items Tab writes
 *  for an item it nests under an item's words, or for an item whose sublist opens with an empty
 *  item on its marker line (`- - `), whichever markers they are. A line that CommonMark reads
 *  otherwise even alone, as a thematic break (`- - -`) or as code after a marker and five spaces,
 *  is none. */
export function emptyItemChain(line: string): boolean {
  let blocks: readonly Block[] = fromMarkdown(line).children;
  for (;;) {
    const list = blocks.length === 1 ? blocks[0] : undefined;
    if (list?.type !== "list" || list.children.length !== 1) return false;
    blocks = list.children[0].children;
    if (blocks.length === 0) return true;
  }
}

/** Whether CommonMark reads the line `line` of `tree` right under an item's words: as more of
 *  them (`continuedItem`), or as the first item of a list the item holds right after its
 *  paragraph, as it reads a line of markers alone there whose first marker has more after it. */
function underItemWords(tree: readonly Block[], line: number): boolean {
  if (continuedItem(tree, line, false) !== undefined) return true;
  const found = locate(tree, line);
  const before = found?.previous === undefined ? found?.before : undefined;
  return (
    found?.parent !== undefined &&
    before?.type === "paragraph" &&
    before.position?.end.line === line - 1
  );
}

/** Whether a paragraph of a list item in `tree` ends on the line right before `line`, and the item
 *  goes on with `line` as its sublist: how CommonMark reads a line of markers that stood right
 *  under the item's words (`underItemWords`) once the blank line of the chain of empty items it
 *  holds goes before it (`sourceReading`). Four or more columns past the item's content, that
 *  line reads as the item's code instead, which is no chain of empty items (R7's difference (2)). */
function afterItemWords(tree: readonly Block[], line: number): boolean {
  for (const node of tree) {
    const span = node.position;
    // Blocks side by side share no line: only the one that spans both lines can hold them.
    if (span === undefined || span.start.line >= line || span.end.line < line) continue;
    if (node.type === "blockquote" || node.type === "list") {
      return afterItemWords(node.children, line);
    }
    if (node.type !== "listItem") return false;
    const blocks: readonly Block[] = node.children;
    const next = blocks.findIndex((child) => child.position?.start.line === line);
    const words = blocks[next - 1];
    if (words?.type === "paragraph" && words.position?.end.line === line - 1) {
      return blocks[next].type === "list";
    }
    return afterItemWords(blocks, line);
  }
  return false;
}

/** The list item whose words the line that starts at `start` goes on with after their first
 *  line, a line that looks like a marker included, and the block of those words that holds it
 *  (`continuedItem`, in `tree`, `text`'s own as the box reads it, `boxBlocks`), and where
 *  `opening`, the item whose first paragraph opens on that line after a marker line that holds
 *  nothing after its marker. A caret there stands in that item's words, as the Proof editor's
 *  does. Undefined where the line goes on with no item's words, as a line of markers alone that
 *  the box reads as empty items under an item's words, which is those items' own. */
export function continuedLine(
  text: string,
  start: number,
  tree: readonly Block[],
  opening = false
) {
  return continuedItem(tree, text.slice(0, start).split("\n").length, opening);
}

/** The list item that holds, right among its own blocks after its first, the paragraph whose first
 *  line is the line that starts at `start` in `text`, in `tree`, `text`'s own as the box reads it
 *  (`boxBlocks`), and that paragraph: a later paragraph of the item, whose lines are list item
 *  lines as its first paragraph's are. A paragraph of a quote or of a nested item inside the item
 *  is that block's own. Undefined where no item holds such a paragraph there. */
export function laterParagraph(text: string, start: number, tree: readonly Block[]) {
  const line = text.slice(0, start).split("\n").length;
  return itemBlockOnLine(
    tree,
    line,
    (child, index) => index > 0 && child.type === "paragraph" && child.position?.start.line === line
  );
}

/** The marker offsets of the items of `nodes` that stand in another item. */
function nestedItems(
  nodes: readonly Block[],
  found = new Set<number>(),
  inItem = false
): Set<number> {
  for (const node of nodes) {
    if (node.type === "blockquote") nestedItems(node.children, found, false);
    if (node.type !== "list") continue;
    for (const item of node.children) {
      const at = item.position?.start.offset;
      if (inItem && at !== undefined) found.add(at);
      nestedItems(item.children, found, true);
    }
  }
  return found;
}

/** The blocks of the whole of `text` as the box reads them (`sourceReading`), each in its place
 *  in `text`: the one reading each key plans its moves in and the read-back reads, tables
 *  included, so a key's plan and its read-back end each item at the same line. */
export function boxBlocks(text: string): readonly Block[] {
  return sourceReading(text).blocks;
}

/** The blocks of the whole of `text` as Dispatch's readers read them: micromark with the box's
 *  GFM extensions (`BOX_READING`), with none of the empty items the box reads in a line of markers
 *  alone under an item's words (`sourceReading`). Where the box writes an empty item that it
 *  means to be one, these readers must read it so, as they read the stored text. */
export function readerBlocks(text: string): readonly Block[] {
  return sourceReading(text).tree;
}

/** Whether the box reads the line that starts at `start` in `text` as a chain of empty items
 *  under an item's words, where Dispatch's readers read its markers as words or a heading's
 *  underline (difference (2) of R7). */
export function isEmptyItemChain(text: string, start: number): boolean {
  return sourceReading(text).chains.has(start);
}

/** Whether `node` and every block in it stay within `maxBlockNesting` with `node` `depth` blocks
 *  deep, where a quote, a list and a list item each count one, as the Proof editor's
 *  `subtreeFits` counts them. */
export function fits(node: Block, depth: number): boolean {
  if (node.type !== "blockquote" && node.type !== "list" && node.type !== "listItem") return true;
  if (depth > maxBlockNesting) return false;
  for (const child of node.children) if (!fits(child, depth + 1)) return false;
  return true;
}

/** Whether the marker `head` reads ends its line, with only spaces or tabs after it. */
export function blankStart(head: ListMarker): boolean {
  return head.at + head.token.length + head.padding.length === head.end;
}

/** All keys use the parser's content column, including for a marker with no words. */
export function contentIndent(head: ListMarker): number {
  return head.contentColumn - head.baseColumn;
}

/** Whether the line that starts at `at` holds anything after its first `quotes` quotes. */
export function holdsWords(text: string, at: number, quotes: number): boolean {
  const line = sourceLine(text, at);
  const view = lineView(line, quotes);
  return /[^ \t]/.test(text.slice(line.start + view.prefixEnd, line.end));
}

/** The item whose words the caret at `caret` stands in, on the line that starts at `start`,
 *  where the item `found` starts and `head` reads its marker; that item's marker, and what goes
 *  before a new marker of its list (`lead`), the line's indent and any markers before the item
 *  written as spaces (`innerLead`). Where `found` opens with a list whose first item's marker
 *  follows `head` on the line, a caret past the place after `head`'s marker and padding stands in
 *  the inner item, as `itemPlace` reads it, and so on inward, as the Proof editor's caret stands
 *  in the inner item there. Where `found` opens on that line with a quote that opens with a
 *  list, as in `- > - q`, or with quotes nested on the line down to one that does, as in
 *  `- > > - q`, the line is no list item line of `found`, which the editor holds with an empty
 *  first paragraph before the quote, but one of that list's first item: every caret on it stands
 *  in that item, as in `> - q` or `> > - q`, at the innermost quote's first level, and a new marker
 *  of its list goes after the line's quotes, the markers before them as spaces. */
function caretItem(text: string, start: number, caret: number, found: Located, head: ListMarker) {
  let item = found;
  let itemHead = head;
  for (;;) {
    const words = itemHead.at + itemHead.token.length + itemHead.padding.length;
    const first = item.item.children[0];
    if (first?.type === "blockquote" && first.position?.start.offset === words) {
      // The innermost of the quotes that open on the line, each the first block of the one before.
      let quote = first;
      let quotes = item.quotes + 1;
      for (;;) {
        const inside = quote.children[0];
        const at = inside?.position?.start.offset;
        if (inside?.type !== "blockquote" || at === undefined || at > lineEndAt(text, start)) break;
        quote = inside;
        quotes++;
      }
      const list = quote.children[0];
      const inner = list?.type === "list" ? list.children[0] : undefined;
      const at = inner?.position?.start.offset;
      const innerHead =
        at === undefined || at > lineEndAt(text, start) ? undefined : markerAt(text, at, quotes);
      if (list?.type !== "list" || inner === undefined || innerHead === undefined) break;
      item = {
        after: quote.children.slice(1),
        before: undefined,
        depth: item.depth + quotes - item.quotes + 2,
        item: inner,
        lineQuotes: item.lineQuotes,
        list,
        parent: undefined,
        previous: undefined,
        quotes,
      };
      itemHead = innerHead;
      continue;
    }
    if (itemHead.empty || caret <= words || first?.type !== "list") break;
    const inner = first.children[0];
    if (inner?.position?.start.offset !== words) break;
    const innerHead = markerAt(text, words, item.quotes);
    if (innerHead === undefined) break;
    item = {
      after: item.item.children.slice(1),
      before: undefined,
      depth: item.depth + 2,
      item: inner,
      lineQuotes: item.lineQuotes,
      list: first,
      parent: item.item,
      previous: undefined,
      quotes: item.quotes,
    };
    itemHead = innerHead;
  }
  return { found: item, head: itemHead, lead: innerLead(text, start, itemHead) };
}

/** The item whose words the caret at `caret` stands in (`caretItem`), on the line that starts at
 *  `start` (`locateLine`, in `tree` where given): that item, as `Located`, with its marker `head`,
 *  what goes before a new marker of its list (`lead`), and the words of its first paragraph
 *  (`nodes`), none where it opens with another block. */
export function caretLineItem(text: string, start: number, caret: number, tree?: readonly Block[]) {
  const located = locateLine(text, start, tree);
  if (located === undefined) return undefined;
  const lineHead = marker(text, located.item, located.quotes);
  if (lineHead === undefined) return undefined;
  const { found, head, lead } = caretItem(text, start, caret, located, lineHead);
  const first = found.item.children[0];
  const nodes = first?.type === "paragraph" ? first.children : [];
  return { found, head, lead, nodes };
}

/** The list item `item` on its own marker line, as `caretLineItem` reads the item a caret at the
 *  start of its words stands in there, past any markers before it on that line, in `tree`,
 *  `text`'s own, and where that line starts (`start`). The keys act on the item whose words a
 *  later line goes on with (`continuedLine`) as on its marker line. Undefined where `item` has no
 *  marker there, or where such a caret stands in another item, as in a quote inside an item. */
export function ownLineItem(text: string, item: Item, tree: readonly Block[]) {
  const at = item.position?.start.offset;
  const head = at === undefined ? undefined : markerAt(text, at);
  if (at === undefined || head === undefined) return undefined;
  const start = lineStart(text, at);
  const candidate = markerLine(text, start);
  if (candidate === undefined) return undefined;
  const words = head.at + head.token.length + head.padding.length;
  const own = caretLineItem(text, start, words, tree);
  return own?.found.item === item ? { ...own, start } : undefined;
}

/** What goes before a new marker of the list of the item whose marker `head` reads on the line
 *  that starts at `start`: the line's quotes, every other piece before them as spaces of its
 *  columns, and the item's indent as spaces, where each quote that takes no blank on the line, the
 *  last included, first takes one (`sourceLead`), so a marker after them stands at the item's
 *  column past its quotes, in each item the line stands in. No tab of the line goes there: R2 and
 *  R7 write the columns of a line the key writes as spaces, and the line keeps its own. */
export function innerLead(text: string, start: number, head: ListMarker): string {
  const quotes = sourceLead(sourceLine(text, start), start + head.prefixEnd);
  const quoteSpace = head.needsQuoteSpace && head.indent > 0 ? 1 : 0;
  return `${quotes}${" ".repeat(head.indent + quoteSpace)}`;
}

/** A blank line inside the quotes of the line that starts at `start` that end by `prefixEnd`, as a
 *  marker (`ListMarker`) or `lineView` reads them: those quotes, with no blank after the last, and
 *  a line break. A list marker before a quote is written as spaces of its columns (`sourceLead`),
 *  since on the blank line it would open another item. */
export function quotedBlankLine(
  text: string,
  start: number,
  { prefixEnd }: Pick<ListMarker, "prefixEnd">
): string {
  const line = sourceLine(text, start);
  const limit = start + prefixEnd;
  for (let index = line.pieces.length - 1; index >= 0; index--) {
    const piece = line.pieces[index];
    if (piece.kind === "quote" && piece.end <= limit) {
      return `${sourceLead(line, piece.end)}\n`;
    }
  }
  return "\n";
}

/** Whether CommonMark lets the item whose marker `head` reads start on the line right after a
 *  paragraph's, rather than read it as more of the paragraph's words or, for a bare `-`, as a
 *  setext underline: an item with something after its marker, a task's box alone included, and
 *  in a numbered list only an item numbered 1, written with one digit. */
export function interruptsParagraph(head: ListMarker): boolean {
  return !blankStart(head) && (/^[-+*]$/.test(head.token) || /^1[.)]$/.test(head.token));
}

/** Whether the marker that starts at `at` in `text` ends a run of three or more markers of one
 *  bullet, `-` or `*`, on its line, with only blanks between them. With nothing after them,
 *  CommonMark reads that run as a thematic break, not as list items, wherever it starts: at the
 *  line's start, or after a quote's `>` or a marker of another kind on the line, as `- - -` after
 *  `* ` or `> ` does. Both the newline key's plan (`textarea-list-newline.ts`) and its contract
 *  (`textarea-list-newline-intent.ts`) read a line the key empties with this rule. */
export function endsBreakRun(text: string, at: number): boolean {
  const { pieces } = sourceLine(text, at);
  const own = pieces.findIndex((piece) => piece.kind === "list" && piece.start === at);
  const bullet = pieces[own]?.bytes;
  if (bullet !== "-" && bullet !== "*") return false;
  let run = 0;
  for (let index = own; index >= 0; index--) {
    const piece = pieces[index];
    if (piece.kind === "space") continue;
    if (piece.kind !== "list" || piece.bytes !== bullet) break;
    run++;
  }
  return run >= 3;
}
