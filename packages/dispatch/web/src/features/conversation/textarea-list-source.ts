import { boundBlockNesting, maxBlockNesting } from "@legion/proof-editor/block-nesting";
import { fromMarkdown, type Options, type Transform } from "mdast-util-from-markdown";
import { gfmAutolinkLiteralFromMarkdown } from "mdast-util-gfm-autolink-literal";
import { gfmStrikethroughFromMarkdown } from "mdast-util-gfm-strikethrough";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { gfmAutolinkLiteral } from "micromark-extension-gfm-autolink-literal";
import { gfmStrikethrough } from "micromark-extension-gfm-strikethrough";
import { gfmTable } from "micromark-extension-gfm-table";

/**
 * How the list keys read a list's Markdown source: the whole text as the box reads it
 * (`boxBlocks`), which the read-back of `textarea-list-readback.ts` reads too, the item a
 * line or a caret stands in (`locateLine`, `caretLineItem`), the item whose words a line goes on
 * with (`continuedLine`) and that item on its own line (`ownLineItem`), where the Proof editor's
 * caret enters an item from its marker line (`itemPlace`), on the next line where the marker line
 * holds none of its words (`openingWords`, `wordsPlace`, `itemWordsPlace`), the task's box that
 * opens an item's words there (`markerLineBox`), a marker and its columns (`markerLine`, `marker`,
 * `selectionMarker`), the probes that show a bare marker's list context (`withProbes`), the lines
 * of markers alone the box reads as empty items under an item's words (`emptyItemChain`), the
 * paragraph an item's line opens right after or continues (`lineParagraph`,
 * `lineContinuesParagraph`), the blank line inside a line's quotes (`quotedBlankLine`), the
 * lines that are no list item line (`blockLines`), and the column past which a line of a block
 * CommonMark keeps as written, code or HTML, is content (`verbatimColumn`). It plans no edit, but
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
  return (
    node.type === "heading" &&
    end !== undefined &&
    markerLine(text, lineStart(text, end))?.empty === true
  );
}

/** Where each line of `text` that is no list item line starts: a list item line is a line of one
 *  of the item's own paragraphs (`itemWords`). Each line that GFM reads as part of another block
 *  inside an item is none: a heading, a quote, a table, code, indented or fenced, an HTML block or
 *  a thematic break, also where the block starts on the item's marker line, as in `- # Title`,
 *  `- > a b`, `- ```js` or `- | a | b |`. A list inside such a quote holds items whose own
 *  paragraphs are list item lines, and a quote that holds a list keeps its items' paragraphs list
 *  item lines. Each block outside every item is no list item line either. On such a line the list
 *  keys do what they do outside a list, as the Proof editor's list Tab moves only the items whose
 *  own paragraphs a caret or a selection touches (`touchesParagraph` in
 *  `packages/proof-editor/src/list-tab.ts`), and its Tab in a table moves between cells. An empty
 *  item's marker line holds no block and is a list item line. `blocks` are `text`'s own, as the box
 *  reads it (`boxBlocks`). */
export function blockLines(text: string, blocks: readonly Block[]): ReadonlySet<number> {
  const lines = new Set<number>();
  const visit = (nodes: readonly Block[], inItem: boolean) => {
    for (const node of nodes) {
      if (node.type === "listItem") visit(node.children, true);
      else if (node.type === "list" || node.type === "blockquote") visit(node.children, false);
      else if (!(inItem && itemWords(text, node))) {
        const from = node.position?.start.offset;
        const to = blockEnd(text, node);
        if (from === undefined || to === undefined) continue;
        for (let at = lineStart(text, from); at <= to; ) {
          lines.add(at);
          const newline = text.indexOf("\n", at);
          if (newline === -1) break;
          at = newline + 1;
        }
      }
    }
  };
  visit(blocks, false);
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

/** A block that CommonMark keeps as written, code or HTML (`verbatimBlocks`): where its content
 *  lines start and end, and the column, counted from where its lines' quotes end, past which each
 *  of those lines is the block's content. */
interface VerbatimBlock {
  readonly from: number;
  readonly to: number;
  readonly column: number;
}

/** The code block of `text` that starts at `from` and ends at `to` (`blockEnd`), in an item whose
 *  content starts at `content` inside `quotes` quotes, as a block kept as written. Every line of
 *  indented code, whose start lies in the indent of its first line, is content past four columns
 *  past that content column. The lines of fenced code after its opening fence, up to but not
 *  including its closing fence, are content past the column of the opening fence's first
 *  character, tabs expanded from the start of the line, counted from where the fence line's quotes
 *  end, past the markers of items that open on that line before them (`containerPrefix`), as in
 *  `- > - ```js`: the fences' own indent is no code. The last line is that closing fence where,
 *  after its quotes, it stands less than four columns past the content column and holds the
 *  opening fence's character, at least as many as the opening fence, then only spaces or tabs,
 *  read from the source, as the code's value cannot tell an empty last line from none. An unclosed
 *  fence runs to its item's end, and its last line is content. */
function codeBlock(
  text: string,
  from: number,
  to: number,
  content: number,
  quotes: number
): VerbatimBlock {
  const opening = /`+|~+/y;
  opening.lastIndex = from;
  const fence = opening.exec(text)?.[0];
  if (fence === undefined) return { column: content + 4, from, to };
  const before = text.slice(lineStart(text, from), from);
  const column = columns(before) - containerPrefix(before, quotes).baseColumn;
  const last = lineStart(text, to);
  const line = text.slice(last, lineEndAt(text, last));
  const indent = indentation(line, quotes);
  const closing = line.slice(indent.indentEnd).replace(/[ \t]+$/, "");
  const closes =
    last > from &&
    indent.indent < content + 4 &&
    closing.length >= fence.length &&
    closing === fence[0].repeat(closing.length);
  return { column, from: lineEndAt(text, from), to: closes ? last - 1 : to };
}

/** Each block of `blocks` that CommonMark keeps as written, as the box reads it (`boxBlocks`):
 *  code, fenced or indented, and HTML, in an item of `text` whose content starts at `column`
 *  inside `quotes` quotes, with its content lines and the column past which they are content
 *  (`codeBlock`). The lines of an HTML block after its first are content past the content column
 *  of the item that holds it, as HTML strips nothing past it; its first line, whose node micromark
 *  starts at that column while the line's own indent before the `<` is no content, is none. An
 *  item among `blocks` holds its blocks at its own content column. The blocks in a quote among
 *  them are left out: their lines' indent ends at the quote's `>`, and none of it is their
 *  content. A line of only spaces or tabs inside one of these blocks is a line of that block, not
 *  a blank line: it stands inside code, or inside an HTML block that only its end condition ends,
 *  as a `<pre>`, a comment or CDATA does. A blank line ends any other HTML block, as a `<div>`, so
 *  that block's lines hold no such line. */
function verbatimBlocks(
  text: string,
  blocks: readonly Block[],
  column: number,
  quotes: number
): readonly VerbatimBlock[] {
  const found: VerbatimBlock[] = [];
  const visit = (nodes: readonly Block[], content: number) => {
    for (const node of nodes) {
      if (node.type === "list") visit(node.children, content);
      else if (node.type === "listItem") {
        const head = selectionMarker(text, node, quotes);
        if (head !== undefined) visit(node.children, contentIndent(head));
      } else if (node.type === "code" || node.type === "html") {
        const from = node.position?.start.offset;
        const to = blockEnd(text, node);
        if (from === undefined || to === undefined) continue;
        found.push(
          node.type === "code"
            ? codeBlock(text, from, to, content, quotes)
            : { column: content, from: lineEndAt(text, from), to }
        );
      }
    }
  };
  visit(blocks, column);
  return found;
}

/** A reader of the column past which the bytes of a line are content of a block that CommonMark
 *  keeps as written (`verbatimBlocks` of `blocks`, in an item of `text` whose content starts at
 *  `column` inside `quotes` quotes): given where the line starts (`at`) and where its indent ends
 *  in it (`indentEnd`, `indentation`), that column, counted from where the line's quotes end,
 *  where the line is a content line of such a block. Those lines are every line of indented code,
 *  content past four columns past the content column of the item that holds it; the lines of
 *  fenced code after its opening fence, up to but not including its closing fence, content past
 *  the opening fence's column; and the lines of an HTML block after its first, content past the
 *  content column of the item that holds it; a line of only spaces or tabs among them included.
 *  Undefined for an opening or a closing fence, for an HTML block's first line and for any other
 *  line: CommonMark reads only the columns of its leading spaces and tabs. */
export function verbatimColumn(
  text: string,
  blocks: readonly Block[],
  column: number,
  quotes: number
): (at: number, indentEnd: number) => number | undefined {
  const found = verbatimBlocks(text, blocks, column, quotes);
  return (at, indentEnd) => {
    const end = at + indentEnd;
    return found.find(({ from, to }) => from < end && end <= to)?.column;
  };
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
  /** The item whose marker opens `item`'s line, where `item`'s marker follows others on it
   *  (`caretItem`). */
  readonly lineFirst?: Located;
}

/** Uses CommonMark's containers, so code, thematic breaks and separate lists are not siblings. */
function locate(
  nodes: readonly Block[],
  line: number,
  parent?: Item,
  quotes = 0,
  depth = 0
): Located | undefined {
  for (const node of nodes) {
    if (node.type === "blockquote") {
      const nested = locate(node.children, line, undefined, quotes + 1, depth + 1);
      if (nested !== undefined) return nested;
    }
    if (node.type !== "list") continue;
    for (let index = 0; index < node.children.length; index++) {
      const item = node.children[index];
      if (item.position?.start.line === line) {
        return {
          after: nodes.slice(nodes.indexOf(node) + 1),
          before: nodes[nodes.indexOf(node) - 1],
          depth: depth + 2,
          item,
          list: node,
          parent,
          previous: node.children[index - 1],
          quotes,
        };
      }
      const nested = locate(item.children, line, item, quotes, depth + 2);
      if (nested !== undefined) return nested;
    }
  }
  return undefined;
}

/** The column `text` ends at where it starts at `column`, a tab reaching the next multiple of 4. */
export function columns(text: string, column = 0): number {
  for (const character of text) column += character === "\t" ? 4 - (column % 4) : 1;
  return column;
}

export function quotePrefixLength(line: string, count: number): number {
  let end = 0;
  for (let quote = 0; quote < count; quote++) {
    let at = end;
    while (line[at] === " " || line[at] === "\t") at++;
    if (line[at] !== ">") break;
    at++;
    if (line[at] === " " || line[at] === "\t") at++;
    end = at;
  }
  return end;
}

/** A line's quotes and indent (`indentation`): where its quotes end (`prefixEnd`) and the column
 *  there (`baseColumn`), where the spaces and tabs after them end (`indentEnd`) and the columns
 *  those span (`indent`), and whether the last quote has no blank after it (`needsQuoteSpace`). */
export interface Indentation {
  readonly baseColumn: number;
  readonly indent: number;
  readonly indentEnd: number;
  readonly needsQuoteSpace: boolean;
  readonly prefixEnd: number;
}

export function indentation(line: string, quotes: number): Indentation {
  const prefixEnd = quotePrefixLength(line, quotes);
  let indentEnd = prefixEnd;
  while (line[indentEnd] === " " || line[indentEnd] === "\t") indentEnd++;
  const baseColumn = columns(line.slice(0, prefixEnd));
  return {
    baseColumn,
    indent: columns(line.slice(prefixEnd, indentEnd), baseColumn) - baseColumn,
    indentEnd,
    needsQuoteSpace: prefixEnd > 0 && line[prefixEnd - 1] === ">",
    prefixEnd,
  };
}

export function markerWidth(token: string, padding: string, column: number): number {
  const after = column + token.length;
  const width = columns(padding, after) - after;
  // CommonMark treats more than four padding columns as one, followed by code indentation.
  return token.length + (width >= 1 && width <= 4 ? width : 1);
}

export interface ListMarker {
  readonly at: number;
  readonly baseColumn: number;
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

export function markerLine(
  text: string,
  start: number,
  quotes = Number.POSITIVE_INFINITY
): ListMarker | undefined {
  const end = lineEndAt(text, start);
  const line = text.slice(start, end);
  const indent = indentation(line, quotes);
  const match = /^([-+*]|\d{1,9}[.)])([ \t]*)(.*)$/.exec(line.slice(indent.indentEnd));
  if (match === null || (match[2] === "" && match[3] !== "")) return undefined;
  return {
    ...indent,
    at: start + indent.indentEnd,
    empty: /^(?:\[[ x]\][ \t]*)?$/.test(match[3]),
    end,
    padding: match[2],
    token: match[1],
    width: markerWidth(match[1], match[2], indent.baseColumn + indent.indent),
  };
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
  const ownLine = marker(text, item, quotes);
  if (ownLine !== undefined) return ownLine;
  const offset = item.position?.start.offset;
  if (offset === undefined) return undefined;
  const head = markerLine(text, offset, 0);
  if (head === undefined || head.at !== offset) return undefined;
  const start = lineStart(text, offset);
  const line = text.slice(start, offset);
  const { baseColumn, containers, prefixEnd } = containerPrefix(line, quotes);
  const column = columns(line);
  let split = offset;
  while (split > start && (text[split - 1] === " " || text[split - 1] === "\t")) split--;
  return {
    ...head,
    baseColumn,
    indent: column - baseColumn,
    indentEnd: offset - start,
    needsQuoteSpace: false,
    prefixEnd,
    split: { prefix: containers.slice(0, prefixEnd), start: split },
    width: markerWidth(head.token, head.padding, column),
  };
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
  return { original, source: pieces.join("") };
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

/** `text` with `probes` put in (`withProbes`), read as the box reads it (`BOX_READING`), and each
 *  node's place written back as the place in `text` it stands at: its offset, and its line and
 *  column there, so the blocks read as `text`'s own. A probe puts in a blank line, which holds no
 *  node (`chainProbe`). */
function probedBlocks(text: string, probes: readonly Probe[]): readonly Block[] {
  const { original, source } = withProbes(text, probes);
  const blocks = fromMarkdown(source, BOX_READING).children;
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
  return blocks;
}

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

/** Where the paragraph ends that the list of an item opens right after: where the item is its
 *  list's first, with no item `previous` to it, and `before`, the block before its list, is a
 *  paragraph; undefined anywhere else. */
export function paragraphBeforeList(
  previous: Item | undefined,
  before: Block | undefined
): number | undefined {
  return previous === undefined && before?.type === "paragraph"
    ? before.position?.end.offset
    : undefined;
}

/** Where the paragraph ends that the line of the item `found` opens right after: the one the list
 *  of the line's first item opens right after (`paragraphBeforeList`). That item is `found` itself
 *  or, where `found`'s marker follows others on the line (`caretItem`), the item whose marker opens
 *  the line: each item whose marker follows on the line is its list's first, and that list its
 *  parent's first block, so no paragraph comes between them. */
export function lineParagraph(found: Located): number | undefined {
  const first = found.lineFirst ?? found;
  return paragraphBeforeList(first.previous, first.before);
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

/** Whether the line of the item whose marker is `head`, right after a paragraph that ends at
 *  `paragraphEnd`, holds a marker that cannot interrupt that paragraph: `head` with nothing after
 *  it (`continuesParagraph`), or a marker after it on the line, after any that can, that cannot
 *  (`interruptsParagraph`), with words after it or none. CommonMark reads each marker before it as
 *  an item, each in the one before, and it, with what follows it, as the words of the last of
 *  them: `Para\n- - ` as a list whose item holds `-`, and `Para\n- 2. x` as one whose item holds
 *  `2. x`. */
export function lineContinuesParagraph(
  text: string,
  head: ListMarker,
  paragraphEnd: number | undefined
): boolean {
  if (!followsParagraph(text, head, paragraphEnd)) return false;
  let words = head.at + head.token.length + head.padding.length;
  if (words === head.end) return true;
  for (;;) {
    const inner = markerLine(text, words, 0);
    if (inner?.at !== words) return false;
    if (!interruptsParagraph(inner)) return true;
    words = inner.at + inner.token.length + inner.padding.length;
  }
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
  const box = /\[[ xX]\](?:[ \t]*\r?\n[ \t>]*|[ \t](?=[ \t]*[^ \t\r\n]))/y;
  box.lastIndex = words;
  return box.test(text) && box.lastIndex < end ? box.lastIndex : words;
}

/** The marker, on the marker line whose marker `head` reads, of the item whose place `offset`
 *  stands at (`itemPlace`): `head`'s, or, for an offset past the place after `head`'s marker and
 *  padding, inside the marker of an item on the same line, that inner item's, and so on inward. */
function placeMarker(text: string, head: ListMarker, offset: number): ListMarker {
  let item = head;
  let words = item.at + item.token.length + item.padding.length;
  while (!item.empty && offset > words) {
    const inner = markerLine(text, words, 0);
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
  for (const node of nodes) {
    const span = node.position;
    // Blocks side by side share no line: only the one that spans `line` can hold it.
    if (span === undefined || span.start.line > line || span.end.line < line) continue;
    if (node.type === "blockquote" || node.type === "list") {
      return continuedItem(node.children, line, opening);
    }
    if (node.type !== "listItem") return undefined;
    const markerLineNumber = span.start.line;
    const words = node.children.find(
      (child, index) =>
        (child.type === "paragraph" || child.type === "heading") &&
        child.position !== undefined &&
        (child.position.start.line < line ||
          (opening &&
            index === 0 &&
            child.type === "paragraph" &&
            child.position.start.line === line &&
            markerLineNumber < line)) &&
        line <= child.position.end.line
    );
    return words === undefined
      ? continuedItem(node.children, line, opening)
      : { item: node, words };
  }
  return undefined;
}

/** Whether the line from `candidate`, its first marker, on holds only list markers, one or more,
 *  that CommonMark, reading them alone at the start of a block, takes as a chain of list items,
 *  each holding only the next, the last holding nothing: the empty items Tab writes for an item it
 *  nests under an item's words, or for an item whose sublist opens with an empty item on its
 *  marker line (`- - `), whichever markers they are. A line that CommonMark reads otherwise even
 *  alone, as a thematic break (`- - -`) or as code after a marker and five spaces, is none. */
function emptyItemChain(text: string, candidate: ListMarker): boolean {
  // Only a line whose first marker has nothing after it, or another marker, holds markers alone.
  const words = candidate.at + candidate.token.length + candidate.padding.length;
  if (words < candidate.end && markerLine(text, words, 0)?.at !== words) return false;
  let blocks: readonly Block[] = fromMarkdown(text.slice(candidate.at, candidate.end)).children;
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

/** Whether the line `line` of `text`, whose first marker `candidate` reads, holds markers alone
 *  right under an item's words in `tree`, `text`'s own (`underItemWords`), that the box reads as a
 *  chain of empty items (`emptyItemChain`), where CommonMark reads a lone marker as more of those
 *  words, or `-` as a setext underline, and the markers after the first as the first item's words.
 *  The box reads the empty items where its probe puts them in another item (`chainProbe`,
 *  `boxBlocks`). */
function emptyItemsLine(
  text: string,
  line: number,
  candidate: ListMarker,
  tree: readonly Block[]
): boolean {
  return emptyItemChain(text, candidate) && underItemWords(tree, line);
}

/** A blank line inside the quotes of the line that starts at `start`, whose first marker
 *  `candidate` reads, put before that line (`withProbes`): CommonMark then ends the words above it
 *  there and reads each marker of a line of empty items (`emptyItemsLine`) as an item, the last
 *  holding nothing, which a blank line right after it ends, as an empty item. */
function chainProbe(text: string, start: number, candidate: ListMarker): Probe {
  return { at: start, text: quotedBlankLine(text, start, candidate) };
}

/** Whether a line before the one that starts at `start` reads as a list marker's line
 *  (`markerLine`). Only a line after an item's marker line can go on with its words
 *  (`continuedLine`), so where none does, a key on that line need not read the text's tree. */
export function markerBefore(text: string, start: number): boolean {
  for (let at = 0; at < start; at = text.indexOf("\n", at) + 1) {
    if (markerLine(text, at) !== undefined) return true;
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

/** The blocks of the whole of `text` as the box reads them (`BOX_READING`), each in its place in
 *  `text`: the one reading each key plans its moves in and the read-back reads, tables included,
 *  so a key's plan and its read-back end each item at the same line. A line of markers alone right
 *  under an item's words (`emptyItemsLine`), which CommonMark reads as more of those words, as a
 *  setext underline or as an item whose words are the markers after its own, holds the chain of
 *  empty items the box reads there, and the items and blocks after it stand where that chain puts
 *  them: a blank line inside that line's quotes goes before it in the source read (`chainProbe`).
 *  Markers that are then no item in another item, as ones indented as far as code, stay what
 *  CommonMark reads. */
export function boxBlocks(text: string): readonly Block[] {
  const tree = fromMarkdown(text, BOX_READING).children;
  const candidates: { readonly at: number; readonly probe: Probe }[] = [];
  for (let start = 0, line = 1; ; line++) {
    const candidate = markerLine(text, start);
    if (candidate !== undefined && emptyItemsLine(text, line, candidate, tree)) {
      candidates.push({ at: candidate.at, probe: chainProbe(text, start, candidate) });
    }
    const newline = text.indexOf("\n", start);
    if (newline === -1) break;
    start = newline + 1;
  }
  if (candidates.length === 0) return tree;
  const probed = probedBlocks(
    text,
    candidates.map(({ probe }) => probe)
  );
  const nested = nestedItems(probed);
  const kept = candidates.filter(({ at }) => nested.has(at));
  if (kept.length === candidates.length) return probed;
  if (kept.length === 0) return tree;
  return probedBlocks(
    text,
    kept.map(({ probe }) => probe)
  );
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

/** The column, after its quotes, where the content of the item whose marker `head` reads starts:
 *  CommonMark puts it one column past a marker that ends its line (`blankStart`). For a moved
 *  marker, `indent`, `token` and `width` are its new indent, token and width. */
export function contentIndent(
  head: ListMarker,
  indent = head.indent,
  token = head.token,
  width = head.width
): number {
  return indent + (blankStart(head) ? token.length + 1 : width);
}

/** Whether the line that starts at `at` holds anything after its first `quotes` quotes. */
export function holdsWords(text: string, at: number, quotes: number): boolean {
  const newline = text.indexOf("\n", at);
  const line = text.slice(at, newline === -1 ? text.length : newline);
  return !/^[ \t]*\r?$/.test(line.slice(indentation(line, quotes).indentEnd));
}

/** The marker at `at` of an item that stands in the item whose marker opens the line that starts
 *  at `start`, inside `quotes` quotes, as `markerLine` reads a marker that opens its line: the
 *  markers before it count as the spaces of its indent, and as the spaces of a quote's prefix
 *  where a quote that holds it opens the item before it on that line. */
export function innerMarker(
  text: string,
  start: number,
  at: number,
  quotes: number
): ListMarker | undefined {
  const own = markerLine(text, at, 0);
  if (own?.at !== at) return undefined;
  const line = text.slice(start, at);
  const { baseColumn, prefixEnd } = containerPrefix(line, quotes);
  const indent = columns(line.slice(prefixEnd), baseColumn) - baseColumn;
  return {
    ...own,
    baseColumn,
    indent,
    indentEnd: at - start,
    needsQuoteSpace: prefixEnd > 0 && line[prefixEnd - 1] === ">",
    prefixEnd,
    width: markerWidth(own.token, own.padding, baseColumn + indent),
  };
}

/** `prefix`, the part of a line before an item's marker that other markers share, with each of
 *  their characters a space, so that only the line's quotes and spaces stay. */
function containerColumns(prefix: string): string {
  return prefix.replace(/[^ \t>]/g, " ");
}

/** Where the first `quotes` quotes of `line`, the part of a line before an item's marker, end,
 *  where other markers may stand before them or after them (`containerColumns`), and the column
 *  there. A marker's character right after a `>` is no space the quote takes. */
function containerPrefix(line: string, quotes: number) {
  const containers = containerColumns(line);
  let prefixEnd = quotePrefixLength(containers, quotes);
  if (containers[prefixEnd - 1] !== line[prefixEnd - 1]) prefixEnd--;
  return { baseColumn: columns(containers.slice(0, prefixEnd)), containers, prefixEnd };
}

/** The item whose words the caret at `caret` stands in, on the line that starts at `start`,
 *  where the item `found` starts and `head` reads its marker; that item's marker, and what goes
 *  before a new marker of its list (`lead`). Where `found` opens with a list whose first item's
 *  marker follows `head` on the line, a caret past the place after `head`'s marker and padding
 *  stands in the inner item, as `itemPlace` reads it, and so on inward, as the Proof editor's
 *  caret stands in the inner item there; the markers before an inner item go before a new
 *  marker of its list as spaces. Where `found` opens on that line with a quote that opens with a
 *  list, as in `- > - q`, or with quotes nested on the line down to one that does, as in
 *  `- > > - q`, the line is no list item line of `found`, which the editor holds with an empty
 *  first paragraph before the quote, but one of that list's first item: every caret on it stands
 *  in that item, as in `> - q` or `> > - q`, at the innermost quote's first level, and a new marker
 *  of its list goes after the line's quotes, the markers before them as spaces. */
function caretItem(text: string, start: number, caret: number, found: Located, head: ListMarker) {
  let item = found;
  let itemHead = head;
  // The item whose marker the line's markers after it follow, past any quote that opens on it.
  let lineFirst = found;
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
        at === undefined || at > lineEndAt(text, start)
          ? undefined
          : innerMarker(text, start, at, quotes);
      if (list?.type !== "list" || inner === undefined || innerHead === undefined) break;
      item = {
        after: quote.children.slice(1),
        before: undefined,
        depth: item.depth + quotes - item.quotes + 2,
        item: inner,
        list,
        parent: undefined,
        previous: undefined,
        quotes,
      };
      itemHead = innerHead;
      lineFirst = item;
      continue;
    }
    if (itemHead.empty || caret <= words || first?.type !== "list") break;
    const inner = first.children[0];
    if (inner?.position?.start.offset !== words) break;
    const innerHead = innerMarker(text, start, words, item.quotes);
    if (innerHead === undefined) break;
    item = {
      after: item.item.children.slice(1),
      before: undefined,
      depth: item.depth + 2,
      item: inner,
      lineFirst,
      list: first,
      parent: item.item,
      previous: undefined,
      quotes: item.quotes,
    };
    itemHead = innerHead;
  }
  const lead = item === found ? text.slice(start, head.at) : innerLead(text, start, itemHead);
  return { found: item, head: itemHead, lead };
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
  const head = at === undefined ? undefined : markerLine(text, at, 0);
  if (at === undefined || head === undefined) return undefined;
  const start = lineStart(text, at);
  const candidate = markerLine(text, start);
  if (candidate === undefined) return undefined;
  const words = head.at + head.token.length + head.padding.length;
  const own = caretLineItem(text, start, words, tree);
  return own?.found.item === item ? { ...own, start } : undefined;
}

/** What goes before a marker of the list of the item whose marker `head` reads, where that marker
 *  follows other markers on the line that starts at `start` (`innerMarker`): the line's quotes,
 *  the markers before them as spaces, and the markers before it as spaces, so a marker after them
 *  stands at its column. */
export function innerLead(text: string, start: number, head: ListMarker): string {
  const quoteSpace = head.needsQuoteSpace && head.indent > 0 ? 1 : 0;
  const quotes = containerColumns(text.slice(start, start + head.prefixEnd));
  return `${quotes}${" ".repeat(head.indent + quoteSpace)}`;
}

/** A blank line inside the quotes of the line that starts at `start`, whose marker `head` reads:
 *  the line's quotes, with no blank after the last, and a line break. */
export function quotedBlankLine(text: string, start: number, head: ListMarker): string {
  return `${text.slice(start, start + head.prefixEnd).replace(/[ \t]+$/, "")}\n`;
}

/** Whether CommonMark lets the item whose marker `head` reads start on the line right after a
 *  paragraph's, rather than read it as more of the paragraph's words or, for a bare `-`, as a
 *  setext underline: an item with something after its marker, a task's box alone included, and
 *  in a numbered list only an item numbered 1, written with one digit. */
export function interruptsParagraph(head: ListMarker): boolean {
  return !blankStart(head) && (/^[-+*]$/.test(head.token) || /^1[.)]$/.test(head.token));
}
